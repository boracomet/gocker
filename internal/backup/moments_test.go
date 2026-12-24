package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// logServer is a PostgreSQL whose log lies in a real folder, so the commands that read it run in a real shell. The
// copy beside it works through the log that it gets.
type logServer struct {
	*fakeDriver
	t   *testing.T
	sh  string
	now func() time.Time

	mu      sync.Mutex
	dir     string
	major   int
	system  string
	level   string
	limit   string
	log     []byte // all of it, from 0 on
	slot    int64
	copies  int
	commits []commit
	cut     int // so many bytes arrive, then the connection breaks; 0 = it does not

	begins, ends int    // what the copy got
	target       string // "" = the end of the log
	started      int
	left         int
}

type commit struct {
	at   int64
	pos  int
	text string
}

const testSegment = 1 << 20

func (w *world) logged(holds map[string]string) (*logServer, func(time.Duration)) {
	w.t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		w.t.Skip("no shell here")
	}
	w.database(momentEngine, holds)
	clock := time.Date(2026, 5, 4, 10, 0, 0, 0, time.UTC)
	l := &logServer{fakeDriver: w.drv, t: w.t, sh: sh, dir: w.t.TempDir(), major: 18, system: "71", level: "replica", limit: "-1", slot: -1}
	l.now = func() time.Time { return clock }
	w.s.now = l.now
	w.s.o.Drivers.Set(core.DriverDocker, l)
	must(w.t, os.Mkdir(filepath.Join(l.dir, "pg_wal"), 0o700))
	l.write(5*testSegment + 12345)
	return l, func(d time.Duration) { clock = clock.Add(d) }
}

func (l *logServer) name(n int) string {
	return filepath.Join(l.dir, "pg_wal", fmt.Sprintf("00000001%08X%08X", n/4096, n%4096))
}

// write makes the log longer. A file of it always has its full size; what is behind the end is older.
func (l *logServer) write(n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	more := make([]byte, n)
	_, _ = rand.NewChaCha8([32]byte{byte(len(l.log)), byte(len(l.log) >> 8), byte(n)}).Read(more)
	for from := len(l.log) / testSegment; from <= (len(l.log)+n)/testSegment; from++ {
		all := append(bytes.Clone(l.log), more...)
		file := bytes.Repeat([]byte{0xAA}, testSegment)
		copy(file, all[from*testSegment:min(len(all), (from+1)*testSegment)])
		must(l.t, os.WriteFile(l.name(from), file, 0o600))
	}
	l.log = append(l.log, more...)
}

func (l *logServer) commit(text string, size int) {
	l.write(size)
	l.commits = append(l.commits, commit{l.now().UnixMilli(), len(l.log), text})
}

func (l *logServer) at(target int64, end int) (text string, passed bool) {
	for _, c := range l.commits {
		if c.pos > end {
			break
		}
		if c.at > target {
			return text, true
		}
		text = c.text
	}
	return text, false
}

func (l *logServer) Sandbox(_ context.Context, s core.InstanceSpec) (string, func(), error) {
	if s.App.RunCmd == "" {
		l.t.Error("it would start a database of its own")
	}
	l.left++
	return "try1", func() { l.left-- }, nil
}

