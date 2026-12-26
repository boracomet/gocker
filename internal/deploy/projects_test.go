package deploy

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func (w *web) refuse(who, method, path, body, code string) {
	w.t.Helper()
	if status, got, _ := w.call(who, method, path, body); status < 400 || got != code {
		w.t.Errorf("%s %s %s as %s: %d %s, want %s", method, path, body, who, status, got, code)
	}
}

// project makes one and returns its ID and those of its environments.
func (w *web) project(name string, environments ...string) (id string, envs []string) {
	w.t.Helper()
	list, _ := json.Marshal(environments)
	p := item(w.ok("owner", "POST", "/projects", fmt.Sprintf(`{"name":%q,"environments":%s}`, name, list)), "item").(map[string]any)
	for _, e := range p["environments"].([]any) {
		envs = append(envs, e.(map[string]any)["id"].(string))
	}
	return p["id"].(string), envs
}

func (w *web) put(app core.App, environment string) map[string]any {
	w.t.Helper()
	return w.ok("owner", "PATCH", "/apps/"+app.ID, `{"environmentId":"`+environment+`"}`)
}

func TestProjectVariablesReachTheApps(t *testing.T) {
	w := newWeb(t)
	id, envs := w.project("Shop", "Live", "Test")
	live, test := envs[0], envs[1]
	w.ok("owner", "PUT", "/projects/"+id+"/env", `{"items":[{"key":"REGION","value":"eu"},{"key":"MODE","value":"normal"},{"key":"MAIL_KEY","value":"mail-secret-1","secret":true}]}`)
	w.ok("owner", "PUT", "/environments/"+live+"/env", `{"items":[{"key":"DB","value":"live-db"}]}`)
	w.ok("owner", "PUT", "/environments/"+test+"/env", `{"items":[{"key":"DB","value":"test-db"},{"key":"MODE","value":"debug"}]}`)

	app := w.addApp(nil, []core.EnvVar{{Key: "OWN", Value: "1"}, {Key: "REGION", Value: "us"}}, nil)
	first := w.live(app.ID)
	if len(w.spec(first).Env) != 3 { // and the number of the version
		t.Errorf("an app in no project got %v", w.spec(first).Env)
	}
	out := w.put(app, test)
	if out["needsDeploy"] != true || item(out, "item", "in") != "Shop / Test" || item(out, "item", "projectId") != id {
		t.Errorf("%v", out)
	}
	is := func(want map[string]string) {
		t.Helper()
		env := w.spec(w.live(app.ID)).Env
		if len(env) != len(want)+1 { // and the number of the version
			t.Errorf("%v", env)
		}
		for k, v := range want {
			if value(env, k) != v {
				t.Errorf("%s = %q, want %q", k, value(env, k), v)
			}
		}
	}
	// The nearest one wins: the app, then its environment, then the project.
	is(map[string]string{"OWN": "1", "REGION": "us", "DB": "test-db", "MODE": "debug", "MAIL_KEY": "mail-secret-1"})
	if out := w.put(app, live); out["needsDeploy"] != true {
		t.Errorf("%v", out)
	}
	is(map[string]string{"OWN": "1", "REGION": "us", "DB": "live-db", "MODE": "normal", "MAIL_KEY": "mail-secret-1"})

	got := w.ok("owner", "GET", "/apps/"+app.ID+"/env", "")
	raw, _ := json.Marshal(got)
	if len(got["items"].([]any)) != 2 || len(got["given"].([]any)) != 4 || strings.Contains(string(raw), "mail-secret-1") {
		t.Errorf("%s", raw)
	}

	// Who changes them learns which apps still run with the old ones.
	late := func(path, body string) (names []string) {
		t.Helper()
		for _, a := range w.ok("owner", "PUT", path, body)["apps"].([]any) {
			names = append(names, a.(map[string]any)["id"].(string))
		}
		return names
	}
	env, project := "/environments/"+live+"/env", "/projects/"+id+"/env"
	if got := late(env, `{"items":[{"key":"DB","value":"live-db"}]}`); len(got) != 0 {
		t.Errorf("nothing changed, but %v", got)
	}
	if got := late(env, `{"items":[{"key":"DB","value":"live-2"}]}`); !slices.Equal(got, []string{app.ID}) {
		t.Errorf("%v", got)
	}
	if got := late(project, `{"items":[{"key":"REGION","value":"asia"},{"key":"MODE","value":"normal"},{"key":"MAIL_KEY","value":null,"secret":true}]}`); len(got) != 0 {
		t.Errorf("the app has a REGION of its own, but %v", got)
	}
	w.refuse("owner", "PUT", project, `{"items":[{"key":"MAIL_KEY","value":null}]}`, "missing_value") // would make a secret readable
	w.refuse("owner", "PUT", project, `{}`, "missing_items")
	w.refuse("owner", "PUT", project, `{"items":[{"key":"1X","value":""}]}`, "bad_variable_name")
	if given := w.ok("owner", "GET", env, "")["given"].([]any); len(given) != 3 {
		t.Errorf("%v", given)
	}
	is(map[string]string{"OWN": "1", "REGION": "us", "DB": "live-2", "MODE": "normal", "MAIL_KEY": "mail-secret-1"})

	if out := w.put(app, ""); out["needsDeploy"] != true || item(out, "item", "in") != "" {
		t.Errorf("%v", out)
	}
	is(map[string]string{"OWN": "1", "REGION": "us"})
}

