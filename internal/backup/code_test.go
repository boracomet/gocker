package backup

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store"
)

// send gives an app code as somebody sends it.
func send(t *testing.T, st *store.Store, dir, app, code string) {
	t.Helper()
	must(t, st.CreateApp(t.Context(), core.App{ID: "app_" + app, Slug: app, Name: "Name of " + app, Source: core.SourceUpload, Driver: core.DriverDocker, CreatedBy: "u"}, nil, nil))
	_, err := st.DB.Exec(`INSERT INTO uploads (id, app_id, name, size, files, created_by, created_at) VALUES (?, ?, 'site', ?, 1, 'u', 1)`, "code_"+app, "app_"+app, len(code))
	must(t, err)
	must(t, os.MkdirAll(filepath.Join(dir, "uploads"), 0o700))
	must(t, os.WriteFile(filepath.Join(dir, "uploads", "code_"+app+".tar.gz"), []byte(code), 0o600))
}

func TestPanelTakesSentCode(t *testing.T) {
	from := t.TempDir()
	st := openStore(t, from, "")
	send(t, st, from, "small", "code")
	send(t, st, from, "other", "more code")
	send(t, st, from, "large", strings.Repeat("large", 100))
	send(t, st, from, "gone", "x")
	must(t, os.Remove(filepath.Join(from, "uploads", "code_gone.tar.gz")))
	must(t, os.WriteFile(filepath.Join(from, "uploads", "code_nobody.tar.gz"), []byte("no app has it"), 0o600))
	s := New(Options{Store: st, DataDir: from})

	pack := func(room int64) ([]byte, *manifest) {
		t.Helper()
		var b bytes.Buffer
		must(t, s.panelTo(t.Context(), &b, room))
		m, err := peek(bytes.NewReader(b.Bytes()), kindPanel)
		must(t, err)
		must(t, Readable(bytes.NewReader(b.Bytes())))
		if left, _ := os.ReadDir(filepath.Join(from, "backups")); len(left) != 0 {
			t.Errorf("temporary files were left behind: %v", left)
		}
		return b.Bytes(), m
	}
	has := func(m *manifest, id string) bool {
		return slices.ContainsFunc(m.Files, func(f manifestFile) bool { return f.Name == "uploads/code_"+id+".tar.gz" })
	}

	if _, m := pack(noCode); m.Version != formatVersion || len(m.Files) != 2 || len(m.Left) != 0 || !panelNote(m).IsZero() {
		t.Errorf("without code: %+v", m)
	}
	if _, m := pack(allCode); !has(m, "small") || !has(m, "other") || !has(m, "large") || !slices.Equal(m.Left, []string{"Name of gone"}) {
		t.Errorf("with all of it: %+v", m)
	}
	raw, m := pack(100)
	if m.Version != codeVersion || !has(m, "small") || !has(m, "other") || has(m, "large") || has(m, "nobody") {
		t.Fatalf("with a limit: %+v", m)
	}
	if note := panelNote(m); !strings.Contains(note.EN, "Name of gone") || !strings.Contains(note.EN, "Name of large") || strings.Contains(note.EN, "small") {
		t.Errorf("people read %q", note.EN)
	}
	must(t, st.Close())

	// The other machine holds one of them already, and one that was damaged.
	dir := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(dir, "uploads"), 0o700))
	must(t, os.WriteFile(filepath.Join(dir, "uploads", "code_small.tar.gz"), []byte("code"), 0o600))
	must(t, os.WriteFile(filepath.Join(dir, "uploads", "code_other.tar.gz"), []byte("half"), 0o600))
	must(t, putBackPanel(t, writeArchive(t, raw), dir))
	for name, want := range map[string]string{"code_small.tar.gz": "code", "code_other.tar.gz": "more code", "code_other.tar.gz" + keptSuffix: "half"} {
		if got := readFile(t, dir, "uploads", name); got != want {
			t.Errorf("%s holds %q", name, got)
		}
	}
	if files, _ := os.ReadDir(filepath.Join(dir, "uploads")); len(files) != 3 {
		t.Errorf("files: %v", files)
	}

	// Only a program that knows about code may take it for a file of the panel.
	old, files := open(t, raw)
	old.Version = formatVersion
	if err := putBackPanel(t, writeArchive(t, build(t, old, files)), t.TempDir()); !errors.Is(err, errDamaged) {
		t.Errorf("code in the first format: %v", err)
	}
	old, files = open(t, raw)
	last := len(old.Files) - 1
	old.Files[last].Name, files[last].h.Name = "uploads/../../x.tar.gz", "uploads/../../x.tar.gz"
	if err := putBackPanel(t, writeArchive(t, build(t, old, files)), t.TempDir()); !errors.Is(err, errDamaged) {
		t.Errorf("a path that climbs out: %v", err)
	}
}

// When a step fails, the code that was there is there again.
func TestSwapTakesCodeBack(t *testing.T) {
	from, dir := t.TempDir(), t.TempDir()
	for _, d := range []string{from, dir} {
		must(t, os.MkdirAll(filepath.Join(d, "uploads"), 0o700))
	}
	must(t, os.WriteFile(filepath.Join(dir, dbName), []byte("mine"), 0o600))
	must(t, os.WriteFile(filepath.Join(dir, "uploads", "code_a.tar.gz"), []byte("mine"), 0o600))
	must(t, os.WriteFile(filepath.Join(from, dbName), []byte("new"), 0o600))
	must(t, os.WriteFile(filepath.Join(from, "uploads", "code_a.tar.gz"), []byte("new"), 0o600))
	m := &manifest{Files: []manifestFile{{Name: dbName}, {Name: "uploads/code_a.tar.gz"}, {Name: "uploads/code_b.tar.gz"}}} // the last is not there
	if err := swap(m, from, dir, true, nil); err == nil {
		t.Fatal("a missing file must be an error")
	}
	if readFile(t, dir, dbName) != "mine" || readFile(t, dir, "uploads", "code_a.tar.gz") != "mine" || exists(filepath.Join(dir, "uploads", "code_a.tar.gz"+keptSuffix)) {
		t.Error("something was not put back")
	}
}

// The daily backup says which code it does not hold, and can still be tried.
func TestPanelBackupNamesMissingCode(t *testing.T) {
	w := newWorld(t)
	send(t, w.st, w.dir, "site", "code")
	send(t, w.st, w.dir, "gone", "x")
	must(t, os.Remove(filepath.Join(w.dir, "uploads", "code_gone.tar.gz")))
	v := w.make(`{"kind":"panel"}`)
	if v.Status != statusDone || !strings.Contains(v.Error, "Name of gone") || strings.Contains(v.Error, "Name of site") {
		t.Fatalf("%+v", v)
	}
	r, err := w.s.record(t.Context(), v.ID)
	must(t, err)
	r.Note = core.Text{}
	if _, err := w.s.read(t.Context(), &r); err != nil || !strings.Contains(r.Note.EN, "Name of gone") {
		t.Errorf("read again: %q, %v", r.Note.EN, err)
	}
	f, err := w.s.openBackup(r)
	must(t, err)
	defer f.Close()
	if text, err := w.s.provePanel(t.Context(), f, r); err != nil || text.IsZero() {
		t.Errorf("tried: %v, %v", text, err)
	}
}
