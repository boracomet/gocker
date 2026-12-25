package gitsrc

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	hostTimeout  = 20 * time.Second
	maxRefsBody  = 32 << 20 // read, not kept
	maxBranches  = 5000
	maxPktLine   = 65520
	headsPrefix  = "refs/heads/"
	contentRefs  = "application/x-git-upload-pack-advertisement"
	contentReply = "application/x-git-upload-pack-result"
	contentAsk   = "application/x-git-upload-pack-request"
)

// gitHost talks to any Git server.
type gitHost struct {
	access
	client       *http.Client
	allowPrivate bool
	lookup       func(ctx context.Context, network, host string) ([]netip.Addr, error)
	findGit      func() (string, error)
	env          []string // extra environment of the git command
}

func newGitHost(rt http.RoundTripper, allowPrivate bool, lookup func(context.Context, string, string) ([]netip.Addr, error)) *gitHost {
	return &gitHost{
		allowPrivate: allowPrivate, lookup: lookup, findGit: findGit,
		client: &http.Client{Transport: rt, Timeout: hostTimeout, CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) > 3 || r.URL.Scheme != "https" || r.URL.User != nil {
				return errors.New("unexpected redirect")
			}
			if via[0].Header.Get("Authorization") != "" && r.URL.Host != via[0].URL.Host {
				return errors.New("redirect to another server, which must not see the token")
			}
			return nil
		}},
	}
}

// refList is what a server tells about its branches.
type refList struct {
	URL      string            // where the repository really is, after redirects
	Default  string            // the branch HEAD points to
	Branches map[string]string // name → newest commit
}

// refs asks for the newest commits. want names the branches of interest; none means all of them. A name may also be that of
// a tag after core.TagRef, or the beginning of such names followed by a star; the answer has them under their full names.
// This is the first step of a normal "git fetch" (gitprotocol-http), so it needs no API and no git program.
func (g *gitHost) refs(ctx context.Context, repoURL string, want ...string) (refList, error) {
	host, ask := "", g.askRefs
	if p, ok := splitSSH(repoURL); ok {
		host, ask = p.host, g.askRefsSSH
	} else if u, err := url.Parse(repoURL); err == nil {
		host = u.Hostname()
	}
	l, err := ask(ctx, repoURL, want)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return refList{}, ctx.Err()
		}
		return refList{}, hostError(host, err)
	}
	return l, nil
}

func (g *gitHost) askRefs(ctx context.Context, repoURL string, want []string) (refList, error) {
	resp, err := g.send(ctx, http.MethodGet, repoURL+"/info/refs?service=git-upload-pack", nil)
	if err != nil {
		return refList{}, err
	}
	defer resp.Body.Close()
	if err := g.checkAnswer(resp, contentRefs); err != nil {
		return refList{}, err
	}
	l := refList{Branches: map[string]string{}}
	final := *resp.Request.URL
	final.RawQuery = ""
	base, ok := strings.CutSuffix(final.String(), "/info/refs")
	if !ok {
		return refList{}, errNotGit("the redirect leads somewhere else")
	}
	l.URL = base

	p := &pktReader{r: io.LimitReader(resp.Body, maxRefsBody)}
	line, kind, err := p.next()
	if err == nil && strings.HasPrefix(string(line), "# service=") {
		if _, kind, err = p.next(); err == nil && kind == pktFlush {
			line, kind, err = p.next()
		}
	}
	if err != nil {
		return refList{}, errNotGit(err.Error())
	}
	if kind == pktData && string(line) == "version 2" {
		format, err := readCaps(p)
		if err != nil {
			return refList{}, errNotGit(err.Error())
		}
		return l, g.lsRefs(ctx, &l, format, want)
	}
	if kind == pktData && string(line) == "version 1" {
		if line, kind, err = p.next(); err != nil {
			return refList{}, errNotGit(err.Error())
		}
	}
	return l, l.readAdvertisement(p, line, kind, want)
}

func (g *gitHost) send(ctx context.Context, method, target string, body []byte) (*http.Response, error) {
	r, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	r.Header.Set("User-Agent", "git/2 gocker") // some servers only answer to names that start with git/
	r.Header.Set("Git-Protocol", "version=2")
	if g.secret != "" {
		r.Header.Set("Authorization", g.header())
	}
	if body != nil {
		r.Header.Set("Content-Type", contentAsk)
		r.Header.Set("Accept", contentReply)
	}
	return g.client.Do(r)
}

