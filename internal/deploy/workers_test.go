package deploy

import (
	"slices"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func worker(a *core.App) { a.Web, a.Port = false, 0 }

func (b *bench) nobodyListens() {
	b.drv.with(func() { b.drv.behave = func(core.InstanceSpec, *core.Instance) error { return nil } })
}

// working lists the instances that the panel counts as the app and its copies.
func (b *bench) working(app core.App, want ...string) {
	b.t.Helper()
	app, err := b.st.App(bg, app.ID)
	b.must(err)
	cur, err := b.st.Deployment(bg, app.CurrentID)
	b.must(err)
	ids := []string{cur.InstanceID}
	for _, one := range b.besides(app) {
		ids = append(ids, one.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, want) {
		b.t.Fatalf("at work: %v, not %v; driver did: %s", ids, want, b.drv.history())
	}
	if v, err := b.view(bg, boss, app); err != nil || v.CopiesUp != len(want) {
		b.t.Fatalf("the page counts %d of %d, %v", v.CopiesUp, len(want), err)
	}
	if at := b.answering(app.ID); len(at) != 0 {
		b.t.Fatalf("a worker gets visitors: %v", at)
	}
	for _, at := range append(b.snapshotTargets()[app.ID].everywhere(app), b.snapshotTargets()[app.ID].home()...) {
		b.t.Fatalf("a worker has the address %q", at)
	}
}

func TestCopiesOfAWorker(t *testing.T) {
	b := newBench(t)
	b.nobodyListens()
	app := b.addApp(func(a *core.App) { worker(a); a.Copies = 3 }, nil, nil)
	b.live(app.ID)
	b.working(app, "i1", "i2", "i3")
	b.reconcile(bg)
	b.working(app, "i1", "i2", "i3")

	b.copies(app.ID, 2)
	b.reconcile(bg)
	b.working(app, "i1", "i2")
	b.until("the third to go", func() bool { return len(b.drv.ids()) == 2 })

	b.live(app.ID)
	b.working(app, "i4", "i5")
	b.until("the old ones to go", func() bool { return slices.Equal(b.drv.ids(), []string{"i4", "i5"}) })

	b.must(b.Restart(bg, app.ID))
	b.reconcile(bg)
	b.working(app, "i4", "i6")
	b.until("the old copy to go", func() bool { return slices.Equal(b.drv.ids(), []string{"i4", "i6"}) })

	b.must(b.Stop(bg, app.ID))
	b.reconcile(bg)
	if ids := b.drv.ids(); !slices.Equal(ids, []string{"i4"}) {
		t.Fatalf("instances of a stopped worker: %v", ids)
	}
	b.must(b.Start(bg, app.ID))
	b.reconcile(bg)
	b.working(app, "i4", "i7")
	b.must(b.Delete(bg, app, true))
	if ids := b.drv.ids(); len(ids) != 0 {
		t.Fatalf("left behind: %v", ids)
	}
}

// The panel starts again and finds its workers: it takes them as they are.
func TestCopiesOfAWorkerAfterARestart(t *testing.T) {
	b := newBench(t)
	b.nobodyListens()
	app := b.addApp(func(a *core.App) { worker(a); a.Copies = 3 }, nil, nil)
	b.live(app.ID)
	b.again()
	b.reconcile(bg)
	b.reconcile(bg)
	b.working(app, "i1", "i2", "i3")
	if ids := b.drv.ids(); !slices.Equal(ids, []string{"i1", "i2", "i3"}) {
		t.Fatalf("instances %v", ids)
	}
}

func TestCopiesOfAWorkerThatEnd(t *testing.T) {
	b := newBench(t)
	at := time.Now()
	b.now = func() time.Time { return at }
	n := 0
	b.drv.with(func() {
		b.drv.behave = func(_ core.InstanceSpec, i *core.Instance) error {
			n++
			i.Running = n != 2
			return nil
		}
	})
	app := b.addApp(func(a *core.App) { worker(a); a.Copies = 2 }, nil, nil)
	b.live(app.ID) // the one that did not stay holds nobody up and leaves nothing behind
	b.working(app, "i1")
	b.reconcile(bg)
	b.working(app, "i1", "i3")

	b.drv.with(func() { b.drv.inst["i3"].Running = false })
	at = at.Add(time.Minute)
	b.reconcile(bg)
	b.working(app, "i1", "i4")

	b.drv.with(func() { delete(b.drv.inst, "i1") }) // the other one steps in
	at = at.Add(time.Minute)
	b.reconcile(bg)
	b.reconcile(bg)
	b.working(app, "i4", "i5")
}

func TestSpreadWorker(t *testing.T) {
	b, here, there, _ := spreadBench(t)
	b.nobodyListens()
	here.with(func() { here.behave = func(core.InstanceSpec, *core.Instance) error { return nil } })
	there.with(func() {
		there.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.ID = "far-" + i.ID; return nil }
	})
	app := b.addApp(worker, nil, nil)
	b.live(app.ID)
	b.alsoOn(app.ID, "srv_far")
	b.copies(app.ID, 2)
	up := func() (out []int) {
		b.reconcile(bg)
		a, err := b.st.App(bg, app.ID)
		b.must(err)
		v, err := b.view(bg, boss, a)
		b.must(err)
		for _, m := range v.Machines {
			out = append(out, m.Up)
		}
		return append(out, v.CopiesUp)
	}
	b.until("two on each", func() bool { return slices.Equal(up(), []int{2, 2, 4}) })
	setDown(there, true)
	b.until("the silence to be seen", func() bool { return slices.Equal(up(), []int{2, 0, 2}) })
	setDown(there, false)
	b.until("them to be back", func() bool { return slices.Equal(up(), []int{2, 2, 4}) })
	if ids := there.ids(); len(ids) != 2 {
		t.Errorf("there run %v", ids)
	}
	b.alsoOn(app.ID)
	b.until("the other machine to be empty", func() bool { b.reconcile(bg); return len(there.ids()) == 0 })
	if ids := here.ids(); len(ids) != 2 {
		t.Errorf("here run %v", ids)
	}
}
