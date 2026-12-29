package backup

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

func TestMain(m *testing.M) {
	if dir := os.Getenv("GOCKER_TEST_LOCK"); dir != "" { // the other process of TestLock
		if _, err := Lock(dir); err != nil {
			os.Exit(3)
		}
		_, _ = os.Stdout.WriteString("locked\n")
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	_ = os.Unsetenv("GOCKER_SECRET")
	os.Exit(m.Run())
}

func TestLock(t *testing.T) {
	dir := t.TempDir()
	release, err := Lock(dir)
	must(t, err)
	if _, err := Lock(dir); !errors.Is(err, errRunning) {
		t.Fatalf("a second lock: %v", err)
	}
	release()
	release() // twice does no harm

	// A process that is killed cannot clean up. Its lock must be gone all the same.
	other := exec.Command(os.Args[0])
	other.Env = append(os.Environ(), "GOCKER_TEST_LOCK="+dir)
	out, err := other.StdoutPipe()
	must(t, err)
	must(t, other.Start())
	line, _ := bufio.NewReader(out).ReadString('\n')
	if strings.TrimSpace(line) != "locked" {
		t.Fatalf("the other process says %q", line)
	}
	if _, err := Lock(dir); !errors.Is(err, errRunning) {
		t.Errorf("while the other process lives: %v", err)
	}
	must(t, other.Process.Kill())
	_ = other.Wait()
	release, err = Lock(dir)
	for end := time.Now().Add(5 * time.Second); err != nil && time.Now().Before(end); release, err = Lock(dir) { // Windows may take a moment
		time.Sleep(20 * time.Millisecond)
	}
	must(t, err)
	release()
}

// panelBackup makes a backup of a panel with one app, one secret, one session and one running backup.
func panelBackup(t *testing.T, passphrase string) (dir string, archive []byte) {
	t.Helper()
	dir = t.TempDir()
	st := openStore(t, dir, passphrase)
	must(t, st.CreateApp(t.Context(), core.App{ID: "app_a", Slug: "a", Name: "Blog", Driver: core.DriverDocker, CreatedBy: "u"}, []core.EnvVar{{Key: "TOKEN", Value: "şifre", Secret: true}}, nil))
	_, err := st.DB.Exec(`INSERT INTO users (id, email, name, password_hash, role_id, created_at) VALUES ('u','a@b.c','A','x','owner',1);
		INSERT INTO sessions (id_hash, user_id, created_at, last_seen_at, expires_at, ip, user_agent) VALUES ('s','u',1,1,9999999999999,'','');
		INSERT INTO backups (id, kind, file, status, created_at) VALUES ('bak_run','panel','x','running',1), ('bak_done','panel','y','done',1)`)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(dir, engineName), []byte(`{"panel":"pnl_old"}`), 0o600))
	var b bytes.Buffer
	must(t, New(Options{Store: st, DataDir: dir}).WriteBackup(t.Context(), &b))
	if left, _ := os.ReadDir(filepath.Join(dir, "backups")); len(left) != 0 {
		t.Errorf("temporary files were left behind: %v", left)
	}
	must(t, st.Close())
	return dir, b.Bytes()
}

func writeArchive(t *testing.T, raw []byte) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "panel.tar.gz")
	must(t, os.WriteFile(name, raw, 0o600))
	return name
}

func readFile(t *testing.T, parts ...string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(parts...))
	must(t, err)
	return string(raw)
}

