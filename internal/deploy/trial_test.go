package deploy

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// try deploys a version beside the live one, at an address of its own, and returns both.
func (b *bench) try(appID string) (core.Deployment, string) {
	b.t.Helper()
	addr := page(b.t, 200)
	b.drv.with(func() { b.drv.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = addr; return nil } })
	d, err := b.Deploy(bg, core.DeployRequest{AppID: appID, Trigger: core.TriggerManual, UserID: "user_1", Trial: true})
	b.must(err)
	got := b.wait(d.ID)
	if got.Status != core.DeployTrial || !got.Trial {
		b.t.Fatalf("the second version is %s: %s", got.Status, got.Error.EN)
	}
	return got, addr
}

func (b *bench) trial(appID string) *core.Trial {
	b.t.Helper()
	for _, r := range b.router.all() {
		if r.AppID == appID {
			return r.Trial
		}
	}
	b.t.Fatal("no route")
	return nil
}

func (b *bench) status(id string) string {
	b.t.Helper()
	d, err := b.st.Deployment(bg, id)
	b.must(err)
	return d.Status
}

func TestTrialRunsBesideTheLiveVersion(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	first := b.live(app.ID)
	second, addr := b.try(app.ID)

	for range 3 { // the periodic check leaves both alone
		b.reconcile(bg)
	}
	b.prune(b.drv, app.ID, "")
	if ids := b.drv.ids(); !slices.Equal(ids, []string{first.InstanceID, second.InstanceID}) {
		t.Fatalf("instances %v", ids)
	}
	b.drv.with(func() {
		if !b.drv.artifacts[second.Artifact] || !b.drv.artifacts[first.Artifact] {
			t.Errorf("a version in use was removed: %v", b.drv.artifacts)
		}
	})
	a, _ := b.st.App(bg, app.ID)
	if st, _ := b.state(app.ID); a.CurrentID != first.ID || b.status(first.ID) != core.DeployLive || st != stateRunning || b.router.target(app.ID) != b.good {
		t.Fatalf("live is %s (%s), app %s, traffic to %q", a.CurrentID, b.status(first.ID), st, b.router.target(app.ID))
	}
	got := b.trial(app.ID)
	if got == nil || got.Target != addr || got.Version != second.ID || got.Live != first.ID || len(got.Key) < 20 || got.Percent != 0 || got.From != nil {
		t.Fatalf("route %+v", got)
	}
	if k := b.notes.kinds(); len(k) != 2 {
		t.Fatalf("notifications %v", k)
	}

	office := netip.MustParsePrefix("203.0.113.0/24")
	b.must(b.ShareTrial(bg, app.ID, 25, []netip.Prefix{office}))
	if now := b.trial(app.ID); now.Percent != 25 || !slices.Equal(now.From, []netip.Prefix{office}) || now.Key != got.Key {
		t.Fatalf("after sharing %+v", now)
	}
	for _, n := range []int{-1, 101} {
		if err := b.ShareTrial(bg, app.ID, n, nil); !errors.Is(err, errPercent) {
			t.Fatalf("%d percent: %v", n, err)
		}
	}
}

