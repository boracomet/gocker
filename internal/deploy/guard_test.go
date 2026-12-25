package deploy

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/boracomet/gocker/internal/core"
)

func (w *web) guardOf(appID string) *core.Guard {
	w.t.Helper()
	for _, r := range w.router.all() {
		if r.AppID == appID {
			return r.Guard
		}
	}
	w.t.Fatal("no route")
	return nil
}

func TestGuard(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(func(a *core.App) { a.Slug = "blog" }, nil, nil)
	other := w.addApp(func(a *core.App) { a.Slug = "shop" }, nil, nil)
	path := "/apps/" + app.ID + "/guard"

	out := w.ok("owner", "GET", path, "")
	if raw, _ := json.Marshal(out["item"]); string(raw) != `{"address":"","back":[],"blocked":[],"both":false,"company":"","from":[],"open":[],"password":false,"people":[],"perMinute":0,"server":"","user":"","world":false}` {
		t.Errorf("before anything was set: %s", raw)
	}
	for _, who := range []string{"dev", "viewer"} {
		if status, _, _ := w.call(who, "GET", path, ""); status != 403 {
			t.Errorf("%s sees it: %d", who, status)
		}
		if status, _, _ := w.call(who, "PATCH", path, `{"password":""}`); status != 403 {
			t.Errorf("%s changes it: %d", who, status)
		}
	}

	out = w.ok("owner", "PATCH", path, `{"password":"open sesame","from":["198.51.100.7"," 10.1.2.3/8 ","","198.51.100.7","::ffff:1.2.3.4"],"both":true,"blocked":["2001:db8::1"],"open":["/hooks/*","/health","/hooks/*"],"perMinute":120}`)
	raw, _ := json.Marshal(out)
	if want := `{"item":{"address":"","back":[],"blocked":["2001:db8::1"],"both":true,"company":"","from":["198.51.100.7","10.0.0.0/8","1.2.3.4"],"open":["/hooks/*","/health"],"password":true,"people":[],"perMinute":120,"server":"","user":"","world":false}}`; string(raw) != want {
		t.Errorf("%s", raw)
	}
	g := w.guardOf(app.ID)
	if g == nil || g.Lock == nil || !g.Lock.Fits("open sesame") || g.Lock.Fits("open") || !g.Both || len(g.From) != 3 || g.PerMinute != 120 {
		t.Fatalf("%+v", g)
	}
	if bcrypt.CompareHashAndPassword([]byte(g.Lock.Bcrypt), []byte("open sesame")) != nil {
		t.Error("the lock for other web servers does not fit")
	}
	if w.guardOf(other.ID) != nil {
		t.Error("the other app is guarded too")
	}
	if item(w.ok("owner", "GET", "/apps/"+app.ID, ""), "item", "guarded") != true || item(w.ok("owner", "GET", "/apps/"+other.ID, ""), "item", "guarded") != false {
		t.Error("the list does not tell which app is guarded")
	}

	// What is not sent stays.
	w.ok("owner", "PATCH", path, `{"perMinute":0}`)
	if g := w.guardOf(app.ID); g.PerMinute != 0 || g.Lock == nil || !g.Lock.Fits("open sesame") || len(g.Blocked) != 1 {
		t.Errorf("%+v", g)
	}
	// A new password ends what began with the old one, also when it is the same.
	key := w.guardOf(app.ID).Lock.Key
	w.ok("owner", "PATCH", path, `{"password":"open sesame"}`)
	if w.guardOf(app.ID).Lock.Key == key {
		t.Error("whoever is in stays in")
	}

	// Nothing readable is stored, and nothing about the password is written down.
	var stored, noted string
	w.must(w.st.DB.QueryRow(`SELECT lock_enc FROM app_guards WHERE app_id=?`, app.ID).Scan(&stored))
	w.must(w.st.DB.QueryRow(`SELECT detail FROM audit_log WHERE action='app.guard' ORDER BY at, id LIMIT 1`).Scan(&noted))
	if strings.Contains(stored, "sum") || strings.Contains(stored+noted, "sesame") || !strings.Contains(noted, `"password":true`) {
		t.Errorf("%s / %s", stored, noted)
	}

	// When it cannot be read any more, the site stays closed.
	_, err := w.st.DB.Exec(`UPDATE app_guards SET lock_enc='broken' WHERE app_id=?`, app.ID)
	w.must(err)
	w.applyRoutes(t.Context())
	if g := w.guardOf(app.ID); g == nil || g.Lock == nil || g.Lock.Fits("open sesame") || g.Lock.Fits("") {
		t.Errorf("%+v", g)
	}

	w.ok("owner", "PATCH", path, `{"password":"","from":[],"blocked":[]}`)
	if g := w.guardOf(app.ID); g != nil {
		t.Errorf("open to everybody again, but %+v", g)
	}
}