func (l *logServer) Exec(ctx context.Context, id string, s core.ExecSpec) (int, error) {
	env := map[string]string{}
	for _, v := range s.Env {
		k, val, _ := strings.Cut(v, "=")
		env[k] = val
	}
	script := s.Cmd[2]
	if id == "try1" {
		return l.beside(script, env, s), nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case script == askLog:
		fmt.Fprintf(s.Stdout, "%d|%s|f|%s|%d|00000001|%d|%d|%d|%s|0|%s\n", l.major, l.system, l.level, l.now().UnixMilli(), len(l.log), testSegment, l.slot, l.limit, l.dir)
	case script == keepLog:
		if env["GOCKER_LIMIT"] == "-1" {
			l.limit = logLimit
		}
		l.slot = int64(len(l.log) - 3000)
	case script == freeLog:
		l.slot, l.limit = -1, "-1"
	case script == advanceLog:
		high, low, _ := strings.Cut(env["GOCKER_POS"], "/")
		a, _ := strconv.ParseInt(high, 16, 64)
		b, err := strconv.ParseInt(low, 16, 64)
		if err != nil || a<<32|b < l.slot {
			l.t.Errorf("advanced to %s", env["GOCKER_POS"])
		}
		l.slot = a<<32 | b
		for n := 0; n < int(l.slot)/testSegment; n++ {
			_ = os.Remove(l.name(n))
		}
	case script == copyAll:
		l.copies++
		label := fmt.Sprintf("START WAL LOCATION: %s (file x)\nLABEL: gocker\n", place(uint64(len(l.log)-100)))
		_, _ = s.Stdout.Write(tarOf(map[string]string{"backup_label": label, "base/1": strings.Repeat("x", 100_000)}))
	case strings.Contains(script, "$GOCKER_DIR/pg_wal"):
		c := exec.Command(l.sh, "-c", script)
		c.Env, c.Stderr = append(os.Environ(), s.Env...), s.Stderr
		out, err := c.Output()
		if err != nil {
			return 1, nil
		}
		if l.cut > 0 && l.cut < len(out) {
			_, _ = s.Stdout.Write(out[:l.cut])
			l.cut = 0
			return 0, io.ErrUnexpectedEOF
		}
		for len(out) > 0 { // in odd pieces, like from a network
			n := min(len(out), 70_001)
			if _, err := s.Stdout.Write(out[:n]); err != nil {
				return 0, err
			}
			out = out[n:]
		}
	default:
		return l.fakeDriver.Exec(ctx, id, s)
	}
	return 0, nil
}

func (l *logServer) beside(script string, env map[string]string, s core.ExecSpec) int {
	if strings.Contains(script, "head -c") {
		raw, err := io.ReadAll(s.Stdin)
		if err != nil || strconv.Itoa(len(raw)) != env["GOCKER_SIZE"] {
			l.t.Errorf("%d bytes instead of %s: %v", len(raw), env["GOCKER_SIZE"], err)
			return 1
		}
		s.Stdin = bytes.NewReader(raw)
	}
	switch script {
	case momentFiles:
		if env["GOCKER_MAJOR"] != strconv.Itoa(l.major) {
			return exitOtherMajor
		}
		gz, err := gzip.NewReader(s.Stdin)
		must(l.t, err)
		start, err := readLabel(gz)
		must(l.t, err)
		l.begins = int(start)
	case momentLog:
		tr := tar.NewReader(s.Stdin)
		n := l.begins / testSegment
		for ; ; n++ {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			must(l.t, err)
			raw, err := io.ReadAll(tr)
			must(l.t, err)
			end := min(len(l.log), (n+1)*testSegment)
			known := bytes.TrimRight(raw, "\x00")
			if h.Name != filepath.Base(l.name(n)) || len(raw) != testSegment || !bytes.HasPrefix(l.log[n*testSegment:end], known) {
				l.t.Errorf("%s is not what the database wrote", h.Name)
			}
			l.ends = n*testSegment + len(known)
		}
	case momentStart + momentGo:
		l.target, l.started = env["GOCKER_AT"], 1
	case momentToEnd:
		l.target, l.started = "", l.started+1
	case momentLook:
		if l.target != "" {
			at, err := time.Parse("2006-01-02 15:04:05.000-07", l.target)
			must(l.t, err)
			if _, passed := l.at(at.UnixMilli(), l.ends); !passed {
				_, _ = io.WriteString(s.Stdout, "ended\nFATAL:  recovery ended before configured recovery target was reached\n")
				return 0
			}
		}
		_, _ = io.WriteString(s.Stdout, "ready\n")
	default:
		switch {
		case strings.Contains(script, "SELECT datname FROM"):
			_, _ = io.WriteString(s.Stdout, "app\n")
		case strings.Contains(script, "pg_dumpall"):
			_, _ = io.WriteString(s.Stdout, "CREATE ROLE x")
		case strings.Contains(script, "pg_dump"):
			at := l.now().UnixMilli()
			if l.target != "" {
				t, _ := time.Parse("2006-01-02 15:04:05.000-07", l.target)
				at = t.UnixMilli()
			}
			text, _ := l.at(at, l.ends)
			_, _ = io.WriteString(s.Stdout, text)
		default:
			l.t.Errorf("unknown script beside: %s", script)
			return 1
		}
	}
	if s.User != "postgres" {
		l.t.Errorf("it runs as %q", s.User)
	}
	return 0
}