func TestTrialOpensForEverybody(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, nil)
	if _, err := b.OpenTrial(bg, app.ID); !errors.Is(err, errNotDeployed) {
		t.Fatalf("never live: %v", err)
	}
	first := b.live(app.ID)
	if _, err := b.OpenTrial(bg, app.ID); !errors.Is(err, errNoTrial) {
		t.Fatalf("nothing on trial: %v", err)
	}
	second, addr := b.try(app.ID)

	// One that does not answer is never opened.
	b.drv.with(func() { b.drv.inst[second.InstanceID].Addr = b.bad })
	if _, err := b.OpenTrial(bg, app.ID); !errors.Is(err, errTrialDown) || b.router.target(app.ID) != b.good || b.trial(app.ID) == nil {
		t.Fatalf("a broken one: %v, traffic to %q", err, b.router.target(app.ID))
	}
	b.drv.with(func() { b.drv.inst[second.InstanceID].Addr = addr; b.drv.calls = nil })

	before, err := b.st.Deployment(bg, second.ID)
	b.must(err)
	time.Sleep(5 * time.Millisecond)
	b.mu.Lock()
	b.laneLocked(app.ID).w2.restarts = -1 // the engine did not tell the number when it was last looked at
	b.mu.Unlock()
	d, err := b.OpenTrial(bg, app.ID)
	b.must(err)
	if d.FinishedAt != before.FinishedAt {
		t.Error("the time on trial counts as time it took to publish")
	}
	a, _ := b.st.App(bg, app.ID)
	if d.ID != second.ID || d.Status != core.DeployLive || a.CurrentID != second.ID || b.status(second.ID) != core.DeployLive || b.status(first.ID) != core.DeployReplaced {
		t.Fatalf("live is %s, the versions are %s and %s", a.CurrentID, b.status(first.ID), b.status(second.ID))
	}
	if b.router.target(app.ID) != addr || b.trial(app.ID) != nil || slices.Contains(b.router.past, "") {
		t.Fatalf("traffic %q, trial %v", b.router.past, b.trial(app.ID))
	}
	b.until("the old instance to go", func() bool { return slices.Equal(b.drv.ids(), []string{second.InstanceID}) })
	b.reconcile(bg)
	if h := b.drv.history(); strings.Contains(h, "start") || strings.Contains(h, "again") {
		t.Fatalf("nothing had to be started, but the driver did: %s", h)
	}
	if st, _ := b.state(app.ID); st != stateRunning {
		t.Fatalf("app is %s", st)
	}
	if _, err := b.Rollback(bg, app.ID, first.ID, "user_1"); err != nil {
		t.Fatalf("the way back: %v", err)
	}
}

func TestTrialIsTakenBack(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	first := b.live(app.ID)
	second, _ := b.try(app.ID)
	b.must(b.ShareTrial(bg, app.ID, 50, nil))
	key := b.trial(app.ID).Key

	// Also while a newer version is being built.
	building, release := make(chan struct{}), make(chan struct{})
	b.drv.with(func() {
		b.drv.build = func(context.Context, core.BuildRequest, io.Writer) (string, error) {
			close(building)
			<-release
			return "img:newer", nil
		}
	})
	next, err := b.Deploy(bg, core.DeployRequest{AppID: app.ID, Trigger: core.TriggerPush})
	b.must(err)
	<-building
	if _, err := b.OpenTrial(bg, app.ID); !errors.Is(err, errBusy) {
		t.Fatalf("opened in the middle of a change: %v", err)
	}
	_, err = b.TakeBack(bg, app.ID)
	b.must(err)
	if d, _ := b.st.Deployment(bg, second.ID); d.Status != core.DeployCanceled || d.Error.TR == "" || b.trial(app.ID) != nil || b.router.target(app.ID) != b.good {
		t.Fatalf("taken back: %+v, trial %v", d, b.trial(app.ID))
	}
	b.until("its instance to go", func() bool { return slices.Equal(b.drv.ids(), []string{first.InstanceID}) })
	if _, err := b.TakeBack(bg, app.ID); !errors.Is(err, errNoTrial) {
		t.Fatalf("twice: %v", err)
	}
	if err := b.ShareTrial(bg, app.ID, 5, nil); !errors.Is(err, errNoTrial) {
		t.Fatalf("shared without a trial: %v", err)
	}
	// The push was meant for the trial. It does not reach everybody now, but begins again with the link only.
	close(release)
	if d := b.wait(next.ID); d.Status != core.DeployTrial {
		t.Fatalf("the push is %s", d.Status)
	}
	if tr := b.trial(app.ID); tr.Percent != 0 || tr.Key == key || b.router.target(app.ID) != b.good {
		t.Fatalf("new trial %+v", tr)
	}
}

