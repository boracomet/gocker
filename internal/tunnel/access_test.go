package tunnel

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
)

func TestAllowed(t *testing.T) {
	network := netip.MustParsePrefix("10.77.0.0/24")
	allow := []string{"192.168.1.0/24", "fe80::/10", "2001:db8:1::/48"}
	for _, c := range []struct {
		ip                    string
		local, tunnel, public bool
	}{
		{"127.0.0.1", true, true, true},
		{"127.9.9.9", true, true, true},
		{"::1", true, true, true},
		{"::ffff:127.0.0.1", true, true, true},
		{"10.77.0.2", false, true, true},
		{"::ffff:10.77.0.2", false, true, true},
		{"10.78.0.2", false, false, true},
		{"192.168.1.7", false, true, true},
		{"192.168.2.7", false, false, true},
		{"fe80::1%en0", false, true, true},
		{"2001:db8:1::5", false, true, true},
		{"2001:db8:2::5", false, false, true},
		{"8.8.8.8", false, false, true},
	} {
		for mode, want := range map[string]bool{modeLocal: c.local, modeTunnel: c.tunnel, modePublic: c.public} {
			p, err := newPolicy(accessSettings{Mode: mode, Allow: allow}, network)
			if err != nil {
				t.Fatal(err)
			}
			if got := p.allowed(netip.MustParseAddr(c.ip)); got != want {
				t.Errorf("%s in mode %s: %v, want %v", c.ip, mode, got, want)
			}
		}
	}
	for _, mode := range []string{modeLocal, modeTunnel, modePublic, ""} {
		if p, _ := newPolicy(accessSettings{Mode: mode}, netip.Prefix{}); p.allowed(netip.Addr{}) || mode != modePublic && p.allowed(network.Addr().Next()) {
			t.Errorf("mode %q without a tunnel lets too much in", mode)
		}
	}
}

func TestHostAllowed(t *testing.T) {
	p, err := newPolicy(accessSettings{Mode: modeLocal, Hosts: []string{"server.local"}, PanelHost: "panel.example.com"}, netip.Prefix{})
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{
		"localhost": true, "LOCALHOST": true, "localhost.": true, "127.0.0.1": true, "::1": true, "[::1]": true, "203.0.113.7": true,
		"server.local": true, "Panel.Example.com": true, "panel.example.com.": true,
		"gocker.localhost": true, "Gocker.localhost.": true, "a.gocker.localhost": false, "blog.localhost": false, "a.panel.example.com": false, "example.com": false, "": false, ".": false, "127.0.0.1.evil.example": false, "1.2.3": false,
	} {
		if got := p.hostAllowed(host); got != want {
			t.Errorf("%q: %v, want %v", host, got, want)
		}
	}
	// Other machines answer at the addresses of the doors, and browsers send a cookie to every port of an address.
	p, err = newPolicy(accessSettings{Mode: modeTunnel, Hosts: []string{"10.77.5.227"}}, netip.MustParsePrefix("10.77.5.0/24"))
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{"10.77.5.1": true, "10.77.5.191": true, "10.77.5.226": false, "[::ffff:10.77.5.226]": false, "10.77.5.227": false, "10.77.5.194": false, "10.78.5.226": true} {
		if got := p.hostAllowed(host); got != want {
			t.Errorf("%q: %v, want %v", host, got, want)
		}
	}
}

