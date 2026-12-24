package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store/storetest"
)

func TestNumbered(t *testing.T) {
	for q, want := range map[string]string{
		`SELECT 1`:                               `SELECT 1`,
		`a=? AND b=? OR c='?' AND d=?`:           `a=$1 AND b=$2 OR c='?' AND d=$3`,
		`WHERE ?1 = '' OR app_id = ?1 LIMIT ?2`:  `WHERE $1 = '' OR app_id = $1 LIMIT $2`,
		`name='it''s ?' AND b=? AND substr(x,1)`: `name='it''s ?' AND b=$1 AND substr(x,1)`,
	} {
		if got := numbered(q); got != want {
			t.Errorf("%s\n got %s\nwant %s", q, got, want)
		}
	}
}

func TestPostgresSchemaHasNothingOfSQLite(t *testing.T) {
	for i, m := range migrations {
		for _, word := range []string{"STRICT", "ROWID", "INTEGER", "BLOB", "REAL", "--", "AUTOINCREMENT"} {
			if regexp.MustCompile(`(^|\W)` + word + `(\W|$)`).MatchString(pgSchema(m)) {
				t.Errorf("migration %d still says %s", i+1, word)
			}
		}
	}
	first := pgSchema(schema)
	for _, name := range ordered {
		if !strings.Contains(first, "CREATE TABLE "+name+" (rowid BIGINT") {
			t.Errorf("the rows of %s have no order", name)
		}
	}
}

func openPg(t *testing.T) (st *Store, source string, box *secret.Box) {
	t.Helper()
	if !storetest.Postgres() {
		t.Skip("needs GOCKER_TEST_DB")
	}
	dir := t.TempDir()
	box, err := secret.Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	source = storetest.Source(t, filepath.Join(dir, "db"))
	if st, err = Open(source, box); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, source, box
}

func TestPostgresAloneAndKey(t *testing.T) {
	st, source, box := openPg(t)
	ctx := t.Context()
	release, err := st.Alone(ctx)
	if err != nil {
		t.Fatal(err)
	}
	other, err := Open(source, box) // a command beside the panel
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := other.Alone(ctx); !errors.Is(err, errPostgresTaken) {
		t.Fatalf("a second panel started: %v", err)
	}
	release()
	again, err := other.Alone(ctx)
	if err != nil {
		t.Fatalf("after the first panel stopped: %v", err)
	}
	again()

	wrong, err := secret.Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(source, wrong); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("a wrong key was accepted: %v", err)
	}
}

