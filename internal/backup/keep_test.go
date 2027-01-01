package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// fakeProject is the driver of compose projects: only it knows what they store.
type fakeProject struct {
	*fakeDriver
	err    error
	stored []string
}

func (d *fakeProject) StoredVolumes(context.Context, string) ([]string, error) {
	return d.stored, d.err
}

// project adds an app of several containers.
func (w *world) project(id string, stored ...string) *fakeProject {
	w.t.Helper()
	vols := map[string]map[string]string{}
	for _, v := range stored {
		vols[v] = map[string]string{"a": "1"}
	}
	w.app(id, core.StateRunning, vols)
	if _, err := w.st.DB.Exec(`UPDATE apps SET driver='compose' WHERE id=?`, id); err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.st.DB.Exec(`DELETE FROM app_volumes WHERE app_id=?`, id); err != nil {
		w.t.Fatal(err)
	}
	d := &fakeProject{fakeDriver: w.drv, stored: stored}
	w.s.o.Drivers = core.NewDrivers(map[string]core.Driver{core.DriverDocker: w.drv, core.DriverCompose: d})
	return d
}

// clock lets the schedule look every hour, beginning after three o'clock was planned.
type clock struct {
	w   *world
	now time.Time
}

func (w *world) clock() *clock {
	c := &clock{w, time.Date(2026, 5, 1, 12, 0, 0, 0, time.Local)}
	w.s.now = func() time.Time { return c.now }
	return c
}

func (c *clock) hours(n int) {
	for range n {
		c.now = c.now.Add(time.Hour)
		c.w.s.tick(c.w.t.Context())
	}
}

func counted(l listing) map[string]int {
	out := map[string]int{}
	for _, v := range l.Items {
		out[v.AppID+" "+v.Status]++
	}
	return out
}

func TestServerThatDoesNotAnswerAtNight(t *testing.T) {
	w := newWorld(t)
	d := w.project("app_a", "data")
	c := w.clock()
	w.ok("PUT", "/backups/schedule", `{"apps":["app_a"],"hour":3,"keep":5}`, nil)

	// Away for one look: the next one makes up for it and nobody is bothered.
	d.err = errPlain
	c.hours(15) // three o'clock
	if n := len(w.note.take()); n != 0 {
		t.Errorf("told people %d times although it is tried again", n)
	}
	d.err = nil
	c.hours(1)
	if got := counted(w.idle()); !maps.Equal(got, map[string]int{"app_a done": 1}) {
		t.Fatalf("%v", got)
	}

	// Away all night: people hear of it once, and the list shows it.
	d.err = errPlain
	c.hours(26) // three o'clock and three more looks
	if got := counted(w.idle()); !maps.Equal(got, map[string]int{"app_a done": 1, "app_a failed": 1}) {
		t.Errorf("%v", got)
	}
	if sent := w.note.take(); len(sent) != 1 || sent[0].AppID != "app_a" {
		t.Errorf("told %+v", sent)
	}
	d.err = nil
	c.hours(24)
	if got := counted(w.idle()); got["app_a done"] != 2 {
		t.Errorf("the next night: %v", got)
	}
}

// Docker that is away is asked before an app is touched, so this is no reason for a message every hour.
func TestDockerThatIsAwayAtNight(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "1"}})
	c := w.clock()
	w.ok("PUT", "/backups/schedule", `{"apps":["app_a"],"hour":3,"keep":5}`, nil)
	w.drv.gone = true
	c.hours(16)
	if did := w.dep.did(); did != "" || len(w.idle().Items) != 0 {
		t.Errorf("it did %q", did)
	}
	w.drv.gone = false
	c.hours(1)
	if got := counted(w.idle()); got["app_a done"] != 1 || len(w.note.take()) != 0 {
		t.Errorf("%v", got)
	}
}

