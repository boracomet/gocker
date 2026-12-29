package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestLogin(t *testing.T) {
	f := newFake(t)
	home(t)
	gocker(t, "apps").want(t, 1, "You are not signed in", "gocker login")
	gocker(t, "logout").want(t, 0, "You were not signed in.")

	runWith(t, stdin(testToken+"\r\nrest"), "login", f.URL+"/#/apps").want(t, 0, "Signed in to "+f.URL+" as Bora (Owner).")
	path, err := loginFile()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		file, err1 := os.Stat(path)
		dir, err2 := os.Stat(filepath.Dir(path))
		if err1 != nil || err2 != nil || file.Mode().Perm() != 0o600 || dir.Mode().Perm() != 0o700 {
			t.Errorf("others can read the key: %v %v", file.Mode(), dir.Mode())
		}
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*")); len(left) != 1 {
		t.Errorf("files were left behind: %v", left)
	}
	gocker(t, "apps").want(t, 0, "Blog")

	// A key that does not work changes nothing.
	wrong := strings.Replace(testToken, "gkr_a", "gkr_b", 1)
	r := runWith(t, typing(wrong), "login", f.URL)
	r.want(t, 1, "does not know this key", "Settings → Devices and keys")
	if strings.Contains(r.out+r.err, wrong) {
		t.Error("a wrong key was printed")
	}
	if r := runWith(t, stdin("hunter2\n"), "login", f.URL); r.code != 1 || strings.Contains(r.err, "hunter2") {
		t.Errorf("%+v", r)
	}
	runWith(t, stdin(""), "login", f.URL).want(t, 1, "Nothing was entered.")
	gocker(t, "apps").want(t, 0, "Blog")

	gocker(t, "logout").want(t, 0, "Signed out.")
	if _, err := os.Stat(path); err == nil {
		t.Error("the key is still there")
	}
	gocker(t, "apps").want(t, 1, "You are not signed in")
}