func TestPanelRoundTrip(t *testing.T) {
	from, raw := panelBackup(t, "")
	m, err := peek(bytes.NewReader(raw), kindPanel)
	must(t, err)
	if m.Key != keyFromFile || m.Note.EN != textKeyInside.EN || m.Version != 1 || m.Time == "" || len(m.Files) != 3 {
		t.Fatalf("manifest: %+v", m)
	}
	archive := writeArchive(t, raw)

	dir := t.TempDir()
	st := openStore(t, dir, "") // another panel, whose files are replaced
	must(t, st.CreateApp(t.Context(), core.App{ID: "app_old", Slug: "old", Name: "Old", CreatedBy: "u"}, nil, nil))
	must(t, st.Close())
	oldKey := readFile(t, dir, keyName)
	for _, name := range []string{dbName + "-wal", dbName + "-shm"} { // as a crash leaves them
		must(t, os.WriteFile(filepath.Join(dir, name), []byte("old "+name), 0o600))
	}

	release, err := Lock(dir)
	must(t, err)
	if err := putBackPanel(t, archive, dir); !errors.Is(err, errRunning) {
		t.Fatalf("while the panel runs: %v", err)
	}
	release()
	must(t, putBackPanel(t, archive, dir))

	if readFile(t, dir, keyName) != readFile(t, from, keyName) || readFile(t, dir, keyName+keptSuffix) != oldKey {
		t.Error("the key was not replaced, or the old one not kept")
	}
	for _, name := range []string{dbName + "-wal", dbName + "-shm"} {
		if readFile(t, dir, name+keptSuffix) != "old "+name || exists(filepath.Join(dir, name)) {
			t.Errorf("%s would be mixed with the restored database", name)
		}
	}
	if readFile(t, dir, engineName) != `{"panel":"pnl_old"}` {
		t.Error("the name Docker knows the containers by was not restored into an empty place")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, restorePrefix+"*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}

	st = openStore(t, dir, "")
	env, err := st.Env(t.Context(), "app_a")
	if err != nil || len(env) != 1 || env[0].Value != "şifre" {
		t.Fatalf("the secrets cannot be read: %v, %v", env, err)
	}
	var sessions, running, done int
	must(t, st.DB.QueryRow(`SELECT (SELECT COUNT(*) FROM sessions), (SELECT COUNT(*) FROM backups WHERE status='running'), (SELECT COUNT(*) FROM backups WHERE status='done')`).Scan(&sessions, &running, &done))
	if sessions != 0 || running != 0 || done != 1 {
		t.Errorf("sessions %d, running %d, done %d", sessions, running, done)
	}
	must(t, st.Close())

	// A second restore keeps what the first one kept, and this machine's docker.json.
	must(t, os.WriteFile(filepath.Join(dir, engineName), []byte(`{"panel":"pnl_here"}`), 0o600))
	must(t, putBackPanel(t, archive, dir))
	if readFile(t, dir, keyName+keptSuffix) != oldKey || readFile(t, dir, engineName) != `{"panel":"pnl_here"}` {
		t.Error("the second restore lost something")
	}
	if kept, _ := filepath.Glob(filepath.Join(dir, dbName+"*"+keptSuffix)); len(kept) != 4 {
		t.Errorf("kept databases: %v", kept)
	}
	if runtime.GOOS != "windows" && !storetest.Postgres() {
		for _, name := range []string{dbName, keyName} {
			if st, err := os.Stat(filepath.Join(dir, name)); err != nil || st.Mode().Perm() != 0o600 {
				t.Errorf("%s: %v, %v", name, st.Mode(), err)
			}
		}
	}
}

func TestPanelKeyFromEnvironment(t *testing.T) {
	_, raw := panelBackup(t, "correct horse")
	m, err := peek(bytes.NewReader(raw), kindPanel)
	must(t, err)
	if m.Key != keyFromEnv || m.Note.EN != textKeyMissing.EN || slices.ContainsFunc(m.Files, func(f manifestFile) bool { return f.Name == keyName }) {
		t.Fatalf("manifest: %+v", m)
	}
	archive, dir := writeArchive(t, raw), t.TempDir()
	for _, wrong := range []string{"", "wrong"} {
		t.Setenv("GOCKER_SECRET", wrong)
		if err := putBackPanel(t, archive, dir); !errors.Is(err, errNeedsPassphrase) {
			t.Errorf("with %q: %v", wrong, err)
		}
	}
	t.Setenv("GOCKER_SECRET", "correct horse")
	must(t, putBackPanel(t, archive, dir))
	env, err := openStore(t, dir, "correct horse").Env(t.Context(), "app_a")
	if err != nil || len(env) != 1 || env[0].Value != "şifre" {
		t.Fatalf("%v, %v", env, err)
	}

	// The other way round: a backup with a key would be useless to a panel that is given a passphrase.
	_, raw = panelBackup(t, "")
	if err := putBackPanel(t, writeArchive(t, raw), t.TempDir()); !errors.Is(err, errUnwantedPassphrase) {
		t.Errorf("a passphrase that does not fit: %v", err)
	}
}

// A key file from the time before the panel was changed to a passphrase must not be passed off as the key.
func TestPanelUnusedKeyFile(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	st := openStore(t, dir, "correct horse")
	_, err := secret.Open(other, "")
	must(t, err)
	must(t, os.WriteFile(filepath.Join(dir, keyName), []byte(readFile(t, other, keyName)), 0o600))
	var b bytes.Buffer
	must(t, New(Options{Store: st, DataDir: dir}).WriteBackup(t.Context(), &b))
	if m, err := peek(&b, kindPanel); err != nil || m.Key != keyFromEnv {
		t.Fatalf("%+v, %v", m, err)
	}
}

type entry struct {
	h    tar.Header
	body []byte
}

// open and build take an archive apart and put it together again, however wrong it is then.
func open(t *testing.T, raw []byte) (m manifest, files []entry) {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	must(t, err)
	for tr := tar.NewReader(gz); ; {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		must(t, err)
		body, err := io.ReadAll(tr)
		must(t, err)
		files = append(files, entry{*h, body})
	}
	must(t, json.Unmarshal(files[0].body, &m))
	return m, files[1:]
}

func build(t *testing.T, m manifest, files []entry) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	raw, err := json.Marshal(m)
	must(t, err)
	for _, f := range append([]entry{{tar.Header{Typeflag: tar.TypeReg, Name: manifestName}, raw}}, files...) {
		f.h.Format, f.h.Size = tar.FormatUnknown, int64(len(f.body))
		must(t, tw.WriteHeader(&f.h))
		_, err := tw.Write(f.body)
		must(t, err)
	}
	must(t, errors.Join(tw.Close(), gz.Close()))
	return b.Bytes()
}

