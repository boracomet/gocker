package deploy

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestCleanHost(t *testing.T) {
	for in, want := range map[string]string{
		"Blog.Example.COM":                     "blog.example.com",
		" https://example.com/ ":               "example.com",
		"example.com.":                         "example.com",
		"xn--mnchen-3ya.de":                    "xn--mnchen-3ya.de",
		"a-b.c1.example.co.uk":                 "a-b.c1.example.co.uk",
		"münchen.de":                           "not_ascii",
		"*.example.com":                        "wildcard",
		"192.168.1.5":                          "is_address",
		"[::1]":                                "is_address",
		"::1":                                  "is_address",
		"1.2.3":                                "bad_host",
		"localhost":                            "localhost",
		"blog.localhost":                       "localhost",
		"":                                     "missing_host",
		"example":                              "bad_host",
		"example.com:8080":                     "bad_host",
		"example.com/path":                     "bad_host",
		"-a.example.com":                       "bad_host",
		"a..example.com":                       "bad_host",
		"a_b.example.com":                      "bad_host",
		"user@example.com":                     "bad_host",
		"exa mple.com":                         "bad_host",
		"example.com\r\nX: y":                  "bad_host",
		strings.Repeat("a", 64) + ".com":       "bad_host",
		strings.Repeat("abcdefg.", 40) + "com": "bad_host",
	} {
		got, err := cleanHost(in)
		var e *core.Error
		if errors.As(err, &e) {
			got = e.Code
			if e.Message.EN == "" || e.Message.TR == "" || e.Field != "host" {
				t.Errorf("%q: incomplete message", in)
			}
		}
		if got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestDomains(t *testing.T) {
	w := newWeb(t)
	w.o.LookupHost = func(context.Context, string) ([]string, error) { return []string{"198.51.100.1"}, nil }
	app := w.addApp(func(a *core.App) { a.Slug = "blog" }, nil, nil)
	hidden := w.addApp(func(a *core.App) { a.Web, a.Port = false, 5432 }, nil, nil)
	w.live(app.ID)
	path := "/apps/" + app.ID + "/domains"
	out := w.ok("owner", "POST", path, `{"host":"Blog.Example.com","https":true}`)
	id := item(out, "item", "id").(string)
	w.ok("owner", "POST", path, `{"host":"plain.example.com","https":false}`)
	if h := w.router.hosts(app.ID); !slices.Equal(h, []string{"blog.localhost:false", "blog.example.com:true", "plain.example.com:false"}) {
		t.Fatalf("addresses %v", h)
	}
	for body, code := range map[string]string{
		`{"host":"BLOG.example.com"}`:  "domain_taken",
		`{"host":"panel.example.com"}`: "domain_taken",
		`{"host":"Server.local."}`:     "domain_taken", // every name of the panel, not only the public one
		`{"host":"10.0.0.1"}`:          "is_address",
	} {
		if status, got, _ := w.call("owner", "POST", path, body); status < 400 || got != code {
			t.Errorf("%s: %d %s", body, status, got)
		}
	}
	if _, code, _ := w.call("owner", "POST", "/apps/"+hidden.ID+"/domains", `{"host":"db.example.com"}`); code != "not_web" {
		t.Errorf("name for an app without a page: %s", code)
	}

	first := func(who string) map[string]any {
		return w.ok(who, "GET", path, "")["items"].([]any)[0].(map[string]any)
	}
	w.OnCert("blog.example.com", errors.New("acme: secret detail"))
	if d := first("owner"); d["status"] != domainError || !strings.Contains(d["lastError"].(string), "sertifika") {
		t.Fatalf("after a failed certificate, in Turkish: %v", d)
	}
	if d := first("viewer"); !strings.Contains(d["lastError"].(string), "certificate") || strings.Contains(d["lastError"].(string), "acme") {
		t.Fatalf("after a failed certificate, in English: %v", d)
	}
	w.OnCert("blog.example.com", nil)
	w.OnCert("panel.example.com", nil) // not an app: ignored
	view := w.ok("owner", "GET", "/apps/"+app.ID, "")
	if d := first("owner"); d["status"] != domainActive || d["lastError"] != "" || item(view, "item", "url") != "https://blog.example.com" {
		t.Fatalf("after a certificate: %v, url %v", d, item(view, "item", "url"))
	}
	// Another address, e.g. of Cloudflare, does not turn off a name that works.
	if r := w.ok("dev", "POST", path+"/"+id+"/check", ""); r["ok"] != false || first("owner")["status"] != domainActive {
		t.Fatalf("check: %v", r)
	}
	w.ok("owner", "DELETE", path+"/"+id, "")
	if h := w.router.hosts(app.ID); len(h) != 2 {
		t.Fatalf("addresses after delete: %v", h)
	}
}

// With a certificate of one's own nobody has to connect the account of the domain for a name with a star.
func TestStarWithOwnCertificate(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(nil, nil, nil)
	path, body := "/apps/"+app.ID+"/domains", `{"host":"*.example.com","https":true}`
	if code, out, _ := w.call("owner", "POST", path, body); code != 409 || out != "star_needs_dns" {
		t.Fatalf("without: %d %v", code, out)
	}
	w.o.Kept = func(host string) *tls.Certificate {
		if host == "*.example.com" {
			return &tls.Certificate{}
		}
		return nil
	}
	w.ok("owner", "POST", path, body)
}

type retried struct {
	fakeProxy
	hosts []string
}

func (r *retried) Retry(host string) { r.hosts = append(r.hosts, host) }

func TestCertificateNews(t *testing.T) {
	w := newWeb(t)
	proxy := &retried{}
	w.o.Proxy = proxy
	w.o.LookupHost = func(context.Context, string) ([]string, error) { return []string{"198.51.100.1"}, nil }
	app := w.addApp(nil, nil, nil)
	path := "/apps/" + app.ID + "/domains"
	id := item(w.ok("owner", "POST", path, `{"host":"a.example.com"}`), "item", "id").(string)
	w.OnCert("a.example.com", nil)
	for _, c := range []struct{ host, code, status string }{
		{"a.example.com", "certificate_not_saved", domainActive},
		{"a.example.com", "own_certificate_ends", domainActive}, // others tell about it, once for all its names
		{"a.example.com", "own_certificate_ended", domainError},
		{"a.example.com", "certificate_not_renewed", domainActive},
		{"a.example.com", "certificate_expired", domainError},
		{"panel.example.com", "certificate_expired", domainError},
	} {
		w.OnCert(c.host, core.Unavailable(c.code, core.T(c.code, c.code)))
		d := w.ok("owner", "GET", path, "")["items"].([]any)[0].(map[string]any)
		if d["status"] != c.status || d["lastError"] == "" {
			t.Errorf("%s: %v", c.code, d)
		}
	}
	if k := w.notes.kinds(); !slices.Equal(k, []string{core.EventCertificate, core.EventCertificate, core.EventCertificate}) {
		t.Errorf("told %v", k)
	}
	w.ok("dev", "POST", path+"/"+id+"/check", "") // the addresses differ, as behind a router
	if !slices.Equal(proxy.hosts, []string{"a.example.com"}) {
		t.Errorf("the proxy was asked for %v", proxy.hosts)
	}
}

// A check that ends together with a certificate must not put the name back to "waiting".
func TestCertificateDuringCheck(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, nil)
	d := core.Domain{ID: "dom_1", AppID: app.ID, Host: "a.example.com", HTTPS: true, Status: domainPending, CreatedAt: core.Now()}
	if err := b.st.AddDomain(bg, d); err != nil {
		t.Fatal(err)
	}
	wrong := dnsResult{Message: core.T("Another address.", "Başka bir adres.")}
	for i := range 300 {
		b.setDomain(bg, d.Host, domainPending, core.Text{})
		var wg sync.WaitGroup
		wg.Go(func() { b.noteDNS(bg, app, d.ID, wrong) })
		wg.Go(func() { b.OnCert(d.Host, nil) })
		wg.Wait()
		if got, err := b.domain(bg, app, d.ID); err != nil || got.Status != domainActive || got.LastError != "" {
			t.Fatalf("round %d: %+v %v", i, got, err)
		}
	}
}

func TestDNSCheck(t *testing.T) {
	b := newBench(t)
	for name, c := range map[string]struct {
		found []string
		err   error
		mine  []string
		ok    bool
		say   string
	}{
		"right":          {[]string{"203.0.113.7", "::ffff:203.0.113.7"}, nil, []string{"203.0.113.7"}, true, "leads to this server"},
		"wrong":          {[]string{"198.51.100.1"}, nil, []string{"203.0.113.7"}, false, "Change the record"},
		"both":           {[]string{"203.0.113.7", "2001:db8::1"}, nil, []string{"203.0.113.7"}, false, "also to 2001:db8::1"},
		"missing":        {nil, &net.DNSError{IsNotFound: true}, []string{"203.0.113.7"}, false, "type A with the value 203.0.113.7"},
		"no answer":      {nil, errors.New("timeout"), []string{"203.0.113.7"}, false, "try again"},
		"unknown server": {[]string{"198.51.100.1"}, nil, nil, false, "compare it yourself"},
	} {
		b.o.LookupHost = func(context.Context, string) ([]string, error) { return c.found, c.err }
		b.o.PublicIPs = func(context.Context) []string { return c.mine }
		r := b.checkDNS(bg, "blog.example.com")
		if r.OK != c.ok || !strings.Contains(r.Message.EN, c.say) || r.Message.TR == "" || r.Found == nil || r.Expected == nil {
			t.Errorf("%s: %+v", name, r)
		}
	}
}
