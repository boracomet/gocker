package deploy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestCopyOfAnApp(t *testing.T) {
	w := newWeb(t)
	_, envs := w.project("Shop", "Live", "Test")
	w.ok("owner", "PUT", "/environments/"+envs[1]+"/env", `{"items":[{"key":"MODE","value":"debug"}]}`)
	db := w.addApp(nil, nil, nil)
	w.git.set(inCode)
	app := w.addGitApp("one")
	w.put(app, envs[0])
	w.must(w.st.SetEnv(bg, app.ID, []core.EnvVar{
		{Key: "DATABASE_URL", Value: "postgres://u:db-secret@" + db.Slug + ":5432/x", Secret: true}, {Key: "OTHER", Value: "see " + db.Slug + " there"}}))
	w.must(w.st.SetConfigFiles(bg, app.ID, []core.ConfigFile{{Path: "/etc/app.conf", Content: "a=1", Secret: true}}))
	w.must(w.st.SetGuard(bg, app.ID, core.Guard{PerMinute: 60}))
	w.live(app.ID)
	if a, err := w.st.App(bg, app.ID); err != nil || a.Port != 3000 {
		t.Fatalf("%+v %v", a, err)
	}

	out := w.ok("owner", "POST", "/apps/"+app.ID+"/copy", `{"name":"One test","environmentId":"`+envs[1]+`","branch":"next"}`)
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "db-secret") {
		t.Errorf("%s", raw)
	}
	if item(out, "item", "state") != stateNew || item(out, "item", "in") != "Shop / Test" {
		t.Errorf("%s", raw)
	}
	id := item(out, "item", "id").(string)
	if r := w.ok("owner", "GET", "/apps/"+id+"/env", "")["reaches"].([]any); len(r) != 1 || r[0].(map[string]any)["key"] != "DATABASE_URL" || r[0].(map[string]any)["app"] != db.Name {
		t.Errorf("%v", r)
	}
	made, err := w.st.App(bg, id)
	w.must(err)
	// What the code decides comes with the code; the copy has what the panel said.
	if made.Branch != "next" || made.Port != 80 || made.FromFile != "" || made.CurrentID != "" || !made.NoIndex || made.Slug == app.Slug || made.CreatedBy != "user_owner" {
		t.Errorf("%+v", made)
	}
	if ds, err := w.st.Deployments(bg, id, 5); err != nil || len(ds) != 0 {
		t.Errorf("it started by itself: %v %v", ds, err)
	}
	if made.Desired != core.StateStopped {
		t.Error("new code would start it")
	}
	files, err := w.st.ConfigFiles(bg, id)
	if err != nil || len(files) != 1 || files[0].Content != "a=1" || !files[0].Secret {
		t.Errorf("%v %v", files, err)
	}
	if g, err := w.st.Guards(bg, id); err != nil || g[id].PerMinute != 60 {
		t.Errorf("%v %v", g, err)
	}

	d := w.live(id)
	s := w.spec(d)
	if s.App.Port != 3000 || value(s.Env, "MODE") != "debug" || !strings.Contains(value(s.Env, "DATABASE_URL"), "db-secret") || len(s.Volumes) != 1 {
		t.Errorf("%+v %v %v", s.App, s.Env, s.Volumes)
	}
	if a, err := w.st.App(bg, id); err != nil || a.Desired != core.StateRunning {
		t.Errorf("%+v %v", a, err)
	}
	if st, _ := w.state(app.ID); st != stateRunning {
		t.Errorf("the app itself is %s", st)
	}
}

func TestCopyOfAnAppThatFollowsTags(t *testing.T) {
	w := newWeb(t)
	app := w.addGitApp("one")
	app.TagPattern = "v*"
	w.must(w.st.UpdateApp(bg, app))
	for branch, want := range map[string]string{app.Branch: "v*", "": "v*", "next": ""} { // the page always sends the branch
		out := w.ok("owner", "POST", "/apps/"+app.ID+"/copy", `{"name":"One test","branch":"`+branch+`"}`)
		if got := item(out, "item", "tagPattern"); got != want {
			t.Errorf("%q: %v, want %q", branch, got, want)
		}
	}
}

func TestWhoMayCopyAnApp(t *testing.T) {
	w := newWeb(t)
	id, envs := w.project("Shop", "Live")
	app := w.addGitApp("one")
	proc := w.addApp(func(a *core.App) { a.Driver = core.DriverProcess }, nil, nil)
	old := w.addApp(func(a *core.App) { a.Driver, a.Compose.Project = core.DriverCompose, "old" }, nil, nil)
	all := grants(core.GrantApp, "*", core.LevelManage)
	repo := grants(core.GrantRepo, "*", core.LevelUse)
	w.people["manager"] = &core.Principal{UserID: "user_1", Caps: []core.Cap{core.CapAppsCreate}, Grants: append(repo, all...)}
	w.people["norepo"] = &core.Principal{UserID: "user_2", Caps: []core.Cap{core.CapAppsCreate}, Grants: all}
	w.people["nocreate"] = &core.Principal{UserID: "user_3", Grants: append(repo, all...)}
	w.people["shop"] = &core.Principal{UserID: "user_4", Caps: []core.Cap{core.CapAppsCreate}, Grants: append(append(grants(core.GrantProject, id, core.LevelManage), repo...), grants(core.GrantApp, "*", core.LevelUse)...)}
	path := "/apps/" + app.ID + "/copy"
	w.refuse("dev", "POST", path, `{"name":"X"}`, "forbidden") // may use it, but not read its secrets
	w.refuse("shop", "POST", path, `{"name":"X","environmentId":"`+envs[0]+`"}`, "forbidden")
	w.refuse("nobody", "POST", path, `{"name":"X"}`, "forbidden")
	w.refuse("nocreate", "POST", path, `{"name":"X"}`, "forbidden")
	w.refuse("norepo", "POST", path, `{"name":"X"}`, "not_found")
	w.refuse("manager", "POST", path, `{"name":""}`, "bad_name")
	w.refuse("manager", "POST", path, `{"name":"X","branch":"a b"}`, "bad_branch")
	w.refuse("manager", "POST", path, `{"name":"X","environmentId":"`+envs[0]+`"}`, "unknown_environment")
	w.refuse("manager", "POST", "/apps/"+proc.ID+"/copy", `{"name":"X"}`, "forbidden")
	w.refuse("owner", "POST", "/apps/"+old.ID+"/copy", `{"name":"X"}`, "cannot_copy")
	w.ok("manager", "POST", path, `{"name":"X"}`)
}

// The copy of an app whose code somebody sent has the same code; when that is gone, no half app stays.
func TestCopyOfSentCode(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(func(a *core.App) { a.Source, a.Image, a.BuildMethod = core.SourceUpload, "", core.BuildAuto }, nil, nil)
	w.refuse("owner", "POST", "/apps/"+app.ID+"/copy", `{"name":"X"}`, "code_missing")
	if apps, err := w.st.Apps(bg); err != nil || len(apps) != 1 {
		t.Errorf("%v %v", apps, err)
	}
	w.code.mu.Lock()
	w.code.apps[app.ID] = "code_1"
	w.code.mu.Unlock()
	made := item(w.ok("owner", "POST", "/apps/"+app.ID+"/copy", `{"name":"X"}`), "item", "id").(string)
	if d := w.live(made); d.CommitMessage != "code_1" {
		t.Errorf("%+v", d)
	}
}
