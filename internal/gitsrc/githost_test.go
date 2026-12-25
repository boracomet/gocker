package gitsrc

import (
	"bytes"
	"context"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func pkts(lines ...string) string {
	var b strings.Builder
	for _, l := range lines {
		switch l {
		case "0000", "0001":
			b.WriteString(l)
		default:
			fmt.Fprintf(&b, "%04x%s\n", len(l)+5, l)
		}
	}
	return b.String()
}

// canned serves fixed answers to the two requests that list branches.
func canned(t *testing.T, greeting, refs string) (*gitHost, string, *string) {
	asked := new(string)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /a/b.git/info/refs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "service=git-upload-pack" {
			t.Errorf("query %q", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", contentRefs)
		_, _ = io.WriteString(w, greeting)
	})
	mux.HandleFunc("POST /a/b.git/git-upload-pack", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*asked = string(b)
		w.Header().Set("Content-Type", contentReply)
		_, _ = io.WriteString(w, refs)
	})
	mux.HandleFunc("GET /old/info/refs", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/a/b.git/info/refs?"+r.URL.RawQuery, http.StatusMovedPermanently)
	})
	mux.HandleFunc("GET /plain/info/refs", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://"+r.Host+"/a/b.git/info/refs", http.StatusFound)
	})
	mux.HandleFunc("GET /page/info/refs", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "<html>") })
	mux.HandleFunc("GET /private/info/refs", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) })
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	return newGitHost(srv.Client().Transport, true, nil), srv.URL, asked
}

func TestRefsVersion2(t *testing.T) {
	g, base, asked := canned(t,
		pkts("# service=git-upload-pack", "0000", "version 2", "agent=git/2.50", "ls-refs=unborn", "object-format=sha1", "0000"),
		pkts(shaA+" HEAD symref-target:refs/heads/main", shaA+" refs/heads/main", shaB+" refs/heads/main-old", "0000"))
	l, err := g.refs(context.Background(), base+"/old")
	if err != nil || l.Default != "main" || len(l.Branches) != 2 || l.URL != base+"/a/b.git" {
		t.Fatalf("%+v, %v", l, err)
	}
	if want := pkts("command=ls-refs", "object-format=sha1", "0001", "symrefs", "ref-prefix HEAD", "ref-prefix refs/heads/", "0000"); *asked != want {
		t.Errorf("asked %q", *asked)
	}
	// The server matches by prefix; only the exact name counts.
	if l, err = g.refs(context.Background(), base+"/a/b.git", "main"); err != nil || len(l.Branches) != 1 || l.Branches["main"] != shaA {
		t.Errorf("%+v, %v", l, err)
	}
	for path, want := range map[string]string{"/plain": "host_unreachable", "/page": "not_a_git_repository", "/private": "repo_not_public", "/nothing": "repo_not_public"} {
		if _, err := g.refs(context.Background(), base+path); code(err) != want {
			t.Errorf("%s: %v", path, err)
		}
	}
}

func TestRefsVersion0(t *testing.T) {
	first := shaA + " HEAD\x00multi_ack side-band-64k symref=HEAD:refs/heads/trunk agent=x"
	g, base, _ := canned(t, pkts("# service=git-upload-pack", "0000", first, shaA+" refs/heads/trunk", shaB+" refs/pull/1/head", shaB+" refs/tags/v1", "0000"), "")
	l, err := g.refs(context.Background(), base+"/a/b.git")
	if err != nil || l.Default != "trunk" || len(l.Branches) != 1 || l.Branches["trunk"] != shaA {
		t.Errorf("%+v, %v", l, err)
	}
	g, base, _ = canned(t, pkts("# service=git-upload-pack", "0000", strings.Repeat("0", 40)+" capabilities^{}\x00agent=x", "0000"), "")
	if l, err := g.refs(context.Background(), base+"/a/b.git"); err != nil || len(l.Branches) != 0 {
		t.Errorf("empty repository: %+v, %v", l, err)
	}
	for _, broken := range []string{"", "zzzz", "0003", "ffff", "0010short", pkts("# service=git-upload-pack", "0000", "nonsense"), pkts("version 2", "agent=x")} {
		g, base, _ := canned(t, broken, "")
		if _, err := g.refs(context.Background(), base+"/a/b.git"); code(err) != "not_a_git_repository" {
			t.Errorf("%q: %v", broken, err)
		}
	}
}

