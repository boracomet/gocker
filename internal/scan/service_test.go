package scan

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/events"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

// bench is a panel with only this module: a real database, invented repositories and a fake osv.dev.
type bench struct {
	*testing.T
	st   *store.Store
	s    *Service
	bus  *events.Bus
	osv  *fakeOSV
	web  *httptest.Server
	stop func() // ends Run and waits for it

	mu     sync.Mutex
	code   map[string]map[string]string // commit to files
	head   string
	took   []string
	hold   chan struct{} // checkouts wait for it when it is set
	failed error
	told   []core.Event
	audit  []string
	people map[string]*core.Principal
}

func (b *bench) Checkout(ctx context.Context, repo, branch, sha, dir string, _ io.Writer) (core.Commit, error) {
	if !core.IsCodeOnly(ctx) {
		b.Error("a scan downloads the large files of the project")
	}
	b.mu.Lock()
	if sha == "" {
		sha = b.head
	}
	b.took = append(b.took, sha)
	files, hold, err := b.code[sha], b.hold, b.failed
	b.mu.Unlock()
	if repo != "repo_1" || branch != "main" {
		b.Errorf("checkout of %s, branch %s", repo, branch)
	}
	for name, text := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		_ = os.WriteFile(p, []byte(text), 0o600)
	}
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return core.Commit{}, ctx.Err()
		}
	}
	return core.Commit{SHA: sha}, err
}

func (b *bench) Notify(_ context.Context, e core.Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.told = append(b.told, e)
}

func (b *bench) Record(_ context.Context, p *core.Principal, action, kind, id string, detail map[string]any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.audit = append(b.audit, fmt.Sprint(p.UserID, " ", action, " ", kind, " ", id, " ", detail))
}

func (b *bench) with(fn func()) { b.mu.Lock(); defer b.mu.Unlock(); fn() }

func (b *bench) must(err error) {
	b.Helper()
	if err != nil {
		b.Fatal(err)
	}
}

func newBench(t *testing.T) *bench {
	dir := t.TempDir()
	box, err := secret.Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, filepath.Join(dir, "test.db")), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	level := func(kind string, l core.Level) []core.Grant {
		return []core.Grant{{Kind: kind, TargetID: "*", Level: l}}
	}
	b := &bench{T: t, st: st, bus: events.New(), osv: newFakeOSV(t), code: map[string]map[string]string{}, people: map[string]*core.Principal{
		"owner":   {UserID: "owner", Caps: []core.Cap{core.CapAll}},
		"user":    {UserID: "user", Grants: level(core.GrantRepo, core.LevelUse)},
		"viewer":  {UserID: "viewer", Grants: level(core.GrantApp, core.LevelView)},
		"nobody":  {UserID: "nobody"},
		"creator": {UserID: "creator", Caps: []core.Cap{core.CapAppsCreate}},
	}}
	b.s = New(Options{Store: st, Source: b, Drivers: core.NewDrivers(map[string]core.Driver{core.DriverDocker: &plain{yard{images: []core.Image{{}}}, st}}), Bus: b.bus, Notify: b, Audit: b, DataDir: dir})
	b.s.osv = b.osv.client()
	b.s.tm.settle = time.Millisecond
	_, err = st.DB.Exec(`INSERT INTO repos (id, provider, full_name, clone_url, default_branch, created_at) VALUES ('repo_1', 'git', 'a/shop', 'https://git.shop.com/a/shop', 'main', 1)`)
	b.must(err)
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	api := r.Group("/api/v1", func(c *gin.Context) { httpx.SetUser(c, b.people[c.GetHeader("X-User")]) })
	b.s.Routes(r.Group("/api/v1"), api)
	b.web = httptest.NewServer(r)
	t.Cleanup(b.web.Close)
	return b
}

// run starts the service and waits until it listens for news: it removes left-over folders right after it subscribed.
func (b *bench) run() {
	b.Helper()
	mark := filepath.Join(b.s.o.DataDir, "work", "scan-mark")
	b.must(os.MkdirAll(mark, 0o700))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); b.s.Run(ctx) }()
	b.stop = func() { cancel(); <-done }
	b.Cleanup(b.stop)
	b.wait("start", func() bool { _, err := os.Stat(mark); return os.IsNotExist(err) })
}

func (b *bench) app(id string, change ...func(*core.App)) {
	a := core.App{ID: id, Slug: id, Name: "Shop " + id, Source: core.SourceGit, Driver: core.DriverDocker, RepoID: "repo_1", Branch: "main", CreatedBy: "creator", CreatedAt: core.Now()}
	for _, f := range change {
		f(&a)
	}
	b.Helper()
	b.must(b.st.CreateApp(context.Background(), a, nil, nil))
}

