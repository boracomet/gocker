package alerts

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/metrics"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

type fakeUsage struct {
	m    metrics.Reading
	ok   bool
	apps []metrics.AppUsage
}

func (f *fakeUsage) Reading() (metrics.Reading, bool) { return f.m, f.ok }
func (f *fakeUsage) AppUsage() []metrics.AppUsage     { return f.apps }

type events []core.Event

func (e *events) Notify(_ context.Context, v core.Event) { *e = append(*e, v) }

type world struct {
	s    *Service
	u    *fakeUsage
	sent *events
	now  time.Time
}

func setup(t *testing.T) *world {
	t.Helper()
	dir := t.TempDir()
	box, err := secret.Open(dir, "test")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, filepath.Join(dir, "db")), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	w := &world{u: &fakeUsage{}, sent: &events{}, now: time.UnixMilli(1_700_000_000_000)}
	w.s = New(Options{Store: st, Notify: w.sent, Audit: st})
	w.s.usage, w.s.now = w.u, func() time.Time { return w.now }
	return w
}

// disk moves time forward and checks with the disk at pct percent; pct < 0 means nothing was measured.
func (w *world) disk(t *testing.T, after time.Duration, pct int) {
	t.Helper()
	w.now = w.now.Add(after)
	w.u.ok = pct >= 0
	w.u.m = metrics.Reading{Sample: metrics.Sample{At: w.now.UnixMilli(), DiskUsed: 1}, DiskOK: true, DiskTotal: 100, FullUsed: uint64(max(pct, 0)), FullTotal: 100}
	if err := w.s.check(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (w *world) hold(t *testing.T, total time.Duration, pct int) {
	for range int(total / (10 * time.Second)) {
		w.disk(t, 10*time.Second, pct)
	}
}

func TestFireResolveRestart(t *testing.T) {
	w := setup(t)
	ctx := context.Background()
	if err := w.s.seed(ctx); err != nil {
		t.Fatal(err)
	}
	if err := w.s.seed(ctx); err != nil {
		t.Fatal(err)
	}
	rules, _ := w.s.rules(ctx)
	if len(rules) != 3 {
		t.Fatalf("default rules: %d", len(rules))
	}
	// A dip restarts the clock; a gap neither fires nor counts.
	w.hold(t, 9*time.Minute, 90)
	w.disk(t, 10*time.Second, 80)
	w.hold(t, 9*time.Minute, 90)
	w.disk(t, time.Hour, -1)
	w.hold(t, 9*time.Minute, 90)
	if len(*w.sent) != 0 {
		t.Fatalf("fired too early: %d", len(*w.sent))
	}
	w.hold(t, 2*time.Minute, 90)
	if len(*w.sent) != 1 || (*w.sent)[0].Kind != core.EventAlertFiring || !strings.Contains((*w.sent)[0].Body.TR, "%90") {
		t.Fatalf("firing: %+v", *w.sent)
	}

	// Restart: the alert is still firing and nobody is told again.
	again := New(Options{Store: w.s.st, Notify: w.sent, Audit: w.s.st})
	again.usage, again.now = w.u, w.s.now
	w.s = again
	w.hold(t, 15*time.Minute, 90)
	w.hold(t, 5*time.Minute, 82) // below the threshold but inside the hysteresis
	w.hold(t, 50*time.Second, 70)
	w.disk(t, time.Hour, -1)
	if len(*w.sent) != 1 {
		t.Fatalf("resolved too early or told twice: %d", len(*w.sent))
	}
	w.hold(t, 80*time.Second, 70)
	if len(*w.sent) != 2 || (*w.sent)[1].Kind != core.EventAlertResolved {
		t.Fatalf("resolved: %+v", *w.sent)
	}
	var open int
	_ = w.s.st.DB.QueryRow(`SELECT COUNT(*) FROM alert_events WHERE resolved_at = 0`).Scan(&open)
	if open != 0 {
		t.Fatal("event left open")
	}
}

func TestObserved(t *testing.T) {
	now := time.UnixMilli(1_000_000_000)
	w := setup(t)
	w.u.ok, w.u.m = true, metrics.Reading{Sample: metrics.Sample{At: now.UnixMilli(), Load1: 8}, LoadOK: true, MemOK: true, MemTotal: 1000, Cores: 4}
	apps := []metrics.AppUsage{{AppID: "a", MemoryBytes: 50, MemoryLimit: 100, At: now.UnixMilli()}, {AppID: "b", MemoryBytes: 50, At: now.UnixMilli()}}
	for _, c := range []struct {
		r    rule
		at   time.Time
		want float64
		ok   bool
	}{
		{rule{Metric: "load"}, now, 2, true},
		{rule{Metric: "load"}, now.Add(time.Minute), 0, false},
		{rule{Metric: "disk"}, now, 0, false},
		{rule{Metric: "memory", AppID: "a"}, now, 50, true},
		{rule{Metric: "memory", AppID: "b"}, now, 5, true},
		{rule{Metric: "memory", AppID: "gone"}, now, 0, false},
		{rule{Metric: "cpu", AppID: "a"}, now.Add(time.Hour), 0, false},
	} {
		here := w.s.here(c.at)
		v, ok := ofMachine(c.r.Metric, here)
		if c.r.AppID != "" {
			v, ok = ofApp(c.r, c.at, apps, []core.MachineState{here})
		}
		if v != c.want || ok != c.ok {
			t.Errorf("%+v: %v %v", c.r, v, ok)
		}
	}
}

func TestRoutes(t *testing.T) {
	w := setup(t)
	ctx := context.Background()
	if err := w.s.st.CreateApp(ctx, core.App{ID: "a", Slug: "a", Name: "a", Source: "image", Driver: "docker", CreatedBy: "x"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	do := func(p *core.Principal, method, url, body string) (int, string) {
		r := gin.New()
		g := r.Group("", func(c *gin.Context) { httpx.SetUser(c, p) })
		w.s.Routes(nil, g)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(method, url, strings.NewReader(body)))
		return rec.Code, rec.Body.String()
	}
	manager := &core.Principal{UserID: "m", Caps: []core.Cap{core.CapAlerts, core.CapMonitoring}}
	admin := &core.Principal{UserID: "o", Caps: []core.Cap{core.CapAll}}
	viewer := &core.Principal{UserID: "v", Caps: []core.Cap{core.CapMonitoring}}
	ok := `{"metric":"memory","threshold":80,"forSeconds":60,"appId":"a","enabled":true}`
	for _, c := range []struct {
		p    *core.Principal
		body string
		want int
	}{
		{viewer, ok, 403},
		{manager, ok, 404}, // may manage alerts but cannot see the app
		{admin, ok, 200},
		{admin, `{"metric":"disk","threshold":80,"forSeconds":60,"appId":"a","enabled":true}`, 400},
		{admin, `{"metric":"cpu","threshold":101,"forSeconds":60,"enabled":true}`, 400},
		{admin, `{"metric":"cpu","threshold":50,"forSeconds":5,"enabled":true}`, 400},
		{admin, `{"metric":"errors","threshold":5,"forSeconds":60,"enabled":true}`, 400}, // of which app?
		{admin, `{"metric":"slow","threshold":1500,"forSeconds":60,"appId":"a","enabled":true}`, 200},
		{admin, `{"metric":"gpu","threshold":50,"forSeconds":60,"enabled":true}`, 400},
	} {
		if code, body := do(c.p, http.MethodPost, "/alerts", c.body); code != c.want {
			t.Errorf("%s: %d %s", c.body, code, body)
		}
	}
	rules, _ := w.s.rules(ctx)
	if code, _ := do(manager, http.MethodDelete, "/alerts/"+rules[0].ID, ""); code != 404 {
		t.Error("deleted a rule of an invisible app")
	}
	if _, body := do(viewer, http.MethodGet, "/alerts", ""); !strings.Contains(body, `"rules":[]`) || !strings.Contains(body, `"history":[]`) {
		t.Errorf("hidden app leaked: %s", body)
	}
	if code, _ := do(admin, http.MethodDelete, "/alerts/"+rules[0].ID, ""); code != 200 {
		t.Error("delete failed")
	}
	w.s.visits = func(string) (float64, float64, bool) { return 7, 2500, true }
	for metric, want := range map[string]float64{metricErrors: 7, metricSlow: 2500} {
		if v, ok := w.s.visitors(rule{Metric: metric, AppID: "a"}); v != want || !ok {
			t.Errorf("%s: %v %v", metric, v, ok)
		}
	}
}

// look checks every ten seconds for total, with the disk and memory of the machine at pct percent.
func (w *world) look(total time.Duration, pct uint64) (last error) {
	for range int(total / checkEvery) {
		w.now = w.now.Add(checkEvery)
		w.u.ok = true
		w.u.m = metrics.Reading{Sample: metrics.Sample{At: w.now.UnixMilli(), MemUsed: pct}, FullUsed: pct, FullTotal: 100, MemOK: true, MemTotal: 100}
		last = w.s.check(context.Background())
	}
	return last
}

func kinds(e events) string {
	var out []string
	for _, v := range e {
		out = append(out, v.Kind)
	}
	return strings.Join(out, " ")
}

// A full disk cannot store the alert. It must be told all the same, and the other rules must go on.
func TestTellsWhenTheDatabaseIsFull(t *testing.T) {
	storetest.FileOnly(t)
	w := setup(t)
	if err := w.s.seed(context.Background()); err != nil {
		t.Fatal(err)
	}
	exec := func(q string) {
		if _, err := w.s.st.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TRIGGER full BEFORE INSERT ON alert_events BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`)
	if err := w.look(33*time.Minute, 100); err == nil {
		t.Error("the failure must reach the log")
	}
	if len(*w.sent) != 2 || kinds(*w.sent) != "alert.firing alert.firing" {
		t.Fatalf("disk and memory must each be told once: %s", kinds(*w.sent))
	}
	if a, b := (*w.sent)[0], (*w.sent)[1]; a.Key == "" || a.Key == b.Key {
		t.Errorf("two rules must not look like one message: %q %q", a.Key, b.Key)
	}
	// As soon as there is room the row follows, with the time it really started.
	exec(`DROP TRIGGER full`)
	if err := w.look(checkEvery, 100); err != nil {
		t.Fatal(err)
	}
	var rows int
	var latest int64
	if err := w.s.st.DB.QueryRow(`SELECT COUNT(*), MAX(started_at) FROM alert_events WHERE resolved_at = 0`).Scan(&rows, &latest); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || latest > w.now.Add(-20*time.Minute).UnixMilli() {
		t.Errorf("rows %d, started %d", rows, latest)
	}
	if _ = w.look(2*time.Minute, 10); kinds(*w.sent) != "alert.firing alert.firing alert.resolved alert.resolved" {
		t.Error(kinds(*w.sent))
	}
}

// app checks for total while app "a" uses pct percent of its memory; pct < 0 means it is not measured.
func (w *world) app(t *testing.T, total time.Duration, pct int) {
	t.Helper()
	for range int(total / checkEvery) {
		w.now = w.now.Add(checkEvery)
		w.u.apps = nil
		if pct >= 0 {
			w.u.apps = []metrics.AppUsage{{AppID: "a", MemoryBytes: uint64(pct), MemoryLimit: 100, At: w.now.UnixMilli()}}
		}
		if err := w.s.check(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

func appWorld(t *testing.T) *world {
	t.Helper()
	w, ctx := setup(t), context.Background()
	if err := w.s.st.CreateApp(ctx, core.App{ID: "a", Slug: "a", Name: "Blog", Source: "image", Driver: "docker", Desired: core.StateRunning, CreatedBy: "x"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.st.DB.Exec(`INSERT INTO alert_rules (id, metric, threshold, for_seconds, app_id, enabled, created_at) VALUES ('r','memory',80,60,'a',1,1)`); err != nil {
		t.Fatal(err)
	}
	w.app(t, 2*time.Minute, 95)
	if kinds(*w.sent) != "alert.firing" {
		t.Fatal(kinds(*w.sent))
	}
	return w
}

func TestAlertOfAStoppedAppEnds(t *testing.T) {
	w := appWorld(t)
	w.app(t, 5*time.Minute, -1) // a short gap proves nothing
	if len(*w.sent) != 1 {
		t.Fatal("closed after a gap")
	}
	if err := w.s.st.SetAppDesired(context.Background(), "a", core.StateStopped); err != nil {
		t.Fatal(err)
	}
	w.app(t, time.Hour, -1)
	if kinds(*w.sent) != "alert.firing alert.resolved" || !strings.Contains((*w.sent)[1].Title.EN, "Blog is stopped") {
		t.Fatalf("%+v", *w.sent)
	}
	var open int
	if err := w.s.st.DB.QueryRow(`SELECT COUNT(*) FROM alert_events WHERE resolved_at = 0`).Scan(&open); err != nil || open != 0 {
		t.Error("left open", open, err)
	}
}

func TestAlertOfAnAppWithoutFiguresEnds(t *testing.T) {
	w := appWorld(t)
	// Gocker starts again and never sees the app: the time counts from the start, not from 1970.
	again := New(Options{Store: w.s.st, Notify: w.sent, Audit: w.s.st})
	again.usage, again.now = w.u, w.s.now
	w.s = again
	w.app(t, 5*time.Minute, -1)
	if len(*w.sent) != 1 {
		t.Fatal("closed at once after a restart")
	}
	w.app(t, 10*time.Minute, -1)
	if len(*w.sent) != 2 || !strings.Contains((*w.sent)[1].Body.EN, "does not know") {
		t.Fatalf("%+v", *w.sent)
	}
}

// The history takes metric and app from the rule, so another rule under the same ID must not inherit it.
func TestChangedRuleStartsANewHistory(t *testing.T) {
	w := appWorld(t)
	gin.SetMode(gin.TestMode)
	do := func(p *core.Principal, method, url, body string) string {
		r := gin.New()
		w.s.Routes(nil, r.Group("", func(c *gin.Context) { httpx.SetUser(c, p) }))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(method, url, strings.NewReader(body)))
		return rec.Body.String()
	}
	admin := &core.Principal{UserID: "o", Caps: []core.Cap{core.CapAll}}
	stranger := &core.Principal{UserID: "v", Caps: []core.Cap{core.CapMonitoring}}
	do(admin, http.MethodPut, "/alerts/r", `{"metric":"memory","threshold":70,"forSeconds":60,"appId":"a","enabled":true}`)
	if body := do(admin, http.MethodGet, "/alerts", ""); !strings.Contains(body, `"value":95`) || !strings.Contains(body, `"firing":true`) {
		t.Errorf("a new limit keeps the history: %s", body)
	}
	do(admin, http.MethodPut, "/alerts/r", `{"metric":"disk","threshold":80,"forSeconds":60,"appId":"","enabled":true}`)
	if body := do(stranger, http.MethodGet, "/alerts", ""); !strings.Contains(body, `"metric":"disk"`) || !strings.Contains(body, `"history":[]`) {
		t.Errorf("figures of a hidden app: %s", body)
	}
}

func (w *world) servers(list ...core.MachineState) {
	w.s.servers = func() []core.MachineState { return list }
}

// The rules from the start apply to every machine, each with its own alert, and a server that is silent changes nothing.
func TestServersAreWatchedToo(t *testing.T) {
	w := setup(t)
	if err := w.s.seed(context.Background()); err != nil {
		t.Fatal(err)
	}
	full := core.MachineState{ID: "srv", Name: "web-2", CPU: -1, Load: -1, DiskUsed: 96, DiskTotal: 100}
	w.servers(full)
	w.hold(t, 11*time.Minute, 40)
	if len(*w.sent) != 1 || !strings.Contains((*w.sent)[0].Title.EN, "web-2") || !strings.Contains((*w.sent)[0].Title.TR, "web-2") ||
		(*w.sent)[0].Link != "/servers" || (*w.sent)[0].Severity != core.SeverityCritical {
		t.Fatalf("%+v", *w.sent)
	}
	w.hold(t, 11*time.Minute, 90) // now the disk here as well: a message of its own
	if len(*w.sent) != 2 || (*w.sent)[0].Key == (*w.sent)[1].Key || strings.Contains((*w.sent)[1].Title.EN, "web-2") {
		t.Fatalf("%+v", *w.sent)
	}
	again := New(Options{Store: w.s.st, Notify: w.sent, Audit: w.s.st}) // Gocker starts again and tells nobody twice
	again.usage, again.now = w.u, w.s.now
	w.s = again
	w.servers(core.MachineState{ID: "srv", Name: "web-2", CPU: -1, Load: -1})
	w.hold(t, 20*time.Minute, 90)
	if len(*w.sent) != 2 {
		t.Fatalf("%+v", (*w.sent)[2:])
	}
	gin.SetMode(gin.TestMode)
	list := func() string {
		r := gin.New()
		w.s.Routes(nil, r.Group("", func(c *gin.Context) {
			httpx.SetUser(c, &core.Principal{UserID: "v", Caps: []core.Cap{core.CapMonitoring}})
		}))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/alerts", nil))
		return rec.Body.String()
	}
	if body := list(); !strings.Contains(body, `{"id":"srv","name":"web-2","firing":true,"value":null}`) || !strings.Contains(body, `"server":"web-2"`) {
		t.Error(body)
	}
	w.servers() // the server leaves the panel: its alert ends without a word
	w.hold(t, time.Minute, 90)
	var open int
	if err := w.s.st.DB.QueryRow(`SELECT COUNT(*) FROM alert_events WHERE resolved_at = 0`).Scan(&open); err != nil || open != 1 || len(*w.sent) != 2 {
		t.Error(open, err, len(*w.sent))
	}
	if body := list(); strings.Contains(body, "srv") {
		t.Error(body)
	}
}

// An app without a limit is measured against the machine it runs on, not against the panel's.
func TestAppOnAServer(t *testing.T) {
	w, ctx := setup(t), context.Background()
	app := core.App{ID: "a", Slug: "a", Name: "Blog", Source: "image", Driver: "docker", ServerID: "srv", Desired: core.StateRunning, CreatedBy: "x"}
	if err := w.s.st.CreateApp(ctx, app, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.st.DB.Exec(`INSERT INTO alert_rules (id, metric, threshold, for_seconds, app_id, enabled, created_at) VALUES ('r','memory',80,60,'a',1,1)`); err != nil {
		t.Fatal(err)
	}
	value := func(all ...core.MachineState) *float64 {
		t.Helper()
		w.servers(all...)
		w.now = w.now.Add(checkEvery)
		w.u.ok, w.u.m = true, metrics.Reading{Sample: metrics.Sample{At: w.now.UnixMilli()}, MemOK: true, MemTotal: 1 << 30}
		w.u.apps = []metrics.AppUsage{{AppID: "a", MemoryBytes: 2 << 30, At: w.now.UnixMilli()}}
		if err := w.s.check(ctx); err != nil {
			t.Fatal(err)
		}
		return w.s.state[spot{rule: "r"}].value
	}
	if v := value(core.MachineState{ID: "srv", MemUsed: 1, MemTotal: 32 << 30}); v == nil || *v != 6.25 {
		t.Error("2 of 32 GB:", v)
	}
	if v := value(core.MachineState{ID: "srv"}); v != nil {
		t.Error("the server said nothing:", *v)
	}
	admin := &core.Principal{UserID: "o", Caps: []core.Cap{core.CapAll}}
	r := rule{Metric: metricCPU, Threshold: 700, ForSeconds: 60, AppID: "a", Enabled: true}
	w.servers(core.MachineState{ID: "srv", Cores: 8})
	if err := w.s.validate(ctx, admin, r); err != nil {
		t.Error("eight cores:", err)
	}
	if r.Threshold = 801; w.s.validate(ctx, admin, r) == nil {
		t.Error("more than eight cores")
	}
	w.s.unseen = func(context.Context, core.App) bool { return true }
	for _, on := range []bool{true, false} { // switching such a rule off still works
		if err := w.s.validate(ctx, admin, rule{Metric: metricErrors, Threshold: 5, ForSeconds: 60, AppID: "a", Enabled: on}); (err == nil) == on {
			t.Error("visitors that nobody here sees", on, err)
		}
	}
}

func TestAlertOfASleepingAppEnds(t *testing.T) {
	w := appWorld(t)
	if err := w.s.st.SetAppAsleep(context.Background(), "a", 1); err != nil {
		t.Fatal(err)
	}
	w.app(t, 5*time.Minute, -1)
	if kinds(*w.sent) != "alert.firing alert.resolved" || !strings.Contains((*w.sent)[1].Title.EN, "Blog sleeps") {
		t.Fatalf("%s: %+v", kinds(*w.sent), *w.sent)
	}
}
