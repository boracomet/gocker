package backup

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/s3/s3test"
)

// ownDatabase makes the database of an app one that somebody started from the image.
func (w *world) ownDatabase(holds map[string]string) core.App {
	w.t.Helper()
	app := w.database("", holds)
	_, err := w.st.DB.Exec(`UPDATE apps SET image='postgres:16' WHERE id=?`, app.ID)
	must(w.t, err)
	_, err = w.st.DB.Exec(`UPDATE app_volumes SET path='/var/lib/postgresql/data' WHERE app_id=?`, app.ID)
	must(w.t, err)
	return app
}

// It is written out while it runs, so whoever writes to it has to be stopped before.
func TestDatabaseFromAnImageMovesLast(t *testing.T) {
	w := newWorld(t)
	w.ownDatabase(nil)
	w.app("app_web", core.StateRunning, nil)
	apps, _, _, err := w.s.ours(t.Context())
	if err != nil || len(apps) != 2 || apps[1].ID != "app_a" {
		t.Errorf("%+v, %v", apps, err)
	}
}

func TestDumpGoesBackAfterAnotherFolderWasAdded(t *testing.T) {
	w := newWorld(t)
	holds := map[string]string{"roles": "CREATE ROLE x", "app": "v1"}
	w.ownDatabase(holds)
	made := w.make(`{"kind":"app","appId":"app_a"}`)
	_, err := w.st.DB.Exec(`INSERT INTO app_volumes (app_id, name, path) VALUES ('app_a', 'extra', '/extra')`)
	must(t, err)
	holds["app"] = "v2"
	w.ok("POST", "/backups/"+made.ID+"/restore", `{}`, nil)
	if v := w.idle().Items; holds["app"] != "v1" {
		t.Errorf("not put back: %+v", v)
	}
}

// Without a password in the variables, the one in the backup is the right one.
func TestNoEmptyPasswordForTheDatabase(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("no sh here")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	must(t, os.WriteFile(filepath.Join(dir, "psql"), []byte("#!/bin/sh\ncat >> '"+log+"'\n"), 0o700))
	for pass, want := range map[string]bool{"": false, "x": true} {
		must(t, os.WriteFile(log, nil, 0o600))
		cmd := exec.Command(sh, "-c", engines["postgresql"].load(pgRoles))
		cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "GOCKER_SIZE=0", "POSTGRES_PASSWORD=" + pass}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		if raw, _ := os.ReadFile(log); strings.Contains(string(raw), "PASSWORD") != want {
			t.Errorf("password %q: %s", pass, raw)
		}
	}
}

// Storage that was full yesterday and is gone today is the very moment to say something.
func TestStorageThatVanished(t *testing.T) {
	w := newWorld(t)
	app := w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "1"}})
	w.s.daily(t.Context(), kindApp, app, schedule{Keep: 5})
	delete(w.drv.vols, "app_a/data")
	w.s.daily(t.Context(), kindApp, app, schedule{Keep: 5})
	if got := counted(w.idle()); got["app_a failed"] != 1 || len(w.note.take()) != 1 {
		t.Errorf("%v", got)
	}
}

// An update by itself needs a copy of what is stored, and storage that is gone must stop it.
func TestCopyBeforeAnUpdate(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "1"}})
	w.app("app_b", core.StateRunning, map[string]map[string]string{"data": {"b": "1"}})
	delete(w.drv.vols, "app_b/data") // it never wrote anything
	for id, stored := range map[string]bool{"app_a": true, "app_b": false} {
		if saved, err := w.s.BeforeUpdate(t.Context(), id); err != nil || (saved != "") != stored {
			t.Errorf("%s: %q %v", id, saved, err)
		}
	}
	if got := counted(w.idle()); got["app_a done"] != 1 || len(w.note.take()) != 0 {
		t.Errorf("%v", got)
	}
	delete(w.drv.vols, "app_a/data")
	if _, err := w.s.BeforeUpdate(t.Context(), "app_a"); err == nil || len(w.note.take()) != 1 {
		t.Errorf("the update goes on without the data: %v", err)
	}
}

// When the newer version did not work, what it changed goes away and the copy from before comes back.
func TestCopyComesBackAfterAnUpdate(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "1"}})
	saved, err := w.s.BeforeUpdate(t.Context(), "app_a")
	must(t, err)
	w.drv.vols["app_a/data"] = map[string]string{"a": "changed", "b": "new"}
	must(t, w.s.AfterUpdate(t.Context(), saved, "app_a", "user_1"))
	if got := w.drv.vols["app_a/data"]; len(got) != 1 || got["a"] != "1" {
		t.Errorf("%v", got)
	}
	if got := counted(w.idle()); got["app_a done"] != 2 || len(w.note.take()) != 0 { // the second is what the newer version left
		t.Errorf("%v", got)
	}
	if err := w.s.AfterUpdate(t.Context(), "bak_gone", "app_a", "user_1"); err == nil || len(w.note.take()) != 1 {
		t.Errorf("a copy that is gone: %v", err)
	}
}