func TestInterruptedNightIsRepeated(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "1"}})
	c := w.clock()
	w.ok("PUT", "/backups/schedule", `{"apps":["app_a"],"hour":3,"keep":5}`, nil)
	c.hours(15)
	app, err := w.st.App(t.Context(), "app_a")
	must(t, err)
	// It ends in the middle of a backup, every time.
	for n, want := range []int{0, 1} { // so often people were told
		_, end, err := w.s.begin(t.Context(), kindApp, app, "", markDaily)
		must(t, err)
		end()
		w.boot()
		w.s.now = func() time.Time { return c.now }
		w.s.recoverJobs(t.Context())
		if got := len(w.note.take()); got != want {
			t.Errorf("restart %d: told %d times", n, got)
		}
	}
	w.s.tick(t.Context())
	if got := counted(w.idle()); got["app_a done"] != 2 || got["app_a failed"] != 2 {
		t.Errorf("%v", got)
	}
}

func TestDatabaseThatHadToStopIsSaid(t *testing.T) {
	w := newWorld(t)
	app := w.database("mysql", nil)
	w.drv.exec = func(core.ExecSpec) int { return 1 }
	for range 3 {
		w.s.daily(t.Context(), kindApp, app, schedule{Keep: 5})
	}
	for _, v := range w.idle().Items {
		if v.Status != statusDone || !strings.Contains(v.Error, "durduruldu") {
			t.Errorf("%+v", v)
		}
	}
	if sent := w.note.take(); len(sent) != 1 {
		t.Errorf("told people %d times", len(sent))
	}
}

func TestFinishedBackupIsStillSentAfterACrash(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a.txt": "one"}})
	fake := storage(t, w, "")
	made := w.make(`{"kind":"app","appId":"app_a"}`)
	w.copies(allSent(1))
	// As if Gocker had ended after the file was complete and before anybody wrote that down.
	for name := range fake.Files() {
		fake.Set(name, nil)
	}
	_, err := w.st.DB.Exec(`DELETE FROM remote_copies`)
	must(t, err)
	_, err = w.st.DB.Exec(`UPDATE backups SET status='running'`)
	must(t, err)
	w.s.recoverJobs(t.Context())
	if all := w.copies(allSent(1)); all[0].ID != made.ID {
		t.Errorf("%+v", all)
	}
}

func TestStorageThatIsAwayForDays(t *testing.T) {
	w := newWorld(t)
	for _, id := range []string{"app_a", "app_b", "app_c"} {
		w.app(id, core.StateRunning, map[string]map[string]string{"data": {"a.txt": id}})
	}
	fake := storage(t, w, "")
	w.boot() // ends the loop that sends; from here on it is asked by hand
	now := time.Now()
	w.s.now = func() time.Time { return now }
	fake.SetDown(true)
	for _, id := range []string{"app_a", "app_b", "app_c"} {
		w.make(`{"kind":"app","appId":"` + id + `"}`)
	}
	for range 24 * 10 {
		w.s.sendDue(t.Context())
		now = now.Add(time.Hour)
	}
	all := w.copies(func(all []copyView) bool { return len(all) == 3 })
	for _, c := range all {
		if c.Status != sentWaiting || c.Error == "" {
			t.Errorf("given up: %+v", c)
		}
	}
	if sent := w.note.take(); len(sent) != 1 {
		t.Errorf("told people %d times about one storage", len(sent))
	}
	fake.SetDown(false)
	now = now.Add(7 * time.Hour)
	for range 5 {
		w.s.sendDue(t.Context())
	}
	w.copies(allSent(3))
}

// A file that cannot be read here is no fault of the storage and holds nobody else up.
func TestUnreadableFileHoldsNobodyUp(t *testing.T) {
	w := newWorld(t)
	for _, id := range []string{"app_a", "app_b"} {
		w.app(id, core.StateRunning, map[string]map[string]string{"data": {"a.txt": id}})
	}
	fake := storage(t, w, "")
	w.boot() // ends the loop that sends
	now := time.Now()
	w.s.now = func() time.Time { return now }
	fake.SetDown(true)
	broken := w.make(`{"kind":"app","appId":"app_a"}`)
	now = now.Add(time.Minute)
	w.make(`{"kind":"app","appId":"app_b"}`)
	r, err := w.s.record(t.Context(), broken.ID)
	must(t, err)
	must(t, os.Truncate(filepath.Join(w.s.folder, r.File), r.Size/2))
	fake.SetDown(false)
	for range 5 {
		w.s.sendDue(t.Context())
		now = now.Add(7 * time.Hour)
	}
	for _, c := range w.copies(func(all []copyView) bool { return len(all) == 2 }) {
		if (c.ID == broken.ID) == (c.Status == sentDone) {
			t.Errorf("%s: %s %s", c.AppName, c.Status, c.Error)
		}
		if c.ID == broken.ID && c.Error != errUnreadable.Message.TR {
			t.Errorf("the reason given: %s", c.Error)
		}
	}
}

