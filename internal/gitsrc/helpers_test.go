package gitsrc

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

const testToken = "github_pat_TESTTOKEN1234567890"

var (
	shaA = strings.Repeat("a", 40)
	shaB = strings.Repeat("b", 40)
	shaC = strings.Repeat("c", 40)
)

// fakeDeployer only writes deployments down, in the database too, as the real one does.
type fakeDeployer struct {
	core.Deployer
	db   *store.Store
	mu   sync.Mutex
	got  []core.DeployRequest
	fail error
	saw  func() string // asked while a version is asked for
	seen string
}

func (d *fakeDeployer) Deploy(ctx context.Context, r core.DeployRequest) (*core.Deployment, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fail != nil {
		return nil, d.fail
	}
	if d.saw != nil {
		d.seen = d.saw()
	}
	a, err := d.db.App(ctx, r.AppID)
	if err != nil {
		return nil, err
	}
	dep := &core.Deployment{ID: core.NewID("dep"), AppID: r.AppID, Status: core.DeployQueued, Trigger: r.Trigger, Branch: a.Branch, CommitSHA: r.CommitSHA, CreatedAt: 1}
	if r.Tag != "" {
		dep.Branch = core.TagRef + r.Tag
	}
	d.got = append(d.got, r)
	return dep, d.db.CreateDeployment(ctx, dep)
}

func (d *fakeDeployer) list() []core.DeployRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]core.DeployRequest(nil), d.got...)
}

// fakeGitHub answers like api.github.com for one repository, acme/blog.
type fakeGitHub struct {
	mu       sync.Mutex
	srv      *httptest.Server
	files    *httptest.Server // the other host GitHub redirects downloads to
	heads    map[string]string
	repos    []string
	tarball  []byte
	hooks    map[int64]ghHookConfig
	calls    []string
	n304     int
	fileAuth []string
	access   map[string]bool // tokens of apps that work now
	override func(w http.ResponseWriter, r *http.Request) bool
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{heads: map[string]string{"main": shaA}, repos: []string{"acme/blog"}, hooks: map[int64]ghHookConfig{}}
	f.srv = httptest.NewServer(f)
	f.files = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.fileAuth = append(f.fileAuth, r.Header.Get("Authorization"))
		_, _ = w.Write(f.tarball)
	}))
	t.Cleanup(f.srv.Close)
	t.Cleanup(f.files.Close)
	return f
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	if f.override != nil && f.override(w, r) {
		return
	}
	reply := func(status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	if a := r.Header.Get("Authorization"); a != "" && a != "Bearer "+testToken && !f.access[strings.TrimPrefix(a, "Bearer ")] {
		reply(401, gin.H{"message": "Bad credentials"})
		return
	}
	info := gin.H{"id": 101, "full_name": "acme/blog", "private": true, "default_branch": "main"}
	rest, inRepo := strings.CutPrefix(r.URL.Path, "/repos/acme/blog")
	switch {
	case r.URL.Path == "/user":
		reply(200, gin.H{"login": "acme", "name": "Acme Ltd"})
	case r.URL.Path == "/user/repos":
		page := 1
		_, _ = fmt.Sscan(r.URL.Query().Get("page"), &page)
		if page < len(f.repos) {
			w.Header().Set("Link", `<https://api.github.com/user/repos?page=9>; rel="next"`)
		}
		if page > len(f.repos) {
			reply(200, []any{})
			return
		}
		reply(200, []any{gin.H{"full_name": f.repos[page-1], "private": true, "default_branch": "main", "pushed_at": "2026-01-02T03:04:05Z"}}) // one per page
	case !inRepo:
		reply(404, gin.H{"message": "Not Found"})
	case rest == "":
		reply(200, info)
	case strings.HasPrefix(rest, "/commits/") && r.Header.Get("Accept") == "application/vnd.github.sha":
		sha := f.heads[strings.TrimPrefix(rest, "/commits/heads/")]
		if sha == "" {
			reply(422, gin.H{"message": "No commit found"})
			return
		}
		if r.Header.Get("If-None-Match") == `"`+sha+`"` {
			f.n304++
			w.WriteHeader(304)
			return
		}
		w.Header().Set("ETag", `"`+sha+`"`)
		_, _ = w.Write([]byte(sha))
	case strings.HasPrefix(rest, "/commits/"):
		ref := strings.TrimPrefix(rest, "/commits/")
		if b, ok := strings.CutPrefix(ref, "heads/"); ok {
			ref = f.heads[b]
		}
		if !validSHA(ref) {
			reply(422, gin.H{"message": "No commit found"})
			return
		}
		reply(200, gin.H{"sha": ref, "commit": gin.H{"message": "Fix the door\n\nlong text", "author": gin.H{"name": "Ada", "date": "2026-01-02T03:04:05Z"}}, "parents": []gin.H{{"sha": shaB}}})
	case strings.HasPrefix(rest, "/compare/"):
		status := "diverged"
		if strings.HasPrefix(rest, "/compare/"+shaB+"...") {
			status = "ahead"
		}
		reply(200, gin.H{"status": status})
	case strings.HasPrefix(rest, "/branches"):
		list := []any{}
		for b, sha := range f.heads {
			list = append(list, gin.H{"name": b, "commit": gin.H{"sha": sha}})
		}
		reply(200, list)
	case strings.HasPrefix(rest, "/tarball/"):
		http.Redirect(w, r, f.files.URL+"/archive?token=shortlived", http.StatusFound)
	case rest == "/hooks" && r.Method == http.MethodPost:
		var in struct{ Config ghHookConfig }
		_ = json.NewDecoder(r.Body).Decode(&in)
		id := int64(len(f.hooks) + 7)
		f.hooks[id] = in.Config
		reply(201, gin.H{"id": id})
	case strings.HasPrefix(rest, "/hooks/") && r.Method == http.MethodDelete:
		var id int64
		_, _ = fmt.Sscan(strings.TrimPrefix(rest, "/hooks/"), &id)
		if _, ok := f.hooks[id]; !ok {
			reply(404, gin.H{"message": "Not Found"})
			return
		}
		delete(f.hooks, id)
		w.WriteHeader(204)
	case rest == "/hooks":
		reply(200, []any{})
	default:
		reply(404, gin.H{"message": "Not Found"})
	}
}

