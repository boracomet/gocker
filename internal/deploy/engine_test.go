package deploy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

var bg = context.Background()

func TestTrafficMovesOnlyWhenTheNewVersionWorks(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, nil)
	first := b.live(app.ID)
	if got := b.router.target(app.ID); got != b.good {
		t.Fatalf("traffic goes to %q", got)
	}
	var ready atomic.Bool
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			w.WriteHeader(503)
		}
	}))
	defer slow.Close()
	addr := slow.Listener.Addr().String()
	b.drv.with(func() { b.drv.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = addr; return nil } })
	b.tm.health = 5 * time.Second

	second := b.deploy(app.ID)
	b.until("the second instance", func() bool { return len(b.drv.ids()) == 2 })
	if st, _ := b.state(app.ID); st != stateDeploying {
		t.Fatalf("state %s while deploying", st)
	}
	if got := b.router.target(app.ID); got != b.good {
		t.Fatalf("traffic moved to %q before the new version worked", got)
	}
	ready.Store(true)
	if d := b.wait(second.ID); d.Status != core.DeployLive || d.Number != 2 {
		t.Fatalf("second: %+v", d)
	}
	if got := b.router.target(app.ID); got != addr {
		t.Fatalf("traffic goes to %q", got)
	}
	b.until("the old instance to go", func() bool { return slices.Equal(b.drv.ids(), []string{"i2"}) })
	if d, _ := b.st.Deployment(bg, first.ID); d.Status != core.DeployReplaced {
		t.Fatalf("first is %s", d.Status)
	}
	if !slices.Equal(b.router.past, []string{b.good, addr}) {
		t.Fatalf("visitors saw %q", b.router.past)
	}
	if k := b.notes.kinds(); !slices.Equal(k, []string{core.EventDeployLive, core.EventDeployLive}) {
		t.Fatalf("notifications %v", k)
	}
}

func TestBrokenVersionKeepsTheOldOne(t *testing.T) {
	b := newBench(t)
	for name, c := range map[string]struct {
		behave func(core.InstanceSpec, *core.Instance) error
		health string
		say    string
	}{
		"answers with an error": {func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = b.bad; return nil }, "", "(500)"},
		"nothing on the port":   {func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = "127.0.0.1:1"; return nil }, "", "0.0.0.0"},
		"ends at once": {func(_ core.InstanceSpec, i *core.Instance) error {
			i.Running, i.ExitCode = false, 127
			return nil
		}, "", "start command was not found"},
		"runs out of memory": {func(_ core.InstanceSpec, i *core.Instance) error {
			i.Addr, i.Running, i.ExitCode = "127.0.0.1:1", false, 137
			return nil
		}, "", "memory"},
		"cannot be started": {func(core.InstanceSpec, *core.Instance) error { return errors.New("dial unix /var/run/x.sock") }, "", "could not be started"},
	} {
		t.Run(name, func(t *testing.T) {
			b.t = t
			app := b.addApp(nil, nil, nil)
			b.drv.with(func() { b.drv.behave = newFakeDriver(b.good).behave; b.drv.logs = "Error: DB_URL missing\n" })
			old := b.live(app.ID)
			inst := old.InstanceID
			b.drv.with(func() { b.drv.behave = c.behave })
			d := b.wait(b.deploy(app.ID).ID)
			if d.Status != core.DeployFailed || !strings.Contains(d.Error.EN, c.say) || d.Error.TR == "" || strings.Contains(d.Error.EN, "x.sock") {
				t.Fatalf("%s: %q", d.Status, d.Error.EN)
			}
			if got := b.router.target(app.ID); got != b.good {
				t.Fatalf("traffic goes to %q", got)
			}
			all, _ := b.drv.List(bg)
			for _, i := range all {
				if i.AppID == app.ID && i.ID != inst {
					t.Fatalf("the broken instance %s is still there", i.ID)
				}
			}
			a, _ := b.st.App(bg, app.ID)
			if st, _ := b.state(app.ID); a.CurrentID != old.ID || st != stateRunning {
				t.Fatalf("live version is %s, state %s", a.CurrentID, st)
			}
			log, err := b.readLogEnd(d.ID, 1<<20)
			b.must(err)
			if name != "cannot be started" && !strings.Contains(log, "DB_URL missing") {
				t.Fatalf("the app's own last lines are not in the log:\n%s", log)
			}
		})
	}
	if !slices.Contains(b.notes.kinds(), core.EventDeployFailed) {
		t.Fatal("nobody was told")
	}
}