func TestNewCodeReplacesTheTrial(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	first := b.live(app.ID)
	second, _ := b.try(app.ID)
	b.must(b.ShareTrial(bg, app.ID, 5, []netip.Prefix{netip.MustParsePrefix("203.0.113.7/32")}))
	before := *b.trial(app.ID)

	// A version that does not work changes nothing.
	b.drv.with(func() {
		b.drv.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = b.bad; return nil }
	})
	d, err := b.Deploy(bg, core.DeployRequest{AppID: app.ID, Trigger: core.TriggerPush})
	b.must(err)
	if got := b.wait(d.ID); got.Status != core.DeployFailed || b.trial(app.ID).Version != second.ID || b.router.target(app.ID) != b.good {
		t.Fatalf("broken: %s, trial %+v", got.Status, b.trial(app.ID))
	}
	addr := page(t, 200)
	b.drv.with(func() { b.drv.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = addr; return nil } })
	d, err = b.Deploy(bg, core.DeployRequest{AppID: app.ID, Trigger: core.TriggerPush})
	b.must(err)
	third := b.wait(d.ID)
	now := b.trial(app.ID)
	if third.Status != core.DeployTrial || b.status(second.ID) != core.DeployCanceled || b.status(first.ID) != core.DeployLive {
		t.Fatalf("versions: %s, %s, %s", b.status(first.ID), b.status(second.ID), third.Status)
	}
	if now.Target != addr || now.Version != third.ID || now.Key != before.Key || now.Percent != 5 || len(now.From) != 1 {
		t.Fatalf("trial %+v, before %+v", now, before)
	}
	b.until("the one before to go", func() bool { return slices.Equal(b.drv.ids(), []string{first.InstanceID, third.InstanceID}) })

	// Going back is a decision for everybody and ends it.
	fourth := b.wait(b.deploy(app.ID).ID)
	if fourth.Status != core.DeployTrial {
		t.Fatalf("published by hand during a trial: %s", fourth.Status)
	}
	_, err = b.OpenTrial(bg, app.ID)
	b.must(err)
	last, _ := b.try(app.ID)
	d, err = b.Rollback(bg, app.ID, first.ID, "user_1")
	b.must(err)
	back := b.wait(d.ID)
	if back.Status != core.DeployLive || b.status(last.ID) != core.DeployCanceled || b.trial(app.ID) != nil {
		t.Fatalf("back: %s, trial %s", back.Status, b.status(last.ID))
	}
	b.until("all others to go", func() bool { return slices.Equal(b.drv.ids(), []string{back.InstanceID}) })
}