func TestSaveAccess(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	put := func(mode, panelHost string, allow, hosts []string) obj {
		return obj{"mode": mode, "panelHost": panelHost, "allow": allow, "hosts": hosts}
	}
	var got struct {
		Mode, PanelHost, Listen, YourIP string
		Allow, Hosts, PublicIPs         []string
	}
	if body := p.ok("GET", "/access", nil, &got); got.Mode != modeLocal || got.Listen != "127.0.0.1:7878" || got.YourIP != "127.0.0.1" || strings.Contains(string(body), "null") {
		t.Fatalf("a new panel: %s", body)
	}

	for _, c := range []struct {
		code, field string
		in          obj
	}{
		{"bad_mode", "mode", put("open", "", nil, nil)},
		{"bad_allow", "allow", put("tunnel", "", []string{"0.0.0.0/0"}, nil)},
		{"bad_allow", "allow", put("tunnel", "", []string{"::/0"}, nil)},
		{"bad_allow", "allow", put("tunnel", "", []string{"128.0.0.0/1"}, nil)},
		{"bad_allow", "allow", put("tunnel", "", []string{"8.0.0.0/8"}, nil)},
		{"bad_allow", "allow", put("tunnel", "", []string{"2000::/3"}, nil)},
		{"bad_allow", "allow", put("tunnel", "", []string{"home"}, nil)},
		{"bad_allow", "allow", put("tunnel", "", slices.Repeat([]string{"10.0.0.1"}, 65), nil)},
		{"bad_host", "hosts", put("tunnel", "", nil, []string{"blog.localhost"})},
		{"bad_host", "hosts", put("tunnel", "", nil, []string{"localhost"})},
		{"bad_host", "hosts", put("tunnel", "", nil, []string{"http://a.example"})},
		{"bad_host", "hosts", put("tunnel", "", nil, []string{"*.example.com"})},
		{"bad_host", "hosts", put("tunnel", "", nil, []string{"örnek.com"})},
		{"bad_panel_host", "panelHost", put("tunnel", "panel", nil, nil)},
		{"bad_panel_host", "panelHost", put("tunnel", "203.0.113.7", nil, nil)},
		{"bad_panel_host", "panelHost", put("tunnel", "panel.example.com:443", nil, nil)},
		{"bad_panel_host", "panelHost", put("tunnel", "a.example\nb", nil, nil)},
		{"panel_host_required", "panelHost", put("public", "", nil, nil)},
	} {
		p.refused(400, c.code, c.field, "PUT", "/access", c.in)
	}

	// Public needs two-step sign-in on the caller's own account.
	public := put("public", "Panel.Example.com.", nil, nil)
	p.refused(409, "two_factor_required", "", "PUT", "/access", public)
	st := p.s.o.Store
	if _, err := st.DB.Exec(`UPDATE users SET totp_on = 1`); err != nil {
		t.Fatal(err)
	}
	// An app's name would receive the panel's session cookie.
	for _, q := range []string{
		`INSERT INTO apps (id, slug, name, source, driver, created_by, created_at, updated_at) VALUES ('app_1', 'blog', 'Blog', 'image', 'docker', 'user_1', 1, 1)`,
		`INSERT INTO domains (id, app_id, host, created_at) VALUES ('dom_1', 'app_1', 'Blog.example.com', 1)`,
	} {
		if _, err := st.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	p.refused(409, "name_in_use", "panelHost", "PUT", "/access", put("public", "blog.example.com", nil, nil))
	p.refused(409, "name_in_use", "hosts", "PUT", "/access", put("local", "", nil, []string{"blog.example.com"}))
	p.s.o.StatusHost = func() string { return "status.example.com" }
	p.refused(409, "name_in_use", "panelHost", "PUT", "/access", put("public", "status.example.com", nil, nil))
	p.refused(409, "name_in_use", "hosts", "PUT", "/access", put("local", "", nil, []string{"status.example.com"}))
	if p.s.Mode() != modeLocal || p.audit() != "" {
		t.Fatal("a refused change must change nothing")
	}

	<-changedOrFail(t, p, func() { p.ok("PUT", "/access", public, &got) })
	if got.PanelHost != "panel.example.com" || p.s.PanelURL() != "https://panel.example.com" || p.s.Mode() != modePublic || p.s.PanelHost() != "panel.example.com" {
		t.Fatalf("public: %+v, %s", got, p.s.PanelURL())
	}
	if a := p.audit(); !strings.Contains(a, `access.update {`) || !strings.Contains(a, `"before":"local"`) {
		t.Errorf("audit: %s", a)
	}

	if n := p.s.PanelNames(); !slices.Equal(n, []string{"panel.example.com"}) {
		t.Errorf("names: %v", n)
	}

	// The rules survive a restart.
	p.open(p.s.o)
	if p.s.Mode() != modePublic || !p.s.HostAllowed("panel.example.com") || !p.s.Allowed(netip.MustParseAddr("8.8.8.8")) {
		t.Error("the saved rules were not loaded")
	}

	p.ok("PUT", "/access", put("tunnel", "", []string{"192.168.1.7/24", "192.168.1.0/24", "100.64.0.0/10", "10.0.0.0/8", "fd00::/8", "8.8.8.8", "::ffff:9.9.9.9"}, []string{"Server.local", "server"}), &got)
	if want := []string{"192.168.1.0/24", "100.64.0.0/10", "10.0.0.0/8", "fd00::/8", "8.8.8.8/32", "9.9.9.9/32"}; !slices.Equal(got.Allow, want) || !slices.Equal(got.Hosts, []string{"server.local", "server"}) {
		t.Errorf("cleaned lists: %v %v", got.Allow, got.Hosts)
	}
	p.ok("PUT", "/access", put("tunnel", "panel.example.com", nil, []string{"server.local", "panel.example.com"}), nil)
	if n := p.s.PanelNames(); !slices.Equal(n, []string{"server.local", "panel.example.com"}) {
		t.Errorf("names: %v", n)
	}
}

// Links in mails follow the mode and the names, so a role that only manages the network may not change them.
func TestOnlyOwnersMoveThePanel(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	if _, err := p.s.o.Store.DB.Exec(`UPDATE users SET totp_on = 1`); err != nil {
		t.Fatal(err)
	}
	now := accessSettings{Mode: modePublic, PanelHost: "panel.example.com", Hosts: []string{"b.example", "a.example"}, Allow: []string{}}
	p.ok("PUT", "/access", now, nil)

	// Somebody else, without two-step sign-in: the list of networks is still theirs to change.
	p.user = &core.Principal{UserID: "user_2", Caps: []core.Cap{core.CapNetwork}}
	for _, change := range []func(*accessSettings){
		func(a *accessSettings) { a.Mode = modeTunnel },
		func(a *accessSettings) { a.Mode = modeLocal },
		func(a *accessSettings) { a.PanelHost = "evil.example.com" },
		func(a *accessSettings) { a.PanelHost = "" },
		func(a *accessSettings) { a.Hosts = append(slices.Clone(a.Hosts), "evil.example.com") },
		func(a *accessSettings) { a.Hosts = nil },
	} {
		a := now
		a.Allow = []string{"10.0.0.0/8"}
		change(&a)
		p.refused(403, "forbidden", "", "PUT", "/access", a)
	}
	now.Allow, now.Hosts = []string{"10.0.0.0/8"}, []string{"a.example", "b.example"}
	p.ok("PUT", "/access", now, nil)
	if a, damage, err := p.s.access(t.Context()); err != nil || damage != nil || !slices.Equal(a.Allow, now.Allow) || a.Mode != modePublic || a.PanelHost != "panel.example.com" {
		t.Errorf("saved: %+v, %v", a, err)
	}
}

func changedOrFail(t *testing.T, p *panel, change func()) <-chan struct{} {
	t.Helper()
	select {
	case <-p.s.Changed():
		t.Error("a signal without a change")
	default:
	}
	change()
	if len(p.s.changed) != 1 {
		t.Fatal("a change must signal Changed")
	}
	return p.s.Changed()
}

func TestWouldLockYouOut(t *testing.T) {
	public := accessSettings{Mode: modePublic, PanelHost: "panel.example.com"}
	tunnel := accessSettings{Mode: modeTunnel, Allow: []string{"192.168.1.0/24"}}
	tail := []string{"100.64.0.0/10"}
	for _, c := range []struct {
		name, listen, ip string
		from, to         accessSettings
		refused          bool
	}{
		{"on the machine itself", "127.0.0.1:7878", "127.0.0.1", tunnel, accessSettings{Mode: modeLocal}, false},
		{"device in the tunnel closes it", "127.0.0.1:7878", "10.77.0.2", tunnel, accessSettings{Mode: modeLocal}, true},
		{"device in the tunnel empties the list", "127.0.0.1:7878", "10.77.0.2", tunnel, accessSettings{Mode: modeTunnel}, false},
		{"home network removes itself", "127.0.0.1:7878", "192.168.1.7", tunnel, accessSettings{Mode: modeTunnel}, true},
		{"home network keeps itself", "127.0.0.1:7878", "192.168.1.7", tunnel, accessSettings{Mode: modeTunnel, Allow: []string{"192.168.0.0/16"}}, false},
		{"visitor over the internet goes private", "127.0.0.1:7878", "8.8.8.8", public, accessSettings{Mode: modeTunnel}, true},
		{"allowed, but the panel would listen nowhere they can reach", "127.0.0.1:7878", "8.8.8.8", public, accessSettings{Mode: modeTunnel, Allow: []string{"8.8.8.8/32"}}, true},
		{"another private network of the machine does not help", "127.0.0.1:7878", "203.0.113.7", public, accessSettings{Mode: modeTunnel, Allow: []string{"203.0.113.7", "10.0.0.0/16"}}, true},
		{"home network narrowed to the own device", "127.0.0.1:7878", "192.168.1.7", tunnel, accessSettings{Mode: modeTunnel, Allow: []string{"192.168.1.7", "100.64.0.0/10"}}, false},
		{"home network narrowed to another device", "127.0.0.1:7878", "192.168.1.7", tunnel, accessSettings{Mode: modeTunnel, Allow: []string{"192.168.1.8", "100.64.0.0/10"}}, true},
		{"Tailscale goes public and stays on the list", "127.0.0.1:7878", "100.99.1.1", accessSettings{Mode: modeTunnel, Allow: tail}, accessSettings{Mode: modePublic, PanelHost: "panel.example.com", Allow: tail}, false},
		{"Tailscale goes public and leaves the list", "127.0.0.1:7878", "100.99.1.1", accessSettings{Mode: modeTunnel, Allow: tail}, public, true},
		{"visitor over the internet mistypes the new name", "127.0.0.1:7878", "8.8.8.8", public, accessSettings{Mode: modePublic, PanelHost: "pannel.example.com"}, true},
		{"visitor over the internet keeps the name", "127.0.0.1:7878", "8.8.8.8", public, accessSettings{Mode: modePublic, PanelHost: "panel.example.com", Allow: tail}, false},
		{"the same with a panel that listens everywhere", "0.0.0.0:7878", "8.8.8.8", public, accessSettings{Mode: modeTunnel, Allow: []string{"8.8.8.8/32"}}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newPanel(t, c.listen)
			if err := p.s.o.Store.SetSetting(t.Context(), accessKey, c.from); err != nil {
				t.Fatal(err)
			}
			if err := p.s.o.Store.SetSetting(t.Context(), tunnelKey, tunnelSettings{Endpoint: "8.8.4.4", Port: 51820, Network: "10.77.0.0/24", PublicKey: newPresharedKey()}); err != nil {
				t.Fatal(err)
			}
			if _, err := p.s.o.Store.DB.Exec(`UPDATE users SET totp_on = 1`); err != nil {
				t.Fatal(err)
			}
			p.open(p.s.o)
			p.s.interfaces = ifs("127.0.0.1/8", "192.168.1.10/24", "10.0.0.5/16", "100.70.1.2/32")
			p.ip, p.host, p.tls = c.ip, "10.77.0.1:7878", c.from.Mode == modePublic
			if !c.refused {
				p.ok("PUT", "/access", c.to, nil)
				return
			}
			p.refused(409, "would_lock_you_out", "", "PUT", "/access", c.to)
			if p.s.Mode() != c.from.Mode {
				t.Error("the refused change was applied")
			}
		})
	}
}