// step looks at the log once and waits for everything that comes of it.
func (w *world) step() *history {
	w.t.Helper()
	w.s.followOnce(w.t.Context())
	h, err := w.s.historyOf("app_a")
	must(w.t, err)
	h.jobs.Wait()
	return h
}

func (w *world) moments() momentView {
	w.t.Helper()
	var out struct{ Items []momentView }
	w.ok("GET", "/backups/moments", "", &out)
	if len(out.Items) != 1 {
		w.t.Fatalf("%+v", out.Items)
	}
	return out.Items[0]
}

func (w *world) goTo(at int64, back bool) view {
	w.t.Helper()
	var a struct{ Item view }
	w.ok("POST", "/backups/moments/app_a", fmt.Sprintf(`{"at":%d,"back":%t}`, at, back), &a)
	v := w.item(a.Item.ID)
	if v.Status != statusDone {
		w.t.Fatalf("%+v", v)
	}
	return v
}

func (w *world) held(id string) string {
	w.t.Helper()
	r, err := w.s.record(w.t.Context(), id)
	must(w.t, err)
	f, err := w.s.openBackup(r)
	must(w.t, err)
	defer f.Close()
	var out string
	_, err = unpack(w.t.Context(), f, kindApp, nil, func(p manifestFile, in io.Reader) error {
		raw, err := io.ReadAll(in)
		if p.Dump == "app" {
			out = string(raw)
		}
		return err
	})
	must(w.t, err)
	return out
}

