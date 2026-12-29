package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
)

const keptSuffix = ".before-restore"

var rename = os.Rename

// PutPanelBack puts a panel backup into a data folder. It refuses while a panel works with that folder.
// Everything is unpacked beside the old files and checked before any of them is touched; the old ones are
// kept as *.before-restore. The archive is not trusted: it may come from anywhere. note is what the person
// has to know although it worked, usually nothing. source is what store.Open gets: with PostgreSQL its content is
// replaced, and kept as a file like the others.
func PutPanelBack(archivePath, dataDir, source string) (note core.Text, err error) {
	release, err := Lock(dataDir)
	if err != nil {
		return note, err
	}
	defer release()
	return PutPanelBackLocked(archivePath, dataDir, source)
}

// PutPanelBackLocked is PutPanelBack for somebody who holds the lock of the folder.
func PutPanelBackLocked(archivePath, dataDir, source string) (note core.Text, err error) {
	if st, err := os.Stat(archivePath); err != nil {
		return note, err
	} else if !st.Mode().IsRegular() {
		return note, errNotAFile
	}
	f, err := os.Open(archivePath)
	if err != nil {
		return note, err
	}
	defer f.Close()
	if err := FinishSwap(dataDir); err != nil {
		return note, err
	}
	if err := sweep(dataDir, restorePrefix, nil); err != nil {
		return note, err
	}
	tmp, err := os.MkdirTemp(dataDir, restorePrefix)
	if err != nil {
		return note, err
	}
	defer os.RemoveAll(tmp)

	ctx := context.Background()
	s := New(Options{DataDir: dataDir})
	m, err := s.openPanel(ctx, f, tmp)
	if err != nil {
		return note, err
	}
	var fill func() error
	if store.IsPostgres(source) {
		db, err := store.Open(source, nil)
		if err != nil {
			return note, err
		}
		defer db.Close()
		alone, err := db.Alone(ctx)
		if err != nil {
			return note, err
		}
		defer alone()
		if err := s.need(dataDir, 2*m.size()); err != nil {
			return note, err
		}
		if err := createFile(filepath.Join(tmp, replacedName), func(io.Writer) error { return nil }); err != nil {
			return note, err
		}
		if err := db.Snapshot(ctx, filepath.Join(tmp, replacedName)); err != nil {
			return note, err
		}
		fill = func() error { return db.Fill(ctx, filepath.Join(tmp, dbName)) }
	}
	keepEngine, note, err := s.whoseEngine(ctx, tmp, dataDir)
	if err != nil {
		return core.Text{}, err
	}
	if err := swap(m, tmp, dataDir, keepEngine, fill); err != nil {
		return core.Text{}, errNotReplaced.With(err)
	}
	if err := os.Remove(filepath.Join(dataDir, restName)); err != nil && !errors.Is(err, fs.ErrNotExist) { // this one shall run here
		return note, err
	}
	return note, nil
}

// openPanel unpacks a panel backup into the folder tmp and checks everything that can be known before a file is replaced.
func (s *Service) openPanel(ctx context.Context, f io.Reader, tmp string) (*manifest, error) {
	m, err := unpack(ctx, f, kindPanel,
		func(m *manifest) error {
			if err := s.need(tmp, m.size()); err != nil {
				return err
			}
			return os.MkdirAll(filepath.Join(tmp, "uploads"), 0o700)
		},
		// The name is one of three that check allows, or that of sent code.
		func(v manifestFile, in io.Reader) error {
			return createFile(filepath.Join(tmp, filepath.FromSlash(v.Name)), func(w io.Writer) error {
				_, err := io.Copy(w, in)
				return err
			})
		})
	if err != nil {
		return nil, err
	}
	if err := checkKey(m, tmp, os.Getenv("GOCKER_SECRET")); err != nil {
		return nil, err
	}
	if err := s.checkDatabase(ctx, filepath.Join(tmp, dbName)); err != nil {
		var e *sqlite.Error
		if errors.As(err, &e) && e.Code()&0xff == sqlite3.SQLITE_FULL {
			return nil, errStagedDBSpace.With(err)
		}
		return nil, errNewerPanel.With(err)
	}
	return m, nil
}