// version makes a commit the current version, as internal/deploy does.
func (b *bench) version(app, sha string) string {
	b.Helper()
	d := core.Deployment{ID: core.NewID("dep"), AppID: app, Status: core.DeployLive, CommitSHA: sha, CreatedAt: core.Now()}
	b.must(b.st.CreateDeployment(context.Background(), &d))
	b.must(b.st.SetAppCurrent(context.Background(), app, d.ID))
	return d.ID
}

func (b *bench) news() {
	b.bus.Publish(events.TopicPanel, events.Message{Event: "status", Data: "anything"})
}

func (b *bench) live(app, sha string) {
	b.Helper()
	b.version(app, sha)
	b.news()
}

// plain runs every app from an image without a list of packages, so that a test is only about code.
type plain struct {
	yard
	st *store.Store
}

func (p *plain) List(ctx context.Context) (out []core.Instance, err error) {
	apps, err := p.st.Apps(ctx)
	for _, a := range apps {
		out = append(out, core.Instance{ID: a.ID, AppID: a.ID, DeploymentID: a.CurrentID, Running: true})
	}
	return out, err
}

func (b *bench) call(who, method, path, body string) (int, string) {
	b.Helper()
	req, err := http.NewRequest(method, b.web.URL+"/api/v1"+path, strings.NewReader(body))
	b.must(err)
	req.Header.Set("X-User", who)
	res, err := http.DefaultClient.Do(req)
	b.must(err)
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	b.must(err)
	return res.StatusCode, string(raw)
}

func (b *bench) get(app string) (v view) {
	b.Helper()
	code, raw := b.call("owner", "GET", "/apps/"+app+"/scan", "")
	if code != 200 {
		b.Fatalf("%d %s", code, raw)
	}
	b.must(json.Unmarshal([]byte(raw), &v))
	return v
}

func (b *bench) wait(what string, ok func() bool) {
	b.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			b.Fatalf("waited too long: %s", what)
		}
	}
}

// scanned waits until the app's scan of this commit is over.
func (b *bench) scanned(app, sha string) view {
	b.Helper()
	b.wait("scan of "+app+" at "+sha, func() bool { v := b.get(app); return v.Status == "done" && v.CommitSHA == sha })
	return b.get(app)
}

func TestScanAfterDeploy(t *testing.T) {
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(old)

	b := newBench(t)
	first, second, pw := token(1), "k = npm"+"_"+random(alnum, 36, 2)+"\n", random(alnum, 32, 3)
	b.code["c1"] = map[string]string{"a.txt": first, ".env": "API_KEY=" + pw, "requirements.txt": "flask==1.0"}
	b.code["c2"] = map[string]string{"a.txt": "\n" + first, "b.txt": second, ".env": "API_KEY=" + pw}
	b.app("app_1")
	b.app("app_2", func(a *core.App) { a.Source, a.RepoID, a.Driver = core.SourceImage, "", core.DriverProcess })
	if v := b.get("app_1"); v.Status != "never" || v.Findings == nil || v.Notes == nil {
		t.Errorf("before the first scan: %+v", v)
	}
	b.run()
	b.live("app_1", "c1")
	v := b.scanned("app_1", "c1")
	if brief(v.Findings) != "critical a.txt\nhigh .env" || v.Counts != (Counts{Critical: 1, High: 1}) || v.Files != 3 || v.Packages != 1 || v.Online || v.FinishedAt == 0 {
		t.Errorf("%+v", v)
	}
	// The same commit is not scanned twice, the next one is, and only the new finding is news.
	b.bus.Publish(events.TopicPanel, events.Message{Event: "status"})
	b.live("app_1", "c2")
	b.scanned("app_1", "c2")
	b.with(func() {
		if fmt.Sprint(b.took) != "[c1 c2]" {
			t.Errorf("checked out %v", b.took)
		}
		if len(b.told) != 2 {
			t.Fatalf("told %d times", len(b.told))
		}
		e := b.told[0]
		if e.Kind != core.EventScanFound || e.Severity != core.SeverityWarning || e.Link != "/apps/app_1/scan" || e.AppID != "app_1" || !strings.Contains(e.Body.EN, "1 urgent and 1 serious") {
			t.Errorf("%+v", e)
		}
		if !strings.Contains(b.told[1].Body.TR, "1 acil") || strings.Contains(b.told[1].Body.TR, "ciddi") {
			t.Errorf("%+v", b.told[1])
		}
	})
	if left, _ := os.ReadDir(filepath.Join(b.s.o.DataDir, "work")); len(left) != 0 {
		t.Errorf("%d folders with code left", len(left))
	}
	b.stop()

	// No value anywhere: not in the database, the log or a message.
	var report, all string
	b.must(b.st.DB.QueryRow(`SELECT report FROM scans WHERE app_id='app_1'`).Scan(&report))
	all = report + log.String() + fmt.Sprintf("%+v %+v", b.told, b.audit)
	for _, v := range []string{first[8:16], second[8:16], pw[:8]} {
		if strings.Contains(all, v) {
			t.Error("a part of a secret was kept")
		}
	}
	if v := b.get("app_2"); v.Status != "unsupported" || v.Findings == nil {
		t.Errorf("%+v", v)
	}
}