func TestHealthPath(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Host != "blog.localhost":
			w.WriteHeader(500)
		case r.URL.Path == "/moved":
			http.Redirect(w, r, "http://203.0.113.1/", http.StatusFound)
		case r.URL.Path != "/up":
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	for _, c := range []struct {
		path string
		web  bool
		ok   bool
	}{{"", true, true}, {"/up", true, true}, {"/moved", true, true}, {"/nope", true, false}, {"", false, true}} {
		err := probe(bg, core.App{Port: 80, Web: c.web, HealthPath: c.path}, "blog.localhost", addr)
		if (err == nil) != c.ok {
			t.Errorf("%q web=%v: %v", c.path, c.web, err)
		}
	}
}

func TestStoredDataHasOneWriter(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, []core.Volume{{Name: "data", Path: "/data"}})
	b.live(app.ID)
	b.live(app.ID)
	if h := b.drv.history(); h != "pull, start i1, pull, stop i1, start i2, remove i1" {
		t.Fatalf("driver did: %s", h)
	}
	// The next one fails: the old instance comes back, on another port, after the broken one is gone.
	other := page(t, 200)
	b.drv.with(func() {
		b.drv.calls = nil
		b.drv.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = b.bad; return nil }
		b.drv.onExist = func(i *core.Instance) error { i.Addr = other; return nil }
	})
	d := b.wait(b.deploy(app.ID).ID)
	if d.Status != core.DeployFailed {
		t.Fatalf("status %s", d.Status)
	}
	if h := b.drv.history(); !strings.HasPrefix(h, "pull, stop i2, start i3, stop i3, remove i3, again i2") {
		t.Fatalf("driver did: %s", h)
	}
	if got := b.router.target(app.ID); got != other {
		t.Fatalf("traffic goes to %q, want the new address of the old version %q", got, other)
	}
	a, _ := b.st.App(bg, app.ID)
	if cur, _ := b.st.Deployment(bg, a.CurrentID); cur.Number != 2 || cur.InstanceAddr != other || cur.Status != core.DeployLive {
		t.Fatalf("live version: %+v", cur)
	}
}

func TestQueue(t *testing.T) {
	b := newBench(t)
	hold := make(chan struct{})
	var now, most atomic.Int32
	b.drv.with(func() {
		b.drv.build = func(ctx context.Context, r core.BuildRequest, _ io.Writer) (string, error) {
			most.Store(max(most.Load(), now.Add(1)))
			defer now.Add(-1)
			select {
			case <-hold:
				return "img-" + r.DeploymentID, nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
	})
	b.slots = make(chan struct{}, 1)
	one, two := b.addGitApp("one"), b.addGitApp("two")
	first := b.deploy(one.ID)
	b.until("the first build", func() bool { return now.Load() == 1 })
	waiting, third := b.deploy(one.ID), b.deploy(one.ID)
	if d := b.wait(waiting.ID); d.Status != core.DeploySuperseded {
		t.Fatalf("replaced request is %s", d.Status)
	}
	other := b.deploy(two.ID)
	if err := b.Restart(bg, one.ID); !errors.Is(err, errBusy) {
		t.Fatalf("restart during a deployment: %v", err)
	}
	// One that waits for a build slot can be canceled too.
	b.must(b.Cancel(bg, *other))
	if d := b.wait(other.ID); d.Status != core.DeployCanceled {
		t.Fatalf("canceled request is %s", d.Status)
	}
	close(hold)
	c := b.wait(third.ID)
	if a := b.wait(first.ID); a.Status != core.DeployReplaced || c.Status != core.DeployLive || c.CommitMessage != "fix the header" {
		t.Fatalf("first %s, third %+v", a.Status, c)
	}
	if most.Load() != 1 {
		t.Fatalf("%d builds at a time", most.Load())
	}
	if err := b.Cancel(bg, *first); !errors.Is(err, errFinished) {
		t.Fatalf("cancel after the end: %v", err)
	}
	left, _ := os.ReadDir(filepath.Join(b.o.DataDir, "work"))
	if len(left) != 0 {
		t.Fatalf("work folders left: %v", left)
	}
}

func TestCancelWhileStarting(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, []core.Volume{{Name: "data", Path: "/data"}})
	old := b.live(app.ID)
	b.drv.with(func() {
		b.drv.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = b.bad; return nil }
	})
	b.tm.health = 5 * time.Second
	d := b.deploy(app.ID)
	b.until("the new instance", func() bool { return strings.Contains(b.drv.history(), "start i2") })
	b.must(b.Cancel(bg, *d))
	if got := b.wait(d.ID); got.Status != core.DeployCanceled {
		t.Fatalf("status %s", got.Status)
	}
	if !slices.Equal(b.drv.ids(), []string{old.InstanceID}) || b.router.target(app.ID) != b.good {
		t.Fatalf("after cancel: instances %v, traffic to %q", b.drv.ids(), b.router.target(app.ID))
	}
	if slices.Contains(b.notes.kinds(), core.EventDeployFailed) {
		t.Fatal("a canceled deployment is not a failure")
	}
}

