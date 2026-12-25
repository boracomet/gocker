package deploy

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/runtime"
)

func (f *farDriver) StoredOf(ctx context.Context, known func(string) bool) (map[string][]runtime.Stored, error) {
	if _, err := f.List(ctx); err != nil {
		return nil, err
	}
	f.vmu.Lock()
	defer f.vmu.Unlock()
	out := map[string][]runtime.Stored{}
	for _, k := range slices.Sorted(maps.Keys(f.volumes)) {
		if app, name, _ := strings.Cut(k, "/"); !known(app) {
			out[app] = append(out[app], runtime.Stored{Name: name, Size: 10})
		}
	}
	return out, nil
}

// farCompose lists only the apps that are in the panel, as the real one does.
type farCompose struct {
	*farDriver
	b *bench
}

func (f *farCompose) Name() string { return core.DriverCompose }
func (f *farCompose) List(ctx context.Context) ([]core.Instance, error) {
	all, err := f.farDriver.List(ctx)
	return slices.DeleteFunc(all, func(i core.Instance) bool {
		_, err := f.b.st.App(bg, i.AppID)
		return err != nil
	}), err
}
func (f *farCompose) EndGone(_ context.Context, app string, data bool) error {
	f.with(func() {
		f.note("end %s %t", app, data)
		maps.DeleteFunc(f.inst, func(_ string, i *core.Instance) bool { return i.AppID == app })
	})
	if data {
		f.vmu.Lock()
		maps.DeleteFunc(f.volumes, func(k string, _ map[string]string) bool { return strings.HasPrefix(k, app+"/") })
		f.vmu.Unlock()
	}
	return nil
}

func (f *farDriver) hasVolume(volume string) bool {
	f.vmu.Lock()
	defer f.vmu.Unlock()
	return f.volumes[volume] != nil
}

func (b *bench) leftNotes() (n int) {
	b.must(b.st.DB.QueryRow(`SELECT COUNT(*) FROM left_behind`).Scan(&n))
	return n
}

func (b *bench) deleteIt(id string, data, gone bool) ([]string, error) {
	b.t.Helper()
	a, err := b.st.App(bg, id)
	b.must(err)
	return b.deleteFrom(bg, a, data, gone)
}

// A server that is gone for good must not keep its apps in the panel for ever.
func TestForgetAnAppWhoseServerIsGone(t *testing.T) {
	b, _, there, _ := twoMachines(t)
	app := b.addApp(func(a *core.App) { a.ServerID = "srv_far" }, nil, []core.Volume{{Name: "data", Path: "/data"}})
	there.volumes[app.ID+"/data"] = map[string]string{"a": "1"}
	b.live(app.ID)

	setDown(there, true)
	if _, err := b.deleteIt(app.ID, true, false); !isCode(err, "driver_unavailable") {
		t.Fatal(err)
	}
	later, err := b.deleteIt(app.ID, true, true)
	if err != nil || !slices.Equal(later, []string{"srv_far"}) {
		t.Fatalf("%v, %v", later, err)
	}
	if _, err := b.st.App(bg, app.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	b.reconcile(bg)
	if b.leftNotes() != 1 {
		t.Fatal("nobody remembers what is left there")
	}
	setDown(there, false)
	b.until("the server to be clean", func() bool {
		b.reconcile(bg)
		return len(there.ids()) == 0 && !there.hasVolume(app.ID+"/data") && b.leftNotes() == 0
	})
}

// One that answers is cleaned at once, also when somebody took it to be gone.
func TestAServerThatAnswersIsNotGone(t *testing.T) {
	b, _, there, _ := twoMachines(t)
	app := b.addApp(func(a *core.App) { a.ServerID = "srv_far" }, nil, nil)
	b.live(app.ID)
	there.with(func() { there.trouble = refuse("remove") })
	if _, err := b.deleteIt(app.ID, false, true); err == nil {
		t.Fatal("forgotten, though its server answers")
	}
	there.with(func() { there.trouble = nil })
	if later, err := b.deleteIt(app.ID, false, true); err != nil || len(later) != 0 || len(there.ids()) != 0 {
		t.Errorf("%v, %v, %v", later, err, there.ids())
	}
}

func refuse(what string) func(context.Context, string, string) error {
	return func(_ context.Context, op, _ string) error {
		if op == what {
			return errors.New("not now")
		}
		return nil
	}
}

// Data that stayed on the first machine goes too, also when that machine is away at the moment.
func TestOldDataGoesOnceItsMachineIsBack(t *testing.T) {
	for _, data := range []bool{true, false} {
		b, here, there, _ := twoMachines(t)
		app := b.addApp(func(a *core.App) { a.ServerID = "srv_far" }, nil, []core.Volume{{Name: "data", Path: "/data"}})
		there.volumes[app.ID+"/data"] = map[string]string{"a": "1"}
		b.live(app.ID)
		if d := b.move(app.ID, ""); d.Status != core.DeployLive {
			t.Fatalf("%+v", d)
		}
		setDown(there, true)
		there.with(func() { there.trouble = func(context.Context, string, string) error { return errDown } })
		later, err := b.deleteIt(app.ID, data, false)
		if err != nil || (len(later) == 1) != data || here.hasVolume(app.ID+"/data") == data {
			t.Fatalf("data %t: %v, %v", data, later, err)
		}
		setDown(there, false)
		there.with(func() { there.trouble = nil })
		b.until("the note to be done with", func() bool { b.reconcile(bg); return b.leftNotes() == 0 })
		if there.hasVolume(app.ID+"/data") == data {
			t.Errorf("data %t: %v", data, there.volumes)
		}
	}
}

func composeAway(t *testing.T, server string) (b *bench, here, there *farCompose, app core.App) {
	b, h, f, _ := twoMachines(t)
	here, there = &farCompose{h, b}, &farCompose{f, b}
	b.o.Drivers.Set(core.DriverCompose, here)
	b.o.Drivers.Set(core.Place(core.DriverCompose, "srv_far"), there)
	app = b.addApp(func(a *core.App) {
		a.Source, a.Driver, a.Image, a.ServerID, a.Compose = core.SourceCompose, core.DriverCompose, "", server, core.Compose{Service: "web", Text: shop}
	}, nil, nil)
	for _, d := range []*farCompose{here, there} {
		d.with(func() {
			d.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.ID, i.Addr = app.ID, b.good; return nil }
		})
	}
	b.live(app.ID)
	return b, here, there, app
}

