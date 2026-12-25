package deploy

import (
	"context"
	"errors"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestRedirects(t *testing.T) {
	w := newWeb(t)
	w.o.LookupHost = func(context.Context, string) ([]string, error) { return []string{"198.51.100.1"}, nil }
	app := w.addApp(func(a *core.App) { a.Slug = "blog" }, nil, nil)
	w.live(app.ID)
	w.ok("owner", "POST", "/apps/"+app.ID+"/domains", `{"host":"example.com","https":false}`)
	out := w.ok("owner", "POST", "/redirects", `{"host":"WWW.example.com","target":"example.com","https":false}`)
	if got := item(out, "item", "target"); got != "https://example.com" {
		t.Error(got)
	}
	for body, code := range map[string]string{
		`{"host":"example.com","target":"https://example.org"}`:              "domain_taken", // it belongs to an app
		`{"host":"www.example.com","target":"https://example.org"}`:          "domain_taken",
		`{"host":"panel.example.com","target":"https://example.org"}`:        "domain_taken",
		`{"host":"a.example.com","target":"https://a.example.com/x"}`:        "redirect_loop",
		`{"host":"a.example.com","target":"javascript:alert(1)"}`:            "bad_target",
		`{"host":"a.example.com","target":"ftp://example.org"}`:              "bad_target",
		`{"host":"a.example.com","target":"https://me:secret@example.org/"}`: "bad_target",
		`{"host":"a.example.com","target":""}`:                               "bad_target",
	} {
		if status, got, _ := w.call("owner", "POST", "/redirects", body); status < 400 || got != code {
			t.Errorf("%s: %d %s", body, status, got)
		}
	}
	if _, got, _ := w.call("owner", "POST", "/apps/"+app.ID+"/domains", `{"host":"www.example.com"}`); got != "domain_taken" {
		t.Errorf("an app took the name of a redirect: %q", got)
	}
	for typed, code := range map[string]string{"https://Status.example.com/": "", "example.com": "domain_taken", "www.example.com": "domain_taken", "panel.example.com": "domain_taken", "": "missing_host"} {
		host, err := w.FreeName(t.Context(), typed, "")
		var e *core.Error
		if errors.As(err, &e); code == "" && (err != nil || host != "status.example.com") || code != "" && (e == nil || e.Code != code) {
			t.Errorf("%q for something else than an app: %q %v", typed, host, err)
		}
	}
	if host, err := w.FreeName(t.Context(), "https://Panel.example.com", "panel.example.com"); err != nil || host != "panel.example.com" {
		t.Errorf("whoever has the name may keep it: %q %v", host, err)
	}
	var found *core.Redirect
	for _, r := range w.router.all() {
		if r.Redirect != nil {
			found = r.Redirect
		}
	}
	if found == nil || found.Target != "https://example.com" || !found.KeepPath || !found.Permanent {
		t.Errorf("%+v", found)
	}
	id := item(out, "item", "id").(string)
	w.ok("owner", "DELETE", "/redirects/"+id, "")
	for _, r := range w.router.all() {
		if r.Redirect != nil {
			t.Error("a deleted redirect still works")
		}
	}
	if status, _, _ := w.call("owner", "DELETE", "/redirects/"+id, ""); status != 404 {
		t.Error(status)
	}
}