func TestReadTree(t *testing.T) {
	rec := func(mode, kind, size, name string) string {
		return mode + " " + kind + " " + shaA + " " + size + "\t" + name + "\x00"
	}
	links, small, note, err := readTree(strings.NewReader(rec("100644", "blob", "    130", "a b.bin")+rec("120000", "blob", "      4", "l")+rec("160000", "commit", "      -", "mod")), fullTree)
	if err != nil || len(links) != 1 || len(small) != 1 || small[0] != "a b.bin" || note.modules["mod"] != shaA || note.bytes != 134 || note.entries != 3 {
		t.Errorf("%v %v %+v %v", links, small, note, err)
	}
	if _, _, _, err := readTree(strings.NewReader(rec("100644", "blob", "2000000000", "big")), fullTree); code(err) != "repo_too_big" {
		t.Errorf("big file: %v", err)
	}
	if _, _, _, err := readTree(strings.NewReader(""), fullTree); code(err) != "repo_empty" {
		t.Errorf("no files: %v", err)
	}
	folder := rec("040000", "tree", "      -", "d")
	if _, _, _, err := readTree(strings.NewReader(folder), fullTree); code(err) != "repo_empty" {
		t.Errorf("only a folder: %v", err)
	}
	if _, _, _, err := readTree(strings.NewReader(strings.Repeat(folder, maxTreeEntries+1)), fullTree); code(err) != "repo_too_big" {
		t.Errorf("too many folders: %v", err)
	}
	for _, n := range []int{maxPath + 1, 70 << 10} { // the second is longer than the read buffer
		if _, _, _, err := readTree(strings.NewReader(rec("120000", "blob", "1", strings.Repeat("n", n))), fullTree); code(err) != "repo_bad_file_name" {
			t.Errorf("a path of %d bytes: %v", n, err)
		}
	}
	link := rec("120000", "blob", "1", strings.Repeat("n", maxPath))
	if _, _, _, err := readTree(strings.NewReader(strings.Repeat(link, maxTreeNames/maxPath+1)), fullTree); code(err) != "repo_too_big" {
		t.Errorf("too much text in paths: %v", err)
	}
}

// gitServer serves a real repository with Git's own HTTP program. commits are oldest first.
func gitServer(t *testing.T) (g *gitHost, base, root string, commits []string, run func(args ...string) string) {
	t.Helper()
	return gitServerBehind(t, func(http.ResponseWriter, *http.Request) bool { return false })
}