func TestMoments(t *testing.T) {
	w := newWorld(t)
	holds := map[string]string{"roles": "CREATE ROLE x", "app": "v3"}
	l, pass := w.logged(holds)
	if v := w.moments(); v.On || v.Days != defaultDays || len(v.Spans) != 0 {
		t.Fatalf("%+v", v)
	}
	l.commit("v0", 500)
	pass(time.Minute)
	w.ok("PUT", "/backups/moments/app_a", `{"days":3}`, nil)
	w.step()
	first := l.now().UnixMilli()
	if v := w.moments(); !v.On || v.Days != 3 || v.Problem != "" || len(v.Spans) != 1 || v.Spans[0] != (span{first, first}) || v.Size == 0 {
		t.Fatalf("%+v", v)
	}
	if l.limit != logLimit || l.copies != 1 {
		t.Errorf("limit %s, %d copies", l.limit, l.copies)
	}

	var times []int64
	for i := 1; i <= 3; i++ {
		pass(20 * time.Second)
		l.commit("v"+strconv.Itoa(i), i*testSegment+i*7777)
		times = append(times, l.now().UnixMilli())
		pass(40 * time.Second)
		w.step()
	}
	if l.copies != 1 || len(w.note.take()) != 0 {
		t.Errorf("%d copies", l.copies)
	}
	if n := len(l.log)/testSegment - int(l.slot)/testSegment; n > 1 {
		t.Errorf("the database keeps %d files that we have", n)
	}
	w.dep.did()

	// Between the first and the second change.
	back := w.goTo(times[1]-1, true)
	if holds["app"] != "v1" || w.held(back.ID) != "v1" || l.started != 1 || l.left != 0 || strings.Contains(w.dep.did(), "stop") {
		t.Fatalf("%v, started %d, %d still there", holds, l.started, l.left)
	}
	if !strings.Contains(back.Error, "anındaki hâli") || l.ends >= len(l.log) {
		t.Errorf("%q, up to %d of %d", back.Error, l.ends, len(l.log))
	}
	if items := w.idle().Items; len(items) != 2 { // and what was there right before
		t.Errorf("%d backups", len(items))
	}
	// Exactly when it happened, and after the last change, which nothing follows.
	if v := w.goTo(times[1], false); w.held(v.ID) != "v2" || holds["app"] != "v1" {
		t.Errorf("%q, %v", w.held(v.ID), holds)
	}
	if v := w.goTo(l.now().UnixMilli(), false); w.held(v.ID) != "v3" || l.started != 2 {
		t.Errorf("%q, started %d", w.held(v.ID), l.started)
	}
	for body, want := range map[string]string{
		fmt.Sprintf(`{"at":%d}`, first-1):                         "no_such_moment",
		fmt.Sprintf(`{"at":%d}`, l.now().UnixMilli()+1):           "no_such_moment",
		fmt.Sprintf(`{"at":%d,"back":true}`, l.now().UnixMilli()): "confirm_required",
	} {
		if _, code, _, _ := w.call("owner", "POST", "/backups/moments/app_a", body, false); code != want {
			t.Errorf("%s: %s", body, code)
		}
	}

	// Gocker starts again, and later its connection breaks in the middle of the third file.
	w.boot()
	w.s.now = l.now
	w.s.o.Drivers.Set(core.DriverDocker, l)
	pass(time.Minute)
	l.commit("v4", 3*testSegment)
	l.cut = 2*testSegment + 5555
	w.step()
	if v := w.moments(); v.Problem == "" {
		t.Error("nothing is said about the broken connection")
	}
	pass(time.Minute)
	l.commit("v5", 1000)
	w.step()
	if v := w.goTo(l.now().UnixMilli()-1, false); w.held(v.ID) != "v4" || l.copies != 1 || w.moments().Problem != "" {
		t.Errorf("%q, %d copies, %q", w.held(v.ID), l.copies, w.moments().Problem)
	}

	// Another database lies there: its history begins anew, and the old one stays.
	old := l.now().UnixMilli()
	pass(time.Minute)
	oldLog, oldCommits := l.log, l.commits
	l.system, l.slot, l.log = "72", -1, nil
	l.write(4 * testSegment)
	l.commits = nil
	l.commit("other", 800)
	w.step()
	if v := w.moments(); len(v.Spans) != 2 || v.Spans[0].Until != old || l.copies != 2 || v.Problem != "" {
		t.Fatalf("%+v, %d copies", v, l.copies)
	}
	other := w.goTo(l.now().UnixMilli(), false)
	log, commits := l.log, l.commits
	l.log, l.commits = oldLog, oldCommits
	if v := w.goTo(times[2], false); w.held(v.ID) != "v3" || w.held(other.ID) != "other" {
		t.Errorf("%q and %q", w.held(v.ID), w.held(other.ID))
	}
	l.log, l.commits = log, commits

	// What is too old goes, but never the last full copy before the time that was promised.
	for range 8 {
		pass(24 * time.Hour)
		l.commit("daily", testSegment)
		w.step()
	}
	v := w.moments()
	if len(v.Spans) != 1 || l.now().UnixMilli()-v.Spans[0].From < (3*24*time.Hour).Milliseconds() || l.now().UnixMilli()-v.Spans[0].From > (8*24*time.Hour).Milliseconds() {
		t.Errorf("%+v at %d", v, l.now().UnixMilli())
	}
	h, _ := w.s.historyOf("app_a")
	if entries, _ := os.ReadDir(h.dir); len(entries) != 2 {
		t.Errorf("%v", entries)
	}
	if x := w.goTo(v.Spans[0].From, false); w.held(x.ID) != "daily" && w.held(x.ID) != "other" {
		t.Errorf("%q", w.held(x.ID))
	}

	// Turned off, nothing of it stays, also in the database.
	w.ok("DELETE", "/backups/moments/app_a", "", nil)
	w.s.followOnce(t.Context())
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		plans, err := w.s.momentPlans(t.Context())
		must(t, err)
		if len(plans) == 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("still there")
		}
	}
	if _, err := os.Stat(h.dir); err == nil || l.slot != -1 || l.limit != "-1" || w.moments().On {
		t.Errorf("%v, slot %d, limit %s", err, l.slot, l.limit)
	}
}

