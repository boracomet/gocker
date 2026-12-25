package deploy

import (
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
