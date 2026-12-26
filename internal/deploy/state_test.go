package deploy

import (
	"bytes"
	"cmp"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/catalog"
	"github.com/boracomet/gocker/internal/cli"
)

// gocker runs a command of the command line against this panel. The parts of other packages answer with nothing.
func (w *web) gocker(args ...string) (out, errs string, err error) {
	w.t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if p := r.URL.Path; strings.HasSuffix(p, "/tasks") || strings.HasSuffix(p, "/checks") {
			_, _ = io.WriteString(rw, `{"items":[]}`)
			return
		} else if w.broken != "" && r.Method != "GET" && strings.HasSuffix(p, w.broken) {
			rw.WriteHeader(http.StatusBadGateway) // Gocker starts again in this very moment
			return
		} else if strings.HasSuffix(p, "/repos") {
			_, _ = io.WriteString(rw, `{"items":[{"id":"repo_a","fullName":"ada/repo_a"}]}`)
			return
		}
		r.Header.Set("X-User", cmp.Or(w.as, "owner"))
		w.srv.Config.Handler.ServeHTTP(rw, r)
	}))
	defer srv.Close()
	w.t.Setenv("GOCKER_URL", srv.URL)
	w.t.Setenv("GOCKER_TOKEN", "gkr_"+strings.Repeat("a", 40))
	w.t.Setenv("GOCKER_LANG", "en")
	var o, e bytes.Buffer
	_, err = cli.Run(w.t.Context(), cli.Env{Args: args, Stdout: &o, Stderr: &e, Version: "test"})
	return o.String(), e.String(), err
}

// A panel is written down, a second one is made from the file, and then the two say the same.
func TestStateGoesToASecondPanel(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	one := newWeb(t)
	one.addRepo("repo_a")
	_, envs := one.project("Shop", "Live", "Test")
	one.ok("owner", "PUT", "/environments/"+envs[0]+"/env", `{"items":[{"key":"REGION","value":"eu"}]}`)
	made := func(body string) string {
		out := one.ok("owner", "POST", "/apps", body)
		one.wait(item(out, "deployment", "id").(string))
		return item(out, "item", "id").(string)
	}
	shop := made(`{"name":"Shop","source":"git","repoId":"repo_a","port":3000,"rootDir":"web","memoryMb":256,"cpuMilli":500,"environmentId":"` + envs[0] + `","env":[{"key":"LOG_LEVEL","value":"info"}]}`)
	one.ok("owner", "PATCH", "/apps/"+shop, `{"name":"The shop","tags":["web"],"copies":2,"copiesMax":5,"noIndex":true}`)
	one.ok("owner", "POST", "/apps/"+shop+"/domains", `{"host":"shop.example.com"}`)
	one.ok("owner", "PATCH", "/apps/"+shop+"/guard", `{"from":["10.0.0.0/8"],"perMinute":300}`)
	made(`{"name":"db","source":"template","templateId":"postgres"}`)
	files := made(`{"name":"files","source":"image","image":"nginx:1.29","port":80,"volumes":[{"name":"data","path":"/data"}]}`)
	one.ok("owner", "PATCH", "/apps/"+files, `{"sleepAfter":60}`)

	text, errs, err := one.gocker("export")
	if err != nil {
		t.Fatalf("export: %v %s", err, errs)
	}
	if !strings.Contains(text, "sleep: 60") {
		t.Errorf("the time after which an app sleeps is missing:\n%s", text)
	}
	file := filepath.Join(t.TempDir(), "panel.yaml")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, errs, err := one.gocker("apply", file); err != nil || !strings.Contains(out, "already as the file says") {
		t.Errorf("the panel differs from its own file: %v\n%s%s\n%s", err, out, errs, text)
	}

	two := newWeb(t)
	two.addRepo("repo_a")
	if out, errs, err := two.gocker("apply", file, "--yes"); err != nil {
		t.Fatalf("apply: %v\n%s%s\n%s", err, out, errs, text)
	}
	if out, errs, err := two.gocker("apply", file); err != nil || !strings.Contains(out, "already as the file says") {
		t.Errorf("a second time: %v\n%s%s", err, out, errs)
	}
	again, _, err := two.gocker("export")
	if err != nil || again != text {
		t.Errorf("%v: the second panel says\n%s\nthe first one\n%s", err, again, text)
	}
	if strings.Contains(text, "POSTGRES_PASSWORD:") || !strings.Contains(text, "- POSTGRES_PASSWORD") {
		t.Errorf("the password of the database:\n%s", text)
	}
}

