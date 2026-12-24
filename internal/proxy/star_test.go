package proxy

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestNamesWithAStar(t *testing.T) {
	host := func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("tenant " + r.Host)) }
	p := New(Options{HTTPAddr: "127.0.0.1:0", HTTPSAddr: "off", Own: func() []string { return []string{"Panel.example.com"} }})
	p.Apply([]core.Route{
		route("many", backend(t, host), plain("many.localhost"), plain("*.example.com"), core.RouteHost{Host: "*.t.example.org", Tunnel: true}),
		route("one", backend(t, says("one")), plain("one.example.com")),
	})
	for name, want := range map[string]string{
		"anna.example.com": "tenant anna.example.com", "ANNA.example.com.": "tenant ANNA.example.com.", "one.example.com": "one",
		"example.com": "", "a.b.example.com": "", "panel.example.com": "", "example.org": "", "a.t.example.org": "",
		"x.localhost": "", "bad@anna.example.com": "", "a!.example.com": "",
	} {
		w := ask(p, "GET", "http://"+name+"/", func(r *http.Request) { r.Host = name })
		if want == "" && w.Code != 404 && w.Code != 400 || want != "" && w.Body.String() != want {
			t.Errorf("%s: %d %.60s", name, w.Code, w.Body)
		}
	}
	r := httptest.NewRequest("GET", "http://a.t.example.org/", nil)
	r.RemoteAddr = "127.0.0.1:5000"
	w := httptest.NewRecorder()
	if p.TunneledNames().ServeHTTP(w, r); w.Body.String() != "tenant a.t.example.org" {
		t.Error("through the tunnel:", w.Code)
	}
}

func TestOneCertificateForAStar(t *testing.T) {
	ca, dns := newAuthority(t, checkDNS), &fakeDNS{zone: ".example.com"}
	p := New(Options{HTTPAddr: "127.0.0.1:0", HTTPSAddr: "127.0.0.1:0", CertDir: t.TempDir(), ACME: ca.client(), DNS: dns})
	p.Apply([]core.Route{route("many", backend(t, says("many")), secure("*.example.com"), secure("*.example.org"))})
	start(t, p)
	eventually(t, "the certificate", func() bool { return p.Secure("anna.example.com") })
	for _, name := range []string{"anna.example.com", "ben.example.com"} {
		names, err := shown(p, name)
		if err != nil || !slices.Equal(names, []string{"*.example.com"}) {
			t.Error(name, names, err)
		}
	}
	if ca.count() != 1 || !slices.Equal(ca.orders, []string{"*.example.com"}) {
		t.Error("orders:", ca.orders)
	}
	if w := ask(p, "GET", "http://anna.example.com/x", nil); w.Code != 308 || w.Header().Get("Location") != "https://anna.example.com/x" {
		t.Error(w.Code, w.Header())
	}
	if _, err := os.Stat(filepath.Join(p.o.CertDir, "_.example.com")); err != nil {
		t.Error(err)
	}
	// Nobody can prove the other one, and the authority is not asked for it.
	eventually(t, "the reason", func() bool { return p.Certificates()[1].Error.EN != "" })
	if all := p.Certificates(); all[1].Host != "*.example.org" || all[1].Error.EN != errStar.Message.EN || all[0].ExpiresAt == 0 {
		t.Error(all)
	}
	if _, err := shown(p, "a.b.example.com"); err == nil {
		t.Error("a certificate for a name nobody has")
	}
}

// shown returns the names on the certificate that a visitor of host gets.
func shown(p *Proxy, host string) ([]string, error) {
	c, err := tls.Dial("tcp", p.https.bound.String(), &tls.Config{ServerName: host, InsecureSkipVerify: true}) // the test authority is known to nobody
	if err != nil {
		return nil, err
	}
	defer c.Close()
	leaf := c.ConnectionState().PeerCertificates[0]
	return leaf.DNSNames, leaf.VerifyHostname(host)
}

// Names begin to share a certificate, or cease to: nobody may see an error until the new one is there.
func TestSharedCertificate(t *testing.T) {
	p := New(Options{HTTPAddr: "127.0.0.1:0", HTTPSAddr: "127.0.0.1:0", CertDir: t.TempDir()})
	p.certs.issue = func(context.Context, string) ([]byte, error) { return nil, errOffline }
	p.certs.lookup = found
	shared := core.RouteHost{Host: "a.example.com", HTTPS: true, Cert: "*.example.com"}
	certify(t, p, "a.example.com")
	p.Apply([]core.Route{route("a", backend(t, says("a")), shared, core.RouteHost{Host: "b.example.com", HTTPS: true, Cert: "*.example.com"})})
	start(t, p)
	eventually(t, "the port", listening(&p.https))
	if all := p.certHosts(); !slices.Equal(all, []string{"*.example.com"}) {
		t.Error(all)
	}
	if names, err := shown(p, "a.example.com"); err != nil || !slices.Equal(names, []string{"a.example.com"}) {
		t.Error("the one from before:", names, err)
	}
	if _, err := shown(p, "b.example.com"); err == nil || p.Secure("b.example.com") {
		t.Error("a certificate from nowhere")
	}
	p.Apply([]core.Route{route("a", backend(t, says("a")), shared, secure("*.example.com"))})
	for i := range 20 {
		_, _ = shown(p, fmt.Sprintf("x%d.example.com", i))
	}
	p.certs.mu.Lock()
	if n := len(p.certs.state); n > 4 {
		t.Error("names that somebody made up stay in memory:", n)
	}
	p.certs.mu.Unlock()
	certify(t, p, "*.example.com")
	for _, host := range []string{"a.example.com", "b.example.com"} {
		if names, err := shown(p, host); err != nil || !slices.Equal(names, []string{"*.example.com"}) || !p.Secure(host) {
			t.Error(host, names, err)
		}
	}
	p.Apply([]core.Route{route("a", backend(t, says("a")), secure("a.example.com"), secure("c.example.com"))})
	if names, err := shown(p, "c.example.com"); err != nil || !slices.Equal(names, []string{"*.example.com"}) {
		t.Error("until it has its own:", names, err)
	}
}