func (f *fakeGitHub) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

type bench struct {
	t   *testing.T
	s   *Service
	db  *store.Store
	gh  *fakeGitHub
	dep *fakeDeployer

	mu   sync.Mutex
	at   time.Time
	base string
	user *core.Principal
	h    http.Handler
}

func (b *bench) Authenticate(*http.Request, string) (*core.Principal, error) {
	if b.user == nil {
		return nil, core.ErrUnauthorized
	}
	return b.user, nil
}

func (b *bench) now() time.Time { b.mu.Lock(); defer b.mu.Unlock(); return b.at }
func (b *bench) sleep(d time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.at = b.at.Add(d)
}

var owner = &core.Principal{UserID: "user_1", Email: "o@example.com", RoleID: core.RoleOwner, Caps: []core.Cap{core.CapAll}}

func newBench(t *testing.T) *bench {
	t.Helper()
	dir := t.TempDir()
	box, err := secret.Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(storetest.Source(t, filepath.Join(dir, "g.db")), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	b := &bench{t: t, db: db, gh: newFakeGitHub(t), dep: &fakeDeployer{db: db}, at: time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC), base: "https://hooks.example.com/", user: owner}
	b.s = New(Options{Store: db, Audit: db, HookBase: func() string { return b.base }})
	b.s.now = b.now
	b.s.gh = newGitHub(b.gh.srv.URL, http.DefaultTransport, b.now)
	b.s.git = newGitHost(noNetwork{}, false, func(context.Context, string, string) ([]netip.Addr, error) {
		return nil, errors.New("no network in tests")
	})
	b.s.SetDeployer(b.dep)
	b.h = httpx.New(httpx.Options{Auth: b, Modules: []httpx.Module{b.s}, Hooks: b.s.HookHandler()})
	return b
}

type noNetwork struct{}

func (noNetwork) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, errors.New("test tried to reach " + r.URL.Host)
}

