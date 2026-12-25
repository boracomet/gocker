package gitsrc

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// Git LFS keeps large files outside of the repository; in their place lies a small text that names them. Gocker asks
// for them itself (git-lfs, docs/api/batch.md), so the program git-lfs is not needed. What was downloaded once is kept
// for the next version: many Git servers count what is downloaded.

const (
	maxPointers   = 20_000
	maxLargeBytes = 2 << 30 // of one project, on top of what its repository may hold
	largeKept     = 2 << 30 // of all projects together
	largeAtOnce   = 4
	largePerAsk   = 100 // as git-lfs does
	lfsType       = "application/vnd.git-lfs+json"
	maxBatchBody  = 4 << 20
)

var (
	lfsPrefix = []byte("version https://git-lfs.github.com/spec/v1\n")
	lfsID     = lazyre.New(`^[0-9a-f]{64}$`)

	errLFSOdd = core.Conflict("lfs_unexpected", core.T(
		"The server of the large files gave an answer that Gocker does not understand.",
		"Büyük dosyaların sunucusu Gocker'ın anlamadığı bir yanıt verdi."))
	errLFSDown = core.Unavailable("lfs_unreachable", core.T(
		"The server of the large files does not answer properly right now.",
		"Büyük dosyaların sunucusu şu anda düzgün yanıt vermiyor."))
	errLFSAddress = core.Conflict("lfs_address", core.T(
		"The address in the file .lfsconfig must start with https:// and hold no “..”.",
		".lfsconfig dosyasındaki adres https:// ile başlamalı, içinde “..” olmamalı."))
	errLFSDamaged = core.Unavailable("lfs_damaged", core.T(
		"A large file did not arrive as it should be.", "Büyük bir dosya olması gerektiği gibi gelmedi."))
)

func errLFSRefused(said string) *core.Error {
	t := core.T("The server does not give out the large files of this project.", "Sunucu bu projenin büyük dosyalarını vermiyor.")
	if said != "" {
		t = core.Join(" ", t, core.Tf("It says: %s", "Söylediği: %s", said))
	}
	return core.Conflict("lfs_refused", t)
}

// pointer is a file that stands for a large one.
type pointer struct {
	name, oid string
	size      int64
}

func parsePointer(b []byte) (oid string, size int64, ok bool) {
	if !bytes.HasPrefix(b, lfsPrefix) {
		return "", 0, false
	}
	size = -1
	for line := range strings.Lines(string(b)) {
		key, value, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		switch key {
		case "oid":
			oid = strings.TrimPrefix(value, "sha256:")
		case "size":
			if n, err := strconv.ParseInt(value, 10, 64); err == nil {
				size = n
			}
		}
	}
	return oid, size, lfsID.MatchString(oid) && size >= 0
}

// pointersIn looks into the files that have the size of a pointer.
func pointersIn(dir string, names []string) (out []pointer) {
	for _, name := range names {
		native := filepath.Join(dir, filepath.FromSlash(name))
		if fi, err := os.Lstat(native); err != nil || !fi.Mode().IsRegular() || fi.Size() >= 1024 {
			continue
		}
		b, err := os.ReadFile(native)
		if err != nil {
			continue
		}
		if oid, size, ok := parsePointer(b); ok {
			out = append(out, pointer{name: name, oid: oid, size: size})
		}
	}
	return out
}

