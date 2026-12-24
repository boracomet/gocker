package backup

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// spareDriver can also start a second database, whose content lies in copy.
type spareDriver struct {
	*fakeDriver
	copy    map[string]string
	refuses bool   // the second one takes no data
	asleep  bool   // or never comes up
	left    int    // how many are running
	seen    string // of what they were started
}

func (d *spareDriver) Sandbox(_ context.Context, s core.InstanceSpec) (string, func(), error) {
	d.left++
	d.copy, d.seen = map[string]string{}, s.Artifact+" "+s.App.ID
	return "try1", func() { d.left-- }, nil
}

func (d *spareDriver) Exec(ctx context.Context, id string, s core.ExecSpec) (int, error) {
	if id != "try1" {
		return d.fakeDriver.Exec(ctx, id, s)
	}
	db := ""
	for _, v := range s.Env {
		if name, ok := strings.CutPrefix(v, "GOCKER_DB="); ok {
			db = name
		}
	}
	switch script := s.Cmd[2]; {
	case strings.Contains(script, "pg_isready"):
		if d.asleep {
			return 2, nil
		}
	case strings.Contains(script, "head -c"):
		raw, err := io.ReadAll(s.Stdin)
		if err != nil || d.refuses {
			_, _ = io.WriteString(s.Stderr, "ERROR: secret row 42")
			return 1, nil
		}
		d.copy[db] = string(raw)
	case strings.Contains(script, "count(*)"):
		_, _ = io.WriteString(s.Stdout, "4\n")
	default:
		return 1, errors.New("unknown script " + script)
	}
	return 0, nil
}

func (d *fakeDeployer) Spare(_ context.Context, app core.App) (core.InstanceSpec, error) {
	s := d.spare
	if s.App.ID == "" {
		s.App = app
	}
	return s, nil
}

func (w *world) tries(id string) *tried {
	w.t.Helper()
	w.ok("POST", "/backups/"+id+"/try", "", nil)
	v := w.item(id)
	if v.Status != statusDone || v.Tried == nil {
		w.t.Fatalf("%+v", v)
	}
	return v.Tried
}

func TestTrialOfADatabase(t *testing.T) {
	w := newWorld(t)
	holds := map[string]string{"roles": "CREATE ROLE x", "app": "v1", "a b=c": "odd"}
	w.database("postgresql", holds)
	d := &spareDriver{fakeDriver: w.drv}
	w.dep.spare.Artifact = "postgres:x"
	w.s.o.Drivers.Set(core.DriverDocker, d)
	made := w.make(`{"kind":"app","appId":"app_a"}`)
	if made.Tried != nil {
		t.Error("tried without a word")
	}
	holds["app"] = "v2"
	w.dep.did()
	if got := w.tries(made.ID); !got.OK || got.Text != "Bir veritabanı hepsini okudu. Tablo: 8." {
		t.Errorf("%+v", got)
	}
	if holds["app"] != "v2" || w.dep.did() != "" {
		t.Error("the real database was touched")
	}
	if d.copy["app"] != "v1" || d.copy["a b=c"] != "odd" || d.copy["roles"] == "" || d.seen != "postgres:x app_a" || d.left != 0 {
		t.Errorf("%v, %q, %d still there", d.copy, d.seen, d.left)
	}
	if len(w.note.take()) != 0 {
		t.Error("nobody needs to hear that it works")
	}

	d.refuses = true
	if got := w.tries(made.ID); got.OK || !got.Bad || !strings.Contains(got.Text, "kabul etmedi") || strings.Contains(got.Text, "secret") || d.left != 0 {
		t.Errorf("%+v, %d still there", got, d.left)
	}
	if n := w.note.take(); len(n) != 1 || !strings.Contains(n[0].Title.EN, "does not work") || n[0].AppID != "app_a" {
		t.Errorf("%+v", n)
	}
	d.refuses, d.asleep = false, true
	if got := w.tries(made.ID); got.OK || got.Bad || !strings.Contains(got.Text, "zamanında başlamadı") || d.left != 0 {
		t.Errorf("%+v, %d still there", got, d.left)
	}
	if n := w.note.take(); len(n) != 1 || !strings.Contains(n[0].Title.EN, "could not be tried") {
		t.Errorf("%+v", n)
	}

	_, err := w.st.DB.Exec(`UPDATE apps SET template_id = 'mysql'`) // the app it came from is another one now
	must(t, err)
	if got := w.tries(made.ID); !got.OK || !strings.Contains(got.Text, "denenemedi") {
		t.Errorf("%+v", got)
	}
}

