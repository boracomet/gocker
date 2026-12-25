package deploy

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestCutPath(t *testing.T) {
	for in, want := range map[string]string{
		"shop.example.com":                "shop.example.com|",
		"https://shop.example.com/":       "https://shop.example.com/|",
		" https://shop.example.com/api/ ": "https://shop.example.com|/api",
		"shop.example.com/a/b":            "shop.example.com|/a/b",
	} {
		if host, path := cutPath(in); host+"|"+path != want {
			t.Errorf("%q: %q %q", in, host, path)
		}
	}
	for in, ok := range map[string]bool{"api": true, "/api/v1.2/": true, "/": false, "/a b": false, "/a/../b": false, "/.": false, "/a//b": false, "/ü": false, "/a?b": false, "/%61": false} {
		if _, err := cleanPath(in); (err == nil) != ok {
			t.Errorf("%q: %v", in, err)
		}
	}
}

// pathsHere are the paths that lead to an app in the table of the proxy.
func pathsHere(routes []core.Route, appID string) (out []string) {
	for _, r := range routes {
		for _, h := range r.Hosts {
			if r.AppID == appID && h.Path != "" {
				out = append(out, fmt.Sprintf("%s%s %v %v", h.Host, h.Path, h.HTTPS, h.Strip))
			}
		}
	}
	return out
}

func TestPathLeadsToAnotherApp(t *testing.T) {
	w := newWeb(t)
	w.o.LookupHost = func(context.Context, string) ([]string, error) { return []string{"198.51.100.1"}, nil }
	shop := w.addApp(func(a *core.App) { a.Slug, a.Name = "shop", "Shop" }, nil, nil)
	api := w.addApp(func(a *core.App) { a.Slug, a.Name = "api", "API" }, nil, nil)
	w.live(shop.ID)
	w.live(api.ID)
	w.people["half"] = &core.Principal{UserID: "user_half", Grants: grants(core.GrantApp, api.ID, core.LevelManage)}
	to := "/apps/" + api.ID + "/domains"
	refused := func(who, body, want string) {
		t.Helper()
		if status, code, _ := w.call(who, "POST", to, body); status < 400 || code != want {
			t.Errorf("%s as %s: %d %s, want %s", body, who, status, code, want)
		}
	}
	refused("owner", `{"host":"shop.example.com/api"}`, "path_without_name")
	refused("owner", `{"host":"panel.example.com/api"}`, "domain_taken")
	w.ok("owner", "POST", "/apps/"+shop.ID+"/domains", `{"host":"shop.example.com"}`)
	refused("half", `{"host":"shop.example.com/api"}`, "name_of_another")
	refused("owner", `{"host":"shop.example.com","path":"/a b"}`, "bad_path")

	made := w.ok("owner", "POST", to, `{"host":"https://Shop.example.com/api/","strip":true}`)
	id := item(made, "item", "id").(string)
	refused("owner", `{"host":"shop.example.com","path":"/api"}`, "path_taken")
	if got := pathsHere(w.router.all(), api.ID); !slices.Equal(got, []string{"shop.example.com/api true true"}) {
		t.Fatalf("the proxy got %v", got)
	}
	w.OnCert("shop.example.com", nil)
	view := w.ok("half", "GET", "/apps/"+api.ID, "")
	if u := item(view, "item", "url"); u != "https://shop.example.com/api" {
		t.Errorf("the address of the app: %v", u)
	}
	if u := item(w.ok("owner", "GET", "/apps/"+shop.ID, ""), "item", "url"); u != "https://shop.example.com" {
		t.Errorf("the address of the other: %v", u)
	}
	away := w.ok("owner", "GET", "/apps/"+shop.ID+"/domains", "")["paths"].([]any)
	if len(away) != 1 || away[0].(map[string]any)["appName"] != "API" {
		t.Errorf("the app with the name shows what leads away: %v", away)
	}
	w.people["shopkeeper"] = &core.Principal{UserID: "user_shop", Grants: grants(core.GrantApp, shop.ID, core.LevelManage)}
	if away := w.ok("shopkeeper", "GET", "/apps/"+shop.ID+"/domains", "")["paths"].([]any)[0].(map[string]any); away["appName"] != "" || away["path"] != "/api" {
		t.Errorf("an app nobody may see keeps its name: %v", away)
	}

	w.ok("shopkeeper", "DELETE", "/apps/"+shop.ID+"/domains/"+id, "") // it is his name
	if got := pathsHere(w.router.all(), api.ID); len(got) != 0 {
		t.Errorf("after it was removed: %v", got)
	}
	w.ok("owner", "POST", to, `{"host":"shop.example.com/api"}`)
	name := w.ok("owner", "GET", "/apps/"+shop.ID+"/domains", "")["items"].([]any)[0].(map[string]any)["id"].(string)
	w.ok("owner", "DELETE", "/apps/"+shop.ID+"/domains/"+name, "")
	if left := w.ok("owner", "GET", to, "")["items"].([]any); len(left) != 0 || len(pathsHere(w.router.all(), api.ID)) != 0 {
		t.Errorf("without the name there is no path: %v", left)
	}
}

// When the visitors of a name arrive at a server, a path can only lead to an app that is there too.
func TestPathOnAServer(t *testing.T) {
	b, _, there, fronts := twoMachines(t)
	ctx := context.Background()
	far := func(a *core.App) { a.ServerID = "srv_far" }
	there.with(func() {
		there.behave = func(s core.InstanceSpec, i *core.Instance) error {
			i.ID, i.Addr = "0123456789abcdef"+s.App.ID, b.good
			return nil
		}
	})
	shop, api, here := b.addApp(far, nil, nil), b.addApp(far, nil, nil), b.addApp(nil, nil, nil)
	for _, a := range []core.App{shop, api, here} {
		b.live(a.ID)
	}
	owner := &core.Principal{UserID: "user_1", RoleID: core.RoleOwner, Caps: []core.Cap{core.CapAll}}
	b.o.LookupHost = func(context.Context, string) ([]string, error) { return nil, nil }
	_, err := b.attach(ctx, owner, shop, core.Domain{Host: "shop.example.com"}, false)
	b.must(err)
	_, err = b.addPath(ctx, owner, api, core.Domain{Host: "shop.example.com", Path: "/api"})
	b.must(err)
	if got := pathsHere(fronts.of("srv_far"), api.ID); !slices.Equal(got, []string{"shop.example.com/api false false"}) {
		t.Errorf("the server got %v", got)
	}
	if got := pathsHere(b.router.all(), api.ID); len(got) != 0 {
		t.Errorf("nobody asks the panel for it: %v", got)
	}
	if _, err := b.addPath(ctx, owner, here, core.Domain{Host: "shop.example.com", Path: "/here"}); err == nil || !strings.Contains(err.Error(), "path_elsewhere") {
		t.Errorf("an app on another machine: %v", err)
	}
}
