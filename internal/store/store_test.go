package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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

// Rights that were given before roles could be for projects stay as they were.
func TestGrantsSurviveTheUpdate(t *testing.T) {
	for old := 3; old < len(migrations); old++ { // 3 is what 0.2 left behind; panels built from the code in between have more
		t.Run(strconv.Itoa(old), func(t *testing.T) { grantsSurvive(t, old) })
	}
}

func grantsSurvive(t *testing.T, old int) {
	dir := t.TempDir()
	box, _ := secret.Open(dir, "")
	file := filepath.Join(dir, "g.db")
	db, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range append(slices.Clone(migrations[:old]), fmt.Sprintf(`PRAGMA user_version = %d`, old),
		`INSERT INTO roles (id, name, caps, created_at) VALUES ('role_1','Team','[]',1)`,
		`INSERT INTO role_grants (role_id, kind, target_id, level) VALUES ('role_1','app','*',1), ('role_1','repo','repo_1',3)`) {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	s, err := Open(file, box)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var got string
	if err := s.DB.QueryRow(`SELECT group_concat(kind || target_id || level, ' ') FROM role_grants WHERE role_id = 'role_1'`).Scan(&got); err != nil || got != "app*1 reporepo_13" {
		t.Errorf("%q %v", got, err)
	}
	if _, err := s.DB.Exec(`DELETE FROM roles WHERE id = 'role_1'`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM role_grants WHERE role_id = 'role_1'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d grants of a role that is gone, %v", n, err)
	}
}

// A device from before may not use the doors to other machines, and a door ends together with its app.
func TestDoors(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "d.db")
	db, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range append(slices.Clone(migrations[:len(migrations)-1]), fmt.Sprintf(`PRAGMA user_version = %d`, len(migrations)-1),
		`INSERT INTO tunnel_peers (id, name, public_key, preshared_enc, address, created_by, created_at) VALUES ('peer_1','phone','k','','10.0.0.2','u',1)`) {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	old, err := Open(file, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	var may int
	var knows string
	if err := old.DB.QueryRow(`SELECT servers, knows FROM tunnel_peers`).Scan(&may, &knows); err != nil || may != 0 || knows != "" {
		t.Errorf("a device from before: %d %q %v", may, knows, err)
	}

	s, ctx := open(t), t.Context()
	if err := s.CreateApp(ctx, core.App{ID: "app_1", Slug: "db", Name: "DB", Source: core.SourceImage, Driver: core.DriverDocker, Copies: 1, Desired: core.StateRunning, CreatedBy: "u", CreatedAt: 1, UpdatedAt: 1}, nil, nil); err != nil {
		t.Fatal(err)
	}
	add := func(id, kind string, port int, app any) error {
		_, err := s.DB.ExecContext(ctx, `INSERT INTO tunnel_doors (id, place, port, server_id, kind, app_id, name, created_by, created_at) VALUES (?,1,?,'',?,?,'x','u',1)`, id, port, kind, app)
		return err
	}
	if err := errors.Join(add("door_1", "app", 25432, "app_1"), add("door_2", "ssh", 20022, nil)); err != nil {
		t.Fatal(err)
	}
	if err := add("door_3", "port", 20022, nil); !IsUnique(err) {
		t.Errorf("two doors with one number: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO tunnel_own (server_id, endpoint, port) VALUES ('srv_1', 'a.example.com', 51820)`); err != nil {
		t.Error(err)
	}
	if err := s.DeleteApp(ctx, "app_1"); err != nil {
		t.Fatal(err)
	}
	var left string
	if err := s.DB.QueryRow(`SELECT id FROM tunnel_doors`).Scan(&left); err != nil || left != "door_2" {
		t.Errorf("left: %q %v", left, err)
	}
}
