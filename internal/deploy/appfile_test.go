package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

const inCode = "port: 3000\nstart: node server.js\nenv:\n  MODE: fast\n  KEY: from the code\nvolumes:\n  data: /data\n"

func (b *bench) spec(d core.Deployment) (s core.InstanceSpec) {
	b.drv.with(func() { s = b.drv.specs[d.InstanceID] })
	return s
}

func value(env []core.EnvVar, key string) string {
	if i := slices.IndexFunc(env, func(v core.EnvVar) bool { return v.Key == key }); i >= 0 {
		return env[i].Value
	}
	return "missing"
}

func TestSettingsFromTheCode(t *testing.T) {
	b := newBench(t)
	owner := &core.Principal{UserID: "user_1", RoleID: core.RoleOwner}
	app := b.addGitApp("one")
	b.must(b.st.SetEnv(bg, app.ID, []core.EnvVar{{Key: "KEY", Value: "from the panel", Secret: true}}))
	b.must(b.st.SetVolumes(bg, app.ID, []core.Volume{{Name: "mine", Path: "/mine"}}))
	plainOne := b.live(app.ID)

	var built core.BuildRequest
	b.drv.with(func() {
		b.drv.build = func(_ context.Context, r core.BuildRequest, _ io.Writer) (string, error) {
			built = r
			return "img:" + r.DeploymentID, nil
		}
	})
	b.git.set(inCode)
	d := b.live(app.ID)
	s := b.spec(d)
	if built.App.Port != 3000 || built.Env["MODE"] != "fast" || built.Env["KEY"] != "" {
		t.Errorf("built with %d %v", built.App.Port, built.Env)
	}
	data := []core.Volume{{Name: "data", Path: "/data"}}
	if s.App.Port != 3000 || s.App.RunCmd != "node server.js" || value(s.Env, "MODE") != "fast" || value(s.Env, "KEY") != "from the panel" || !slices.Equal(s.Volumes, data) {
		t.Errorf("started with %+v %v %v", s.App, s.Env, s.Volumes)
	}
	a, err := b.st.App(bg, app.ID)
	b.must(err)
	vols, err := b.st.Volumes(bg, app.ID)
	b.must(err)
	if a.Port != 3000 || !slices.Equal(vols, data) || strings.Join(a.FromFile.Names(), " ") != "env port runCmd volumes" {
		t.Errorf("the app has %d, %v from %v", a.Port, vols, a.FromFile)
	}
	if every, err := b.everyVolume(bg, app.ID); err != nil || !slices.Contains(every, "mine") {
		t.Errorf("the storage of before is forgotten: %v %v", every, err)
	}

	// The panel can change what the file leaves open, and nothing else.
	port, name := 4000, "Shop"
	var known *core.Error
	if _, _, err := b.saveApp(bg, owner, app.ID, patchBody{Port: &port}); !errors.As(err, &known) || known.Code != "in_app_file" || known.Field != "port" {
		t.Errorf("port: %v", err)
	}
	if _, err := b.saveVolumes(bg, app.ID, nil); !errors.As(err, &known) || known.Code != "in_app_file" {
		t.Errorf("storage: %v", err)
	}
	if a, _, err := b.saveApp(bg, owner, app.ID, patchBody{Name: &name}); err != nil || a.Name != name || a.Port != 3000 {
		t.Errorf("name: %+v %v", a, err)
	}

	// Going back to the version without a file brings back what the panel said, and forward again the file.
	back, err := b.Rollback(bg, app.ID, plainOne.ID, "user_1")
	b.must(err)
	if s := b.spec(b.wait(back.ID)); s.App.Port != 80 || s.App.RunCmd != "" || value(s.Env, "MODE") != "missing" || len(s.Volumes) != 1 || s.Volumes[0].Name != "mine" {
		t.Errorf("back with %+v %v %v", s.App, s.Env, s.Volumes)
	}
	if a, err := b.st.App(bg, app.ID); err != nil || a.Port != 80 || a.FromFile != "" || a.Name != name {
		t.Errorf("back: %+v %v", a, err)
	}
	again, err := b.Rollback(bg, app.ID, d.ID, "user_1")
	b.must(err)
	if s := b.spec(b.wait(again.ID)); s.App.Port != 3000 || value(s.Env, "MODE") != "fast" || !slices.Equal(s.Volumes, data) {
		t.Errorf("again with %+v %v %v", s.App, s.Env, s.Volumes)
	}
}

// A new version that does not work leaves the old one with the settings the old one was built with.
func TestOldVersionKeepsItsOwnFile(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	b.git.set(inCode)
	b.live(app.ID)
	b.git.set("port: 5000\nenv:\n  MODE: broken\nvolumes:\n  other: /other\n")
	b.drv.with(func() {
		b.drv.behave = func(s core.InstanceSpec, i *core.Instance) error {
			i.Addr = b.good
			if s.App.Port == 5000 {
				i.Addr = b.bad
			}
			return nil
		}
	})
	if d := b.wait(b.deploy(app.ID).ID); d.Status != core.DeployFailed {
		t.Fatalf("%s", d.Status)
	}
	a, err := b.st.App(bg, app.ID)
	b.must(err)
	if a.Port != 3000 || a.CurrentID == "" {
		t.Errorf("%+v", a)
	}
	b.drv.with(func() {
		for id, i := range b.drv.inst {
			s := b.drv.specs[id]
			if !i.Running || s.App.Port != 3000 || value(s.Env, "MODE") != "fast" || len(s.Volumes) != 1 || s.Volumes[0].Name != "data" {
				t.Errorf("runs with %+v %v %v", s.App, s.Env, s.Volumes)
			}
		}
	})
}