// What an earlier version gave up is tried again.
func TestCopiesGivenUpGoOn(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a.txt": "one"}})
	storage(t, w, "")
	w.make(`{"kind":"app","appId":"app_a"}`)
	w.copies(allSent(1))
	w.boot()
	_, err := w.st.DB.Exec(`UPDATE remote_copies SET status='failed', attempts=12`)
	must(t, err)
	w.s.launch(w.s.send)
	w.copies(allSent(1))
}

func TestDamagedHistoryBeginsAnew(t *testing.T) {
	for name, damage := range map[string]string{"empty": "", "half": `[{"id":"ti`} {
		w := newWorld(t)
		w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "1"}})
		must(t, w.s.changePlans(t.Context(), func(all map[string]momentPlan) { all["app_a"] = momentPlan{Days: 3} }))
		dir := filepath.Join(w.dir, momentsFolder, "app_a")
		must(t, os.MkdirAll(dir, 0o700))
		must(t, os.WriteFile(filepath.Join(dir, "state.json"), []byte(damage), 0o600))
		w.s.followOnce(t.Context())
		if sent := w.note.take(); len(sent) != 1 || sent[0].AppID != "app_a" {
			t.Errorf("%s: told %+v", name, sent)
		}
		if h, err := w.s.historyOf("app_a"); err != nil || len(h.stretches) != 0 {
			t.Errorf("%s: %v", name, err)
		}
		must(t, w.s.dropHistory("app_a"))
		if left, _ := os.ReadDir(filepath.Join(w.dir, momentsFolder)); len(left) != 0 {
			t.Errorf("%s: turned off, and %v stayed", name, left)
		}
	}
}

func TestRestoreNeverLeavesNoDatabase(t *testing.T) {
	_, raw := panelBackup(t, "")
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, dbName), []byte("old"), 0o600))
	must(t, os.WriteFile(filepath.Join(dir, keyName), []byte("old key"), 0o600))
	from := t.TempDir()
	m, err := New(Options{DataDir: from}).openPanel(t.Context(), strings.NewReader(string(raw)), from)
	must(t, err)
	steps := 0
	rename = func(a, b string) error {
		steps++
		err := os.Rename(a, b)
		for _, name := range []string{dbName, keyName} {
			if !exists(filepath.Join(dir, name)) {
				t.Errorf("step %d: a power cut now would leave no %s", steps, name)
			}
		}
		return err
	}
	defer func() { rename = os.Rename }()
	must(t, swap(m, from, dir, false, nil))
	if old, err := os.ReadFile(filepath.Join(dir, dbName+keptSuffix)); err != nil || string(old) != "old" {
		t.Errorf("%q, %v", old, err)
	}
	if steps == 0 {
		t.Error("nothing was replaced")
	}

	// When it goes wrong at the end, everything is as before.
	must(t, os.WriteFile(filepath.Join(from, dbName), []byte("newer"), 0o600))
	before, err := os.ReadFile(filepath.Join(dir, dbName))
	must(t, err)
	must(t, os.Remove(filepath.Join(dir, dbName+keptSuffix)))
	must(t, os.Remove(filepath.Join(dir, keyName+keptSuffix)))
	if err := swap(m, from, dir, false, nil); err == nil { // the key is not there any more
		t.Fatal("half a backup was accepted")
	}
	after, err := os.ReadFile(filepath.Join(dir, dbName))
	if err != nil || !slices.Equal(before, after) || exists(filepath.Join(dir, dbName+keptSuffix)) || !exists(filepath.Join(dir, keyName)) {
		t.Errorf("not undone: %v", err)
	}
}

