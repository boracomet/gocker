package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// statePanel has one app with everything a file can say.
func statePanel(t *testing.T) *fakePanel {
	f := newFake(t)
	signIn(t, f)
	f.json("GET /apps", `{"items":[
		{"id":"app_shop","slug":"shop","name":"Shop","level":"manage","source":"git","driver":"docker","repoId":"r1","repoName":"acme/shop","branch":"main","buildMethod":"auto","port":3000,"web":true,"autoDeploy":true,"memoryMb":512,"cpuMilli":500,"copies":1,"tags":["web"],"environmentId":"env_live","projectId":"prj_1","currentDeploymentId":"dep_1","fromFile":["healthPath"],"healthPath":"/up",
		 "domains":[{"id":"dom_1","host":"shop.example.com","https":true},{"id":"dom_2","host":"old.example.com","https":true}]},
		{"id":"app_seen","slug":"seen","name":"Seen","level":"view","source":"image","driver":"docker","copies":1},
		{"id":"app_pre","slug":"shop-pr-1","name":"Preview","level":"manage","source":"git","copies":1,"preview":{"of":"app_shop"}}]}`)
	f.json("GET /projects", `{"items":[{"id":"prj_1","name":"Store","level":"manage","environments":[{"id":"env_live","name":"Live","level":"manage"},{"id":"env_test","name":"Test","level":"view"}]}]}`)
	f.json("GET /projects/prj_1/env", `{"items":[{"key":"REGION","value":"eu","secret":false}]}`)
	f.json("GET /environments/env_live/env", `{"items":[]}`)
	f.json("GET /apps/app_shop", `{"item":{"id":"app_shop"},"volumes":[{"name":"data","path":"/data"}]}`)
	f.json("GET /apps/app_shop/env", `{"items":[{"key":"LOG_LEVEL","value":"info","secret":false,"build":false,"shared":""},{"key":"STRIPE","value":"","secret":true,"build":false,"shared":""},{"key":"NPM","value":"","secret":true,"build":true,"shared":""},{"key":"MAIL_PASSWORD","value":"hunter2hunter2","secret":false,"build":false,"shared":""},{"key":"SMTP","value":"smtp.example.com","secret":false,"build":false,"shared":"SMTP_HOST"}]}`)
	f.json("GET /apps/app_shop/tasks", `{"items":[{"id":"task_1","name":"night","command":"npm run clean","service":"","schedule":"0 3 * * *","timeout":3600,"enabled":true}]}`)
	f.json("GET /apps/app_shop/guard", `{"item":{"password":true,"from":["10.0.0.0/8"],"both":false,"blocked":[],"open":[],"perMinute":0}}`)
	f.json("GET /checks", `{"items":[{"id":"chk_1","name":"Front page","url":"https://shop.example.com","method":"GET","every":60,"timeout":10,"expect":0,"keyword":"","fails":2,"enabled":true}]}`)
	return f
}

