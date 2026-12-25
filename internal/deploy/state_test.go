package deploy

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/cli"
)

// gocker runs a command of the command line against this panel. The parts of other packages answer with nothing.
func (w *web) gocker(args ...string) (out, errs string, err error) {
	w.t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if p := r.URL.Path; strings.HasSuffix(p, "/tasks") || strings.HasSuffix(p, "/checks") {
			_, _ = io.WriteString(rw, `{"items":[]}`)
			return
		} else if strings.HasSuffix(p, "/repos") {
			_, _ = io.WriteString(rw, `{"items":[{"id":"repo_a","fullName":"ada/repo_a"}]}`)
			return
		}
		r.Header.Set("X-User", "owner")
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
	one.ok("owner", "PATCH", "/apps/"+shop, `{"name":"The shop","tags":["web"],"copies":2,"noIndex":true}`)
	one.ok("owner", "POST", "/apps/"+shop+"/domains", `{"host":"shop.example.com"}`)
	one.ok("owner", "PATCH", "/apps/"+shop+"/guard", `{"from":["10.0.0.0/8"],"perMinute":300}`)
	made(`{"name":"db","source":"template","templateId":"postgres"}`)
	made(`{"name":"files","source":"image","image":"nginx:1.29","port":80,"volumes":[{"name":"data","path":"/data"}]}`)

	text, errs, err := one.gocker("export")
	if err != nil {
		t.Fatalf("export: %v %s", err, errs)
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
