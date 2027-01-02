package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	seal "github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

type audit struct{}

func (audit) Record(context.Context, *core.Principal, string, string, string, map[string]any) {}

type panel struct {
	*testing.T
	s   *Shelf
	who *core.Principal
	r   *gin.Engine
}

var (
	owner = &core.Principal{UserID: "user_1", RoleID: core.RoleOwner, Caps: []core.Cap{core.CapAll}}
	admin = &core.Principal{UserID: "user_2", RoleID: core.RoleAdmin, Caps: []core.Cap{core.CapAll}}
	dev   = &core.Principal{UserID: "user_3", Caps: []core.Cap{core.CapAppsCreate}, Grants: []core.Grant{{Kind: core.GrantApp, TargetID: "*", Level: core.LevelManage}}}
)

func newPanel(t *testing.T) *panel {
	t.Helper()
	gin.SetMode(gin.TestMode)
	box, err := seal.Open(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, filepath.Join(t.TempDir(), "x.db")), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p := &panel{T: t, who: owner, r: gin.New()}
	p.s = NewShelf(Options{Store: st, Audit: audit{}, Confirm: func(*gin.Context) {}})
	p.s.Routes(p.r.Group("/open"), p.r.Group("/api", func(c *gin.Context) { httpx.SetUser(c, p.who) }))
	return p
}

// call sends a request and returns the status, the error code and the answer.
func (p *panel) call(method, path, body string, out any) (int, string) {
	p.Helper()
	w := httptest.NewRecorder()
	p.r.ServeHTTP(w, httptest.NewRequest(method, "/api"+path, strings.NewReader(body)))
	var failed struct{ Error struct{ Code string } }
	_ = json.Unmarshal(w.Body.Bytes(), &failed)
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			p.Fatalf("%s %s: %v in %s", method, path, err, w.Body)
		}
	}
	return w.Code, failed.Error.Code
}

func (p *panel) app(a core.App, env []core.EnvVar, vols []core.Volume) core.App {
	p.Helper()
	a.ID = core.NewID("app")
	a.Slug, a.Name, a.CreatedBy, a.Desired = strings.ReplaceAll(a.ID, "_", "-"), "Shop", "user_1", core.StateRunning
	if a.Driver == "" {
		a.Driver = core.DriverDocker
	}
	if err := p.s.o.Store.CreateApp(context.Background(), a, env, vols); err != nil {
		p.Fatal(err)
	}
	return a
}

type items struct{ Items []Template }

func (p *panel) more() []Template {
	p.Helper()
	var got items
	if code, _ := p.call("GET", "/catalog", "", &got); code != 200 || len(got.Items) < len(All())+len(elsewhere) {
		p.Fatalf("%d with %d apps", code, len(got.Items))
	}
	return got.Items[:len(got.Items)-len(All())-len(elsewhere)]
}

