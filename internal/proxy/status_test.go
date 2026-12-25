package proxy

import (
	"net/http"
	"slices"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestStatusPage(t *testing.T) {
	name := "status.example.com"
	p := New(Options{HTTPAddr: "127.0.0.1:0", HTTPSAddr: "127.0.0.1:0", CertDir: t.TempDir(), StatusHost: func() string { return name }, Status: says("status"),
		PanelHost: func() string { return "panel.example.com" }, Panel: says("panel"), Own: func() []string { return []string{name} }})
	get := func(url string) string { return ask(p, "GET", url, nil).Body.String() }
	if get("http://status.example.com/") != "status" {
		t.Error("it needs no app, not even the first table")
	}
	p.Apply([]core.Route{route("star", backend(t, says("app")), secure("*.example.com"))})
	if get("http://status.example.com/") != "status" || get("http://other.example.com/") != "app" {
		t.Error("a star took the name")
	}
	if !p.wantsCert(name) || !slices.Contains(p.certHosts(), name) {
		t.Error("no certificate for it")
	}
	certify(t, p, name)
	p.https.up.Store(true)
	if w := ask(p, "GET", "http://status.example.com/", nil); w.Code != http.StatusPermanentRedirect {
		t.Error("not led to https", w.Code)
	}
	name = "panel.example.com"
	if get("http://panel.example.com/") == "status" {
		t.Error("it hides the panel")
	}
	if name = ""; p.wantsCert("") || slices.Contains(p.certHosts(), "") {
		t.Error("a page that is off wants a certificate")
	}
}

func TestStatusPageShut(t *testing.T) {
	g := &guard{stop: Banned}
	p := New(Options{CertDir: t.TempDir(), StatusHost: func() string { return "status.example.com" }, Status: says("status"), Shield: g})
	if w := ask(p, "GET", "http://status.example.com/", nil); w.Code != http.StatusForbidden {
		t.Error("somebody who is shut out reads it", w.Code)
	}
	g.stop = Pass
	if w := ask(p, "GET", "http://status.example.com/", nil); w.Body.String() != "status" {
		t.Error(w.Code)
	}
}
