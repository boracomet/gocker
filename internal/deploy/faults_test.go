package deploy

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store/storetest"
)

var stored = []core.Volume{{Name: "data", Path: "/data"}}

// half puts an instance there that an interrupted deployment left running.
func (b *bench) half(app core.App) {
	b.drv.with(func() {
		b.drv.inst["half"] = &core.Instance{ID: "half", AppID: app.ID, DeploymentID: "dep_old", Running: true}
		b.drv.calls = nil
	})
}

// holdBuilds makes every build wait until the returned function is called.
func (b *bench) holdBuilds() (release func()) {
	hold := make(chan struct{})
	b.drv.with(func() {
		b.drv.build = func(ctx context.Context, r core.BuildRequest, _ io.Writer) (string, error) {
			select {
			case <-hold:
				return "img-" + r.DeploymentID, nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
	})
	return func() { close(hold) }
}

func (b *bench) building(id string) {
	b.t.Helper()
	b.until("the build", func() bool {
		d, err := b.st.Deployment(bg, id)
		return err == nil && d.Status == core.DeployBuilding && strings.Contains(b.drv.history(), "build")
	})
}

func TestAnEarlierCopyEndsBeforeAnythingStarts(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, stored)
	b.half(app)
	b.live(app.ID)
	if h := b.drv.history(); h != "pull, stop half, remove half, start i1" {
		t.Fatalf("first deployment: %s", h)
	}
	b.half(app)
	b.live(app.ID)
	if h := b.drv.history(); h != "pull, stop half, remove half, stop i1, start i2, remove i1" {
		t.Fatalf("second deployment: %s", h)
	}
	b.half(app)
	b.must(b.Restart(bg, app.ID))
	if h := b.drv.history(); h != "stop i2, stop half, remove half, again i2" {
		t.Fatalf("restart: %s", h)
	}
}

func TestNoSecondWriterWhenTheFirstCannotBeEnded(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, stored)
	b.live(app.ID)
	b.drv.with(func() {
		b.drv.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = b.bad; return nil }
		b.drv.trouble = func(_ context.Context, op, id string) error {
			if id == "i2" && (op == "stop" || op == "remove") {
				return errors.New("device or resource busy")
			}
			return nil
		}
	})
	d := b.wait(b.deploy(app.ID).ID)
	if d.Status != core.DeployFailed || !strings.Contains(d.Error.EN, "we keep trying") || strings.Contains(d.Error.EN, "busy") || strings.Contains(b.drv.history(), "again") {
		t.Fatalf("%s %q, driver did: %s", d.Status, d.Error.EN, b.drv.history())
	}
	if err := b.Restart(bg, app.ID); !errors.Is(err, errNotAlone) {
		t.Fatalf("restart next to a broken copy: %v", err)
	}
	b.drv.with(func() { b.drv.trouble = nil })
	b.reconcile(bg)
	if h := b.drv.history(); !strings.HasSuffix(h, "stop i2, remove i2, again i1") || b.router.target(app.ID) != b.good {
		t.Fatalf("after the engine recovered: %s, traffic to %q", h, b.router.target(app.ID))
	}
}

func TestLiveVersionIsLookedAfterDuringABuild(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	old := b.live(app.ID)
	release := b.holdBuilds()
	b.drv.with(func() { b.drv.calls = nil })
	next := b.deploy(app.ID)
	b.building(next.ID)
	b.drv.with(func() { b.drv.inst[old.InstanceID].Running = false })
	b.reconcile(bg)
	b.until("the live version to be back", func() bool { return strings.Contains(b.drv.history(), "again "+old.InstanceID) })
	if err := b.Restart(bg, app.ID); !errors.Is(err, errBusy) {
		t.Fatalf("restart during a build: %v", err)
	}
	release()
	if d := b.wait(next.ID); d.Status != core.DeployLive {
		t.Fatalf("%s %q", d.Status, d.Error.EN)
	}
	b.holdBuilds()
	b.drv.with(func() { b.drv.calls = nil })
	b.building(b.deploy(app.ID).ID)
	b.must(b.Delete(bg, app, false)) // cancels the build and waits for its end
	if ids := b.drv.ids(); len(ids) != 0 {
		t.Fatalf("left behind: %v", ids)
	}
}