func writeLocalEndpoint(t *testing.T, path string, endpoint LocalEndpoint) {
	t.Helper()
	b, err := json.Marshal(struct {
		Local LocalEndpoint `json:"local"`
	}{endpoint})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoginOnThisMachine(t *testing.T) {
	f := newFakePanel(t, true)
	remote := newFake(t)
	home(t)
	path := filepath.Join(t.TempDir(), "running.json")
	pin := sha256.Sum256(f.Certificate().Raw)
	endpoint := LocalEndpoint{Addr: f.Listener.Addr().String(), Pin: hex.EncodeToString(pin[:]), BrowserURL: remote.URL}
	local := func(s *session) {
		s.LocalToken = func(context.Context) (string, string, error) { return path, testToken, nil }
	}
	none := func(s *session) {
		s.LocalToken = func(context.Context) (string, string, error) { return "", "", errors.New("open /secret/path: denied") }
	}

	wrong := endpoint
	wrong.Pin = strings.Repeat("0", 64)
	writeLocalEndpoint(t, path, wrong)
	runWith(t, local, "login").want(t, 1, "Could not verify the panel")
	if len(f.requests()) != 0 {
		t.Fatal("initial login sent HTTP before verifying the listener")
	}

	writeLocalEndpoint(t, path, endpoint)
	runWith(t, local, "login").want(t, 0, "Signed in to "+remote.URL)
	gocker(t, "apps").want(t, 0, "Blog")
	f.CloseClientConnections()

	writeLocalEndpoint(t, path, wrong)
	gocker(t, "apps").want(t, 1, "Could not verify the panel")
	if len(f.requests()) != 2 || len(remote.requests()) != 0 {
		t.Fatal("saved login sent HTTP before verifying the new connection")
	}
	plain := endpoint
	plain.Addr = remote.Listener.Addr().String()
	writeLocalEndpoint(t, path, plain)
	gocker(t, "apps").want(t, 1, "Could not verify the panel")
	if len(remote.requests()) != 0 {
		t.Fatal("saved local login fell back to plain HTTP")
	}
	writeLocalEndpoint(t, path, endpoint)
	gocker(t, "apps").want(t, 0, "Blog")

	r := runWith(t, none, "login")
	r.want(t, 1, "gocker login <address>")
	if strings.Contains(r.err, "/secret/path") {
		t.Error("an internal error was shown")
	}
	// With a keyboard the address is asked for instead.
	runWith(t, func(s *session) {
		none(s)
		typing(testToken)(s)
		s.Stdin = strings.NewReader(remote.URL + "\n")
	}, "login").want(t, 0, "Address of the panel:", "Signed in to "+remote.URL)
}

func TestLegacyHTTPLoginRequiresSignIn(t *testing.T) {
	f := newFake(t)
	home(t)
	if err := save(saved{Address: f.URL, Token: testToken}); err != nil {
		t.Fatal(err)
	}
	gocker(t, "apps").want(t, 1, "saved HTTP sign-in needs to be renewed")
	if len(f.requests()) != 0 {
		t.Fatal("used an old HTTP sign-in")
	}
	runWith(t, stdin(testToken), "login", f.URL).want(t, 0)
	gocker(t, "apps").want(t, 0, "Blog")
}

// When there is a panel here and we know what is in the way, that is what people read.
func TestLoginSaysWhyNot(t *testing.T) {
	home(t)
	because := core.Conflict("system_service", core.T("Run it with 100% sudo.", "%s sudo ile çalıştırın."))
	for _, keyboard := range []bool{true, false} {
		runWith(t, func(s *session) {
			s.keyboard = keyboard
			s.readHidden = func() (string, error) { t.Error("asked for a key"); return "", nil }
			s.LocalToken = func(context.Context) (string, string, error) { return "", "", fmt.Errorf("x: %w", because) }
		}, "login").want(t, 1, "Run it with 100% sudo.\nFor a panel on another machine: gocker login <address>")
	}
}

func TestLoginWithSudo(t *testing.T) {
	f := newFake(t)
	home(t)
	r := runWith(t, func(s *session) { s.sudo = true; stdin(testToken)(s) }, "login", f.URL)
	r.want(t, 0, "Try: sudo gocker status")
	if runtime.GOOS == "windows" {
		return
	}
	// HOME can still be the folder of the person who typed sudo. A file of root there would lock them out.
	mine, err1 := configDir(false)
	roots, err2 := configDir(true)
	if err1 != nil || err2 != nil || strings.HasPrefix(roots, os.Getenv("HOME")) || !strings.HasPrefix(mine, os.Getenv("HOME")) || !filepath.IsAbs(roots) {
		t.Errorf("%s, %v; root: %s, %v", mine, err1, roots, err2)
	}
}

func TestInterruptedLogin(t *testing.T) {
	f := newFake(t)
	home(t)
	ctx, cancel := context.WithCancel(t.Context())
	never := make(chan struct{})
	defer close(never)
	runCtx(t, ctx, func(s *session) {
		s.keyboard = true
		s.readHidden = func() (string, error) { cancel(); <-never; return "", nil }
	}, "login", f.URL).want(t, 1, "Stopped.")
}

func TestEnvironmentWins(t *testing.T) {
	f, other := newFake(t), newFake(t)
	home(t)
	runWith(t, stdin(testToken), "login", f.URL).want(t, 0)
	t.Setenv("GOCKER_URL", other.URL)
	gocker(t, "apps").want(t, 1, "no key for that panel")
	if len(other.requests()) != 0 {
		t.Error("the stored key was sent to another panel")
	}
	t.Setenv("GOCKER_TOKEN", testToken)
	gocker(t, "apps").want(t, 0, "Blog")
	if len(other.requests()) != 1 {
		t.Error("GOCKER_URL was not used")
	}
	gocker(t, "logout").want(t, 0, "is used instead of the saved sign-in")
	t.Setenv("GOCKER_URL", "")
	gocker(t, "apps").want(t, 1, "Set GOCKER_URL too")
	t.Setenv("GOCKER_TOKEN", "hunter2")
	t.Setenv("GOCKER_URL", f.URL)
	if r := gocker(t, "apps"); r.code != 1 || strings.Contains(r.err, "hunter2") {
		t.Errorf("%+v", r)
	}
}

// A key without its address must not go to whichever panel is stored.
func TestKeyOfAnotherPanel(t *testing.T) {
	f := newFake(t)
	home(t)
	runWith(t, stdin(testToken), "login", f.URL).want(t, 0)
	before := len(f.requests())
	t.Setenv("GOCKER_TOKEN", strings.Replace(testToken, "gkr_a", "gkr_b", 1))
	gocker(t, "apps").want(t, 1, "Set GOCKER_URL too")
	if len(f.requests()) != before {
		t.Error("the key was sent to the stored panel")
	}
	t.Setenv("GOCKER_TOKEN", testToken)
	gocker(t, "apps").want(t, 0, "Blog")
}

// Nobody else may answer for localhost: not the DNS server of a network, not a program on ::1.
func TestLocalNamesAreThisMachine(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	for _, name := range []string{"localhost", "gocker.localhost", "GOCKER.localhost"} {
		t.Setenv("GOCKER_URL", strings.Replace(f.URL, "127.0.0.1", name, 1))
		gocker(t, "apps").want(t, 0, "Blog") // any other lookup or address fails the test
	}
}

// fakeConn is a real connection that says it goes somewhere else.
type fakeConn struct {
	net.Conn
	from, to string
}

func (c fakeConn) LocalAddr() net.Addr {
	return net.TCPAddrFromAddrPort(netip.MustParseAddrPort(c.from))
}
func (c fakeConn) RemoteAddr() net.Addr {
	return net.TCPAddrFromAddrPort(netip.MustParseAddrPort(c.to))
}

// With the tunnel off, a private address is asked for at the router of whatever network the person is in.
func TestNoKeyIntoAnotherNetwork(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	net4 := func(tunnel bool, nets ...string) (l link) {
		l.tunnel = tunnel
		for _, n := range nets {
			l.nets = append(l.nets, netip.MustParsePrefix(n))
		}
		return l
	}
	wifi, gockerTunnel, tailscale := net4(false, "192.168.50.7/24", "fd00:1::7/64"), net4(true, "10.77.0.2/32"), net4(true, "100.101.1.2/32")
	for _, c := range []struct {
		name, from, to string
		links          []link
		want           bool
	}{
		{"own network", "192.168.50.7", "192.168.50.20", []link{wifi}, true},
		{"own network, IPv6", "fd00:1::7", "fd00:1::20", []link{wifi}, true},
		{"this machine", "10.77.0.1", "10.77.0.1", nil, true},
		{"tunnel on", "10.77.0.2", "10.77.0.1", []link{wifi, gockerTunnel}, true},
		{"tunnel off", "192.168.50.7", "10.77.0.1", []link{wifi}, false},
		{"Tailscale on", "100.101.1.2", "100.90.0.1", []link{wifi, tailscale}, true},
		{"Tailscale off", "192.168.50.7", "100.90.0.1", []link{wifi}, false},
		{"Tailscale off, another tunnel on", "10.77.0.2", "100.90.0.1", []link{wifi, gockerTunnel}, false},
		{"behind the router", "192.168.50.7", "192.168.1.20", []link{wifi}, false},
		{"unknown way", "192.168.60.7", "192.168.50.20", []link{wifi}, false},
	} {
		t.Setenv("GOCKER_URL", "http://"+net.JoinHostPort(c.to, "7878"))
		before := len(f.requests())
		r := runWith(t, func(s *session) {
			s.links = func() ([]link, error) { return c.links, nil }
			s.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				if addr != net.JoinHostPort(c.to, "7878") {
					t.Errorf("%s: connected to %s", c.name, addr)
				}
				conn, err := new(net.Dialer).DialContext(ctx, network, f.Listener.Addr().String())
				return fakeConn{conn, net.JoinHostPort(c.from, "5000"), net.JoinHostPort(c.to, "7878")}, err
			}
		}, "apps")
		if sent := len(f.requests()) > before; sent != c.want || (r.code == 0) != c.want {
			t.Errorf("%s: key sent %v, want %v\n%s", c.name, sent, c.want, r.err)
		}
		if !c.want {
			r.want(t, 1, "no tunnel leads there", "turn it on", "ssh -o ExitOnForwardFailure=yes -L 7878:127.0.0.1:7878")
		}
	}
	if all, err := links(); err != nil || !slices.ContainsFunc(all, func(l link) bool { return len(l.nets) > 0 }) {
		t.Errorf("our own networks: %v, %v", all, err)
	}
}

