package backup

import (
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// download returns the file of a backup as a browser gets it.
func (w *world) download(id string) string {
	w.t.Helper()
	status, _, raw, _ := w.call("owner", "GET", "/backups/"+id+"/download", "", true)
	if status != http.StatusOK {
		w.t.Fatalf("download: %d %s", status, raw)
	}
	return string(raw)
}

// A backup goes from one app into another one: downloaded, sent back in for the other app, and restored.
func TestUpload(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "from a"}})
	w.app("app_b", core.StateRunning, map[string]map[string]string{"data": {"a": "from b"}})
	raw := w.download(w.make(`{"kind":"app","appId":"app_a"}`).ID)
	w.dep.did()

	var got struct{ Item view }
	w.ok("POST", "/backups/upload?appId=app_b", raw, &got)
	v := w.item(got.Item.ID)
	if v.Status != statusDone || v.AppID != "app_b" || v.Size != int64(len(raw)) || !strings.Contains(v.Error, "Name of app_a") {
		t.Fatalf("%+v", v)
	}
	if did := w.dep.did(); did != "" {
		t.Errorf("an upload alone touched an app: %s", did)
	}
	if w.download(v.ID) != raw {
		t.Error("another file is kept than the one that was sent")
	}
	w.ok("POST", "/backups/"+v.ID+"/restore", "", nil)
	w.idle()
	if got := w.drv.content("app_b", "data"); !maps.Equal(got, map[string]string{"a": "from a"}) || w.desired("app_b") != core.StateRunning {
		t.Errorf("data %v, app %s", got, w.desired("app_b"))
	}
}

func TestUploadRefuses(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, two())
	w.app("app_b", core.StateRunning, map[string]map[string]string{"data": {"a": "1"}})
	w.app("app_none", core.StateRunning, nil)
	if l := w.idle(); len(l.Apps) != 2 || l.Apps[0].ID != "app_a" || l.Apps[1].ID != "app_b" {
		t.Errorf("offered: %v", l.Apps)
	}
	good, panel := w.download(w.make(`{"kind":"app","appId":"app_a"}`).ID), w.download(w.make(`{"kind":"panel"}`).ID)
	before := len(w.idle().Items)
	for name, c := range map[string]struct{ who, app, body, want string }{
		"not a backup":         {"owner", "app_a", "hello", "backup_damaged"},
		"empty":                {"owner", "app_a", "", "backup_damaged"},
		"cut off":              {"owner", "app_a", good[:len(good)/2], "backup_damaged"},
		"something behind it":  {"owner", "app_a", good + strings.Repeat("x", 200_000), "backup_damaged"},
		"a panel backup":       {"owner", "app_a", panel, "other_backup"},
		"storage does not fit": {"owner", "app_b", good, "volume_missing"},
		"app without storage":  {"owner", "app_none", good, "no_storage"},
		"no such app":          {"owner", "app_x", good, "not_found"},
		"somebody else's app":  {"keeper", "app_b", good, "not_found"},
		"not allowed at all":   {"dev", "app_a", good, "forbidden"},
	} {
		if _, code, raw, _ := w.call(c.who, "POST", "/backups/upload?appId="+c.app, c.body, true); code != c.want {
			t.Errorf("%s: %s, want %s", name, raw, c.want)
		}
	}
	if status, code, _, _ := w.call("owner", "POST", "/backups/upload?appId=app_a", good, false); status != http.StatusForbidden || code != "confirm_required" {
		t.Errorf("without the password: %d %s", status, code)
	}
	if l := w.idle(); len(l.Items) != before || len(w.files()) != before {
		t.Errorf("something of them stayed: %d entries, files %v", len(l.Items), w.files())
	}
}