// Every setting the API knows is either in the file or left out on purpose. A new one has to be put on one of the lists.
func TestStateKnowsEverySetting(t *testing.T) {
	known := strings.Fields(`name branch tagPattern rootDir watch buildMethod dockerfile buildCmd runCmd beforeCmd image port web healthPath
		autoDeploy memoryMb cpuMilli noIndex sleepAfter copies copiesMax alsoOn compose tags environmentId
		password people from both blocked open perMinute`)
	told := strings.Fields(`address server user company world back`) // what the panel only says about itself
	for _, of := range []reflect.Type{reflect.TypeFor[patchBody](), reflect.TypeFor[guardView]()} {
		for f := range of.Fields() {
			if name := f.Tag.Get("json"); !slices.Contains(known, name) && !slices.Contains(told, name) {
				t.Errorf("%s is new: add it to PanelApp in internal/appfile/panel.go, to describe and compare in internal/cli, and to docs/APP-FILE.md", name)
			}
		}
	}
}

// The name is taken by an app the key may not see. Without a word about it every run would make one more app.
func TestApplyMakesNoSecondApp(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	w := newWeb(t)
	w.ok("owner", "POST", "/apps", `{"name":"files","source":"image","image":"nginx:1.29","port":80}`)
	file := filepath.Join(t.TempDir(), "panel.yaml")
	w.must(os.WriteFile(file, []byte("apps: {files: {image: \"nginx:1.29\", port: 80}, panel: {image: \"nginx:1.29\", port: 80}}"), 0o600))
	w.as = "creator"
	if _, errs, err := w.gocker("apply", file, "--yes"); err == nil || !strings.Contains(errs, "files") {
		t.Errorf("%v %s", err, errs)
	}
	if status, code, _ := w.call("creator", "POST", "/apps", `{"name":"x","slug":"panel","source":"image","image":"nginx:1.29","port":80}`); status != 400 || code != "bad_slug" {
		t.Errorf("a reserved name: %d %s", status, code)
	}
	if all, err := w.st.Apps(t.Context()); err != nil || len(all) != 1 {
		t.Errorf("%d apps, %v", len(all), err)
	}
}

// Broken off between the app and its rules: it has no address yet, and the same command goes on.
func TestApplyGoesOnAfterARestart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	w := newWeb(t)
	file := filepath.Join(t.TempDir(), "panel.yaml")
	w.must(os.WriteFile(file, []byte("projects: {Shop: {environments: {Live: {env: {A: b}}}}}\napps: {files: {name: My files, image: \"nginx:1.29\", port: 80, project: Shop, access: {from: [10.0.0.0/8]}, domains: [files.example.com]}}"), 0o600))
	w.broken = "/guard"
	if _, errs, err := w.gocker("apply", file, "--yes"); err == nil || !strings.Contains(errs, "It stopped at files") {
		t.Fatalf("%v %s", err, errs)
	}
	all, err := w.st.Apps(t.Context())
	w.must(err)
	if names, err := w.st.Domains(t.Context(), all[0].ID); err != nil || len(names) != 0 {
		t.Errorf("open to everybody at %v, %v", names, err)
	}
	w.broken = ""
	if out, errs, err := w.gocker("apply", file, "--yes"); err != nil {
		t.Fatalf("%v\n%s%s", err, out, errs)
	}
	if out, errs, err := w.gocker("apply", file); err != nil || !strings.Contains(out, "already as the file says") {
		t.Errorf("%v\n%s%s", err, out, errs)
	}
	if all, err := w.st.Apps(t.Context()); err != nil || len(all) != 1 {
		t.Errorf("%d apps, %v", len(all), err)
	}
}

func TestStateOfAReadyMadeAppOfSeveralContainers(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	one, two := newWeb(t), newWeb(t)
	one.o.Template, two.o.Template = catalog.Get, catalog.Get
	one.ok("owner", "POST", "/apps", `{"name":"Blog","source":"template","templateId":"wordpress"}`)
	text, _, err := one.gocker("export")
	one.must(err)
	file := filepath.Join(t.TempDir(), "panel.yaml")
	one.must(os.WriteFile(file, []byte(text), 0o600))
	if out, errs, err := two.gocker("apply", file, "--yes"); err != nil {
		t.Fatalf("%v\n%s%s\n%s", err, out, errs, text)
	}
	if again, _, err := two.gocker("export"); err != nil || again != text {
		t.Errorf("%v: the second panel says\n%s\nthe first one\n%s", err, again, text)
	}
}