func TestPushNeverStartsAStoppedApp(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	b.live(app.ID)
	push := core.DeployRequest{AppID: app.ID, Trigger: core.TriggerPush}

	// The app takes long to end, and code is pushed meanwhile.
	stopping, go_ := make(chan struct{}), make(chan struct{})
	b.drv.with(func() {
		b.drv.trouble = func(_ context.Context, op, _ string) error {
			if op == "stop" {
				close(stopping)
				<-go_
			}
			return nil
		}
	})
	stopped := make(chan error, 1)
	go func() { stopped <- b.Stop(bg, app.ID) }()
	<-stopping
	if _, err := b.Deploy(bg, push); !errors.Is(err, errStopped) {
		t.Errorf("push while the app is being stopped: %v", err)
	}
	close(go_)
	b.must(<-stopped)
	b.drv.with(func() { b.drv.trouble = nil })
	b.must(b.Start(bg, app.ID))

	// The push came first and is still being built.
	release := b.holdBuilds()
	b.drv.with(func() { b.drv.calls = nil })
	d, err := b.Deploy(bg, push)
	b.must(err)
	b.building(d.ID)
	b.must(b.st.SetAppDesired(bg, app.ID, core.StateStopped))
	release()
	if got := b.wait(d.ID); got.Status != core.DeployCanceled || strings.Contains(b.drv.history(), "start") {
		t.Fatalf("%s, driver did: %s", got.Status, b.drv.history())
	}
	b.live(app.ID) // a person may still start it by deploying

	b.drv.with(func() {
		b.drv.trouble = func(_ context.Context, op, _ string) error { return map[string]error{"stop": errDown}[op] }
	})
	if err := b.Stop(bg, app.ID); err == nil {
		t.Fatal("a failed stop was reported as done")
	}
	if a, _ := b.st.App(bg, app.ID); a.Desired != core.StateRunning {
		t.Fatalf("after a failed stop the app is meant to be %s", a.Desired)
	}
}

func TestEngineThatNeverAnswers(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	for range keepArtifacts {
		b.live(app.ID)
	}
	b.tm.ask = 20 * time.Millisecond
	stuck := make(chan struct{}, 100)
	b.drv.with(func() {
		b.drv.trouble = func(ctx context.Context, op, _ string) error {
			if op == "drop" || op == "list" {
				stuck <- struct{}{}
				return hang(ctx)
			}
			return nil
		}
	})
	// Nobody tells whether the instance runs, but it answers: that is enough.
	d := b.deploy(app.ID)
	b.until("the new version", func() bool { got, _ := b.st.Deployment(bg, d.ID); return got.Status == core.DeployLive })
	<-stuck
	// Removing the oldest version hangs. The app is free all the same, and people know.
	b.until("the lane", func() bool { return !b.isBusy(b.lane(app.ID)) && len(b.notes.kinds()) == keepArtifacts+1 })
	b.must(b.Restart(bg, app.ID))
}

