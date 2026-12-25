package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/backup"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"v0.3.0", "v0.2.0", true}, {"v0.2.0", "v0.3.0", false}, {"v0.3.0", "v0.3.0", false}, {"v0.10.0", "v0.9.9", true}, {"v1.0.0", "v0.99.99", true},
		{"v0.3.0", "v0.3.0-dev", true}, {"v0.3.0-dev", "v0.3.0", false}, {"v0.3.0-rc.2", "v0.3.0-rc.1", true},
		{"v0.3.0", "dev", false}, {"nightly", "v0.3.0", false}, {"v0.3", "v0.2.0", false}, {"v0.-3.0", "v0.0.1", false},
	} {
		if got := newer(c.a, c.b); got != c.want {
			t.Errorf("newer(%s, %s) = %t", c.a, c.b, got)
		}
	}
}

// github answers like the real one, for a private repository.
type github struct {
	*httptest.Server
	tag, program, sum, token string
	asked, unchanged, loads  int
}

func newGitHub(t *testing.T, tag, program, token string) *github {
	h := sha256.Sum256([]byte(program))
	g := &github{tag: tag, program: program, sum: hex.EncodeToString(h[:]), token: token}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.token != "" && r.Header.Get("Authorization") != "Bearer "+g.token {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Path {
		case "/releases/latest":
			g.asked++
			if r.Header.Get("If-None-Match") == g.tag {
				g.unchanged++
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", g.tag)
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": g.tag, "body": "What is new", "published_at": "2026-12-24T10:00:00Z", "assets": []map[string]any{
				{"name": programName(), "url": g.URL + "/program", "size": len(g.program)}, {"name": sumsName, "url": g.URL + "/sums", "size": 100}}})
		case "/program":
			http.Redirect(w, r, "/storage", http.StatusFound)
		case "/storage":
			g.loads++
			_, _ = io.WriteString(w, g.program)
		case "/sums":
			_, _ = io.WriteString(w, strings.Repeat("0", 64)+"  another\n"+g.sum+"  "+programName()+"\n")
		}
	}))
	t.Cleanup(g.Close)
	return g
}

func TestFindInPrivateRepository(t *testing.T) {
	g := newGitHub(t, "v1.0.0", "x", "right")
	s := newSource(g.URL, func(context.Context) []string { return []string{"wrong", "right"} })
	for range 3 {
		r, err := s.latest(t.Context())
		if err != nil || r.Tag != "v1.0.0" || r.token != "right" {
			t.Fatal(r, err)
		}
	}
	if g.asked != 3 || g.unchanged != 2 {
		t.Errorf("%d questions, %d of them cheap", g.asked, g.unchanged)
	}
	g.token = "changed"
	if _, err := s.latest(t.Context()); !errors.Is(err, errNoAccess) {
		t.Error(err)
	}
}

