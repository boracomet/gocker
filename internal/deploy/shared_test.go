package deploy

import (
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store"
)

func TestSharedVariables(t *testing.T) {
	w := newWeb(t)
	w.people["manager"] = &core.Principal{UserID: "user_manager", Caps: []core.Cap{core.CapAppsCreate}, Grants: append(grants(core.GrantApp, "*", core.LevelManage), grants(core.GrantRepo, "*", core.LevelUse)...)}
	app := w.addApp(nil, nil, nil)
	env := "/apps/" + app.ID + "/env"
	is := func(want ...core.EnvVar) {
		t.Helper()
		got, err := w.st.Env(bg, app.ID)
		w.must(err)
		if len(got) != len(want) {
			t.Fatalf("%+v", got)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("%+v, want %+v", got[i], want[i])
			}
		}
	}
	refuse := func(who, method, path, body, code string) {
		t.Helper()
		if status, got, _ := w.call(who, method, path, body); status < 400 || got != code {
			t.Errorf("%s %s %s as %s: %d %s", method, path, body, who, status, got)
		}
	}

	w.ok("owner", "PUT", "/variables/SMTP_PASS", `{"value":"first-secret","secret":true}`)
	w.ok("owner", "PUT", "/variables/REGION", `{"value":"eu"}`)
	list := w.ok("owner", "GET", "/variables", "")["items"].([]any)
	if len(list) != 2 || list[1].(map[string]any)["value"] != "" || list[0].(map[string]any)["value"] != "eu" {
		t.Fatalf("%v", list)
	}
	refuse("owner", "PUT", "/variables/1BAD", `{"value":"x"}`, "bad_variable_name")
	refuse("owner", "PUT", "/variables/NEW", `{}`, "missing_value")
	refuse("owner", "PUT", "/variables/SMTP_PASS", `{"secret":false}`, "missing_value") // would make a secret readable
	refuse("manager", "GET", "/variables", "", "forbidden")
	refuse("manager", "PUT", "/variables/REGION", `{"value":"x"}`, "forbidden")

	// Only whoever manages them may hand one out: its value can be read from inside the app.
	give := `{"items":[{"key":"MAIL_PASSWORD","value":null,"shared":"SMTP_PASS","build":true},{"key":"OWN","value":"1"}]}`
	refuse("manager", "PUT", env, give, "share_right")
	refuse("manager", "POST", "/apps", `{"name":"Thief","source":"image","image":"nginx","env":[{"key":"X","shared":"SMTP_PASS"}]}`, "share_right")
	refuse("owner", "PUT", env, `{"items":[{"key":"A","shared":"NOPE"}]}`, "unknown_shared")
	if got := w.ok("owner", "PUT", env, give)["needsDeploy"]; got != true {
		t.Error(got)
	}
	mail := core.EnvVar{Key: "MAIL_PASSWORD", Value: "first-secret", Secret: true, Build: true, Shared: "SMTP_PASS"}
	is(mail, core.EnvVar{Key: "OWN", Value: "1"})
	if v := w.ok("manager", "GET", env, "")["items"].([]any)[0].(map[string]any); v["value"] != "" || v["shared"] != "SMTP_PASS" {
		t.Errorf("%v", v)
	}
	// A client that knows nothing of shared ones keeps them, and so does somebody who may not choose them.
	if got := w.ok("manager", "PUT", env, `{"items":[{"key":"MAIL_PASSWORD","value":null,"secret":true},{"key":"OWN","value":"1"}]}`)["needsDeploy"]; got != false {
		t.Error(got)
	}
	is(mail, core.EnvVar{Key: "OWN", Value: "1"})

	mark, err := w.st.BuildSecretsMark(bg, app)
	w.must(err)
	out := w.ok("owner", "PUT", "/variables/SMTP_PASS", `{"value":"second-secret","secret":true}`)
	if got := item(out, "item", "used"); got != 1.0 {
		t.Error(got)
	}
	mail.Value = "second-secret"
	is(mail, core.EnvVar{Key: "OWN", Value: "1"})
	if next, err := w.st.BuildSecretsMark(bg, app); err != nil || next == mark {
		t.Error("the build would keep the old secret", err)
	}
	refuse("owner", "DELETE", "/variables/SMTP_PASS", "", "in_use")

	// A value of its own takes the place of the shared one; leaving it empty would show the old secret under a new name.
	refuse("owner", "PUT", env, `{"items":[{"key":"MAIL_PASSWORD","value":null,"secret":true,"shared":""}]}`, "missing_value")
	w.ok("manager", "PUT", env, `{"items":[{"key":"MAIL_PASSWORD","value":"mine","secret":true}]}`)
	is(core.EnvVar{Key: "MAIL_PASSWORD", Value: "mine", Secret: true, Build: true})
	w.ok("owner", "DELETE", "/variables/SMTP_PASS", "")
	refuse("owner", "DELETE", "/variables/SMTP_PASS", "", "not_found")
}

// An app can be deleted while the list is put together. The others must still be shown.
func TestSharedVariableOfAGoneApp(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(nil, nil, nil)
	v := store.SharedVar{EnvVar: core.EnvVar{Key: "MAIL_HOST", Value: "mail"}, Apps: []string{"app_gone", app.ID}}
	got, apps, err := w.sharedView(bg, &core.Principal{}, v)
	if err != nil || got.Used != 1 || len(apps) != 1 || apps[0].ID != app.ID {
		t.Errorf("%+v, %d apps, %v", got, len(apps), err)
	}
}

func TestTagsAndSearchEngines(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(func(a *core.App) { a.Slug = "blog" }, nil, nil)
	w.live(app.ID)
	a := "/apps/" + app.ID
	out := w.ok("owner", "PATCH", a, `{"tags":["shop"," Client  A ","SHOP",""],"noIndex":true}`)
	if out["needsDeploy"] != false {
		t.Error("neither needs a new version")
	}
	tags := item(out, "item", "tags").([]any)
	if len(tags) != 2 || tags[0] != "Client A" || tags[1] != "shop" || item(out, "item", "noIndex") != true {
		t.Errorf("%v", out["item"])
	}
	hidden := false
	for _, r := range w.router.all() {
		hidden = hidden || r.AppID == app.ID && r.NoIndex
	}
	if !hidden {
		t.Error("the proxy was not told")
	}
	for _, body := range []string{`{"tags":["a,b"]}`, `{"tags":["<b>"]}`, `{"tags":["` + strings.Repeat("x", 31) + `"]}`} {
		if status, got, _ := w.call("owner", "PATCH", a, body); status != 400 || got != "bad_tag" {
			t.Errorf("%s: %d %s", body, status, got)
		}
	}
	if got := item(w.ok("owner", "PATCH", a, `{"tags":[]}`), "item", "tags").([]any); len(got) != 0 {
		t.Error(got)
	}
	if got := item(w.ok("owner", "PATCH", a, `{"name":"Other"}`), "item", "noIndex"); got != true {
		t.Error("a change of the name undid the rest")
	}
}
