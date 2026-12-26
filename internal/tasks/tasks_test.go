package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

// box is a driver with one container. The command "wait" runs until somebody ends it.
type box struct {
	core.Driver
	mu   sync.Mutex
	list []core.Instance
	ran  []string
}

func (b *box) List(context.Context) ([]core.Instance, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.list, nil
}

func (b *box) Exec(ctx context.Context, id string, s core.ExecSpec) (int, error) {
	b.mu.Lock()
	b.ran = append(b.ran, id+" "+strings.Join(s.Cmd, "|"))
	b.mu.Unlock()
	if strings.HasSuffix(id, "/gone") {
		return 0, core.ErrNotFound
	}
	switch cmd := s.Cmd[2]; cmd {
	case "wait":
		<-ctx.Done()
		return 0, context.Cause(ctx)
	case "bad":
		_, _ = io.WriteString(s.Stderr, "it broke\n")
		return 3, nil
	case "much":
		for i := range 20000 {
			fmt.Fprintf(s.Stdout, "line %d\n", i)
		}
	case "odd":
		return 0, errors.New("dial unix /secret/path")
	default:
		_, _ = io.WriteString(s.Stdout, "done "+cmd)
	}
	return 0, nil
}

type told struct {
	mu   sync.Mutex
	list []core.Event
}

func (n *told) Notify(_ context.Context, e core.Event) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.list = append(n.list, e)
}

func (n *told) count() int { n.mu.Lock(); defer n.mu.Unlock(); return len(n.list) }

type lines struct {
	buf  string
	emit func(string)
}

func (l *lines) Write(p []byte) (int, error) {
	l.buf += string(p)
	for {
		a, b, ok := strings.Cut(l.buf, "\n")
		if !ok {
			return len(p), nil
		}
		l.emit(a)
		l.buf = b
	}
}

func (l *lines) Close() error {
	if l.buf != "" {
		l.emit(l.buf)
	}
	return nil
}

type world struct {
	t     *testing.T
	s     *Service
	b     *box
	notes *told
	who   *core.Principal
	r     *gin.Engine
}

func setup(t *testing.T) *world {
	keys, err := secret.Open(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, filepath.Join(t.TempDir(), "x.db")), keys)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	for _, a := range []core.App{{ID: "a", Driver: core.DriverDocker, Desired: core.StateRunning}, {ID: "p", Driver: core.DriverProcess}} {
		a.Slug, a.Name, a.Source = a.ID, a.ID, core.SourceImage
		if err := st.CreateApp(t.Context(), a, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	w := &world{t: t, notes: &told{}, b: &box{list: []core.Instance{{ID: "off", AppID: "a"}, {ID: "on", AppID: "a", Running: true}, {ID: "other", AppID: "x", Running: true}}}}
	w.s = New(Options{Store: st, Audit: st, Notify: w.notes, Drivers: core.NewDrivers(map[string]core.Driver{core.DriverDocker: w.b, core.DriverProcess: struct{ core.Driver }{}}),
		Lines: func(_ context.Context, _ string, emit func(string)) (io.WriteCloser, error) {
			return &lines{emit: emit}, nil
		}})
	w.who = &core.Principal{UserID: "u", Caps: []core.Cap{core.CapAll}}
	gin.SetMode(gin.TestMode)
	w.r = gin.New()
	w.s.Routes(nil, w.r.Group("", func(c *gin.Context) { httpx.SetUser(c, w.who) }))
	return w
}

// begin runs the service until the test ends, and returns a function that ends it earlier.
func (w *world) begin() func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); w.s.Run(ctx) }()
	w.until("the service runs", func() bool { w.s.mu.Lock(); defer w.s.mu.Unlock(); return w.s.base != nil })
	end := func() { cancel(); <-done }
	w.t.Cleanup(end)
	return end
}

func (w *world) until(what string, ok func() bool) {
	w.t.Helper()
	for end := time.Now().Add(30 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			w.t.Fatalf("waited too long: %s", what)
		}
	}
}

func (w *world) do(method, url, in string, out any) int {
	w.t.Helper()
	rec := httptest.NewRecorder()
	w.r.ServeHTTP(rec, httptest.NewRequest(method, url, strings.NewReader(in)))
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			w.t.Fatalf("%s: %s", err, rec.Body)
		}
	}
	return rec.Code
}

