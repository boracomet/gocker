package tunnel

import (
	"bytes"
	"crypto/ecdh"
	"encoding/base64"
	"fmt"
	"image/png"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/store/storetest"
)

type tunnelView struct {
	Enabled                                     bool
	ServerAddress, Network, Endpoint, PublicKey string
	Port                                        int
	Status                                      tunnelStatus
	Peers                                       []peer
	Steps                                       []Step
}

func decodeKey(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) != 32 {
		t.Fatalf("%q is not a WireGuard key: %v", s, err)
	}
	return b
}

func publicOf(t *testing.T, private string) string {
	t.Helper()
	k, err := ecdh.X25519().NewPrivateKey(decodeKey(t, private))
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(k.PublicKey().Bytes())
}

// field reads one "Name = value" line of a config.
func field(t *testing.T, config, name string) string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^`+name+` = (.*)$`).FindAllStringSubmatch(config, -1)
	if len(m) != 1 {
		t.Fatalf("%s appears %d times in\n%s", name, len(m), config)
	}
	return m[0][1]
}

func TestKeys(t *testing.T) {
	seen := map[string]bool{}
	for range 50 {
		private, public, err := newKey()
		if err != nil {
			t.Fatal(err)
		}
		b := decodeKey(t, private)
		if b[0]&7 != 0 || b[31]&128 != 0 || b[31]&64 == 0 {
			t.Fatalf("not clamped: %x", b)
		}
		if public != publicOf(t, private) || seen[private] {
			t.Fatal("the pair does not fit or repeats")
		}
		seen[private] = true
	}
}

func TestSetup(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	var v tunnelView
	p.s.interfaces = ifs("127.0.0.1/8", "8.8.8.8/24")
	if body := p.ok("GET", "/tunnel", nil, &v); v.Enabled || v.Endpoint != "8.8.8.8" || v.Port != 51820 || !strings.HasPrefix(v.Network, "10.") || v.PublicKey != "" || v.Status.Running || len(v.Steps) != 1 || strings.Contains(string(body), "null") {
		t.Fatalf("before setup: %s", body)
	}
	p.refused(409, "tunnel_not_set_up", "", "GET", "/tunnel/server-config", nil)
	p.refused(409, "tunnel_not_set_up", "", "POST", "/tunnel/peers", obj{"name": "phone", "os": "ios"})

	p.s.interfaces = ifs("127.0.0.1/8", "192.168.1.10/24", "10.77.0.9/16", "10.78.0.1/24")
	for _, c := range []struct {
		code, field string
		in          obj
	}{
		{"bad_endpoint", "endpoint", obj{"endpoint": ""}},
		{"bad_endpoint", "endpoint", obj{"endpoint": "8.8.8.8:51820"}},
		{"bad_endpoint", "endpoint", obj{"endpoint": "a.example\nPostUp = rm -rf /"}},
		{"bad_endpoint", "endpoint", obj{"endpoint": "a.example;reboot"}},
		{"bad_endpoint", "endpoint", obj{"endpoint": "$(reboot).example.com"}},
		{"bad_endpoint", "endpoint", obj{"endpoint": "örnek.com"}},
		{"bad_endpoint", "endpoint", obj{"endpoint": "127.0.0.1"}},
		{"bad_endpoint", "endpoint", obj{"endpoint": "fe80::1%x"}},
		{"bad_endpoint", "endpoint", obj{"endpoint": "1.2.3"}},
		{"bad_endpoint", "endpoint", obj{"endpoint": "10.90.0.4", "network": "10.90.0.0/24"}},
		{"bad_port", "port", obj{"endpoint": "8.8.8.8", "port": 65536}},
		{"bad_port", "port", obj{"endpoint": "8.8.8.8", "port": -1}},
		{"bad_network", "network", obj{"endpoint": "8.8.8.8", "network": "8.8.0.0/24"}},
		{"bad_network", "network", obj{"endpoint": "8.8.8.8", "network": "100.64.0.0/24"}},
		{"bad_network", "network", obj{"endpoint": "8.8.8.8", "network": "172.0.0.0/16"}},
		{"bad_network", "network", obj{"endpoint": "8.8.8.8", "network": "10.0.0.0/8"}},
		{"bad_network", "network", obj{"endpoint": "8.8.8.8", "network": "10.0.0.0/30"}},
		{"bad_network", "network", obj{"endpoint": "8.8.8.8", "network": "fd00::/64"}},
		{"network_in_use", "network", obj{"endpoint": "8.8.8.8", "network": "192.168.0.0/16"}},
		{"network_in_use", "network", obj{"endpoint": "8.8.8.8", "network": "10.77.3.0/24"}},
	} {
		p.refused(400, c.code, c.field, "POST", "/tunnel", c.in)
	}
	if p.audit() != "" {
		t.Fatal("a refused setup must change nothing")
	}

	// Nobody chose a network, and the usual one is taken here: Gocker finds a free one.
	<-changedOrFail(t, p, func() { p.ok("POST", "/tunnel", obj{"endpoint": " VPN.example.com. ", "port": 0}, &v) })
	if !v.Enabled || v.Network != "10.79.0.0/24" || v.ServerAddress != "10.79.0.1" || v.Endpoint != "vpn.example.com" || v.Port != 51820 {
		t.Fatalf("after setup: %+v", v)
	}
	decodeKey(t, v.PublicKey)
	key := v.PublicKey

	// The tunnel's own interface is not a conflict, and a new address or port keeps the key.
	p.s.interfaces = ifs("127.0.0.1/8", "10.79.0.1/24")
	p.ok("POST", "/tunnel", obj{"endpoint": "2001:4860::8", "port": 4500, "network": "10.79.0.0/16"}, &v)
	if v.PublicKey != key || v.Network != "10.79.0.0/16" || !v.Status.Running || !v.Status.Installed || v.Port != 4500 {
		t.Fatalf("after a change: %+v", v)
	}
	p.taken[4500] = true // the tunnel has the new port now
	p.ok("POST", "/tunnel/peers", obj{"name": "phone", "os": "ios"}, nil)
	p.refused(409, "network_has_devices", "", "POST", "/tunnel", obj{"endpoint": "8.8.8.8", "network": "10.91.0.0/24"})
	p.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8"}, &v)
	if v.Port != 4500 || v.Network != "10.79.0.0/16" || len(v.Peers) != 1 || v.Peers[0].LastHandshake != 0 {
		t.Fatalf("what was not sent must stay: %+v", v)
	}

	// The status follows the interface and says what is still missing.
	if v.Status.Message.EN == "" || !strings.Contains(v.Status.Message.EN, "only this machine") {
		t.Errorf("tunnel up, panel still local: %q", v.Status.Message.EN)
	}
	p.ok("PUT", "/access", obj{"mode": "tunnel", "allow": []string{}, "hosts": []string{}, "panelHost": ""}, nil)
	p.ok("GET", "/tunnel", nil, &v)
	if !strings.Contains(v.Status.Message.EN, "sudo wg show") || len(v.Steps) != 0 {
		t.Errorf("everything done: %q, %d steps left", v.Status.Message.EN, len(v.Steps))
	}
	if !p.s.Allowed(netip.MustParseAddr("10.79.0.2")) || p.s.Allowed(netip.MustParseAddr("10.80.0.2")) {
		t.Error("the running policy does not know the tunnel")
	}
}

func TestDevice(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	var v tunnelView
	p.ok("POST", "/tunnel", obj{"endpoint": "2001:4860::8"}, &v)
	var a peerAnswer
	p.ok("POST", "/tunnel/peers", obj{"name": "ayse-phone", "os": "android"}, &a)

	private, psk := field(t, a.Config, "PrivateKey"), field(t, a.Config, "PresharedKey")
	decodeKey(t, private)
	decodeKey(t, psk)
	want := fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = 10.77.0.2/32\n\n[Peer]\nPublicKey = %s\nPresharedKey = %s\nEndpoint = [2001:4860::8]:51820\nAllowedIPs = 10.77.0.1/32, 10.77.0.224/27\nPersistentKeepalive = 25\n", private, v.PublicKey, psk)
	if a.Config != want {
		t.Errorf("device config:\n%s", a.Config)
	}
	if a.Item.Address != "10.77.0.2" || a.Item.Name != "ayse-phone" || !regexp.MustCompile(`^gocker-[a-z0-9]{4}\.conf$`).MatchString(a.FileName) {
		t.Errorf("answer: %+v", a.Item)
	}
	img, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(a.QR, "data:image/png;base64,"))
	if err != nil {
		t.Fatal(err)
	}
	if i, err := png.Decode(bytes.NewReader(img)); err != nil || i.Bounds().Dx() < 200 {
		t.Errorf("QR code: %v", err)
	}

	var c struct {
		Config, Path string
		Steps        []Step
	}
	p.ok("GET", "/tunnel/server-config?os=linux", nil, &c)
	serverKey := field(t, c.Config, `PrivateKey`)
	addresses := "10.77.0.1/24"
	for n := 225; n < 255; n++ {
		addresses += fmt.Sprintf(", 10.77.0.%d/32", n)
	}
	want = fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = %s\nListenPort = 51820\n\n# ayse-phone\n[Peer]\nPublicKey = %s\nPresharedKey = %s\nAllowedIPs = 10.77.0.2/32\n", serverKey, addresses, publicOf(t, private), psk)
	if _, rest, _ := strings.Cut(c.Config, "\n"); rest != want || publicOf(t, serverKey) != v.PublicKey || c.Path != "/etc/wireguard/gocker.conf" {
		t.Errorf("server config at %s:\n%s", c.Path, c.Config)
	}
	for line := range strings.Lines(c.Config) {
		if len(line) > 1000 { // a terminal takes no longer one when somebody pastes it
			t.Errorf("a line of %d characters", len(line))
		}
	}

	// The device's key is stored nowhere; the others only sealed. Nothing else ever shows them.
	disk := p.onDisk()
	list := p.ok("GET", "/tunnel", nil, nil)
	for name, secret := range map[string]string{"device key": private, "preshared key": psk, "server key": serverKey} {
		if bytes.Contains(disk, []byte(secret)) {
			t.Errorf("the %s is readable in the data folder", name)
		}
		if bytes.Contains(list, []byte(secret)) || strings.Contains(p.audit(), secret) || strings.Contains(fmt.Sprint(a.Steps, c.Steps), secret) {
			t.Errorf("the %s is shown where it does not belong", name)
		}
	}
	if !storetest.Postgres() && !bytes.Contains(disk, []byte(publicOf(t, private))) {
		t.Error("the check above looked at the wrong files")
	}

	for _, bad := range []string{"", "a b", "-x", "ayşe", "a\nb", "a]", strings.Repeat("a", 33), "../x", "a;b"} {
		p.refused(400, "bad_name", "name", "POST", "/tunnel/peers", obj{"name": bad, "os": "ios"})
	}
	p.refused(400, "bad_os", "os", "POST", "/tunnel/peers", obj{"name": "x", "os": "beos"})
	p.refused(400, "name_taken", "name", "POST", "/tunnel/peers", obj{"name": "AYSE-phone", "os": "ios"})

	// A removed device is gone from the server's settings, and a second time it is not found.
	var d struct{ Steps []Step }
	p.ok("DELETE", "/tunnel/peers/"+a.Item.ID, nil, &d)
	p.refused(404, "not_found", "", "DELETE", "/tunnel/peers/"+a.Item.ID, nil)
	p.ok("GET", "/tunnel/server-config?os=linux", nil, &c)
	if len(d.Steps) != 1 || !strings.Contains(d.Steps[0].Body.EN, "can still connect") || strings.Contains(c.Config, "[Peer]") {
		t.Errorf("after removing: %+v\n%s", d.Steps, c.Config)
	}
	if log := p.audit(); strings.Count(log, "tunnel.server_config") != 2 || !strings.Contains(log, "tunnel.peer.create") || !strings.Contains(log, "tunnel.peer.delete") {
		t.Errorf("audit:\n%s", log)
	}

	// A changed database must not add lines to a file that root reads.
	p.ok("POST", "/tunnel/peers", obj{"name": "laptop", "os": "macos"}, nil)
	if _, err := p.s.o.Store.DB.Exec(`UPDATE tunnel_peers SET name = ?`, "x\nPostUp = reboot"); err != nil {
		t.Fatal(err)
	}
	if code, body := p.call("GET", "/tunnel/server-config?os=linux", nil); code != 500 || bytes.Contains(body, []byte("PostUp")) {
		t.Errorf("a damaged device: %d %s", code, body)
	}
}

func TestAddressesAreUnique(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	p.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8", "network": "192.168.77.0/29"}, nil)
	var mu sync.Mutex
	got := map[string]string{}
	var full int
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			code, body := p.call("POST", "/tunnel/peers", obj{"name": fmt.Sprintf("d%d", i), "os": "linux"})
			mu.Lock()
			defer mu.Unlock()
			if code == 409 && bytes.Contains(body, []byte("no_free_address")) {
				full++
			} else if code != 200 {
				t.Errorf("%d %s", code, body)
			}
		})
	}
	wg.Wait()
	var v tunnelView
	p.ok("GET", "/tunnel", nil, &v)
	for _, d := range v.Peers {
		if ip := netip.MustParseAddr(d.Address); got[d.Address] != "" || !netip.MustParsePrefix("192.168.77.0/29").Contains(ip) || d.Address == "192.168.77.0" || d.Address == "192.168.77.1" || d.Address == "192.168.77.7" {
			t.Errorf("address %s of %s", d.Address, d.Name)
		}
		got[d.Address] = d.ID
	}
	if len(got) != 5 || full != 3 {
		t.Fatalf("%d devices, %d refused; a /29 has room for 5", len(got), full)
	}
	// There is no other one left, so a freed address is used again.
	p.ok("DELETE", "/tunnel/peers/"+got["192.168.77.4"], nil, nil)
	var a peerAnswer
	p.ok("POST", "/tunnel/peers", obj{"name": "new", "os": "linux"}, &a)
	if a.Item.Address != "192.168.77.4" {
		t.Errorf("got %s", a.Item.Address)
	}
	if !slices.IsSortedFunc(v.Peers, func(a, b peer) int { return int(a.CreatedAt - b.CreatedAt) }) {
		t.Error("devices are not in the order they were added")
	}
}
