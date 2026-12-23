package deploy

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

const shop = "services:\n  web:\n    image: nginx:1\n    ports: ['80:80']\n  api:\n    image: api:1\n    expose: ['9000']\n"

// addShop saves an app of several containers. Like the real driver, the fake one always gives it the same ID.
func (b *bench) addShop(change func(a *core.App)) core.App {
	b.t.Helper()
	b.o.Drivers.Set(core.DriverCompose, b.drv)
	b.drv.with(func() {
		b.drv.behave = func(s core.InstanceSpec, i *core.Instance) error {
			i.ID, i.Addr = s.App.ID, b.good
			i.Ports = map[string]string{"web:80": b.good, "api:9000": b.good}
			return nil
		}
	})
	return b.addApp(func(a *core.App) {
		a.Source, a.Driver, a.Image, a.Compose = core.SourceCompose, core.DriverCompose, "", core.Compose{Service: "web", Text: shop}
		if change != nil {
			change(a)
		}
	}, nil, nil)
}

func TestComposeUpdate(t *testing.T) {
	b, ctx := newBench(t), context.Background()
	app := b.addShop(nil)
	text := ""
	b.drv.with(func() {
		b.drv.build = func(_ context.Context, r core.BuildRequest, _ io.Writer) (string, error) {
			raw, err := os.ReadFile(filepath.Join(r.Dir, "compose.yaml"))
			text = string(raw)
			return "compose/" + r.App.ID + "/" + r.DeploymentID, err
		}
	})
	first := b.live(app.ID)
	if text != shop || first.InstanceID != app.ID || b.router.target(app.ID) != b.good {
		t.Fatalf("file %q, instance %q, target %q", text, first.InstanceID, b.router.target(app.ID))
	}
	// The new version answers with an error, so the one before is laid over it.
	good := b.drv.behave
	n := 0
	b.drv.with(func() {
		b.drv.behave = func(s core.InstanceSpec, i *core.Instance) error {
			err := good(s, i)
			if n++; n == 1 {
				i.Addr = b.bad
			}
			return err
		}
		b.drv.calls = nil
	})
	d := b.wait(b.deploy(app.ID).ID)
	if d.Status != core.DeployFailed || n != 2 {
		t.Fatalf("status %s after %d starts: %s", d.Status, n, b.drv.history())
	}
	if h := b.drv.history(); strings.Contains(h, "stop") || strings.Contains(h, "remove") {
		t.Errorf("an update in place stopped something: %s", h)
	}
	var spec core.InstanceSpec
	b.drv.with(func() { spec = b.drv.specs[app.ID] })
	now, err := b.st.App(ctx, app.ID)
	b.must(err)
	if spec.DeploymentID != first.ID || now.CurrentID != first.ID || b.router.target(app.ID) != b.good {
		t.Errorf("runs %s, live %s, target %s", spec.DeploymentID, now.CurrentID, b.router.target(app.ID))
	}
	if second := b.live(app.ID); second.Artifact == first.Artifact {
		t.Error("the artifact stayed the same")
	}
}

func TestComposeDomains(t *testing.T) {
	b, ctx := newBench(t), context.Background()
	app := b.addShop(nil)
	b.live(app.ID)
	other := page(t, 200)
	b.drv.with(func() { b.drv.inst[app.ID].Ports["api:9000"] = other })
	d, err := b.newDomain(ctx, app, core.Domain{Host: "api.example.com", Service: "api", Port: 9000})
	b.must(err)
	if _, err = b.newDomain(ctx, app, core.Domain{Host: "www.example.com", Service: "web", Port: 80}); err != nil {
		t.Fatal(err)
	}
	b.openPart(ctx, app.ID, d)
	app.NoIndex = true
	b.must(b.st.UpdateApp(ctx, app))
	b.applyRoutes(ctx)
	got := map[string]string{}
	for _, r := range b.router.all() {
		if r.AppID == app.ID && !r.NoIndex {
			t.Errorf("search engines may list %v", r.Hosts)
		}
		for _, h := range r.Hosts {
			got[h.Host] = r.Target
		}
	}
	if got["api.example.com"] != other || got["www.example.com"] != b.good {
		t.Errorf("targets %v; other %s, main %s", got, other, b.good)
	}
	all, err := b.st.Domains(ctx, app.ID)
	b.must(err)
	i := slices.IndexFunc(all, func(d core.Domain) bool { return d.Host == "www.example.com" })
	if all[i].Service != "" || all[i].Port != 0 {
		t.Errorf("the main service is not followed: %+v", all[i])
	}
	b.must(b.Stop(ctx, app.ID))
	for _, r := range b.router.all() {
		if r.Target != "" {
			t.Errorf("a stopped app still has the target %q", r.Target)
		}
	}
}

func TestCheckPart(t *testing.T) {
	shop := core.App{Driver: core.DriverCompose, Port: 80, Compose: core.Compose{Service: "web"}}
	for _, c := range []struct {
		app     core.App
		service string
		port    int
		code    string
	}{
		{shop, "", 0, ""}, {shop, "api", 9000, ""}, {shop, "api", 0, "bad_port"}, {shop, "api", 70000, "bad_port"},
		{shop, "", 80, "no_such_service"}, {shop, "a/b", 80, "no_such_service"}, {core.App{Driver: core.DriverDocker}, "web", 80, "no_such_service"},
	} {
		d := core.Domain{Service: c.service, Port: c.port}
		code := ""
		if err, ok := checkPart(c.app, &d).(*core.Error); ok && err != nil {
			code = err.Code
		}
		if code != c.code {
			t.Errorf("%s: %q, want %q", net.JoinHostPort(c.service, "?"), code, c.code)
		}
	}
}

func TestSaveCompose(t *testing.T) {
	b, ctx := newBench(t), context.Background()
	app := b.addShop(nil)
	if changed, err := b.saveCompose(ctx, app.ID, shop); err != nil || changed {
		t.Errorf("the same file: %v %v", changed, err)
	}
	for text, code := range map[string]string{"services: [": "bad_compose", "services: {other: {image: x}}": "no_service"} {
		if _, err := b.saveCompose(ctx, app.ID, text); err == nil || err.(*core.Error).Code != code {
			t.Errorf("%q: %v, want %s", text, err, code)
		}
	}
	next := shop + "  job:\n    image: job:1\n"
	if changed, err := b.saveCompose(ctx, app.ID, next); err != nil || !changed {
		t.Errorf("a new file: %v %v", changed, err)
	}
	if got, err := b.st.ComposeText(ctx, app.ID); err != nil || got != next {
		t.Errorf("%q %v", got, err)
	}
}

// A project that existed before us is only forgotten, never stopped.
func TestForgetProject(t *testing.T) {
	b, ctx := newBench(t), context.Background()
	app := b.addShop(func(a *core.App) { a.Compose.Project, a.Compose.Folder, a.Compose.Trusted = "old", "/srv/old", true })
	b.live(app.ID)
	b.drv.with(func() { b.drv.calls = nil })
	b.must(b.removeAll(ctx, app, true))
	if h := b.drv.history(); strings.Contains(h, "stop") || strings.Contains(h, "remove") || strings.Contains(h, "volume") {
		t.Errorf("forgetting did: %s", h)
	}
}
