package gitsrc

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// Repositories can also be read over SSH, with a key that Gocker makes for one repository ("deploy key"). No ssh
// program is needed: Gocker speaks to the server itself, and git gets this very program to call in its place.

const (
	sshUploadPack = "git-upload-pack "
	sshHelperEnv  = "GOCKER_GIT_SSH"
)

var (
	sshShort = lazyre.New(`^([A-Za-z0-9_][A-Za-z0-9._-]{0,63})@([^:/\[\]@]+|\[[0-9A-Fa-f:.]+\]):([^/].*)$`) // git@host:owner/name.git
	sshName  = lazyre.New(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}$`)
)

func isSSH(address string) bool { return !strings.HasPrefix(address, "https://") }

// sshPlace is where a repository lies on an SSH server.
type sshPlace struct{ user, host, port, path string }

func (p sshPlace) addr() string { return net.JoinHostPort(p.host, p.port) }

// splitSSH reads both ways to write such an address, the way git does.
func splitSSH(address string) (p sshPlace, ok bool) {
	if m := sshShort.FindStringSubmatch(address); m != nil {
		return sshPlace{m[1], strings.Trim(m[2], "[]"), "22", m[3]}, true
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "ssh" || u.Host == "" || u.Path == "" || u.RawQuery != "" || u.Fragment != "" {
		return p, false
	}
	p = sshPlace{"git", u.Hostname(), cmp.Or(u.Port(), "22"), u.Path}
	if u.User != nil {
		if _, has := u.User.Password(); has || !sshName.MatchString(u.User.Username()) {
			return p, false
		}
		p.user = u.User.Username()
	}
	return p, true
}

// parseSSH checks and normalises the SSH address of a repository.
func parseSSH(raw string) (address, bool) {
	p, ok := splitSSH(raw)
	if !ok {
		return address{}, false
	}
	host, ok := cleanHost(p.host, p.port)
	if !ok {
		return address{}, false
	}
	host = strings.TrimSuffix(host, ":22")
	path := strings.TrimRight(p.path, "/")
	for _, s := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if s == "" || s == "." || s == ".." || s[0] == '-' || strings.ContainsAny(s, `\'"`) || hasControl(s) {
			return address{}, false
		}
	}
	a := address{Provider: providerGit, FullName: strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(path, "/"), "~/"), ".git")}
	if a.FullName == "" {
		return address{}, false
	}
	if a.URL = p.user + "@" + host + ":" + path; strings.HasPrefix(raw, "ssh://") {
		a.URL = "ssh://" + p.user + "@" + host + (&url.URL{Path: path}).EscapedPath()
	}
	return a, true
}

// newDeployKey makes a key for one repository. The public half is what people add on the server.
func newDeployKey() (private, public string, err error) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	block, err := ssh.MarshalPrivateKey(key, "gocker")
	if err != nil {
		return "", "", err
	}
	line, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(block)), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(line))) + " gocker", nil
}

func hostKeyLine(k ssh.PublicKey) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

// fingerprint is the short form of a host key, as the sites of Git servers show it.
func fingerprint(line string) string {
	k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return ""
	}
	return ssh.FingerprintSHA256(k)
}

var errHostChanged = core.Conflict("git_host_changed", core.T(
	"This Git server shows another identity than before. Gocker reads nothing from it until somebody has checked this: open the repository here and trust the new identity only if the server was really set up again.",
	"Bu Git sunucusu eskisinden farklı bir kimlik gösteriyor. Biri kontrol edene kadar Gocker oradan hiçbir şey okumaz: depoyu burada açın ve yalnızca sunucu gerçekten yeniden kurulduysa yeni kimliğe güvenin."))

// dialSSH opens a connection and shows the key. Only a server that is known already gets that far.
func (a access) dialSSH(ctx context.Context, p sshPlace, allowPrivate bool) (*ssh.Client, error) {
	signer, err := ssh.ParsePrivateKey([]byte(a.key))
	if err != nil {
		return nil, errKeyUnreadable.With(err)
	}
	conf := &ssh.ClientConfig{User: p.user, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, ClientVersion: "SSH-2.0-Gocker"}
	if a.met == nil {
		known, _, _, _, err := ssh.ParseAuthorizedKey([]byte(a.hostKey))
		if err != nil {
			return nil, errHostChanged.With(err)
		}
		conf.HostKeyAlgorithms = []string{known.Type()}
		if known.Type() == ssh.KeyAlgoRSA { // one kind of key, several ways to sign with it
			conf.HostKeyAlgorithms = []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
		}
		conf.HostKeyCallback = func(_ string, _ net.Addr, got ssh.PublicKey) error {
			if !bytes.Equal(got.Marshal(), known.Marshal()) {
				return errHostChanged
			}
			return nil
		}
	} else {
		conf.HostKeyCallback = func(_ string, _ net.Addr, got ssh.PublicKey) error { *a.met = hostKeyLine(got); return nil }
	}
	ctx, cancel := context.WithTimeout(ctx, hostTimeout)
	defer cancel()
	conn, err := guardedDialer(allowPrivate).DialContext(ctx, "tcp", p.addr())
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	c, chans, reqs, err := ssh.NewClientConn(conn, p.addr(), conf)
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		_ = conn.Close()
		return nil, sshProblem(err)
	}
	return ssh.NewClient(c, chans, reqs), nil
}