func TestPlainHTTPOnlyToPrivateAddresses(t *testing.T) {
	home(t)
	addrs := map[string][]netip.Addr{
		"public.example": {netip.MustParseAddr("203.0.113.5")},
		"mixed.example":  {netip.MustParseAddr("10.0.0.5"), netip.MustParseAddr("203.0.113.5")},
	}
	for _, host := range []string{"203.0.113.5", "public.example", "mixed.example:7878", "[2001:db8::1]:7878", "169.254.169.254", "0.0.0.0:7878", "[::ffff:203.0.113.5]"} {
		typed := false
		names := func(s *session) {
			s.lookup = func(_ context.Context, h string) ([]netip.Addr, error) { return addrs[h], nil }
			s.keyboard = true
			s.readHidden = func() (string, error) { typed = true; return testToken, nil }
		}
		runWith(t, names, "login", "http://"+host).want(t, 1, "anybody on the way could read your key", "ssh -o ExitOnForwardFailure=yes -L 7878:127.0.0.1:7878")
		if typed {
			t.Errorf("%s: asked for the key before refusing", host)
		}
		t.Setenv("GOCKER_URL", "http://"+host)
		t.Setenv("GOCKER_TOKEN", testToken)
		runWith(t, names, "apps").want(t, 1, "anybody on the way could read your key")
	}
	for ip, want := range map[string]bool{"127.0.0.1": true, "::1": true, "10.1.2.3": true, "192.168.1.1": true, "fd00::1": true, "100.64.0.1": true, "100.127.255.255": true, "100.128.0.1": false, "8.8.8.8": false, "fe80::1": false, "::ffff:10.0.0.1": true} {
		if isPrivate(netip.MustParseAddr(ip)) != want {
			t.Errorf("%s: want %v", ip, want)
		}
	}
}