func TestNewAppsAreInTheSchedule(t *testing.T) {
	w := newWorld(t)
	data := map[string]map[string]string{"data": {"a": "1"}}
	w.app("app_a", core.StateRunning, data)
	w.app("app_b", core.StateRunning, data)
	w.app("app_c", core.StateRunning, nil)
	c := w.clock()
	type answer struct {
		Schedule struct {
			All        bool
			Apps, Skip []string
		}
		Planned bool
		Left    []appName
	}
	look := func(who string) (a answer) {
		t.Helper()
		status, _, raw, _ := w.call(who, "GET", "/backups", "", false)
		if status != 200 {
			t.Fatalf("%d %s", status, raw)
		}
		must(t, json.Unmarshal(raw, &a))
		return a
	}
	if a := look("owner"); a.Planned || a.Schedule.All || len(a.Left) != 2 {
		t.Errorf("nobody chose anything: %+v", a)
	}
	// A plan from before knows nothing of new apps and stays as it was.
	w.ok("PUT", "/backups/schedule", `{"apps":["app_a"],"hour":3,"keep":5}`, nil)
	if a := look("owner"); !a.Planned || a.Schedule.All || len(a.Left) != 1 || a.Left[0].ID != "app_b" {
		t.Errorf("%+v", a)
	}
	w.ok("PUT", "/backups/schedule", `{"apps":["app_a"],"all":true,"skip":["app_b"],"hour":3,"keep":5}`, nil)
	w.app("app_d", core.StateRunning, data)
	w.app("app_e", core.StateRunning, data)
	_, err := w.st.DB.Exec(`UPDATE apps SET preview='{"of":"app_a","number":1}' WHERE id='app_e'`)
	must(t, err)
	a := look("owner")
	if !slices.Equal(a.Schedule.Apps, []string{"app_a", "app_d"}) || !slices.Equal(a.Schedule.Skip, []string{"app_b"}) || len(a.Left) != 1 {
		t.Errorf("%+v", a)
	}
	if a := look("keeper"); !slices.Equal(a.Schedule.Apps, []string{"app_a"}) || len(a.Schedule.Skip) != 0 || len(a.Left) != 0 {
		t.Errorf("somebody else sees %+v", a)
	}
	c.hours(16)
	if got := counted(w.idle()); !maps.Equal(got, map[string]int{"app_a done": 1, "app_d done": 1}) {
		t.Errorf("%v", got)
	}

	// Somebody who manages one app decides about that one only.
	if code, _, _, _ := w.call("keeper", "PUT", "/backups/schedule", `{"apps":["app_a"],"all":false,"hour":3,"keep":5}`, false); code != 403 {
		t.Errorf("it concerns every app: %d", code)
	}
	if code, _, raw, _ := w.call("keeper", "PUT", "/backups/schedule", `{"apps":[],"skip":["app_a"],"hour":3,"keep":5}`, false); code != 200 {
		t.Errorf("%d %s", code, raw)
	}
	if a := look("owner"); !slices.Equal(a.Schedule.Apps, []string{"app_d"}) || !a.Schedule.All || len(a.Schedule.Skip) != 2 {
		t.Errorf("%+v", a)
	}
}

// A project that stores nothing is asked every night and never named again as one without a backup.
func TestProjectThatStoresNothing(t *testing.T) {
	w := newWorld(t)
	d := w.project("app_a")
	c := w.clock()
	left := func() int {
		var a struct{ Left []appName }
		w.ok("GET", "/backups", "", &a)
		return len(a.Left)
	}
	w.ok("PUT", "/backups/schedule", `{"apps":[],"panel":true,"hour":3,"keep":5}`, nil)
	if left() != 1 {
		t.Error("nobody has looked yet")
	}
	c.hours(16)
	if left() != 0 || len(w.note.take()) != 0 {
		t.Error("people are bothered about an app that stores nothing")
	}
	d.stored = []string{"data"}
	c.hours(24)
	if left() != 1 {
		t.Error("it stores something now")
	}
	d.stored = nil
	w.ok("PUT", "/backups/schedule", `{"apps":[],"all":true,"panel":true,"hour":3,"keep":5}`, nil)
	c.hours(24)
	if got := counted(w.idle()); got["app_a done"]+got["app_a failed"] != 0 || len(w.note.take()) != 0 {
		t.Errorf("%v", got)
	}
}