func TestTrialStopsAndStartsWithItsApp(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, nil)
	first := b.live(app.ID)
	second, addr := b.try(app.ID)
	running := func() (out []string) {
		all, _ := b.drv.List(bg)
		for _, i := range all {
			if i.Running {
				out = append(out, i.ID)
			}
		}
		slices.Sort(out)
		return out
	}
	b.must(b.Stop(bg, app.ID))
	if len(running()) != 0 {
		t.Fatalf("%v still runs right after the stop", running())
	}
	b.reconcile(bg)
	if got := b.trial(app.ID); len(running()) != 0 || b.router.target(app.ID) != "" || got == nil || got.Target != "" {
		t.Fatalf("stopped: %v runs, trial %+v", running(), got)
	}
	if _, err := b.OpenTrial(bg, app.ID); !errors.Is(err, errTrialStopped) {
		t.Fatalf("opened while stopped: %v", err)
	}
	b.drv.with(func() { b.drv.inst[second.InstanceID].Running = true }) // the engine started it by itself
	b.reconcile(bg)
	if len(running()) != 0 {
		t.Fatalf("%v runs in a stopped app", running())
	}
	both := []string{first.InstanceID, second.InstanceID}
	b.must(b.Start(bg, app.ID))
	if !slices.Equal(running(), both) || b.trial(app.ID).Target != addr || b.router.target(app.ID) != b.good {
		t.Fatalf("started: %v runs, trial %+v", running(), b.trial(app.ID))
	}
	b.drv.with(func() { b.drv.calls = nil })
	b.must(b.Restart(bg, app.ID))
	if h := b.drv.history(); !slices.Equal(running(), both) || b.trial(app.ID).Target != addr || strings.Count(h, "again") != 2 {
		t.Fatalf("restarted: %v runs, driver did %s", running(), h)
	}

	// After a start of the machine only what is saved tells about it.
	b.drv.with(func() { b.drv.inst[first.InstanceID].Running, b.drv.inst[second.InstanceID].Running = false, false })
	b.router = &fakeRouter{}
	next := b.open(b.st, b.o.DataDir)
	next.recover(bg)
	close(next.ready)
	b.Service = next
	b.reconcile(bg)
	if !slices.Equal(running(), both) || b.trial(app.ID).Target != addr {
		t.Fatalf("after a restart %v runs, trial %+v", running(), b.trial(app.ID))
	}
	// Its container was made anew by hand, at another port.
	moved := page(t, 200)
	b.drv.with(func() { b.drv.inst[second.InstanceID].Addr = moved })
	b.reconcile(bg)
	if d, _ := b.st.Deployment(bg, second.ID); b.trial(app.ID).Target != moved || d.InstanceAddr != moved {
		t.Fatalf("moved: route %q, saved %q", b.trial(app.ID).Target, d.InstanceAddr)
	}
}

func TestTrialThatKeepsStoppingIsTakenBack(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, nil)
	first := b.live(app.ID)
	second, _ := b.try(app.ID)
	b.must(b.ShareTrial(bg, app.ID, 50, nil))
	clock := time.Now()
	b.now = func() time.Time { return clock }
	before := len(b.notes.kinds())
	die := func() {
		b.drv.with(func() {
			if i := b.drv.inst[second.InstanceID]; i != nil {
				i.Running, i.ExitCode = false, 1
			}
		})
		clock = clock.Add(15 * time.Second)
		b.reconcile(bg)
	}
	die()
	if b.trial(app.ID).Target == "" || b.status(second.ID) != core.DeployTrial {
		t.Fatal("one crash is no reason to end it: it should run again")
	}
	die()
	die()
	if d, _ := b.st.Deployment(bg, second.ID); d.Status != core.DeployCanceled || d.Error.EN != textTrialCrash.EN || b.trial(app.ID) != nil {
		t.Fatalf("%s %q, trial %v", d.Status, d.Error.EN, b.trial(app.ID))
	}
	b.until("its instance to go", func() bool { return slices.Equal(b.drv.ids(), []string{first.InstanceID}) })
	if k := b.notes.kinds()[before:]; !slices.Equal(k, []string{core.EventDeployFailed}) {
		t.Fatalf("notifications %v", k)
	}
	if st, _ := b.state(app.ID); st != stateRunning || b.router.target(app.ID) != b.good {
		t.Fatalf("the live version is %s", st)
	}
}

func TestTrialNeverSharesStoredData(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, nil)
	b.live(app.ID)
	second, _ := b.try(app.ID)
	b.must(b.st.SetVolumes(bg, app.ID, []core.Volume{{Name: "data", Path: "/data"}}))

	if _, err := b.Deploy(bg, core.DeployRequest{AppID: app.ID, Trigger: core.TriggerPush}); !errors.Is(err, errTrialData) {
		t.Fatalf("a push: %v", err)
	}
	b.drv.with(func() { b.drv.inst[second.InstanceID].Running = false; b.drv.calls = nil })
	b.reconcile(bg)
	if d, _ := b.st.Deployment(bg, second.ID); d.Status != core.DeployCanceled || d.Error.EN != textTrialData.EN || strings.Contains(b.drv.history(), "again") {
		t.Fatalf("%s %q, driver did %s", d.Status, d.Error.EN, b.drv.history())
	}

	// Published by a person before anything else happened: it goes live alone.
	b.must(b.st.SetVolumes(bg, app.ID, nil))
	b.live(app.ID)
	third, _ := b.try(app.ID)
	b.must(b.st.SetVolumes(bg, app.ID, []core.Volume{{Name: "data", Path: "/data"}}))
	last := b.live(app.ID)
	if b.status(third.ID) != core.DeployCanceled || b.trial(app.ID) != nil {
		t.Fatalf("the trial is %s", b.status(third.ID))
	}
	b.until("one writer", func() bool { return slices.Equal(b.drv.ids(), []string{last.InstanceID}) })
}