func TestPostgresTextAndNames(t *testing.T) {
	st, _, _ := openPg(t)
	ctx := t.Context()
	insert := func(id, name string) error {
		_, err := st.DB.ExecContext(ctx, `INSERT INTO roles (id, name, created_at) VALUES (?,?,1)`, id, name)
		return err
	}
	if err := insert("r1", "Ops\x00 \xff team"); err != nil {
		t.Fatalf("text that PostgreSQL does not take as it is: %v", err)
	}
	if err := insert("r2", "Editor"); err != nil {
		t.Fatal(err)
	}
	if err := insert("r3", "eDITOR"); !IsUnique(err) {
		t.Fatalf("the same name in other letters: %v", err)
	}
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO users (id, email, name, password_hash, role_id, created_at) VALUES ('u','a@b.c','A','x','nobody',1)`); !IsForeignKey(err) {
		t.Fatalf("a role that does not exist: %v", err)
	}
}

// Two people press the same button: whoever looks first must also change first.
func TestPostgresOneChangeAtATime(t *testing.T) {
	st, _, _ := openPg(t)
	ctx := t.Context()
	if err := st.CreateApp(ctx, core.App{ID: "app_1", Slug: "a", Name: "A", CreatedBy: "u"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			d := core.Deployment{ID: core.NewID("dep"), AppID: "app_1", Status: core.DeployQueued, Trigger: core.TriggerManual, CreatedAt: 1}
			if err := st.CreateDeployment(ctx, &d); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	var n, last int
	if err := st.DB.QueryRowContext(ctx, `SELECT COUNT(DISTINCT number), MAX(number) FROM deployments`).Scan(&n, &last); err != nil || n != 12 || last != 12 {
		t.Fatalf("%d numbers up to %d, %v", n, last, err)
	}
}

// A panel moves from the file to PostgreSQL and back, and nothing is lost on the way.
func TestMoveBetweenDatabases(t *testing.T) {
	pg, _, box := openPg(t)
	ctx := t.Context()
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first.db"), filepath.Join(dir, "second.db")
	lite, err := Open(first, box)
	if err != nil {
		t.Fatal(err)
	}
	a := core.App{ID: "app_1", Slug: "blog", Name: "Blog ş", Source: core.SourceImage, Driver: core.DriverDocker, Web: true, Copies: 1, CreatedBy: "u", CreatedAt: 1, UpdatedAt: 1, Desired: core.StateRunning}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(lite.CreateApp(ctx, a, []core.EnvVar{{Key: "TOKEN", Value: "hunter2", Secret: true}}, nil))
	must(lite.Tx(ctx, func(tx *sql.Tx) error {
		for _, q := range []string{
			`INSERT INTO users (id, email, name, password_hash, role_id, created_at) VALUES ('u','A@b.c','A','x','owner',1)`,
			`INSERT INTO passkeys (id, user_id, credential_id, public_key, host, name, created_at) VALUES ('p','u','c',x'00FF10','h','n',1)`,
			`INSERT INTO metrics (app_id, res, at, cpu, mem, load1) VALUES ('',60,1,12.5,7,0.25)`,
			`INSERT INTO alert_rules (id, metric, threshold, for_seconds, created_at) VALUES ('r','cpu',90.5,60,1)`,
			`INSERT INTO alert_events (id, rule_id, value, started_at) VALUES (41,'r',95.5,1)`,
		} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		for i := range 2*rowsAtOnce + 3 {
			if _, err := tx.Exec(`INSERT INTO backups (id, kind, file, status, created_at) VALUES (?, 'panel', 'f', 'done', ?)`, core.NewID("b"), 1000-i); err != nil {
				return err
			}
		}
		return nil
	}))
	order := func(s *Store) (all string) {
		must(s.DB.QueryRow(`SELECT COALESCE(MIN(id), '') FROM (SELECT id FROM backups ORDER BY rowid DESC LIMIT 1) newest`).Scan(&all))
		return all
	}
	newest := order(lite)
	must(lite.Close())

	if empty, err := pg.Empty(ctx); err != nil || !empty {
		t.Fatalf("a new database is not empty: %v", err)
	}
	must(pg.Fill(ctx, first))
	must(pg.Fill(ctx, first)) // a second time replaces, it does not add
	if empty, err := pg.Empty(ctx); err != nil || empty {
		t.Fatalf("still empty: %v", err)
	}
	var next int64
	must(pg.DB.QueryRowContext(ctx, `INSERT INTO alert_events (rule_id, value, started_at) VALUES ('r', 1, 2) RETURNING id`).Scan(&next))
	if next != 42 {
		t.Errorf("the next number is %d", next)
	}
	must(os.WriteFile(second, nil, 0o600))
	must(pg.Snapshot(ctx, second))
	if _, err := os.Stat(second + "-wal"); err == nil {
		t.Error("the copy is more than one file")
	}
	back, err := Open(second, box)
	must(err)
	defer back.Close()
	for name, s := range map[string]*Store{"postgres": pg, "file": back} {
		got, err := s.App(ctx, "app_1")
		if err != nil || got != a {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
		if env, err := s.Env(ctx, "app_1"); err != nil || len(env) != 1 || env[0].Value != "hunter2" {
			t.Errorf("%s: %v, %v", name, env, err)
		}
		var key []byte
		var cpu float64
		var copies int
		must(s.DB.QueryRow(`SELECT (SELECT public_key FROM passkeys), (SELECT cpu FROM metrics), (SELECT COUNT(*) FROM backups)`).Scan(&key, &cpu, &copies))
		if string(key) != "\x00\xff\x10" || cpu != 12.5 || copies != 2*rowsAtOnce+3 || order(s) != newest {
			t.Errorf("%s: key %x, cpu %v, %d backups, newest %s", name, key, cpu, copies, order(s))
		}
	}
	if size, err := pg.Size(ctx); err != nil || size == 0 {
		t.Errorf("size %d, %v", size, err)
	}
}

func TestPostgresAddressIsNotRepeated(t *testing.T) {
	_, err := openPostgres("postgres://me:hunter2@[bad/x", nil)
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("%v", err)
	}
	if IsPostgres("/var/lib/gocker/gocker.db") {
		t.Fatal("a file is no address")
	}
}
