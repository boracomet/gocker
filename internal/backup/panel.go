package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
)

// WriteBackup writes a backup of the panel to w. It is safe while the panel runs, also in another process.
func (s *Service) WriteBackup(ctx context.Context, w io.Writer) error {
	return s.panelTo(ctx, w, allCode)
}

// WriteState is WriteBackup without the code that people sent, for a copy that will only be used on this machine.
func (s *Service) WriteState(ctx context.Context, w io.Writer) error {
	return s.panelTo(ctx, w, noCode)
}

func (s *Service) panelTo(ctx context.Context, w io.Writer, room int64) error {
	root, err := s.openFolder()
	if err != nil {
		return err
	}
	defer root.Close()
	work, clean, err := s.workFolder(root, core.NewID("cli"))
	if err != nil {
		return err
	}
	defer clean()
	_, err = s.writePanel(ctx, w, filepath.Join(s.folder, work), room)
	return err
}

const (
	keyScope = "backup:key"
	keyWord  = "gocker"
)

// keyFile returns the content of secret.key, or nil when the database is not sealed with it. That is tried
// out, because an unused key file may lie next to a panel that was changed to a passphrase.
func (s *Service) keyFile(ctx context.Context) ([]byte, error) {
	raw, err := os.ReadFile(filepath.Join(s.o.DataDir, keyName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	box, err := secret.FromKeyFile(raw)
	if err != nil {
		return nil, nil // the panel runs, so its key comes from somewhere else
	}
	if err := s.st.CheckKey(ctx, box); errors.Is(err, store.ErrWrongKey) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return raw, nil
}

// writePanel returns what people have to know about the archive. room is for the code they sent, in bytes.
func (s *Service) writePanel(ctx context.Context, w io.Writer, work string, room int64) (note core.Text, err error) {
	size, err := s.st.Size(ctx)
	if err != nil {
		return note, err
	}
	if err := s.need(s.folder, 2*size); err != nil { // the snapshot and the archive
		return note, err
	}
	m := newManifest(kindPanel, s.now())
	m.KeyCheck = s.st.Box.Seal(keyScope, keyWord)
	var code *codeHeld
	for try := 1; ; try++ {
		if err := s.snapshot(ctx, filepath.Join(work, dbName)); err != nil {
			return note, fmt.Errorf("database snapshot: %w", err)
		}
		held, gone, err := s.holdCode(ctx, filepath.Join(work, dbName), room)
		if err == nil && gone && try == 1 { // newer code may just have taken its place
			held.Close()
			if err := os.Remove(filepath.Join(work, dbName)); err != nil {
				return note, err
			}
			continue
		}
		defer held.Close()
		if err != nil {
			return note, fmt.Errorf("sent code: %w", err)
		}
		code = held
		break
	}
	if err := s.need(s.folder, size+code.size); err != nil {
		return note, err
	}
	names := []string{dbName}

	key, err := s.keyFile(ctx)
	if err != nil {
		return note, err
	}
	m.Key, m.Note = keyFromEnv, textKeyMissing
	if key != nil {
		m.Key, m.Note = keyFromFile, textKeyInside
		if err := os.WriteFile(filepath.Join(work, keyName), key, 0o600); err != nil {
			return note, err
		}
		names = append(names, keyName)
	}
	// Without this small file the Docker driver would not recognise the volumes of its own apps after the
	// data folder was lost.
	engine, err := readSmall(filepath.Join(s.o.DataDir, engineName))
	if err == nil {
		if err := os.WriteFile(filepath.Join(work, engineName), engine, 0o600); err != nil {
			return note, err
		}
		names = append(names, engineName)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return note, err
	}

	for _, name := range names {
		f, err := describe(ctx, filepath.Join(work, name))
		if err != nil {
			return note, err
		}
		m.Files = append(m.Files, f)
	}
	for i, f := range code.files {
		v, err := measure(ctx, code.names[i], f)
		if err != nil {
			return note, err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return note, err
		}
		m.Files = append(m.Files, v)
	}
	if len(code.files) > 0 {
		m.Version = codeVersion
	}
	m.Left = code.left
	return panelNote(&m), pack(ctx, w, m, func(i int) (io.ReadCloser, error) {
		if i >= len(names) {
			return io.NopCloser(code.files[i-len(names)]), nil
		}
		return os.Open(filepath.Join(work, names[i]))
	}, nil)
}

// onlyToday removes what must not come back with a restore. Backups that are running: this one would be cleaned up as
// interrupted, together with its file. Every open door: a session, an invitation or a link for a new password that
// somebody took away since. And notes about jobs: following them would stop apps and put old data in the place of new.
const onlyToday = `DELETE FROM backups WHERE status='running'; DELETE FROM sessions; DELETE FROM password_resets;
	DELETE FROM invites WHERE accepted_at=0;
	DELETE FROM settings WHERE key GLOB 'backup.paused*' OR key GLOB 'backup.half*' OR key GLOB 'backup.room*'`

// snapshot copies the database as it is at one moment, while others keep writing to it.
func (s *Service) snapshot(ctx context.Context, name string) error {
	if err := createFile(name, func(io.Writer) error { return nil }); err != nil { // SQLite would let others read it
		return err
	}
	if err := s.st.Snapshot(ctx, name); err != nil {
		return err
	}
	db, err := openDB(name, "rw")
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, onlyToday)
	if err == nil {
		err = quickCheck(ctx, db)
	}
	return errors.Join(err, db.Close())
}

// openDB opens a database file that no panel uses.
func openDB(name, mode string) (*sql.DB, error) {
	q := url.Values{"mode": {mode}, "_pragma": {"journal_mode(DELETE)"}}
	return sql.Open("sqlite", "file:"+(&url.URL{Path: strings.ReplaceAll(name, "\\", "/")}).EscapedPath()+"?"+q.Encode())
}

func quickCheck(ctx context.Context, db *sql.DB) error {
	var answer string
	if err := db.QueryRowContext(ctx, `PRAGMA quick_check(1)`).Scan(&answer); err != nil {
		return err
	}
	if answer != "ok" {
		return errors.New("the database is damaged: " + answer)
	}
	return nil
}

// describe measures a file for the manifest.
func describe(ctx context.Context, name string) (manifestFile, error) {
	f, err := os.Open(name)
	if err != nil {
		return manifestFile{}, err
	}
	defer f.Close()
	return measure(ctx, filepath.Base(name), f)
}

func measure(ctx context.Context, name string, r io.Reader) (manifestFile, error) {
	h := sha256.New()
	n, err := io.Copy(h, ctxReader{ctx, r})
	return manifestFile{Name: name, Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, err
}

func readSmall(name string) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxSmallFile+1))
	if err == nil && len(raw) > maxSmallFile {
		err = fmt.Errorf("%s is too large", name)
	}
	return raw, err
}