func TestTrialOfFilesAndThePanel(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "1"}})
	files, panel := w.make(`{"kind":"app","appId":"app_a"}`), w.make(`{"kind":"panel"}`)
	w.dep.did()
	if got := w.tries(files.ID); !got.OK || !strings.Contains(got.Text, "bütün dosyalar okunuyor") {
		t.Errorf("%+v", got)
	}
	if got := w.tries(panel.ID); !got.OK || got.Text != "İçindeki panel açılıyor. Uygulama: 1, kişi: 0." {
		t.Errorf("%+v", got)
	}
	if did := w.dep.did(); did != "" {
		t.Errorf("it did %q", did)
	}
	for _, name := range w.files() {
		if strings.HasPrefix(name, workPrefix) {
			t.Errorf("%s was left", name)
		}
	}

	// One bit that fell over on the disk.
	for _, v := range []view{files, panel} {
		r, err := w.s.record(t.Context(), v.ID)
		must(t, err)
		name := filepath.Join(w.dir, "backups", r.File)
		raw, err := os.ReadFile(name)
		must(t, err)
		raw[len(raw)/2] ^= 1
		must(t, os.WriteFile(name, raw, 0o600))
		if got := w.tries(v.ID); got.OK || !got.Bad || !strings.Contains(got.Text, "bozulmuş") {
			t.Errorf("%+v", got)
		}
		if n := w.note.take(); len(n) != 1 || !strings.Contains(n[0].Title.EN, "does not work") {
			t.Errorf("%+v", n)
		}
	}

	if code, _, _, _ := w.call("keeper", "POST", "/backups/"+files.ID+"/try", "", false); code != 200 {
		t.Errorf("who manages the app may try its backup: %d", code)
	}
	w.idle()
	if code, _, _, _ := w.call("keeper", "POST", "/backups/"+panel.ID+"/try", "", false); code != 404 {
		t.Errorf("a panel backup is for owners: %d", code)
	}
}

func TestScheduleTriesOnceAWeek(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "1"}})
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.Local)
	w.s.now = func() time.Time { return now }
	days := func(n int) (tried []int) {
		for range n {
			now = now.AddDate(0, 0, 1)
			w.s.tick(t.Context())
		}
		for _, v := range w.idle().Items {
			if v.Tried != nil {
				tried = append([]int{time.UnixMilli(v.CreatedAt).Day()}, tried...)
			}
		}
		return tried
	}
	w.ok("PUT", "/backups/schedule", `{"apps":["app_a"],"hour":3,"keep":60}`, nil)
	if !w.idle().Schedule.Try {
		t.Error("nobody chose anything, and backups are not tried")
	}
	if got := days(16); len(got) != 3 || got[0] != 2 || got[1] != 9 || got[2] != 16 {
		t.Errorf("tried those of %v", got)
	}
	w.ok("PUT", "/backups/schedule", `{"apps":["app_a"],"hour":3,"keep":60,"try":false}`, nil)
	w.ok("PUT", "/backups/schedule", `{"apps":["app_a"],"hour":3,"keep":59}`, nil) // says nothing about it
	if got := days(8); len(got) != 3 {
		t.Errorf("turned off, and tried those of %v", got)
	}
	if code, _, _, _ := w.call("keeper", "PUT", "/backups/schedule", `{"apps":["app_a"],"hour":3,"keep":59,"try":true}`, false); code != 403 {
		t.Errorf("it concerns every app: %d", code)
	}
}