func TestTrialIsNotForEveryApp(t *testing.T) {
	b := newBench(t)
	for name, c := range map[string]struct {
		change func(*core.App)
		vols   []core.Volume
		want   error
	}{
		"never live":  {nil, nil, errNotDeployed},
		"bot":         {func(a *core.App) { a.Web, a.Port = false, 0 }, nil, errTrialNoPages},
		"far away":    {func(a *core.App) { a.ServerID = "srv_far" }, nil, errTrialServer},
		"compose":     {func(a *core.App) { a.Driver = core.DriverCompose }, nil, errTrialCompose},
		"keeps data":  {nil, []core.Volume{{Name: "data", Path: "/data"}}, errTrialData},
		"was stopped": {nil, nil, errTrialStopped},
	} {
		t.Run(name, func(t *testing.T) {
			app := b.addApp(c.change, nil, c.vols)
			if name == "keeps data" || name == "was stopped" {
				b.live(app.ID)
			}
			if name == "was stopped" {
				b.must(b.Stop(bg, app.ID))
			}
			if _, err := b.Deploy(bg, core.DeployRequest{AppID: app.ID, Trial: true}); !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
		})
	}
}

// keeper is a driver that knows images which store data by themselves, as those of databases do.
type keeper struct{ *fakeDriver }

func (keeper) KeepsData(context.Context, string, []core.Volume) (bool, error) { return true, nil }
func (keeper) RemoveData(context.Context, string) error                       { return nil }

func TestTrialLooksIntoTheImage(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, nil)
	first := b.live(app.ID)
	b.o.Drivers = core.NewDrivers(map[string]core.Driver{core.DriverDocker: keeper{b.drv}})
	d, err := b.Deploy(bg, core.DeployRequest{AppID: app.ID, Trial: true})
	b.must(err)
	if got := b.wait(d.ID); got.Status != core.DeployFailed || got.Error.EN != errTrialData.Message.EN || b.trial(app.ID) != nil {
		t.Fatalf("%s: %s", got.Status, got.Error.EN)
	}
	if ids := b.drv.ids(); !slices.Equal(ids, []string{first.InstanceID}) || b.router.target(app.ID) != b.good || strings.Contains(b.drv.history(), "start i2") {
		t.Fatalf("instances %v, driver did %s", ids, b.drv.history())
	}
}

func TestTrialKeepsTheAppWhereItIs(t *testing.T) {
	b := newBench(t)
	b.o.Drivers = core.NewDrivers(map[string]core.Driver{core.DriverDocker: b.drv, core.Place(core.DriverDocker, "srv_far"): newFakeDriver(b.good)})
	app := b.addApp(nil, nil, nil)
	b.live(app.ID)
	b.try(app.ID)
	if _, err := b.Move(bg, app.ID, "srv_far", "user_1"); !errors.Is(err, errMoveTrial) {
		t.Fatalf("moved during a trial: %v", err)
	}
}