// The settings in the code are the same everywhere, so what a project says about a place is stronger.
// An environment can be deleted in the very moment an app is put into it. The app must still start, and can be moved.
func TestAppWhoseEnvironmentIsGone(t *testing.T) {
	w := newWeb(t)
	_, envs := w.project("Shop", "Live")
	app := w.addApp(nil, []core.EnvVar{{Key: "OWN", Value: "1"}}, nil)
	w.must(w.st.SetAppEnvironment(bg, app.ID, "env_gone"))
	if env := w.spec(w.live(app.ID)).Env; value(env, "OWN") != "1" {
		t.Errorf("%v", env)
	}
	if out := w.put(app, envs[0]); item(out, "item", "in") != "Shop / Live" {
		t.Errorf("%v", out)
	}
	w.must(w.st.SetAppEnvironment(bg, app.ID, "env_gone"))
	if out := w.put(app, ""); item(out, "item", "projectId") != "" {
		t.Errorf("%v", out)
	}
}

func TestProjectVariablesAndGockerYAML(t *testing.T) {
	w := newWeb(t)
	_, envs := w.project("Shop", "Test")
	w.ok("owner", "PUT", "/environments/"+envs[0]+"/env", `{"items":[{"key":"MODE","value":"debug"},{"key":"TOKEN","value":"tok-secret","secret":true,"build":true}]}`)
	app := w.addGitApp("one")
	w.git.set(inCode)
	w.put(app, envs[0])
	d := w.live(app.ID)
	if s := w.spec(d); value(s.Env, "MODE") != "debug" || value(s.Env, "TOKEN") != "tok-secret" {
		t.Errorf("%v", s.Env)
	}
	out := w.ok("owner", "GET", "/apps/"+app.ID+"/file", "")
	if raw := out["text"].(string); strings.Contains(raw, "debug") || strings.Contains(raw, "tok-secret") {
		t.Errorf("the file has values of the project:\n%s", raw)
	}
	app, err := w.st.App(bg, app.ID)
	w.must(err)
	mark, err := w.st.BuildSecretsMark(bg, app)
	w.must(err)
	w.ok("owner", "PUT", "/environments/"+envs[0]+"/env", `{"items":[{"key":"TOKEN","value":"tok-other","secret":true}]}`)
	if next, err := w.st.BuildSecretsMark(bg, app); err != nil || mark == "" || next == mark {
		t.Errorf("the build would keep the old secret: %q %q %v", mark, next, err)
	}
}

func TestProjectSecretsStayOutOfTheLog(t *testing.T) {
	w := newWeb(t)
	_, envs := w.project("Shop", "Live")
	path := "/environments/" + envs[0] + "/env"
	w.ok("owner", "PUT", path, `{"items":[{"key":"KEY","value":"old-project-secret","secret":true}]}`)
	app := w.addApp(nil, nil, nil)
	w.put(app, envs[0])
	d := w.live(app.ID)
	w.ok("owner", "PUT", path, `{"items":[{"key":"KEY","value":"new-project-secret","secret":true}]}`)
	mask, err := w.maskOf(bg, app.ID)
	w.must(err)
	if s := mask.Replace("a old-project-secret b new-project-secret"); strings.Contains(s, "project-secret") {
		t.Error(s)
	}
	if raw, err := os.ReadFile(w.logPath(d.ID)); err != nil || strings.Contains(string(raw), "project-secret") {
		t.Errorf("%v %s", err, raw)
	}
}