func TestGuardRules(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(nil, nil, nil)
	long := strings.Repeat("x", maxSitePassword+1)
	for body, want := range map[string]string{
		`{"password":"short"}`: "bad_password", `{"password":"` + long + `"}`: "bad_password", `{"password":" spaces "}`: "bad_password", `{"password":"line\nbreak"}`: "bad_password",
		`{"from":["office"]}`: "bad_address", `{"blocked":["1.2.3"]}`: "bad_address", `{"from":["0.0.0.0/0"]}`: "everybody", `{"blocked":["::/0"]}`: "everybody",
		`{"perMinute":9}`: "bad_limit", `{"perMinute":-1}`: "bad_limit", `{"perMinute":100001}`: "bad_limit",
		`{"open":["/*"]}`: "everything", `{"open":["health"]}`: "bad_page", `{"open":["/a*"]}`: "bad_page", `{"open":["/*/x"]}`: "bad_page", `{"open":["/a/../b"]}`: "bad_page",
		`{"open":["/a/.."]}`: "bad_page", `{"open":["/a b"]}`: "bad_page", `{"open":["/{http.request.host}"]}`: "bad_page", `{"open":["//x"]}`: "bad_page", `{"open":["/a%2f"]}`: "bad_page", `{"open":["/a?b"]}`: "bad_page",
	} {
		if status, code, _ := w.call("owner", "PATCH", "/apps/"+app.ID+"/guard", body); status != 400 || code != want {
			t.Errorf("%s: %d %s", body, status, code)
		}
	}
	for _, body := range []string{`{"password":"sixsix"}`, `{"open":["/","/a/","/a/b/*","/.well-known/x"]}`, `{"perMinute":10}`} {
		w.ok("owner", "PATCH", "/apps/"+app.ID+"/guard", body)
	}
}

// A server that receives its visitors itself has to know who may come in.
func TestGuardOnServer(t *testing.T) {
	w := newWeb(t)
	w.o.Fronts = &fakeFronts{}
	app := w.addApp(func(a *core.App) { a.Slug, a.ServerID = "blog", "srv_far" }, nil, nil)
	out := w.ok("owner", "PATCH", "/apps/"+app.ID+"/guard", `{"password":"open sesame"}`)
	if item(out, "item", "server") == "" || item(out, "item", "user") != core.GuardUser {
		t.Errorf("%v", out)
	}
	if r := w.o.Fronts.(*fakeFronts).of("srv_far"); len(r) != 1 || r[0].Guard == nil || r[0].Guard.Lock == nil {
		t.Errorf("the server was told %+v", r)
	}
}

func TestGuardWithAccounts(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(func(a *core.App) { a.Slug = "blog" }, nil, nil)
	path := "/apps/" + app.ID + "/guard"
	refused := func(body, want string) {
		t.Helper()
		if _, code, _ := w.call("owner", "PATCH", path, body); code != want {
			t.Errorf("%s: %s, want %s", body, code, want)
		}
	}
	refused(`{"people":["ada@example.com"]}`, "no_provider")
	world, domains := false, true
	w.o.Company = func(context.Context) (string, bool, bool, error) { return "Work", world, domains, nil }
	w.ok("owner", "POST", "/apps/"+app.ID+"/domains", `{"host":"blog.example.com","https":true}`)

	w.ok("owner", "PATCH", path, `{"password":"open sesame"}`)
	out := w.ok("owner", "PATCH", path, `{"people":[" Ada@Example.com","@example.com","","Web Team","@example.com"]}`)
	g := w.guardOf(app.ID)
	if g == nil || g.Lock != nil || g.People == nil || !slices.Equal(g.People.Who, []string{"ada@example.com", "@example.com", "Web Team"}) || g.People.Key == "" {
		t.Fatalf("%+v", g)
	}
	back := item(out, "item", "back").([]any)
	if item(out, "item", "company") != "Work" || !slices.Contains(back, any("https://blog.example.com"+core.CompanyBack)) {
		t.Errorf("%v", out)
	}
	if item(w.ok("owner", "GET", "/apps/"+app.ID, ""), "item", "guarded") != true {
		t.Error("the list calls it open")
	}
	// The same list keeps everybody in, another one asks all of them again.
	key := g.People.Key
	w.ok("owner", "PATCH", path, `{"people":["ada@example.com","@example.com","Web Team"],"perMinute":60}`)
	if w.guardOf(app.ID).People.Key != key {
		t.Error("everybody has to sign in again for nothing")
	}
	w.ok("owner", "PATCH", path, `{"people":["ada@example.com"]}`)
	if w.guardOf(app.ID).People.Key == key {
		t.Error("whoever was taken off the list stays in")
	}

	refused(`{"people":["ada@example.com"],"password":"open sesame"}`, "one_of_two")
	refused(`{"people":["@gmail.com"]}`, "everybody")
	refused(`{"people":["@"]}`, "bad_person")
	world = true
	refused(`{"people":["*"]}`, "everybody")
	domains = false
	refused(`{"people":["@example.org"]}`, "everybody")

	// What cannot be read keeps the site closed.
	_, err := w.st.DB.Exec(`UPDATE app_guards SET people_enc='broken' WHERE app_id=?`, app.ID)
	w.must(err)
	w.applyRoutes(t.Context())
	if g := w.guardOf(app.ID); g == nil || g.People == nil || g.People.Let(core.Member{ID: "1", Email: "ada@example.com"}) {
		t.Errorf("%+v", g)
	}
	w.ok("owner", "PATCH", path, `{"password":"open sesame"}`)
	if g := w.guardOf(app.ID); g.People != nil || g.Lock == nil {
		t.Errorf("%+v", g)
	}

	w.o.Fronts = &fakeFronts{}
	far := w.addApp(func(a *core.App) { a.Slug, a.ServerID = "far", "srv_far" }, nil, nil)
	if _, code, _ := w.call("owner", "PATCH", "/apps/"+far.ID+"/guard", `{"people":["ada@example.com"]}`); code != "visitors_elsewhere" {
		t.Errorf("a server that cannot ask for an account: %q", code)
	}
}