// A name that changes after the check must not lead the key to a public address.
func TestNameIsCheckedWhenConnecting(t *testing.T) {
	home(t)
	t.Setenv("GOCKER_URL", "http://panel.example:7878")
	t.Setenv("GOCKER_TOKEN", testToken)
	f := newFake(t)
	port := f.URL[strings.LastIndex(f.URL, ":")+1:]
	asked := 0
	change := func(s *session) {
		s.lookup = func(context.Context, string) ([]netip.Addr, error) {
			if asked++; asked == 1 {
				return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
			}
			return []netip.Addr{netip.MustParseAddr("203.0.113.5")}, nil
		}
	}
	s := newSession(Env{})
	change(s)
	if err := s.checkRoad(t.Context(), "http://panel.example"); err != nil {
		t.Fatal(err)
	}
	if c, err := s.dialPrivate(t.Context(), "tcp", "panel.example:"+port); err == nil {
		_ = c.Close()
		t.Error("connected to a public address")
	}
}

func TestParseAddress(t *testing.T) {
	for in, want := range map[string]string{
		"https://Panel.Example.com/": "https://panel.example.com", "panel.example.com": "https://panel.example.com", " http://127.0.0.1:7878/#/setup?token=x ": "http://127.0.0.1:7878",
		"localhost:7878": "http://localhost:7878", "127.0.0.1": "http://127.0.0.1:7878", "10.9.0.1:7878": "http://10.9.0.1:7878", "203.0.113.5:8443": "https://203.0.113.5:8443",
		"": "", "ftp://x": "", "https://": "", "https://user:hunter2@x": "", "a b": "", "https://x\x1b[2J": "", "file:///etc": "",
	} {
		got, err := parseAddress(in)
		if got != want || (err == nil) != (want != "") || err != nil && strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%q: %q, %v", in, got, err)
		}
	}
}

func TestPanelProblems(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer other.Close()
	f.handle("GET /apps", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL+"/api/v1/apps", 302) })
	gocker(t, "apps").want(t, 1, "sends visitors on to "+other.URL, "was not sent there")
	if reached {
		t.Error("followed a redirect to another host")
	}
	for body, says := range map[string]string{"<html>hello</html>": "not the way a Gocker panel does", `{"items":7}`: "not the way a Gocker panel does"} {
		f.json("GET /apps", body)
		gocker(t, "apps").want(t, 1, says)
	}
	f.answer("GET /apps", 502, "<html>bad gateway</html>")
	gocker(t, "apps").want(t, 1, "does not answer")
	f.answer("GET /apps", 403, `{"error":{"code":"address_not_allowed","message":{"en":"Not from \u001b[2Jyour address.","tr":"Olmaz."}}}`)
	gocker(t, "apps").want(t, 1, "Not from your address.")
	f.answer("GET /apps", 401, `{"error":{"code":"unauthorized","message":{"en":"Please sign in.","tr":"x"}}}`)
	gocker(t, "apps").want(t, 1, "key in GOCKER_TOKEN", "expired")
	f.answer("GET /apps", 500, `{"error":{"code":"x","message":{"en":"Your key is `+testToken+`","tr":"x"}}}`)
	gocker(t, "apps").want(t, 1, "Your key is ••••••")

	f.Close()
	gocker(t, "apps").want(t, 1, "does not answer", "ssh -o ExitOnForwardFailure=yes -L "+f.URL[strings.LastIndex(f.URL, ":")+1:]+":127.0.0.1:7878")
	t.Setenv("GOCKER_LANG", "tr_TR.UTF-8")
	gocker(t, "apps").want(t, 1, "yanıt vermiyor", "KULLANICINIZ@SUNUCUNUZ")

	secure := httptest.NewUnstartedServer(http.NotFoundHandler())
	secure.Config.ErrorLog = quietLog()
	secure.StartTLS()
	defer secure.Close()
	t.Setenv("GOCKER_LANG", "en")
	t.Setenv("GOCKER_URL", secure.URL)
	gocker(t, "apps").want(t, 1, "certificate", "cannot be trusted")
	t.Setenv("GOCKER_URL", strings.Replace(other.URL, "http://", "https://", 1))
	gocker(t, "apps").want(t, 1, "does not speak https")
}