func writeFile(t *testing.T, text string) string {
	name := filepath.Join(t.TempDir(), "panel.yaml")
	if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func changesOf(f *fakePanel) (out []string) {
	return slices.DeleteFunc(f.requests(), func(r string) bool { return strings.HasPrefix(r, "GET ") })
}

func TestExportWritesNoSecret(t *testing.T) {
	statePanel(t)
	r := gocker(t, "export")
	r.want(t, 0, "repo: acme/shop", "- shop.example.com", "LOG_LEVEL: info", "- STRIPE", "- MAIL_PASSWORD", "build-secrets:", "SMTP: SMTP_HOST", "REGION: eu", "password: true", "name: Front page", "cpu: 0.5")
	for _, bad := range []string{"hunter2", "shop-pr-1", "health:", "smtp.example.com", "seen:"} {
		if strings.Contains(r.out, bad) {
			t.Errorf("%q is in the file:\n%s", bad, r.out)
		}
	}
	for _, want := range []string{"shop: MAIL_PASSWORD", "seen", "Store / Test"} {
		if !strings.Contains(r.err, want) {
			t.Errorf("not told: %q in %s", want, r.err)
		}
	}
	if r := gocker(t, "export", "store"); r.code != 0 || strings.Contains(r.out, "Front page") || !strings.Contains(r.out, "  shop:") {
		t.Errorf("one project: %+v", r)
	}
	gocker(t, "export", "nope").want(t, 1, "no project called nope")
}

// What was just written is what is there. The one difference is a variable that is marked as a secret from now on.
func TestExportThenApplyChangesNothing(t *testing.T) {
	f := statePanel(t)
	text := strings.Replace(gocker(t, "export").out, "- MAIL_PASSWORD\n", "- STRIPE\n", 1)
	text = strings.Replace(text, "- STRIPE\n", "", 1)
	text = strings.Replace(text, "      LOG_LEVEL: info\n", "      LOG_LEVEL: info\n      MAIL_PASSWORD: hunter2hunter2\n", 1)
	r := gocker(t, "apply", writeFile(t, text), "--yes", "--delete")
	r.want(t, 0, "already as the file says", "left alone: seen")
	if got := changesOf(f); len(got) > 0 {
		t.Errorf("%v\n%s", got, r.out)
	}
}

const changedShop = `
apps:
  shop:
    memory: 1024
    env: {LOG_LEVEL: debug, NEW: "1"}
    secrets: [STRIPE, MAIL_PASSWORD]
    build-secrets: [NPM]
    shared: {SMTP: SMTP_HOST}
    volumes: {files: /files}
    domains: [shop.example.com, new.example.com]
    tasks:
      - {name: night, schedule: 0 4 * * *, command: npm run clean}
      - {name: hour, schedule: "@hourly", command: date}
    access: {from: [10.1.2.3/8, 192.0.2.7]}
`

func answerChanges(f *fakePanel) {
	for _, r := range []string{"PATCH /apps/app_shop", "PUT /apps/app_shop/env", "PUT /apps/app_shop/volumes"} {
		f.json(r, `{"needsDeploy":true}`)
	}
	for _, r := range []string{"PATCH /apps/app_shop/guard", "POST /apps/app_shop/domains", "DELETE /apps/app_shop/domains/dom_2", "PUT /apps/app_shop/tasks/task_1", "POST /apps/app_shop/tasks"} {
		f.json(r, `{}`)
	}
}

func TestApplyShowsFirstAndAsks(t *testing.T) {
	f := statePanel(t)
	answerChanges(f)
	file := writeFile(t, changedShop)
	seen := []string{"~ memory: 512 → 1024", "~ env LOG_LEVEL: info → debug", "+ env NEW: 1", "MAIL_PASSWORD: becomes a secret", "+ volumes files: /files", "+ domains new.example.com", "tasks night, schedule: 0 3 * * * → 0 4 * * *", "+ tasks hour", "10.0.0.0/8, 192.0.2.7", "domains old.example.com"}
	r := gocker(t, "apply", file)
	r.want(t, 1, append(seen, "add --yes")...)
	answers := func(text string) func(*session) {
		return func(s *session) { s.keyboard, s.Stdin = true, strings.NewReader(text) }
	}
	runWith(t, answers("no\n"), "apply", file).want(t, 1, "Nothing was changed.")
	if got := changesOf(f); len(got) > 0 {
		t.Fatalf("changed without a yes: %v", got)
	}
	runWith(t, answers("yes\n"), "apply", file).want(t, 0, "The panel is as the file says", "gocker deploy shop")
	got := changesOf(f)
	want := []string{"PUT /apps/app_shop/env", "PATCH /apps/app_shop", "PUT /apps/app_shop/volumes", "PATCH /apps/app_shop/guard", "PUT /apps/app_shop/tasks/task_1", "POST /apps/app_shop/tasks", "POST /apps/app_shop/domains"}
	if !slices.Equal(got, want) {
		t.Errorf("asked for %v", got)
	}
	if b := f.body("PATCH /apps/app_shop"); b != `{"memoryMb":1024}` {
		t.Errorf("only what differs: %s", b)
	}
	if b := f.body("PUT /apps/app_shop/volumes"); !strings.Contains(b, `"/data"`) || !strings.Contains(b, `"/files"`) {
		t.Errorf("storage got lost: %s", b)
	}
	env := f.body("PUT /apps/app_shop/env")
	for _, part := range []string{`{"key":"STRIPE","value":null,"secret":true}`, `{"key":"SMTP","value":null,"secret":false}`, `{"key":"MAIL_PASSWORD","value":null,"secret":true,"build":false}`, `{"key":"LOG_LEVEL","value":"debug"`} {
		if !strings.Contains(env, part) {
			t.Errorf("%s is missing in %s", part, env)
		}
	}
}

func TestApplyTakesAwayOnlyWhenTold(t *testing.T) {
	f := statePanel(t)
	answerChanges(f)
	file := writeFile(t, "apps:\n  shop:\n    env: {LOG_LEVEL: info}\n    domains: [shop.example.com]\n")
	gocker(t, "apply", file, "--yes").want(t, 0, "--delete takes it away", "domains old.example.com", "env MAIL_PASSWORD")
	if got := changesOf(f); len(got) > 0 {
		t.Fatalf("deleted without being told: %v", got)
	}
	gocker(t, "apply", file, "--yes", "--delete").want(t, 0, "- domains old.example.com", "- env MAIL_PASSWORD")
	if got := changesOf(f); !slices.Equal(got, []string{"PUT /apps/app_shop/env", "DELETE /apps/app_shop/domains/dom_2"}) {
		t.Errorf("%v", got)
	}
	if env := f.body("PUT /apps/app_shop/env"); strings.Contains(env, "MAIL_PASSWORD") || !strings.Contains(env, "STRIPE") || !strings.Contains(env, "NPM") {
		t.Errorf("secrets are not named by env alone: %s", env)
	}
}

func TestApplyStopsBeforeAnythingIsChanged(t *testing.T) {
	f := statePanel(t)
	f.json("GET /repos", `{"items":[]}`)
	for text, want := range map[string]string{
		"apps: {shop: {secrets: [STRIPE, MISSING]}}":                        "shop: MISSING",
		"apps: {shop: {env: {STRIPE: x}}}":                                  "is a secret on the panel",
		"apps: {shop: {repo: acme/other}}":                                  "cannot change that",
		"apps: {shop: {health: /other}}":                                    "comes from gocker.yaml",
		"apps: {shop: {project: Store, environment: Nope}}":                 "There are: Live, Test",
		"apps: {shop: {project: Nope}}":                                     "no project called Nope",
		"apps: {shop: {domains: [{host: shop.example.com, https: false}]}}": "in another way",
		"apps: {seen: {port: 1}}":                                           "may not change seen",
		"apps: {new: {port: 1}}":                                            "where it comes from",
		"apps: {new: {repo: acme/new}}":                                     "not connected",
		"projects: {Store: {environments: {Test: {env: {A: b}}}}}":          "may not change Store / Test",
		"projects: {Other: {}}":                                             "at least one environment",
		"apps: {shop: {memori: 1}}":                                         "no setting called memori",
	} {
		gocker(t, "apply", writeFile(t, text), "--yes").want(t, 1, want)
	}
	gocker(t, "apply", filepath.Join(t.TempDir(), "nothing.yaml")).want(t, 1, "could not be opened")
	if got := changesOf(f); len(got) > 0 {
		t.Errorf("changed all the same: %v", got)
	}
}

// A new app must not be open to everybody while its password is on the way, and must not start without its secrets.
func TestApplyMakesAnApp(t *testing.T) {
	f := statePanel(t)
	f.json("GET /repos", `{"items":[{"id":"r9","fullName":"acme/blog"}]}`)
	f.json("POST /projects", `{"item":{}}`)
	made := false
	f.handle("POST /projects", func(w http.ResponseWriter, _ *http.Request) {
		made = true
		f.json("GET /projects", `{"items":[{"id":"prj_0","name":"Blogs","level":"manage","environments":[{"id":"env_b","name":"Live","level":"manage"}]},{"id":"prj_1","name":"Store","level":"manage","environments":[]}]}`)
		_, _ = io.WriteString(w, `{"item":{}}`)
	})
	app := `{"id":"app_new","slug":"blog","name":"blog","level":"manage","source":"git","driver":"docker","repoName":"acme/blog","branch":"main","port":3000,"web":true,"autoDeploy":true,"copies":1,"environmentId":"env_b"}`
	f.json("POST /apps", `{"item":`+app+`,"deployment":{"id":"dep_n","number":1}}`)
	f.json("GET /apps/app_new", `{"item":`+app+`,"volumes":[]}`)
	f.json("GET /apps/app_new/env", `{"items":[{"key":"KEY","value":"","secret":true}]}`)
	f.json("GET /apps/app_new/tasks", `{"items":[]}`)
	f.json("GET /apps/app_new/guard", `{"item":{"password":false}}`)
	for _, r := range []string{"PATCH /apps/app_new", "PATCH /apps/app_new/guard", "POST /apps/app_new/domains"} {
		f.json(r, `{}`)
	}
	file := writeFile(t, "projects: {Blogs: {environments: {Live: }}}\napps:\n  blog:\n    name: My blog\n    repo: acme/blog\n    project: Blogs\n    port: 3000\n    copies: 2\n    secrets: [KEY]\n    access: {password: true, limit: 300}\n    domains: [{host: blog.example.com, https: false}]\n")
	gocker(t, "apply", file, "--yes").want(t, 1, "blog: KEY", "Nothing was changed")
	if made || len(changesOf(f)) > 0 {
		t.Fatal("began although a secret is missing")
	}
	typed := []string{"s3cret-value", "visitors-word"}
	r := runWith(t, func(s *session) {
		s.keyboard = true
		s.readHidden = func() (string, error) { v := typed[0]; typed = typed[1:]; return v, nil }
	}, "apply", file, "--yes")
	r.want(t, 0, "blog (new)", "+ secret KEY", "+ access password", "+ access limit: 300", "blog.example.com, https false", "gocker versions blog")
	if strings.Contains(r.out+r.err, "s3cret-value") || strings.Contains(r.out+r.err, "visitors-word") {
		t.Error("a secret was printed")
	}
	if got := changesOf(f); !slices.Equal(got, []string{"POST /projects", "POST /apps", "PATCH /apps/app_new", "PATCH /apps/app_new/guard", "POST /apps/app_new/domains"}) {
		t.Errorf("order: %v", got)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(f.body("POST /apps")), &body); err != nil {
		t.Fatal(err)
	}
	if body["slug"] != "blog" || body["repoId"] != "r9" || body["environmentId"] != "env_b" || body["address"] != false || body["port"] != 3000.0 {
		t.Errorf("made with %v", body)
	}
	if !strings.Contains(f.body("POST /apps"), `"value":"s3cret-value"`) || !strings.Contains(f.body("PATCH /apps/app_new"), `"copies":2`) || f.body("PATCH /apps/app_new/guard") != `{"password":"visitors-word","perMinute":300}` {
		t.Errorf("%s\n%s\n%s", f.body("POST /apps"), f.body("PATCH /apps/app_new"), f.body("PATCH /apps/app_new/guard"))
	}
}

func TestApplySaysWhereItStopped(t *testing.T) {
	f := statePanel(t)
	f.answer("PATCH /apps/app_shop", 400, `{"error":{"code":"bad_memory","message":{"en":"That is too much memory.","tr":"Bu kadar bellek yok."}}}`)
	gocker(t, "apply", writeFile(t, "apps: {shop: {memory: 99999999}}"), "--yes").want(t, 1, "It stopped at shop", "too much memory")
}

func TestApplyChecks(t *testing.T) {
	f := statePanel(t)
	f.json("POST /checks", `{}`)
	f.json("PUT /checks/chk_1", `{}`)
	gocker(t, "apply", writeFile(t, "checks:\n  - {name: Front page, url: https://shop.example.com, every: 300}\n  - {name: API, url: https://api.example.com}\n"), "--yes").want(t, 0, "Front page, every: 60 → 300", "+ API")
	gocker(t, "apply", writeFile(t, "checks: [{name: Front page, url: \" https://shop.example.com\", method: get}]")).want(t, 0, "already as the file says")
	if b := f.body("POST /checks"); !strings.Contains(b, `"every":60`) || !strings.Contains(b, `"enabled":true`) {
		t.Error(b)
	}
}

const twoAppsList = `{"items":[
		{"id":"app_a","slug":"a","name":"a","level":"manage","source":"image","driver":"docker","image":"nginx:1","copies":1,"currentDeploymentId":"d1","domains":[]},
		{"id":"app_b","slug":"b","name":"b","level":"manage","source":"image","driver":"docker","image":"nginx:1","copies":1,"domains":[{"id":"dom_1","host":"www.example.com","https":true}]}]}`

// twoApps has a name that is about to go from the second app to the first, which comes earlier in the alphabet.
func twoApps(t *testing.T) *fakePanel {
	f := newFake(t)
	signIn(t, f)
	f.json("GET /projects", `{"items":[]}`)
	f.json("GET /apps", twoAppsList)
	for _, a := range []string{"app_a", "app_b"} {
		f.json("GET /apps/"+a, `{"item":{},"volumes":[]}`)
		f.json("GET /apps/"+a+"/env", `{"items":[]}`)
		f.json("GET /apps/"+a+"/tasks", `{"items":[]}`)
		f.json("GET /apps/"+a+"/guard", `{"item":{}}`)
		f.json("POST /apps/"+a+"/domains", `{}`)
	}
	f.json("DELETE /apps/app_b/domains/dom_1", `{}`)
	return f
}

func TestApplyMovesAName(t *testing.T) {
	f := twoApps(t)
	file := writeFile(t, "apps: {a: {domains: [www.example.com]}, b: {domains: []}}")
	gocker(t, "apply", file, "--yes").want(t, 1, "www.example.com leads to b", "Nothing was changed")
	gocker(t, "apply", writeFile(t, "apps: {a: {domains: [www.example.com]}, b: {domains: [WWW.example.com]}}"), "--yes", "--delete").want(t, 1, "www.example.com is there twice")
	if got := changesOf(f); len(got) > 0 {
		t.Fatalf("changed all the same: %v", got)
	}
	gocker(t, "apply", file, "--yes", "--delete").want(t, 0, "- domains www.example.com", "+ domains www.example.com")
	if got := changesOf(f); !slices.Equal(got, []string{"DELETE /apps/app_b/domains/dom_1", "POST /apps/app_a/domains"}) {
		t.Errorf("%v", got)
	}
}

// The first version may have failed: a pipeline that starts again must not hear that all is well.
func TestApplySaysWhatIsNotOnline(t *testing.T) {
	twoApps(t)
	gocker(t, "apply", writeFile(t, "apps: {a: {image: \"nginx:1\"}, b: {image: \"nginx:1\"}}")).want(t, 0, "already as the file says", "not online: b\n")
}

func TestApplyNamesSettingsTheFileLeavesOut(t *testing.T) {
	statePanel(t)
	r := gocker(t, "apply", writeFile(t, "apps: {shop: {memory: 512}}"))
	r.want(t, 0, "already as the file says", "shop has settings that the file does not name", "tags", "project", "access")
	if strings.Contains(r.err, "health") {
		t.Errorf("that one comes from the code: %s", r.err)
	}
}

func TestApplyReadsSettingsAsThePanelDoes(t *testing.T) {
	f := statePanel(t)
	f.json("GET /apps", `{"items":[{"id":"app_shop","slug":"shop","name":"Shop","level":"manage","source":"git","driver":"docker","buildMethod":"dockerfile","dockerfile":"docker/Dockerfile","rootDir":"web","watch":["libs"],"cpuMilli":333,"copies":1,"currentDeploymentId":"d"}]}`)
	f.json("GET /apps/app_shop/guard", `{"item":{"people":["@example.com","devs"]}}`)
	gocker(t, "apply", writeFile(t, "apps: {shop: {folder: ./web/, dockerfile: ./docker/Dockerfile, watch: [libs/, libs], cpu: 0.3333, access: {people: [devs, \"@Example.com\"]}}}")).want(t, 0, "already as the file says")
}

// A shared variable that the file calls a secret of the app itself needs a value of its own.
func TestApplyOwnValueInPlaceOfAShared(t *testing.T) {
	f := statePanel(t)
	answerChanges(f)
	file := writeFile(t, "apps: {shop: {secrets: [SMTP, STRIPE], build-secrets: [NPM]}}")
	gocker(t, "apply", file, "--yes").want(t, 1, "shop: SMTP")
	runWith(t, func(s *session) {
		s.keyboard, s.readHidden = true, func() (string, error) { return "typed", nil }
	}, "apply", file, "--yes").want(t, 0, "secret SMTP")
	if b := f.body("PUT /apps/app_shop/env"); !strings.Contains(b, `{"key":"SMTP","value":"typed","secret":true,"build":false,"shared":""}`) {
		t.Error(b)
	}
}

// People who open an app with an account of the company: without this line a second panel would show it to everybody.
func TestStateKeepsWhoMayOpen(t *testing.T) {
	f := statePanel(t)
	f.json("GET /apps/app_shop/guard", `{"item":{"people":["@example.com"],"company":"Work"}}`)
	gocker(t, "export").want(t, 0, "people:", "- \"@example.com\"")
	f.json("GET /apps/app_shop/guard", `{"item":{}}`)
	answerChanges(f)
	gocker(t, "apply", writeFile(t, `apps: {shop: {access: {people: ["@example.com"]}}}`), "--yes").want(t, 0, "access people")
	if b := f.body("PATCH /apps/app_shop/guard"); b != `{"people":["@example.com"]}` {
		t.Error(b)
	}
	gocker(t, "apply", writeFile(t, `apps: {shop: {access: {password: true, people: [devs]}}}`), "--yes").want(t, 1, "either a password or people")
}

func TestExportTellsOfPasswordsInCommands(t *testing.T) {
	f := statePanel(t)
	f.json("GET /apps/app_shop/tasks", `{"items":[{"id":"task_1","name":"night","command":"psql postgres://app:hunter2hunter2@db/app","schedule":"0 3 * * *","timeout":3600,"enabled":true}]}`)
	gocker(t, "export").want(t, 0, "shop: tasks night")
	r := gocker(t, "apply", writeFile(t, "apps: {shop: {tasks: [{name: night, schedule: 0 3 * * *, command: date}]}}"))
	if strings.Contains(r.out+r.err, "hunter2") {
		t.Errorf("a password in the log of a pipeline: %s", r.out)
	}
}

// A path of a name is a line of its own in the file. It comes after the name, and stays when the name moves.
func TestApplyPaths(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	f.json("GET /projects", `{"items":[]}`)
	f.json("GET /checks", `{"items":[]}`)
	f.json("GET /apps", `{"items":[
		{"id":"app_a","slug":"a","name":"a","level":"manage","source":"image","driver":"docker","image":"nginx:1","copies":1,"currentDeploymentId":"d1","domains":[{"id":"dom_2","host":"www.example.com","path":"/Api","strip":true,"https":false,"of":"app_b"}]},
		{"id":"app_b","slug":"b","name":"b","level":"manage","source":"image","driver":"docker","image":"nginx:1","copies":1,"currentDeploymentId":"d1","domains":[{"id":"dom_1","host":"www.example.com","https":true}]},
		{"id":"app_c","slug":"c","name":"c","level":"manage","source":"image","driver":"docker","image":"nginx:1","copies":1,"currentDeploymentId":"d1","domains":[]}]}`)
	for _, a := range []string{"app_a", "app_b", "app_c"} {
		f.json("GET /apps/"+a, `{"item":{},"volumes":[]}`)
		f.json("GET /apps/"+a+"/env", `{"items":[]}`)
		f.json("GET /apps/"+a+"/tasks", `{"items":[]}`)
		f.json("GET /apps/"+a+"/guard", `{"item":{}}`)
		f.json("POST /apps/"+a+"/domains", `{}`)
	}
	f.json("DELETE /apps/app_b/domains/dom_1", `{}`)
	f.json("DELETE /apps/app_a/domains/dom_2", `{}`)
	out := gocker(t, "export")
	out.want(t, 0, "host: www.example.com/Api", "strip: true", "- www.example.com\n")
	gocker(t, "apply", writeFile(t, out.out), "--yes", "--delete").want(t, 0, "already as the file says")
	if got := changesOf(f); len(got) > 0 {
		t.Fatalf("changed all the same: %v", got)
	}
	for _, x := range []struct {
		file, line string
		want       []string
	}{
		{"{a: {domains: [www.example.com/Api/, www.example.com/new]}, b: {domains: [www.example.com]}}", "- domains www.example.com/Api, strip true",
			[]string{"DELETE /apps/app_a/domains/dom_2", "POST /apps/app_a/domains", "POST /apps/app_a/domains"}},
		{"{b: {domains: []}, c: {domains: [www.example.com]}}", "+ domains www.example.com",
			[]string{"DELETE /apps/app_b/domains/dom_1", "POST /apps/app_c/domains", "POST /apps/app_a/domains"}},
		{"{a: {domains: []}, b: {domains: []}}", "- domains www.example.com/Api",
			[]string{"DELETE /apps/app_a/domains/dom_2", "DELETE /apps/app_b/domains/dom_1"}},
	} {
		n := len(changesOf(f))
		gocker(t, "apply", writeFile(t, "apps: "+x.file), "--yes", "--delete").want(t, 0, x.line)
		if got := changesOf(f)[n:]; !slices.Equal(got, x.want) {
			t.Errorf("%s: %v", x.file, got)
		}
	}
}

// Whoever takes a name away takes the paths of other apps with it. That stands in the difference, and a file that keeps
// such a path is refused.
func TestApplyTellsOfPathsThatGoWithAName(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	f.json("GET /projects", `{"items":[]}`)
	f.json("GET /apps", `{"items":[
		{"id":"app_a","slug":"a","name":"a","level":"manage","source":"image","driver":"docker","image":"nginx:1","copies":1,"currentDeploymentId":"d1","domains":[{"id":"dom_2","host":"www.example.com","path":"/api","https":true,"of":"app_b"}]},
		{"id":"app_b","slug":"b","name":"b","level":"manage","source":"image","driver":"docker","image":"nginx:1","copies":1,"currentDeploymentId":"d1","domains":[{"id":"dom_1","host":"www.example.com","https":true}]}]}`)
	for _, a := range []string{"app_a", "app_b"} {
		f.json("GET /apps/"+a, `{"item":{},"volumes":[]}`)
		f.json("GET /apps/"+a+"/env", `{"items":[]}`)
		f.json("GET /apps/"+a+"/tasks", `{"items":[]}`)
		f.json("GET /apps/"+a+"/guard", `{"item":{}}`)
	}
	f.json("DELETE /apps/app_b/domains/dom_1", `{}`)
	gocker(t, "apply", writeFile(t, "apps: {a: {domains: [www.example.com/api]}, b: {domains: []}}"), "--yes", "--delete").want(t, 1, "www.example.com/api", "Nothing was changed")
	if got := changesOf(f); len(got) > 0 {
		t.Fatalf("changed all the same: %v", got)
	}
	gocker(t, "apply", writeFile(t, "apps: {b: {domains: []}}"), "--yes", "--delete").want(t, 0, "- domains www.example.com", "- a: domains www.example.com/api")
	if got := changesOf(f); !slices.Equal(got, []string{"DELETE /apps/app_b/domains/dom_1"}) {
		t.Errorf("%v", got)
	}
}

// Taking a name away also deletes the DNS record Gocker made for it. So a name that moves is led to its new app in the
// same way, also when the file does not say how.
func TestApplyMovesANameWithItsRecord(t *testing.T) {
	f := twoApps(t)
	f.json("GET /apps", strings.Replace(twoAppsList, `"https":true`, `"https":true,"via":"record"`, 1))
	gocker(t, "apply", writeFile(t, "apps: {a: {domains: [www.example.com]}, b: {domains: []}}"), "--yes", "--delete").want(t, 0, "+ domains www.example.com, via record")
	if b := f.body("POST /apps/app_a/domains"); !strings.Contains(b, `"via":"record"`) {
		t.Error(b)
	}
}

func TestApplyCopiesByLoad(t *testing.T) {
	f := twoApps(t)
	f.json("GET /apps", strings.Replace(twoAppsList, `"copies":1`, `"copies":2,"copiesMax":6,"load":{"now":4}`, 1))
	f.json("PATCH /apps/app_b", `{"item":{}}`)
	gocker(t, "apply", writeFile(t, "apps: {a: {copies: 2, maxcopies: 6}, b: {copies: 3, maxcopies: 3}}")).want(t, 1, "copies: 1 → 3")
	gocker(t, "apply", writeFile(t, "apps: {a: {copies: 2, maxcopies: 6}, b: {copies: 1, maxcopies: 5}}"), "--yes").want(t, 0, "maxcopies")
	if b := f.body("PATCH /apps/app_b"); !strings.Contains(b, `"copiesMax":5`) {
		t.Error(b)
	}
	if got := changesOf(f); len(got) != 1 {
		t.Errorf("changed: %v", got)
	}
}

func TestApplyBoundsOfAProject(t *testing.T) {
	f := statePanel(t)
	f.json("GET /projects", `{"items":[{"id":"prj_1","name":"Store","level":"manage","apart":true,"limits":{"memoryMb":2048,"cpuMilli":1500,"apps":0},"environments":[{"id":"env_live","name":"Live","level":"manage"}]}]}`)
	r := gocker(t, "export", "Store")
	r.want(t, 0, "    apart: true\n", "    limits:\n      memory: 2048\n      cpu: 1.5\n")
	f.json("PUT /projects/prj_1/apart", `{}`)
	f.json("PUT /projects/prj_1/limits", `{}`)
	same := writeFile(t, "projects: {Store: {apart: true, limits: {memory: 2048, cpu: 1.5, apps: 0}}}\n")
	gocker(t, "apply", same, "--yes").want(t, 0, "already as the file says")
	file := writeFile(t, "projects: {Store: {apart: false, limits: {memory: 1024, cpu: 1.5, apps: 3}}}\n")
	gocker(t, "apply", file, "--yes").want(t, 0, "apart: true → false", "limits memory: 2048 → 1024", "limits apps: 0 → 3")
	if got := changesOf(f); !slices.Equal(got, []string{"PUT /projects/prj_1/apart", "PUT /projects/prj_1/limits"}) {
		t.Errorf("changed %v", got)
	}
	if a, l := f.body("PUT /projects/prj_1/apart"), f.body("PUT /projects/prj_1/limits"); a != `{"apart":false}` || l != `{"apps":3,"memoryMb":1024}` {
		t.Errorf("%s %s", a, l)
	}
}
