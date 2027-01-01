package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func TestPermissions(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateStopped, map[string]map[string]string{"data": {"a": "1"}})
	w.app("app_b", core.StateStopped, map[string]map[string]string{"data": {"a": "1"}})
	a, b := w.make(`{"kind":"app","appId":"app_a"}`), w.make(`{"kind":"app","appId":"app_b"}`)
	for _, c := range []struct {
		who, method, path, body string
		confirmed               bool
		status                  int
		code                    string
	}{
		{"dev", "GET", "/backups", "", true, 403, "forbidden"},
		{"dev", "POST", "/backups", `{"kind":"panel"}`, true, 403, "forbidden"},
		{"dev", "PUT", "/backups/schedule", `{}`, true, 403, "forbidden"},
		{"dev", "GET", "/backups/" + a.ID + "/download", "", true, 403, "forbidden"},
		{"dev", "POST", "/backups/" + a.ID + "/restore", "", true, 403, "forbidden"},
		{"dev", "DELETE", "/backups/" + a.ID, "", true, 403, "forbidden"},
		{"owner", "GET", "/backups/" + a.ID + "/download", "", false, 403, "confirm_required"},
		{"owner", "POST", "/backups/" + a.ID + "/restore", "", false, 403, "confirm_required"},
		{"owner", "DELETE", "/backups/" + a.ID, "", false, 403, "confirm_required"},
		// keeper may manage backups but manages only app_a.
		{"keeper", "GET", "/backups/" + b.ID + "/download", "", true, 404, "not_found"},
		{"keeper", "POST", "/backups/" + b.ID + "/restore", "", true, 404, "not_found"},
		{"keeper", "DELETE", "/backups/" + b.ID, "", true, 404, "not_found"},
		{"keeper", "POST", "/backups", `{"kind":"app","appId":"app_b"}`, false, 404, "not_found"},
		{"keeper", "GET", "/backups/" + a.ID + "/download", "", true, 200, ""},
	} {
		if status, code, raw, _ := w.call(c.who, c.method, c.path, c.body, c.confirmed); status != c.status || code != c.code {
			t.Errorf("%s %s %s: %d %.100s", c.who, c.method, c.path, status, raw)
		}
	}
	_, _, raw, _ := w.call("keeper", "GET", "/backups", "", false)
	var l listing
	must(t, json.Unmarshal(raw, &l))
	if len(l.Items) != 1 || l.Items[0].AppID != "app_a" || bytes.Contains(raw, []byte("app_b")) {
		t.Errorf("the list leaks: %s", raw)
	}

	// Without the rule nothing that needs it works.
	w.s.o.Confirm = nil
	if New(w.s.o).o.Confirm == nil {
		t.Error("no confirm rule must mean refused")
	}
}