func (w *world) add(command string) string {
	w.t.Helper()
	var out struct{ Item view }
	if code := w.do("POST", "/apps/a/tasks", fmt.Sprintf(`{"command":%q,"schedule":"0 0 1 1 *"}`, command), &out); code != 200 || out.Item.ID == "" {
		w.t.Fatalf("%d", code)
	}
	return out.Item.ID
}

// byHand runs a task and returns how it ended, with its output.
func (w *world) byHand(id string) (record, string) {
	w.t.Helper()
	var out struct{ Run string }
	if code := w.do("POST", "/apps/a/tasks/"+id+"/run", "", &out); code != 200 {
		w.t.Fatalf("%d", code)
	}
	return w.ended(id, out.Run)
}

func (w *world) ended(id, run string) (record, string) {
	w.t.Helper()
	var got struct {
		Run    record
		Output string
	}
	w.until("the run ends", func() bool {
		w.s.mu.Lock()
		_, busy := w.s.busy[id]
		w.s.mu.Unlock()
		return !busy && w.do("GET", "/apps/a/tasks/"+id+"/runs/"+run, "", &got) == 200 && got.Run.EndedAt > 0
	})
	return got.Run, got.Output
}

func TestRuns(t *testing.T) {
	w := setup(t)
	w.begin()
	ok := w.add("clean up")
	if r, out := w.byHand(ok); r.Status != runOK || out != "done clean up" || !r.ByHand {
		t.Errorf("%+v %q", r, out)
	}
	if w.b.ran[0] != "on /bin/sh|-c|clean up" {
		t.Errorf("ran %q", w.b.ran)
	}
	bad := w.add("bad")
	for range 3 {
		if r, out := w.byHand(bad); r.Status != runFailed || r.Code != 3 || out != "it broke" || r.Problem.IsZero() {
			t.Errorf("%+v %q", r, out)
		}
	}
	if w.notes.count() != 1 {
		t.Errorf("told %d times about one trouble", w.notes.count())
	}
	if e := w.notes.list[0]; e.Kind != core.EventTaskFailed || e.Title.EN != "The task “bad” of a failed" || e.Title.TR != "a uygulamasının “bad” görevi başarısız oldu" {
		t.Errorf("%+v", e)
	}
	if r, _ := w.byHand(w.add("odd")); r.Status != runFailed || strings.Contains(r.Problem.EN, "/secret") {
		t.Errorf("%+v", r)
	}
	_, out := w.byHand(w.add("much"))
	if len(out) > maxOutput+10 || !strings.HasPrefix(out, "…\n") || !strings.HasSuffix(out, "line 19999") {
		t.Errorf("%d characters, from %q", len(out), out[:20])
	}
	for range keepRuns + 3 {
		w.byHand(ok)
	}
	var h struct{ Runs []record }
	if w.do("GET", "/apps/a/tasks/"+ok+"/runs", "", &h); len(h.Runs) != keepRuns {
		t.Errorf("%d runs are kept", len(h.Runs))
	}
}

func TestEnding(t *testing.T) {
	w := setup(t)
	end := w.begin()
	id := w.add("wait")
	var one, two struct{ Run string }
	w.do("POST", "/apps/a/tasks/"+id+"/run", "", &one)
	if code := w.do("POST", "/apps/a/tasks/"+id+"/run", "", nil); code != 409 {
		t.Errorf("twice at once: %d", code)
	}
	w.do("POST", "/apps/a/tasks/"+id+"/stop", "", nil)
	if r, _ := w.ended(id, one.Run); r.Status != runStopped {
		t.Errorf("%+v", r)
	}
	w.do("PUT", "/apps/a/tasks/"+id, `{"command":"wait","schedule":"@daily","timeout":1}`, nil)
	if r, _ := w.byHand(id); r.Status != runTimeout {
		t.Errorf("%+v", r)
	}
	w.do("PUT", "/apps/a/tasks/"+id, `{"command":"wait","schedule":"@daily"}`, nil)
	w.do("POST", "/apps/a/tasks/"+id+"/run", "", &two)
	end()
	if r, _ := w.ended(id, two.Run); r.Status != runInterrupted {
		t.Errorf("%+v", r)
	}
	if code := w.do("POST", "/apps/a/tasks/"+id+"/run", "", nil); code != 409 {
		t.Errorf("after the end: %d", code)
	}
	if n := w.notes.count(); n != 1 { // only for the one that took too long
		t.Errorf("told %d times", n)
	}
}