func TestSaveAsReadyMade(t *testing.T) {
	p := newPanel(t)
	app := p.app(core.App{Source: core.SourceImage, Image: "shop:1.2", RunCmd: "run", BeforeCmd: "migrate", Port: 80, Web: true, HealthPath: "/up", MemoryMB: 300}, []core.EnvVar{
		{Key: "API_KEY", Value: "from-the-company", Secret: true}, {Key: "DB_PASSWORD", Value: "hunter2hunter2", Secret: true},
		{Key: "EMPTY"}, {Key: "FORMAT", Value: "{{name}} {{day}}"}, {Key: "TITLE", Value: "Our shop"},
	}, []core.Volume{{Name: "data", Path: "/data"}})
	body := fmt.Sprintf(`{"appId":%q,"name":"Company shop","description":"As we use it","make":["DB_PASSWORD"],"ask":["TITLE"]}`, app.ID)
	var saved struct{ Item Template }
	if code, _ := p.call("POST", "/catalog", body, &saved); code != 200 {
		t.Fatal(code)
	}

	got := p.more()
	if len(got) != 1 || got[0].ID != saved.Item.ID || got[0].From != "own" || got[0].Name != "Company shop" || got[0].Description.TR != "As we use it" || got[0].MemoryMB != 300 {
		t.Fatalf("on the shelf: %+v", got)
	}
	if raw, _ := json.Marshal(got); strings.Contains(string(raw), "hunter2") || strings.Contains(string(raw), "from-the-company") {
		t.Errorf("a secret left the panel: %s", raw)
	}
	tpl, ok := p.s.Get(saved.Item.ID)
	if !ok || tpl.Image != "shop:1.2" || tpl.Command != "run" || tpl.Before != "migrate" || tpl.Port != 80 || !tpl.Web || tpl.HealthPath != "/up" || len(tpl.Volumes) != 1 || tpl.Volumes[0].Path != "/data" {
		t.Fatalf("template: %+v", tpl)
	}
	if _, err := tpl.Render("x", nil); err == nil {
		t.Error("the key of the company was neither asked for nor missed")
	}
	env, err := tpl.Render("x", map[string]string{"API_KEY": "another"})
	if err != nil {
		t.Fatal(err)
	}
	if v := value(env, "DB_PASSWORD"); len(v) < 20 || value(env, "API_KEY") != "another" || value(env, "TITLE") != "Our shop" || value(env, "FORMAT") != "{{name}} {{day}}" || len(env) != 4 {
		t.Errorf("variables: %+v", env)
	}
	var body2 string
	if err := p.s.o.Store.DB.QueryRow(`SELECT body_enc FROM recipes`).Scan(&body2); err != nil || strings.Contains(body2, "shop") {
		t.Errorf("not sealed: %q %v", body2, err)
	}

	if code, _ := p.call("DELETE", "/catalog/"+saved.Item.ID, "", nil); code != 200 || len(p.more()) != 0 {
		t.Errorf("not removed: %d", code)
	}
	if code, _ := p.call("DELETE", "/catalog/postgresql", "", nil); code != 404 {
		t.Errorf("ours was removed: %d", code)
	}
}

// A saved database stays one: with its lines for other apps, and in its place on the shelf.
func TestSavedDatabaseStaysOne(t *testing.T) {
	p := newPanel(t)
	like := "postgresql"
	for range 2 { // also one that was made from a saved one
		app := p.app(core.App{Source: core.SourceTemplate, TemplateID: like, Image: "postgres:18-alpine", Port: 5432}, []core.EnvVar{
			{Key: "POSTGRES_DB", Value: "app"}, {Key: "POSTGRES_PASSWORD", Value: "hunter2hunter2", Secret: true}, {Key: "POSTGRES_USER", Value: "app"},
		}, []core.Volume{{Name: "data", Path: "/var/lib/postgresql"}})
		var saved struct{ Item Template }
		p.call("POST", "/catalog", fmt.Sprintf(`{"appId":%q,"name":"Ours","make":["POSTGRES_PASSWORD"]}`, app.ID), &saved)
		tpl, ok := p.s.Get(saved.Item.ID)
		env, err := tpl.Render("db", nil)
		if !ok || err != nil || tpl.Category != categoryDatabase || tpl.Web || len(tpl.Connect("db", env)) != 6 {
			t.Fatalf("%v %v %+v", ok, err, tpl)
		}
		if tpl.Like != "postgresql" { // backups write a database out only when they know it
			t.Errorf("it forgot what it is: %q", tpl.Like)
		}
		if tpl.Port != 5432 {
			t.Error("the port is lost, so nobody would notice whether it works")
		}
		like = tpl.Like // what an app that is made from it says it is
	}
}

