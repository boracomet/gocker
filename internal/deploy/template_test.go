package deploy

import (
	"context"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/catalog"
	"github.com/boracomet/gocker/internal/core"
)

// A ready-made app of several containers becomes a compose app that nobody can give more rights by the way.
func TestTemplateOfSeveralContainers(t *testing.T) {
	w := newWeb(t)
	w.o.Template = catalog.Get
	out := w.ok("dev", "POST", "/apps", `{"name":"Blog","source":"template","templateId":"wordpress","env":[{"key":"TZ","value":"UTC"}],"compose":{"trusted":true,"text":"services: {}"}}`)
	app, err := w.st.App(bg, item(out, "item", "id").(string))
	if err != nil {
		t.Fatal(err)
	}
	if app.Driver != core.DriverCompose || app.Source != core.SourceCompose || app.TemplateID != "wordpress" || app.Image != "" || app.Port != 80 || !app.Web || app.MemoryMB != 0 {
		t.Errorf("app: %+v", app)
	}
	if app.Compose != (core.Compose{Service: "wordpress"}) {
		t.Errorf("compose: %+v", app.Compose)
	}
	if text, err := w.st.ComposeText(bg, app.ID); err != nil || !strings.Contains(text, "image: mariadb:") {
		t.Errorf("file: %q %v", text, err)
	}
	env, _ := w.st.Env(bg, app.ID)
	if len(env) != 2 || env[0].Key != "DB_PASSWORD" || !env[0].Secret || len(env[0].Value) < 20 || env[1].Key != "TZ" {
		t.Errorf("variables: %+v", env)
	}
	if got := w.startTime(app); got < 5*60e9 {
		t.Errorf("it may take only %v to start", got)
	}
	for body, code := range map[string]string{
		`"memoryMb":512`:                       errComposeLimits.Code,
		`"volumes":[{"name":"x","path":"/x"}]`: "own_storage",
	} {
		w.refuse("dev", "POST", "/apps", `{"name":"Blog","source":"template","templateId":"wordpress",`+body+`}`, code)
	}
}

// An app from a saved recipe is a normal one: what it goes back to is ours or its image, not the recipe, which may be
// gone tomorrow. Backups tell a database by one of the two.
func TestTemplateSavedHere(t *testing.T) {
	w := newWeb(t)
	pg, _ := catalog.Get("postgresql")
	pg.ID, pg.From, pg.Like = "own_1", "own", "postgresql"
	other := catalog.Template{ID: "list_1", From: "list", Image: "postgres:18", Fields: []catalog.Field{{Key: "KEY", Secret: true, Lines: true}}, Env: []core.EnvVar{{Key: "KEY", Value: "{{KEY}}", Secret: true}}}
	w.o.Template = func(id string) (catalog.Template, bool) {
		return map[string]catalog.Template{"own_1": pg, "list_1": other}[id], id == "own_1" || id == "list_1"
	}
	for id, want := range map[string][2]string{"own_1": {core.SourceTemplate, "postgresql"}, "list_1": {core.SourceImage, "list_1"}} {
		env := `[]`
		if id == "list_1" {
			env = `[{"key":"KEY","value":"one\ntwo"}]`
		}
		out := w.ok("dev", "POST", "/apps", `{"name":"Data","source":"template","templateId":"`+id+`","env":`+env+`}`)
		app, err := w.st.App(bg, item(out, "item", "id").(string))
		if err != nil || app.Source != want[0] || app.TemplateID != want[1] {
			t.Errorf("%s: %v %s %s", id, err, app.Source, app.TemplateID)
		}
	}
}

type podman struct{ core.Driver }

func (podman) Status(context.Context) core.DriverStatus {
	return core.DriverStatus{Engine: "Podman", Problem: core.T("This machine uses Podman.", "Bu makinede Podman var.")}
}

func TestTemplateOfSeveralContainersNeedsDocker(t *testing.T) {
	w := newWeb(t)
	w.o.Template = catalog.Get
	w.o.Drivers.Set(core.DriverCompose, podman{w.o.Drivers.Get(core.DriverCompose)})
	w.refuse("dev", "POST", "/apps", `{"name":"Blog","source":"template","templateId":"wordpress"}`, "needs_docker")
	if apps, err := w.st.Apps(bg); err != nil || len(apps) != 0 {
		t.Errorf("an app that can never start was left behind: %v %v", apps, err)
	}
}