// replacedName is a copy of the database that is being replaced.
const replacedName = "replaced.db"

// whoseEngine decides whether docker.json of this machine stays. The Docker driver finds the containers and volumes
// of a panel with it. A panel that was only just installed has its own, but no apps: keeping that one would hide the
// data of every app that comes back, which may well still be on this machine.
func (s *Service) whoseEngine(ctx context.Context, tmp, dataDir string) (stay bool, note core.Text, err error) {
	here, err := readSmall(filepath.Join(dataDir, engineName))
	if errors.Is(err, fs.ErrNotExist) {
		return false, note, nil
	}
	if err != nil {
		return false, note, err
	}
	there, err := readSmall(filepath.Join(tmp, engineName))
	if errors.Is(err, fs.ErrNotExist) || err == nil && bytes.Equal(here, there) {
		return true, note, nil
	}
	if err != nil {
		return false, note, err
	}
	mine, err := s.dockerAppsHere(ctx, tmp, dataDir)
	if err != nil {
		slog.Warn("backup: the old database cannot be read, so its docker.json stays", "err", err)
		mine = true
	}
	if !mine {
		return false, note, nil
	}
	theirs, err := hasDockerApps(ctx, filepath.Join(tmp, dbName))
	if theirs {
		note = textTwoEngines
	}
	return true, note, err
}

// dockerAppsHere looks into a copy of the database that will be replaced: opening it would already change it.
func (s *Service) dockerAppsHere(ctx context.Context, tmp, dataDir string) (bool, error) {
	const old = replacedName
	if exists(filepath.Join(tmp, old)) { // from PostgreSQL
		return hasDockerApps(ctx, filepath.Join(tmp, old))
	}
	for _, end := range []string{"", "-wal"} {
		from, err := os.Open(filepath.Join(dataDir, dbName+end))
		if errors.Is(err, fs.ErrNotExist) {
			if end == "" {
				return false, nil
			}
			continue
		}
		if err != nil {
			return false, err
		}
		err = createFile(filepath.Join(tmp, old+end), func(w io.Writer) error {
			st, err := from.Stat()
			if err == nil {
				err = s.need(dataDir, uint64(st.Size()))
			}
			if err == nil {
				_, err = io.Copy(w, from)
			}
			return err
		})
		if err = errors.Join(err, from.Close()); err != nil {
			return false, err
		}
	}
	return hasDockerApps(ctx, filepath.Join(tmp, old))
}

func hasDockerApps(ctx context.Context, name string) (has bool, err error) {
	db, err := openDB(name, "rw")
	if err != nil {
		return false, err
	}
	var tables int
	if err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE name='apps'`).Scan(&tables); err == nil && tables > 0 {
		err = db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM apps WHERE driver IN ('docker','compose'))`).Scan(&has)
	}
	return has, errors.Join(err, db.Close())
}

// checkKey makes sure that the panel will be able to read its secrets after the restore. passphrase is
// what the panel would use instead of a key file.
func checkKey(m *manifest, dir, passphrase string) error {
	refuse := errUnwantedPassphrase
	if m.Key == keyFromEnv {
		if passphrase == "" {
			return errNeedsPassphrase
		}
		refuse = errNeedsPassphrase
	}
	box, err := secret.Open(dir, passphrase)
	if err == nil {
		var word string
		if word, err = box.Open(keyScope, m.KeyCheck); err == nil && word != keyWord {
			err = errors.New("the key was not checked")
		}
	}
	if err != nil && passphrase == "" {
		return errDamaged.With(fmt.Errorf("encryption key: %w", err))
	}
	if err != nil {
		return refuse.With(err)
	}
	return nil
}

