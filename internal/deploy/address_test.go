package deploy

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestAddressForNewApps(t *testing.T) {
	w := newWeb(t)
	n := &fakeNamer{at: map[string]string{}}
	w.o.Names = n
	w.o.RecordIPs = func(context.Context) []string { return []string{"203.0.113.10"} }
	w.o.PublicIPs = w.o.RecordIPs
	w.o.LookupHost = func(context.Context, string) ([]string, error) { return nil, nil }
	old := w.addApp(nil, nil, nil)
	w.live(old.ID)
	for body, want := range map[string]string{
		`{"host":"localhost"}`: "localhost", `{"host":"apps.example.org","via":"record"}`: "domain_not_connected",
		`{"host":"apps.example.com","via":"tunnel"}`: "tunnel_one_level", `{"host":"example.com","via":"x"}`: "bad_choice",
	} {
		if _, code, _ := w.call("owner", "PUT", "/address", body); code != want {
			t.Errorf("%s: %s", body, code)
		}
	}
	if status, _, _ := w.call("dev", "PUT", "/address", `{"host":"example.com"}`); status != 403 {
		t.Error("somebody without the right:", status)
	}
	app := func(body string) map[string]any {
		return w.ok("owner", "POST", "/apps", body)["item"].(map[string]any)
	}
	hosts := func(id any) string {
		ds, err := w.st.Domains(bg, fmt.Sprint(id))
		w.must(err)
		out := []string{}
		for _, d := range ds {
			out = append(out, fmt.Sprint(d.Host, " ", d.HTTPS, " ", d.Via))
		}
		return strings.Join(out, ", ")
	}
	image := `{"name":"%s","source":"image","driver":"docker","image":"nginx:1.29","port":80%s}`
	if a := app(fmt.Sprintf(image, "Before", "")); hosts(a["id"]) != "" {
		t.Error("an address nobody asked for:", hosts(a["id"]))
	}
	// By hand: the record for all of them has to be made at the provider, and the answer says how.
	r := w.ok("owner", "PUT", "/address", `{"host":"*.apps.example.org"}`)
	if check := fmt.Sprint(r["check"]); r["host"] != "apps.example.org" || !strings.Contains(check, "*.apps.example.org and the value 203.0.113.10") {
		t.Error(r)
	}
	if a := app(fmt.Sprintf(image, "By Hand", "")); hosts(a["id"]) != "by-hand.apps.example.org true " {
		t.Error(hosts(a["id"]))
	}
	// With Cloudflare, and also for those that have none yet.
	r = w.ok("owner", "PUT", "/address", `{"host":"apps.example.com","via":"record","existing":true}`)
	if added := fmt.Sprint(r["added"]); !strings.Contains(added, "before.apps.example.com") || !strings.Contains(added, old.Slug+".apps.example.com") || strings.Contains(added, "by-hand") {
		t.Error(added)
	}
	a := app(fmt.Sprintf(image, "Shop", ""))
	if hosts(a["id"]) != "shop.apps.example.com true record" || !strings.Contains(n.all(), "shop.apps.example.com:203.0.113.10") {
		t.Error(hosts(a["id"]), n.all())
	}
	if none := app(fmt.Sprintf(image, "Quiet", `,"address":false`)); hosts(none["id"]) != "" {
		t.Error(hosts(none["id"]))
	}
	if copied := w.ok("owner", "POST", "/apps/"+fmt.Sprint(a["id"])+"/copy", `{"name":"Shop test"}`)["item"].(map[string]any); hosts(copied["id"]) != "shop-test.apps.example.com true record" {
		t.Error(hosts(copied["id"]))
	}
	if g := w.ok("dev", "GET", "/address", ""); g["host"] != "apps.example.com" {
		t.Error(g)
	}
	// One certificate for all of them, so its news counts for all; those elsewhere have their own.
	routes, _, err := w.routes(bg)
	w.must(err)
	for _, route := range routes {
		for _, h := range route.Hosts {
			want := ""
			if strings.HasSuffix(h.Host, ".apps.example.com") {
				want = "*.apps.example.com"
			}
			if h.Cert != want {
				t.Errorf("%+v", h)
			}
		}
	}
	w.OnCert("*.apps.example.com", nil)
	if d := w.domain(fmt.Sprint(a["id"]), "shop.apps.example.com"); d.Status != domainActive {
		t.Error(d)
	}
	w.OnCert("*.apps.example.com", core.Unavailable("no_certificate", core.T("no", "yok")))
	if d := w.domain(fmt.Sprint(a["id"]), "shop.apps.example.com"); d.Status != domainActive {
		t.Error("it had one before:", d)
	}
	// Nothing tells about a certificate that is there already.
	w.o.Proxy = sharedReady{}
	late := app(fmt.Sprintf(image, "Late", ""))
	w.until("the name works", func() bool {
		return w.domain(fmt.Sprint(late["id"]), "late.apps.example.com").Status == domainActive
	})
	w.ok("owner", "PUT", "/address", `{"host":""}`)
	if a := app(fmt.Sprintf(image, "After", "")); hosts(a["id"]) != "" {
		t.Error(hosts(a["id"]))
	}
}

type sharedReady struct{ fakeProxy }

func (sharedReady) Status() ProxyStatus {
	return ProxyStatus{HTTP: ":80", HTTPS: ":443", Certificates: []Certificate{{Host: "*.apps.example.com", ExpiresAt: core.Now() + 1e9}}}
}