// largeFiles puts the large files of the project and its submodules in place.
func (g *gather) largeFiles(ctx context.Context) error {
	if core.IsCodeOnly(ctx) || !slices.ContainsFunc(g.pieces, func(p piece) bool { return len(p.note.pointers) > 0 }) {
		return nil
	}
	store, done, err := g.s.largeStore(g.top.ID)
	if err != nil {
		return errDiskWrite.With(err)
	}
	defer done()
	room := int64(maxLargeBytes)
	for _, p := range g.pieces {
		if len(p.note.pointers) == 0 {
			continue
		}
		id := sha256.Sum256([]byte(p.dir))
		mark := filepath.Join(store, workedBefore+hex.EncodeToString(id[:8]))
		_, never := os.Stat(mark)
		came, err := g.largeOf(ctx, p, store, &room)
		switch {
		case err == nil:
			if came {
				if err := os.WriteFile(mark, nil, 0o600); err != nil {
					return errDiskWrite.With(err)
				}
			}
		case errors.Is(ctx.Err(), context.Canceled):
			return ctx.Err()
		case passing(err) || never == nil:
			// Once they were there, an app would lose its pictures without a word: better no new version.
			return core.Unavailable("lfs_failed", core.Join(" ", core.T(
				"The large files of this project (Git LFS) could not be downloaded.", "Bu projenin büyük dosyaları (Git LFS) indirilemedi."), asText(err), core.T(
				"If the app does not need them, write “fetchexclude = *” below [lfs] in the file .lfsconfig.",
				"Uygulamanın onlara ihtiyacı yoksa .lfsconfig dosyasında [lfs] altına “fetchexclude = *” yazın."))).With(err)
		default:
			logWarn("large files left out", g.top.FullName, err)
			say(g.log, core.Join(" ", core.T(
				"Note: the large files of this project (Git LFS) are missing; small placeholder files are in their place.",
				"Not: bu projenin büyük dosyaları (Git LFS) eksik; yerlerinde küçük yer tutucu dosyalar var."), asText(err)))
		}
	}
	return nil
}

// workedBefore starts the name of an empty file which says that the large files of one part of a project were there.
const workedBefore = "had-"

// largeStore opens the folder where the large files of a repository are kept. Every repository has its own: else a
// project could name a file of another one and get it.
func (s *Service) largeStore(repoID string) (dir string, done func(), err error) {
	if s.largeDir == "" {
		dir, err = os.MkdirTemp("", "gocker-lfs-")
		return dir, func() { _ = os.RemoveAll(dir) }, err
	}
	s.largeUse.RLock()
	dir = filepath.Join(s.largeDir, repoID)
	if err = os.MkdirAll(dir, 0o700); err != nil {
		s.largeUse.RUnlock()
		return "", nil, err
	}
	return dir, func() {
		s.largeUse.RUnlock()
		s.tidyLarge(largeKept)
	}, nil
}

// tidyLarge removes the files that were not used for the longest time, until the others fit into limit.
func (s *Service) tidyLarge(limit int64) {
	if !s.largeUse.TryLock() {
		return // somebody is downloading: whoever is last tidies up
	}
	defer s.largeUse.Unlock()
	type kept struct {
		path string
		size int64
		at   time.Time
	}
	var list []kept
	var total int64
	remove := func(name string) bool {
		err := os.Remove(name)
		if err != nil {
			logWarn("large file not removed", name, err)
		}
		return err == nil
	}
	_ = filepath.WalkDir(s.largeDir, func(name string, d fs.DirEntry, err error) error {
		switch {
		case err != nil || d.IsDir() || strings.HasPrefix(d.Name(), workedBefore):
		case !lfsID.MatchString(d.Name()):
			remove(name) // left by a download that was interrupted
		default:
			if fi, err := d.Info(); err == nil {
				list, total = append(list, kept{name, fi.Size(), fi.ModTime()}), total+fi.Size()
			}
		}
		return nil
	})
	slices.SortFunc(list, func(a, b kept) int { return a.at.Compare(b.at) })
	for _, k := range list {
		if total <= limit {
			return
		}
		if remove(k.path) {
			total -= k.size
		}
	}
}

// forgetLarge removes what was kept for a repository.
func (s *Service) forgetLarge(repoID string) {
	if s.largeDir == "" || repoID == "" {
		return
	}
	if err := os.RemoveAll(filepath.Join(s.largeDir, repoID)); err != nil {
		logWarn("large files not removed", repoID, err)
	}
}

