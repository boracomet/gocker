package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store/storetest"
)

func open(t *testing.T) *Store {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "with space & 100%")
	if err := mkdir(dir); err != nil {
		t.Fatal(err)
	}
	box, err := secret.Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(storetest.Source(t, filepath.Join(dir, "gocker.db")), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestAppRoundTrip(t *testing.T) {
	s, ctx := open(t), context.Background()
	a := core.App{ID: "app_1", Slug: "blog", Name: "Blog", Source: core.SourceImage, Driver: core.DriverDocker, Image: "nginx", Port: 80, Copies: 1, Web: true, Desired: core.StateRunning, CreatedBy: "user_1", CreatedAt: 1, UpdatedAt: 1}
	if err := s.CreateApp(ctx, a, []core.EnvVar{{Key: "TOKEN", Value: "hunter2", Secret: true}}, []core.Volume{{Name: "data", Path: "/data"}}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.App(ctx, "app_1"); err != nil || got != a {
		t.Fatalf("got %+v, %v", got, err)
	}
	env, err := s.Env(ctx, "app_1")
	if err != nil || len(env) != 1 || env[0].Value != "hunter2" {
		t.Fatalf("env %v, %v", env, err)
	}
	var raw string
	if err := s.DB.QueryRow(`SELECT value_enc FROM app_env`).Scan(&raw); err != nil || strings.Contains(raw, "hunter2") {
		t.Fatalf("variable stored in plain text: %q, %v", raw, err)
	}
	a.ID = "app_2"
	if err := s.CreateApp(ctx, a, nil, nil); !IsUnique(err) {
		t.Fatalf("a second app took the same slug: %v", err)
	}
	for want := 1; want <= 2; want++ {
		d := core.Deployment{ID: core.NewID("dep"), AppID: "app_1", Status: core.DeployQueued, Trigger: core.TriggerManual, CreatedAt: int64(want)}
		if err := s.CreateDeployment(ctx, &d); err != nil || d.Number != want {
			t.Fatalf("number %d, want %d, %v", d.Number, want, err)
		}
	}
	if err := s.DeleteApp(ctx, "app_1"); err != nil {
		t.Fatal(err)
	}
	if ds, err := s.Deployments(ctx, "", 10); err != nil || len(ds) != 0 {
		t.Fatalf("deployments survived their app: %v, %v", ds, err)
	}
	if _, err := s.App(ctx, "app_1"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestSecretSettingAndReopen(t *testing.T) {
	dir := t.TempDir()
	box, _ := secret.Open(dir, "")
	s, err := Open(filepath.Join(dir, "g.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.SetSecretSetting(ctx, "mail.password", "p"); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	box2, err := secret.Open(dir, "") // same key file
	if err != nil {
		t.Fatal(err)
	}
	if s, err = Open(filepath.Join(dir, "g.db"), box2); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if v, err := s.SecretSetting(ctx, "mail.password"); err != nil || v != "p" {
		t.Fatalf("got %q, %v", v, err)
	}
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM roles WHERE builtin=1`).Scan(&n); err != nil || n != 4 {
		t.Fatalf("%d built-in roles, %v", n, err)
	}
}

func mkdir(d string) error { return os.MkdirAll(d, 0o700) }
