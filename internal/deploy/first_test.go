package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

const migrate = "npx prisma migrate deploy"

func withMigration(a *core.App) { a.BeforeCmd = migrate }

func TestCommandBeforeAVersion(t *testing.T) {
	b := newBench(t)
	b.everyOneElsewhere()
	app := b.addApp(withMigration, []core.EnvVar{{Key: "DATABASE_URL", Value: "postgres://shop:hunter2222@db/shop", Secret: true}}, nil)
	b.copies(app.ID, 2)
	var got core.InstanceSpec
	b.drv.with(func() {
		b.drv.first = func(_ context.Context, s core.InstanceSpec, _ string, out io.Writer) (int, error) {
			got = s
			fmt.Fprintln(out, "applied to postgres://shop:hunter2222@db/shop")
			return 0, nil
		}
	})
	one := b.live(app.ID)
	if h := b.drv.history(); h != "pull, first "+migrate+", start i1, start i2" { // once, however many copies there are
		t.Fatalf("driver did: %s", h)
	}
	if got.Artifact != "nginx:1@pinned" || got.DeploymentID != one.ID || len(got.Env) != 2 {
		t.Errorf("the command got %+v", got)
	}
	log, err := os.ReadFile(b.logPath(one.ID))
	b.must(err)
	if s := string(log); !strings.Contains(s, migrate) || !strings.Contains(s, "applied to") || strings.Contains(s, "hunter2222") {
		t.Errorf("log: %s", s)
	}

	// It fails: nothing new is started, and what is online is not touched.
	at := b.router.target(app.ID)
	for code, want := range map[int]string{1: "error 1", 127: "was not found inside it"} {
		b.drv.with(func() {
			b.drv.calls = nil
			b.drv.first = func(context.Context, core.InstanceSpec, string, io.Writer) (int, error) { return code, nil }
		})
		d := b.wait(b.deploy(app.ID).ID)
		if d.Status != core.DeployFailed || !strings.Contains(d.Error.EN, want) {
			t.Errorf("exit code %d: %s %q", code, d.Status, d.Error.EN)
		}
		if h := b.drv.history(); h != "pull, first "+migrate || b.router.target(app.ID) != at {
			t.Errorf("exit code %d: driver did: %s", code, h)
		}
	}
	b.drv.with(func() {
		b.drv.first = func(context.Context, core.InstanceSpec, string, io.Writer) (int, error) {
			return 0, errors.New("no such socket /run/secret")
		}
	})
	if d := b.wait(b.deploy(app.ID).ID); d.Status != core.DeployFailed || strings.Contains(d.Error.EN, "socket") {
		t.Errorf("%s %q", d.Status, d.Error.EN)
	}
}

// Two programs must not write to the same data, so the old version has to be gone while the command runs.
func TestCommandBeforeAVersionThatKeepsData(t *testing.T) {
	b := newBench(t)
	app := b.addApp(withMigration, nil, []core.Volume{{Name: "data", Path: "/data"}})
	b.live(app.ID)
	b.live(app.ID)
	if h := b.drv.history(); h != "pull, first "+migrate+", start i1, pull, stop i1, first "+migrate+", start i2, remove i1" {
		t.Fatalf("driver did: %s", h)
	}
	b.drv.with(func() {
		b.drv.calls = nil
		b.drv.first = func(context.Context, core.InstanceSpec, string, io.Writer) (int, error) { return 3, nil }
	})
	if d := b.wait(b.deploy(app.ID).ID); d.Status != core.DeployFailed || !strings.Contains(d.Error.EN, "error 3") {
		t.Fatalf("%s %q", d.Status, d.Error.EN)
	}
	if h := b.drv.history(); !strings.HasPrefix(h, "pull, stop i2, first "+migrate+", again i2") || b.router.target(app.ID) == "" {
		t.Fatalf("the old version did not come back; driver did: %s", h)
	}
}

func TestCommandBeforeAVersionStops(t *testing.T) {
	b := newBench(t)
	app := b.addApp(withMigration, nil, nil)
	b.live(app.ID)
	begun := make(chan struct{}, 1)
	b.drv.with(func() {
		b.drv.calls = nil
		b.drv.first = func(ctx context.Context, _ core.InstanceSpec, _ string, _ io.Writer) (int, error) {
			begun <- struct{}{}
			return 0, hang(ctx)
		}
	})
	d := b.deploy(app.ID)
	<-begun
	b.must(b.Cancel(bg, *d))
	if d := b.wait(d.ID); d.Status != core.DeployCanceled {
		t.Errorf("canceled: %s %q", d.Status, d.Error.EN)
	}
	b.tm.before = 1
	if d := b.wait(b.deploy(app.ID).ID); d.Status != core.DeployFailed || !strings.Contains(d.Error.EN, "took longer") {
		t.Errorf("too long: %s %q", d.Status, d.Error.EN)
	}
	if h := b.drv.history(); strings.Contains(h, "start") {
		t.Errorf("driver did: %s", h)
	}
}

// What an older version would do to the database again is nobody's wish.
func TestNoCommandBeforeGoingBack(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	one := b.live(app.ID)
	b.live(app.ID)
	cmd := migrate
	_, needsDeploy, err := b.saveApp(bg, &core.Principal{UserID: "user_1", RoleID: core.RoleOwner}, app.ID, patchBody{BeforeCmd: &cmd})
	b.must(err)
	if needsDeploy {
		t.Error("the command is for the next version, so nothing has to be published now")
	}
	b.drv.with(func() { b.drv.calls = nil })
	d, err := b.Rollback(bg, app.ID, one.ID, "user_1")
	b.must(err)
	if d := b.wait(d.ID); d.Status != core.DeployLive || strings.Contains(b.drv.history(), "first") {
		t.Errorf("%s; driver did: %s", d.Status, b.drv.history())
	}
	bad := "a\nb"
	if _, _, err := b.saveApp(bg, &core.Principal{UserID: "user_1", RoleID: core.RoleOwner}, app.ID, patchBody{BeforeCmd: &bad}); err == nil {
		t.Error("two lines were accepted")
	}
}
