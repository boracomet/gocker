package deploy

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestIPName(t *testing.T) {
	for _, c := range []struct{ slug, ip, want string }{
		{"blog", "203.0.113.7", "blog.203-0-113-7.sslip.io"},
		{"blog-2", "192.168.1.20", "blog-2.192-168-1-20.sslip.io"},
		{"blog", "2001:db8::1", "blog.2001-0db8-0000-0000-0000-0000-0000-0001.sslip.io"},
		// Names in which the service would find another address.
		{"10-0-0-1", "203.0.113.7", "app10001.203-0-113-7.sslip.io"},
		{"my-10-0-0-1-app", "203.0.113.7", "appmy10001app.203-0-113-7.sslip.io"},
		{"deadbeef", "203.0.113.7", "appdeadbeef.203-0-113-7.sslip.io"},
		{"a-b-c-d-e-f-1-2", "203.0.113.7", "appabcdef12.203-0-113-7.sslip.io"},
	} {
		ip := netip.MustParseAddr(c.ip)
		got := ipName(c.slug, ip)
		if got != c.want {
			t.Errorf("%s at %s: %s, want %s", c.slug, c.ip, got, c.want)
		}
		if clean, err := cleanHost(got); err != nil || clean != got {
			t.Errorf("%s is not a name an app may have: %v", got, err)
		}
		if back, ok := ipInName(got); !ok || back != ip {
			t.Errorf("%s: read back %v %v", got, back, ok)
		}
	}
	for _, host := range []string{"blog.example.com", "sslip.io", "blog.sslip.io", "203-0-113-7.sslip.io.example.com"} {
		if ip, ok := ipInName(host); ok {
			t.Errorf("%s: found %v", host, ip)
		}
	}
}