func TestRollbackAndKeptVersions(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	var all []core.Deployment
	for range 7 {
		all = append(all, b.live(app.ID))
	}
	b.must(b.st.SetEnv(bg, app.ID, []core.EnvVar{{Key: "MODE", Value: "today"}}))
	if _, err := b.Rollback(bg, app.ID, all[0].ID, "user_1"); !errors.Is(err, errNoRollback) {
		t.Fatalf("rollback to a removed version: %v", err)
	}
	if _, err := b.Rollback(bg, app.ID, all[6].ID, "user_1"); !errors.Is(err, errNoRollback) {
		t.Fatalf("rollback to the live version: %v", err)
	}
	b.drv.with(func() {
		if len(b.drv.artifacts) != keepArtifacts {
			t.Errorf("%d versions kept: %v", len(b.drv.artifacts), b.drv.artifacts)
		}
		b.drv.calls = nil
	})
	d, err := b.Rollback(bg, app.ID, all[3].ID, "user_1")
	b.must(err)
	back := b.wait(d.ID)
	if back.Status != core.DeployLive || back.Trigger != core.TriggerRollback || back.Artifact != all[3].Artifact || back.CommitSHA != all[3].CommitSHA {
		t.Fatalf("rollback: %+v", back)
	}
	if strings.Contains(b.drv.history(), "build") {
		t.Fatal("a rollback must not build")
	}
	b.drv.with(func() {
		if env := b.drv.specs[back.InstanceID].Env; len(env) != 1 || env[0].Value != "today" {
			t.Errorf("variables of the rollback: %v", env)
		}
	})
	other := b.addGitApp("two")
	if _, err := b.Rollback(bg, other.ID, all[4].ID, "user_1"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("rollback to another app's version: %v", err)
	}
}

func TestSharedImageIsKept(t *testing.T) {
	b := newBench(t)
	one, two := b.addApp(nil, nil, nil), b.addApp(nil, nil, nil)
	b.live(one.ID)
	b.live(two.ID)
	b.must(b.Delete(bg, one, true))
	b.drv.with(func() {
		if !b.drv.artifacts["nginx:1@pinned"] {
			t.Error("the image of another app was removed")
		}
	})
	b.must(b.Delete(bg, two, false))
	b.drv.with(func() {
		if len(b.drv.artifacts) != 0 || len(b.drv.inst) != 0 {
			t.Errorf("left behind: %v %v", b.drv.artifacts, b.drv.inst)
		}
	})
}