// largeOf puts the large files of one repository in place, the small ones first when there is not room for all. came
// tells whether there was any.
func (g *gather) largeOf(ctx context.Context, p piece, store string, room *int64) (came bool, err error) {
	conf, err := g.lfsConf(p)
	if err != nil {
		return false, err
	}
	want := map[string]int64{}
	var list []pointer
	for _, f := range p.note.pointers {
		if conf.wants(f.name) {
			list = append(list, f)
		}
	}
	slices.SortStableFunc(list, func(a, b pointer) int { return cmp.Compare(a.size, b.size) })
	var tooBig []string
	var missing []pointer
	var bytes int64
	for i, f := range list {
		if _, ok := want[f.oid]; ok {
			continue
		}
		if f.size > *room {
			for _, f := range list[i:] {
				if _, ok := want[f.oid]; !ok {
					tooBig = append(tooBig, f.name)
				}
			}
			break
		}
		*room -= f.size
		want[f.oid] = f.size
		at := filepath.Join(store, f.oid)
		if fi, err := os.Stat(at); err == nil && fi.Size() == f.size {
			now := time.Now()
			_ = os.Chtimes(at, now, now) // still in use
			continue
		}
		missing, bytes = append(missing, f), bytes+f.size
	}
	var lost map[string]bool
	if len(missing) > 0 {
		say(g.log, core.Tf("Downloading large files from Git LFS: %d (%s)", "Git LFS'ten büyük dosyalar indiriliyor: %d (%s)", len(missing), sizeText(bytes)))
		if lost, err = g.fetchLarge(ctx, p, conf, missing, store); err != nil {
			return false, err
		}
	}
	var gone []string
	for _, f := range list {
		if _, ok := want[f.oid]; !ok {
			continue
		}
		if lost[f.oid] {
			gone = append(gone, f.name)
			continue
		}
		if err := g.putLarge(path.Join(p.dir, f.name), filepath.Join(store, f.oid)); err != nil {
			return came, err
		}
		came = true
	}
	if len(gone) > 0 {
		say(g.log, core.Tf(
			"Note: the Git server does not have these large files (Git LFS): %s. Whoever added them has to send them with “git lfs push --all origin”.",
			"Not: Git sunucusunda şu büyük dosyalar (Git LFS) yok: %s. Onları ekleyen kişinin “git lfs push --all origin” ile göndermesi gerekir.", someNames(p.dir, gone)))
	}
	if len(tooBig) > 0 {
		say(g.log, core.Tf(
			"Note: these large files (Git LFS) are left out, because all of them together are more than 2 GB: %s",
			"Not: hepsi birlikte 2 GB'tan büyük olduğu için şu büyük dosyalar (Git LFS) alınmadı: %s", someNames(p.dir, tooBig)))
	}
	return came, nil
}

func someNames(dir string, names []string) string {
	text := ""
	for i, n := range names[:min(len(names), 5)] {
		if i > 0 {
			text += ", "
		}
		text += oneLine(path.Join(dir, n), 120)
	}
	if more := len(names) - 5; more > 0 {
		text += fmt.Sprintf(" (+%d)", more)
	}
	return text
}

func sizeText(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d KB", (n+1023)/1024)
}

// putLarge replaces a pointer by its file. It keeps the rights of the pointer.
func (g *gather) putLarge(name, from string) error {
	name = filepath.FromSlash(name)
	if fi, err := g.root.Lstat(name); err != nil || !fi.Mode().IsRegular() {
		return errDiskWrite.With(errors.Join(errors.New("the pointer is not there any more"), err))
	}
	in, err := os.Open(from)
	if err != nil {
		return errDiskWrite.With(err)
	}
	defer in.Close()
	out, err := g.root.OpenFile(name, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return errDiskWrite.With(err)
	}
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Close()); err != nil {
		return errDiskWrite.With(err)
	}
	return nil
}

// lfsConf is what a project says about its large files in .lfsconfig.
type lfsConf struct {
	url              string
	include, exclude []string
}

func (g *gather) lfsConf(p piece) (c lfsConf, err error) {
	text, err := g.text(path.Join(p.dir, ".lfsconfig"))
	if err != nil {
		return c, err
	}
	split := func(s string) (out []string) {
		for one := range strings.SplitSeq(s, ",") {
			if one = strings.TrimSpace(one); one != "" {
				out = append(out, one)
			}
		}
		return out
	}
	remote := ""
	for _, v := range parseConf(text) {
		switch v.section + "." + v.key {
		case "lfs.url":
			c.url = v.value
		case "lfs.fetchinclude":
			c.include = split(v.value)
		case "lfs.fetchexclude":
			c.exclude = split(v.value)
		case "remote.lfsurl":
			if v.name == "origin" {
				remote = v.value
			}
		}
	}
	c.url = cmp.Or(c.url, remote)
	return c, nil
}