func errNotGit(why string) error {
	return core.Bad("cloneUrl", "not_a_git_repository", core.T(
		"There is no Git repository at this address. Open it in a browser and copy the HTTPS address from the “Clone” or “Code” button.",
		"Bu adreste bir Git deposu yok. Adresi tarayıcıda açın ve “Clone” ya da “Code” düğmesindeki HTTPS adresini kopyalayın.")).With(errors.New(why))
}

func (g *gitHost) checkAnswer(resp *http.Response, contentType string) error {
	switch s := resp.StatusCode; {
	case g.secret != "" && (s == http.StatusUnauthorized || s == http.StatusForbidden || s == http.StatusNotFound):
		return noAccess(s).With(fmt.Errorf("status %d", s))
	case s == http.StatusUnauthorized || s == http.StatusForbidden || s == http.StatusNotFound:
		return core.Bad("cloneUrl", "repo_not_public", core.T(
			"This repository does not exist or is private. Check the address. For a private repository, connect an account, or use its SSH address.",
			"Bu depo yok ya da özel. Adresi kontrol edin. Özel bir depo için hesap bağlayın ya da deponun SSH adresini kullanın.")).With(fmt.Errorf("status %d", s))
	case s == http.StatusTooManyRequests || s >= 500:
		return fmt.Errorf("status %d", s) // becomes "could not reach"
	case s != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), contentType):
		return errNotGit(fmt.Sprintf("status %d, type %q", s, oneLine(resp.Header.Get("Content-Type"), 80)))
	}
	return nil
}

// readCaps reads the rest of a version 2 greeting and returns the server's hash format, if it names one.
func readCaps(p *pktReader) (format string, err error) {
	for range 200 {
		line, kind, err := p.next()
		if err != nil || kind != pktData {
			return format, err
		}
		if v, ok := strings.CutPrefix(string(line), "object-format="); ok {
			format = v
		}
	}
	return "", errPkt
}

// askLsRefs is the version 2 command that lists branches; the server filters for us.
func askLsRefs(format string, want []string) []byte {
	var b bytes.Buffer
	pkt := func(s string) { fmt.Fprintf(&b, "%04x%s\n", len(s)+5, s) }
	pkt("command=ls-refs")
	if format == "sha1" || format == "sha256" {
		pkt("object-format=" + format)
	}
	b.WriteString("0001")
	pkt("symrefs")
	if len(want) == 0 {
		pkt("ref-prefix HEAD")
		pkt("ref-prefix " + headsPrefix)
	}
	for _, w := range want {
		pkt("ref-prefix " + strings.TrimSuffix(fullRef(w), "*"))
	}
	if wantsTags(want) { // the commit too, not only the note that somebody signed about it
		pkt("peel")
	}
	b.WriteString("0000")
	return b.Bytes()
}

// fullRef is how Git itself calls a branch or a tag.
func fullRef(name string) string {
	if strings.HasPrefix(name, core.TagRef) {
		return name
	}
	return headsPrefix + name
}

func wantsTags(want []string) bool {
	return slices.ContainsFunc(want, func(w string) bool { return strings.HasPrefix(w, core.TagRef) })
}

func (g *gitHost) lsRefs(ctx context.Context, l *refList, format string, want []string) error {
	resp, err := g.send(ctx, http.MethodPost, l.URL+"/git-upload-pack", askLsRefs(format, want))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := g.checkAnswer(resp, contentReply); err != nil {
		return err
	}
	return l.readLsRefs(&pktReader{r: io.LimitReader(resp.Body, maxRefsBody)}, want)
}

