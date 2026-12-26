package deploy

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/metrics"
)

// loaded is an app whose copies follow its load, with a clock and figures of the test's own.
type loaded struct {
	*bench
	app     core.App
	at      time.Time
	cpu     float64 // of all copies, 100 = one core
	memory  uint64
	limit   uint64 // of each
	missing int    // so many copies were not measured
	silent  bool   // no figures at all
	on      core.MachineState
}

func byLoad(t *testing.T, change func(*core.App)) *loaded {
	b := newBench(t)
	b.everyOneElsewhere()
	l := &loaded{bench: b, at: time.Now(), on: core.MachineState{Cores: 4, MemUsed: 1 << 30, MemTotal: 8 << 30}}
	l.app = b.addApp(func(a *core.App) {
		a.CPUMilli = 1000
		if change != nil {
			change(a)
		}
	}, nil, nil)
	b.live(l.app.ID)
	l.wire()
	l.between(1, 3)
	return l
}

func (l *loaded) wire() {
	l.now = func() time.Time { return l.at }
	l.Machine = func(string) core.MachineState { return l.on }
	l.Usage = func() []metrics.AppUsage {
		if l.silent {
			return nil
		}
		n := 0
		l.drv.with(func() { n = len(l.drv.inst) })
		return []metrics.AppUsage{{AppID: l.app.ID, CPUPercent: l.cpu, MemoryBytes: l.memory, MemoryLimit: l.limit * uint64(n), Instances: n - l.missing, At: l.at.UnixMilli()}}
	}
}

func (l *loaded) between(from, to int) {
	l.t.Helper()
	_, _, err := l.saveApp(bg, boss, l.app.ID, patchBody{Copies: &from, CopiesMax: &to})
	l.must(err)
}

// minutes lets time pass with one look a minute, and returns how many copies should run then.
func (l *loaded) minutes(n int) int {
	l.t.Helper()
	for range n {
		l.at = l.at.Add(time.Minute)
		l.reconcile(bg)
		l.reconcile(bg) // starts or ends what the first one decided
		l.until("old copies to go", func() bool {
			l.mu.Lock()
			defer l.mu.Unlock()
			return len(l.draining) == 0
		})
	}
	a, err := l.st.App(bg, l.app.ID)
	l.must(err)
	if v := l.loadOf(a); v == nil || v.Now != onEach(a) && a.Desired == core.StateRunning {
		l.t.Fatalf("the page says %+v, it should be %d", v, onEach(a))
	}
	return onEach(a)
}

func (l *loaded) want(what string, got, want int) {
	l.t.Helper()
	if got != want {
		a, _ := l.st.App(bg, l.app.ID)
		l.t.Fatalf("%s: %d copies, not %d; %+v", what, got, want, l.loadOf(a))
	}
}

// entries counts what the activity list says about the number.
func (l *loaded) entries(action string) (n int) {
	l.t.Helper()
	l.must(l.st.DB.QueryRowContext(bg, `SELECT COUNT(*) FROM audit_log WHERE action=?`, action).Scan(&n))
	return n
}

func TestCopiesFollowTheLoad(t *testing.T) {
	l := byLoad(t, nil)
	l.cpu = 90
	l.want("too early", l.minutes(2), 1)
	l.want("busy for two minutes", l.minutes(1), 2)
	l.answers(l.app.ID, "i1", "i2")
	l.cpu = 170
	l.want("not two at once", l.minutes(2), 2)
	l.want("still busy", l.minutes(1), 3)
	l.want("no more than allowed", l.minutes(10), 3)
	if n := l.entries("app.copies"); n != 2 {
		t.Errorf("%d entries for two changes", n)
	}

	l.cpu = 120 // two would do, but not calmly
	l.want("neither busy nor quiet", l.minutes(15), 3)
	l.cpu = 80
	l.want("quiet, but not for long", l.minutes(10), 3)
	l.cpu = 120
	l.minutes(1)
	l.cpu = 80
	l.want("begins anew", l.minutes(10), 3)
	l.want("quiet long enough", l.minutes(1), 2)
	l.answers(l.app.ID, "i1", "i2")
	l.want("one alone would have too much", l.minutes(30), 2)
	l.cpu = 5
	l.want("one step", l.minutes(11), 1)
	l.want("never below the smallest", l.minutes(30), 1)
	if n := l.entries("app.copies"); n != 4 {
		t.Errorf("%d entries for four changes", n)
	}
}

