package deploy

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// passes lets time pass for the bench.
func (b *bench) passes() func(time.Duration) {
	var ahead atomic.Int64
	b.now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	return func(d time.Duration) { ahead.Add(int64(d)) }
}

// sleeper is an app that may sleep and sleeps already.
func (b *bench) sleeper(pass func(time.Duration)) core.App {
	b.t.Helper()
	a := b.addApp(func(a *core.App) { a.SleepAfter = 30 }, nil, nil)
	b.live(a.ID)
	pass(31 * time.Minute)
	b.reconcile(bg)
	b.asleep(a.ID)
	return a
}

func (b *bench) asleep(appID string) {
	b.t.Helper()
	b.until("the app to sleep", func() bool {
		state, _ := b.state(appID)
		l := b.lane(appID)
		return state == stateSleeping && len(l.sem) == 0
	})
}

func (b *bench) app(appID string) core.App {
	b.t.Helper()
	a, err := b.st.App(bg, appID)
	b.must(err)
	return a
}

// visit does what the web server does for a visitor.
func (b *bench) visit(appID string) error {
	d := b.doze(appID, true)
	d.Enter()
	defer d.Leave()
	if d.Asleep() {
		return d.Wake(bg)
	}
	return nil
}

func (b *bench) count(call string) int { return strings.Count(b.drv.history(), call) }

func TestAppThatNobodyVisitsSleeps(t *testing.T) {
	b := newBench(t)
	pass := b.passes()
	awake := b.addApp(nil, nil, nil)
	a := b.addApp(func(a *core.App) { a.SleepAfter = 30 }, nil, nil)
	b.live(awake.ID)
	d := b.live(a.ID)
	pass(20 * time.Minute)
	b.reconcile(bg)
	if state, _ := b.state(a.ID); state != stateRunning || b.app(a.ID).Asleep() {
		t.Fatal("it sleeps too early")
	}
	pass(11 * time.Minute)
	b.reconcile(bg)
	b.asleep(a.ID)
	told := len(b.notes.kinds())
	if b.router.target(a.ID) != "" || b.count("stop "+d.InstanceID) != 1 || strings.Contains(b.drv.history(), "remove") {
		t.Fatalf("not stopped: %s", b.drv.history())
	}
	if state, _ := b.state(awake.ID); state != stateRunning {
		t.Error("an app that was never asked to sleeps too")
	}
	pass(time.Hour)
	b.reconcile(bg) // nothing is wrong, so nothing is done
	if state, _ := b.state(a.ID); state != stateSleeping || b.count("again") != 0 || len(b.notes.kinds()) != told {
		t.Errorf("state %s, told %v, did %s", state, b.notes.kinds(), b.drv.history())
	}
	all, running, broken, err := b.Tally(bg, "")
	if err != nil || all != 2 || running != 2 || broken != 0 {
		t.Errorf("%d apps, %d run, %d broken, %v", all, running, broken, err)
	}

	var all20 sync.WaitGroup
	for range 20 {
		all20.Go(func() {
			if err := b.visit(a.ID); err != nil {
				t.Error(err)
			}
		})
	}
	all20.Wait()
	if n := b.count("again " + d.InstanceID); n != 1 || b.router.target(a.ID) != b.good || b.app(a.ID).Asleep() {
		t.Fatalf("woken %d times, leads to %q", n, b.router.target(a.ID))
	}
	b.reconcile(bg)
	if state, _ := b.state(a.ID); state != stateRunning {
		t.Errorf("awake it is %s", state)
	}
	pass(31 * time.Minute)
	b.reconcile(bg)
	b.asleep(a.ID)
}

// Whoever is let in finds the app where it answers, also the one who comes while others are waking it.
func TestManyVisitorsWhileAnAppWakes(t *testing.T) {
	b := newBench(t)
	pass := b.passes()
	a := b.sleeper(pass)
	for range 15 {
		var all sync.WaitGroup
		for i := range 30 {
			all.Go(func() {
				time.Sleep(time.Duration(i) * 100 * time.Microsecond)
				if err := b.visit(a.ID); err != nil {
					t.Error(err)
				} else if b.router.target(a.ID) != b.good {
					t.Error("let in before the app answers")
				}
			})
		}
		all.Wait()
		if t.Failed() {
			return
		}
		b.reconcile(bg)
		pass(31 * time.Minute)
		b.reconcile(bg)
		b.asleep(a.ID)
	}
}