// checkDatabase finds out whether this Gocker can work with the database, and brings it up to date.
func (s *Service) checkDatabase(ctx context.Context, name string) error {
	db, err := openDB(name, "ro")
	if err != nil {
		return err
	}
	version, err := store.CheckBackupSchema(ctx, db)
	if err == nil {
		err = quickCheck(ctx, db)
	}
	if err = errors.Join(err, db.Close()); err != nil {
		return err
	}

	info, err := os.Stat(name)
	if err != nil {
		return err
	}
	// Measure after unpacking: only the space above the reserve can be used for growth.
	// Keep an extra block of headroom for filesystem allocation rounding.
	size := uint64(info.Size())
	budget := size
	const allocation = 64 << 10
	if free, err := s.free(filepath.Dir(name)); err != nil {
		logIf("free space unknown", err, "folder", filepath.Dir(name))
	} else if free > reserve+allocation {
		budget += min(free-reserve-allocation, ^uint64(0)-size)
	}
	if err := updateStagedDatabase(ctx, name, version, size, budget); err != nil {
		return err
	}
	f, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func updateStagedDatabase(ctx context.Context, name string, version int, size, budget uint64) (err error) {
	db, err := openDB(name, "rw")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()

	// This copy is discarded on any failure. Keep journals and temporary files off
	// disk so the main database's page limit bounds validation's filesystem growth.
	var journal string
	if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode = OFF").Scan(&journal); err != nil {
		return err
	}
	if journal != "off" {
		return errors.New("cannot disable journaling for the staged database")
	}
	var temp int
	if _, err := conn.ExecContext(ctx, "PRAGMA temp_store = MEMORY"); err != nil {
		return err
	}
	if err := conn.QueryRowContext(ctx, "PRAGMA temp_store").Scan(&temp); err != nil {
		return err
	}
	if temp != 2 {
		return errors.New("cannot keep staged database temporary data in memory")
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = ON"); err != nil {
		return err
	}

	var pageSize, pages, limit uint64
	if err := conn.QueryRowContext(ctx, "PRAGMA page_size").Scan(&pageSize); err != nil {
		return err
	}
	if err := conn.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages); err != nil {
		return err
	}
	if pageSize == 0 || pages > size/pageSize {
		return errors.New("the staged database exceeds its file size")
	}
	maxPages := min(budget/pageSize, 0xfffffffe)
	if err := conn.QueryRowContext(ctx, fmt.Sprintf("PRAGMA max_page_count = %d", maxPages)).Scan(&limit); err != nil {
		return err
	}
	if limit > maxPages || limit < pages {
		return errors.New("cannot limit staged database growth")
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // a failed transaction is never used again
	if err := store.MigrateBackup(ctx, tx, version); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, onlyToday); err != nil { // older backups left more of it in place
		return err
	}
	return tx.Commit()
}