func TestIgnore(t *testing.T) {
	b := newBench(t)
	b.code["c1"], b.code["c2"] = map[string]string{"a.txt": token(1)}, map[string]string{"a.txt": "\n\n" + token(1)}
	b.app("app_1")
	b.run()
	b.live("app_1", "c1")
	key := b.scanned("app_1", "c1").Findings[0].Key
	if code, raw := b.call("creator", "POST", "/apps/app_1/scan/ignore", `{"key":"`+key+`","ignored":true}`); code != 200 {
		t.Fatal(code, raw)
	}
	if code, raw := b.call("owner", "POST", "/apps/app_1/scan/ignore", `{"key":"unknown","ignored":true}`); code != 400 || !strings.Contains(raw, "finding_unknown") {
		t.Error(code, raw)
	}
	b.live("app_1", "c2")
	v := b.scanned("app_1", "c2")
	if len(v.Findings) != 1 || !v.Findings[0].Ignored || v.Counts != (Counts{}) || v.Findings[0].Line != 3 {
		t.Errorf("%+v", v)
	}
	list := func() string { _, raw := b.call("user", "GET", "/scans", ""); return raw }
	if raw := list(); !strings.Contains(raw, `"counts":{"critical":0,`) || !strings.Contains(raw, `"status":"done"`) || !strings.Contains(raw, `"appName":"Shop app_1"`) {
		t.Error(raw)
	}
	b.call("owner", "POST", "/apps/app_1/scan/ignore", `{"key":"`+key+`","ignored":false}`)
	if raw := list(); !strings.Contains(raw, `"counts":{"critical":1,"high":0,"medium":0,"low":0}`) {
		t.Error(raw)
	}
	b.with(func() {
		if len(b.told) != 1 {
			t.Errorf("told %d times", len(b.told))
		}
		if len(b.audit) != 2 || !strings.HasPrefix(b.audit[0], "creator scan.ignore app app_1") {
			t.Errorf("audit %q", b.audit)
		}
	})
}

func TestAccess(t *testing.T) {
	b := newBench(t)
	b.app("app_1")
	b.app("app_2", func(a *core.App) { a.Source, a.RepoID, a.Driver = core.SourceImage, "", core.DriverProcess })
	for _, c := range []struct {
		who, method, path, body string
		want                    int
	}{
		{"nobody", "GET", "/apps/app_1/scan", "", 404},
		{"nobody", "POST", "/apps/app_1/scan", "", 404},
		{"nobody", "POST", "/apps/app_1/scan/ignore", `{}`, 404},
		{"viewer", "GET", "/apps/app_1/scan", "", 403},
		{"viewer", "POST", "/apps/app_1/scan", "", 403},
		{"user", "GET", "/apps/app_1/scan", "", 200},
		{"user", "POST", "/apps/app_1/scan/ignore", `{}`, 403},
		{"user", "POST", "/apps/app_1/scan", "", 200},
		{"user", "GET", "/scan/settings", "", 403},
		{"user", "PUT", "/scan/settings", `{}`, 403},
		{"owner", "GET", "/apps/missing/scan", "", 404},
		{"owner", "POST", "/apps/app_2/scan", "", 409},
		{"owner", "PUT", "/scan/settings", `{"other":1}`, 400},
	} {
		if code, raw := b.call(c.who, c.method, c.path, c.body); code != c.want {
			t.Errorf("%s %s %s: %d %s", c.who, c.method, c.path, code, raw)
		}
	}
	for who, want := range map[string]int{"nobody": 0, "viewer": 0, "user": 1, "owner": 1, "creator": 1} {
		if _, raw := b.call(who, "GET", "/scans", ""); strings.Count(raw, "appId") != want || !strings.Contains(raw, `"items":[`) {
			t.Errorf("%s sees %s", who, raw)
		}
	}
	if _, raw := b.call("owner", "GET", "/scan/settings", ""); raw != `{"online":false,"afterDeploy":true}` {
		t.Error(raw)
	}
	b.with(func() {
		if len(b.audit) != 1 || !strings.HasPrefix(b.audit[0], "user scan.start app app_1") {
			t.Errorf("audit %q", b.audit)
		}
	})
}