func TestWhoMayDoWhatWithProjects(t *testing.T) {
	w := newWeb(t)
	id, envs := w.project("Shop", "Live", "Test")
	live, test := envs[0], envs[1]
	other, otherEnvs := w.project("Blog", "Live")
	a, b, c := w.addApp(nil, nil, nil), w.addApp(nil, nil, nil), w.addApp(nil, nil, nil)
	w.put(a, live)
	w.put(b, test)
	w.put(c, otherEnvs[0])
	person := func(kind, id string, l core.Level, caps ...core.Cap) *core.Principal {
		return &core.Principal{UserID: core.NewID("user"), Caps: caps, Grants: grants(kind, id, l)}
	}
	w.people["shop"] = person(core.GrantProject, id, core.LevelManage, core.CapAppsCreate)
	w.people["tester"] = person(core.GrantEnvironment, test, core.LevelManage)
	w.people["user"] = person(core.GrantEnvironment, test, core.LevelUse)
	w.people["settings"] = person(core.GrantApp, b.ID, core.LevelManage, core.CapSettings)

	for who, want := range map[string][]string{"owner": {a.ID, b.ID, c.ID}, "shop": {a.ID, b.ID}, "tester": {b.ID}, "user": {b.ID}, "nobody": {}, "viewer": {a.ID, b.ID, c.ID}} {
		got := []string{}
		for _, x := range w.ok(who, "GET", "/apps", "")["items"].([]any) {
			got = append(got, x.(map[string]any)["id"].(string))
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s sees %v, want %v", who, got, want)
		}
	}
	for who, want := range map[string]string{"owner": "Blog(Live) Shop(Live Test)", "shop": "Shop(Live Test)", "tester": "Shop(Test)", "user": "Shop(Test)", "nobody": "", "viewer": "Blog(Live) Shop(Live Test)", "settings": "Blog(Live) Shop(Live Test)"} {
		var got []string
		for _, x := range w.ok(who, "GET", "/projects", "")["items"].([]any) {
			var names []string
			for _, e := range x.(map[string]any)["environments"].([]any) {
				names = append(names, e.(map[string]any)["name"].(string))
			}
			got = append(got, x.(map[string]any)["name"].(string)+"("+strings.Join(names, " ")+")")
		}
		if s := strings.Join(got, " "); s != want {
			t.Errorf("%s sees %q, want %q", who, s, want)
		}
	}

	const refused, hidden = 403, 404
	for _, c := range []struct {
		method, path, body                  string
		shop, tester, user, nobody, setting int
	}{
		{"POST", "/projects", `{"name":""}`, refused, refused, refused, refused, 400},
		{"PATCH", "/projects/" + id, `{"name":"Shop"}`, 200, hidden, hidden, hidden, 200},
		{"GET", "/projects/" + id + "/env", "", 200, hidden, hidden, hidden, 200},
		{"PUT", "/projects/" + id + "/env", `{"items":[]}`, 200, hidden, hidden, hidden, 200},
		{"GET", "/projects/" + id + "/apart", "", 200, hidden, hidden, hidden, 200},
		{"PUT", "/projects/" + id + "/apart", `{"apart":false}`, 200, hidden, hidden, hidden, 200},
		{"PUT", "/projects/" + id + "/limits", `{"apps":0}`, refused, refused, refused, refused, 200},
		{"POST", "/projects/" + id + "/environments", `{"name":"live"}`, 400, hidden, hidden, hidden, 400},
		{"PATCH", "/environments/" + live, `{"name":"Live"}`, 200, hidden, hidden, hidden, 200},
		{"GET", "/environments/" + test + "/env", "", 200, 200, refused, hidden, 200},
		{"PUT", "/environments/" + test + "/env", `{"items":[]}`, 200, 200, refused, hidden, 200},
		{"PUT", "/environments/" + live + "/env", `{"items":[]}`, 200, hidden, hidden, hidden, 200},
		{"DELETE", "/environments/" + test, "", 409, refused, refused, hidden, 409},
		{"DELETE", "/projects/" + id, "", 409, hidden, hidden, hidden, 409},
		{"PATCH", "/projects/" + other, `{"name":"Blog"}`, hidden, hidden, hidden, hidden, 200},
		{"PATCH", "/apps/" + b.ID, `{"name":"B"}`, 200, 200, refused, hidden, 200},
	} {
		for who, want := range map[string]int{"shop": c.shop, "tester": c.tester, "user": c.user, "nobody": c.nobody, "settings": c.setting} {
			if got, code, _ := w.call(who, c.method, c.path, c.body); got != want {
				t.Errorf("%s %s as %s: %d %s, want %d", c.method, c.path, who, got, code, want)
			}
		}
	}

	// An app gets the variables of the place it is put into, so that takes rights on the place.
	move := func(e string) string { return `{"environmentId":"` + e + `"}` }
	w.refuse("shop", "PATCH", "/apps/"+a.ID, move(otherEnvs[0]), "unknown_environment")
	w.refuse("tester", "PATCH", "/apps/"+b.ID, move(live), "unknown_environment")
	w.refuse("tester", "PATCH", "/apps/"+b.ID, move(""), "would_lose_access")
	w.ok("shop", "PATCH", "/apps/"+a.ID, move(test))
	w.people["both"] = &core.Principal{UserID: "user_both", Grants: append(grants(core.GrantEnvironment, live, core.LevelUse), grants(core.GrantApp, a.ID, core.LevelManage)...)}
	w.refuse("both", "PATCH", "/apps/"+a.ID, move(live), "environment_right")
	w.ok("both", "PATCH", "/apps/"+a.ID, move(""))
	w.refuse("shop", "GET", "/apps/"+a.ID, "", "not_found")

	made := w.ok("shop", "POST", "/apps", `{"name":"New","source":"image","image":"nginx","environmentId":"`+test+`"}`)
	if item(made, "item", "in") != "Shop / Test" {
		t.Errorf("%v", made)
	}
	w.wait(item(made, "deployment", "id").(string))
	w.refuse("shop", "POST", "/apps", `{"name":"New","source":"image","image":"nginx","environmentId":"`+otherEnvs[0]+`"}`, "unknown_environment")
}