func TestStoppedApp(t *testing.T) {
	w := setup(t)
	w.begin()
	w.b.list = nil
	id := w.add("x")
	if r, _ := w.byHand(id); r.Status != runFailed {
		t.Errorf("an app that should run: %+v", r)
	}
	if _, err := w.s.st.DB.Exec(`UPDATE apps SET desired='stopped' WHERE id='a'`); err != nil {
		t.Fatal(err)
	}
	if r, _ := w.byHand(id); r.Status != runSkipped {
		t.Errorf("a stopped app: %+v", r)
	}
}

func TestOnTime(t *testing.T) {
	w := setup(t)
	var mu sync.Mutex
	now := time.Date(2026, 5, 4, 10, 0, 30, 0, time.UTC)
	set := func(at time.Time) { mu.Lock(); now = at; mu.Unlock(); w.s.poke() }
	w.s.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	id := w.add("tick")
	w.do("PUT", "/apps/a/tasks/"+id, `{"command":"tick","schedule":"*/5 * * * *"}`, nil)
	off := w.add("off")
	w.do("PUT", "/apps/a/tasks/"+off, `{"command":"off","schedule":"* * * * *","enabled":false}`, nil)
	w.begin()
	ran := func() int { w.b.mu.Lock(); defer w.b.mu.Unlock(); return len(w.b.ran) }
	time.Sleep(30 * time.Millisecond)
	if ran() != 0 {
		t.Fatal("too early")
	}
	set(time.Date(2026, 5, 4, 10, 5, 0, 0, time.UTC))
	w.until("the first run", func() bool { return ran() == 1 })
	w.until("the end of it", func() bool { return !w.s.Busy() }) // the next one is left out as long as it goes on
	set(time.Date(2026, 5, 4, 10, 5, 40, 0, time.UTC))
	time.Sleep(30 * time.Millisecond)
	set(time.Date(2026, 5, 4, 10, 10, 1, 0, time.UTC))
	w.until("the second run", func() bool { return ran() == 2 })
	set(time.Date(2026, 5, 4, 18, 2, 0, 0, time.UTC)) // the machine slept
	var h struct{ Runs []record }
	w.until("an entry about it", func() bool {
		w.do("GET", "/apps/a/tasks/"+id+"/runs", "", &h)
		return len(h.Runs) == 3
	})
	if ran() != 2 {
		t.Errorf("%d runs: what was missed is not made up for", ran())
	}
	if r := h.Runs[0]; r.Status != runSkipped || r.Problem.EN != textMissed.EN || r.StartedAt != time.Date(2026, 5, 4, 10, 15, 0, 0, time.UTC).UnixMilli() {
		t.Errorf("nobody can see what was missed: %+v", r)
	}
}

func TestInputAndRights(t *testing.T) {
	w := setup(t)
	for _, in := range []string{`{"command":"","schedule":"@daily"}`, `{"command":"a","schedule":"daily"}`, `{"command":"a","schedule":"0 0 30 2 *"}`, `{"command":"a","schedule":"@daily","timeout":-1}`, `{"command":"a","schedule":"@daily","name":"` + strings.Repeat("x", 61) + `"}`} {
		if code := w.do("POST", "/apps/a/tasks", in, nil); code != 400 {
			t.Errorf("%s: %d", in, code)
		}
	}
	if code := w.do("POST", "/apps/p/tasks", `{"command":"a","schedule":"@daily"}`, nil); code != 409 {
		t.Errorf("an app without a container: %d", code)
	}
	id := w.add("echo top-secret")
	var sealed string
	if err := w.s.st.DB.QueryRow(`SELECT command_enc FROM app_tasks WHERE id=?`, id).Scan(&sealed); err != nil || strings.Contains(sealed, "top-secret") {
		t.Errorf("stored as %q, %v", sealed, err)
	}
	if code := w.do("GET", "/apps/p/tasks/"+id+"/runs", "", nil); code != 404 {
		t.Errorf("through another app: %d", code)
	}
	w.who = &core.Principal{UserID: "v"}
	if code := w.do("GET", "/apps/a/tasks", "", nil); code != 404 {
		t.Errorf("for a stranger: %d", code)
	}
}