// A compose app comes back with the machine from which it was moved away. There it would work on old data.
func TestOldComposeProjectEndsOnTheOtherMachine(t *testing.T) {
	b, here, there, app := composeAway(t, "")
	old := func() {
		there.with(func() { there.inst[app.ID] = &core.Instance{ID: app.ID, AppID: app.ID, Running: true} })
	}
	look := func() {
		b.mu.Lock()
		b.roamed = time.Time{}
		b.mu.Unlock()
		b.reconcile(bg)
		b.wg.Wait()
	}
	old()
	there.machine.ID = here.machine.ID // the same machine under two addresses
	look()
	if len(there.ids()) != 1 {
		t.Fatal("the app itself was removed")
	}
	there.machine.ID = "there"
	setDown(here.farDriver, true)
	look()
	if len(there.ids()) != 1 {
		t.Fatal("removed while nobody knows how the app itself is")
	}
	setDown(here.farDriver, false)
	look()
	if len(there.ids()) != 0 || !strings.Contains(there.history(), "stop") || len(here.ids()) != 1 {
		t.Errorf("there %v, here %v", there.ids(), here.ids())
	}
}

func TestForgottenComposeAppEndsWhenItsServerIsBack(t *testing.T) {
	b, _, there, app := composeAway(t, "srv_far")
	if len(there.ids()) != 1 {
		t.Fatal("it does not run there")
	}
	there.vmu.Lock()
	there.volumes[app.ID+"/db"] = map[string]string{"a": "1"}
	there.vmu.Unlock()
	setDown(there.farDriver, true)
	if later, err := b.deleteIt(app.ID, true, true); err != nil || !slices.Contains(later, "srv_far") {
		t.Fatalf("%v, %v", later, err)
	}
	setDown(there.farDriver, false)
	b.until("the server to be clean", func() bool { b.reconcile(bg); return b.leftNotes() == 0 })
	if ids := there.ids(); len(ids) != 0 || there.hasVolume(app.ID+"/db") {
		t.Errorf("%v %v", ids, there.volumes)
	}
}

