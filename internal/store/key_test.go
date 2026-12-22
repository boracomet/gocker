package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/secret"
)

func box(t *testing.T, passphrase string) *secret.Box {
	t.Helper()
	b, err := secret.Open(t.TempDir(), passphrase)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestWrongKeyIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gocker.db")
	right, wrong := box(t, ""), box(t, "")
	s, err := Open(path, right)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CheckKey(t.Context(), right); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckKey(t.Context(), wrong); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("another key: %v", err)
	}
	_ = s.Close()

	_, err = Open(path, wrong)
	var e *core.Error
	if !errors.As(err, &e) || e.Code != ErrWrongKey.Code || !strings.Contains(e.Message.EN, "secret.key") || !strings.Contains(e.Message.TR, "GOCKER_SECRET") {
		t.Fatalf("got %v", err)
	}
	for _, b := range []*secret.Box{right, nil} { // nil: whoever reads no secrets needs no key
		s, err := Open(path, b)
		if err != nil {
			t.Fatal(err)
		}
		_ = s.Close()
	}
}

// Databases from before the check word: they get it only when the key is certainly the right one.
func TestCheckWordForOlderDatabases(t *testing.T) {
	right, wrong := box(t, "right"), box(t, "wrong")
	const app = `INSERT INTO apps (id, slug, name, source, driver, created_by, created_at, updated_at) VALUES ('a','a','A','image','docker','u',1,1);`
	for name, insert := range map[string]struct{ scope, sql string }{
		"nothing sealed": {"", `SELECT ?`},
		"variable":       {envScope("a", "KEY"), app + `INSERT INTO app_env (app_id, key, value_enc) VALUES ('a','KEY',?)`},
		"2fa":            {"users:u:totp_enc", `INSERT INTO users (id, email, name, password_hash, role_id, totp_enc, created_at) VALUES ('u','e','n','h','owner',?,1)`},
		"git account":    {"git_accounts:g:token", `INSERT INTO git_accounts (id, provider, name, token_enc, created_at) VALUES ('g','github','n',?,1)`},
		"webhook":        {"repos:r:webhook_secret", `INSERT INTO repos (id, provider, full_name, clone_url, default_branch, webhook_secret_enc, created_at) VALUES ('r','github','n','u','main',?,1)`},
		"channel":        {"channels:c:config_enc", `INSERT INTO channels (id, kind, name, config_enc, created_at) VALUES ('c','mail','n',?,1)`},
		"mail":           {"outbox:o:body_enc", `INSERT INTO outbox (id, to_addr, subject, body_enc, status, next_at, created_at) VALUES ('o','t','s',?,'queued',1,1)`},
		"device":         {"tunnel_peers:t:preshared_enc", `INSERT INTO tunnel_peers (id, name, public_key, preshared_enc, address, created_by, created_at) VALUES ('t','n','k',?,'10.0.0.2','u',1)`},
		"setting":        {"setting:tunnel.private_key", `INSERT INTO settings VALUES ('tunnel.private_key', json_quote(?))`},
		"mail password":  {"settings:mail.settings:passwordEnc", `INSERT INTO settings VALUES ('mail.settings', json_object('host','h','passwordEnc',?))`},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "gocker.db")
			s, err := Open(path, right)
			if err != nil {
				t.Fatal(err)
			}
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := s.DB.Exec(q, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`DELETE FROM settings`)
			exec(`INSERT INTO settings VALUES ('other', '1'), ('text', '"v2"'), ('object', '{"a":"b"}')`)
			exec(insert.sql, right.Seal(insert.scope, "x"))
			_ = s.Close()

			s, err = Open(path, wrong)
			if insert.scope == "" {
				if err != nil {
					t.Fatalf("nothing is sealed yet, so any key is fine: %v", err)
				}
				_ = s.Close()
				return
			}
			if !errors.Is(err, ErrWrongKey) {
				t.Fatalf("got %v", err)
			}
			for range 2 { // the first time writes the word, the second reads it
				if s, err = Open(path, right); err != nil {
					t.Fatal(err)
				}
				if err := s.CheckKey(t.Context(), wrong); !errors.Is(err, ErrWrongKey) {
					t.Fatalf("no word was written: %v", err)
				}
				_ = s.Close()
			}
		})
	}
}

// "gocker setup-token" may run while the panel starts for the first time or after an update.
func TestOpenTogether(t *testing.T) {
	b := box(t, "x")
	for range 20 {
		path := filepath.Join(t.TempDir(), "gocker.db")
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() {
				s, err := Open(path, b)
				if err != nil {
					t.Error(err)
					return
				}
				_ = s.Close()
			})
		}
		wg.Wait()
		if t.Failed() {
			return
		}
	}
}

func TestNewerDatabaseIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gocker.db")
	s, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error { _, err := tx.Exec(`PRAGMA user_version = 99`); return err }); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if _, err := Open(path, nil); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("got %v", err)
	}
}