func TestPanelDiedDuringDeployment(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, []core.Volume{{Name: "data", Path: "/data"}})
	old := b.live(app.ID)
	// The old panel had stopped the old version and started a new one when it died.
	half := core.Deployment{ID: core.NewID("dep"), AppID: app.ID, Status: core.DeployStarting, Trigger: core.TriggerManual, CreatedAt: core.Now()}
	b.must(b.st.CreateDeployment(bg, &half))
	moved := page(t, 200)
	b.drv.with(func() {
		b.drv.inst[old.InstanceID].Running = false
		b.drv.inst["half"] = &core.Instance{ID: "half", AppID: app.ID, DeploymentID: half.ID, Running: true, Addr: b.bad}
		b.drv.inst["foreign"] = &core.Instance{ID: "foreign", AppID: "app_of_another_panel", Running: true}
		b.drv.onExist = func(i *core.Instance) error { i.Addr = moved; return nil }
		b.drv.calls = nil
	})
	work := filepath.Join(b.o.DataDir, "work", half.ID, "locked")
	b.must(os.MkdirAll(work, 0o700))
	b.must(os.WriteFile(filepath.Join(work, "f"), nil, 0o400))
	b.must(os.Chmod(work, 0o500))

	b.router = &fakeRouter{}
	next := b.open(b.st, b.o.DataDir)
	ctx, cancel := context.WithCancel(bg)
	ended := make(chan struct{})
	go func() { defer close(ended); next.Run(ctx) }()
	b.until("the old version to be back", func() bool { return b.router.target(app.ID) == moved })
	cancel()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not end")
	}
	if h := b.drv.history(); h != "stop half, remove half, again "+old.InstanceID {
		t.Fatalf("driver did: %s", h)
	}
	if d, _ := b.st.Deployment(bg, half.ID); d.Status != core.DeployFailed || d.Error.TR == "" || d.FinishedAt == 0 {
		t.Fatalf("interrupted deployment: %+v", d)
	}
	if k := b.notes.kinds(); !slices.Contains(k, core.EventDeployFailed) {
		t.Fatalf("nobody was told about the interrupted deployment: %v", k)
	}
	if _, err := os.Stat(filepath.Join(b.o.DataDir, "work", half.ID)); !os.IsNotExist(err) {
		t.Fatalf("work folder left: %v", err)
	}
	if _, err := next.Deploy(bg, core.DeployRequest{AppID: app.ID}); !errors.Is(err, errClosing) {
		t.Fatalf("deploy after the end: %v", err)
	}
}

func TestDriverAwayChangesNothing(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, nil)
	d := b.live(app.ID)
	b.drv.with(func() { b.drv.down, b.drv.calls = true, nil })
	b.reconcile(bg)
	st, health := b.state(app.ID)
	if st != stateRunning || !strings.Contains(health.EN, "Docker is not running. Start Docker.") {
		t.Fatalf("%s: %s", st, health.EN)
	}
	if now, _ := b.st.Deployment(bg, d.ID); now.Status != core.DeployLive || b.drv.history() != "" || b.router.target(app.ID) != b.good {
		t.Fatalf("status %s, driver did %q", now.Status, b.drv.history())
	}
	if got := b.wait(b.deploy(app.ID).ID); got.Status != core.DeployFailed || !strings.Contains(got.Error.EN, "Docker is not running") {
		t.Fatalf("deploy without a driver: %s %q", got.Status, got.Error.EN)
	}
	if err := b.Delete(bg, app, false); err == nil || !strings.Contains(messageOf(err).EN, "Docker is not running") {
		t.Fatalf("delete without a driver: %v", err)
	}
	b.drv.with(func() { b.drv.down = false })
	b.reconcile(bg)
	if _, health := b.state(app.ID); health.EN != "Running." {
		t.Fatalf("health %q", health.EN)
	}
	b.live(app.ID) // the refused delete did not lock the app
}