// seal makes the manifest fit the files again, so the next check is reached.
func seal(m *manifest, files []entry) {
	for i := range m.Files {
		sum := sha256.Sum256(files[i].body)
		m.Files[i].Size, m.Files[i].SHA256 = int64(len(files[i].body)), hex.EncodeToString(sum[:])
	}
}

func TestRestorePanelRefuses(t *testing.T) {
	_, good := panelBackup(t, "")
	type change func(m *manifest, files []entry) []entry
	for name, c := range map[string]struct {
		change change
		raw    func([]byte) []byte
		want   error
	}{
		"path that climbs out": {want: errDamaged, change: func(m *manifest, f []entry) []entry {
			m.Files[1].Name, f[1].h.Name = "../secret.key", "../secret.key"
			return f
		}},
		"file nobody asked for": {want: errDamaged, change: func(m *manifest, f []entry) []entry {
			m.Files[1].Name, f[1].h.Name = "gocker", "gocker"
			return f
		}},
		"link instead of a file": {want: errDamaged, change: func(m *manifest, f []entry) []entry {
			f[1].h.Typeflag, f[1].h.Linkname, f[1].body = tar.TypeSymlink, "/etc/passwd", nil
			m.Files[1].Size = 0
			return f
		}},
		"device": {want: errDamaged, change: func(m *manifest, f []entry) []entry {
			f[1].h.Typeflag, f[1].body = tar.TypeChar, nil
			m.Files[1].Size = 0
			return f
		}},
		"file missing": {want: errDamaged, change: func(_ *manifest, f []entry) []entry { return f[:2] }},
		"file too many": {want: errDamaged, change: func(_ *manifest, f []entry) []entry {
			return append(f, entry{tar.Header{Typeflag: tar.TypeReg, Name: "more"}, []byte("x")})
		}},
		"no key": {want: errDamaged, change: func(m *manifest, f []entry) []entry {
			m.Files = slices.Delete(m.Files, 1, 2)
			return slices.Delete(f, 1, 2)
		}},
		"another key": {want: errDamaged, change: func(m *manifest, f []entry) []entry {
			f[1].body = []byte("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
			seal(m, f)
			return f
		}},
		"key that was not checked": {want: errDamaged, change: func(m *manifest, f []entry) []entry { m.KeyCheck = ""; return f }},
		"changed content":          {want: errDamaged, change: func(_ *manifest, f []entry) []entry { f[0].body[5000] ^= 1; return f }},
		"changed size":             {want: errDamaged, change: func(m *manifest, f []entry) []entry { m.Files[0].Size++; return f }},
		"endless size":             {want: errNoSpace(0, 0), change: func(m *manifest, f []entry) []entry { m.Files[0].Size = 1 << 60; return f }},
		"app backup":               {want: errOtherKind, change: func(m *manifest, f []entry) []entry { m.Kind = kindApp; return f }},
		"newer format":             {want: errNewerFormat, change: func(m *manifest, f []entry) []entry { m.Version += 2; return f }},
		"not a database": {want: errNewerPanel, change: func(m *manifest, f []entry) []entry {
			f[0].body = []byte("hello")
			seal(m, f)
			return f
		}},
		"somebody else's database": {want: errNewerPanel, change: func(m *manifest, f []entry) []entry {
			f[0].body = database(t, `CREATE TABLE x (y)`)
			seal(m, f)
			return f
		}},
		"unexpected trigger": {want: errNewerPanel, change: func(m *manifest, f []entry) []entry {
			name := filepath.Join(t.TempDir(), dbName)
			must(t, os.WriteFile(name, f[0].body, 0o600))
			db, err := openDB(name, "rw")
			must(t, err)
			_, err = db.Exec(`CREATE TRIGGER extra AFTER DELETE ON sessions BEGIN SELECT 1; END`)
			must(t, errors.Join(err, db.Close()))
			f[0].body = []byte(readFile(t, name))
			seal(m, f)
			return f
		}},
		"database of a newer Gocker": {want: errNewerPanel, change: func(m *manifest, f []entry) []entry {
			f[0].body = database(t, `PRAGMA user_version = 100000`)
			seal(m, f)
			return f
		}},
		"cut off":        {want: errDamaged, raw: func(b []byte) []byte { return b[:len(b)-20] }},
		"something more": {want: errDamaged, raw: func(b []byte) []byte { return append(b, "more"...) }},
		"not an archive": {want: errDamaged, raw: func([]byte) []byte { return []byte("hello") }},
		"empty":          {want: errDamaged, raw: func([]byte) []byte { return nil }},
	} {
		t.Run(name, func(t *testing.T) {
			raw := slices.Clone(good)
			if c.change != nil {
				m, files := open(t, raw)
				files = c.change(&m, files)
				raw = build(t, m, files)
			}
			if c.raw != nil {
				raw = c.raw(raw)
			}
			dir := t.TempDir()
			for _, name := range []string{dbName, keyName} {
				must(t, os.WriteFile(filepath.Join(dir, name), []byte("mine"), 0o600))
			}
			if err := putBackPanel(t, writeArchive(t, raw), dir); !errors.Is(err, c.want) {
				t.Errorf("got %v, want %v", err, c.want)
			}
			entries, err := os.ReadDir(dir)
			must(t, err)
			if len(entries) != 3 || readFile(t, dir, dbName) != "mine" || readFile(t, dir, keyName) != "mine" { // and the lock
				t.Errorf("the data folder was changed: %v", entries)
			}
		})
	}
}

func database(t *testing.T, stmt string) []byte {
	t.Helper()
	name := filepath.Join(t.TempDir(), "x.db")
	db, err := sql.Open("sqlite", name)
	must(t, err)
	_, err = db.Exec(stmt)
	must(t, errors.Join(err, db.Close()))
	return []byte(readFile(t, name))
}

func TestPanelValidationGrowth(t *testing.T) {
	schema, err := os.ReadFile("../store/schema.sql")
	must(t, err)
	// Version 1 needs new pages for the tables and indexes of later versions.
	raw := database(t, string(schema)+`
		PRAGMA user_version = 1;
		INSERT INTO backups (id, kind, file, status, created_at)
		VALUES ('old-run','panel','running.tar.gz','running',1), ('old-done','panel','done.tar.gz','done',1);
	`)
	_, panel := panelBackup(t, "")
	m, files := open(t, panel)
	files[0].body = raw
	seal(&m, files)
	archive := build(t, m, files)
	for _, room := range []bool{false, true} {
		dir := t.TempDir()
		name := filepath.Join(dir, dbName)
		s := New(Options{DataDir: dir})
		first := true
		s.free = func(string) (uint64, error) {
			if first || room {
				first = false
				return reserve + (8 << 20), nil
			}
			return reserve, nil
		}
		_, err := s.openPanel(t.Context(), bytes.NewReader(archive), dir)
		if room {
			must(t, err)
			db, err := openDB(name, "ro")
			must(t, err)
			defer db.Close()
			var version int
			must(t, db.QueryRow("PRAGMA user_version").Scan(&version))
			if version != store.Steps() {
				t.Fatalf("schema version = %d, want %d", version, store.Steps())
			}
			var kept string
			must(t, db.QueryRow("SELECT group_concat(id) FROM backups").Scan(&kept))
			if kept != "old-done" {
				t.Fatalf("backups left after cleanup: %q", kept)
			}
		} else {
			if !errors.Is(err, errStagedDBSpace) {
				t.Fatalf("with no growth budget got %v, want a disk space error", err)
			}
			info, err := os.Stat(name)
			must(t, err)
			if info.Size() > int64(len(raw)) {
				t.Fatalf("the staged database grew from %d to %d bytes", len(raw), info.Size())
			}
		}
	}
}

func TestSwapTakesEverythingBack(t *testing.T) {
	from, dir := t.TempDir(), t.TempDir()
	for _, name := range []string{dbName, dbName + "-wal", keyName} {
		must(t, os.WriteFile(filepath.Join(dir, name), []byte("mine "+name), 0o600))
	}
	must(t, os.WriteFile(filepath.Join(from, dbName), []byte("new"), 0o600))
	m := &manifest{Files: []manifestFile{{Name: dbName}, {Name: keyName}}} // the key is not there
	if err := swap(m, from, dir, true, nil); err == nil {
		t.Fatal("a missing file must be an error")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 3 {
		t.Errorf("files: %v", entries)
	}
	for _, name := range []string{dbName, dbName + "-wal", keyName} {
		if readFile(t, dir, name) != "mine "+name {
			t.Errorf("%s was not put back", name)
		}
	}
}

// The snapshot must be complete while others write.
func TestSnapshotWhileWriting(t *testing.T) {
	dir := t.TempDir()
	st := openStore(t, dir, "")
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				// Both rows or none: that is what "consistent" means.
				_ = st.Tx(t.Context(), func(tx *sql.Tx) error {
					_, err := tx.Exec(`INSERT INTO settings VALUES (?, '1')`, "a"+core.NewID("x"))
					if err == nil {
						_, err = tx.Exec(`INSERT INTO settings VALUES (?, '1')`, "b"+core.NewID("x"))
					}
					return err
				})
			}
		}
	}()
	s := New(Options{Store: st, DataDir: dir})
	for range 5 {
		var b bytes.Buffer
		must(t, s.WriteBackup(t.Context(), &b))
		to := t.TempDir()
		must(t, putBackPanel(t, writeArchive(t, b.Bytes()), to))
		copied, err := store.Open(storetest.Source(t, filepath.Join(to, dbName)), nil)
		must(t, err)
		var a, bb int
		must(t, copied.DB.QueryRow(`SELECT COUNT(*) FILTER (WHERE key LIKE 'a%'), COUNT(*) FILTER (WHERE key LIKE 'b%') FROM settings`).Scan(&a, &bb))
		must(t, copied.Close())
		if a != bb {
			t.Fatalf("half a change was copied: %d and %d", a, bb)
		}
	}
	close(stop)
	<-done
}