func TestLoadGoesByNumbersOnly(t *testing.T) {
	l := byLoad(t, nil)
	l.cpu, l.missing = 95, 1
	l.want("not measured", l.minutes(10), 1)
	l.missing, l.silent = 0, true
	l.want("no figures", l.minutes(10), 1)
	l.silent = false
	l.minutes(1)
	l.silent = true
	l.minutes(4)
	l.silent = false
	l.want("a gap begins anew", l.minutes(2), 1)
	l.want("measured again", l.minutes(1), 2)
	l.missing = 1
	l.cpu = 1
	l.want("half of the figures", l.minutes(30), 2)
	l.Usage = nil
	l.want("nobody measures", l.minutes(30), 2)
}

func TestLoadAndMemory(t *testing.T) {
	const mb = 1 << 20
	l := byLoad(t, nil)
	l.limit, l.memory = 512*mb, 450*mb
	l.want("memory is short", l.minutes(3), 2)
	l.memory = 2 * 200 * mb // one alone would need all of it
	l.want("memory was the reason", l.minutes(30), 2)
	l.memory = 2 * 100 * mb
	l.want("little of it is used", l.minutes(12), 1)

	l = byLoad(t, nil)
	l.limit, l.memory, l.cpu = 512*mb, 150*mb, 90
	l.want("the processor is busy", l.minutes(3), 2)
	l.cpu, l.memory = 5, 2*200*mb // each needs so much, whatever it does
	l.want("its memory keeps no copy", l.minutes(12), 1)
}

func TestLoadWithoutProcessorLimit(t *testing.T) {
	l := byLoad(t, func(a *core.App) { a.CPUMilli = 0 })
	l.cpu = 60
	l.want("one core is enough", l.minutes(10), 1)
	l.cpu = 95
	l.want("a core is full", l.minutes(3), 2)
	l.cpu = 100 // together
	l.want("two share it", l.minutes(10), 2)
	l.cpu = 320 // of 400
	l.want("the machine is full, another copy would not help", l.minutes(30), 2)
	l.cpu = 40
	l.want("one alone would do", l.minutes(12), 1)
	l.cpu = 95
	l.want("busy again", l.minutes(3), 2)
	l.on.Cores = 0
	l.cpu = 0
	l.want("an unknown machine", l.minutes(30), 2)
}

func TestLoadNeedsRoom(t *testing.T) {
	l := byLoad(t, nil)
	l.limit, l.memory, l.cpu = 1<<30, 1<<29, 95
	l.on.MemUsed = 7 << 30
	l.want("a full machine", l.minutes(20), 1)
	if n := l.entries("app.copies_full"); n != 1 {
		t.Errorf("said %d times", n)
	}
	a, err := l.st.App(bg, l.app.ID)
	l.must(err)
	if v := l.loadOf(a); v.State.EN != "One more copy is needed, but the machine does not have enough free memory for it." {
		t.Errorf("the page says %q", v.State.EN)
	}
	l.on.MemTotal = 0
	l.want("memory not measured", l.minutes(20), 1)
	if n := l.entries("app.copies_full"); n != 1 {
		t.Errorf("said %d times", n)
	}
	l.on = core.MachineState{Cores: 4, MemUsed: 4 << 30, MemTotal: 8 << 30}
	l.want("there is room again", l.minutes(1), 2)
}

