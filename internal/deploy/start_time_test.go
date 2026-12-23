package deploy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/catalog"
	"github.com/boracomet/gocker/internal/core"
)

// Nextcloud and Metabase answer only after minutes at their first start; ended before that, they may be broken for good.
func TestTemplateMayTakeLongerToStart(t *testing.T) {
	b := newBench(t)
	ready := time.Now().Add(3 * b.tm.health)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if time.Now().Before(ready) {
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	b.o.Template = func(id string) (catalog.Template, bool) {
		return catalog.Template{ID: id, StartTime: 5 * time.Second}, id == "slow"
	}
	b.drv.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = srv.Listener.Addr().String(); return nil }
	other := b.addApp(func(a *core.App) { a.TemplateID = "gone" }, nil, nil)
	if d := b.wait(b.deploy(other.ID).ID); d.Status != core.DeployFailed {
		t.Errorf("without a start time of its own: %s", d.Status)
	}
	slow := b.addApp(func(a *core.App) { a.TemplateID = "slow" }, nil, nil)
	b.live(slow.ID)
}

func TestVariablesOfTheBuild(t *testing.T) {
	r := &rollout{app: core.App{Driver: core.DriverDocker}, env: []core.EnvVar{
		{Key: "VITE_API_URL", Value: "https://api.example.com", Secret: true}, {Key: "DB_PASSWORD", Value: "x", Secret: true}, {Key: "MODE", Value: "a"},
		{Key: "NPM_TOKEN", Value: "y", Secret: true, Build: true},
	}}
	got, secrets := r.buildEnv()
	if len(got) != 2 || got["VITE_API_URL"] == "" || got["MODE"] != "a" {
		t.Errorf("%v", got)
	}
	if len(secrets) != 1 || secrets["NPM_TOKEN"] != "y" {
		t.Errorf("secrets %v", secrets)
	}
	r.app.Driver = core.DriverProcess // nothing is left behind there
	if got, secrets = r.buildEnv(); len(got) != 4 || len(secrets) != 0 {
		t.Errorf("without a container: %v %v", got, secrets)
	}
}

// Without a port for https no certificate will ever come; the app is still reachable, and the panel says why there is no lock.
func TestDomainWithoutHTTPS(t *testing.T) {
	b := newBench(t)
	b.o.Proxy = fakeProxy{noTLS: true}
	app := b.addApp(nil, nil, nil)
	b.must(b.st.AddDomain(bg, core.Domain{ID: "dom_1", AppID: app.ID, Host: "a.example.com", HTTPS: true, Status: domainPending, CreatedAt: core.Now()}))
	b.noteDNS(bg, app, "dom_1", dnsResult{OK: true})
	d, err := b.domain(bg, app, "dom_1")
	b.must(err)
	if d.Status != domainActive || !strings.Contains(domainFor(nil, d).LastError, "lock") || b.domainURL(app, d) != "http://a.example.com" {
		t.Errorf("%+v, %s", d, b.domainURL(app, d))
	}
	b.o.Proxy = fakeProxy{}
	b.OnCert("a.example.com", nil)
	if d, _ = b.domain(bg, app, "dom_1"); d.LastError != "" || b.domainURL(app, d) != "https://a.example.com" {
		t.Errorf("%+v, %s", d, b.domainURL(app, d))
	}
}