func TestTally(t *testing.T) {
	b := newBench(t)
	b.addApp(nil, nil, nil) // never published
	b.live(b.addApp(nil, nil, nil).ID)
	app := b.addApp(nil, nil, nil)
	d := b.live(app.ID)
	clock := time.Now()
	b.now = func() time.Time { return clock }
	for range 12 {
		b.drv.with(func() { b.drv.inst[d.InstanceID].Running, b.drv.inst[d.InstanceID].ExitCode = false, 1 })
		clock = clock.Add(15 * time.Second)
		b.reconcile(bg)
	}
	if all, running, broken, err := b.Tally(bg, ""); all != 3 || running != 1 || broken != 1 || err != nil {
		t.Errorf("%d apps, %d running, %d broken, %v", all, running, broken, err)
	}
	if all, _, _, err := b.Tally(bg, "srv_x"); all != 0 || err != nil {
		t.Errorf("%d apps on a server that has none, %v", all, err)
	}
}

func TestCrashLoopIsToldOnce(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, nil)
	d := b.live(app.ID)
	clock := time.Now()
	b.now = func() time.Time { return clock }
	before := len(b.notes.kinds())
	for range 12 {
		b.drv.with(func() { b.drv.inst[d.InstanceID].Running, b.drv.inst[d.InstanceID].ExitCode = false, 1 })
		clock = clock.Add(15 * time.Second)
		b.reconcile(bg)
	}
	if st, health := b.state(app.ID); st != stateCrashed || !strings.Contains(health.EN, "error code 1") {
		t.Fatalf("%s: %s", st, health.EN)
	}
	if k := b.notes.kinds()[before:]; !slices.Equal(k, []string{core.EventAppCrashed}) {
		t.Fatalf("notifications %v", k)
	}
	if n := strings.Count(b.drv.history(), "again"); n < 3 || n > 7 {
		t.Fatalf("started %d times in 3 minutes", n)
	}
	b.must(b.Restart(bg, app.ID)) // a person takes care of it: a fresh start
	if st, _ := b.state(app.ID); st != stateRunning {
		t.Fatalf("restarted app is %s", st)
	}
	for range 3 {
		b.drv.with(func() { b.drv.inst[d.InstanceID].Running = false })
		clock = clock.Add(15 * time.Second)
		b.reconcile(bg)
	}
	if k := b.notes.kinds()[before:]; len(k) != 2 {
		t.Fatalf("a second incident gives a second message, got %v", k)
	}
	clock = clock.Add(10 * time.Minute)
	b.reconcile(bg) // starts it, and this time it stays up
	for range 5 {
		clock = clock.Add(15 * time.Second)
		b.reconcile(bg)
	}
	if st, _ := b.state(app.ID); st != stateRunning || b.router.target(app.ID) != b.good {
		t.Fatalf("recovered app is %s", st)
	}
}

func TestReconcileIsCheap(t *testing.T) {
	b := newBench(t)
	for range 3 {
		b.live(b.addApp(nil, nil, nil).ID)
	}
	b.drv.with(func() { b.drv.lists, b.drv.calls = 0, nil })
	b.reconcile(bg)
	b.drv.with(func() {
		if b.drv.lists != 1 || len(b.drv.calls) != 0 {
			t.Errorf("%d questions, and did %v", b.drv.lists, b.drv.calls)
		}
	})
}

func TestStopStartRestart(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, nil)
	if err := b.Start(bg, app.ID); !errors.Is(err, errNotDeployed) {
		t.Fatalf("start before the first deployment: %v", err)
	}
	d := b.live(app.ID)
	b.must(b.Stop(bg, app.ID))
	b.reconcile(bg)
	if st, _ := b.state(app.ID); st != stateStopped || b.router.target(app.ID) != "" {
		t.Fatalf("stopped app is %s, traffic to %q", st, b.router.target(app.ID))
	}
	if _, err := b.Deploy(bg, core.DeployRequest{AppID: app.ID, Trigger: core.TriggerPush}); !errors.Is(err, errStopped) {
		t.Fatalf("a push started a stopped app: %v", err)
	}
	moved := page(t, 200)
	b.drv.with(func() { b.drv.onExist = func(i *core.Instance) error { i.Addr = moved; return nil } })
	b.must(b.Start(bg, app.ID))
	if st, _ := b.state(app.ID); st != stateRunning || b.router.target(app.ID) != moved {
		t.Fatalf("started app is %s, traffic to %q", st, b.router.target(app.ID))
	}
	// Somebody removed the instance by hand: a restart makes a new one from the same version.
	b.drv.with(func() { delete(b.drv.inst, d.InstanceID) })
	b.must(b.Restart(bg, app.ID))
	if ids := b.drv.ids(); !slices.Equal(ids, []string{"i2"}) || b.router.target(app.ID) != b.good {
		t.Fatalf("instances %v, traffic to %q", ids, b.router.target(app.ID))
	}
	b.reconcile(bg)
	if ids := b.drv.ids(); !slices.Equal(ids, []string{"i2"}) {
		t.Fatalf("instances after the check: %v", ids)
	}
}