func TestLoadWaitsForEverythingElse(t *testing.T) {
	l := byLoad(t, nil)
	l.cpu = 95
	release := l.Hold(l.app.ID)
	l.want("a backup", l.minutes(10), 1)
	release()
	l.want("begins after it", l.minutes(2), 1)

	ln := l.lane(l.app.ID)
	l.mu.Lock()
	ln.running = &job{}
	l.mu.Unlock()
	l.want("a deployment", l.minutes(10), 1)
	l.mu.Lock()
	ln.running = nil
	l.mu.Unlock()

	for range 10 {
		l.at = l.at.Add(time.Minute)
		a, err := l.st.App(bg, l.app.ID)
		l.must(err)
		l.weigh(bg, []core.App{a}, map[string]place{a.ID: {id: "dep_try"}})
	}
	if a, _ := l.st.App(bg, l.app.ID); onEach(a) != 1 {
		t.Fatal("changed during a trial")
	}
	l.must(l.Stop(bg, l.app.ID))
	l.at = l.at.Add(time.Hour)
	l.reconcile(bg)
	if a, _ := l.st.App(bg, l.app.ID); onOne(a) != 1 {
		t.Fatal("changed while stopped")
	}
}

func TestLoadSurvivesARestart(t *testing.T) {
	l := byLoad(t, nil)
	l.cpu = 95
	l.want("busy", l.minutes(3), 2)
	l.again()
	l.wire()
	l.reconcile(bg)
	l.answers(l.app.ID, "i1", "i2")
	if ids := l.drv.ids(); !slices.Equal(ids, []string{"i1", "i2"}) {
		t.Fatalf("instances %v", ids)
	}
	l.live(l.app.ID) // a new version has as many
	l.answers(l.app.ID, "i3", "i4")
}

func TestLoadSettings(t *testing.T) {
	l := byLoad(t, nil)
	num := func(n int) *int { return &n }
	save := func(b patchBody) error { _, _, err := l.saveApp(bg, boss, l.app.ID, b); return err }
	for _, bad := range []int{-1, 11} {
		if err := save(patchBody{CopiesMax: num(bad)}); !errors.Is(err, errLoadMost) {
			t.Errorf("up to %d: %v", bad, err)
		}
	}
	if err := save(patchBody{Copies: num(4)}); !errors.Is(err, errLoadMost) {
		t.Errorf("more than the most: %v", err)
	}
	l.must(save(patchBody{Copies: num(4), CopiesMax: num(4)}))
	if a, _ := l.st.App(bg, l.app.ID); a.CopiesMax != 0 || onEach(a) != 4 || l.loadOf(a) != nil {
		t.Errorf("from 4 to 4 is %+v", a)
	}
	l.reconcile(bg)
	l.must(save(patchBody{Copies: num(2), CopiesMax: num(6)})) // it goes on from those that run
	if a, _ := l.st.App(bg, l.app.ID); onEach(a) != 4 {
		t.Errorf("%d run", onEach(a))
	}
	if _, err := l.saveVolumes(bg, l.app.ID, []core.Volume{{Name: "data", Path: "/data"}}); !errors.Is(err, errDataCopies) {
		t.Error(err)
	}
	kept := l.addApp(nil, nil, []core.Volume{{Name: "data", Path: "/data"}})
	if _, _, err := l.saveApp(bg, boss, kept.ID, patchBody{CopiesMax: num(3)}); !errors.Is(err, errCopiesData) || err.Error() != errCopiesData.Error() {
		t.Error(err)
	}
}

func TestLoadOnOneMachineOnly(t *testing.T) {
	b, _, _, _ := spreadBench(t)
	app, three := b.addApp(nil, nil, nil), 3
	b.live(app.ID)
	b.alsoOn(app.ID, "srv_far")
	if _, _, err := b.saveApp(bg, boss, app.ID, patchBody{CopiesMax: &three}); !errors.Is(err, errLoadSpread) || err.Error() != errLoadSpread.Error() {
		t.Error(err)
	}
}