func TestFinalStatusIsSavedWhenTheDatabaseIsBack(t *testing.T) {
	storetest.FileOnly(t)
	b := newBench(t)
	app := b.addApp(nil, nil, nil)
	b.drv.with(func() { b.drv.behave = func(core.InstanceSpec, *core.Instance) error { return errDown } })
	_, err := b.st.DB.Exec(`CREATE TRIGGER disk_full BEFORE UPDATE ON deployments WHEN NEW.status='failed' BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	b.must(err)
	d := b.deploy(app.ID)
	b.until("the end", func() bool { return b.told(*d) })
	_, err = b.st.DB.Exec(`DROP TRIGGER disk_full`)
	b.must(err)
	b.reconcile(bg)
	if got, _ := b.st.Deployment(bg, d.ID); got.Status != core.DeployFailed || got.Error.TR == "" || got.FinishedAt == 0 {
		t.Fatalf("after the disk had room again: %+v", got)
	}
}

func TestWaitingDeploymentSurvivesARestart(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	b.holdBuilds()
	running := b.deploy(app.ID)
	b.building(running.ID)
	waiting := b.deploy(app.ID)
	b.shutdown()
	b.wg.Wait()
	if d, _ := b.st.Deployment(bg, waiting.ID); d.Status != core.DeployQueued {
		t.Fatalf("waiting deployment is %s after the end", d.Status)
	}
	older := core.Deployment{ID: core.NewID("dep"), AppID: b.addApp(nil, nil, nil).ID, Status: core.DeployQueued, CreatedAt: core.Now()}
	b.must(b.st.CreateDeployment(bg, &older))
	newer := older
	newer.ID = core.NewID("dep")
	b.must(b.st.CreateDeployment(bg, &newer))

	b.drv.with(func() { b.drv.build = nil })
	b.Service = b.open(b.st, b.o.DataDir)
	b.recover(bg)
	close(b.ready)
	if d := b.wait(waiting.ID); d.Status != core.DeployLive || d.Number != waiting.Number {
		t.Fatalf("waiting deployment: %+v", d)
	}
	for id, want := range map[string]string{running.ID: core.DeployFailed, older.ID: core.DeploySuperseded, newer.ID: core.DeployLive} {
		if d := b.wait(id); d.Status != want {
			t.Errorf("%s is %s, want %s", id, d.Status, want)
		}
	}
}

func TestOneSlowRepairDoesNotStopTheWatch(t *testing.T) {
	b := newBench(t)
	one, two := b.addApp(nil, nil, nil), b.addApp(nil, nil, nil)
	b.live(one.ID)
	b.live(two.ID)
	first := make(chan string, 1)
	b.drv.with(func() {
		b.drv.calls = nil
		for _, i := range b.drv.inst {
			i.Running = false
		}
		b.drv.trouble = func(ctx context.Context, op, id string) error {
			if op == "again" {
				select {
				case first <- id: // whichever comes first never answers
					return hang(ctx)
				default:
				}
			}
			return nil
		}
	})
	go b.Service.reconcile(b.base)
	b.until("the other app", func() bool { return strings.Contains(b.drv.history(), "again") })
	b.until("its traffic", func() bool { return b.router.target(one.ID) == b.good || b.router.target(two.ID) == b.good })
}

func TestAppsWithDataGetTimeToEnd(t *testing.T) {
	b := newBench(t)
	b.tm.grace, b.tm.dataGrace = time.Millisecond, 7*time.Millisecond
	given := func(id string) (d time.Duration) {
		b.drv.with(func() { d = b.drv.graces[id] })
		return d
	}
	web, db := b.live(b.addApp(nil, nil, nil).ID), b.live(b.addApp(nil, nil, stored).ID)
	for d, want := range map[*core.Deployment]time.Duration{&web: b.tm.grace, &db: b.tm.dataGrace} {
		b.must(b.Restart(bg, d.AppID))
		if got := given(d.InstanceID); got != want {
			t.Errorf("restart gave %s, want %s", got, want)
		}
		app, _ := b.st.App(bg, d.AppID)
		b.drv.with(func() { clear(b.drv.graces) })
		b.must(b.Delete(bg, app, false))
		if got := given(d.InstanceID); got != want {
			t.Errorf("delete gave %s, want %s", got, want)
		}
	}
	app := b.addApp(nil, nil, stored)
	b.half(app)
	b.reconcile(bg)
	if got := given("half"); got != b.tm.dataGrace || slices.Contains(b.drv.ids(), "half") {
		t.Errorf("a leftover got %s", got)
	}
}