func TestWhoUsesAnAppKeepsItAwake(t *testing.T) {
	b := newBench(t)
	pass := b.passes()
	a := b.sleeper(pass)
	done, err := b.Awake(bg, a.ID)
	b.must(err)
	pass(3 * time.Hour)
	b.reconcile(bg)
	b.putToSleep(bg, a.ID)
	if b.app(a.ID).Asleep() {
		t.Fatal("it fell asleep under a command that ran in it")
	}
	done()
	done() // twice must not count twice
	b.reconcile(bg)
	b.asleep(a.ID)
}

// A visitor can come at any moment while the app is being stopped. It must never be led to one that is gone.
func TestVisitorWhileAnAppFallsAsleep(t *testing.T) {
	b := newBench(t)
	pass := b.passes()
	a := b.addApp(func(a *core.App) { a.SleepAfter = 30 }, nil, nil)
	b.live(a.ID)
	pass(time.Hour)
	stopping, on := make(chan struct{}), make(chan struct{})
	b.drv.with(func() {
		b.drv.trouble = func(_ context.Context, op, _ string) error {
			if op == "stop" {
				close(stopping)
				<-on
			}
			return nil
		}
	})
	b.reconcile(bg)
	<-stopping
	came := make(chan error)
	go func() { came <- b.visit(a.ID) }()
	b.until("the visitor to wait", func() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.lanes[a.ID].waking != nil })
	b.drv.with(func() { b.drv.trouble = nil })
	close(on)
	b.must(<-came)
	if b.router.target(a.ID) != b.good || b.app(a.ID).Asleep() || b.count("again") != 1 {
		t.Errorf("leads to %q, did %s", b.router.target(a.ID), b.drv.history())
	}
}

func TestSleepingAppStaysAsleepThroughARestart(t *testing.T) {
	b := newBench(t)
	a := b.sleeper(b.passes())
	b.again()
	b.drv.with(func() { // the engine started everything again
		for _, i := range b.drv.inst {
			i.Running = true
		}
	})
	b.reconcile(bg)
	if state, _ := b.state(a.ID); state != stateSleeping || b.count("stop ") != 2 || b.count("again") != 0 {
		t.Fatalf("%s after a restart; did %s", state, b.drv.history())
	}
	b.must(b.visit(a.ID))
	if b.router.target(a.ID) != b.good {
		t.Error("the first visitor did not wake it")
	}
}

func TestSleepingAppStartedByHand(t *testing.T) {
	b := newBench(t)
	pass := b.passes()
	a := b.addApp(func(a *core.App) { a.SleepAfter = 30 }, nil, nil)
	b.live(a.ID)
	pass(31 * time.Minute)
	b.reconcile(bg)
	b.asleep(a.ID)
	if err := b.Start(bg, a.ID); err != nil {
		t.Fatal(err)
	}
	if b.app(a.ID).Asleep() || b.doze(a.ID, true).Asleep() {
		t.Error("Gocker's own checks would still say that it sleeps")
	}
}

func TestAppThatDoesNotWakeUp(t *testing.T) {
	b := newBench(t)
	pass := b.passes()
	a := b.sleeper(pass)
	b.drv.with(func() {
		b.drv.onExist = func(i *core.Instance) error { i.Running = false; return errors.New("broken") }
	})
	if err := b.visit(a.ID); err == nil {
		t.Fatal("nobody says that it does not start")
	}
	for range 10 { // more visitors do not start it once more
		b.must(b.visit(a.ID))
	}
	if n := b.count("again"); n != 1 {
		t.Fatalf("started %d times", n)
	}
	for range 4 {
		b.reconcile(bg)
	}
	if state, _ := b.state(a.ID); state != stateCrashed {
		t.Errorf("it is %s: %s", state, b.drv.history())
	}
	pass(10 * time.Hour)
	b.drv.with(func() { b.drv.onExist = nil })
	b.reconcile(bg)
	if b.app(a.ID).Asleep() {
		t.Error("an app in trouble was put to sleep, so nobody sees the trouble")
	}
}

// While Docker is away the app goes on sleeping, and not every visitor asks for it anew.
func TestWakingWithoutTheEngine(t *testing.T) {
	b := newBench(t)
	pass := b.passes()
	a := b.sleeper(pass)
	b.drv.with(func() { b.drv.down = true })
	if err := b.visit(a.ID); !isCode(err, "driver_unavailable") {
		t.Fatalf("said %v", err)
	}
	b.drv.with(func() { b.drv.down = false })
	if err := b.visit(a.ID); !isCode(err, "driver_unavailable") || !b.app(a.ID).Asleep() {
		t.Errorf("the next one a moment later: %v", err)
	}
	pass(wakeAgain + time.Second)
	b.must(b.visit(a.ID))
}