func TestAddIPName(t *testing.T) {
	w := newWeb(t)
	found := map[string][]string{}
	w.o.LookupHost = func(_ context.Context, host string) ([]string, error) {
		if ips, ok := found[host]; ok {
			return ips, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	app := w.addApp(func(a *core.App) { a.Slug = "blog" }, nil, nil)
	hidden := w.addApp(func(a *core.App) { a.Web, a.Port = false, 5432 }, nil, nil)
	w.live(app.ID)
	path := "/apps/" + app.ID + "/domains"

	const public, home, cloud = "blog.203-0-113-7.sslip.io", "blog.192-168-1-20.sslip.io", "blog.198-51-100-9.sslip.io"
	found[public], found[cloud] = []string{"203.0.113.7"}, []string{"198.51.100.9"}
	out := w.ok("owner", "POST", path+"/ip", `{}`)
	if item(out, "item", "host") != public || item(out, "item", "https") != true || out["url"] != "http://"+public {
		t.Fatalf("with the address of the machine: %v", out)
	}
	if out = w.ok("owner", "POST", path+"/ip", `{"address":" 192.168.1.20 "}`); item(out, "item", "host") != home || item(out, "item", "https") != false {
		t.Fatalf("inside the own network: %v", out)
	}
	if h := w.router.hosts(app.ID); !slices.Equal(h, []string{"blog.localhost:false", public + ":true", home + ":false"}) {
		t.Fatalf("addresses %v", h)
	}
	for body, code := range map[string]string{
		`{}`:                        "domain_taken",
		`{"address":"blog"}`:        "bad_address",
		`{"address":"127.0.0.1"}`:   "bad_address",
		`{"address":"0.0.0.0"}`:     "bad_address",
		`{"address":"224.0.0.1"}`:   "bad_address",
		`{"address":"fe80::1%en0"}`: "bad_address",
	} {
		if status, got, _ := w.call("owner", "POST", path+"/ip", body); status < 400 || got != code {
			t.Errorf("%s: %d %s", body, status, got)
		}
	}
	if status, _, _ := w.call("viewer", "POST", path+"/ip", `{}`); status < 400 {
		t.Errorf("somebody who may only look: %d", status)
	}
	if _, code, _ := w.call("owner", "POST", "/apps/"+hidden.ID+"/domains/ip", `{}`); code != "not_web" {
		t.Errorf("an app without a page: %s", code)
	}

	// Behind the network of a cloud provider the machine does not know its own address. The person typed it.
	if r := w.checkDNS(t.Context(), cloud); !r.OK || !strings.Contains(r.Message.EN, "198.51.100.9") {
		t.Errorf("an address the machine does not know: %+v", r)
	}
	if r := w.checkDNS(t.Context(), public); !r.OK || r.Message.EN != "This name leads to this server." {
		t.Errorf("the address of the machine: %+v", r)
	}
	if r := w.checkDNS(t.Context(), home); r.OK || strings.Contains(r.Message.EN, "domain provider") {
		t.Errorf("a name nobody answers: %+v", r)
	}
	w.o.PublicIPs = func(context.Context) []string { return []string{"2001:db8::1"} }
	if _, code, _ := w.call("owner", "POST", path+"/ip", `{}`); code != "address_unknown" {
		t.Errorf("a machine without a public IPv4 address: %s", code)
	}
}

// The visitors of an app on another server arrive there, whatever this machine can do.
func TestIPNameOnServer(t *testing.T) {
	w := newWeb(t)
	w.o.Fronts = &fakeFronts{}
	w.o.LookupHost = func(context.Context, string) ([]string, error) { return []string{"203.0.113.99"}, nil }
	app := w.addApp(func(a *core.App) { a.Slug, a.ServerID, a.NoIndex = "blog", "srv_far", true }, nil, nil)
	const want = "blog.203-0-113-99.sslip.io"
	out := w.ok("owner", "POST", "/apps/"+app.ID+"/domains/ip", `{}`)
	if item(out, "item", "host") != want || item(out, "item", "https") != true || out["url"] != "http://"+want {
		t.Fatalf("%v", out)
	}
	if r := w.o.Fronts.(*fakeFronts).of("srv_far"); len(r) != 1 || !r[0].NoIndex || len(r[0].Hosts) != 1 || r[0].Hosts[0].Host != want {
		t.Errorf("the server was told %+v", r)
	}
}

// A domain of its own is the address of an app, also when the name with the IP address was there first.
func TestOwnDomainFirst(t *testing.T) {
	w := newWeb(t)
	w.o.LookupHost = func(context.Context, string) ([]string, error) { return []string{"203.0.113.7"}, nil }
	app := w.addApp(func(a *core.App) { a.Slug = "blog" }, nil, nil)
	w.live(app.ID)
	w.ok("owner", "POST", "/apps/"+app.ID+"/domains/ip", `{}`)
	w.OnCert("blog.203-0-113-7.sslip.io", nil)
	url := func() any { return item(w.ok("owner", "GET", "/apps/"+app.ID, ""), "item", "url") }
	if u := url(); u != "https://blog.203-0-113-7.sslip.io" {
		t.Fatalf("the only name: %v", u)
	}
	w.ok("owner", "POST", "/apps/"+app.ID+"/domains", `{"host":"blog.example.com"}`)
	w.OnCert("blog.example.com", nil)
	if u := url(); u != "https://blog.example.com" {
		t.Fatalf("next to a domain: %v", u)
	}
}

func TestWhichNameIsShown(t *testing.T) {
	name := func(host, service, status string) core.Domain {
		return core.Domain{Host: host, Service: service, Status: status}
	}
	own, made, part := name("shop.example.com", "", domainActive), name("shop.203-0-113-7.sslip.io", "", domainActive), name("api.example.com", "api", domainActive)
	if a, b := standing(own, true), standing(made, true); a <= b || b <= 0 || standing(own, false) <= standing(part, false) {
		t.Errorf("a name of its own %d, one made from the address %d", a, b)
	}
	if standing(part, true) != 0 || standing(part, false) != 1 || standing(name("new.example.com", "", domainPending), true) != 0 {
		t.Error("shows a name that is not that of the app")
	}
}