func sshProblem(err error) error {
	switch text := err.Error(); {
	case strings.Contains(text, "no common algorithm for host key"): // the server lost the key we know
		return errHostChanged.With(err)
	case strings.Contains(text, "unable to authenticate"):
		return errKeyRefused.With(err)
	}
	return err
}

// askRefsSSH is askRefs for an address that is reached over SSH.
func (g *gitHost) askRefsSSH(ctx context.Context, repoURL string, want []string) (refList, error) {
	p, ok := splitSSH(repoURL)
	if !ok {
		return refList{}, errNotGit("no SSH address")
	}
	c, err := g.dialSSH(ctx, p, g.allowPrivate)
	if err != nil {
		return refList{}, err
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(ctx, hostTimeout)
	defer cancel()
	defer context.AfterFunc(ctx, func() { _ = c.Close() })()
	sess, err := c.NewSession()
	if err != nil {
		return refList{}, err
	}
	defer sess.Close()
	var said capped
	sess.Stderr = &said
	in, err := sess.StdinPipe()
	if err != nil {
		return refList{}, err
	}
	out, err := sess.StdoutPipe()
	if err != nil {
		return refList{}, err
	}
	_ = sess.Setenv("GIT_PROTOCOL", "version=2") // a server that refuses this gives the older answer
	if err := sess.Start(sshUploadPack + "'" + p.path + "'"); err != nil {
		return refList{}, err
	}
	l, err := readRefs(out, in, want)
	if err != nil {
		if ctx.Err() != nil {
			return refList{}, ctx.Err()
		}
		_, _ = io.WriteString(in, "0000")
		_ = in.Close()
		_ = sess.Wait() // for the rest of what it says
		if text := oneLine(said.String(), 200); text != "" {
			err = errKeyRefused.With(errors.New(text))
		}
		return refList{}, err
	}
	_, _ = io.WriteString(in, "0000") // that was all
	l.URL = repoURL
	return l, nil
}

// readRefs talks to git-upload-pack directly, as over SSH.
func readRefs(out io.Reader, in io.Writer, want []string) (refList, error) {
	l := refList{Branches: map[string]string{}}
	p := &pktReader{r: io.LimitReader(out, maxRefsBody)}
	line, kind, err := p.next()
	if err != nil {
		return l, errNotGit(err.Error())
	}
	if kind == pktData && string(line) == "version 2" {
		format, err := readCaps(p)
		if err != nil {
			return l, errNotGit(err.Error())
		}
		if _, err := in.Write(askLsRefs(format, want)); err != nil {
			return l, err
		}
		return l, l.readLsRefs(p, want)
	}
	if kind == pktData && string(line) == "version 1" {
		if line, kind, err = p.next(); err != nil {
			return l, errNotGit(err.Error())
		}
	}
	return l, l.readAdvertisement(p, line, kind, want)
}

// helper is what the stand-in for ssh needs to know. It gets it in its environment, which only programs of the same
// user can read, and never in a file.
type helper struct {
	User    string `json:"user"`
	Host    string `json:"host"`
	Port    string `json:"port"`
	Key     string `json:"key"`
	HostKey string `json:"hostKey"`
	Private bool   `json:"private"`
}

func (g *gitHost) sshEnv(p sshPlace) ([]string, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(helper{p.user, p.host, p.port, g.key, g.hostKey, g.allowPrivate})
	return []string{"GIT_ALLOW_PROTOCOL=ssh", "GIT_SSH=" + self, "GIT_SSH_VARIANT=ssh", sshHelperEnv + "=" + string(b)}, err
}

// SSHHelper does the work of the ssh program when git calls this program for that. main asks it first.
func SSHHelper() (code int, called bool) {
	raw := os.Getenv(sshHelperEnv)
	if raw == "" {
		return 0, false
	}
	var h helper
	if err := json.Unmarshal([]byte(raw), &h); err != nil {
		fmt.Fprintln(os.Stderr, "gocker: this is only for git")
		return 128, true
	}
	if err := h.run(os.Args[len(os.Args)-1]); err != nil {
		var exit *ssh.ExitError
		if errors.As(err, &exit) {
			return exit.ExitStatus(), true
		}
		fmt.Fprintln(os.Stderr, "gocker:", err)
		return 128, true
	}
	return 0, true
}

func (h helper) run(command string) error {
	if !strings.HasPrefix(command, sshUploadPack) {
		return errors.New("only reading is allowed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	c, err := access{key: h.Key, hostKey: h.HostKey}.dialSSH(ctx, sshPlace{h.User, h.Host, h.Port, ""}, h.Private)
	if err != nil {
		return err
	}
	defer c.Close()
	defer context.AfterFunc(ctx, func() { _ = c.Close() })()
	sess, err := c.NewSession()
	if err != nil {
		return err
	}
	if v := os.Getenv("GIT_PROTOCOL"); v != "" {
		_ = sess.Setenv("GIT_PROTOCOL", v)
	}
	sess.Stdout, sess.Stderr = os.Stdout, os.Stderr
	in, err := sess.StdinPipe()
	if err != nil {
		return err
	}
	if err := sess.Start(command); err != nil {
		return err
	}
	go func() { // not waited for: git keeps its end open until this program ends
		_, _ = io.Copy(in, os.Stdin)
		_ = in.Close()
	}()
	quiet := time.NewTicker(30 * time.Second)
	defer quiet.Stop()
	go func() { // notices a server that went away
		for range quiet.C {
			if _, _, err := c.SendRequest("keepalive@openssh.com", true, nil); err != nil {
				return
			}
		}
	}()
	return sess.Wait()
}