func TestTrialOverHTTP(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(nil, nil, nil)
	w.live(app.ID)
	path := "/apps/" + app.ID
	if v := w.ok("dev", "GET", path, ""); v["canTry"] != true || item(v, "item", "trial") != nil {
		t.Fatalf("before: %v", v)
	}
	if status, code, _ := w.call("viewer", "POST", path+"/deploy", `{"trial":true}`); status != 403 {
		t.Fatalf("a viewer started one: %d %s", status, code)
	}
	id := item(w.ok("dev", "POST", path+"/deploy", `{"trial":true}`), "deployment", "id").(string)
	w.wait(id)

	mine, theirs := w.ok("dev", "GET", path, ""), w.ok("viewer", "GET", path, "")
	if key, _ := item(mine, "item", "trial", "key").(string); len(key) < 20 || item(mine, "item", "trial", "version", "id") != id || item(mine, "item", "trial", "running") != true {
		t.Fatalf("trial %v", item(mine, "item", "trial"))
	}
	if item(theirs, "item", "trial", "key") != "" || item(theirs, "item", "trial", "percent") != 0.0 {
		t.Fatalf("a viewer sees %v", item(theirs, "item", "trial"))
	}
	for body, want := range map[string]string{
		`{"percent":101}`:             "bad_percent",
		`{"from":["my house"]}`:       "bad_address",
		`{"from":["203.0.113.0/40"]}`: "bad_address",
	} {
		if _, code, _ := w.call("dev", "PATCH", path+"/trial", body); code != want {
			t.Errorf("%s: %q, want %q", body, code, want)
		}
	}
	got := w.ok("dev", "PATCH", path+"/trial", `{"percent":25,"from":[" 203.0.113.9 ","198.51.100.77/24","2001:db8::1","::ffff:192.0.2.1",""]}`)
	if from := item(got, "trial", "from").([]any); !slices.Equal(from, []any{"203.0.113.9", "198.51.100.0/24", "2001:db8::1", "192.0.2.1"}) {
		t.Fatalf("addresses %v", from)
	}
	w.ok("dev", "PATCH", path+"/trial", `{"percent":50}`)
	if tr := w.trial(app.ID); tr.Percent != 50 || len(tr.From) != 4 {
		t.Fatalf("one setting changed another: %+v", tr)
	}
	// Both versions write; each has its own output.
	for query, version := range map[string]string{"": item(mine, "item", "current", "id").(string), "?version=trial": id} {
		w.drv.with(func() { w.drv.logs = "hello\n" })
		ctx, cancel := context.WithTimeout(bg, 10*time.Second)
		if got := <-w.sse(ctx, "viewer", path+"/logs"+query); got != `log {"line":"hello"}` {
			t.Errorf("%q: %s", query, got)
		}
		cancel()
		d, err := w.st.Deployment(bg, version)
		w.must(err)
		w.drv.with(func() {
			if w.drv.read != d.InstanceID {
				t.Errorf("%q reads %s, want %s", query, w.drv.read, d.InstanceID)
			}
		})
	}
	for _, call := range [][2]string{{"PATCH", "/trial"}, {"POST", "/trial/open"}, {"DELETE", "/trial"}} {
		if status, _, _ := w.call("viewer", call[0], path+call[1], `{}`); status != 403 {
			t.Errorf("a viewer may %s %s: %d", call[0], call[1], status)
		}
		if status, _, _ := w.call("nobody", call[0], path+call[1], `{}`); status != 404 {
			t.Errorf("nobody may %s %s: %d", call[0], call[1], status)
		}
	}
	if v := w.ok("dev", "POST", path+"/trial/open", ""); item(v, "deployment", "status") != core.DeployLive {
		t.Fatalf("opened: %v", v)
	}
	if status, code, _ := w.call("dev", "GET", path+"/logs?version=trial", ""); status != 409 || code != "no_trial" {
		t.Fatalf("output of a trial that is over: %d %s", status, code)
	}
	if status, code, _ := w.call("dev", "DELETE", path+"/trial", ""); status != 409 || code != "no_trial" {
		t.Fatalf("taken back after it was opened: %d %s", status, code)
	}
	var n int
	w.must(w.st.DB.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action IN ('app.trial.share','app.trial.open')`).Scan(&n))
	if n != 3 {
		t.Fatalf("%d entries in the log of actions", n)
	}
}