// gitServerBehind is the same with something in front that may answer first.
func gitServerBehind(t *testing.T, front func(w http.ResponseWriter, r *http.Request) bool) (g *gitHost, base, root string, commits []string, run func(args ...string) string) {
	t.Helper()
	bin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	path, _ := exec.Command(bin, "--exec-path").Output()
	backend := filepath.Join(strings.TrimSpace(string(path)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil || runtime.GOOS == "windows" {
		t.Skip("git-http-backend is not installed")
	}
	root = t.TempDir()
	repo := filepath.Join(root, "acme", "blog.git")
	work := filepath.Join(root, "work")
	env := append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=Ada", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=Ada", "GIT_COMMITTER_EMAIL=a@example.com")
	run = func(args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q", "--bare", "-b", "main", repo)
	run("init", "-q", "-b", "main", work)
	for i, text := range []string{"one", "two", "three"} {
		if err := os.WriteFile(filepath.Join(work, "file.txt"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			_ = os.Mkdir(filepath.Join(work, "sub"), 0o755)
			_ = os.Symlink("../file.txt", filepath.Join(work, "sub", "link"))
			_ = os.WriteFile(filepath.Join(work, "movie.mp4"), []byte(pointerText(strings.Repeat("0", 64), 12345)), 0o644)
		}
		run("-C", work, "add", "-A")
		run("-C", work, "commit", "-q", "-m", "version "+text)
		commits = append(commits, run("-C", work, "rev-parse", "HEAD"))
	}
	run("-C", work, "push", "-q", repo, "main")
	h := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}, Stderr: io.Discard}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if front(w, r) {
			return
		}
		if r.Header.Get("Git-Protocol") != "" {
			h := *h
			h.Env = append(h.Env[:2:2], "GIT_PROTOCOL="+r.Header.Get("Git-Protocol"))
			h.ServeHTTP(w, r)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ca := filepath.Join(root, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	g = newGitHost(srv.Client().Transport, true, nil)
	g.env = []string{"GIT_SSL_CAINFO=" + ca}
	return g, srv.URL + "/acme/blog.git", root, commits, run
}

func TestCheckoutWithGit(t *testing.T) {
	g, addr, root, commits, run := gitServer(t)
	b := newBench(t)
	b.s.git = g
	ctx := context.Background()

	// The API refuses nothing here because the test server counts as a private one that is allowed.
	var out struct{ Item repoView }
	if c := b.call("POST", "/repos", `{"cloneUrl":"`+addr+`"}`, &out); c != 200 || out.Item.Provider != "git" || out.Item.FullName != "acme/blog" || out.Item.DefaultBranch != "main" || out.Item.Private {
		t.Fatalf("%d %+v", c, out)
	}
	id := out.Item.ID
	var log bytes.Buffer
	dir := filepath.Join(t.TempDir(), "code")
	c, err := b.s.Checkout(ctx, id, "main", "", dir, &log)
	if err != nil {
		t.Fatal(err)
	}
	if c.SHA != commits[2] || c.Message != "version three" || c.Author != "Ada" || c.At == 0 || c.Parent != commits[1] {
		t.Errorf("%+v", c)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "sub", "link")); string(got) != "three" {
		t.Errorf("content %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); !os.IsNotExist(err) {
		t.Error("the Git history is still there")
	}
	if !strings.Contains(log.String(), "LFS") {
		t.Errorf("log %q", &log)
	}
	dir = t.TempDir()
	if c, err := b.s.Checkout(ctx, id, "main", commits[0], dir, nil); err != nil || c.Message != "version one" || c.Parent != "" {
		t.Errorf("older version: %+v, %v", c, err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "file.txt")); string(got) != "one" {
		t.Errorf("content %q", got)
	}
	if _, err := b.s.Checkout(ctx, id, "main", shaA, t.TempDir(), nil); code(err) != "commit_not_on_branch" {
		t.Errorf("unknown commit: %v", err)
	}
	if _, err := b.s.Checkout(ctx, id, "none", "", t.TempDir(), nil); code(err) != "branch_not_found" {
		t.Errorf("unknown branch: %v", err)
	}

	// The timer notices a push without any API.
	b.app("app_1", id, "main", true, core.StateRunning)
	b.round()
	work := filepath.Join(root, "work")
	if err := os.Symlink("../../outside", filepath.Join(work, "evil")); err != nil {
		t.Fatal(err)
	}
	run("-C", work, "add", "-A")
	run("-C", work, "commit", "-q", "-m", "evil")
	run("-C", work, "push", "-q", filepath.Join(root, "acme", "blog.git"), "main")
	b.sleep(2 * afterPushWait * 2)
	b.round()
	if got := b.dep.list(); len(got) != 1 || got[0].Trigger != core.TriggerPoll {
		t.Errorf("deployed %+v", got)
	}
	if _, err := b.s.Checkout(ctx, id, "main", "", t.TempDir(), nil); code(err) != "repo_unsafe_file" {
		t.Errorf("a link that leaves the folder: %v", err)
	}

	g.findGit = func() (string, error) { return "", errGitMissing }
	if _, err := b.s.Checkout(ctx, id, "main", "", t.TempDir(), nil); code(err) != "git_not_installed" {
		t.Errorf("without git: %v", err)
	}
}

// A small download must not become many times larger on this disk.
func TestAttributesDoNotGrowFiles(t *testing.T) {
	g, addr, root, _, run := gitServer(t)
	work := filepath.Join(root, "work")
	text := strings.Repeat("$Id$", 1000)
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(work, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("big.txt", text)
	run("-C", work, "add", "-A")
	write(".gitattributes", "*.txt ident working-tree-encoding=UTF-32\n*.bat eol=crlf\n")
	write("run.bat", "a\n")
	run("-C", work, "add", ".gitattributes")
	blob := run("-C", work, "hash-object", "-w", "--no-filters", filepath.Join(work, "run.bat"))
	run("-C", work, "update-index", "--add", "--cacheinfo", "100644,"+blob+",run.bat")
	run("-C", work, "commit", "-q", "-m", "attributes")
	run("-C", work, "push", "-q", filepath.Join(root, "acme", "blog.git"), "main")
	dir := t.TempDir()
	if _, _, err := g.clone(context.Background(), addr, "main", "", dir, func(string) {}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"big.txt": text, "run.bat": "a\r\n"} { // line endings are the project's choice
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
			t.Errorf("%s has %d bytes instead of %d, %v", name, len(got), len(want), err)
		}
	}
}

// Git stores equal folders once: this repository has a handful of objects and more than 200,000 folders.
func TestFoldersOfARepositoryAreCounted(t *testing.T) {
	g, _, root, _, _ := gitServer(t)
	bin, _ := g.findGit()
	work := filepath.Join(root, "work")
	r := gitRun{bin: bin, dir: work, env: append(g.gitEnv(filepath.Join(work, ".git")), "GIT_AUTHOR_NAME=A", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=A", "GIT_COMMITTER_EMAIL=a@example.com")}
	tree := func(entries string) string {
		cmd := r.command(context.Background(), "mktree")
		cmd.Stdin = strings.NewReader(entries)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	id := tree("")
	for range 3 {
		var b strings.Builder
		for i := range 60 {
			fmt.Fprintf(&b, "040000 tree %s\td%02d\n", id, i)
		}
		id = tree(b.String())
	}
	commit, err := r.output(context.Background(), "commit-tree", id, "-m", "folders")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := r.inspectTree(context.Background(), strings.TrimSpace(commit), fullTree); code(err) != "repo_too_big" {
		t.Errorf("%v", err)
	}
}

func TestSHA256Repository(t *testing.T) {
	g, addr, root, _, run := gitServer(t)
	work := filepath.Join(root, "new")
	run("init", "-q", "--object-format=sha256", "-b", "main", work)
	for _, text := range []string{"one", "two"} {
		if err := os.WriteFile(filepath.Join(work, "a"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		run("-C", work, "add", "-A")
		run("-C", work, "commit", "-q", "-m", text)
	}
	first := run("-C", work, "rev-parse", "HEAD~1")
	run("clone", "-q", "--bare", work, filepath.Join(root, "acme", "new.git"))
	addr = strings.Replace(addr, "blog.git", "new.git", 1)
	for sha, want := range map[string]string{"": "two", first: "one"} {
		dir := t.TempDir()
		if c, _, err := g.clone(context.Background(), addr, "main", sha, dir, func(string) {}); err != nil || c.Message != want || len(c.SHA) != 64 {
			t.Errorf("%q: %+v, %v", sha, c, err)
		}
		if got, _ := os.ReadFile(filepath.Join(dir, "a")); string(got) != want {
			t.Errorf("%q: content %q", sha, got)
		}
	}
}

func TestGitEnvironmentIsClean(t *testing.T) {
	t.Setenv("GOCKER_TEST_SECRET", "hunter2")
	t.Setenv("GIT_SSL_NO_VERIFY", "1")
	t.Setenv("HTTPS_PROXY", "http://10.0.0.1:1")
	env := strings.Join(newGitHost(nil, false, nil).gitEnv("/x/.git"), "\n")
	for _, bad := range []string{"hunter2", "NO_VERIFY", "10.0.0.1"} {
		if strings.Contains(env, bad) {
			t.Errorf("the git command gets %s", bad)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Public GitHub repositories work without an account and without using up GitHub's small anonymous limit for checks.
func TestPublicGitHubRepository(t *testing.T) {
	b := newBench(t)
	head := shaA
	code := archive(t, file{name: "r/a", body: "x"})
	b.s.git = newGitHost(roundTrip(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch r.Method + " " + r.URL.Host + r.URL.Path {
		case "GET github.com/old/name.git/info/refs":
			http.Redirect(w, r, "https://github.com/acme/blog.git/info/refs?"+r.URL.RawQuery, http.StatusMovedPermanently)
		case "GET github.com/acme/blog.git/info/refs":
			w.Header().Set("Content-Type", contentRefs)
			_, _ = io.WriteString(w, pkts("version 2", "ls-refs=unborn", "0000"))
		case "POST github.com/acme/blog.git/git-upload-pack":
			w.Header().Set("Content-Type", contentReply)
			_, _ = io.WriteString(w, pkts(head+" HEAD symref-target:refs/heads/main", head+" refs/heads/main", "0000"))
		case "GET github.com/acme/blog/archive/" + shaB + ".tar.gz":
			_, _ = w.Write(code)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
		resp := w.Result()
		resp.Request = r
		return resp, nil
	}), false, nil)
	b.s.git.findGit = func() (string, error) { return "", errGitMissing }

	var out struct{ Item repoView }
	if c := b.call("POST", "/repos", `{"cloneUrl":"github.com/old/name"}`, &out); c != 200 || out.Item.FullName != "acme/blog" || out.Item.Provider != "github" || out.Item.AccountID != "" || out.Item.CloneURL != "https://github.com/acme/blog.git" {
		t.Fatalf("%d %+v", c, out.Item)
	}
	b.wantFail("POST", "/repos", `{"cloneUrl":"https://github.com/acme/blog"}`, 409, "repo_exists")
	b.app("app_1", out.Item.ID, "main", true, core.StateRunning)
	b.round()
	head = shaB
	b.sleep(2 * afterPushWait * 2)
	b.round()
	if got := b.dep.list(); len(got) != 1 || got[0].CommitSHA != shaB {
		t.Errorf("deployed %+v", got)
	}
	b.gh.set(func() {
		if len(b.gh.calls) != 0 {
			t.Errorf("checks used the API: %v", b.gh.calls)
		}
	})
	if c, err := b.s.Checkout(context.Background(), out.Item.ID, "main", shaB, t.TempDir(), nil); err != nil || c.SHA != shaB || c.Author != "Ada" {
		t.Errorf("%+v, %v", c, err)
	}
	msg := b.wantFail("POST", "/repos/"+out.Item.ID+"/webhook", "", 409, "webhook_not_possible")
	if !strings.Contains(msg.EN, "every minute") {
		t.Errorf("%+v", msg)
	}
}

func TestGitCommandUsesTheCheckedAddress(t *testing.T) {
	u, _ := url.Parse("https://git.example.com:3000/a/b")
	conf := strings.Join(gitConfig(u, []netip.Addr{netip.MustParseAddr("140.82.121.3"), netip.MustParseAddr("2606:50c0:8000::153")}), "\n")
	for _, want := range []string{
		"http.curloptResolve=git.example.com:3000:140.82.121.3,[2606:50c0:8000::153]",
		"protocol.allow=never", "protocol.https.allow=always", "http.followRedirects=false", "core.hooksPath=/dev/null",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("%s is missing in\n%s", want, conf)
		}
	}
}