func TestStoppingAndPublishingASleepingApp(t *testing.T) {
	b := newBench(t)
	pass := b.passes()
	a := b.sleeper(pass)
	d := b.live(a.ID)
	if got := b.app(a.ID); got.Asleep() || got.CurrentID != d.ID || b.router.target(a.ID) != b.good {
		t.Fatalf("after a new version: %+v", got)
	}
	b.reconcile(bg)
	if b.app(a.ID).Asleep() {
		t.Error("a new version must have its whole time before it sleeps")
	}
	pass(time.Hour)
	b.reconcile(bg)
	b.asleep(a.ID)
	b.must(b.Stop(bg, a.ID))
	if state, _ := b.state(a.ID); state != stateStopped {
		t.Errorf("stopped by a person it is %s", state)
	}
	b.must(b.visit(a.ID))
	if state, _ := b.state(a.ID); state != stateStopped {
		t.Error("a visitor started an app that a person had stopped")
	}
	b.must(b.Start(bg, a.ID))
	b.reconcile(bg)
	if state, _ := b.state(a.ID); state != stateRunning {
		t.Errorf("started again it is %s", state)
	}
}

func TestWhatCannotSleep(t *testing.T) {
	b := newBench(t)
	web := core.App{Web: true, Port: 80, Copies: 1, Driver: core.DriverDocker}
	for code, change := range map[string]func(a *core.App){
		"":              func(*core.App) {},
		"sleep_no_page": func(a *core.App) { a.Web = false },
		"sleep_copies":  func(a *core.App) { a.Copies = 2 },
		"sleep_machine": func(a *core.App) { a.Driver, a.Compose.Trusted = core.DriverCompose, true },
		"sleep_time":    func(a *core.App) { a.SleepAfter = 4 },
	} {
		now := web
		now.SleepAfter = 30
		change(&now)
		if err := b.checkSleep(bg, web, now); code == "" && err != nil || code != "" && !isCode(err, code) {
			t.Errorf("%q: %v", code, err)
		}
	}

	pass := b.passes()
	a := b.sleeper(pass)
	b.must(b.st.AddOpening(bg, core.AppPort{ID: "open_1", AppID: a.ID, Port: 5000, Proto: core.TCP, CreatedAt: 1}))
	if err := b.checkSleep(bg, web, func() core.App { x := web; x.ID, x.SleepAfter = a.ID, 60; return x }()); !isCode(err, "sleep_port") {
		t.Errorf("with an open port: %v", err)
	}
	b.must(b.visit(a.ID))
	pass(time.Hour)
	b.reconcile(bg)
	b.putToSleep(bg, a.ID)
	if note, err := b.sleepNote(bg, b.app(a.ID)); err != nil || note.IsZero() || b.app(a.ID).Asleep() {
		t.Errorf("with an open port: %v, %v", note, err)
	}

	// One that sleeps when the wish is taken back wakes up.
	c := b.sleeper(pass)
	now := b.app(c.ID)
	now.SleepAfter = 0
	b.must(b.st.UpdateApp(bg, now))
	b.reconcile(bg)
	b.until("it to be awake", func() bool { return !b.app(c.ID).Asleep() && b.router.target(c.ID) != "" })
}

func TestSleepIsASetting(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(nil, nil, nil)
	w.live(app.ID)
	a := "/apps/" + app.ID
	if out := w.ok("owner", "PATCH", a, `{"sleepAfter":45}`); out["needsDeploy"] != false || item(out, "item", "sleepAfter") != 45.0 || item(out, "item", "state") != stateRunning {
		t.Errorf("%v", out)
	}
	route := func() (d *core.Doze) {
		for _, r := range w.router.all() {
			if r.AppID == app.ID {
				d = r.Doze
			}
		}
		return d
	}
	if d := route(); d == nil || d.Asleep() {
		t.Error("the web server does not know that it may sleep")
	}
	for body, code := range map[string]string{`{"sleepAfter":3}`: "sleep_time", `{"sleepAfter":-1}`: "sleep_time", `{"sleepAfter":60,"copies":2}`: "sleep_copies", `{"sleepAfter":60,"copiesMax":3}`: "sleep_copies", `{"sleepAfter":60,"web":false}`: "sleep_no_page"} {
		if status, got, _ := w.call("owner", "PATCH", a, body); status != 400 || got != code {
			t.Errorf("%s: %d %s", body, status, got)
		}
	}
	if note := w.ok("owner", "PATCH", a, `{"copies":2}`); item(note, "item", "sleepAfter") != 45.0 || item(note, "item", "sleepNote", "en") == "" {
		t.Errorf("nobody says that it stays awake: %v", note)
	}
	w.ok("owner", "PATCH", a, `{"copies":1,"sleepAfter":0}`)
	if route() != nil {
		t.Error("an app that never sleeps costs something")
	}
}