func TestMomentsThatCannotBe(t *testing.T) {
	w := newWorld(t)
	l, pass := w.logged(map[string]string{"roles": "", "app": "v1"})
	try := func(who, body string) string {
		_, code, _, _ := w.call(who, "PUT", "/backups/moments/app_a", body, false)
		return code
	}
	l.major = 12
	if got := try("owner", `{"days":7}`); got != "old_postgres" {
		t.Error(got)
	}
	l.major, l.level = 18, "minimal"
	if got := try("owner", `{"days":7}`); got != "wal_level" {
		t.Error(got)
	}
	l.level = "replica"
	if got := try("owner", `{"days":31}`); got != "bad_days" {
		t.Error(got)
	}
	if got := try("dev", `{"days":7}`); got != "forbidden" {
		t.Error(got)
	}
	w.app("app_b", core.StateRunning, map[string]map[string]string{"data": {}})
	if _, code, _, _ := w.call("owner", "PUT", "/backups/moments/app_b", `{"days":7}`, false); code != "not_postgres" {
		t.Error(code)
	}
	if _, code, _, _ := w.call("keeper", "PUT", "/backups/moments/app_b", `{"days":7}`, false); code != "not_found" {
		t.Error(code)
	}
	if got := try("keeper", `{"days":7}`); got != "" {
		t.Error(got)
	}
	w.step()

	// A newer PostgreSQL cannot read the files of an older one.
	pass(time.Minute)
	at := l.now().UnixMilli()
	w.step()
	l.major = 19
	var a struct{ Item view }
	w.ok("POST", "/backups/moments/app_a", fmt.Sprintf(`{"at":%d}`, at), &a)
	if v := w.item(a.Item.ID); v.Status != statusFailed || !strings.Contains(v.Error, "başka bir sürüm") || l.left != 0 {
		t.Errorf("%+v", v)
	}
	l.major = 18

	// People hear of it once when it goes wrong for a while.
	w.note.take()
	w.s.free = func(string) (uint64, error) { return 1000, nil }
	for range 20 {
		pass(time.Minute)
		l.commit("more", 5000)
		w.step()
	}
	if n := w.note.take(); len(n) != 1 || !strings.Contains(n[0].Title.EN, "latest moments") || w.moments().Problem == "" {
		t.Errorf("%+v", n)
	}
	w.s.free = func(string) (uint64, error) { return 1 << 40, nil }
	w.step()
	if v := w.moments(); v.Problem != "" || v.Spans[0].Until != l.now().UnixMilli() {
		t.Errorf("%+v", v)
	}

	// A deleted app takes its history along.
	h, _ := w.s.historyOf("app_a")
	must(t, w.st.DeleteApp(t.Context(), "app_a"))
	w.s.followOnce(t.Context())
	if _, err := os.Stat(h.dir); err == nil {
		t.Error("it is still there")
	}
	plans, _ := w.s.momentPlans(t.Context())
	if raw, _ := json.Marshal(plans); string(raw) != "{}" {
		t.Errorf("%s", raw)
	}
}

func TestMomentScriptsAreShell(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no shell here")
	}
	for i, script := range []string{askLog, keepLog, freeLog, advanceLog, copyAll, momentFiles, momentLog, momentStart + momentGo, momentToEnd, momentLook} {
		if out, err := exec.Command(sh, "-n", "-c", script).CombinedOutput(); err != nil {
			t.Errorf("%d: %v %s\n%s", i, err, out, script)
		}
	}
	if got := (stretch{Timeline: "00000001", Segment: 16 << 20}).readLog(0x1_02FF_FFF0, 0x1_0400_0010); got != `set -eu; cd "$GOCKER_DIR/pg_wal"
tail -c +16777201 000000010000000100000002 | head -c 16
head -c 16777216 000000010000000100000003
head -c 16 000000010000000100000004` {
		t.Error(got)
	}
}