func TestDownload(t *testing.T) {
	g := newGitHub(t, "v1.0.0", "the program", "")
	exe := filepath.Join(t.TempDir(), "gocker")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := newSource(g.URL, nil)
	r, err := s.latest(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var last int64
	name, err := s.download(t.Context(), r, exe, func(part, _ int64) { last = part })
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(name); string(b) != "the program" || last != int64(len(b)) || filepath.Dir(name) != filepath.Dir(exe) {
		t.Errorf("%s %q %d", name, b, last)
	}
	_ = os.Remove(name)

	for what, spoil := range map[string]func(){
		"another sum":  func() { g.sum = strings.Repeat("a", 64) },
		"another size": func() { g.program += "!" },
		"no sum":       func() { g.sum = "" },
	} {
		program, sum := g.program, g.sum
		spoil()
		if _, err := s.download(t.Context(), r, exe, nil); !errors.Is(err, errDamaged) {
			t.Errorf("%s: %v", what, err)
		}
		g.program, g.sum = program, sum
	}
	r.Assets = nil
	if _, err := s.download(t.Context(), r, exe, nil); err == nil {
		t.Error("a release without programs")
	}
	if rest, _ := os.ReadDir(filepath.Dir(exe)); len(rest) != 1 {
		t.Errorf("%d files are left behind", len(rest))
	}
}

// world is a machine on which programs are only files, and a restart is only noted.
type world struct {
	t       *testing.T
	dir     string
	exe     string
	source  string
	box     *secret.Box
	starts  int
	refuses bool
}

func newWorld(t *testing.T) *world {
	dir := t.TempDir()
	w := &world{t: t, dir: filepath.Join(dir, "data"), exe: filepath.Join(dir, "gocker")}
	if err := os.MkdirAll(w.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var err error
	if w.box, err = secret.Open(w.dir, ""); err != nil {
		t.Fatal(err)
	}
	w.source = storetest.Source(t, filepath.Join(w.dir, "gocker.db"))
	w.put(w.exe, "one")
	return w
}

func (w *world) put(name, text string) {
	w.t.Helper()
	if err := os.WriteFile(name, []byte(text), 0o755); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) has(name, text string) {
	w.t.Helper()
	if b, err := os.ReadFile(name); err != nil || string(b) != text {
		w.t.Fatalf("%s has %q (%v), want %q", filepath.Base(name), b, err, text)
	}
}

func (w *world) guard(version string) *Guard {
	return &Guard{data: w.dir, source: w.source, version: version, exe: w.exe, restart: func(string) error {
		w.starts++
		if w.refuses {
			w.refuses = false
			return errors.New("it cannot be started")
		}
		return nil
	}}
}

func (w *world) begin(version string) *Guard {
	w.t.Helper()
	g := w.guard(version)
	if err := g.begin(); err != nil {
		w.t.Fatal(err)
	}
	return g
}

func (w *world) handOver(from, to string) {
	w.t.Helper()
	g := w.begin(from)
	next := filepath.Join(filepath.Dir(w.exe), ".gocker.new-1")
	w.put(next, to)
	if err := g.End(&Next{file: next, version: to}, nil); err != nil {
		w.t.Fatal(err)
	}
}

func TestNewVersionTakesOver(t *testing.T) {
	w := newWorld(t)
	w.handOver("one", "two")
	w.has(w.exe, "two")
	w.has(beside(w.exe, "old"), "one")
	g := w.begin("two")
	if !g.Fresh() || w.starts != 1 {
		t.Fatal(g.st, w.starts)
	}
	if err := g.confirm(); err != nil {
		t.Fatal(err)
	}
	if g := w.begin("two"); g.Fresh() || g.st.Phase != done || g.st.From != "one" {
		t.Error(g.st)
	}
	if _, err := os.Stat(beside(w.exe, "old")); err == nil {
		t.Error("the old program is still there")
	}
}

func TestVersionThatDoesNotComeUp(t *testing.T) {
	for how, fail := range map[string]func(w *world){
		"it ends with an error": func(w *world) {
			if err := w.begin("two").End(nil, errors.New("no")); err == nil || err.Error() != "no" {
				w.t.Error(err)
			}
		},
		"it is gone without a word": func(w *world) { w.begin("two"); w.begin("two"); w.begin("two") },
		"it cannot even be started": nil,
	} {
		t.Run(how, func(t *testing.T) {
			w := newWorld(t)
			w.refuses = fail == nil
			w.handOver("one", "two")
			if fail != nil {
				fail(w)
			}
			w.has(w.exe, "one")
			if w.starts != 2 {
				t.Errorf("%d restarts", w.starts)
			}
			if g := w.begin("one"); g.st.Phase != undone || g.st.Error == "" || g.st.Restore || g.Fresh() {
				t.Error(g.st)
			}
		})
	}
}

// A power cut right after the restart says nothing about the new version.
func TestPowerCutDuringTheFirstStart(t *testing.T) {
	w := newWorld(t)
	w.handOver("one", "two")
	w.begin("two")
	g := w.begin("two")
	w.has(w.exe, "two")
	if !g.Fresh() || w.starts != 1 {
		t.Fatal(g.st, w.starts)
	}
	if err := g.confirm(); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateThatIsPutOffForLong(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the new program is a shell script")
	}
	w := newWorld(t)
	st, err := store.Open(w.source, w.box)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	g := newGitHub(t, "v1.1.0", fmt.Sprintf("#!/bin/sh\necho gocker v1.1.0 test/test schema %d\n", store.Steps()), "")
	told, noRoom := &notes{}, errors.New("no room")
	s := New(Options{Store: st, Audit: st, Notify: told, Version: "v1.0.0", Guard: w.begin("v1.0.0"), API: g.URL,
		Backup: func(context.Context, io.Writer) error { return noRoom }, Restart: func(*Next) {}})
	if err := s.check(t.Context()); err != nil {
		t.Fatal(err)
	}
	busy := core.T("Somebody works in a terminal.", "Biri terminalde çalışıyor.")
	s.late(t.Context(), busy)
	s.late(t.Context(), busy)
	if len(told.events) != 0 {
		t.Fatal("told at once", told.events)
	}
	if err := st.SetSetting(t.Context(), settingWait, delay{Tag: "v1.1.0", Since: time.Now().Add(-25 * time.Hour).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	s.late(t.Context(), busy)
	s.late(t.Context(), busy)
	if len(told.events) != 1 || told.events[0].Body.EN != busy.EN {
		t.Error(told.events)
	}

	// Without room for the copy the program is downloaded once, not at every attempt.
	for range 2 {
		if err := s.install(t.Context(), nil); !errors.Is(err, errNotKept) {
			t.Fatal(err)
		}
	}
	if g.loads != 1 {
		t.Errorf("downloaded %d times", g.loads)
	}
}

func TestOtherVersionByHand(t *testing.T) {
	w := newWorld(t)
	w.handOver("one", "two")
	w.put(w.exe, "three")
	if g := w.begin("three"); g.st != nil {
		t.Error(g.st)
	}
	w.has(w.exe, "three")
}

func TestDataComesBack(t *testing.T) {
	w := newWorld(t)
	st, err := store.Open(w.source, w.box)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(t.Context(), "colour", "blue"); err != nil {
		t.Fatal(err)
	}
	g := w.begin("one")
	if err := g.save(t.Context(), backup.New(backup.Options{Store: st, DataDir: w.dir}).WriteBackup); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(t.Context(), "colour", "what the new version made of it"); err != nil {
		t.Fatal(err)
	}
	if st.Postgres() {
		_, err = st.DB.Exec(`UPDATE gocker_schema SET version = 1000`)
	} else {
		_, err = st.DB.Exec(`PRAGMA user_version = 1000`)
	}
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	if _, err := store.Open(w.source, w.box); err == nil {
		t.Fatal("the old version can read it, so this test shows nothing")
	}

	// The new version empties a PostgreSQL database before it goes; here it can no longer open what the test did to it.
	if store.IsPostgres(w.source) {
		w.source = storetest.Source(t, filepath.Join(w.dir, "again.db"))
		again, err := store.Open(w.source, nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = again.Close()
		if err := w.guard("two").empty(); err != nil {
			t.Fatal(err)
		}
	}
	g.st = &state{Phase: undoing, From: "one", To: "two", Exe: w.exe, Restore: true, Error: "no"}
	if err := g.write(); err != nil {
		t.Fatal(err)
	}
	if g := w.begin("one"); g.st.Phase != undone {
		t.Fatal(g.st)
	}
	st, err = store.Open(w.source, w.box)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var colour string
	if _, err := st.Setting(t.Context(), "colour", &colour); err != nil || colour != "blue" {
		t.Error(colour, err)
	}
}

// A release that cannot read what this version has written would never come up, and one from before there was a Guard
// could not even bring this one back.
func TestReleaseThatCannotReadTheData(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the new program is a shell script")
	}
	for says, want := range map[string]error{
		"gocker v1.1.0 test/test": errCannotRead,
		fmt.Sprintf("gocker v1.1.0 test/test schema %d", store.Steps()-1): errCannotRead,
		fmt.Sprintf("gocker v1.1.0 test/test schema %d", store.Steps()+1): nil,
		fmt.Sprintf("gocker v1.0.9 test/test schema %d", store.Steps()):   errDoesNotRun,
	} {
		t.Run(says, func(t *testing.T) {
			w := newWorld(t)
			st, err := store.Open(w.source, w.box)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			g, rings, handed := newGitHub(t, "v1.1.0", "#!/bin/sh\necho "+says+"\n", ""), make(bell, 1), make(chan *Next, 1)
			s := New(Options{Store: st, Audit: st, Notify: rings, Version: "v1.0.0", Guard: w.begin("v1.0.0"), API: g.URL,
				Backup: backup.New(backup.Options{Store: st, DataDir: w.dir}).WriteBackup, Busy: func() core.Text { return core.Text{} }, Restart: func(n *Next) { handed <- n }})
			s.tm.first = time.Millisecond
			ctx, cancel := context.WithCancel(t.Context())
			ran := make(chan struct{})
			go func() { s.Run(ctx); close(ran) }()
			defer func() { cancel(); <-ran }()
			select {
			case <-handed:
				if want != nil {
					t.Error("it was installed")
				}
			case e := <-rings:
				if want == nil || e.Body.EN != want.(*core.Error).Message.EN || s.wanted(ctx) {
					t.Error(e, s.wanted(ctx))
				}
			case <-time.After(20 * time.Second):
				t.Error("nothing happened")
			}
			w.has(w.exe, "one")
		})
	}
}

type bell chan core.Event

func (b bell) Notify(_ context.Context, e core.Event) { b <- e }

type notes struct{ events []core.Event }

func (n *notes) Notify(_ context.Context, e core.Event) { n.events = append(n.events, e) }

// A panel with everything around it: it updates itself, does not when somebody works, and does not try twice.
func TestByItself(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the new program is a shell script")
	}
	w := newWorld(t)
	st, err := store.Open(w.source, w.box)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	script := fmt.Sprintf("#!/bin/sh\necho gocker v1.1.0 test/test schema %d\n", store.Steps())
	g := newGitHub(t, "v1.1.0", script, "")
	told, busy := &notes{}, core.T("wait", "bekle")
	handed := make(chan *Next, 1)
	s := New(Options{Store: st, Audit: st, Notify: told, Version: "v1.0.0", Guard: w.begin("v1.0.0"), API: g.URL,
		Backup: backup.New(backup.Options{Store: st, DataDir: w.dir}).WriteBackup, Busy: func() core.Text { return busy }, Restart: func(n *Next) { handed <- n }})
	s.tm.first, s.tm.every = time.Millisecond, time.Millisecond
	run := func(d time.Duration) {
		ctx, cancel := context.WithTimeout(t.Context(), d)
		defer cancel()
		s.Run(ctx)
	}
	run(200 * time.Millisecond)
	if len(handed) != 0 {
		t.Fatal("it did not wait")
	}
	busy = core.Text{}
	go run(10 * time.Second)
	select {
	case n := <-handed:
		w.has(n.file, script)
		if n.version != "v1.1.0" {
			t.Error(n)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no update", s.problem, s.failed)
	}
	if f, err := os.Open(s.o.Guard.path(copyName)); err != nil || backup.Readable(f) != nil {
		t.Error("there is no copy of the data")
	}
	if len(told.events) != 0 {
		t.Error(told.events)
	}

	// It came back, so it is not tried again by itself.
	s.o.Guard.st = &state{Phase: undone, From: "v1.0.0", To: "v1.1.0", Exe: w.exe}
	s.tell(t.Context())
	s.tell(t.Context())
	if len(told.events) != 1 || told.events[0].Severity != core.SeverityWarning || s.wanted(t.Context()) {
		t.Error(told.events, s.wanted(t.Context()))
	}

	// Without the switch people are told once.
	told.events = nil
	if err := st.SetSetting(t.Context(), settingAuto, false); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if len(told.events) != 1 {
		t.Error(told.events)
	}
}

// A standby takes the newest version as soon as the panel is ahead of it, and proves that it works without a panel.
func TestFollow(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the new program is a shell script")
	}
	w := newWorld(t)
	script := fmt.Sprintf("#!/bin/sh\necho gocker v1.1.0 test/test schema %d\n", store.Steps())
	hub := newGitHub(t, "v1.1.0", script, "")
	g := w.begin("v1.0.0")
	write := func(_ context.Context, to io.Writer) error { _, err := io.WriteString(to, "copy"); return err }
	for _, panel := range []string{"v1.0.0", "v0.9.0", "dev", ""} {
		if n, err := g.Follow(t.Context(), hub.URL, panel, write); n != nil || err != nil {
			t.Errorf("panel %q: %v, %v", panel, n, err)
		}
	}
	if hub.asked != 0 {
		t.Error("it asks although it need not")
	}
	n, err := g.Follow(t.Context(), hub.URL, "v1.1.0", write)
	if err != nil || n == nil || n.version != "v1.1.0" {
		t.Fatal(n, err)
	}
	w.has(g.path(copyName), "copy")
	if err := g.End(n, nil); err != nil || w.starts != 1 {
		t.Fatal(err, w.starts)
	}
	w.has(w.exe, script)

	next := w.begin("v1.1.0")
	before := settling
	t.Cleanup(func() { settling = before })
	settling = timings{settled: time.Millisecond, limit: 20 * time.Millisecond, tick: time.Millisecond}
	if err := next.Settle(t.Context(), func(context.Context) error { return errors.New("silent") }); err == nil {
		t.Error("a program that does not answer is good enough")
	}
	if err := next.Settle(t.Context(), func(context.Context) error { return nil }); err != nil || next.Fresh() {
		t.Error("it is not final", err)
	}

	// One that was tried and came back is not tried again, and one that is not published yet is waited for.
	g.st = &state{Phase: undone, From: "v1.0.0", To: "v1.1.0", Exe: w.exe}
	if n, err := g.Follow(t.Context(), hub.URL, "v1.1.0", write); n != nil || !errors.Is(err, errDoesNotRun) {
		t.Error(n, err)
	}
	g.st = nil
	older := newGitHub(t, "v1.1.0", "#!/bin/sh\necho gocker v1.1.0 test/test\n", "")
	if n, err := g.Follow(t.Context(), older.URL, "v1.1.0", write); n != nil || !errors.Is(err, errCannotRead) {
		t.Error(n, err)
	}
	older.program = "" // whoever downloads it again finds something else
	if n, err := g.Follow(t.Context(), older.URL, "v1.1.0", write); n != nil || !errors.Is(err, errDoesNotRun) {
		t.Error(n, err)
	}
	hub.tag = "v1.0.0"
	if n, err := g.Follow(t.Context(), hub.URL, "v1.2.0", write); n != nil || !errors.Is(err, errNothing) {
		t.Error(n, err)
	}
}

// A version that works must not be taken for a broken one later, only because a full disk refused the note about it.
func TestVersionThatWorksIsNotedLater(t *testing.T) {
	w := newWorld(t)
	w.handOver("one", "two")
	g := w.begin("two")
	inTheWay := g.path("state.new")
	if err := os.Mkdir(inTheWay, 0o700); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = os.Remove(inTheWay)
	}()
	tm := timings{settled: time.Millisecond, limit: time.Minute, tick: time.Millisecond}
	if err := g.settle(t.Context(), tm, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if g := w.begin("two"); g.st.Phase != done || w.starts != 1 {
		t.Errorf("%+v, %d restarts", g.st, w.starts)
	}
}