func TestStorageThatIsStillEmpty(t *testing.T) {
	w := newWorld(t)
	app := w.app("app_a", core.StateRunning, map[string]map[string]string{"data": nil})
	delete(w.drv.vols, "app_a/data")
	w.s.daily(t.Context(), kindApp, app, schedule{Keep: 5})
	if n := len(w.idle().Items); n != 0 || len(w.note.take()) != 0 || w.desired("app_a") != core.StateRunning {
		t.Errorf("%d entries", n)
	}
	if v := w.make(`{"kind":"app","appId":"app_a"}`); v.Status != statusFailed { // somebody asked, so somebody gets an answer
		t.Errorf("%+v", v)
	}
}

func TestCopyIsReadFromTheStorage(t *testing.T) {
	w := newWorld(t)
	app := w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a.txt": "one"}})
	fake := storage(t, w, `,"try":true`)
	newest := func(until func(*tried) bool) copyView {
		return w.copies(func(all []copyView) bool { return allSent(len(all))(all) && len(all) > 0 && until(all[0].Tried) })[0]
	}
	w.s.daily(t.Context(), kindApp, app, schedule{Keep: 5})
	c := newest(func(v *tried) bool { return v != nil })
	if !c.Tried.OK || c.Tried.Text != textCopyOpened.TR {
		t.Fatalf("%+v", c.Tried)
	}
	w.s.daily(t.Context(), kindApp, app, schedule{Keep: 5})
	w.copies(allSent(2))
	if all := w.copies(allSent(2)); all[0].Tried != nil {
		t.Error("read again on the same day")
	}

	for name, raw := range fake.Files() {
		raw = bytes.Clone(raw)
		raw[len(raw)/2] ^= 1
		fake.Set(name, raw)
	}
	w.ok("POST", "/backups/remote/copies/"+c.ID+"/try", "", nil)
	all := w.copies(func(all []copyView) bool { return all[1].Tried.Bad })
	if sent := w.note.take(); all[1].Tried.OK || len(sent) != 1 || sent[0].AppID != "app_a" {
		t.Errorf("%+v, told %+v", all[1].Tried, sent)
	}
	if n := len(w.files()); n != 2 {
		t.Errorf("%d files lie here", n)
	}
	if code, _, _, _ := w.call("keeper", "POST", "/backups/remote/copies/"+c.ID+"/try", "", true); code != 403 {
		t.Errorf("somebody else: %d", code)
	}
}

func TestManyCopiesOnOneDayLeaveTheOtherDays(t *testing.T) {
	noon := time.Date(2026, 3, 20, 12, 0, 0, 0, time.Local)
	at := func(daysAgo, minutes int) int64 {
		return noon.AddDate(0, 0, -daysAgo).Add(-time.Duration(minutes) * time.Minute).UnixMilli()
	}
	var busy []int64 // ten versions today, one copy on each of the nine days before
	for i := range 10 {
		busy = append(busy, at(0, i))
	}
	for i := 1; i < 10; i++ {
		busy = append(busy, at(i, 0))
	}
	self := func(v int64) int64 { return v }
	for name, c := range map[string]struct {
		all  []int64
		keep int
		stay []int64
	}{
		"a busy day":    {busy, 7, append([]int64{at(0, 0), at(0, 1), at(0, 2)}, busy[10:14]...)},
		"one a day":     {busy[10:], 7, busy[10:17]},
		"only the last": {busy, 1, busy[:1]},
		"room for all":  {busy[:6], 7, busy[:6]},
		"one long day":  {busy[:10], 7, busy[:7]},
		"nothing":       {nil, 7, nil},
	} {
		gone := surplus(c.all, c.keep, minSafety, self)
		var stay []int64
		for _, v := range c.all {
			if !slices.Contains(gone, v) {
				stay = append(stay, v)
			}
		}
		if !slices.Equal(stay, c.stay) {
			t.Errorf("%s: %d stay, want %d", name, len(stay), len(c.stay))
		}
	}
}