func TestWhatCannotBeSaved(t *testing.T) {
	p := newPanel(t)
	const file = "services:\n  web:\n    image: nginx:1.30\n"
	compose := core.App{Source: core.SourceCompose, Driver: core.DriverCompose, Port: 80, Web: true, Compose: core.Compose{Service: "web", Text: file}}
	trusted := compose
	trusted.Compose.Trusted = true
	good, withFiles := p.app(compose, nil, nil), p.app(core.App{Source: core.SourceImage, Image: "x:1"}, nil, nil)
	if err := p.s.o.Store.SetConfigFiles(context.Background(), withFiles.ID, []core.ConfigFile{{Path: "/etc/x.conf", Content: "x"}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		who  *core.Principal
		app  string
		name string
		code string
	}{
		{owner, p.app(trusted, nil, nil).ID, "x", errReaches.Code},
		{owner, p.app(core.App{Source: core.SourceUpload}, nil, nil).ID, "x", errNoCopy.Code},
		{owner, withFiles.ID, "x", errHasFiles.Code},
		{owner, "app_nope", "x", "not_found"},
		{owner, good.ID, " ", "bad_recipe"},
		{dev, good.ID, "x", "forbidden"},
		{&core.Principal{Caps: []core.Cap{core.CapSettings}}, good.ID, "x", "not_found"},
		{&core.Principal{Caps: []core.Cap{core.CapAll}, ReadOnly: true}, good.ID, "x", "forbidden"},
		{admin, good.ID, "x", ""},
	} {
		p.who = c.who
		if _, code := p.call("POST", "/catalog", fmt.Sprintf(`{"appId":%q,"name":%q}`, c.app, c.name), nil); code != c.code {
			t.Errorf("%s: %q, want %q", c.app, code, c.code)
		}
	}
	p.who = owner
	if got := p.more(); len(got) != 1 {
		t.Fatalf("%d saved", len(got))
	} else if tpl, _ := p.s.Get(got[0].ID); tpl.Compose != file || tpl.Service != "web" || tpl.Image != "" {
		t.Errorf("%+v", tpl)
	}
}

const listFile = `# apps of a company
apps:
  - id: notes
    name: Notes
    description: For the team
    icon: note
    memory: 256
    minutes: 5
    image: notes:3
    port: 8080
    health: /ok
    volumes: {data: /data}
    variables:
      - {name: LIMIT, value: 50}
      - {name: TITLE, value: Notes, ask: true, label: {en: Title, tr: Başlık}}
      - {name: PASSWORD, make: true}
      - {name: LICENSE, secret: true}
  - id: shop
    name: Shop
    description: {en: The shop, tr: Mağaza}
    service: web
    port: 80
    compose: |
      services:
        web:
          image: shop:1
          environment:
            DB: ${DB_PASSWORD}
        db:
          image: postgres:18
    variables:
      - {name: DB_PASSWORD, make: true}
  - {id: Bad ID, name: x, image: "x:1"}
  - {id: both, name: x, image: "x:1", compose: "services: {a: {image: x}}"}
  - {id: typo, name: x, image: "x:1", prot: 80}
  - {id: shop, name: Again, image: "x:1"}
  - {id: lost, name: x, port: 80, service: nope, compose: "services: {a: {image: x}}"}
`

// serve answers with what text holds at that moment, and counts.
func (p *panel) serve(text *string) (address string, asked *int) {
	asked = new(int)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*asked++
		switch {
		case r.URL.Path == "/away":
			http.Redirect(w, r, "http://127.0.0.1/", http.StatusFound)
		case *text == "":
			w.WriteHeader(http.StatusNotFound)
		default:
			fmt.Fprint(w, *text)
		}
	}))
	p.Cleanup(srv.Close)
	p.s.http.Transport.(*http.Transport).TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig
	return srv.URL + "/apps.yaml", asked
}