// Every route needs the capability, and the routes marked confirm need the password when nothing was wired.
func TestPermissions(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	routes := []struct {
		method, path string
		confirm      bool
	}{
		{"GET", "/access", false}, {"PUT", "/access", true}, {"GET", "/tunnel", false}, {"POST", "/tunnel", true}, {"GET", "/tunnel/server-config", true},
		{"POST", "/tunnel/peers", true}, {"DELETE", "/tunnel/peers/x", false}, {"GET", "/tunnel/guide?method=ssh", false},
		{"GET", "/tunnel/servers", false}, {"PUT", "/tunnel/servers", true}, {"POST", "/tunnel/doors", true}, {"DELETE", "/tunnel/doors/x", false}, {"PATCH", "/tunnel/peers/x", true},
	}
	o := p.s.o
	o.Confirm, o.Person = nil, nil
	p.open(o)
	for _, r := range routes {
		if r.confirm {
			p.refused(403, "confirm_required", "", r.method, r.path, obj{})
		}
	}
	early := func(*gin.Context) { t.Error("asked for the password before the capability") }
	p.open(Options{Store: o.Store, Audit: o.Audit, PanelAddr: o.PanelAddr, Confirm: early, Person: early})
	p.user = &core.Principal{UserID: "user_1", Caps: slices.DeleteFunc(slices.Clone(core.AllCaps), func(c core.Cap) bool { return c == core.CapNetwork })}
	for _, r := range routes {
		p.refused(403, "forbidden", "", r.method, r.path, obj{})
	}
}