func TestRestoreIntoAnotherApp(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "from a"}})
	w.app("app_b", core.StateRunning, map[string]map[string]string{"data": {"a": "from b"}})
	w.app("app_more", core.StateRunning, map[string]map[string]string{"data": {"a": "1"}, "media": {"m": "2"}})
	v := w.make(`{"kind":"app","appId":"app_a"}`)
	for _, c := range []struct{ who, app, want string }{{"owner", "app_more", "volume_missing"}, {"owner", "app_x", "not_found"}, {"keeper", "app_b", "not_found"}} {
		if _, code, _, _ := w.call(c.who, "POST", "/backups/"+v.ID+"/restore", `{"appId":"`+c.app+`"}`, true); code != c.want {
			t.Errorf("%s into %s: %s", c.who, c.app, code)
		}
	}
	w.ok("POST", "/backups/"+v.ID+"/restore", `{"appId":"app_b"}`, nil)
	list := w.idle().Items
	if w.drv.content("app_b", "data")["a"] != "from a" || w.drv.content("app_a", "data")["a"] != "from a" {
		t.Error("the data is not where it belongs")
	}
	if len(list) != 2 || list[0].AppID != "app_b" || !strings.HasPrefix(list[0].Error, textBeforeRestore.TR) {
		t.Errorf("no safety copy of the other app: %+v", list)
	}
}

// After "gocker restore" the list is older than the folder. Files without an entry come back into it, and an entry
// whose file is gone says so.
func TestListFollowsTheFolder(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "1"}})
	kept, lost, broken := w.make(`{"kind":"app","appId":"app_a"}`), w.make(`{"kind":"panel"}`), w.make(`{"kind":"app","appId":"app_a"}`)
	folder := filepath.Join(w.dir, "backups")
	must(t, os.Truncate(filepath.Join(folder, fileOf(w, broken.ID)), 100))
	must(t, os.WriteFile(filepath.Join(folder, "holiday.jpg"), []byte("x"), 0o600))
	away := filepath.Join(folder, fileOf(w, lost.ID))
	must(t, os.Rename(away, filepath.Join(w.dir, "elsewhere")))
	_, err := w.st.DB.Exec(`DELETE FROM backups WHERE id IN (?, ?)`, kept.ID, broken.ID)
	must(t, err)

	must(t, w.s.matchFolder(t.Context()))
	if v := w.item(kept.ID); v.Status != statusDone || v.AppID != "app_a" || v.SHA256 != kept.SHA256 || v.Size != kept.Size || !strings.HasPrefix(v.Error, textFound.TR) {
		t.Errorf("found again: %+v", v)
	}
	if v := w.item(broken.ID); v.Status != statusFailed {
		t.Errorf("a broken file: %+v", v)
	}
	if v := w.item(lost.ID); v.Status != statusFailed || !strings.Contains(v.Error, errFileMissing.Message.TR) {
		t.Errorf("a lost file: %+v", v)
	}
	must(t, os.Rename(filepath.Join(w.dir, "elsewhere"), away))
	must(t, w.s.matchFolder(t.Context()))
	if v := w.item(lost.ID); v.Status != statusDone {
		t.Errorf("its disk is back: %+v", v)
	}
	if n := len(w.idle().Items); n != 3 {
		t.Errorf("%d entries", n)
	}
	w.drv.set("app_a", "data", map[string]string{"a": "2"})
	w.ok("POST", "/backups/"+kept.ID+"/restore", "", nil)
	w.idle()
	if w.drv.content("app_a", "data")["a"] != "1" {
		t.Error("a backup that was found again cannot be restored")
	}
}

// A file only gets its name when all of it is written. Then the backup counts, although nobody wrote that down.
func TestFinishedButNotMarked(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "1"}})
	v := w.make(`{"kind":"app","appId":"app_a"}`)
	_, err := w.st.DB.Exec(`UPDATE backups SET status='running', size=0, sha256=''`)
	must(t, err)
	w.s.recoverJobs(t.Context())
	if got := w.item(v.ID); got.Status != statusDone || got.SHA256 != v.SHA256 || got.Size != v.Size {
		t.Errorf("%+v", got)
	}
}