func TestAdopt(t *testing.T) {
	w := setup(t)
	a, err := w.s.st.App(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.s.Adopt(t.Context(), w.who, a, core.Task{Name: strings.Repeat("ü", 70), Command: " clean\r\nall ", Schedule: "@daily", Timeout: 86400}); err != nil {
		t.Fatal(err)
	}
	var list struct{ Items []task }
	if w.do("GET", "/apps/a/tasks", "", &list); len(list.Items) != 1 || list.Items[0].Command != "clean\nall" || list.Items[0].Enabled || len([]rune(list.Items[0].Name)) != 60 {
		t.Errorf("%+v", list)
	}
	for code, x := range map[string]core.Task{"bad_schedule": {Command: "a", Schedule: "0 3 L * *", Timeout: 5}, "no_such_service": {Command: "a", Schedule: "@daily", Service: "db", Timeout: 5}} {
		var known *core.Error
		if err := w.s.Adopt(t.Context(), w.who, a, x); !errors.As(err, &known) || known.Code != code {
			t.Errorf("%s: %v", code, err)
		}
	}
	for range perApp - 1 {
		if err := w.s.Adopt(t.Context(), w.who, a, core.Task{Command: "a", Schedule: "@daily", Timeout: 5}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.s.Adopt(t.Context(), w.who, a, core.Task{Command: "a", Schedule: "@daily", Timeout: 5}); err == nil {
		t.Error("more than an app can have")
	}
}

// An app on another server has its container there.
func TestTaskOnServer(t *testing.T) {
	w := setup(t)
	far := &box{list: []core.Instance{{ID: "there", AppID: "f", Running: true}}}
	if err := w.s.st.CreateApp(t.Context(), core.App{ID: "f", Slug: "f", Name: "f", Source: core.SourceImage, Driver: core.DriverDocker, ServerID: "srv_far", Desired: core.StateRunning}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if code := w.do("POST", "/apps/f/tasks", `{"command":"ok","schedule":"@daily"}`, nil); code != 409 {
		t.Errorf("a server nobody knows: %d", code)
	}
	w.s.o.Drivers.Set(core.Place(core.DriverDocker, "srv_far"), far)
	if code, err := w.s.exec(t.Context(), core.App{ID: "f", Driver: core.DriverDocker, ServerID: "srv_far"}, task{Command: "ok", Timeout: 5}, &tail{}); code != 0 || err != nil {
		t.Errorf("%d %v", code, err)
	}
	if w.s.Busy() {
		t.Error("busy without a task")
	}
}

// Commands of a project run in the service somebody chose, or in the one that answers visitors. A trusted project can reach
// the machine from there.
func TestTasksOfAProject(t *testing.T) {
	w := setup(t)
	b := &box{list: []core.Instance{{ID: "c1", AppID: "c1"}, {ID: "c2", AppID: "c2", Running: true}}} // a part of c1 is broken
	w.s.o.Drivers.Set(core.DriverCompose, b)
	for id, c := range map[string]core.Compose{"c1": {Service: "web"}, "c2": {Service: "web", Trusted: true}, "c3": {}} {
		if err := w.s.st.CreateApp(t.Context(), core.App{ID: id, Slug: id, Name: id, Source: core.SourceCompose, Driver: core.DriverCompose, Compose: c, CreatedBy: "u2", Desired: core.StateRunning}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	const body = `{"command":"ok","schedule":"@daily"}`
	if code := w.do("POST", "/apps/c2/tasks", body, nil); code != 200 {
		t.Errorf("a trusted project, by an administrator: %d", code)
	}
	if code := w.do("POST", "/apps/c3/tasks", body, nil); code != 400 {
		t.Errorf("a project where nothing answers visitors, and no service: %d", code)
	}
	for path, want := range map[string]string{"/apps/c1/tasks web": "", "/apps/c1/tasks db": "db", "/apps/c3/tasks worker": "worker", "/apps/c1/tasks a/b": "400", "/apps/a/tasks db": "400"} {
		path, service, _ := strings.Cut(path, " ")
		var made struct{ Item task }
		code := w.do("POST", path, `{"command":"ok","schedule":"@daily","service":"`+service+`"}`, &made)
		if want == "400" && code != 400 || want != "400" && (code != 200 || made.Item.Service != want) {
			t.Errorf("%s %s: %d %q", path, service, code, made.Item.Service)
		}
		if code != 200 {
			continue
		}
		var list struct {
			Items    []task
			Possible bool
		}
		if w.do("GET", path, "", &list); !list.Possible || !slices.ContainsFunc(list.Items, func(x task) bool { return x.ID == made.Item.ID && x.Service == want }) {
			t.Errorf("%s: %+v", path, list)
		}
	}
	for _, x := range []struct {
		service, desired, main, ran, problem string
	}{
		{"", core.StateRunning, "web", "c1 /bin/sh|-c|ok", ""},
		{"db", core.StateRunning, "web", "c1/db /bin/sh|-c|ok", ""},
		{"db", core.StateRunning, "", "c1/db /bin/sh|-c|ok", ""},
		{"db", core.StateStopped, "web", "", "not_running"},
		{"", core.StateRunning, "", "", "no_part"},
		{"gone", core.StateRunning, "web", "c1/gone /bin/sh|-c|ok", "no_part"},
	} {
		b.ran = nil
		_, err := w.s.exec(t.Context(), core.App{ID: "c1", Driver: core.DriverCompose, Desired: x.desired, Compose: core.Compose{Service: x.main}}, task{Command: "ok", Service: x.service, Timeout: 5}, &tail{})
		var known *core.Error
		if got := strings.Join(b.ran, " "); got != x.ran || (err == nil) != (x.problem == "") || errors.As(err, &known) && known.Code != x.problem {
			t.Errorf("%+v: %q, %v", x, got, err)
		}
	}
	for _, p := range []*core.Principal{
		{UserID: "u2", Caps: []core.Cap{core.CapAppsCreate}}, // made it, before it was trusted
		{UserID: "u3", Grants: []core.Grant{{Kind: core.GrantApp, TargetID: "c1", Level: core.LevelManage}, {Kind: core.GrantApp, TargetID: "c2", Level: core.LevelManage}}},
	} {
		w.who = p
		if code := w.do("POST", "/apps/c1/tasks", body, nil); code != 200 {
			t.Errorf("%s, a project in its own containers: %d", p.UserID, code)
		}
		if code := w.do("POST", "/apps/c2/tasks", body, nil); code != 403 && code != 404 {
			t.Errorf("%s got into a trusted project: %d", p.UserID, code)
		}
	}
}

// A task that was due while Gocker was away runs when that was only a moment ago. Otherwise people can read that it did not.
func TestDueWhileGockerWasAway(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 5, 4, h, m, 0, 0, time.UTC) }
	for back, want := range map[time.Time]string{at(3, 1): runOK, at(4, 0): runSkipped, at(2, 59): ""} {
		w := setup(t)
		var mu sync.Mutex
		now := at(2, 0)
		w.s.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
		w.s.again = time.Millisecond
		id := w.add("dump")
		w.do("PUT", "/apps/a/tasks/"+id, `{"command":"dump","schedule":"0 3 * * *"}`, nil)
		end := w.begin()
		next := func() (n int64) {
			if err := w.s.st.DB.QueryRow(`SELECT next_at FROM app_tasks WHERE id=?`, id).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		w.until("the plan is saved", func() bool { return next() == at(3, 0).UnixMilli() })
		end()

		mu.Lock()
		now = back
		mu.Unlock()
		w.b.mu.Lock()
		w.b.list = nil // the whole machine was away, and the app needs a moment
		w.b.mu.Unlock()
		w.begin()
		if want == runOK {
			w.until("the task waits for its app", func() bool { return w.s.Busy() })
			w.b.mu.Lock()
			w.b.list = []core.Instance{{ID: "on", AppID: "a", Running: true}}
			w.b.mu.Unlock()
		}
		var h struct{ Runs []record }
		if want == "" {
			w.until("the plan is read", func() bool { w.s.mu.Lock(); defer w.s.mu.Unlock(); return w.s.base != nil })
			if w.do("GET", "/apps/a/tasks/"+id+"/runs", "", &h); len(h.Runs) != 0 || next() != at(3, 0).UnixMilli() {
				t.Errorf("not due yet: %+v", h.Runs)
			}
			continue
		}
		w.until("the plan goes on", func() bool { return next() == at(3, 0).AddDate(0, 0, 1).UnixMilli() })
		w.until("an entry", func() bool {
			w.do("GET", "/apps/a/tasks/"+id+"/runs", "", &h)
			return len(h.Runs) == 1 && h.Runs[0].EndedAt > 0
		})
		if h.Runs[0].Status != want {
			t.Errorf("%s: %+v", back, h.Runs[0])
		}
	}
}

// A full disk is a common reason for a task to fail. The message goes out all the same, and the result is saved later.
func TestResultThatCannotBeSaved(t *testing.T) {
	storetest.FileOnly(t)
	w := setup(t)
	w.s.again = 5 * time.Millisecond
	w.begin()
	id := w.add("bad")
	if _, err := w.s.st.DB.Exec(`CREATE TRIGGER full BEFORE UPDATE ON task_runs BEGIN INSERT INTO nowhere VALUES (1); END`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if r, out := w.byHand(id); r.Status != runFailed || out != "it broke" {
			t.Errorf("%+v %q", r, out)
		}
	}
	if n := w.notes.count(); n != 1 {
		t.Errorf("told %d times", n)
	}
	if _, err := w.s.st.DB.Exec(`DROP TRIGGER full`); err != nil {
		t.Fatal(err)
	}
	w.until("both are saved", func() bool {
		var n int
		err := w.s.st.DB.QueryRow(`SELECT COUNT(*) FROM task_runs WHERE status='failed' AND output='it broke'`).Scan(&n)
		return err == nil && n == 2 && !w.s.losing()
	})
}

func TestOneUnreadableCommandDoesNotStopTheOthers(t *testing.T) {
	w := setup(t)
	w.begin()
	broken, good := w.add("x"), w.add("y")
	if _, err := w.s.st.DB.Exec(`UPDATE app_tasks SET command_enc='nonsense' WHERE id=?`, broken); err != nil {
		t.Fatal(err)
	}
	if list, err := w.s.list(t.Context(), `WHERE enabled=1`); err != nil || len(list) != 2 {
		t.Fatalf("%+v %v", list, err)
	}
	if r, _ := w.byHand(good); r.Status != runOK {
		t.Errorf("%+v", r)
	}
	if r, _ := w.byHand(broken); r.Status != runFailed || r.Problem.EN != textUnreadable.EN {
		t.Errorf("%+v", r)
	}
}

// On a machine that is off every night only entries about missed runs come together. They may not pile up either.
func TestMissedRunsDoNotPileUp(t *testing.T) {
	w := setup(t)
	id := w.add("dump")
	for i := range keepRuns + 3 {
		w.s.save(t.Context(), task{ID: id}, record{ID: core.NewID("run"), Status: runSkipped, StartedAt: int64(i), EndedAt: int64(i)})
	}
	if _, err := w.s.st.DB.Exec(`UPDATE app_tasks SET next_at=? WHERE id=?`, time.Now().Add(-time.Hour).UnixMilli(), id); err != nil {
		t.Fatal(err)
	}
	w.begin()
	var n int
	w.until("only the newest are kept", func() bool {
		err := w.s.st.DB.QueryRow(`SELECT COUNT(*) FROM task_runs WHERE task_id=?`, id).Scan(&n)
		return err == nil && n == keepRuns
	})
}

func TestTaskWakesItsApp(t *testing.T) {
	w := setup(t)
	w.begin()
	id := w.add("x")
	var woken, done atomic.Int32
	w.b.list[1].Running = false
	w.s.o.Awake = func(context.Context, string) (func(), error) {
		woken.Add(1)
		w.b.mu.Lock()
		defer w.b.mu.Unlock()
		w.b.list[1].Running = true
		return func() { done.Add(1) }, nil
	}
	if r, _ := w.byHand(id); r.Status != runOK || woken.Load() != 1 || done.Load() != 1 {
		t.Errorf("%+v, woken %d times, let go %d times", r, woken.Load(), done.Load())
	}
}
