package gitsrc

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// asGitHub lets the server of gitServer stand for github.com, for Gocker's own requests and for the program git.
func asGitHub(t *testing.T, g *gitHost, address string) {
	t.Helper()
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	next := g.client.Transport
	g.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "github.com" {
			t.Errorf("a request to %s", r.URL.Host)
		}
		to := r.Clone(r.Context())
		to.URL.Host, to.Host = u.Host, u.Host
		resp, err := next.RoundTrip(to)
		if err == nil {
			resp.Request = r
		}
		return resp, err
	})
	g.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	g.env = append(g.env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=url.https://"+u.Host+"/.insteadOf", "GIT_CONFIG_VALUE_0=https://github.com/")
}

// usedUp makes the API of GitHub answer that this address has asked enough for an hour.
func (f *fakeGitHub) usedUp() {
	f.set(func() {
		f.override = func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", "9999999999")
			w.WriteHeader(403)
			_, _ = io.WriteString(w, `{"message":"API rate limit exceeded"}`)
			return true
		}
	})
}

func (f *fakeGitHub) asked() (n int) { f.set(func() { n = len(f.calls) }); return n }

func (b *bench) public(name string) string {
	b.t.Helper()
	var out struct{ Item repoView }
	if c := b.call("POST", "/repos", `{"cloneUrl":"https://github.com/`+name+`"}`, &out); c != 200 || out.Item.Provider != providerGitHub || out.Item.AccountID != "" {
		b.t.Fatalf("%d %+v", c, out)
	}
	return out.Item.ID
}

