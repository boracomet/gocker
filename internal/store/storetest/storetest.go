// Package storetest lets the tests of every module run against PostgreSQL too. Without GOCKER_TEST_DB they use files,
// as most panels do.
package storetest

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
)

var (
	mu   sync.Mutex
	made = map[string]bool{}
)

// Postgres reports whether this run uses PostgreSQL.
func Postgres() bool { return os.Getenv("GOCKER_TEST_DB") != "" }

// FileOnly skips a test that looks into the file, or that breaks SQLite on purpose with a trigger.
func FileOnly(t testing.TB) {
	t.Helper()
	if Postgres() {
		t.Skip("only for the file")
	}
}

// Source is what a test gives to store.Open instead of a file name. The same file means the same database until the
// end of the test that asked first.
func Source(t testing.TB, file string) string {
	t.Helper()
	server := os.Getenv("GOCKER_TEST_DB")
	if server == "" {
		return file
	}
	abs, err := filepath.Abs(file)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(abs))
	name := "t_" + hex.EncodeToString(sum[:12])
	u, err := url.Parse(server)
	if err != nil {
		t.Fatal("GOCKER_TEST_DB is not an address")
	}
	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()

	mu.Lock()
	defer mu.Unlock()
	if made[name] {
		return u.String()
	}
	run := func(query string) error {
		db, err := sql.Open("pgx", server)
		if err != nil {
			return err
		}
		defer db.Close()
		_, err = db.ExecContext(context.Background(), query)
		return err
	}
	if err := run(`CREATE SCHEMA ` + name); err != nil {
		t.Fatal(err)
	}
	made[name] = true
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		delete(made, name)
		if err := run(`DROP SCHEMA ` + name + ` CASCADE`); err != nil {
			t.Error(err)
		}
	})
	return u.String()
}