func (c lfsConf) wants(name string) bool {
	match := func(p string) bool { return lfsMatch(p, name) }
	return (len(c.include) == 0 || slices.ContainsFunc(c.include, match)) && !slices.ContainsFunc(c.exclude, match)
}

// lfsMatch compares as .gitignore does: a pattern without a slash fits a file or folder at any depth, and a folder
// stands for everything in it.
func lfsMatch(pattern, name string) bool {
	parts := strings.Split(strings.Trim(pattern, "/"), "/")
	if len(parts) == 1 && !strings.HasPrefix(pattern, "/") {
		parts = []string{"**", parts[0]}
	}
	return matchParts(parts, strings.Split(name, "/"))
}

func matchParts(pattern, name []string) bool {
	if len(pattern) == 0 {
		return true // the rest lies in the folder that was meant
	}
	if pattern[0] == "**" {
		if len(pattern) == 1 {
			return true
		}
		for i := range name {
			if matchParts(pattern[1:], name[i:]) {
				return true
			}
		}
		return false
	}
	if len(name) == 0 {
		return false
	}
	ok, _ := path.Match(pattern[0], name[0])
	return ok && matchParts(pattern[1:], name[1:])
}

// lfsServer is where the large files of a repository are asked for.
type lfsServer struct {
	url    string
	header map[string]string // shows who asks
}

// lfsFor finds the server. The access to the repository is only shown to its own server, below its own address.
func (g *gather) lfsFor(ctx context.Context, p piece, conf lfsConf) (l lfsServer, err error) {
	if conf.url != "" {
		u, err := url.Parse(conf.url)
		// With ".." an address that looks like ours could end at another repository, and take our access there.
		if err != nil || u.Scheme != "https" || u.Host == "" || slices.Contains(strings.Split(u.Path, "/"), "..") {
			return l, errLFSAddress
		}
		u.User, u.Fragment = nil, ""
		l.url = strings.TrimRight(u.String(), "/")
	} else if isSSH(p.url) {
		if l, err = p.git.lfsOverSSH(ctx, p.url); err == nil {
			return l, nil
		}
		if ctx.Err() != nil {
			return l, ctx.Err()
		}
		a, aerr := overHTTPS(p.url)
		if aerr != nil {
			return l, err
		}
		return lfsServer{url: strings.TrimSuffix(a.URL, ".git") + ".git/info/lfs"}, nil
	}
	own := strings.TrimSuffix(p.url, ".git")
	if l.url == "" {
		l.url = own + ".git/info/lfs"
	}
	if !strings.HasPrefix(l.url, own+".git/") && !strings.HasPrefix(l.url, own+"/") {
		return l, nil
	}
	switch {
	case p.token != "":
		l.header = map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+p.token))}
	case p.github == "" && p.git.secret != "":
		l.header = map[string]string{"Authorization": p.git.header()}
	}
	return l, nil
}

