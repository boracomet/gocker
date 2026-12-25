package proxy

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestAppsNeverSeeTheCookiesOfThePanel(t *testing.T) {
	var got []string
	keep := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Header.Values("Cookie") })
	p := New(Options{HTTPAddr: ":80", HTTPSAddr: ":443", CertDir: t.TempDir(), PanelHost: func() string { return "panel.example.com" }, Panel: keep, HookHost: func() string { return "hooks.example.com" }, Hooks: keep})
	p.Apply([]core.Route{route("a", backend(t, keep.ServeHTTP), plain("a.example.com"))})
	for _, c := range []struct{ in, want []string }{
		{[]string{"gocker_session=T; __Host-gocker_session=U; a=b"}, []string{"a=b"}},
		{[]string{`z=1;  a="x y" ;gocker_session=T; b==c=; my_gocker_session=2`}, []string{`z=1;  a="x y" ; b==c=; my_gocker_session=2`}},
		{[]string{"a=1", "gocker_session=T", "b=2; gocker_known=K", "__Host-gocker_known=K ; c=3"}, []string{"a=1", "b=2", "c=3"}},
		{[]string{"gocker_session=T; "}, nil},
		{[]string{"gocker_session"}, nil},
		{[]string{"gocker_session_17878=T; a=1; gocker_known_17878=K"}, []string{"a=1"}},
		{[]string{"a=gocker_session=1; GOCKER_SESSION=2"}, []string{"a=gocker_session=1; GOCKER_SESSION=2"}},
	} {
		for host, want := range map[string][]string{"a.example.com": c.want, "panel.example.com": c.in, "hooks.example.com": c.in} {
			ask(p, "GET", "https://"+host+"/hooks/x", func(r *http.Request) { r.TLS, r.Header["Cookie"] = &tls.ConnectionState{}, c.in })
			if !slices.Equal(got, want) {
				t.Errorf("%s: %q became %q, want %q", host, c.in, got, want)
			}
		}
	}
}

func TestOnlyAPortMayFollowTheHost(t *testing.T) {
	for host, want := range map[string]bool{
		"": true, "a.example.com": true, "a.example.com:": true, "a.example.com:443": true, "[::1]": true, "[2001:db8::1]:80": true, "127.0.0.1:1": true,
		`a.example.com:443"><b>`: false, "a.example.com:evil.com": false, "a.example.com:0": false, "a.example.com:65536": false, "a.example.com:+80": false,
		"a.example.com:80:80": false, "2001:db8::1": false, "[a.example.com]": false, "[127.0.0.1]": false, "[::1": false, "[::1]x": false, "a.example.com]": false,
	} {
		if goodHost(host) != want {
			t.Errorf("%q: %v", host, !want)
		}
	}
	p := New(Options{HTTPAddr: ":80"})
	p.Apply([]core.Route{route("a", backend(t, says("app")), plain("a.example.com"))})
	if w := ask(p, "GET", "/", func(r *http.Request) { r.Host = `a.example.com:443"><b>` }); w.Code != 400 {
		t.Errorf("status %d", w.Code)
	}
}

func TestLocalNamesStayLocalBehindAnotherServer(t *testing.T) {
	p := New(Options{HTTPAddr: ":80"})
	p.Apply([]core.Route{route("a", backend(t, says("app")), plain("a.localhost"))})
	from := func(header string) int {
		return ask(p, "GET", "http://a.localhost/", func(r *http.Request) {
			r.RemoteAddr = "127.0.0.1:5000"
			if header != "" {
				r.Header.Set(header, "198.51.100.7")
			}
		}).Code
	}
	if from("") != 200 || from("X-Client-Name") != 200 {
		t.Error("the names do not work on this machine")
	}
	for _, h := range []string{"X-Forwarded-For", "X-Forwarded-Proto", "Forwarded", "X-Real-Ip", "Via"} {
		if code := from(h); code != 404 {
			t.Errorf("%s: a stranger got %d", h, code)
		}
	}
	p.o.Front = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")} // a server that adds no header at all
	if code := from(""); code != 404 {
		t.Errorf("behind a named server: %d", code)
	}
}

func TestAServerInFrontIsBelievedOnlyWhenNamed(t *testing.T) {
	var got http.Header
	p := New(Options{HTTPAddr: ":80", HTTPSAddr: ":443", CertDir: t.TempDir(), PanelHost: func() string { return "panel.example.com" }, Panel: says("the panel")})
	p.Apply([]core.Route{route("a", backend(t, func(w http.ResponseWriter, r *http.Request) { got = r.Header; _, _ = io.WriteString(w, "app") }), secure("a.example.com"))})
	p.https.up.Store(true)
	certify(t, p, "a.example.com", "panel.example.com")
	visit := func(host, xff, proto string) int {
		return ask(p, "GET", "http://"+host+"/", func(r *http.Request) {
			r.RemoteAddr = "10.0.0.2:5000"
			r.Header["X-Forwarded-For"], r.Header["X-Forwarded-Proto"] = strings.Split(xff, "|"), []string{proto}
			r.Header.Set("Cf-Connecting-Ip", "127.0.0.1")
		}).Code
	}
	if code := visit("a.example.com", "198.51.100.7", "https"); code != 308 {
		t.Errorf("a stranger claims to use https: %d", code)
	}
	p.o.Front = []netip.Prefix{netip.MustParsePrefix("10.0.0.2/32")}
	if code := visit("a.example.com", "127.0.0.1, 192.0.2.1|198.51.100.7", "https"); code != 200 {
		t.Fatalf("a visitor who already uses https: %d", code)
	}
	if got.Get("X-Forwarded-For") != "198.51.100.7" || got.Get("X-Real-Ip") != "198.51.100.7" || got.Get("X-Forwarded-Proto") != "https" || got.Get("Cf-Connecting-Ip") != "" {
		t.Errorf("the app saw %v", got)
	}
	if code := visit("a.example.com", "198.51.100.7", "http"); code != 308 {
		t.Errorf("a visitor over http: %d", code)
	}
	if code := visit("panel.example.com", "198.51.100.7", "https"); code != 503 { // it judges by the connection
		t.Errorf("the panel through another server: %d", code)
	}
}
