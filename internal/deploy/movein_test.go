package deploy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/catalog"
	"github.com/boracomet/gocker/internal/core"
)

// oldPanel answers like Dokploy.
func oldPanel(t *testing.T) string {
	pages := map[string]string{
		"/api/project.all": `[{"name":"Shop","environments":[{"name":"live","applications":[{"applicationId":"a1","name":"web"},{"applicationId":"a2","name":"worker"},{"applicationId":"a3","name":"sent"},{"applicationId":"a4","name":"code"}],
			"compose":[{"composeId":"c1","name":"tools"}],"postgres":[{"postgresId":"d1","name":"main db"},{"postgresId":"d2","name":"other","appName":"shop-other-q1"}]}]}]`,
		"/api/application.one?applicationId=a1":             `{"name":"web","appName":"shop-web-x1","sourceType":"docker","dockerImage":"nginx:1.29","env":"DATABASE_URL=postgres://u:pw-secret-1@shop-main-z9:5432/db\nSTATS=postgres://u:p@shop-other-q1/x\nNAME=db","domains":[{"host":"shop.example.com","https":true,"port":80},{"host":"taken.example.com","https":true,"port":80}],"mounts":[{"type":"volume","volumeName":"v","mountPath":"/data"},{"type":"file","mountPath":"/etc/a.conf","content":"a=1"}]}`,
		"/api/application.one?applicationId=a2":             `{"name":"worker","appName":"shop-worker-x2","sourceType":"docker","dockerImage":"worker:1","env":"WEB=http://shop-web-x1:80/","memoryLimit":"999999g"}`,
		"/api/application.one?applicationId=a3":             `{"name":"sent","sourceType":"drop"}`,
		"/api/application.one?applicationId=a4":             `{"name":"code","appName":"shop-code-1","sourceType":"git","customGitUrl":"git@example.com:Acme/Code.git","customGitBranch":"main"}`,
		"/api/compose.one?composeId=c1":                     `{"name":"tools","appName":"shop-tools-1","sourceType":"raw","composeFile":"services:\n  ui:\n    image: ui:1\n    expose: [\"8080\"]\n    environment:\n      DB: postgres://u:p@shop-main-z9:5432/db\n","domains":[{"host":"tools.example.com","https":true,"serviceName":"ui"}],"mounts":[]}`,
		"/api/schedule.list?id=a1&scheduleType=application": `[{"name":"keep","command":"pg_dump -h shop-main-z9 db","cronExpression":"0 3 * * *","enabled":true},{"name":"odd","command":"x","cronExpression":"0 3 L * *","enabled":true}]`,
		"/api/schedule.list?id=c1&scheduleType=compose":     `[{"name":"tidy","command":"tidy","cronExpression":"0 4 * * *","serviceName":"ui","enabled":false}]`,
		"/api/postgres.one?postgresId=d1":                   `{"name":"main db","appName":"shop-main-z9","databaseName":"db","databaseUser":"u","databasePassword":"p@ss w\"rd","dockerImage":"postgres:15"}`,
		"/api/postgres.one?postgresId=d2":                   `{"name":"other","appName":"shop-other-q1","databaseName":"x","databaseUser":"u","databasePassword":"pw","dockerImage":"postgres:15"}`,
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := pages[r.URL.RequestURI()]
		if r.Header.Get("x-api-key") != "the-key" {
			w.WriteHeader(401)
		} else if !ok {
			w.WriteHeader(404)
		} else {
			fmt.Fprint(w, body)
		}
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func TestMoveIn(t *testing.T) {
	w := newWeb(t)
	w.o.Template = catalog.Get
	var tasks []string
	w.o.Tasks = func(_ context.Context, p *core.Principal, a core.App, x core.Task) error {
		if strings.Contains(x.Schedule, "L") {
			return core.Bad("schedule", "bad_schedule", core.T("Not a time.", "Zaman değil."))
		}
		tasks = append(tasks, fmt.Sprintf("%s: %s [%s] %s %v", a.Name, x.Command, x.Service, x.Schedule, x.Enabled))
		return nil
	}
	other := w.addApp(nil, nil, nil)
	w.must(w.st.AddDomain(bg, core.Domain{ID: "dom_1", AppID: other.ID, Host: "taken.example.com", Status: domainPending}))
	url := oldPanel(t)
	_, err := w.st.DB.Exec(`INSERT INTO repos (id, provider, full_name, clone_url, default_branch, webhook_secret_enc, created_at) VALUES ('rep_code','git','acme/code','https://example.com/acme/code','main','',1)`)
	w.must(err)

	out := w.ok("owner", "POST", "/movein/look", `{"panel":"dokploy","url":"`+url+`","key":"the-key"}`)
	raw, _ := json.Marshal(out)
	items := out["items"].([]any)
	if len(items) != 7 || strings.Contains(string(raw), "pw-secret-1") || strings.Contains(string(raw), "the-key") {
		t.Fatalf("%s", raw)
	}
	seen := map[string]map[string]any{}
	for _, i := range items {
		m := i.(map[string]any)
		seen[m["name"].(string)] = m
	}
	if x := seen["web"]; x["variables"] != 3.0 || x["volumes"] != 1.0 || x["files"] != 1.0 || x["tasks"] != 2.0 || len(x["domains"].([]any)) != 2 || x["blocked"] != nil || x["project"] != "Shop" || x["environment"] != "live" {
		t.Errorf("%v", x)
	}
	if seen["code"]["repoId"] != "rep_code" || seen["sent"]["blocked"] == nil {
		t.Errorf("%v %v", seen["code"], seen["sent"])
	}
	if apps, err := w.st.Apps(bg); err != nil || len(apps) != 1 {
		t.Errorf("looking made something: %v %v", apps, err)
	}

	out = w.ok("owner", "POST", "/movein/bring", `{"panel":"dokploy","url":"`+url+`","key":"the-key","items":[{"id":"a1"},{"id":"a2"},{"id":"a3"},{"id":"a4","repoId":"rep_code"},{"id":"c1"},{"id":"d1"}]}`)
	raw, _ = json.Marshal(out)
	if strings.Contains(string(raw), "pw-secret-1") {
		t.Errorf("%s", raw)
	}
	got := map[string]map[string]any{}
	for _, i := range out["items"].([]any) {
		m := i.(map[string]any)
		got[m["name"].(string)] = m
	}
	if len(got) != 6 || got["sent"]["error"] == nil || got["sent"]["appId"] != "" {
		t.Fatalf("%s", raw)
	}
	app := func(name string) core.App {
		t.Helper()
		if got[name]["error"] != nil {
			t.Fatalf("%s: %v", name, got[name]["error"])
		}
		a, err := w.st.App(bg, got[name]["appId"].(string))
		w.must(err)
		return a
	}
	db, web, worker, code, tools := app("main db"), app("web"), app("worker"), app("code"), app("tools")
	env := func(a core.App) []core.EnvVar { e, err := w.st.Env(bg, a.ID); w.must(err); return e }

	if db.TemplateID != "postgresql" || db.Desired != core.StateRunning || value(env(db), "POSTGRES_PASSWORD") != `p@ss w"rd` || value(env(db), "POSTGRES_USER") != "u" {
		t.Errorf("%+v %v", db, env(db))
	}
	if ds, err := w.st.Deployments(bg, db.ID, 5); err != nil || len(ds) != 1 {
		t.Errorf("a database starts at once: %v %v", ds, err)
	}
	for _, a := range []core.App{web, worker, code, tools} {
		if ds, err := w.st.Deployments(bg, a.ID, 5); err != nil || len(ds) != 0 || a.Desired != core.StateStopped {
			t.Errorf("%s started before its data was there: %v %v", a.Name, ds, err)
		}
		if a.ProjectID == "" || a.ProjectID != db.ProjectID || a.EnvironmentID != db.EnvironmentID {
			t.Errorf("%s is in %q %q", a.Name, a.ProjectID, a.EnvironmentID)
		}
	}
	if v := env(web); value(v, "DATABASE_URL") != "postgres://u:pw-secret-1@"+db.Slug+":5432/db" || value(v, "NAME") != "db" || value(v, "STATS") != "postgres://u:p@shop-other-q1/x" || !v[0].Secret {
		t.Errorf("%v", v)
	}
	if v := value(env(worker), "WEB"); v != "http://"+web.Slug+":80/" || worker.Port != 0 || worker.MemoryMB != 0 {
		t.Errorf("%s %+v", v, worker)
	}
	if notes, _ := json.Marshal(got["web"]); !strings.Contains(string(notes), "STATS still leads to “other”") || !strings.Contains(string(notes), "taken.example.com could not be added") || !strings.Contains(string(notes), `"domains":["shop.example.com"]`) {
		t.Errorf("%s", notes)
	}
	slices.Sort(tasks)
	if got, want := strings.Join(tasks, "\n"), "tools: tidy [ui] 0 4 * * * false\nweb: pg_dump -h "+db.Slug+" db [] 0 3 * * * true"; got != want {
		t.Errorf("tasks\n%s\nwant\n%s", got, want)
	}
	if web, _ := json.Marshal(got["web"]); !strings.Contains(string(web), "“odd (0 3 L * *)” could not be added. Not a time.") || !strings.Contains(string(web), "came along: 1.") || !strings.Contains(string(web), "or they run twice") {
		t.Errorf("%s", web)
	}
	if tools, _ := json.Marshal(got["tools"]); !strings.Contains(string(tools), "came along: 1.") || strings.Contains(string(tools), "run twice") {
		t.Errorf("%s", tools)
	}
	if files, err := w.st.ConfigFiles(bg, web.ID); err != nil || len(files) != 1 || files[0].Content != "a=1" {
		t.Errorf("%v %v", files, err)
	}
	if v, err := w.st.Volumes(bg, web.ID); err != nil || len(v) != 1 || v[0].Path != "/data" {
		t.Errorf("%v %v", v, err)
	}
	if code.RepoID != "rep_code" || code.Branch != "main" {
		t.Errorf("%+v", code)
	}
	if tools.Compose.Service != "ui" || tools.Port != 8080 || !tools.Web {
		t.Errorf("%+v", tools)
	}
	if text, err := w.st.ComposeText(bg, tools.ID); err != nil || !strings.Contains(text, "@"+db.Slug+":5432") {
		t.Errorf("%s %v", text, err)
	}
	if ds, err := w.st.Domains(bg, tools.ID); err != nil || len(ds) != 1 || ds[0].Host != "tools.example.com" || ds[0].Service != "" {
		t.Errorf("%v %v", ds, err)
	}

	if notes, _ := json.Marshal(got["main db"]["steps"]); !strings.Contains(string(notes), "pg_restore") || !strings.Contains(string(notes), "label=dev.gocker.app="+db.ID) {
		t.Errorf("%s", notes)
	}
	for _, i := range w.ok("owner", "POST", "/movein/look", `{"panel":"dokploy","url":"`+url+`","key":"the-key"}`)["items"].([]any) {
		if m := i.(map[string]any); m["here"] != (m["name"] != "sent" && m["name"] != "other") {
			t.Errorf("%v", m)
		}
	}

	// Once more, into the project that is there now.
	w.ok("owner", "POST", "/movein/bring", `{"panel":"dokploy","url":"`+url+`","key":"the-key","items":[{"id":"d2"}]}`)
	late := w.ok("owner", "POST", "/movein/bring", `{"panel":"dokploy","url":"`+url+`","key":"the-key","items":[{"id":"a1"}]}`)["items"].([]any)[0].(map[string]any)
	if e, err := w.st.Env(bg, late["appId"].(string)); err != nil || !strings.Contains(value(e, "DATABASE_URL"), "@"+db.Slug+":") || !strings.Contains(value(e, "STATS"), "@other/x") {
		t.Errorf("%v %v", e, err)
	}
	if ps, err := w.st.Projects(bg); err != nil || len(ps) != 1 || len(ps[0].Environments) != 1 {
		t.Errorf("%v %v", ps, err)
	}
}

func TestWhoMayMoveIn(t *testing.T) {
	w := newWeb(t)
	url := oldPanel(t)
	for _, path := range []string{"/movein/look", "/movein/bring"} {
		if code, _, _ := w.call("nobody", "POST", path, `{"panel":"dokploy","url":"`+url+`","key":"the-key","items":[{"id":"d1"}]}`); code != 403 && code != 404 {
			t.Errorf("%s: %d", path, code)
		}
		if code, why, _ := w.call("owner", "POST", path, `{"panel":"dokploy","url":"`+url+`","key":"wrong","items":[{"id":"d1"}]}`); code != 400 || why != "bad_key" {
			t.Errorf("%s: %d %s", path, code, why)
		}
	}
	if code, why, _ := w.call("owner", "POST", "/movein/bring", `{"panel":"dokploy","url":"`+url+`","key":"the-key","items":[]}`); code != 400 || why != "nothing_chosen" {
		t.Errorf("%d %s", code, why)
	}
}

func TestSwapHost(t *testing.T) {
	for _, c := range [][4]string{
		{"postgres://u:p@db:5432/db", "db", "main", "postgres://u:p@main:5432/db"},
		{"db", "db", "main", "db"}, {"shop-db-a1b2", "shop-db-a1b2", "main", "main"}, {"db:5432", "db", "main", "main:5432"},
		{"redis://x-1:1,x-1:2,x-1:3", "x-1", "r", "redis://r:1,r:2,r:3"}, {"http://db.example.com/", "db", "main", "http://db.example.com/"},
		{"http://my-db/", "db", "main", "http://my-db/"}, {"host=db:1 port=1", "db", "main", "host=main:1 port=1"}, {"db:latest", "db", "main", "db:latest"},
	} {
		if got := swapHost(c[0], c[1], c[2]); got != c[3] {
			t.Errorf("%s: %s, want %s", c[0], got, c[3])
		}
	}
	for in, want := range map[string]string{"pg_dump -h shop-db-a1b2 x": "pg_dump -h main x", "ping shop-db-a1b2": "ping main", "a shop-db-a1b2 shop-db-a1b2": "a main main", "cat my-shop-db-a1b2 shop-db-a1b2-old": "cat my-shop-db-a1b2 shop-db-a1b2-old"} {
		if got := swapName(in, "shop-db-a1b2", "main"); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
	for raw, want := range map[string]string{"https://GitHub.com/Acme/Shop.git": "github.com/acme/shop", "git@github.com:acme/shop.git": "github.com/acme/shop", "ssh://git@git.example.com:2222/a/b": "git.example.com/a/b", "": "", "acme": ""} {
		if got := repoAddress(raw); got != want {
			t.Errorf("%s: %s", raw, got)
		}
	}
}
