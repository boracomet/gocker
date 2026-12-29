package tunnel

import (
	"slices"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestRecordIPs(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	for name, c := range map[string]struct{ has, want []string }{
		"a server":                    {[]string{"8.8.8.8/24", "8.8.4.4/24", "2a00:1450::5/64", "2a00:1450::6/64"}, []string{"8.8.4.4", "2a00:1450::5"}},
		"a server with Docker":        {[]string{"172.17.0.1/16", "8.8.8.8/24"}, []string{"8.8.8.8"}},
		"a server with only IPv6":     {[]string{"2a00:1450::5/64"}, []string{"2a00:1450::5"}},
		"at home, with IPv6":          {[]string{"192.168.1.10/24", "2a00:1450::5/64"}, nil},
		"at home":                     {[]string{"192.168.1.10/24"}, nil},
		"behind a provider's network": {[]string{"100.64.3.4/10"}, nil},
	} {
		p.s.interfaces = ifs(c.has...)
		if got := p.s.RecordIPs(t.Context()); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestPrivateName(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	works := ""
	p.s.o.SecureURL = func(host string) string {
		if host == works {
			return "https://" + host
		}
		return ""
	}
	name := func(wantName, wantAddress, wantURL string) {
		t.Helper()
		if n, a := p.s.PrivateName(); n != wantName || a != wantAddress {
			t.Errorf("%q at %q, want %q at %q", n, a, wantName, wantAddress)
		}
		if u := p.s.PanelURL(); u != wantURL {
			t.Errorf("%s, want %s", u, wantURL)
		}
	}
	name("", "", "http://gocker.localhost:7878")
	p.ok("PUT", "/access", accessSettings{Mode: modeTunnel, Allow: []string{"192.168.1.0/24"}, Hosts: []string{"panel.example.com"}}, nil)
	name("panel.example.com", "192.168.1.10", "http://panel.example.com:7878")
	works = "panel.example.com"
	name("panel.example.com", "192.168.1.10", "https://panel.example.com")
	p.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8", "network": "10.77.0.0/24"}, nil)
	p.ok("POST", "/tunnel/peers", obj{"name": "phone", "os": "ios"}, nil)
	name("panel.example.com", "10.77.0.1", "https://panel.example.com")
	p.ok("PUT", "/access", accessSettings{Mode: modeTunnel, Allow: []string{"192.168.1.0/24"}, Hosts: []string{"nas"}}, nil)
	name("", "", "http://10.77.0.1:7878") // no certificate for a name without a domain
}

func TestPasskeyOrigins(t *testing.T) {
	p := newPanel(t, "127.0.0.1:9090")
	check := func(port string, want ...string) {
		t.Helper()
		if got := p.s.PasskeyOrigins(port); !slices.Equal(got, want) {
			t.Errorf("passkey origins = %v, want %v", got, want)
		}
	}
	local := []string{"http://localhost:9090", "http://gocker.localhost:9090"}
	check("", local...)
	a := accessSettings{Mode: modePublic, PanelHost: "panel.example.com", Hosts: []string{"192.168.1.10", "private.example.com"}}
	for _, via := range []string{"", core.ViaTunnel} {
		a.Via = via
		policy, err := newPolicy(a, p.s.policy.Load().network)
		if err != nil {
			t.Fatal(err)
		}
		p.s.policy.Store(policy)
		public := "https://panel.example.com:8443"
		if via == core.ViaTunnel {
			public = "https://panel.example.com"
		}
		check("8443", append(slices.Clone(local), "https://private.example.com:8443", public)...)
	}
}
