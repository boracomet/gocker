package deploy

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// everyOneElsewhere gives each new instance a page of its own.
func (b *bench) everyOneElsewhere() {
	b.drv.with(func() {
		b.drv.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = page(b.t, 200); return nil }
	})
}

func (b *bench) copies(appID string, n int) {
	b.t.Helper()
	_, _, err := b.saveApp(bg, &core.Principal{UserID: "user_1", RoleID: core.RoleOwner}, appID, patchBody{Copies: &n})
	b.must(err)
}

// places lists where an app gets its visitors, and which instances run there.
func (b *bench) answering(appID string) []string {
	b.t.Helper()
	at := map[string]string{}
	b.drv.with(func() {
		for id, i := range b.drv.inst {
			if i.Running {
				at[i.Addr] = id
			}
		}
	})
	var ids []string
	for _, r := range b.router.all() {
		if r.AppID == appID && r.Target != "" {
			for _, addr := range append([]string{r.Target}, r.Also...) {
				ids = append(ids, at[addr])
			}
		}
	}
	slices.Sort(ids)
	return ids
}

func (b *bench) answers(appID string, want ...string) {
	b.t.Helper()
	if got := b.answering(appID); !slices.Equal(got, want) {
		b.t.Fatalf("visitors go to %v, not to %v; driver did: %s", got, want, b.drv.history())
	}
}

func TestCopiesFollowTheirNumber(t *testing.T) {
	b := newBench(t)
	b.everyOneElsewhere()
	app := b.addApp(nil, nil, nil)
	b.live(app.ID)
	b.answers(app.ID, "i1")

	b.copies(app.ID, 3)
	b.reconcile(bg)
	b.answers(app.ID, "i1", "i2", "i3")
	b.reconcile(bg)
	if ids := b.drv.ids(); len(ids) != 3 {
		t.Fatalf("instances %v", ids)
	}
	b.copies(app.ID, 2)
	b.reconcile(bg)
	b.answers(app.ID, "i1", "i2")
	b.until("the third to go", func() bool { return len(b.drv.ids()) == 2 })

	for _, n := range []int{0, -1, maxCopies + 1} {
		if _, _, err := b.saveApp(bg, &core.Principal{}, app.ID, patchBody{Copies: &n}); !errors.Is(err, errCopies) {
			t.Fatalf("%d copies: %v", n, err)
		}
	}
}

func TestCopiesOfANewVersion(t *testing.T) {
	b := newBench(t)
	b.everyOneElsewhere()
	app := b.addApp(func(a *core.App) { a.Copies = 3 }, nil, nil)
	b.live(app.ID)
	b.answers(app.ID, "i1", "i2", "i3")
	b.live(app.ID) // all of the new version are ready before the first visitor comes
	b.answers(app.ID, "i4", "i5", "i6")
	b.until("the old ones to go", func() bool { return slices.Equal(b.drv.ids(), []string{"i4", "i5", "i6"}) })

	// One that does not work holds nobody up, and what does not start leaves nothing behind.
	n := 0
	b.drv.with(func() {
		b.drv.behave = func(_ core.InstanceSpec, i *core.Instance) error {
			if n++; n == 2 {
				i.Addr = b.bad
				return nil
			}
			i.Addr = page(t, 200)
			return nil
		}
	})
	b.live(app.ID)
	b.answers(app.ID, "i7")
	b.until("the others to go", func() bool { return slices.Equal(b.drv.ids(), []string{"i7"}) })
	b.reconcile(bg)
	b.answers(app.ID, "i10", "i7", "i9")
}

func TestCopiesAnswerForEachOther(t *testing.T) {
	b := newBench(t)
	b.everyOneElsewhere()
	at := time.Now()
	b.now = func() time.Time { return at }
	app := b.addApp(func(a *core.App) { a.Copies = 3 }, nil, nil)
	b.live(app.ID)

	end := func(id string) { b.drv.with(func() { b.drv.inst[id].Running = false }) }
	end("i2")
	b.reconcile(bg) // a new one takes its place
	b.answers(app.ID, "i1", "i3", "i4")
	end("i3")
	b.reconcile(bg) // too soon after the last one
	b.answers(app.ID, "i1", "i4")
	at = at.Add(time.Minute)
	b.reconcile(bg)
	b.answers(app.ID, "i1", "i4", "i5")

	// The one everything else works with is gone for good: another one steps in.
	b.drv.with(func() { delete(b.drv.inst, "i1") })
	at = at.Add(time.Minute)
	b.reconcile(bg)
	b.reconcile(bg)
	b.answers(app.ID, "i4", "i5", "i6")
	if d, _ := b.st.App(bg, app.ID); d.CurrentID == "" {
		t.Fatal("no live version")
	} else if cur, _ := b.st.Deployment(bg, d.CurrentID); cur.InstanceID != "i4" {
		t.Fatalf("the app itself is %s", cur.InstanceID)
	}
}

