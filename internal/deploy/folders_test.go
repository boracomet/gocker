package deploy

import (
	"context"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// folderDriver is a driver whose machine has every folder.
type folderDriver struct{ *fakeDriver }

func (folderDriver) LookFolder(_ context.Context, folder string) (core.SeenFolder, error) {
	return core.SeenFolder{Real: folder, Disk: "/mnt"}, nil
}

func newFolderWeb(t *testing.T) *web {
	w := newWeb(t)
	w.o.Drivers = core.NewDrivers(map[string]core.Driver{core.DriverDocker: folderDriver{w.drv}, core.DriverProcess: w.drv})
	return w
}

const photos = `{"items":[{"folder":"/mnt/photos","path":"/photos"}]}`

func TestWhoGivesAFolder(t *testing.T) {
	w := newFolderWeb(t)
	w.people["manager"] = &core.Principal{UserID: "user_m", Caps: []core.Cap{core.CapAppsCreate, core.CapHostRun, core.CapSettings}, Grants: grants(core.GrantApp, "*", core.LevelManage)}
	a := "/apps/" + w.addApp(nil, nil, nil).ID
	for _, who := range []string{"viewer", "dev", "creator", "manager", "nobody"} {
		if status, code, _ := w.call(who, "PUT", a+"/folders", photos); status != 403 {
			t.Errorf("%s: %d %s", who, status, code)
		}
	}
	out := w.ok("owner", "PUT", a+"/folders", photos)
	if out["needsDeploy"] != true {
		t.Error(out)
	}
	seen := w.ok("manager", "GET", a, "")["folders"].([]any)
	if len(seen) != 1 || seen[0].(map[string]any)["readOnly"] != true {
		t.Errorf("only reading is the default: %v", seen)
	}
	for body, want := range map[string]string{
		`{"items":[{"folder":"photos","path":"/p"}]}`:                                  "bad_folder",
		`{"items":[{"folder":"/mnt/../etc","path":"/p"}]}`:                             "bad_folder",
		`{"items":[{"folder":"//nas/photos","path":"/p"}]}`:                            "bad_folder",
		`{"items":[{"folder":"/mnt/a","path":"/etc"}]}`:                                "system_folder",
		`{"items":[{"folder":"/mnt/a","path":"/p"},{"folder":"/mnt/b","path":"/p/"}]}`: "double_volume",
		`{}`: "missing_items",
	} {
		if _, code, _ := w.call("owner", "PUT", a+"/folders", body); code != want {
			t.Errorf("%s: %s, want %s", body, code, want)
		}
	}
}

func TestFolderReachesOnlyItsApp(t *testing.T) {
	w := newFolderWeb(t)
	app := w.addApp(nil, nil, nil)
	w.ok("owner", "PUT", "/apps/"+app.ID+"/folders", photos)
	spec, err := w.complete(bg, core.InstanceSpec{App: app})
	w.must(err)
	if len(spec.Folders) != 1 || spec.Folders[0].Real != "/mnt/photos" {
		t.Errorf("%+v", spec.Folders)
	}
	made, err := w.duplicate(bg, w.people["owner"], app, copyBody{Name: "Copy"})
	w.must(err)
	if got, err := w.st.HostFolders(bg, made.ID); err != nil || len(got) != 0 {
		t.Errorf("a copy got %v %v", got, err)
	}
	kin := app
	kin.Preview.Of = "app_x"
	if spec, err = w.complete(bg, core.InstanceSpec{App: kin}); err != nil || len(spec.Folders) != 0 {
		t.Errorf("a preview got %v %v", spec.Folders, err)
	}
	away := app
	away.ServerID = "srv_1"
	if _, err = w.complete(bg, core.InstanceSpec{App: away}); err == nil {
		t.Error("the folder went along to another machine")
	}
	if _, err := w.complete(bg, core.InstanceSpec{App: app, Volumes: []core.Volume{{Name: "x", Path: "/photos"}}}); err == nil {
		t.Error("two things at one place")
	}
}

func TestFolderAndItsApp(t *testing.T) {
	w := newFolderWeb(t)
	app := w.addApp(nil, nil, nil)
	w.live(app.ID)
	a := "/apps/" + app.ID
	w.ok("owner", "PUT", a+"/folders", photos)
	w.ok("owner", "PATCH", a, `{"copies":2}`) // reading does no harm
	write := strings.Replace(photos, `"path"`, `"readOnly":false,"path"`, 1)
	if _, code, _ := w.call("owner", "PUT", a+"/folders", write); code != "folder_copies" {
		t.Errorf("two copies that write: %s", code)
	}
	w.ok("owner", "PATCH", a, `{"copies":1}`)
	w.ok("owner", "PUT", a+"/folders", write)
	if _, code, _ := w.call("owner", "PATCH", a, `{"copies":2}`); code != "folder_copies" {
		t.Errorf("a second copy that writes: %s", code)
	}
	if !w.keepsData(bg, w.drv, app.ID, "img", nil) {
		t.Error("two versions could write at once")
	}
	if _, code, _ := w.call("owner", "PUT", a+"/configs", `{"items":[{"path":"/photos/a.txt","content":"x"}]}`); code != "file_in_storage" {
		t.Errorf("a file of the panel in the folder: %s", code)
	}
	if _, code, _ := w.call("owner", "PUT", a+"/volumes", `{"items":[{"name":"p","path":"/photos"}]}`); code != "double_volume" {
		t.Errorf("storage at the same place: %s", code)
	}
	for driver, want := range map[string]string{core.DriverProcess: "folder_not_needed", core.DriverCompose: "in_compose_file"} {
		other := w.addApp(func(x *core.App) { x.Driver = driver }, nil, nil)
		if _, code, _ := w.call("owner", "PUT", "/apps/"+other.ID+"/folders", photos); code != want {
			t.Errorf("%s: %s", driver, code)
		}
	}
}

func TestPeopleLearnThatAFolderIsMissing(t *testing.T) {
	w := newFolderWeb(t)
	app := w.addApp(nil, nil, nil)
	w.live(app.ID)
	missing := core.Conflict("folder_missing", core.T("The folder is not there.", "Klasör yok."))
	w.drv.mu.Lock()
	w.drv.onExist = func(i *core.Instance) error { i.Running = false; return missing }
	for _, i := range w.drv.inst {
		i.Running = false
	}
	w.drv.mu.Unlock()
	for range 4 {
		w.reconcile(bg)
	}
	v := item(w.ok("owner", "GET", "/apps/"+app.ID, ""), "item").(map[string]any)
	if v["state"] != stateCrashed || item(v, "health", "en") != missing.Message.EN {
		t.Errorf("%v %v", v["state"], v["health"])
	}
	w.drv.mu.Lock()
	w.drv.onExist = nil
	w.drv.mu.Unlock()
	w.ok("owner", "POST", "/apps/"+app.ID+"/restart", "")
	if v = item(w.ok("owner", "GET", "/apps/"+app.ID, ""), "item").(map[string]any); v["state"] != stateRunning {
		t.Errorf("the folder is back: %v %v", v["state"], v["health"])
	}
}