func putBackPanel(t *testing.T, archive, dir string) error {
	_, err := PutPanelBack(archive, dir, storetest.Source(t, filepath.Join(dir, dbName)))
	return err
}

// Gocker can end at any moment of a restore. Then the next start has the panel from before it, never an empty one.
func TestRestoreCutOff(t *testing.T) {
	for moved := range 5 {
		dir := t.TempDir()
		names := []string{dbName, dbName + "-wal", keyName}
		for _, name := range names {
			must(t, os.WriteFile(filepath.Join(dir, name), []byte("mine "+name), 0o600))
		}
		must(t, swapNote{Suffix: keptSuffix, Old: names, New: []string{engineName}}.write(dir))
		for _, name := range names[:min(moved, 3)] {
			must(t, os.Rename(filepath.Join(dir, name), filepath.Join(dir, name+keptSuffix)))
		}
		if moved > 3 {
			for _, name := range []string{dbName, engineName} {
				must(t, os.WriteFile(filepath.Join(dir, name), []byte("new"), 0o600))
			}
		}
		must(t, FinishSwap(dir))
		must(t, FinishSwap(dir))
		if entries, _ := os.ReadDir(dir); len(entries) != 3 {
			t.Errorf("after %d steps: %v", moved, entries)
		}
		for _, name := range names {
			if readFile(t, dir, name) != "mine "+name {
				t.Errorf("after %d steps %s is another one", moved, name)
			}
		}
	}
}

func TestSwapLeavesNoNote(t *testing.T) {
	from, dir := t.TempDir(), t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, dbName), []byte("mine"), 0o600))
	must(t, os.WriteFile(filepath.Join(from, dbName), []byte("new"), 0o600))
	must(t, swap(&manifest{Files: []manifestFile{{Name: dbName}}}, from, dir, true, nil))
	must(t, FinishSwap(dir))
	if entries, _ := os.ReadDir(dir); readFile(t, dir, dbName) != "new" || len(entries) != 2 {
		t.Errorf("%v", entries)
	}
}