func TestKeptData(t *testing.T) {
	w := newWeb(t)
	here := newFar(w.good, "here")
	w.drv = here.fakeDriver
	w.o.Drivers.Set(core.DriverDocker, here)
	gone := w.addApp(func(a *core.App) { a.Name = "Old shop" }, nil, []core.Volume{{Name: "data", Path: "/data"}})
	next := w.addApp(nil, nil, []core.Volume{{Name: "data", Path: "/srv"}})
	bare := w.addApp(nil, nil, nil)
	here.volumes[gone.ID+"/data"] = map[string]string{"a.db": "orders"}
	here.volumes[next.ID+"/data"] = map[string]string{"a.db": "empty"}
	if v := w.ok("owner", "GET", "/kept", ""); len(v["items"].([]any)) != 0 {
		t.Fatalf("%v", v)
	}
	w.ok("owner", "DELETE", "/apps/"+gone.ID, "")
	v := w.ok("owner", "GET", "/kept", "")
	items := v["items"].([]any)
	if len(items) != 1 || item(items[0].(map[string]any), "app") != "Old shop" || item(items[0].(map[string]any), "size") != 10.0 || item(items[0].(map[string]any), "at") == 0.0 {
		t.Fatalf("%v", v)
	}
	for _, who := range []string{"dev", "nobody"} {
		if status, _, _ := w.call(who, "GET", "/kept", ""); status != 403 {
			t.Errorf("%s: %d", who, status)
		}
	}
	use := "/kept/" + gone.ID + "/use"
	w.refuse("owner", "POST", use, `{"serverId":"","to":"`+bare.ID+`"}`, "no_such_storage")
	w.live(next.ID)
	w.refuse("owner", "POST", use, `{"serverId":"","to":"`+next.ID+`"}`, "stop_first")
	w.must(w.Stop(bg, next.ID))
	w.ok("owner", "POST", use, `{"serverId":"","to":"`+next.ID+`"}`)
	if here.volumes[next.ID+"/data"]["a.db"] != "orders" || !here.hasVolume(gone.ID+"/data") {
		t.Errorf("%v", here.volumes)
	}
	w.refuse("owner", "DELETE", "/kept/"+next.ID, "", "not_found") // that is no kept data
	w.ok("owner", "DELETE", "/kept/"+gone.ID, "")
	if here.hasVolume(gone.ID+"/data") || !here.hasVolume(next.ID+"/data") {
		t.Errorf("%v", here.volumes)
	}
}

// slowPage answers only when told to.
func slowPage(t *testing.T, status func() int) string {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status()) }))
	t.Cleanup(s.Close)
	return strings.TrimPrefix(s.URL, "http://")
}

func TestAnAppMayPrepareForLong(t *testing.T) {
	b := newBench(t)
	b.tm.health, b.tm.slow = 20*time.Millisecond, time.Minute
	var ready atomic.Bool
	addr := slowPage(t, func() int {
		if ready.Load() {
			return 200
		}
		return 503
	})
	app := b.addApp(nil, nil, nil)
	b.drv.with(func() {
		b.drv.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = addr; return nil }
	})
	said := 0
	inst, err := b.waitLonger(bg, b.drv, app, "x", b.started(app), func(core.Text) { said++; ready.Store(true) })
	if err != nil || inst.Addr != addr || said != 1 {
		t.Errorf("%v, said %d times", err, said)
	}
	// An error of the app itself is no reason to wait, nor is one that ended.
	broken := slowPage(t, func() int { return 500 })
	b.drv.with(func() {
		b.drv.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = broken; return nil }
	})
	if _, err = b.waitLonger(bg, b.drv, app, "x", b.started(app), func(core.Text) { t.Error("waits on") }); !isCode(err, "answers_error") {
		t.Error(err)
	}
	b.drv.with(func() {
		b.drv.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = "127.0.0.1:1"; return nil }
	})
	last := b.started(app)
	_, err = b.waitLonger(bg, b.drv, app, "x", last, func(core.Text) {
		b.drv.with(func() { b.drv.inst[last.ID].Running = false })
	})
	if !isCode(err, "app_ended") {
		t.Error(err)
	}
	if m := messageOf(waitedFor(10*time.Minute, noPortError(app))); !strings.HasPrefix(m.EN, "Gocker waited 10 minutes. Nothing answered") {
		t.Error(m.EN)
	}
}

func (b *bench) started(app core.App) core.Instance {
	b.t.Helper()
	i, err := b.drv.Start(bg, core.InstanceSpec{App: app})
	b.must(err)
	return i
}

func TestLimitsWhereTheyWork(t *testing.T) {
	b, _, there, _ := twoMachines(t)
	there.machine.Memory, there.machine.Cores = 1<<30, 1
	far := core.App{Driver: core.DriverDocker, ServerID: "srv_far", MemoryMB: 2048}
	if err := b.checkLimits(far); !isCode(err, "bad_memory") || !strings.Contains(err.Error(), "1024 MB") {
		t.Error(err)
	}
	far.MemoryMB, far.CPUMilli = 1024, 2000
	if err := b.checkLimits(far); !isCode(err, "bad_cpu") {
		t.Error(err)
	}
	there.machine.Memory = 0 // it does not say
	if err := b.checkLimits(far); err != nil {
		t.Error(err)
	}

	app := b.addApp(func(a *core.App) {
		a.Source, a.Driver, a.Image, a.Compose = core.SourceCompose, core.DriverCompose, "", core.Compose{Service: "web", Text: shop}
	}, nil, nil)
	some, none, cmd := 512, 0, "npm run migrate"
	for _, p := range []patchBody{{MemoryMB: &some}, {CPUMilli: &some}, {BeforeCmd: &cmd}} {
		if _, _, err := b.saveApp(bg, boss, app.ID, p); !isCode(err, "in_compose_file") {
			t.Errorf("%+v: %v", p, err)
		}
	}
	if _, _, err := b.saveApp(bg, boss, app.ID, patchBody{MemoryMB: &none, CPUMilli: &none}); err != nil {
		t.Error(err)
	}
}