// A variable can start any program, so an app without a container needs more than rights on its project.
func TestProjectVariablesOnTheMachine(t *testing.T) {
	w := newWeb(t)
	id, envs := w.project("Shop", "Live")
	w.people["shop"] = &core.Principal{UserID: "user_shop", Grants: grants(core.GrantProject, id, core.LevelManage)}
	app := w.addApp(func(a *core.App) { a.Driver = core.DriverProcess }, nil, nil)
	w.put(app, envs[0])
	w.refuse("shop", "PUT", "/projects/"+id+"/env", `{"items":[{"key":"NODE_OPTIONS","value":"x"}]}`, "forbidden")
	w.refuse("shop", "PUT", "/environments/"+envs[0]+"/env", `{"items":[{"key":"NODE_OPTIONS","value":"x"}]}`, "forbidden")
	w.refuse("shop", "PATCH", "/apps/"+app.ID, `{"environmentId":""}`, "forbidden")
}

func TestProjectNamesAndEnd(t *testing.T) {
	w := newWeb(t)
	id, envs := w.project("  Shop   one ", "Live")
	if p, err := w.st.Project(bg, id); err != nil || p.Name != "Shop one" {
		t.Errorf("%+v %v", p, err)
	}
	for _, c := range [][2]string{
		{`{"name":"","environments":["Live"]}`, "bad_name"},
		{`{"name":"` + strings.Repeat("x", 41) + `","environments":["Live"]}`, "bad_name"},
		{`{"name":"SHOP ONE","environments":["Live"]}`, "name_taken"},
		{`{"name":"Blog","environments":[]}`, "too_many_environments"},
		{`{"name":"Blog"}`, "too_many_environments"},
		{`{"name":"Blog","environments":["Live","live"]}`, "name_taken"},
		{`{"name":"Blog","environments":["1","2","3","4","5","6","7","8","9","10","11"]}`, "too_many_environments"},
	} {
		w.refuse("owner", "POST", "/projects", c[0], c[1])
	}
	w.refuse("owner", "DELETE", "/environments/"+envs[0], "", "last_environment")
	p := item(w.ok("owner", "POST", "/projects/"+id+"/environments", `{"name":"Test"}`), "item").(map[string]any)
	test := p["environments"].([]any)[1].(map[string]any)["id"].(string)
	w.refuse("owner", "PATCH", "/environments/"+test, `{"name":"LIVE"}`, "name_taken")
	w.ok("owner", "PATCH", "/environments/"+test, `{"name":"test"}`)

	app := w.addApp(nil, nil, nil)
	w.put(app, test)
	w.ok("owner", "PUT", "/environments/"+test+"/env", `{"items":[{"key":"A","value":"1"}]}`)
	w.refuse("owner", "DELETE", "/environments/"+test, "", "in_use")
	w.refuse("owner", "DELETE", "/projects/"+id, "", "in_use")
	w.put(app, envs[0])
	w.ok("owner", "DELETE", "/environments/"+test, "")
	w.put(app, "")
	w.ok("owner", "PUT", "/projects/"+id+"/env", `{"items":[{"key":"A","value":"1"}]}`)
	w.ok("owner", "DELETE", "/projects/"+id, "")
	w.refuse("owner", "GET", "/projects/"+id+"/env", "", "not_found")
	w.refuse("owner", "PATCH", "/apps/"+app.ID, `{"environmentId":"`+envs[0]+`"}`, "unknown_environment")
	var n int
	if err := w.st.DB.QueryRow(`SELECT (SELECT COUNT(*) FROM group_env) + (SELECT COUNT(*) FROM environments) + (SELECT COUNT(*) FROM projects)`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d rows stayed, %v", n, err)
	}
}