func TestListOfTheOwner(t *testing.T) {
	p := newPanel(t)
	text := listFile
	address, asked := p.serve(&text)
	set := func(u string) string { return fmt.Sprintf(`{"url":%q}`, u) }

	if p.more(); *asked != 0 {
		t.Error("a list was asked for before anybody wanted one")
	}
	p.who = admin
	if code, why := p.call("PUT", "/catalog/list", set(address), nil); code != 403 || why != "owner_only" {
		t.Errorf("an administrator chose the list: %d %s", code, why)
	}
	p.who = &core.Principal{UserID: "user_1", RoleID: core.RoleOwner, Caps: []core.Cap{core.CapAll}, TokenID: "tok"}
	if code, _ := p.call("PUT", "/catalog/list", set(address), nil); code != 403 {
		t.Errorf("a key without full rights chose the list: %d", code)
	}
	p.who = owner
	for _, bad := range []string{"http://example.com/a.yaml", "https://me:secret@example.com/a", "example.com", "file:///etc/passwd"} {
		if _, why := p.call("PUT", "/catalog/list", set(bad), nil); why != errListURL.Code {
			t.Errorf("%s: %q", bad, why)
		}
	}
	if _, why := p.call("PUT", "/catalog/list", set(strings.Replace(address, "/apps.yaml", "/away", 1)), nil); why != errListAway.Code {
		t.Errorf("it followed the way out of https: %q", why)
	}

	var l list
	if code, _ := p.call("PUT", "/catalog/list", set(address), &l); code != 200 || l.URL != address || l.ReadAt == 0 || l.Problem != nil {
		t.Fatalf("%d %+v", code, l)
	}
	told := ""
	for _, x := range l.Problems {
		told += x.EN + "\n"
	}
	for _, want := range []string{"Bad ID was left out", "both was left out", "typo was left out", `unknown field "prot"`, "shop was left out", "lost was left out"} {
		if !strings.Contains(told, want) {
			t.Errorf("%q is missing in\n%s", want, told)
		}
	}
	got := p.more()
	if len(got) != 2 || got[0].ID != "list_notes" || got[0].From != "list" || got[1].ID != "list_shop" || got[1].Description.TR != "Mağaza" {
		t.Fatalf("on the shelf: %+v", got)
	}
	notes, _ := p.s.Get("list_notes")
	env, err := notes.Render("notes", map[string]string{"LICENSE": "abc"})
	if err != nil || value(env, "LIMIT") != "50" || value(env, "TITLE") != "Notes" || len(value(env, "PASSWORD")) < 20 || notes.StartTime.Minutes() != 5 || notes.HealthPath != "/ok" {
		t.Errorf("%v %+v", err, env)
	}
	if shop, ok := p.s.Get("list_shop"); !ok || shop.Service != "web" || !strings.Contains(shop.Compose, "image: shop:1") {
		t.Errorf("shop: %+v", shop)
	}

	// What does not work leaves everything as it was, and says so.
	before := *asked
	if p.more(); *asked != before {
		t.Error("it was read again at once")
	}
	late := func() {
		l, _ := p.s.list(context.Background())
		l.TriedAt -= listAge.Milliseconds() + 1
		if err := p.s.o.Store.SetSetting(context.Background(), listSetting, l); err != nil {
			t.Fatal(err)
		}
	}
	text = ""
	late()
	if got := p.more(); len(got) != 2 || *asked != before+1 {
		t.Errorf("%d apps after %d questions", len(got), *asked-before)
	}
	if p.more(); *asked != before+1 {
		t.Error("a list that is away is asked for at every visit")
	}
	if p.call("GET", "/catalog/list", "", &l); l.Problem == nil || l.Problem.EN != errListAway.Message.EN {
		t.Errorf("nobody learns about it: %+v", l)
	}
	text = "apps: [{id: only, name: Only, image: 'only:1'}]"
	l = list{}
	if p.call("POST", "/catalog/list/read", "", &l); l.Problem != nil || len(l.Problems) != 0 {
		t.Errorf("%+v", l)
	}
	if got := p.more(); len(got) != 1 || got[0].ID != "list_only" {
		t.Errorf("%+v", got)
	}
	if code, _ := p.call("DELETE", "/catalog/list_only", "", nil); code != 404 {
		t.Errorf("one of a list was removed: %d", code)
	}
	if code, _ := p.call("PUT", "/catalog/list", set(""), nil); code != 200 || len(p.more()) != 0 {
		t.Errorf("the list is still there: %d", code)
	}
}