// An image that somebody cleaned away is downloaded before the time for a start begins to run.
func TestStartDownloadsTheImageAgain(t *testing.T) {
	b, here, _, _ := twoMachines(t)
	app := b.addApp(nil, nil, nil)
	d := b.live(app.ID)
	b.must(b.Stop(bg, app.ID))
	here.with(func() {
		clear(here.inst)
		clear(here.artifacts)
		here.calls = nil
	})
	b.must(b.Start(bg, app.ID))
	if h := here.history(); !strings.HasPrefix(h, "pull") || !strings.Contains(h, "start") {
		t.Errorf("%s: %s", d.Artifact, h)
	}

	// While it is there, nobody needs the image, nor the registry. And a missing one is there before anything is stopped.
	here.with(func() { clear(here.artifacts); here.calls = nil })
	b.must(b.Restart(bg, app.ID))
	if h := here.history(); strings.Contains(h, "pull") {
		t.Error(h)
	}
}

// slowPull is an engine whose download takes longer than a start may take.
type slowPull struct {
	*farDriver
	leave context.CancelFunc // the person closes the browser meanwhile
	left  time.Duration
}

func (p *slowPull) Pull(ctx context.Context, image string, w io.Writer) (string, error) {
	p.leave()
	end, _ := ctx.Deadline()
	p.left = time.Until(end)
	return p.farDriver.Pull(ctx, image, w)
}

func TestSlowDownloadDoesNotUseUpTheTimeForTheStart(t *testing.T) {
	b, here, _, _ := twoMachines(t)
	app := b.addApp(nil, nil, nil)
	b.live(app.ID)
	b.tm.build = time.Hour
	b.must(b.Stop(bg, app.ID))
	here.with(func() { clear(here.inst); clear(here.artifacts) })
	ctx, leave := context.WithCancel(bg)
	defer leave()
	p := &slowPull{farDriver: here, leave: leave}
	b.o.Drivers.Set(core.DriverDocker, p)
	b.must(b.Start(ctx, app.ID))
	if a, _ := b.st.App(bg, app.ID); a.Desired != core.StateRunning || p.left < 10*time.Minute {
		t.Errorf("%s, %s for the download", a.Desired, p.left)
	}
}

// Somebody deletes an app with its data, that fails halfway, and then decides to keep the data.
func TestTheLastWordAboutDataCounts(t *testing.T) {
	b, _, there, _ := twoMachines(t)
	app := b.addApp(nil, nil, []core.Volume{{Name: "data", Path: "/data"}})
	there.volumes[app.ID+"/data"] = map[string]string{"a": "1"}
	b.live(app.ID)
	b.noteGone(bg, app, []string{"srv_far"}, true)
	_, err := b.deleteIt(app.ID, false, false)
	b.must(err)
	b.until("the note to be done with", func() bool { b.reconcile(bg); return b.leftNotes() == 0 })
	if !there.hasVolume(app.ID + "/data") {
		t.Error("data that was to be kept is gone")
	}
}

func TestPreviewWithoutAVersionGetsOne(t *testing.T) {
	w, f, app, _ := previewWeb(t)
	f.set(12)
	w.ok("owner", "PUT", "/apps/"+app.ID+"/previews", `{"on":true,"most":2,"values":[],"files":[]}`)
	w.lookAtChanges(bg)
	p := w.previews(app.ID)[12]
	w.live(p.ID)
	count := func() (n int) {
		w.must(w.st.DB.QueryRow(`SELECT COUNT(*) FROM deployments WHERE app_id=?`, p.ID).Scan(&n))
		return n
	}
	had := count()
	w.lookAtChanges(bg)
	if count() != had {
		t.Error("published again for nothing")
	}
	_, err := w.st.DB.Exec(`UPDATE apps SET current_id='' WHERE id=?`, p.ID)
	w.must(err)
	_, err = w.st.DB.Exec(`DELETE FROM deployments WHERE app_id=?`, p.ID)
	w.must(err)
	w.lookAtChanges(bg)
	if count() != 1 {
		t.Error("a preview without a version stays empty")
	}
}
