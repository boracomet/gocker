package deploy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestNotice(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(func(a *core.App) { a.Slug = "blog" }, nil, nil)
	path := "/apps/" + app.ID + "/notice"
	notice := func() *core.Notice {
		for _, r := range w.router.all() {
			if r.AppID == app.ID {
				return r.Notice
			}
		}
		return nil
	}
	show := func(v map[string]any) string { raw, _ := json.Marshal(v["item"]); return string(raw) }

	if s := show(w.ok("owner", "GET", path, "")); s != `{"address":"","from":[],"on":false,"server":"","text":"","title":""}` {
		t.Errorf("%s", s)
	}
	for _, who := range []string{"dev", "viewer"} {
		if status, _, _ := w.call(who, "PATCH", path, `{"on":true}`); status != 403 {
			t.Errorf("%s closes the site: %d", who, status)
		}
	}
	if s := show(w.ok("owner", "PATCH", path, `{"on":true,"title":"  Back \n soon ","text":"One\r\n\r\nTwo\n","from":["198.51.100.7"]}`)); s != `{"address":"","from":["198.51.100.7"],"on":true,"server":"","text":"One\n\nTwo","title":"Back soon"}` {
		t.Errorf("%s", s)
	}
	if n := notice(); n == nil || !n.On || n.Title != "Back soon" || len(n.From) != 1 {
		t.Fatalf("%+v", n)
	}
	if item(w.ok("owner", "GET", "/apps/"+app.ID, ""), "item", "paused") != true {
		t.Error("the list does not tell that the site is closed")
	}
	w.ok("owner", "PATCH", path, `{"on":false}`)
	if n := notice(); n == nil || n.On || n.Text != "One\n\nTwo" {
		t.Errorf("the words are gone: %+v", n)
	}
	for body, want := range map[string]string{
		`{"title":"` + strings.Repeat("ü", maxNoticeTitle+1) + `"}`: "too_long", `{"text":"` + strings.Repeat("x", maxNoticeText+1) + `"}`: "too_long",
		`{"text":"a\u0000b"}`: "bad_text", `{"title":"a\u001b[1m"}`: "bad_text", `{"from":["me"]}`: "bad_address",
	} {
		if status, code, _ := w.call("owner", "PATCH", path, body); status != 400 || code != want {
			t.Errorf("%.40s: %d %s", body, status, code)
		}
	}
	w.ok("owner", "PATCH", path, `{"title":"`+strings.Repeat("ü", maxNoticeTitle)+`"}`)
	w.ok("owner", "PATCH", path, `{"title":"","text":"","from":[]}`)
	if n := notice(); n != nil {
		t.Errorf("nothing is left, but %+v", n)
	}
}