// lfsOverSSH asks a server where the large files of a repository are, and for a password that works for a while.
func (g *gitHost) lfsOverSSH(ctx context.Context, repoURL string) (l lfsServer, err error) {
	p, ok := splitSSH(repoURL)
	if !ok || strings.Contains(p.path, "'") {
		return l, errModuleAddress
	}
	c, err := g.dialSSH(ctx, p, g.allowPrivate)
	if err != nil {
		return l, err
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(ctx, hostTimeout)
	defer cancel()
	defer context.AfterFunc(ctx, func() { _ = c.Close() })()
	sess, err := c.NewSession()
	if err != nil {
		return l, err
	}
	defer sess.Close()
	var out, errs capped
	sess.Stdout, sess.Stderr = &out, &errs
	if err := sess.Run("git-lfs-authenticate '" + p.path + "' download"); err != nil {
		return l, fmt.Errorf("git-lfs-authenticate: %w: %s", err, oneLine(errs.String(), 200))
	}
	var in struct {
		Href   string
		Header map[string]string
	}
	if err := json.Unmarshal([]byte(out.String()), &in); err != nil {
		return l, fmt.Errorf("git-lfs-authenticate: %w", err)
	}
	if !strings.HasPrefix(in.Href, "https://") {
		return l, errors.New("git-lfs-authenticate names no encrypted address")
	}
	return lfsServer{url: strings.TrimRight(in.Href, "/"), header: in.Header}, nil
}

// lfsObject is what the server says about one file.
type lfsObject struct {
	OID           string `json:"oid"`
	Size          int64  `json:"size"`
	Authenticated bool   `json:"authenticated"`
	Actions       struct {
		Download *struct {
			Href   string            `json:"href"`
			Header map[string]string `json:"header"`
		} `json:"download"`
	} `json:"actions"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// fetchLarge downloads files into the store. lost are the ones that the server does not have.
func (g *gather) fetchLarge(ctx context.Context, p piece, conf lfsConf, files []pointer, store string) (lost map[string]bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, downloadTime)
	defer cancel()
	from, err := g.lfsFor(ctx, p, conf)
	if err != nil {
		return nil, err
	}
	lost = map[string]bool{}
	for part := range slices.Chunk(files, largePerAsk) { // the addresses in an answer do not work for long
		answer, err := g.askLarge(ctx, from, part)
		if err != nil {
			return nil, err
		}
		var (
			wait  sync.WaitGroup
			mu    sync.Mutex
			first error
		)
		slots := make(chan struct{}, largeAtOnce)
		for _, f := range part {
			i := slices.IndexFunc(answer, func(o lfsObject) bool { return o.OID == f.oid })
			if i < 0 || answer[i].Error != nil || answer[i].Actions.Download == nil {
				if i >= 0 && answer[i].Error != nil && answer[i].Error.Code >= 500 {
					err = errLFSDown.With(errors.New(oneLine(answer[i].Error.Message, 200)))
					break
				}
				mu.Lock()
				lost[f.oid] = true
				mu.Unlock()
				continue
			}
			slots <- struct{}{}
			wait.Go(func() {
				defer func() { <-slots }()
				if ctx.Err() != nil {
					return
				}
				gone, err := g.loadLarge(ctx, from, answer[i], f, store)
				mu.Lock()
				defer mu.Unlock()
				if gone {
					lost[f.oid] = true
				} else if err != nil && first == nil {
					first = err
					cancel()
				}
			})
		}
		wait.Wait()
		if err := cmp.Or(first, err); err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, errLFSDown.With(err)
		}
	}
	return lost, nil
}

// askLarge asks where the files are.
func (g *gather) askLarge(ctx context.Context, from lfsServer, files []pointer) ([]lfsObject, error) {
	type object struct {
		OID  string `json:"oid"`
		Size int64  `json:"size"`
	}
	in := struct {
		Operation string   `json:"operation"`
		Transfers []string `json:"transfers"`
		Objects   []object `json:"objects"`
		Hash      string   `json:"hash_algo"`
	}{Operation: "download", Transfers: []string{"basic"}, Hash: "sha256"}
	for _, f := range files {
		in.Objects = append(in.Objects, object{f.oid, f.size})
	}
	body, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, from.url+"/objects/batch", bytes.NewReader(body))
	if err != nil {
		return nil, errLFSOdd.With(err)
	}
	setHeaders(r, from.header)
	r.Header.Set("Accept", lfsType)
	r.Header.Set("Content-Type", lfsType)
	resp, err := g.s.git.client.Do(r)
	if err != nil {
		return nil, lfsDown(ctx, r, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBatchBody))
	if err != nil {
		return nil, lfsDown(ctx, r, err)
	}
	if resp.StatusCode != http.StatusOK {
		var said struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &said)
		err := fmt.Errorf("status %d from %s: %s", resp.StatusCode, r.URL.Host, oneLine(said.Message, 200))
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 && resp.StatusCode != http.StatusNotImplemented && resp.StatusCode != http.StatusInsufficientStorage {
			return nil, errLFSDown.With(err)
		}
		return nil, errLFSRefused(oneLine(said.Message, 200)).With(err)
	}
	var out struct {
		Transfer string      `json:"transfer"`
		Objects  []lfsObject `json:"objects"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, errLFSOdd.With(err)
	}
	if out.Transfer != "" && out.Transfer != "basic" {
		return nil, errLFSOdd.With(errors.New("transfer " + oneLine(out.Transfer, 40)))
	}
	return out.Objects, nil
}