// call sends an API request and decodes the answer into out.
func (b *bench) call(method, path, body string, out any) int {
	b.t.Helper()
	r := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
	r.Header.Set("X-Gocker", "1")
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r)
	if strings.Contains(w.Body.String(), testToken) {
		b.t.Fatalf("%s %s returned the token", method, path)
	}
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			b.t.Fatalf("%s %s: %v in %s", method, path, err, w.Body)
		}
	}
	return w.Code
}

type apiFailure struct {
	Error struct {
		Code    string
		Message core.Text
		Field   string
	}
}

func (b *bench) wantFail(method, path, body string, status int, code string) core.Text {
	b.t.Helper()
	var e apiFailure
	if got := b.call(method, path, body, &e); got != status || e.Error.Code != code {
		b.t.Fatalf("%s %s %s = %d %q, want %d %q", method, path, body, got, e.Error.Code, status, code)
	}
	if e.Error.Message.EN == "" || e.Error.Message.TR == "" {
		b.t.Fatalf("%s %s: a language is missing in %+v", method, path, e.Error.Message)
	}
	return e.Error.Message
}

func (b *bench) exec(q string, args ...any) {
	b.t.Helper()
	if _, err := b.db.DB.Exec(q, args...); err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) scan(dest any, q string, args ...any) {
	b.t.Helper()
	if err := b.db.DB.QueryRow(q, args...).Scan(dest); err != nil {
		b.t.Fatal(err)
	}
}

// connect adds the account and acme/blog and returns the repository's ID.
func (b *bench) connect() string {
	b.t.Helper()
	var acc struct{ Item account }
	if code := b.call("POST", "/git/accounts", `{"provider":"github","token":"`+testToken+`"}`, &acc); code != 200 {
		b.t.Fatalf("account: %d", code)
	}
	var repo struct{ Item repoView }
	if code := b.call("POST", "/repos", `{"accountId":"`+acc.Item.ID+`","fullName":"acme/blog"}`, &repo); code != 200 {
		b.t.Fatalf("repo: %d", code)
	}
	return repo.Item.ID
}

func (b *bench) app(id, repoID, branch string, auto bool, desired string) {
	b.t.Helper()
	err := b.db.CreateApp(context.Background(), core.App{ID: id, Slug: strings.ReplaceAll(id, "_", "-"), Name: id, Source: core.SourceGit, Driver: core.DriverDocker, RepoID: repoID, Branch: branch, AutoDeploy: auto, Desired: desired, CreatedBy: "user_1"}, nil, nil)
	if err != nil {
		b.t.Fatal(err)
	}
}

// deployment adds one to an app's history and returns its ID.
func (b *bench) deployment(app, branch, status, sha string) string {
	b.t.Helper()
	d := core.Deployment{ID: core.NewID("dep"), AppID: app, Status: status, Branch: branch, CommitSHA: sha, CreatedAt: 1}
	if err := b.db.CreateDeployment(context.Background(), &d); err != nil {
		b.t.Fatal(err)
	}
	return d.ID
}

// rounds lets the timer look n times, long enough apart for every interval.
func (b *bench) rounds(n int) {
	for range n {
		b.sleep(20 * time.Minute)
		b.round()
	}
}

type file struct {
	name, body, link string
	kind             byte
	mode, size       int64
}

func archive(t *testing.T, files ...file) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, f := range files {
		h := &tar.Header{Name: f.name, Linkname: f.link, Typeflag: f.kind, Mode: f.mode, Size: int64(len(f.body))}
		if f.kind == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if f.size > 0 {
			h.Size = f.size
		}
		if f.kind == tar.TypeXGlobalHeader {
			h = &tar.Header{Typeflag: f.kind, PAXRecords: map[string]string{"comment": "1"}}
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, f.body); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close() // fails on purpose when a test lies about a size
	_ = zw.Close()
	return buf.Bytes()
}

func code(err error) string {
	var e *core.Error
	if errors.As(err, &e) {
		return e.Code
	}
	if err != nil {
		return "other: " + err.Error()
	}
	return ""
}
