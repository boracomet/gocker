package tunnel

import (
	"errors"
	"net"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store/storetest"
)

// A password sent over plain http can be read on its way, so the public mode opens nothing for such requests.
func TestPublicModeIsForEncryptedRequests(t *testing.T) {
	p := newPanel(t, "0.0.0.0:7878")
	if _, err := p.s.o.Store.DB.Exec(`UPDATE users SET totp_on = 1`); err != nil {
		t.Fatal(err)
	}
	p.ok("PUT", "/access", accessSettings{Mode: modePublic, PanelHost: "panel.example.com", Allow: []string{"192.168.1.0/24"}}, nil)
	for ip, plain := range map[string]bool{"198.51.100.9": false, "2001:db8::1": false, "192.168.1.7": true, "127.0.0.1": true, "::ffff:127.0.0.1": true} {
		a := netip.MustParseAddr(ip)
		if !p.s.Allowed(a) || p.s.AllowedPlain(a) != plain {
			t.Errorf("%s: with TLS %v, without %v", ip, p.s.Allowed(a), p.s.AllowedPlain(a))
		}
	}
	p.ok("PUT", "/access", accessSettings{Mode: modeLocal}, nil)
	if p.s.AllowedPlain(netip.MustParseAddr("192.168.1.7")) || p.s.AllowedPlain(netip.Addr{}) || p.s.Allowed(netip.Addr{}) {
		t.Error("only this machine: somebody else got in")
	}
}

// With GOCKER_ADDR set to the machine's own network address, a new panel must still open on the machine.
func TestPanelOnOwnNetworkAddress(t *testing.T) {
	p := newPanel(t, "192.168.1.10:7878")
	p.ip, p.host = "192.168.1.10", "192.168.1.10:7878"
	p.ok("GET", "/access", nil, nil)
	if !slices.Equal(p.s.ExtraListen(), []string{"127.0.0.1:7878"}) || p.s.localAddr() != "127.0.0.1:7878" {
		t.Errorf("this machine and SSH: %v, %s", p.s.ExtraListen(), p.s.localAddr())
	}
	if p.s.Allowed(netip.MustParseAddr("192.168.1.11")) {
		t.Error("a neighbour got in")
	}
	// A device behind another router of the office: only the connection itself shows that it gets here.
	next, err := newPolicy(accessSettings{Mode: modeTunnel, Allow: []string{"192.168.0.0/16"}}, netip.Prefix{})
	if err != nil {
		t.Fatal(err)
	}
	q := newPanel(t, "127.0.0.1:7878")
	from := netip.MustParseAddr("192.168.5.7")
	if !q.s.reaches(next, from, netip.MustParseAddr("192.168.1.10")) || q.s.reaches(next, from, netip.MustParseAddr("203.0.113.5")) || q.s.reaches(next, from, netip.Addr{}) {
		t.Error("the address the connection came in on decides")
	}
}

