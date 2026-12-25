package deploy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

var boss = &core.Principal{UserID: "user_1", RoleID: core.RoleOwner, Caps: []core.Cap{core.CapAll}}

// spreadBench has two machines on which every instance has a page and a name of its own.
func spreadBench(t *testing.T) (b *bench, here, there *farDriver, fronts *fakeFronts) {
	b, here, there, fronts = twoMachines(t)
	b.everyOneElsewhere()
	there.with(func() {
		there.behave = func(_ core.InstanceSpec, i *core.Instance) error {
			i.ID, i.Addr = "far-"+i.ID, page(t, 200)
			return nil
		}
	})
	return b, here, there, fronts
}

func (b *bench) alsoOn(appID string, servers ...string) {
	b.t.Helper()
	_, _, err := b.saveApp(bg, boss, appID, patchBody{AlsoOn: &servers})
	b.must(err)
}

// serves lists the instances that get the visitors of an app, wherever they run.
func serves(b *bench, appID string, all ...*farDriver) []string {
	at := map[string]string{}
	for _, d := range all {
		d.with(func() {
			for id, i := range d.inst {
				at[i.Addr] = id
			}
		})
	}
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

// comeTo looks again and again, as the panel does, until the visitors go to exactly these instances.
func comeTo(b *bench, appID string, all []*farDriver, want ...string) {
	b.t.Helper()
	b.until("visitors at "+strings.Join(want, " "), func() bool {
		b.reconcile(bg)
		return slices.Equal(serves(b, appID, all...), want)
	})
}

func setDown(d *farDriver, down bool) { d.with(func() { d.down = down }) }

func TestSpread(t *testing.T) {
	b, here, there, fronts := spreadBench(t)
	both := []*farDriver{here, there}
	app := b.addApp(nil, nil, nil)
	first := b.live(app.ID)
	b.alsoOn(app.ID, "srv_far", "srv_far", "")
	a, err := b.st.App(bg, app.ID)
	b.must(err)
	if a.AlsoOn != "srv_far" || !slices.Equal(a.Others(), []string{"srv_far"}) {
		t.Fatalf("stored as %q, others %v", a.AlsoOn, a.Others())
	}
	comeTo(b, app.ID, both, "far-i1", "i1")
	if h := there.history(); !strings.Contains(h, "pull") || strings.Contains(h, "load") {
		t.Errorf("the image came there by %s", h)
	}
	b.copies(app.ID, 2) // on each
	comeTo(b, app.ID, both, "far-i1", "far-i2", "i1", "i2")

	// A new version is on both machines before the first visitor comes.
	second := b.live(app.ID)
	if got := serves(b, app.ID, both...); !slices.Equal(got, []string{"far-i3", "far-i4", "i3", "i4"}) {
		t.Fatalf("visitors of the new version go to %v", got)
	}
	b.until("the old ones to go", func() bool {
		return slices.Equal(there.ids(), []string{"far-i3", "far-i4"}) && slices.Equal(here.ids(), []string{"i3", "i4"})
	})
	if first.Artifact != second.Artifact {
		t.Fatalf("this test takes them to be the same: %s, %s", first.Artifact, second.Artifact)
	}
	if v, err := b.view(bg, boss, a); err != nil || v.CopiesUp != 4 || len(v.Machines) != 2 || v.Machines[1].Up != 2 || v.Machines[1].Name.EN != "Far" {
		t.Errorf("%+v, %v", v, err)
	}
	if r := fronts.of("srv_far"); len(r) != 0 {
		t.Errorf("the other server answers itself: %+v", r)
	}

	// Off that machine again.
	b.alsoOn(app.ID)
	comeTo(b, app.ID, both, "i3", "i4")
	b.until("the other machine to be empty", func() bool {
		b.reconcile(bg)
		return len(there.ids()) == 0 && !there.has(second.Artifact)
	})
	if !here.has(second.Artifact) {
		t.Error("the version is gone from its own machine")
	}
}

func (f *farDriver) has(artifact string) (yes bool) {
	f.with(func() { yes = f.artifacts[artifact] })
	return yes
}

// A machine that does not answer gets no visitors, and holds nothing up.
func TestSpreadMachineAway(t *testing.T) {
	b, here, there, _ := spreadBench(t)
	both := []*farDriver{here, there}
	app := b.addGitApp("one")
	b.live(app.ID)
	b.alsoOn(app.ID, "srv_far")
	comeTo(b, app.ID, both, "far-i1", "i1")
	if h := there.history(); !strings.Contains(h, "load") || strings.Contains(h, "build") {
		t.Errorf("the version came there by %s", h)
	}

	setDown(there, true)
	b.reconcile(bg)
	if got := serves(b, app.ID, both...); !slices.Equal(got, []string{"i1"}) {
		t.Fatalf("visitors go to %v", got)
	}
	d := b.live(app.ID) // without that machine
	if got := serves(b, app.ID, both...); !slices.Equal(got, []string{"i2"}) {
		t.Fatalf("visitors go to %v", got)
	}
	setDown(there, false)
	comeTo(b, app.ID, both, "far-i2", "i2")
	b.until("the old version to go there", func() bool { b.reconcile(bg); return slices.Equal(there.ids(), []string{"far-i2"}) })

	// Now its own machine. The other one goes on, and can take the app over.
	setDown(here, true)
	b.reconcile(bg)
	if got := serves(b, app.ID, both...); !slices.Equal(got, []string{"far-i2"}) {
		t.Fatalf("visitors go to %v", got)
	}
	a, err := b.st.App(bg, app.ID)
	b.must(err)
	v, err := b.view(bg, boss, a)
	b.must(err)
	if !v.Machines[0].Away || v.Machines[0].Up != 0 || v.CopiesUp != 1 {
		t.Errorf("%+v", v.Machines)
	}
	moved := b.move(app.ID, "srv_far")
	if moved.Status != core.DeployLive || moved.Artifact != d.Artifact {
		t.Fatalf("%+v", moved)
	}
	a, err = b.st.App(bg, app.ID)
	b.must(err)
	if a.ServerID != "srv_far" || a.AlsoOn != "" {
		t.Fatalf("on %q and %q", a.ServerID, a.AlsoOn)
	}
	b.reconcile(bg)

	// The machine that was lost comes back, with what ran there. It goes, because the app is somewhere else now.
	setDown(here, false)
	b.mu.Lock()
	b.roamed = time.Time{}
	b.mu.Unlock()
	b.until("the lost one to be empty", func() bool { b.reconcile(bg); return len(here.ids()) == 0 })
	b.until("only the live one to run there", func() bool { return slices.Equal(there.ids(), []string{"far-i3"}) })
}

func TestSpreadFollowsItsApp(t *testing.T) {
	b, here, there, _ := spreadBench(t)
	both := []*farDriver{here, there}
	app := b.addApp(nil, nil, nil)
	b.live(app.ID)
	b.alsoOn(app.ID, "srv_far")
	comeTo(b, app.ID, both, "far-i1", "i1")

	b.must(b.Stop(bg, app.ID))
	b.reconcile(bg)
	if len(there.ids()) != 0 || len(serves(b, app.ID, both...)) != 0 {
		t.Fatalf("a stopped app runs as %v", there.ids())
	}
	b.must(b.Start(bg, app.ID))
	comeTo(b, app.ID, both, "far-i2", "i1")
	b.must(b.Restart(bg, app.ID))
	comeTo(b, app.ID, both, "far-i3", "i1")

	// Deleted while the other machine is away: what runs there goes as soon as it answers.
	setDown(there, true)
	b.reconcile(bg)
	a, err := b.st.App(bg, app.ID)
	b.must(err)
	b.must(b.Delete(bg, a, true))
	if len(here.ids()) != 0 || len(there.ids()) == 0 {
		t.Fatalf("here %v, there %v", here.ids(), there.ids())
	}
	setDown(there, false)
	b.until("nothing to be left", func() bool {
		b.reconcile(bg)
		var notes int
		b.must(b.st.DB.QueryRow(`SELECT COUNT(*) FROM left_behind`).Scan(&notes))
		return len(there.ids()) == 0 && notes == 0
	})
}

// An image that the other machine cannot download comes from the first one.
func TestSpreadWithoutInternet(t *testing.T) {
	b, here, there, _ := spreadBench(t)
	there.offline = true
	app := b.addApp(nil, nil, nil)
	b.live(app.ID)
	b.alsoOn(app.ID, "srv_far")
	comeTo(b, app.ID, []*farDriver{here, there}, "far-i1", "i1")
	if h := there.history(); !strings.Contains(h, "load") {
		t.Error(h)
	}
}

// An app whose own server receives visitors itself is reached through the panel once it runs on both.
func TestSpreadFromAServer(t *testing.T) {
	b, here, there, fronts := spreadBench(t)
	app := b.addApp(func(a *core.App) { a.ServerID = "srv_far" }, nil, nil)
	_, err := b.st.DB.Exec(`INSERT INTO domains (id, app_id, host, https, created_at) VALUES ('dom_1', ?, 'blog.example.com', ?, 1)`, app.ID, true)
	b.must(err)
	b.live(app.ID)
	if slices.Contains(b.router.hosts(app.ID), "blog.example.com:true") || len(fronts.of("srv_far")) != 1 {
		t.Fatalf("%v, %+v", b.router.hosts(app.ID), fronts.of("srv_far"))
	}
	b.alsoOn(app.ID, core.OnPanel)
	comeTo(b, app.ID, []*farDriver{here, there}, "far-i1", "i1")
	if !slices.Contains(b.router.hosts(app.ID), "blog.example.com:true") {
		t.Errorf("the panel answers for %v", b.router.hosts(app.ID))
	}
	if r := fronts.of("srv_far"); len(r) != 1 || len(r[0].Hosts) != 1 { // until the records lead to the panel
		t.Errorf("the server answers for %+v", r)
	}
}

func TestSpreadRefused(t *testing.T) {
	b, here, there, _ := spreadBench(t)
	plain := func(*core.App) {}
	for what, x := range map[string]struct {
		app     func(*core.App)
		vols    []core.Volume
		who     *core.Principal
		on      string
		prepare func()
		want    error
	}{
		"stored data":       {plain, []core.Volume{{Name: "data", Path: "/data"}}, boss, "srv_far", nil, errSpreadData},
		"no page":           {func(a *core.App) { a.Web = false }, nil, boss, "srv_far", nil, errSpreadPages},
		"without Docker":    {func(a *core.App) { a.Driver = core.DriverProcess }, nil, boss, "srv_far", nil, errOnlyContainers},
		"an unknown server": {plain, nil, boss, "srv_gone", nil, errSpreadServer},
		"no right":          {plain, nil, &core.Principal{RoleID: core.RoleOwner}, "srv_far", nil, errSpreadRight},
		"the same machine":  {plain, nil, boss, "srv_far", func() { there.machine = here.machine }, errSpreadSame},
	} {
		app := b.addApp(x.app, nil, x.vols)
		was := there.machine
		if x.prepare != nil {
			x.prepare()
		}
		if _, _, err := b.saveApp(bg, x.who, app.ID, patchBody{AlsoOn: &[]string{x.on}}); !errors.Is(err, x.want) || err.Error() != x.want.Error() {
			t.Errorf("%s: %v", what, err)
		}
		there.machine = was
	}
	// A built version only fits one kind of processor. An image from a registry can be there for both.
	there.machine.Platform = "linux/arm64"
	built, image := b.addGitApp("one"), b.addApp(nil, nil, nil)
	if _, _, err := b.saveApp(bg, boss, built.ID, patchBody{AlsoOn: &[]string{"srv_far"}}); !errors.Is(err, errOtherKind) {
		t.Error(err)
	}
	b.alsoOn(image.ID, "srv_far")
	if _, err := b.saveVolumes(bg, image.ID, []core.Volume{{Name: "data", Path: "/data"}}); !errors.Is(err, errDataSpread) || err.Error() != errDataSpread.Error() {
		t.Error(err)
	}
	setDown(there, true)
	if _, _, err := b.saveApp(bg, boss, b.addApp(nil, nil, nil).ID, patchBody{AlsoOn: &[]string{"srv_far"}}); err == nil || !strings.Contains(messageOf(err).EN, "Far: ") {
		t.Error(err)
	}
	// Whoever may not add a machine can still change the rest.
	name := "Renamed"
	if _, _, err := b.saveApp(context.Background(), &core.Principal{RoleID: core.RoleOwner}, image.ID, patchBody{Name: &name}); err != nil {
		t.Error(err)
	}
}

// Nothing of an app that runs on one machine is looked for on others before the time has come, and stored data stays.
func TestSpreadLeavesDataAlone(t *testing.T) {
	b, here, there, _ := spreadBench(t)
	app := b.addApp(nil, nil, []core.Volume{{Name: "data", Path: "/data"}})
	here.volumes[app.ID+"/data"] = map[string]string{"a": "1"}
	b.live(app.ID)
	b.move(app.ID, "srv_far")
	b.mu.Lock()
	b.roamed = time.Time{}
	b.mu.Unlock()
	b.reconcile(bg)
	b.reconcile(bg)
	if len(there.ids()) != 1 || here.volumes[app.ID+"/data"]["a"] != "1" || there.volumes[app.ID+"/data"]["a"] != "1" {
		t.Errorf("there %v, data here %v, there %v", there.ids(), here.volumes, there.volumes)
	}
	left, err := b.leftBehind(bg, app.ID)
	b.must(err)
	if len(left) != 1 {
		t.Errorf("left: %+v", left)
	}
}