// One file that the storage always refuses with an error of its own must not hold the others up for ever.
func TestOneBadCopyHoldsNobodyUp(t *testing.T) {
	w := newWorld(t)
	for _, id := range []string{"app_a", "app_b", "app_c"} {
		w.app(id, core.StateRunning, map[string]map[string]string{"data": {"a.txt": id}})
	}
	fake := s3test.New("backups", "key", "secret")
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "-app-a-") {
			rw.WriteHeader(http.StatusBadGateway)
			return
		}
		fake.ServeHTTP(rw, r)
	}))
	t.Cleanup(srv.Close)
	w.ok("PUT", "/backups/remote", `{"endpoint":"`+srv.URL+`","bucket":"backups","apps":true,"keep":2,`+storageKeys+`}`, nil)
	now := time.Now()
	w.s.now = func() time.Time { return now }
	for _, id := range []string{"app_a", "app_b", "app_c"} {
		w.make(`{"kind":"app","appId":"` + id + `"}`)
		now = now.Add(time.Second)
	}
	for range 24 * 3 {
		w.s.sendDue(t.Context())
		now = now.Add(time.Hour)
	}
	for _, c := range w.copies(func(all []copyView) bool { return len(all) == 3 }) {
		if (c.AppName == "Name of app_a") == (c.Status == sentDone) {
			t.Errorf("%s: %s %s", c.AppName, c.Status, c.Error)
		}
	}
	if n := len(w.note.take()); n != 1 {
		t.Errorf("told people %d times", n)
	}
	// Nor does a restart make it news again.
	w.s.outages = nil
	for range 24 * 3 {
		w.s.sendDue(t.Context())
		now = now.Add(time.Hour)
	}
	if n := len(w.note.take()); n != 0 {
		t.Errorf("told people %d times more", n)
	}
}

func TestFileThatCannotBeOpenedIsNoOutage(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a.txt": "one"}})
	storage(t, w, "")
	w.boot() // ends the loop that sends
	made := w.make(`{"kind":"app","appId":"app_a"}`)
	r, err := w.s.record(t.Context(), made.ID)
	must(t, err)
	name := filepath.Join(w.s.folder, r.File)
	must(t, os.Remove(name))
	if err := os.Symlink(filepath.Join(t.TempDir(), "elsewhere"), name); err != nil {
		t.Skip(err)
	}
	w.s.sendDue(t.Context())
	if all := w.copies(func(all []copyView) bool { return len(all) == 1 }); all[0].Error != errUnreadable.Message.TR {
		t.Errorf("%+v", all[0])
	}
}

func TestSetAsideHistoryIsNotKeptForEver(t *testing.T) {
	w := newWorld(t)
	h, err := w.s.historyOf("app_a")
	must(t, err)
	must(t, os.MkdirAll(h.dir, 0o700))
	must(t, h.putAside(errPlain))
	now := time.Now()
	must(t, h.prune(now.Add(-time.Hour)))
	if !exists(h.dir + brokenEnd) {
		t.Error("gone at once")
	}
	must(t, h.prune(now.Add(time.Hour)))
	if exists(h.dir + brokenEnd) {
		t.Error("it stays for ever")
	}
}

func TestScheduleKeepsWhatIsLeftOut(t *testing.T) {
	w := newWorld(t)
	data := map[string]map[string]string{"data": {"a": "1"}}
	for _, id := range []string{"app_a", "app_b", "app_c"} {
		w.app(id, core.StateRunning, data)
	}
	_, err := w.st.DB.Exec(`UPDATE apps SET current_id='' WHERE id='app_c'`)
	must(t, err)
	var a struct {
		Schedule struct{ Apps, Skip []string }
		Left     []appName
	}
	w.ok("PUT", "/backups/schedule", `{"apps":["app_a"],"all":true,"skip":["app_b","app_c"],"hour":3,"keep":5}`, nil)
	w.ok("PUT", "/backups/schedule", `{"apps":["app_a"],"hour":4,"keep":5}`, nil)
	w.ok("GET", "/backups", "", &a)
	if !slices.Equal(a.Schedule.Apps, []string{"app_a"}) || !slices.Equal(a.Schedule.Skip, []string{"app_b", "app_c"}) {
		t.Errorf("%+v", a)
	}
	if len(a.Left) != 1 || a.Left[0].ID != "app_b" { // app_c never ran
		t.Errorf("left: %+v", a.Left)
	}
	w.ok("PUT", "/backups/schedule", `{"apps":["app_a","app_b"],"hour":4,"keep":5}`, nil)
	w.ok("GET", "/backups", "", &a)
	if !slices.Equal(a.Schedule.Apps, []string{"app_a", "app_b"}) || !slices.Equal(a.Schedule.Skip, []string{"app_c"}) {
		t.Errorf("chosen by name: %+v", a)
	}
}