func TestAddresses(t *testing.T) {
	network := netip.MustParsePrefix("10.77.0.0/24")
	home := []string{"192.168.1.0/24", "100.64.0.0/10", "8.8.8.0/24"}
	for _, c := range []struct {
		name, listen, url string
		a                 accessSettings
		network           netip.Prefix
		extra             []string
	}{
		{"new", "127.0.0.1:7878", "http://gocker.localhost:7878", accessSettings{Mode: modeLocal}, netip.Prefix{}, nil},
		{"new, IPv6", "[::1]:7878", "http://gocker.localhost:7878", accessSettings{Mode: modeLocal}, netip.Prefix{}, nil},
		{"only this machine, tunnel prepared", "127.0.0.1:7878", "http://gocker.localhost:7878", accessSettings{Mode: modeLocal, Allow: home}, network, nil},
		{"tunnel mode before the tunnel", "127.0.0.1:7878", "http://gocker.localhost:7878", accessSettings{Mode: modeTunnel}, netip.Prefix{}, nil},
		{"tunnel", "127.0.0.1:7878", "http://10.77.0.1:7878", accessSettings{Mode: modeTunnel}, network, []string{"10.77.0.1:7878"}},
		{"tunnel and networks", "localhost:9000", "http://10.77.0.1:9000", accessSettings{Mode: modeTunnel, Allow: home}, network, []string{"100.70.1.2:9000", "192.168.1.10:9000", "10.77.0.1:9000"}},
		{"public", "127.0.0.1:7878", "https://p.example.com", accessSettings{Mode: modePublic, PanelHost: "p.example.com", Allow: home}, network, []string{"100.70.1.2:7878", "192.168.1.10:7878", "10.77.0.1:7878"}},
		{"listens everywhere", "0.0.0.0:7878", "http://10.77.0.1:7878", accessSettings{Mode: modeTunnel, Allow: home}, network, nil},
		{"listens everywhere, short", ":7878", "http://100.70.1.2:7878", accessSettings{Mode: modeTunnel, Allow: home}, netip.Prefix{}, nil},
		{"already on the home network", "192.168.1.10:7878", "http://100.70.1.2:7878", accessSettings{Mode: modeTunnel, Allow: home}, netip.Prefix{}, []string{"100.70.1.2:7878", "127.0.0.1:7878"}},
		{"on the home network, only this machine", "192.168.1.10:7878", "http://gocker.localhost:7878", accessSettings{Mode: modeLocal}, netip.Prefix{}, []string{"127.0.0.1:7878"}},
		// Without WireGuard the links in mails must still lead to the panel and not to the reader's own computer.
		{"Tailscale", "127.0.0.1:7878", "http://100.70.1.2:7878", accessSettings{Mode: modeTunnel, Allow: []string{"100.64.0.0/10"}, PanelHost: "p.example.com"}, netip.Prefix{}, []string{"100.70.1.2:7878"}},
		{"Tailscale with a name", "127.0.0.1:7878", "http://panel.tail1234.ts.net:7878", accessSettings{Mode: modeTunnel, Allow: []string{"100.64.0.0/10"}, Hosts: []string{"panel.tail1234.ts.net"}, PanelHost: "p.example.com"}, netip.Prefix{}, []string{"100.70.1.2:7878"}},
		{"single devices", "127.0.0.1:7878", "http://100.70.1.2:7878", accessSettings{Mode: modeTunnel, Allow: []string{"192.168.1.50/32", "100.99.1.1/32"}}, netip.Prefix{}, []string{"100.70.1.2:7878", "192.168.1.10:7878"}},
		{"a wide range", "127.0.0.1:7878", "http://10.77.0.1:7878", accessSettings{Mode: modeTunnel, Allow: []string{"10.0.0.0/8"}}, network, []string{"10.77.0.1:7878"}},
		{"somebody on the internet", "0.0.0.0:7878", "http://p.example.com:7878", accessSettings{Mode: modeTunnel, Allow: []string{"203.0.113.7/32"}, PanelHost: "p.example.com"}, netip.Prefix{}, nil},
	} {
		s, err := New(Options{Store: newPanel(t, c.listen).s.o.Store, PanelAddr: c.listen})
		if err != nil {
			t.Fatal(err)
		}
		// The machine also has a public address in an allowed range: the panel must not listen there.
		s.interfaces = ifs("127.0.0.1/8", "192.168.1.10/24", "100.70.1.2/32", "8.8.8.7/24", "fe80::1/64", "10.77.0.193/32", "10.77.0.225/32", "10.77.0.226/32")
		p, err := newPolicy(c.a, c.network)
		if err != nil {
			t.Fatal(err)
		}
		s.policy.Store(p)
		if got := s.PanelURL(); got != c.url {
			t.Errorf("%s: PanelURL %s, want %s", c.name, got, c.url)
		}
		if got := s.ExtraListen(); !slices.Equal(got, c.extra) {
			t.Errorf("%s: ExtraListen %v, want %v", c.name, got, c.extra)
		}
	}
	for _, bad := range []string{"", "127.0.0.1", "127.0.0.1:http", "127.0.0.1:99999"} {
		if _, err := New(Options{PanelAddr: bad}); err == nil {
			t.Errorf("panel address %q was accepted", bad)
		}
	}
}

func TestPublicIPs(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	if got := p.s.PublicIPs(t.Context()); got == nil || len(got) != 0 {
		t.Errorf("behind a router: %v", got)
	}
	down := iface{addrs: []netip.Prefix{netip.MustParsePrefix("9.9.9.9/24")}}
	up, _ := ifs("127.0.0.1/8", "10.0.0.5/8", "172.17.0.1/16", "100.64.3.4/10", "169.254.1.1/16", "198.18.0.1/16", "192.0.0.2/32", "2a00:1450::5/64", "fd00::1/64", "fe80::1/64", "::1/128", "8.8.8.8/24", "8.8.8.8/32")()
	p.s.interfaces = func() ([]iface, error) { return append(up, down), nil }
	if got := p.s.PublicIPs(t.Context()); !slices.Equal(got, []string{"8.8.8.8", "2a00:1450::5"}) {
		t.Errorf("got %v", got)
	}
	if real, err := systemInterfaces(); err != nil || !slices.ContainsFunc(real, func(i iface) bool { return i.up && i.has(netip.MustParseAddr("127.0.0.1")) }) {
		t.Errorf("this machine's interfaces: %v, %v", real, err)
	}
}