// While a backup job works with the stored data nothing may start the app, but it can be stopped.
func TestHold(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, nil)
	b.live(app.ID)
	first, second := b.Hold(app.ID), b.Hold(app.ID)
	b.must(b.Stop(bg, app.ID))
	first()
	first() // twice counts once
	for name, do := range map[string]func() error{
		"start":   func() error { return b.Start(bg, app.ID) },
		"restart": func() error { return b.Restart(bg, app.ID) },
		"deploy": func() error {
			_, err := b.Deploy(bg, core.DeployRequest{AppID: app.ID})
			return err
		},
	} {
		if err := do(); !errors.Is(err, errHeld) {
			t.Errorf("%s: %v", name, err)
		}
	}
	b.reconcile(bg)
	if st, _ := b.state(app.ID); st != stateStopped {
		t.Errorf("the app is %s", st)
	}
	second()
	b.must(b.Start(bg, app.ID))
	if st, _ := b.state(app.ID); st != stateRunning {
		t.Errorf("afterwards the app is %s", st)
	}
}

func TestDeleteCancelsAndCleansUp(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, []core.Volume{{Name: "data", Path: "/data"}})
	first := b.live(app.ID)
	b.drv.with(func() {
		b.drv.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = b.bad; return nil }
	})
	b.tm.health = 5 * time.Second
	b.deploy(app.ID)
	b.until("the new instance", func() bool { return strings.Contains(b.drv.history(), "start i2") })
	b.must(b.Delete(bg, app, true))
	if ids := b.drv.ids(); len(ids) != 0 || !strings.Contains(b.drv.history(), "volume data") {
		t.Fatalf("instances %v, driver did: %s", ids, b.drv.history())
	}
	if _, err := b.st.App(bg, app.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("app after delete: %v", err)
	}
	if b.router.target(app.ID) != "no route" {
		t.Fatal("the address still leads somewhere")
	}
	if _, err := os.Stat(b.logPath(first.ID)); !os.IsNotExist(err) {
		t.Fatalf("log left: %v", err)
	}
	if _, err := b.Deploy(bg, core.DeployRequest{AppID: app.ID}); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("deploy after delete: %v", err)
	}
	b.reconcile(bg)
}

func TestSecretsStayOutOfContainerBuilds(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	b.must(b.st.SetEnv(bg, app.ID, []core.EnvVar{{Key: "MODE", Value: "x"}, {Key: "TOKEN", Value: "hunter2hunter2", Secret: true}}))
	var got map[string]string
	b.drv.with(func() {
		b.drv.build = func(_ context.Context, r core.BuildRequest, log io.Writer) (string, error) {
			got = r.Env
			_, _ = io.WriteString(log, "using hunter2hunter2 now")
			return "", errors.New("exit 1: hunter2hunter2")
		}
	})
	d := b.wait(b.deploy(app.ID).ID)
	if len(got) != 1 || got["MODE"] != "x" {
		t.Fatalf("build saw %v", got)
	}
	log, _ := b.readLogEnd(d.ID, 1<<20)
	if d.Status != core.DeployFailed || strings.Contains(log+d.Error.EN, "hunter2") || !strings.Contains(log, "using "+maskText+" now") || !strings.Contains(log, "TOKEN") {
		t.Fatalf("%s %q\n%s", d.Status, d.Error.EN, log)
	}
}