func setHeaders(r *http.Request, h map[string]string) {
	r.Header.Set("User-Agent", "git-lfs/3 (gocker)")
	for k, v := range h {
		switch http.CanonicalHeaderKey(k) {
		case "Host", "Content-Length", "Transfer-Encoding", "Connection":
		default:
			r.Header.Set(k, v)
		}
	}
}

func lfsDown(ctx context.Context, r *http.Request, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	return hostError(r.URL.Hostname(), withoutURL(err)) // addresses of downloads hold a password
}

// loadLarge downloads one file into the store and compares it with its number.
func (g *gather) loadLarge(ctx context.Context, from lfsServer, o lfsObject, f pointer, store string) (gone bool, err error) {
	quietly, cancel := context.WithCancel(ctx)
	defer cancel()
	r, err := http.NewRequestWithContext(quietly, http.MethodGet, o.Actions.Download.Href, nil)
	if err != nil || r.URL.Scheme != "https" || r.URL.User != nil {
		return false, errLFSOdd.With(errors.New("no encrypted address for a file"))
	}
	setHeaders(r, o.Actions.Download.Header)
	if !o.Authenticated && r.Header.Get("Authorization") == "" && originOf(r.URL.String()) == originOf(from.url) {
		if a := from.header["Authorization"]; a != "" {
			r.Header.Set("Authorization", a)
		}
	}
	quiet := time.AfterFunc(stallTime, cancel)
	defer quiet.Stop()
	client := http.Client{Transport: g.s.git.client.Transport, CheckRedirect: keepToServer}
	resp, err := client.Do(r)
	if err != nil && quietly.Err() != nil && ctx.Err() == nil {
		return false, errLFSDown.With(errors.New("no answer for a minute"))
	} else if err != nil {
		return false, lfsDown(ctx, r, err)
	}
	defer resp.Body.Close()
	switch st := resp.StatusCode; {
	case st == http.StatusNotFound || st == http.StatusGone:
		return true, nil
	case st == http.StatusTooManyRequests || st >= 500:
		return false, errLFSDown.With(fmt.Errorf("status %d from %s", st, r.URL.Host))
	case st != http.StatusOK:
		return false, errLFSRefused("").With(fmt.Errorf("status %d from %s", st, r.URL.Host))
	}
	tmp, err := os.CreateTemp(store, "part-")
	if err != nil {
		return false, errDiskWrite.With(err)
	}
	defer os.Remove(tmp.Name()) // nothing is there any more when it worked
	sum, src := sha256.New(), &readErr{r: io.LimitReader(&alive{r: resp.Body, t: quiet}, f.size+1)}
	n, err := io.Copy(io.MultiWriter(tmp, sum), src)
	if err == nil {
		err = tmp.Sync() // later only its size is looked at
	}
	err = errors.Join(err, tmp.Close())
	switch {
	case src.err != nil:
		return false, errLFSDown.With(src.err)
	case err != nil:
		return false, errDiskWrite.With(err)
	case n != f.size || hex.EncodeToString(sum.Sum(nil)) != f.oid:
		return false, errLFSDamaged.With(fmt.Errorf("%s: %d bytes instead of %d, or other ones", f.oid, n, f.size))
	}
	if err := os.Rename(tmp.Name(), filepath.Join(store, f.oid)); err != nil {
		return false, errDiskWrite.With(err)
	}
	return false, nil
}

// keepToServer follows a redirect, which is usual here, but shows no password to another server.
func keepToServer(r *http.Request, via []*http.Request) error {
	if len(via) > 5 || r.URL.Scheme != "https" || r.URL.User != nil {
		return errors.New("unexpected redirect")
	}
	if r.URL.Host != via[0].URL.Host {
		r.Header = http.Header{"User-Agent": r.Header["User-Agent"]}
	}
	return nil
}
