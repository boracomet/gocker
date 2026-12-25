package deploy

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// again starts Gocker anew on the same data.
func (b *bench) again() {
	b.shutdown()
	b.wg.Wait()
	drivers := b.o.Drivers
	b.Service = b.open(b.st, b.o.DataDir)
	b.o.Drivers = drivers
	b.recover(bg)
	close(b.ready)
}

func (b *bench) pushed(appID string) *core.Deployment {
	b.t.Helper()
	d, err := b.Deploy(bg, core.DeployRequest{AppID: appID, Trigger: core.TriggerPush, CommitSHA: "abc"})
	b.must(err)
	return d
}

// cutShort is a version that Gocker left behind when it was killed.
func (b *bench) cutShort(app core.App, trigger, status string, change func(d *core.Deployment)) core.Deployment {
	b.t.Helper()
	d := core.Deployment{ID: core.NewID("dep"), AppID: app.ID, Status: status, Trigger: trigger, Branch: app.Branch, CreatedAt: core.Now()}
	b.must(b.st.CreateDeployment(bg, &d))
	d.StartedAt = core.Now()
	if change != nil {
		change(&d)
	}
	b.must(b.st.SaveDeployment(bg, d))
	return d
}

func TestPushGoesOnAfterARestart(t *testing.T) {
	b := newBench(t)
	stopped, killed, asked, twice := b.addGitApp("one"), b.addGitApp("two"), b.addGitApp("three"), b.addGitApp("four")
	b.holdBuilds()
	d := b.pushed(stopped.ID)
	b.building(d.ID)
	k := b.cutShort(killed, core.TriggerPoll, core.DeployStarting, func(d *core.Deployment) { d.Artifact, d.InstanceID = "img-ready", "half" })
	a := b.cutShort(asked, core.TriggerManual, core.DeployBuilding, nil)
	w := b.cutShort(twice, core.TriggerPush, core.DeployBuilding, nil)
	if !b.onceMore(bg, w) {
		t.Fatal("no second chance")
	}
	b.shutdown() // the service goes down in the middle of the build
	b.wg.Wait()
	b.drv.with(func() { b.drv.build, b.drv.calls = nil, nil })
	b.again()
	for _, id := range []string{d.ID, k.ID} {
		if got := b.wait(id); got.Status != core.DeployLive || got.InstanceID == "half" {
			t.Errorf("%+v", got)
		}
	}
	if h := b.drv.history(); strings.Count(h, "build") != 1 {
		t.Errorf("what was built already is built again: %s", h)
	}
	for _, id := range []string{a.ID, w.ID} {
		if got := b.wait(id); got.Status != core.DeployFailed || !strings.Contains(got.Error.EN, "publish again") {
			t.Errorf("%+v", got)
		}
	}
	if got, _ := b.st.Deployment(bg, k.ID); got.Number != 1 {
		t.Errorf("%+v", got)
	}
}

func TestOlderPushDoesNotComeBackOverANewerOne(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	old := b.cutShort(app, core.TriggerPush, core.DeployBuilding, nil)
	next := core.Deployment{ID: core.NewID("dep"), AppID: app.ID, Status: core.DeployQueued, Trigger: core.TriggerPush, CreatedAt: core.Now()}
	b.must(b.st.CreateDeployment(bg, &next))
	b.again()
	if d := b.wait(next.ID); d.Status != core.DeployLive {
		t.Errorf("%+v", d)
	}
	if d := b.wait(old.ID); d.Status != core.DeploySuperseded {
		t.Errorf("%+v", d)
	}
}