func TestDownloadAndDelete(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateStopped, two())
	v := w.make(`{"kind":"app","appId":"app_a"}`)
	status, _, raw, h := w.call("owner", "GET", "/backups/"+v.ID+"/download", "", true)
	if status != http.StatusOK || int64(len(raw)) != v.Size || h.Get("Content-Disposition") != `attachment; filename="`+fileOf(w, v.ID)+`"` || h.Get("Content-Type") != "application/gzip" {
		t.Fatalf("%d, %d bytes, %v", status, len(raw), h)
	}
	m, err := unpack(t.Context(), bytes.NewReader(raw), kindApp, nil, func(f manifestFile, r io.Reader) error {
		got, err := io.ReadAll(r)
		if !bytes.Equal(got, tarOf(two()[f.Volume])) {
			t.Errorf("%s differs", f.Name)
		}
		return err
	})
	if err != nil || len(m.Files) != 2 || m.App.Slug != "app-a" {
		t.Fatalf("%+v, %v", m, err)
	}

	// A file name from a damaged database leads nowhere.
	outside := filepath.Join(w.dir, "outside")
	must(t, os.WriteFile(outside, []byte("private"), 0o600))
	good := fileOf(w, v.ID)
	_, err = w.st.DB.Exec(`UPDATE backups SET file='../outside'`)
	must(t, err)
	if status, _, raw, _ := w.call("owner", "GET", "/backups/"+v.ID+"/download", "", true); status == http.StatusOK {
		t.Errorf("read a file outside the folder: %s", raw)
	}
	w.ok("DELETE", "/backups/"+v.ID, "", nil)
	if !exists(outside) {
		t.Error("deleted a file outside the folder")
	}

	v = w.make(`{"kind":"panel"}`)
	must(t, os.Remove(filepath.Join(w.dir, "backups", good)))
	w.ok("DELETE", "/backups/"+v.ID, "", nil)
	if files := w.files(); len(files) != 0 {
		t.Errorf("left: %v", files)
	}
	var n int
	must(t, w.st.DB.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action IN ('backup.create','backup.download','backup.delete')`).Scan(&n))
	if n != 5 { // two of each, and the refused download left no trace
		t.Errorf("%d entries in the activity list", n)
	}
}

func TestInput(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateStopped, map[string]map[string]string{"data": nil})
	w.app("app_none", core.StateStopped, nil)
	gone := w.app("app_gone", core.StateStopped, map[string]map[string]string{"data": nil})
	other := w.app("app_other", core.StateStopped, nil)
	other.ID, other.Slug, other.Driver, other.CurrentID = "app_proc", "proc", core.DriverProcess, ""
	must(t, w.st.CreateApp(t.Context(), other, nil, []core.Volume{{Name: "data", Path: "/data"}}))
	for body, want := range map[string]string{
		`{"kind":"disk"}`:                                     "bad_kind",
		`{"kind":"panel","appId":"app_a"}`:                    "bad_kind",
		`{"kind":"app"}`:                                      "not_found",
		`{"kind":"app","appId":"app_none"}`:                   "no_storage",
		`{"kind":"app","appId":"app_proc"}`:                   "driver_unavailable",
		`{"kind":"app","appId":"app_a","file":"/etc/passwd"}`: "bad_json",
	} {
		if _, code, _, _ := w.call("owner", "POST", "/backups", body, false); code != want {
			t.Errorf("%s: %s, want %s", body, code, want)
		}
	}
	for body, want := range map[string]string{
		`{"panel":true,"apps":[],"keep":7}`:                    "bad_hour",
		`{"panel":true,"apps":[],"hour":24,"keep":7}`:          "bad_hour",
		`{"panel":true,"apps":[],"hour":3,"keep":0}`:           "bad_keep",
		`{"panel":true,"apps":[],"hour":3,"every":5,"keep":7}`: "bad_every",
		`{"panel":true,"apps":[],"hour":3,"keep":61}`:          "bad_keep",
		`{"panel":true,"apps":["app_none"],"hour":3,"keep":7}`: "no_storage",
	} {
		if _, code, _, _ := w.call("owner", "PUT", "/backups/schedule", body, false); code != want {
			t.Errorf("%s: %s, want %s", body, code, want)
		}
	}
	w.ok("PUT", "/backups/schedule", `{"panel":true,"apps":["app_a","app_gone","app_a","app_never"],"hour":4,"keep":2}`, nil)
	must(t, w.st.DeleteApp(t.Context(), gone.ID))
	if p := w.idle().Schedule; !p.Panel || p.Hour != 4 || p.Keep != 2 || !slices.Equal(p.Apps, []string{"app_a"}) {
		t.Errorf("schedule: %+v", p)
	}
	// Somebody who cannot see an app keeps it in the schedule, but cannot add one.
	w.people["keeper"].Grants = nil
	if status, _, raw, _ := w.call("keeper", "PUT", "/backups/schedule", `{"panel":true,"apps":["app_a"],"hour":4,"keep":2}`, false); status != http.StatusOK || bytes.Contains(raw, []byte("app_a")) {
		t.Errorf("%d %s", status, raw)
	}
	if p := w.idle().Schedule; !slices.Equal(p.Apps, []string{"app_a"}) {
		t.Errorf("somebody else took the app out of the schedule: %v", p.Apps)
	}
	for _, body := range []string{`{"panel":false,"apps":[],"hour":4,"keep":2}`, `{"panel":true,"apps":[],"hour":5,"keep":2}`, `{"panel":true,"apps":[],"hour":4,"every":1,"keep":2}`, `{"panel":true,"apps":[],"hour":4,"keep":1}`} {
		if status, code, _, _ := w.call("keeper", "PUT", "/backups/schedule", body, false); status != http.StatusForbidden || code != "forbidden" {
			t.Errorf("%s: %d %s", body, status, code)
		}
	}
	w.ok("PUT", "/backups/schedule", `{"panel":false,"apps":[],"hour":4,"keep":2}`, nil)
	if status, _, _, _ := w.call("keeper", "PUT", "/backups/schedule", `{"panel":false,"apps":["app_a"],"hour":4,"keep":2}`, false); status != http.StatusNotFound {
		t.Errorf("added an app they cannot see: %d", status)
	}
}

func TestSeveralAtOnce(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateStopped, map[string]map[string]string{"data": {"a": "1"}})
	w.app("app_b", core.StateStopped, map[string]map[string]string{"data": {"b": "2"}})
	w.app("app_none", core.StateStopped, nil)
	for body, want := range map[string]string{
		`{"apps":["app_a","app_none"]}`:               "no_storage",
		`{"apps":["app_a","app_never"]}`:              "not_found",
		`{"kind":"panel","apps":["app_a"]}`:           "bad_kind",
		`{"appId":"app_b","panel":true}`:              "bad_kind",
		`{"panel":false,"apps":[]}`:                   "bad_kind",
		`{"kind":"app","appId":"app_a","panel":true}`: "bad_kind",
	} {
		if _, code, raw, _ := w.call("owner", "POST", "/backups", body, false); code != want {
			t.Errorf("%s: %s, want %s", body, code, want)
		} else if want == "no_storage" && !bytes.Contains(raw, []byte("app_none: ")) && !bytes.Contains(raw, []byte("none: ")) {
			t.Errorf("the answer does not name the app: %s", raw)
		}
	}
	if status, code, _, _ := w.call("keeper", "POST", "/backups", `{"apps":["app_a","app_b"]}`, false); code != "not_found" {
		t.Errorf("an app of somebody else: %d %s", status, code)
	}
	if status, code, _, _ := w.call("keeper", "POST", "/backups", `{"panel":true,"apps":["app_a"]}`, false); code != "not_found" {
		t.Errorf("the panel for somebody who may not have it: %d %s", status, code)
	}
	if l := w.idle(); len(l.Items) != 0 {
		t.Fatalf("something was made although the request was refused: %+v", l.Items)
	}

	reading, goOn := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w.drv.onRead = func(context.Context, string) (io.ReadCloser, error) {
		once.Do(func() { close(reading) })
		<-goOn
		return io.NopCloser(bytes.NewReader(tarOf(nil))), nil
	}
	var a struct{ Items []view }
	w.ok("POST", "/backups", `{"panel":true,"apps":["app_a","app_b","app_a"]}`, &a)
	if len(a.Items) != 3 || a.Items[0].Kind != kindPanel || a.Items[1].AppID != "app_a" || a.Items[2].AppID != "app_b" {
		t.Fatalf("%+v", a.Items)
	}
	<-reading
	if _, code, _, _ := w.call("owner", "POST", "/backups", `{"kind":"panel"}`, false); code != "backup_busy" {
		t.Errorf("a second request meanwhile: %s", code)
	}
	if _, code, _, _ := w.call("owner", "DELETE", "/backups/"+a.Items[2].ID, "", true); code != "backup_in_use" {
		t.Errorf("one that waits was deleted: %s", code)
	}
	close(goOn)
	l := w.idle()
	if len(l.Items) != 3 {
		t.Fatalf("%+v", l.Items)
	}
	for _, v := range l.Items {
		if v.Status != statusDone {
			t.Errorf("%+v", v)
		}
	}
	if _, code, _, _ := w.call("owner", "DELETE", "/backups/"+a.Items[1].ID, "", true); code != "" {
		t.Errorf("still held afterwards: %s", code)
	}

	// One that fails does not keep the next one from being made.
	n := 0
	w.drv.onRead = func(context.Context, string) (io.ReadCloser, error) {
		if n++; n == 1 {
			return nil, errors.New("the disk is broken")
		}
		return io.NopCloser(bytes.NewReader(tarOf(nil))), nil
	}
	w.ok("POST", "/backups", `{"apps":["app_a","app_b"]}`, &a)
	if x, y := w.item(a.Items[0].ID), w.item(a.Items[1].ID); x.Status != statusFailed || y.Status != statusDone {
		t.Errorf("%s, then %s", x.Status, y.Status)
	}
}

func TestOneAtATime(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "1"}})
	old := w.make(`{"kind":"app","appId":"app_a"}`)
	reading, goOn := make(chan struct{}), make(chan struct{})
	w.drv.onRead = func(context.Context, string) (io.ReadCloser, error) {
		close(reading)
		<-goOn
		return io.NopCloser(bytes.NewReader(tarOf(nil))), nil
	}
	w.ok("POST", "/backups/"+old.ID+"/restore", "", nil)
	<-reading
	for _, c := range []struct{ method, path, body, want string }{
		{"POST", "/backups", `{"kind":"panel"}`, "backup_busy"},
		{"POST", "/backups/" + old.ID + "/restore", "", "backup_busy"},
		{"DELETE", "/backups/" + old.ID, "", "backup_in_use"},
	} {
		if _, code, _, _ := w.call("owner", c.method, c.path, c.body, true); code != c.want {
			t.Errorf("%s %s: %s", c.method, c.path, code)
		}
	}
	var l listing
	w.ok("GET", "/backups", "", &l)
	if len(l.Items) != 2 || l.Items[0].Status != statusRunning || l.Items[1].Status != statusRunning {
		t.Errorf("the page cannot see that a restore is running: %+v", l.Items)
	}
	close(goOn)
	if l := w.idle(); l.Items[0].Status != statusDone || l.Items[1].Status != statusDone {
		t.Errorf("afterwards: %+v", l.Items)
	}
}

func TestNoSpace(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": strings.Repeat("x", 1000)}})
	looks := 0
	w.s.free = func(string) (uint64, error) { looks++; return reserve - 1, nil }
	for _, body := range []string{`{"kind":"panel"}`, `{"kind":"app","appId":"app_a"}`} {
		if v := w.make(body); v.Status != statusFailed || !strings.Contains(v.Error, "yeterli boş alan yok") {
			t.Errorf("%+v", v)
		}
	}
	if did := w.dep.did(); did != "" {
		t.Errorf("the app was touched although there is no space: %s", did)
	}
	// The disk fills up while the copy is written.
	looks = 0
	w.s.free = func(string) (uint64, error) {
		if looks++; looks > 1 {
			return 10 << 20, nil
		}
		return 1 << 40, nil
	}
	if v := w.make(`{"kind":"app","appId":"app_a"}`); v.Status != statusFailed || w.desired("app_a") != core.StateRunning || len(w.files()) != 0 {
		t.Errorf("%+v, %v", v, w.files())
	}
}

// Gocker ends in the middle of a job, politely or not. Its next start must bring the app back.
func TestInterrupted(t *testing.T) {
	run := func(w *world) {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); w.s.Run(ctx) }()
		must(t, w.s.take(ctx)) // the clean-up is over, or has not begun and then waits for us
		w.s.give()
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
			left, err := w.s.records(ctx, `WHERE status='running'`)
			must(t, err)
			if len(w.notes()) == 0 && len(left) == 0 {
				break
			}
		}
		must(t, w.s.take(ctx))
		w.s.give()
		cancel()
		<-done
	}

	t.Run("polite", func(t *testing.T) {
		w := newWorld(t)
		w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "1"}})
		reading := make(chan struct{})
		w.drv.onRead = func(ctx context.Context, _ string) (io.ReadCloser, error) {
			close(reading)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		w.ok("POST", "/backups", `{"kind":"app","appId":"app_a"}`, nil)
		<-reading
		w.boot() // ends the job first
		if w.desired("app_a") != core.StateRunning || len(w.note.take()) != 0 {
			t.Error("the app stayed stopped, or people were told while Gocker was stopping")
		}
		run(w)
		w.boot()
		if l := w.idle(); len(l.Items) != 1 || l.Items[0].Status != statusFailed || l.Items[0].Error != textInterrupted.TR || len(w.note.take()) != 1 {
			t.Errorf("%+v", l.Items)
		}
	})

	t.Run("crash during a backup", func(t *testing.T) {
		w := newWorld(t)
		w.app("app_a", core.StateStopped, nil)
		_, end, err := w.s.begin(t.Context(), kindPanel, core.App{}, "", "")
		must(t, err)
		end()
		must(t, os.MkdirAll(filepath.Join(w.dir, "backups", workPrefix+"bak_x", "deep"), 0o700))
		must(t, os.MkdirAll(filepath.Join(w.dir, restorePrefix+"1"), 0o700))
		must(t, w.s.keep(t.Context(), settingPaused+"app_a", paused{Start: true, At: core.Now()}))
		w.dep.startErr = []error{errPlain, busyDeploying(), errPlain} // Docker is still starting
		w.s.tm.bootLimit = 5 * time.Second
		run(w)
		if w.desired("app_a") != core.StateRunning || len(w.files()) != 0 || exists(filepath.Join(w.dir, restorePrefix+"1")) {
			t.Errorf("app %s, files %v", w.desired("app_a"), w.files())
		}
	})

	t.Run("crash while data was put back", func(t *testing.T) {
		w := newWorld(t)
		w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "before"}})
		first, safety := w.make(`{"kind":"app","appId":"app_a"}`), w.make(`{"kind":"app","appId":"app_a"}`)
		must(t, w.st.SetAppDesired(t.Context(), "app_a", core.StateStopped))
		w.drv.set("app_a", "data", map[string]string{"half": "written"})
		must(t, w.s.keep(t.Context(), settingPaused+"app_a", paused{Start: true, At: core.Now(), Backup: first.ID, Writing: true, Undo: safety.ID}))
		run(w)
		if got := w.drv.content("app_a", "data"); !maps.Equal(got, map[string]string{"a": "before"}) || w.desired("app_a") != core.StateRunning {
			t.Errorf("data %v, app %s", got, w.desired("app_a"))
		}
		if v := w.item(first.ID); v.Error != textRestoreUndone.TR {
			t.Errorf("the page says %q", v.Error)
		}

		// When that is not possible, the app is left alone and somebody is told.
		must(t, w.st.SetAppDesired(t.Context(), "app_a", core.StateStopped))
		must(t, w.s.keep(t.Context(), settingPaused+"app_a", paused{Start: true, At: core.Now(), Backup: first.ID, Writing: true, Undo: "bak_deleted"}))
		w.note.take()
		w.boot()
		run(w)
		if sent := w.note.take(); len(sent) != 1 || sent[0].Severity != core.SeverityCritical || w.desired("app_a") != core.StateStopped {
			t.Errorf("app %s, told %+v", w.desired("app_a"), sent)
		}
		if v := w.item(first.ID); !strings.HasPrefix(v.Error, errHalfBack.Message.TR) {
			t.Errorf("the page says %q", v.Error)
		}
	})
}

func TestClosing(t *testing.T) {
	w := newWorld(t)
	w.s.close()
	if status, code, _, _ := w.call("owner", "POST", "/backups", `{"kind":"panel"}`, true); status != http.StatusServiceUnavailable || code != "shutting_down" {
		t.Errorf("%d %s", status, code)
	}
	if left, err := w.s.records(t.Context(), ``); err != nil || len(left) != 0 || !w.s.tryTake() {
		t.Errorf("left %v, %v", left, err)
	}
}

func TestDecide(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip("no time zones on this machine")
	}
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, berlin)
		must(t, err)
		return v
	}
	for name, c := range map[string]struct {
		now, since, last, slot string // last: when it ran, slot: the planned time that is dealt with
		hour                   int
		want                   decision
	}{
		"first time":                       {now: "2026-05-02 03:00", since: "2026-05-01 12:00", hour: 3, want: run},
		"turned on after the hour":         {now: "2026-05-01 15:00", since: "2026-05-01 14:59", hour: 3, want: wait},
		"before the hour":                  {now: "2026-05-02 02:59", since: "2026-05-01 12:00", hour: 3, want: wait},
		"an hour later":                    {now: "2026-05-02 04:00", since: "2026-05-01 12:00", last: "2026-05-02 03:00", slot: "2026-05-02 03:00", hour: 3, want: wait},
		"next day":                         {now: "2026-05-03 03:00", since: "2026-05-01 12:00", last: "2026-05-02 03:00", slot: "2026-05-02 03:00", hour: 3, want: run},
		"slept until morning":              {now: "2026-05-03 08:10", since: "2026-05-01 12:00", last: "2026-05-02 03:00", slot: "2026-05-02 03:00", hour: 3, want: run},
		"slept over midnight":              {now: "2026-05-03 08:10", since: "2026-05-01 12:00", last: "2026-05-01 23:00", slot: "2026-05-01 23:00", hour: 23, want: run},
		"made up for this morning":         {now: "2026-05-03 23:00", since: "2026-05-01 12:00", last: "2026-05-03 08:10", slot: "2026-05-02 23:00", hour: 23, want: skip},
		"and not at midnight either":       {now: "2026-05-04 00:00", since: "2026-05-01 12:00", last: "2026-05-03 08:10", slot: "2026-05-03 23:00", hour: 23, want: wait},
		"always asleep at that hour":       {now: "2026-05-04 08:00", since: "2026-05-01 12:00", last: "2026-05-03 08:10", slot: "2026-05-02 23:00", hour: 23, want: run},
		"hour moved to later on that day":  {now: "2026-05-02 20:00", since: "2026-05-02 10:00", last: "2026-05-02 03:00", slot: "2026-05-02 03:00", hour: 20, want: skip},
		"clock was years ahead":            {now: "2026-05-02 03:00", since: "2026-05-01 12:00", last: "2031-01-01 03:00", slot: "2031-01-01 03:00", hour: 3, want: run},
		"hour that summer time leaves out": {now: "2026-03-29 03:00", since: "2026-03-01 12:00", last: "2026-03-28 02:00", slot: "2026-03-28 02:00", hour: 2, want: run},
		"hour that comes twice":            {now: "2026-10-25 03:00", since: "2026-10-01 12:00", last: "2026-10-25 02:00", slot: "2026-10-25 02:00", hour: 2, want: wait},
	} {
		var last lastRun
		if c.last != "" {
			last = lastRun{At: at(c.last).UnixMilli(), Slot: at(c.slot).UnixMilli()}
		}
		if _, got := decide(at(c.now), c.hour, wholeDay, at(c.since).UnixMilli(), last); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	kolkata := time.FixedZone("", 5*3600+1800)
	if d := untilNextHour(time.Date(2026, 5, 1, 2, 59, 0, 0, kolkata)); d != 61*time.Second {
		t.Errorf("waits %v", d)
	}
	if d := untilNextHour(time.Date(2026, 5, 1, 2, 0, 0, 0, kolkata)); d != time.Hour {
		t.Errorf("waits %v", d)
	}
}

func TestSchedule(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "1"}})
	w.app("app_b", core.StateRunning, map[string]map[string]string{"data": {"a": "1"}})
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.Local)
	w.s.now = func() time.Time { return now }
	w.ok("PUT", "/backups/schedule", `{"panel":true,"apps":["app_a","app_b"],"hour":3,"keep":2}`, nil)
	w.s.tick(t.Context())
	if n := len(w.files()); n != 0 {
		t.Fatalf("an app was stopped in the middle of the day: %d files", n)
	}
	for day := 2; day <= 5; day++ {
		for hour := range 24 { // Gocker looks every hour
			now = time.Date(2026, 5, day, hour, 0, 1, 0, time.Local)
			if day == 4 {
				w.drv.onRead = func(_ context.Context, _ string) (io.ReadCloser, error) { return nil, errPlain }
			}
			w.s.tick(t.Context())
			w.drv.onRead = nil
			if hour == 2 && day == 2 && len(w.files()) != 0 {
				t.Error("too early")
			}
		}
	}
	count := map[string]int{}
	for _, v := range w.idle().Items {
		count[v.Kind+v.AppID+v.Status]++
		if v.Status == statusDone && v.Kind == kindApp && time.UnixMilli(v.CreatedAt).Day() < 3 {
			t.Error("an older backup was kept instead of a newer one")
		}
	}
	want := map[string]int{"paneldone": 2, "appapp_adone": 2, "appapp_afailed": 1, "appapp_bdone": 2, "appapp_bfailed": 1}
	if !maps.Equal(count, want) || len(w.files()) != 6 {
		t.Errorf("%v, %d files", count, len(w.files()))
	}
	if n := strings.Count(w.dep.did(), "stop"); n != 8 {
		t.Errorf("apps were stopped %d times in 4 days", n)
	}
	if n := len(w.note.take()); n != 2 {
		t.Errorf("told people %d times", n)
	}
}

func TestDecideSeveralADay(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip("no time zones on this machine")
	}
	for _, c := range []struct {
		day         string
		hour, every int
		want        []int // the hours at which it runs when Gocker looks every hour
	}{
		{"2026-05-02", 3, 24, []int{3}},
		{"2026-05-02", 3, 12, []int{3, 15}},
		{"2026-05-02", 15, 12, []int{3, 15}},
		{"2026-05-02", 23, 6, []int{5, 11, 17, 23}},
		{"2026-05-02", 1, 3, []int{1, 4, 7, 10, 13, 16, 19, 22}},
		{"2026-03-29", 2, 6, []int{3, 8, 14, 20}}, // there is no two o'clock
		{"2026-10-25", 2, 6, []int{2, 8, 14, 20}}, // there are two of them
		{"2026-10-25", 0, 2, []int{0, 2, 4, 6, 8, 10, 12, 14, 16, 18, 20, 22}},
	} {
		from, err := time.ParseInLocation(time.DateOnly, c.day, berlin)
		must(t, err)
		last := lastRun{}
		var got []int
		for now := from.Add(-24 * time.Hour); now.Before(from.AddDate(0, 0, 1)); now = now.Add(time.Hour) {
			slot, what := decide(now.Add(time.Second), c.hour, c.every, 1, last)
			if what == skip { // as tick does it
				last.Slot = slot.UnixMilli()
			}
			if what != run {
				continue
			}
			last = lastRun{At: now.UnixMilli(), Slot: slot.UnixMilli()}
			if !now.Before(from) {
				got = append(got, now.Hour())
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s from %d every %d: %v, want %v", c.day, c.hour, c.every, got, c.want)
		}
	}
	// What was slept through is made up for once, and then it goes on at the usual times.
	at := func(h, m int) time.Time { return time.Date(2026, 5, 2, h, m, 0, 0, berlin) }
	last := lastRun{At: at(1, 0).UnixMilli(), Slot: at(1, 0).UnixMilli()}
	slot, what := decide(at(8, 20), 1, 2, 1, last)
	if what != run || !slot.Equal(at(7, 0)) {
		t.Errorf("%v %v", slot, what)
	}
	last = lastRun{At: at(8, 20).UnixMilli(), Slot: slot.UnixMilli()}
	if _, what := decide(at(8, 59), 1, 2, 1, last); what != wait {
		t.Error("made up for twice")
	}
	if _, what := decide(at(9, 0), 1, 2, 1, last); what != run {
		t.Error("the next usual time was left out")
	}
}

func TestEveryFewHours(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "1"}})
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.Local)
	w.s.now = func() time.Time { return now }
	w.ok("PUT", "/backups/schedule", `{"apps":["app_a"],"hour":0,"every":2,"keep":8}`, nil)
	if p := w.idle().Schedule; p.Every != 2 {
		t.Fatalf("%+v", p)
	}
	w.ok("PUT", "/backups/schedule", `{"apps":["app_a"],"hour":0,"keep":8}`, nil) // a program that knows nothing of it
	days := func(from, to int) {
		for day := from; day <= to; day++ {
			for hour := range 24 {
				now = time.Date(2026, 5, day, hour, 0, 1, 0, time.Local)
				w.s.tick(t.Context())
			}
		}
	}
	days(2, 7)
	var got []string
	for _, v := range w.idle().Items {
		got = append(got, time.UnixMilli(v.CreatedAt).Format("2 15h"))
	}
	if want := []string{"7 22h", "7 20h", "7 18h", "7 16h", "6 22h", "5 22h", "4 22h", "3 22h"}; !slices.Equal(got, want) {
		t.Errorf("kept %v, want %v", got, want)
	}
	// Twelve failures a day are one message a day.
	w.note.take()
	w.drv.onRead = func(_ context.Context, _ string) (io.ReadCloser, error) { return nil, errPlain }
	days(8, 9)
	if n := len(w.note.take()); n != 2 {
		t.Errorf("told people %d times in two days", n)
	}
	w.drv.onRead = nil
	days(10, 10)
	w.drv.onRead = func(_ context.Context, _ string) (io.ReadCloser, error) { return nil, errPlain }
	days(11, 11)
	if n := len(w.note.take()); n != 1 {
		t.Errorf("told people %d times after it had worked again", n)
	}
}

func TestTextsAreComplete(t *testing.T) {
	for _, err := range []error{errConfirm, errBusy, errInUse, errClosing, errBadKind, errNoStorage, errNothingStored, errNoDriver, errNotReady, errFileMissing, errNotDeleted, errPanelRestore,
		errAppGone, errDeploying, errNotStopped, errDisturbed, errStalled, errDamaged, errOtherKind, errNewerFormat, errHalfBack, errRunning, errNotAFile, errNewerPanel, errNeedsPassphrase,
		errUnwantedPassphrase, errNotReplaced, errNoSpace(1, 2), errVolumeMissing([]string{"x"}, nil), errVolumeMissing(nil, []string{"x"}), errNeeded, errTooMany, errNotYourSchedule, errUploadStopped, errTooBig("x"), errBroken, errRefused, errNotAwake, errNoTrial} {
		var e *core.Error
		if !errors.As(err, &e) || e.Message.EN == "" || e.Message.TR == "" || e.Status < 400 || e.Code == "" {
			t.Errorf("%v", err)
		}
	}
	for n, want := range map[uint64]string{0: "0 MB", 1: "1 MB", 300 << 20: "300 MB", 20<<30 + 1: "21 GB", 90 << 40: "90 TB"} {
		if got := human(n); got != want {
			t.Errorf("%d: %s", n, got)
		}
	}
}