// One scan runs at a time. A second request for a waiting or running app changes nothing, the old findings stay visible.
func TestQueue(t *testing.T) {
	b := newBench(t)
	b.head = "h1"
	b.code["h1"], b.code["h2"] = map[string]string{"web/a.txt": token(1), "a.txt": token(2)}, map[string]string{"web/a.txt": ""}
	b.app("app_1", func(a *core.App) { a.RootDir = "/web/" })
	b.app("app_2")
	b.run()
	start := func(app string) {
		t.Helper()
		if code, raw := b.call("user", "POST", "/apps/"+app+"/scan", ""); code != 200 || raw != "{}" {
			t.Fatal(code, raw)
		}
	}
	start("app_1")
	if v := b.scanned("app_1", "h1"); brief(v.Findings) != "critical web/a.txt" {
		t.Errorf("only the app's own folder counts:\n%s", brief(v.Findings))
	}
	hold := make(chan struct{})
	b.with(func() { b.hold, b.head = hold, "h2" })
	start("app_1")
	b.wait("checkout", func() bool { n := 0; b.with(func() { n = len(b.took) }); return n == 2 })
	start("app_1")
	start("app_2")
	start("app_2")
	if v := b.get("app_1"); v.Status != "running" || len(v.Findings) != 1 || v.CommitSHA != "h1" {
		t.Errorf("while it runs: %+v", v)
	}
	if v := b.get("app_2"); v.Status != "running" {
		t.Errorf("while it waits: %+v", v)
	}
	close(hold)
	if v := b.scanned("app_1", "h2"); len(v.Findings) != 0 {
		t.Errorf("%+v", v)
	}
	b.scanned("app_2", "h2")
	b.with(func() {
		if fmt.Sprint(b.took) != "[h1 h2 h2]" || len(b.audit) != 3 {
			t.Errorf("checked out %v, audit %q", b.took, b.audit)
		}
	})
}

func TestQueueIsBounded(t *testing.T) {
	b := newBench(t)
	b.app("app_1")
	for i := range maxQueue {
		b.s.queue = append(b.s.queue, fmt.Sprint(i))
	}
	if code, raw := b.call("owner", "POST", "/apps/app_1/scan", ""); code != 429 || b.get("app_1").Status != "never" {
		t.Error(code, raw)
	}
}

func TestFailedScan(t *testing.T) {
	b := newBench(t)
	b.app("app_1")
	b.code["c1"] = map[string]string{"a.txt": token(1)}
	b.failed = core.Conflict("gone", core.T("The commit is gone.", "Commit artık yok.")).With(fmt.Errorf("inner detail"))
	b.run()
	b.live("app_1", "c1")
	b.wait("failure", func() bool { return b.get("app_1").Status == "failed" })
	if code, raw := b.call("owner", "GET", "/apps/app_1/scan", ""); code != 200 || !strings.Contains(raw, "Commit artık yok.") || strings.Contains(raw, "inner") {
		t.Error(raw)
	}
	b.with(func() { b.failed = nil })
	// News about the same version does not try again and again; the regular look does.
	b.s.look(context.Background(), false)
	if v := b.get("app_1"); v.Status != "failed" {
		t.Errorf("tried again at once: %s", v.Status)
	}
	b.s.look(context.Background(), true)
	if v := b.scanned("app_1", "c1"); len(v.Findings) != 1 || !v.Error.IsZero() {
		t.Errorf("%+v", v)
	}
}

