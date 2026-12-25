package proxy

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func shows(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "%s %s %s", name, r.RequestURI, r.Header.Get("X-Forwarded-Prefix"))
	}
}

func below(host, path string, strip bool) core.RouteHost {
	return core.RouteHost{Host: host, Path: path, Strip: strip}
}

func TestPathsOfAName(t *testing.T) {
	p := New(Options{})
	p.Apply([]core.Route{
		route("api", backend(t, shows("api")), below("shop.example.com", "/api", true), below("lost.example.com", "/x", false)),
		route("new", backend(t, shows("new")), below("Shop.example.com", "/api/v2", false)),
		route("shop", backend(t, shows("shop")), plain("shop.example.com")),
	})
	for path, want := range map[string]string{
		"/":                       "shop / ",
		"/apiary":                 "shop /apiary ",
		"/API":                    "shop /API ",
		"/api":                    "api / /api",
		"/api?a=1":                "api /?a=1 /api",
		"/api/":                   "api / /api",
		"/api/a%2Fb/%C3%BC?x=%zz": "api /a%2Fb/%C3%BC?x=%zz /api",
		"/%61pi/a%20b":            "api /a%20b /api",
		"/api/v2":                 "new /api/v2 ",
		"/api/v2/a":               "new /api/v2/a ",
		"/api/v20":                "api /v20 /api",
	} {
		got := ask(p, "GET", "http://shop.example.com"+path, func(r *http.Request) { r.Header.Set("X-Forwarded-Prefix", "/evil") }).Body.String()
		if got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
	if w := ask(p, "GET", "http://lost.example.com/x", nil); w.Code != 404 {
		t.Errorf("a path of a name that leads nowhere: %d", w.Code)
	}
}

// Each app asks for its own password, and what one browser gets for the one says nothing about the other.
func TestPathsHaveTheirOwnDoor(t *testing.T) {
	p := New(Options{})
	shop, api := route("shop", backend(t, says("shop")), plain("shop.example.com")), route("api", backend(t, says("api")), below("shop.example.com", "/api", true))
	api.Guard = &core.Guard{Lock: core.NewLock("sesame"), Open: []string{"/hooks/*"}}
	p.Apply([]core.Route{shop, api})
	if w := ask(p, "GET", "http://shop.example.com/", nil); w.Body.String() != "shop" {
		t.Error("the name itself is open:", w.Code)
	}
	if w := ask(p, "GET", "http://shop.example.com/api/x", nil); w.Code != http.StatusUnauthorized {
		t.Error("the path asks for the password:", w.Code)
	}
	if w := ask(p, "GET", "http://shop.example.com/api/hooks/pay", nil); w.Body.String() != "api" {
		t.Error("an open page is named the way the app sees it:", w.Code)
	}
	w := ask(p, "POST", "http://shop.example.com/api/x?"+passParam+"=1", func(r *http.Request) {
		body := passField + "=sesame"
		r.Body, r.ContentLength = http.NoBody, int64(len(body))
		r.Body = readCloser{strings.NewReader(body)}
	})
	c := w.Result().Cookies()
	if len(c) != 1 || c[0].Path != "/api" || w.Header().Get("Location") != "http://shop.example.com/api/x" {
		t.Fatalf("%d %v %s", w.Code, c, w.Header().Get("Location"))
	}
	if w := ask(p, "GET", "http://shop.example.com/api/x", func(r *http.Request) { r.AddCookie(c[0]) }); w.Body.String() != "api" {
		t.Error("with the password:", w.Code)
	}
	if p.OwnPass("shop.example.com", "/") != nil || p.OwnPass("shop.example.com", "/api/x") == nil {
		t.Error("Gocker's own look needs a pass for the path alone")
	}
}

type readCloser struct{ *strings.Reader }

func (readCloser) Close() error { return nil }