// With git nothing about a public repository needs the API, so it does not matter that the hour is used up.
func TestPublicGitHubNeedsNoAPI(t *testing.T) {
	g, addr, root, commits, run := gitServer(t)
	b := newBench(t)
	b.s.git = g
	asGitHub(t, g, addr)
	b.gh.usedUp()
	b.s.detect = func(_ context.Context, dir, _ string) (Detected, error) {
		return Detected{Label: read(t, dir, "file.txt")}, nil
	}
	ctx, id := context.Background(), b.public("acme/blog")
	work, bare := filepath.Join(root, "work"), filepath.Join(root, "acme", "blog.git")

	var log bytes.Buffer
	dir := t.TempDir()
	if c, err := b.s.Checkout(ctx, id, "main", "", dir, &log); err != nil || c.SHA != commits[2] || c.Message != "version three" || c.Author != "Ada" || read(t, dir, "file.txt") != "three" {
		t.Errorf("%+v, %v\n%s", c, err, &log)
	}
	dir = t.TempDir()
	if c, err := b.s.Checkout(ctx, id, "main", commits[0], dir, nil); err != nil || c.Message != "version one" || read(t, dir, "file.txt") != "one" {
		t.Errorf("an older version: %+v, %v", c, err)
	}
	if _, err := b.s.Checkout(ctx, id, "main", shaA, t.TempDir(), nil); code(err) != "commit_not_on_branch" {
		t.Errorf("a commit of somebody else: %v", err)
	}
	if _, err := b.s.Checkout(ctx, id, "none", "", t.TempDir(), nil); code(err) != "branch_not_found" {
		t.Errorf("no such branch: %v", err)
	}
	var seen Detected
	if c := b.call("GET", "/repos/"+id+"/inspect", "", &seen); c != 200 || seen.Label != "three" {
		t.Errorf("inspect: %d %+v", c, seen)
	}

	// A push with a submodule: noticed, listed and downloaded with the commit that the project names.
	run("clone", "-q", "--bare", bare, filepath.Join(root, "acme", "lib.git"))
	b.app("app_1", id, "main", true, core.StateRunning)
	b.round()
	if err := os.WriteFile(filepath.Join(work, ".gitmodules"), []byte("[submodule \"l\"]\npath = lib\nurl = git@github.com:acme/lib.git\n[submodule \"x\"]\npath = gone\nurl = ../nothing.git\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("-C", work, "add", "-A")
	run("-C", work, "update-index", "--add", "--cacheinfo", "160000,"+commits[1]+",lib", "--cacheinfo", "160000,"+commits[1]+",gone")
	run("-C", work, "commit", "-q", "-m", "parts")
	run("-C", work, "push", "-q", bare, "main", "main:next")
	now := run("-C", work, "rev-parse", "HEAD")
	b.rounds(1)
	if got := b.dep.list(); len(got) != 1 || got[0].CommitSHA != now {
		t.Errorf("deployed %+v", got)
	}
	var list struct {
		Items         []branchView
		DefaultBranch string
	}
	if c := b.call("GET", "/repos/"+id+"/branches", "", &list); c != 200 || len(list.Items) != 2 || list.Items[0] != (branchView{"main", now}) || list.DefaultBranch != "main" {
		t.Errorf("%d %+v", c, list)
	}
	log.Reset()
	dir = t.TempDir()
	if _, err := b.s.Checkout(ctx, id, "main", now, dir, &log); err != nil || read(t, dir, "lib", "file.txt") != "two" || !strings.Contains(log.String(), "“gone” stays empty") {
		t.Errorf("%v\n%s", err, &log)
	}
	if n := b.gh.asked(); n != 0 {
		t.Errorf("the API was asked %d times", n)
	}
}

// gitThat is the program git, except for what the shell pattern and commands in special do.
func gitThat(t *testing.T, special string) string {
	t.Helper()
	bin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	p := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(p, []byte("#!/bin/sh\ncase \" $* \" in\n"+special+"\nesac\nexec '"+bin+"' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// The way back to an older version can be longer than Gocker downloads. The version itself still fits.
func TestPublicGitHubWithALongHistory(t *testing.T) {
	g, addr, _, commits, _ := gitServerBehind(t, func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.Contains(r.URL.Path, "/archive/") {
			return false
		}
		_, _ = w.Write(archive(t, file{name: "r/file.txt", body: "one"}))
		return true
	})
	b := newBench(t)
	b.s.git = g
	asGitHub(t, g, addr)
	id := b.public("acme/blog")
	huge := gitThat(t, `*" --depth=200 "*) dd if=/dev/zero of="$GIT_DIR/objects/pack/tmp" bs=1 count=1 seek=1100000000 2>/dev/null; exec sleep 60;;`)
	g.findGit = func() (string, error) { return huge, nil }
	if err := b.s.firstHead(t.Context(), id, "main", commits[0]); err != nil { // it was the newest a moment ago
		t.Fatal(err)
	}
	b.gh.usedUp()
	dir := t.TempDir()
	if c, err := b.s.Checkout(t.Context(), id, "main", commits[0], dir, nil); err != nil || c.SHA != commits[0] || read(t, dir, "file.txt") != "one" {
		t.Errorf("%+v, %v", c, err)
	}
	if list, _ := os.ReadDir(dir); len(list) != 1 {
		t.Errorf("the folder holds %v", list)
	}
}

// Machines without git got public code before, and still do.
func TestPublicGitHubWithoutTheProgramGit(t *testing.T) {
	files := map[string][]byte{}
	g, addr, _, commits, _ := gitServerBehind(t, func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.Contains(r.URL.Path, "/archive/") {
			return false
		}
		if body, ok := files[r.URL.Path]; ok {
			_, _ = w.Write(body)
		} else {
			w.WriteHeader(404)
		}
		return true
	})
	for i, text := range []string{"one", "two", "three"} {
		files["/acme/blog/archive/"+commits[i]+".tar.gz"] = archive(t, file{name: "r/file.txt", body: text})
	}
	b := newBench(t)
	b.s.git = g
	asGitHub(t, g, addr)
	ctx, id := context.Background(), b.public("acme/blog")
	broken := gitThat(t, `*) echo x > "$GIT_WORK_TREE/junk"; exit 1;;`)
	noFetch := gitThat(t, `*" fetch "*) echo x > "$GIT_WORK_TREE/junk"; exit 1;;`)
	for name, find := range map[string]func() (string, error){
		"no git":     func() (string, error) { return "", errGitMissing },
		"broken git": func() (string, error) { return broken, nil },
		"no fetch":   func() (string, error) { return noFetch, nil },
	} {
		g.findGit = find
		b.gh.set(func() { b.gh.override = nil })
		b.s.gh.pauseUntil("", b.now(), nil)
		b.exec(`DELETE FROM repo_heads WHERE repo_id=?`, id)
		var log bytes.Buffer
		dir := t.TempDir()
		if c, err := b.s.Checkout(ctx, id, "main", "", dir, &log); err != nil || c.SHA != commits[2] || c.Message != "Fix the door" || read(t, dir, "file.txt") != "three" {
			t.Errorf("%s: %+v, %v", name, c, err)
		}
		if list, _ := os.ReadDir(dir); len(list) != 1 {
			t.Errorf("%s: the folder holds %v", name, list)
		}
		// Noted, so that a push during the download is seen as a change.
		if known, err := b.s.heads(ctx, id); err != nil || known["main"] != commits[2] {
			t.Errorf("%s: %v, %v", name, known, err)
		}
		// Only the words of the commit are missing when the hour is used up.
		b.gh.usedUp()
		dir = t.TempDir()
		if c, err := b.s.Checkout(ctx, id, "main", commits[2], dir, nil); err != nil || c != (core.Commit{SHA: commits[2]}) || read(t, dir, "file.txt") != "three" {
			t.Errorf("%s, no API: %+v, %v", name, c, err)
		}
		// Whether an older one belongs to the branch is only known to the API then.
		if _, err := b.s.Checkout(ctx, id, "main", commits[0], t.TempDir(), nil); code(err) != "github_rate_limited" {
			t.Errorf("%s, older: %v", name, err)
		}
		if _, err := b.s.Checkout(ctx, id, "none", "", t.TempDir(), nil); code(err) != "branch_not_found" {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Except for the one that was the newest when the deployment was asked for.
	b.exec(`UPDATE repo_heads SET sha=? WHERE repo_id=?`, commits[1], id)
	dir := t.TempDir()
	if c, err := b.s.Checkout(ctx, id, "main", commits[1], dir, nil); err != nil || c.SHA != commits[1] || read(t, dir, "file.txt") != "two" {
		t.Errorf("%+v, %v", c, err)
	}
	delete(files, "/acme/blog/archive/"+commits[1]+".tar.gz")
	if _, err := b.s.Checkout(ctx, id, "main", commits[1], t.TempDir(), nil); code(err) != "commit_not_on_branch" {
		t.Errorf("an archive that is not there: %v", err)
	}
}

func TestPublicSubmodulesWithoutTheProgramGit(t *testing.T) {
	files := map[string][]byte{}
	g, addr, root, commits, run := gitServerBehind(t, func(w http.ResponseWriter, r *http.Request) bool {
		body, ok := files[r.URL.Path]
		if ok {
			_, _ = w.Write(body)
		}
		return ok
	})
	run("clone", "-q", "--bare", filepath.Join(root, "acme", "blog.git"), filepath.Join(root, "acme", "lib.git"))
	files["/acme/blog/archive/"+commits[2]+".tar.gz"] = archive(t, file{name: "r/.gitmodules", body: "[submodule \"l\"]\npath = lib\nurl = ../lib.git\n"})
	files["/acme/lib/archive/"+commits[0]+".tar.gz"] = archive(t, file{name: "r/lib.txt", body: "lib"})
	b := newBench(t)
	b.s.git = g
	asGitHub(t, g, addr)
	g.findGit = func() (string, error) { return "", errGitMissing }
	b.gh.set(func() {
		b.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/repos/acme/blog/contents/lib" {
				return false
			}
			_, _ = io.WriteString(w, `{"type":"submodule","sha":"`+commits[0]+`"}`)
			return true
		}
	})
	id, dir := b.public("acme/blog"), t.TempDir()
	if _, err := b.s.Checkout(t.Context(), id, "main", "", dir, nil); err != nil || read(t, dir, "lib", "lib.txt") != "lib" {
		t.Error(err)
	}
	// What a git that broke off has left behind is gone.
	noFetch := gitThat(t, `*" fetch "*) echo x > "$GIT_WORK_TREE/junk"; exit 1;;`)
	g.findGit = func() (string, error) { return noFetch, nil }
	dir = t.TempDir()
	if _, err := b.s.Checkout(t.Context(), id, "main", "", dir, nil); err != nil {
		t.Error(err)
	}
	if list, _ := os.ReadDir(filepath.Join(dir, "lib")); len(list) != 1 || list[0].Name() != "lib.txt" {
		t.Errorf("the folder of the submodule holds %v", list)
	}
	// Better no new version than one with an empty folder that nobody hears of.
	b.gh.usedUp()
	if _, err := b.s.Checkout(t.Context(), id, "main", "", t.TempDir(), nil); code(err) != "submodule_failed" {
		t.Errorf("%v", err)
	}
}

// Git names the default branch as long as it is there. When it does not, the API is asked, and may be silent.
func TestDefaultBranchOfPublicGitHub(t *testing.T) {
	g, base, _ := canned(t, pkts("version 2", "0000"), pkts(shaA+" refs/heads/a", shaB+" refs/heads/trunk", "0000"))
	b := newBench(t)
	b.s.git = g
	b.gh.set(func() {
		b.gh.override = func(w http.ResponseWriter, _ *http.Request) bool {
			_, _ = io.WriteString(w, `{"id":1,"full_name":"a/b","default_branch":"trunk"}`)
			return true
		}
	})
	asGitHub(t, g, base)
	a, err := parseAddress("github.com/a/b")
	if err != nil {
		t.Fatal(err)
	}
	if r, err := b.s.findPublic(t.Context(), g, a); err != nil || r.DefaultBranch != "trunk" {
		t.Errorf("%+v, %v", r, err)
	}
	b.gh.usedUp()
	if r, err := b.s.findPublic(t.Context(), g, a); err != nil || r.DefaultBranch != "a" {
		t.Errorf("%+v, %v", r, err)
	}
}

// Somebody rewrote the branch between the click and the download: git does not give the old commit any more.
func TestPublicGitHubAfterTheBranchWasRewritten(t *testing.T) {
	var old []byte
	g, addr, root, commits, run := gitServerBehind(t, func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.Contains(r.URL.Path, "/archive/") {
			return false
		}
		_, _ = w.Write(old)
		return true
	})
	old = archive(t, file{name: "r/file.txt", body: "three"})
	b := newBench(t)
	b.s.git = g
	asGitHub(t, g, addr)
	b.gh.usedUp()
	id := b.public("acme/blog")
	b.app("app_1", id, "main", true, core.StateRunning)
	b.round() // notes the third version as the newest
	work := filepath.Join(root, "work")
	run("-C", work, "reset", "-q", "--hard", commits[0])
	run("-C", work, "commit", "-q", "--allow-empty", "-m", "another way")
	run("-C", work, "push", "-q", "--force", filepath.Join(root, "acme", "blog.git"), "main")

	dir := t.TempDir()
	if c, err := b.s.Checkout(t.Context(), id, "main", commits[2], dir, nil); err != nil || c.SHA != commits[2] || read(t, dir, "file.txt") != "three" {
		t.Errorf("%+v, %v", c, err)
	}
	// One that was never seen as the newest is not taken on trust.
	if _, err := b.s.Checkout(t.Context(), id, "main", commits[1], t.TempDir(), nil); code(err) != "commit_not_on_branch" {
		t.Errorf("%v", err)
	}
}

// GitHub's website sends downloads on to another host.
func TestArchiveOfTheWebsite(t *testing.T) {
	status := 200
	g := newGitHost(roundTrip(func(r *http.Request) (*http.Response, error) {
		a := &http.Response{StatusCode: 404, Header: http.Header{}, Body: http.NoBody, Request: r}
		switch r.URL.String() {
		case "https://github.com/a/b/archive/" + shaA + ".tar.gz":
			a.StatusCode = 302
			a.Header.Set("Location", "https://codeload.github.com/a/b/tar.gz/"+shaA)
		case "https://codeload.github.com/a/b/tar.gz/" + shaA:
			a.StatusCode, a.Body = status, io.NopCloser(strings.NewReader("code"))
		}
		return a, nil
	}), false, nil)
	body, err := g.archive(t.Context(), "https://github.com/a/b.git", shaA, errPartGone(shaA))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(body); err != nil || string(got) != "code" {
		t.Errorf("%q, %v", got, err)
	}
	for st, want := range map[int]string{404: errPartGone(shaA).Code, 429: errGitHubDown.Code, 503: errGitHubDown.Code, 418: errGitHubOdd.Code} {
		status = st
		if _, err := g.archive(t.Context(), "https://github.com/a/b.git", shaA, errPartGone(shaA)); code(err) != want {
			t.Errorf("status %d: %v", st, err)
		}
	}
}