func TestRestartInTheMiddle(t *testing.T) {
	b := newBench(t)
	b.app("app_1")
	b.code["c1"] = map[string]string{"a.txt": token(1)}
	b.hold = make(chan struct{})
	b.run()
	b.live("app_1", "c1")
	b.wait("checkout", func() bool { n := 0; b.with(func() { n = len(b.took) }); return n == 1 })
	b.stop()
	work := filepath.Join(b.s.o.DataDir, "work")
	if left, _ := os.ReadDir(work); len(left) != 0 {
		t.Error("the code is still there after a normal stop")
	}
	b.must(os.MkdirAll(filepath.Join(work, "scan-crashed", "a"), 0o700))
	b.must(os.MkdirAll(filepath.Join(work, "dep_other"), 0o700))
	if v := b.get("app_1"); v.Status != "running" {
		t.Fatalf("status %s", v.Status)
	}

	// Without automatic scans we can see how the interrupted one is left.
	b.must(b.st.SetSetting(context.Background(), settingsKey, Settings{}))
	b.app("app_2")
	b.hold, b.head = nil, "c1"
	b.s = New(b.s.o)
	b.must(b.s.enqueue(context.Background(), "app_2", jobScan)) // asked for before Run had begun
	b.run()
	b.scanned("app_2", "c1")
	v := b.get("app_1")
	if v.Status != "failed" || !strings.Contains(v.Error.EN, "restarted") || v.FinishedAt == 0 {
		t.Errorf("%+v", v)
	}
	if left, _ := os.ReadDir(work); len(left) != 1 || left[0].Name() != "dep_other" {
		t.Errorf("left: %v", left)
	}
	b.must(b.st.SetSetting(context.Background(), settingsKey, Settings{AfterDeploy: true}))
	b.s.look(context.Background(), false) // it never finished, so any news is reason enough to do it again
	b.scanned("app_1", "c1")
}

func TestPackagesAreAskedAboutAgain(t *testing.T) {
	b := newBench(t)
	b.app("app_1")
	b.code["c1"] = map[string]string{"requirements.txt": "flask==1.0", "a.txt": token(1)}
	b.run()
	b.live("app_1", "c1")
	if v := b.scanned("app_1", "c1"); len(v.Findings) != 1 || v.Online {
		t.Fatalf("%+v", v)
	}
	if len(b.osv.asked) != 0 {
		t.Fatal("osv.dev was asked although it is off")
	}
	b.osv.with(func() {
		b.osv.hits["flask@1.0"] = []string{"GHSA-1111"}
		b.osv.entries["GHSA-1111"] = entry("PyPI", "flask", `"database_specific":{"severity":"HIGH"}`, "0 2.0")
	})
	// Turning it on is enough: the packages are known, so no checkout is needed.
	if code, raw := b.call("owner", "PUT", "/scan/settings", `{"online":true}`); code != 200 || raw != `{"online":true,"afterDeploy":true}` {
		t.Fatal(code, raw)
	}
	b.wait("new finding", func() bool { return len(b.get("app_1").Findings) == 2 })
	v := b.get("app_1")
	if v.Status != "done" || !v.Online || v.Counts != (Counts{Critical: 1, High: 1}) {
		t.Errorf("%+v", v)
	}
	b.wait("message", func() bool { n := 0; b.with(func() { n = len(b.told) }); return n == 2 })

	fresh, err := b.s.outdated(context.Background(), core.Now()-1000)
	stale, err2 := b.s.outdated(context.Background(), core.Now()+1000)
	if err != nil || err2 != nil || len(fresh) != 0 || len(stale) != 1 {
		t.Errorf("asked again too early or never: %v %v %v %v", fresh, stale, err, err2)
	}

	// While osv.dev is away the last answer stays, and a full scan says what is missing.
	b.osv.with(func() { b.osv.down = true })
	b.s.askAgain(context.Background(), "app_1")
	if v := b.get("app_1"); len(v.Findings) != 2 {
		t.Errorf("%+v", v)
	}
	b.code["c2"] = b.code["c1"]
	b.live("app_1", "c2")
	if v := b.scanned("app_1", "c2"); len(v.Findings) != 1 || len(v.Notes) != 1 {
		t.Errorf("%+v", v)
	}
	b.osv.with(func() { b.osv.down = false })
	b.s.askAgain(context.Background(), "app_1")
	if v := b.get("app_1"); len(v.Findings) != 2 || len(v.Notes) != 0 {
		t.Errorf("%+v", v)
	}
	b.with(func() {
		if len(b.took) != 2 || len(b.told) != 2 {
			t.Errorf("%d checkouts, told %d times", len(b.took), len(b.told))
		}
	})
}

func TestAfterDeployCanBeOff(t *testing.T) {
	b := newBench(t)
	b.app("app_1")
	b.live("app_1", "c1")
	b.must(b.st.SetSetting(context.Background(), settingsKey, Settings{}))
	b.s.look(context.Background(), true)
	if len(b.s.queue) != 0 {
		t.Error("scanned although it is off")
	}
}