func TestPushIsTriedOnceMoreWhenTheEngineIsAway(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	b.drv.with(func() { b.drv.down = true })
	b.tm.again = time.Hour
	d := b.pushed(app.ID)
	waits := func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		l := b.lanes[app.ID]
		return l.running == nil && l.waiting != nil && !l.waiting.after.IsZero()
	}
	b.until("the second try to wait", waits)
	if got, _ := b.st.Deployment(bg, d.ID); got.Status != core.DeployQueued || slices.Contains(b.notes.kinds(), core.EventDeployFailed) {
		t.Fatalf("%+v %v", got, b.notes.kinds())
	}
	b.drv.with(func() { b.drv.down = false })
	b.again() // also when Gocker ends meanwhile
	if got := b.wait(d.ID); got.Status != core.DeployLive {
		t.Fatalf("%+v", got)
	}

	b.drv.with(func() { b.drv.down = true })
	d = b.pushed(app.ID)
	if got := b.wait(d.ID); got.Status != core.DeployFailed || !strings.Contains(got.Error.EN, "Docker is not running") {
		t.Fatalf("after the second try: %+v", got)
	}
	b.tm.again = time.Hour
	d = b.pushed(app.ID)
	b.until("the second try to wait", waits)
	got, err := b.st.Deployment(bg, d.ID)
	b.must(err)
	b.must(b.Cancel(bg, got))
	if got = b.wait(d.ID); got.Status != core.DeployCanceled {
		t.Fatalf("%+v", got)
	}
}

// The containers of a compose app are changed in place, and they do not say from which version they are.
func TestHalfUpdatedComposeAppGetsItsLiveVersionBack(t *testing.T) {
	b := newBench(t)
	b.o.Drivers.Set(core.DriverCompose, b.drv)
	app := b.addApp(func(a *core.App) {
		a.Source, a.Driver, a.Image, a.Compose = core.SourceCompose, core.DriverCompose, "", core.Compose{Service: "web", Text: shop}
	}, nil, nil)
	b.drv.with(func() {
		b.drv.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.ID, i.Addr = app.ID, b.good; return nil }
	})
	old := b.live(app.ID)
	b.cutShort(app, core.TriggerManual, core.DeployStarting, func(d *core.Deployment) { d.Artifact = "img-new" })
	b.drv.with(func() { b.drv.calls = nil })
	b.again()
	b.again() // the note outlives this too
	b.reconcile(bg)
	if h := b.drv.history(); h != "start i2" {
		t.Fatalf("driver did %q", h)
	}
	b.drv.with(func() {
		if got := b.drv.specs[app.ID]; got.DeploymentID != old.ID || got.Artifact != old.Artifact {
			t.Errorf("%+v", got)
		}
		b.drv.calls = nil
	})
	b.again()
	b.reconcile(bg)
	if h := b.drv.history(); h != "" {
		t.Errorf("and again: %q", h)
	}
}

func TestWhatAnInterruptedVersionSays(t *testing.T) {
	if got := interrupted(core.Deployment{Status: core.DeployBuilding}); !strings.Contains(got.EN, "Nothing was changed") {
		t.Error(got.EN)
	}
	for _, d := range []core.Deployment{{Status: core.DeployStarting}, {Status: core.DeployBuilding, Artifact: "x"}} {
		if got := interrupted(d); strings.Contains(got.EN, "Nothing was changed") || !strings.Contains(got.EN, "may have run already") {
			t.Errorf("%+v: %s", d, got.EN)
		}
	}
}

// Two requests of one app can both be waiting in the database when Gocker is killed between two steps.
func TestOnlyTheNewestRequestComesBack(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	old := b.cutShort(app, core.TriggerPush, core.DeployQueued, nil) // it waited for its second try
	b.onceMore(bg, old)
	next := b.cutShort(app, core.TriggerPush, core.DeployQueued, func(d *core.Deployment) { d.StartedAt = 0 })
	b.again()
	if d := b.wait(next.ID); d.Status != core.DeployLive {
		t.Errorf("%+v", d)
	}
	if d := b.wait(old.ID); d.Status != core.DeploySuperseded && d.Status != core.DeployReplaced {
		t.Errorf("%+v", d)
	}
}