// swap moves the old files aside and the new ones in. When one step fails all are taken back. fill is not nil when the
// database is no file here: it puts the new content in place, as the last step.
func swap(m *manifest, from, dataDir string, keepEngine bool, fill func() error) (err error) {
	old := []string{dbName, dbName + "-wal", dbName + "-shm", keyName}
	if !keepEngine {
		old = append(old, engineName)
	}
	stays := map[string]bool{} // code that need not be put back
	for _, f := range m.Files {
		if !codeFile.MatchString(f.Name) {
			continue
		}
		if err := os.MkdirAll(filepath.Join(dataDir, "uploads"), 0o700); err != nil {
			return err
		}
		if stays[f.Name] = codeStays(context.Background(), dataDir, f); !stays[f.Name] {
			old = append(old, f.Name)
		}
	}
	suffix := keptSuffix
	for _, name := range old {
		if exists(filepath.Join(dataDir, name+keptSuffix)) { // kept by an earlier restore, and maybe still needed
			suffix = "." + time.Now().Format("20060102-150405.000") + keptSuffix
			break
		}
	}
	if fill == nil { // PostgreSQL has its own way: there the content changes in one step, and only then
		note := swapNote{Suffix: suffix}
		for _, name := range old {
			if exists(filepath.Join(dataDir, filepath.FromSlash(name))) {
				note.Old = append(note.Old, name)
			}
		}
		for _, f := range m.Files {
			if !stays[f.Name] && !exists(filepath.Join(dataDir, filepath.FromSlash(f.Name))) {
				note.New = append(note.New, f.Name)
			}
		}
		if err := note.write(dataDir); err != nil {
			return err
		}
	}
	var undo []func() error
	defer func() {
		var back error
		for i := len(undo) - 1; err != nil && i >= 0; i-- {
			back = errors.Join(back, undo[i]())
		}
		if err = errors.Join(err, back); back == nil && fill == nil {
			err = errors.Join(err, os.Remove(filepath.Join(dataDir, swapName)))
		}
	}()
	move := func(from, to string) error {
		if err := rename(from, to); err != nil {
			return err
		}
		undo = append(undo, func() error { return os.Rename(to, from) })
		return nil
	}
	// The database and the key are replaced in one step each. Without that a power cut in between would leave neither, and
	// the next start would make an empty panel.
	brought := map[string]bool{}
	for _, f := range m.Files {
		brought[f.Name] = f.Name == dbName && fill == nil || f.Name == keyName
	}
	for _, name := range old {
		path := filepath.Join(dataDir, filepath.FromSlash(name))
		if brought[name] && os.Link(path, path+suffix) == nil {
			undo = append(undo, func() error {
				if exists(path) { // it was not replaced yet
					return os.Remove(path + suffix)
				}
				return os.Rename(path+suffix, path)
			})
			continue
		}
		if err := move(path, path+suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if fill != nil {
		if err := move(filepath.Join(from, replacedName), filepath.Join(dataDir, dbName+suffix)); err != nil {
			return err
		}
	}
	for _, f := range m.Files {
		name := filepath.FromSlash(f.Name)
		if f.Name == engineName && keepEngine || f.Name == dbName && fill != nil || stays[f.Name] {
			continue
		}
		if err := move(filepath.Join(from, name), filepath.Join(dataDir, name)); err != nil {
			return err
		}
	}
	if len(stays) > 0 {
		if err := syncDir(filepath.Join(dataDir, "uploads")); err != nil {
			return err
		}
	}
	if err := syncDir(dataDir); err != nil || fill == nil {
		return err
	}
	return fill()
}

const swapName = "restore.swap"

// swapNote lies in the data folder while a restore changes files there, because Gocker may end in the middle.
type swapNote struct {
	Suffix string   `json:"suffix"`
	Old    []string `json:"old"` // files that were there and get the suffix
	New    []string `json:"new"` // files that were not there before
}

func (n swapNote) write(dataDir string) error {
	raw, err := json.Marshal(n)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dataDir, swapName+".tmp")
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := createFile(tmp, func(w io.Writer) error { _, err := w.Write(raw); return err }); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dataDir, swapName)); err != nil {
		return err
	}
	return syncDir(dataDir)
}

// FinishSwap puts the earlier files back when a restore was cut off while it changed them. Without that the panel
// would find no database and begin as an empty one. The caller holds the lock of the folder.
func FinishSwap(dataDir string) error {
	raw, err := os.ReadFile(filepath.Join(dataDir, swapName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var n swapNote
	if err == nil {
		err = json.Unmarshal(raw, &n)
	}
	if err != nil {
		return err
	}
	for _, name := range n.New {
		if !filepath.IsLocal(filepath.FromSlash(name)) {
			return errors.New("the note about an interrupted restore is damaged")
		}
		if err := os.Remove(filepath.Join(dataDir, filepath.FromSlash(name))); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	for _, name := range n.Old {
		path := filepath.Join(dataDir, filepath.FromSlash(name))
		if !filepath.IsLocal(filepath.FromSlash(name)) {
			return errors.New("the note about an interrupted restore is damaged")
		}
		if err := os.Rename(path+n.Suffix, path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := errors.Join(syncDir(dataDir), os.Remove(filepath.Join(dataDir, swapName))); err != nil {
		return err
	}
	slog.Warn("a restore of the panel was cut off, so everything is as it was before it; please start it again")
	return nil
}

func exists(name string) bool {
	_, err := os.Lstat(name)
	return !errors.Is(err, fs.ErrNotExist)
}

// Readable reads a backup of the panel to its end and reports what is wrong with it.
func Readable(r io.Reader) error {
	_, err := unpack(context.Background(), r, kindPanel, nil, func(_ manifestFile, in io.Reader) error {
		_, err := io.Copy(io.Discard, in)
		return err
	})
	return err
}