func TestWhoStepsIn(t *testing.T) {
	at := place{id: "dep", instanceID: "lost"}
	in := func(id, version string, running bool, started int64) core.Instance {
		return core.Instance{ID: id, DeploymentID: version, Running: running, StartedAt: started}
	}
	all := []core.Instance{in("other", "old", true, 1), in("dead", "dep", false, 1), in("young", "dep", true, 9), in("first", "dep", true, 5), in("next", "dep", true, 5)}
	for range all { // whatever the engine lists first
		all = append(all[1:], all[0])
		if i := at.find(all); i < 0 || all[i].ID != "first" {
			t.Fatalf("%d of %v", i, all)
		}
	}
	if i := at.find(all[:0]); i != -1 {
		t.Error(i)
	}
	if i := at.find([]core.Instance{in("dead", "dep", false, 1)}); i != 0 { // it is started again
		t.Error(i)
	}
	if i := at.find(append(all, in("lost", "dep", false, 9))); i != len(all) {
		t.Error(i)
	}
}

func TestCopiesStopAndStartWithTheirApp(t *testing.T) {
	b := newBench(t)
	b.everyOneElsewhere()
	app := b.addApp(func(a *core.App) { a.Copies = 2 }, nil, nil)
	b.live(app.ID)
	b.must(b.Stop(bg, app.ID))
	b.answers(app.ID)
	b.reconcile(bg)
	if ids := b.drv.ids(); !slices.Equal(ids, []string{"i1"}) {
		t.Fatalf("instances of a stopped app: %v", ids)
	}
	b.must(b.Start(bg, app.ID))
	b.reconcile(bg)
	b.answers(app.ID, "i1", "i3")
	b.must(b.Restart(bg, app.ID))
	b.answers(app.ID, "i1")
	b.reconcile(bg)
	b.answers(app.ID, "i1", "i4")
	b.until("the old copy to go", func() bool { return slices.Equal(b.drv.ids(), []string{"i1", "i4"}) })
	b.must(b.Delete(bg, app, true))
	if ids := b.drv.ids(); len(ids) != 0 {
		t.Fatalf("left behind: %v", ids)
	}
}

// Whoever wants to stop an app does not wait for a copy that is still starting.
func TestCopiesMakeWay(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, nil)
	b.live(app.ID)
	b.tm.health = time.Hour
	b.drv.with(func() {
		b.drv.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = b.bad; return nil }
	})
	b.copies(app.ID, 2)
	b.Service.reconcile(bg)
	b.until("the copy", func() bool { return len(b.drv.ids()) == 2 })
	ctx, cancel := context.WithTimeout(bg, 3*time.Second)
	defer cancel()
	b.must(b.Stop(ctx, app.ID))
	b.reconcile(bg)
	if ids := b.drv.ids(); !slices.Equal(ids, []string{"i1"}) {
		t.Fatalf("instances %v", ids)
	}
}

func TestCopiesNeverShareStoredData(t *testing.T) {
	b := newBench(t)
	b.everyOneElsewhere()
	owner, two := &core.Principal{RoleID: core.RoleOwner}, 2
	for what, x := range map[string]struct {
		app  func(*core.App)
		vols []core.Volume
		want error
	}{
		"volume":  {nil, []core.Volume{{Name: "data", Path: "/data"}}, errCopiesData},
		"no page": {func(a *core.App) { a.Web = false }, nil, errCopiesPages},
	} {
		app := b.addApp(x.app, nil, x.vols)
		if _, _, err := b.saveApp(bg, owner, app.ID, patchBody{Copies: &two}); !errors.Is(err, x.want) || err.Error() != x.want.Error() {
			t.Errorf("%s: %v", what, err)
		}
	}
	app := b.addApp(func(a *core.App) { a.Copies = 2 }, nil, nil)
	if _, err := b.saveVolumes(bg, app.ID, []core.Volume{{Name: "data", Path: "/data"}}); !errors.Is(err, errDataCopies) {
		t.Errorf("a folder for two copies: %v", err)
	}
	// The image itself asks for a place to store data.
	b.o.Drivers = core.NewDrivers(map[string]core.Driver{core.DriverDocker: struct {
		*fakeDriver
		keeper
	}{b.drv, keeper{}}})
	b.live(app.ID)
	b.reconcile(bg)
	b.answers(app.ID, "i1")
	if ids := b.drv.ids(); !slices.Equal(ids, []string{"i1"}) {
		t.Fatalf("instances %v", ids)
	}
}

func TestTrialAndCopies(t *testing.T) {
	b := newBench(t)
	b.everyOneElsewhere()
	app := b.addGitApp("one")
	b.live(app.ID)
	b.copies(app.ID, 2)
	b.reconcile(bg)
	b.answers(app.ID, "i1", "i2")
	d, err := b.Deploy(bg, core.DeployRequest{AppID: app.ID, Trigger: core.TriggerManual, Trial: true})
	b.must(err)
	if d := b.wait(d.ID); d.Status != core.DeployTrial {
		t.Fatalf("trial is %s: %s", d.Status, d.Error.EN)
	}
	b.reconcile(bg)
	b.answers(app.ID, "i1", "i2") // the version on trial runs once
	if _, err := b.OpenTrial(bg, app.ID); err != nil {
		t.Fatal(err)
	}
	b.reconcile(bg)
	b.answers(app.ID, "i3", "i4")
	b.until("the old ones to go", func() bool { return slices.Equal(b.drv.ids(), []string{"i3", "i4"}) })
}