func (l *refList) readLsRefs(p *pktReader, want []string) error {
	for {
		line, kind, err := p.next()
		if err != nil {
			return errNotGit(err.Error())
		}
		if kind != pktData {
			return nil
		}
		sha, rest, _ := strings.Cut(string(line), " ")
		name, attrs, _ := strings.Cut(rest, " ")
		if name == "HEAD" {
			for a := range strings.FieldsSeq(attrs) {
				if t, ok := strings.CutPrefix(a, "symref-target:"+headsPrefix); ok {
					l.Default = t
				}
			}
		}
		for a := range strings.FieldsSeq(attrs) {
			if of, ok := strings.CutPrefix(a, "peeled:"); ok {
				sha = of
			}
		}
		if err := l.add(sha, name, want); err != nil {
			return err
		}
	}
}

// readAdvertisement reads the older answer (version 0 and 1), which lists every ref of the repository.
func (l *refList) readAdvertisement(p *pktReader, line []byte, kind pktKind, want []string) error {
	headSHA := ""
	for first := true; kind == pktData; first = false {
		text := string(line)
		if first {
			var caps string
			text, caps, _ = strings.Cut(text, "\x00")
			for c := range strings.FieldsSeq(caps) {
				if t, ok := strings.CutPrefix(c, "symref=HEAD:"+headsPrefix); ok {
					l.Default = t
				}
			}
		}
		sha, name, ok := strings.Cut(text, " ")
		if !ok {
			return errNotGit("bad ref line")
		}
		if name == "HEAD" {
			headSHA = sha
		}
		if err := l.add(sha, name, want); err != nil {
			return err
		}
		if len(want) > 0 && len(l.Branches) == len(want) && !wantsTags(want) {
			return nil // no need to read on
		}
		var err error
		if line, kind, err = p.next(); err != nil {
			return errNotGit(err.Error())
		}
	}
	if l.Default == "" && headSHA != "" {
		for name, sha := range l.Branches {
			// Very old servers do not name the default branch; one with the same commit is as good.
			if sha == headSHA && (l.Default == "" || name == "main" || name == "master") {
				l.Default = name
			}
		}
	}
	return nil
}

func (l *refList) add(sha, name string, want []string) error {
	if tag := strings.TrimSuffix(name, "^{}"); strings.HasPrefix(tag, core.TagRef) && validSHA(sha) { // older servers name the commit of a signed one in a line of its own, after it
		for _, w := range want {
			if some, star := strings.CutSuffix(w, "*"); w == tag || star && strings.HasPrefix(tag, some) {
				l.Branches[tag] = sha
			}
		}
		return nil
	}
	branch, ok := strings.CutPrefix(name, headsPrefix)
	if !ok || !validSHA(sha) {
		return nil
	}
	if len(want) > 0 {
		for _, w := range want { // a prefix also matches longer names
			if w == branch {
				l.Branches[branch] = sha
			}
		}
		return nil
	}
	if len(l.Branches) >= maxBranches {
		return core.Conflict("too_many_branches", core.T("This repository has too many branches to list.", "Bu depoda listelenemeyecek kadar çok dal var."))
	}
	l.Branches[branch] = sha
	return nil
}

type pktKind int

const (
	pktData pktKind = iota
	pktFlush
	pktOther // delimiter or end of response
)

var errPkt = errors.New("not a Git answer")

// pktReader splits a Git answer into its length-prefixed lines (gitprotocol-common).
type pktReader struct {
	r   io.Reader
	buf []byte
}

// next returns one line without its newline. The slice is valid until the next call.
func (p *pktReader) next() ([]byte, pktKind, error) {
	var head [4]byte
	if _, err := io.ReadFull(p.r, head[:]); err != nil {
		return nil, 0, errPkt
	}
	var size [2]byte
	if _, err := hex.Decode(size[:], head[:]); err != nil {
		return nil, 0, errPkt
	}
	n := int(size[0])<<8 | int(size[1])
	switch {
	case n == 0:
		return nil, pktFlush, nil
	case n == 1 || n == 2:
		return nil, pktOther, nil
	case n < 4 || n > maxPktLine:
		return nil, 0, errPkt
	}
	if p.buf == nil {
		p.buf = make([]byte, maxPktLine)
	}
	line := p.buf[:n-4]
	if _, err := io.ReadFull(p.r, line); err != nil {
		return nil, 0, errPkt
	}
	return bytes.TrimSuffix(line, []byte("\n")), pktData, nil
}

func allowPrivateGit() bool { return os.Getenv("GOCKER_ALLOW_PRIVATE_GIT") == "1" }