func TestReadList(t *testing.T) {
	growing := "x0: &x0 [a, a, a, a, a, a, a, a, a, a]\n"
	for i := range 12 {
		growing += fmt.Sprintf("x%d: &x%d [%s*x%d]\n", i+1, i+1, strings.Repeat(fmt.Sprintf("*x%d, ", i), 9), i)
	}
	growing += "apps: [{id: a, name: a, image: 'a:1', variables: *x12}]"
	for name, text := range map[string]string{
		"nothing": "", "a page": "<!doctype html><title>404</title>", "other": "items: []", "empty": "apps: []", "not a list": "apps: 5",
		"growing": growing, "tabs": "apps:\n\t- id: a",
	} {
		if good, _, err := readList([]byte(text)); err == nil {
			t.Errorf("%s: %+v", name, good)
		}
	}
	if good, problems, err := readList([]byte(`{"apps":[{"id":"a","name":"A","image":"a:1"}]}`)); err != nil || len(good) != 1 || len(problems) != 0 {
		t.Errorf("JSON: %v %v", err, problems)
	}
	many := "apps:\n" + strings.Repeat("  - {id: a, name: a, image: 'a:1'}\n", maxListed+1)
	if _, _, err := readList([]byte(many)); err == nil {
		t.Error("too many")
	}
}

// The example in the guide is what people copy.
func TestListInTheGuide(t *testing.T) {
	raw, err := os.ReadFile("../../docs/guide/first-app.md")
	if err != nil {
		t.Fatal(err)
	}
	_, text, _ := strings.Cut(string(raw), "```yaml\napps:")
	text, _, _ = strings.Cut(text, "```")
	good, problems, err := readList([]byte("apps:" + text))
	if err != nil || len(good) != 2 || len(problems) != 0 {
		t.Fatalf("%d apps, %v, %v", len(good), problems, err)
	}
	for _, r := range good {
		tpl, err := r.template(r.ID, "list")
		if err != nil {
			t.Fatal(err)
		}
		values := map[string]string{}
		if r.ID == "notes" {
			values["LICENSE_KEY"] = "abc"
		}
		if _, err := tpl.Render("x", values); err != nil {
			t.Errorf("%s: %v", r.ID, err)
		}
	}
}

// What a variable of somebody else is called has no meaning here, and its value stays as it was typed.
func TestVariablesOfOthersStayAsTheyAre(t *testing.T) {
	r := recipe{Name: "x", Image: "x:1", Variables: []variable{{Name: "address", Ask: true}, {Name: "https", Ask: true}}}
	tpl, err := r.template("list_x", "list")
	if err != nil {
		t.Fatal(err)
	}
	env, err := tpl.Render("x", map[string]string{"address": "https://a.example.com/", "https": "on"})
	if err != nil || value(env, "address") != "https://a.example.com/" || value(env, "https") != "on" {
		t.Errorf("%v %+v", err, env)
	}
}

// A copy of one from the list keeps its time to start, and a key of several lines can be typed again.
func TestSavedAgain(t *testing.T) {
	p := newPanel(t)
	r := recipe{ID: "slow", Name: "Slow", Image: "slow:1", Minutes: 20}
	if err := p.s.replace(context.Background(), list{}, []recipe{r}); err != nil {
		t.Fatal(err)
	}
	app := p.app(core.App{Source: core.SourceImage, TemplateID: "list_slow", Image: "slow:1"}, []core.EnvVar{{Key: "KEY", Value: "one\ntwo", Secret: true}}, nil)
	var saved struct{ Item Template }
	p.call("POST", "/catalog", fmt.Sprintf(`{"appId":%q,"name":"Ours"}`, app.ID), &saved)
	tpl, _ := p.s.Get(saved.Item.ID)
	if tpl.StartTime.Minutes() != 20 || len(tpl.Fields) != 1 || !tpl.Fields[0].Lines || tpl.Like != "" {
		t.Errorf("%+v", tpl)
	}
}