func TestMistakesInTheFile(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	b.live(app.ID)
	for file, want := range map[string]string{
		"prot: 1":                                "gocker.yaml",
		"port: 99999":                            "In the file gocker.yaml: A port is",
		"env:\n  1A: x":                          "In the file gocker.yaml:",
		"volumes:\n  data: /etc":                 "In the file gocker.yaml: /etc belongs",
		"dockerfile: ../../etc/passwd":           "In the file gocker.yaml: The Dockerfile must",
		"start: \"a\\nb\"":                       "In the file gocker.yaml: A command",
		"health: https://example.com/":           "In the file gocker.yaml: The health",
		strings.Repeat("# a long story\n", 5000): "64 KB",
	} {
		b.git.set(file)
		if d := b.wait(b.deploy(app.ID).ID); d.Status != core.DeployFailed || !strings.Contains(d.Error.EN, want) || d.Error.TR == "" {
			t.Errorf("%.40q: %s %q", file, d.Status, d.Error.EN)
		}
	}
	if a, err := b.st.App(bg, app.ID); err != nil || a.Port != 80 || a.FromFile != "" {
		t.Errorf("%+v %v", a, err)
	}
}

func TestFileTravelsWithTheApp(t *testing.T) {
	b, here, there, _ := twoMachines(t)
	app := b.addGitApp("one")
	b.git.set(inCode)
	here.volumes[app.ID+"/data"] = map[string]string{"a.db": "all the posts"}
	b.live(app.ID)
	b.git.set("") // it is copied, not built again
	d := b.move(app.ID, "srv_far")
	if d.Status != core.DeployLive {
		t.Fatalf("%s %s", d.Status, d.Error.EN)
	}
	var s core.InstanceSpec
	there.with(func() { s = there.specs[d.InstanceID] })
	if s.App.Port != 3000 || value(s.Env, "MODE") != "fast" || len(s.Volumes) != 1 || there.volumes[app.ID+"/data"]["a.db"] != "all the posts" {
		t.Errorf("%+v %v %v", s.App, s.Env, there.volumes)
	}
	if a, err := b.st.App(bg, app.ID); err != nil || a.Port != 3000 || !a.FromFile.Has("volumes") {
		t.Errorf("%+v %v", a, err)
	}
}

func TestAppFileOverHTTP(t *testing.T) {
	w := newWeb(t)
	app := w.addGitApp("one")
	w.git.set(inCode)
	w.live(app.ID)
	w.must(w.st.SetEnv(bg, app.ID, []core.EnvVar{{Key: "TOKEN", Value: "hush", Secret: true}, {Key: "MODE", Value: "slow"}}))
	path := "/apps/" + app.ID
	if code, _, out := w.call("owner", "GET", path+"/file", ""); code != 200 || out["text"] != "start: node server.js\nport: 3000\nenv:\n  KEY: from the code\n  MODE: slow\nvolumes:\n  data: /data\n" || fmt.Sprint(out["hidden"]) != "[TOKEN]" {
		t.Errorf("file: %d %v", code, out)
	}
	if code, _, _ := w.call("viewer", "GET", path+"/file", ""); code != 403 {
		t.Errorf("somebody who may only look got %d", code)
	}
	if code, _, out := w.call("owner", "GET", path+"/env", ""); code != 200 || fmt.Sprint(out["fromFile"]) != "[map[build:false key:KEY secret:false shared: value:from the code] map[build:false key:MODE secret:false shared: value:fast]]" {
		t.Errorf("variables: %d %v", code, out["fromFile"])
	}
	if code, _, out := w.call("owner", "GET", path, ""); code != 200 || fmt.Sprint(out["item"].(map[string]any)["fromFile"]) != "[env port runCmd volumes]" {
		t.Errorf("app: %d %v", code, out)
	}
	if code, name, _ := w.call("owner", "PATCH", path, `{"port": 1234}`); code != 409 || name != "in_app_file" {
		t.Errorf("port: %d %s", code, name)
	}
	other := w.addApp(nil, nil, nil)
	if code, name, _ := w.call("owner", "GET", "/apps/"+other.ID+"/file", ""); code != 409 || name != "no_code" {
		t.Errorf("an image: %d %s", code, name)
	}
}

// A version that waited for an approval goes live with its own storage, so the old one has to stop first.
func TestWaitingVersionKeepsItsFile(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	first := b.live(app.ID)
	b.rule(app.ID, core.Release{Approval: core.ApproveOne})
	b.git.set(inCode)
	d := b.push(app.ID)
	if d.Status != core.DeployWaiting {
		t.Fatalf("%s %s", d.Status, d.Error.EN)
	}
	if a, err := b.st.App(bg, app.ID); err != nil || a.Port != 80 || a.FromFile != "" {
		t.Errorf("while it waits: %+v %v", a, err)
	}
	b.git.set("")
	b.drv.with(func() { b.drv.calls = nil })
	_, err := b.Approve(bg, d.ID, "user_2", false)
	b.must(err)
	d = b.wait(d.ID)
	if s := b.spec(d); d.Status != core.DeployLive || s.App.Port != 3000 || len(s.Volumes) != 1 || value(s.Env, "MODE") != "fast" {
		t.Errorf("%s %+v %v %v", d.Status, s.App, s.Volumes, s.Env)
	}
	if h := b.drv.history(); strings.Index(h, "stop "+first.InstanceID) < 0 || strings.Index(h, "stop "+first.InstanceID) > strings.Index(h, "start") {
		t.Errorf("two versions could write to the same storage: %s", h)
	}
}