// An app takes the name in the moment between the check and the write.
func TestNameTakenInBetween(t *testing.T) {
	storetest.FileOnly(t)
	p := newPanel(t, "127.0.0.1:7878")
	p.ok("PUT", "/access", accessSettings{Mode: modeTunnel, Hosts: []string{"old.example.com"}}, nil)
	before := p.audit()
	for _, q := range []string{
		`INSERT INTO apps (id, slug, name, source, driver, created_by, created_at, updated_at) VALUES ('app_1', 'blog', 'Blog', 'image', 'docker', 'user_1', 1, 1)`,
		`CREATE TRIGGER t AFTER UPDATE ON settings WHEN NEW.value LIKE '%new.example.com%' BEGIN INSERT INTO domains (id, app_id, host, created_at) VALUES ('dom_1', 'app_1', 'new.example.com', 1); END`,
	} {
		if _, err := p.s.o.Store.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	p.refused(409, "name_in_use", "hosts", "PUT", "/access", accessSettings{Mode: modeTunnel, Hosts: []string{"new.example.com"}})
	a, _, err := p.s.access(t.Context())
	if err != nil || !slices.Equal(a.Hosts, []string{"old.example.com"}) || !slices.Equal(p.s.PanelNames(), a.Hosts) || p.audit() != before {
		t.Errorf("the change was not taken back: %+v %v %v", a, p.s.PanelNames(), err)
	}
}

func (p *panel) problem() string {
	p.t.Helper()
	var a struct{ Problem core.Text }
	p.ok("GET", "/access", nil, &a)
	if (a.Problem.EN == "") != (a.Problem.TR == "") {
		p.t.Errorf("one language is missing: %+v", a.Problem)
	}
	return a.Problem.EN
}

// A damaged row must neither open the panel nor stop the program: the apps go on and the owner can repair it.
func TestDamagedSettings(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	put := func(key, value string) {
		t.Helper()
		if _, err := p.s.o.Store.DB.Exec(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value); err != nil {
			t.Fatal(err)
		}
		p.open(p.s.o)
	}
	owner := p.user
	for _, v := range []string{`{"mode":"tunnel","allow":["10.0.0.0/8"`, `{"mode":"tunnel","allow":["10.0.0.0/99"]}`, `{"mode":"tunnel","allow":["0.0.0.0/0"]}`, `{"mode":"public"}`, `{"mode":"Public","panelHost":"a.example"}`, `"x"`} {
		put(accessKey, v)
		if p.s.Mode() != modeLocal || p.s.Allowed(netip.MustParseAddr("10.0.0.1")) || !p.s.Allowed(netip.MustParseAddr("127.0.0.1")) || !strings.Contains(p.problem(), "could not be read") {
			t.Errorf("%s: mode %s, %q", v, p.s.Mode(), p.problem())
		}
		// What the row said is not known, so only somebody who may change everything replaces it.
		p.user = &core.Principal{UserID: "user_2", Caps: []core.Cap{core.CapNetwork}}
		p.refused(403, "forbidden", "", "PUT", "/access", accessSettings{Mode: modeLocal})
		p.user = owner
	}
	p.ok("PUT", "/access", accessSettings{Mode: modeTunnel, Allow: []string{"192.168.1.0/24"}}, nil)
	if p.s.Mode() != modeTunnel || p.problem() != "" {
		t.Errorf("after repairing: %s, %q", p.s.Mode(), p.problem())
	}

	// The devices and the server's key are stored elsewhere, so the tunnel can be prepared again without them.
	var before, after tunnelView
	p.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8", "network": "10.70.5.0/24"}, &before)
	p.ok("POST", "/tunnel/peers", obj{"name": "phone", "os": "ios"}, nil)
	for _, v := range []string{`{"network":""}`, `{"endpoint":"8.8.8.8","port":51820,"network":"10.70.5.0/24","publicKey":"x\nPostUp = reboot"}`, `{"endpoint":"a b","port":51820,"network":"10.70.5.0/24","publicKey":"` + before.PublicKey + `"}`, `[`} {
		put(tunnelKey, v)
		p.ok("GET", "/tunnel", nil, &after)
		if after.Enabled || after.Network != "10.70.5.0/24" || !strings.Contains(after.Status.Message.EN, "could not be read") || p.s.Mode() != modeTunnel || p.s.Allowed(netip.MustParseAddr("10.70.5.2")) {
			t.Errorf("%s: %+v", v, after)
		}
	}
	p.refused(409, "network_has_devices", "", "POST", "/tunnel", obj{"endpoint": "8.8.8.8", "network": "10.71.0.0/24"})
	p.s.interfaces = ifs("127.0.0.1/8", "10.70.5.1/24") // it still runs, on the usual port
	p.taken[51820] = true
	p.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8", "port": 51820}, &after)
	if after.PublicKey != before.PublicKey || after.Network != before.Network || after.Port != 51820 || len(after.Peers) != 1 || !p.s.Allowed(netip.MustParseAddr("10.70.5.2")) {
		t.Errorf("prepared again: %+v", after)
	}
	p.ok("GET", "/tunnel/server-config", nil, nil)

	// A database that does not answer at all is another matter.
	_ = p.s.o.Store.Close()
	if _, err := New(p.s.o); err == nil {
		t.Error("started without a database")
	}
}

func TestAnotherProgramHasTheAddress(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	p.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8", "network": "10.77.0.0/24"}, nil)
	p.ok("PUT", "/access", accessSettings{Mode: modeTunnel}, nil)

	// Real errors of this system: an address that is not there, and one that somebody else has.
	_, missing := net.Listen("tcp", "192.0.2.1:0")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, busy := net.Listen("tcp", l.Addr().String())
	if missing == nil || busy == nil {
		t.Fatalf("%v, %v", missing, busy)
	}
	message := func() string {
		var v tunnelView
		p.ok("GET", "/tunnel", nil, &v)
		return v.Status.Message.EN
	}
	for _, c := range []struct {
		addr string
		err  error
		warn bool
	}{
		{"10.77.0.1:7878", missing, false}, {"10.77.0.1:7878", errors.New("something else"), false}, {"10.77.0.1:7878", busy, true},
		{"10.77.0.1:7878", nil, false}, {"10.99.0.1:7878", busy, false}, // not an address of the panel any more
	} {
		p.s.Listened(c.addr, c.err)
		if strings.Contains(p.problem(), "Do not sign in") != c.warn || strings.Contains(message(), "Do not sign in") != c.warn {
			t.Errorf("%s %v: %q, %q", c.addr, c.err, p.problem(), message())
		}
	}
}

func TestProgramInFrontOfThePanel(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("X-Forwarded-For", "203.0.113.7")
	local, far := netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("10.77.0.2")
	if p.s.accessProblem(r, local).IsZero() || !p.s.accessProblem(r, far).IsZero() || p.problem() != "" {
		t.Error("only a request that another program passed on is worth a warning")
	}
}

func TestUDPTaken(t *testing.T) {
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := c.LocalAddr().String()
	if !udpTaken(addr) {
		t.Errorf("%s is in use", addr)
	}
	_ = c.Close()
	if udpTaken(addr) {
		t.Errorf("%s is free again", addr)
	}
	if udpTaken("192.0.2.1:0") {
		t.Error("an address that is not there is not a port in use")
	}
	if tool := wgTool(); os.Geteuid() > 0 && tool != "" {
		t.Errorf("without rights nothing may be asked: %s", tool)
	}
}
