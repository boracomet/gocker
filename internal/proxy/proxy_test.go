package proxy

import (
	"bufio"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lang"
)

func TestRouting(t *testing.T) {
	blog := backend(t, says("blog"))
	gone := backend(t, says(""))
	closed := httptest.NewServer(nil)
	dead := closed.Listener.Addr().String()
	closed.Close()
	p := New(Options{HTTPAddr: ":80"})
	p.Apply([]core.Route{
		route("Blog", blog, plain("Blog.Example.com."), plain("blog.localhost")),
		route("Thief", gone, plain("blog.example.com")), // the first app keeps the name
		route("Off", "", plain("off.example.com")),
		route("Dead", dead, plain("dead.example.com")),
	})
	for _, c := range []struct {
		host, from string
		status     int
		body       string
	}{
		{"blog.example.com", "", 200, "blog"},
		{"BLOG.example.COM:8080", "", 200, "blog"},
		{"blog.example.com.", "", 200, "blog"},
		{"blog.example.com.:80", "", 200, "blog"},
		{"off.example.com", "", 503, "Off is stopped"},
		{"dead.example.com", "", 502, "Dead is not answering"},
		{"other.example.com", "", 404, "nothing at this address"},
		{"203.0.113.1", "", 404, "nothing at this address"},
		{"[2001:db8::1]:80", "", 404, "nothing at this address"},
		{"", "", 404, "nothing at this address"},
		{"blog.localhost", "127.0.0.1:5000", 200, "blog"},
		{"blog.localhost:8080", "[::1]:5000", 200, "blog"},
		{"blog.localhost", "", 404, "nothing at this address"}, // a stranger who made the name up
	} {
		w := ask(p, "GET", "/", func(r *http.Request) {
			r.Host = c.host
			if c.from != "" {
				r.RemoteAddr = c.from
			}
		})
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.body) {
			t.Errorf("%q from %q: %d %q, want %d %q", c.host, c.from, w.Code, w.Body, c.status, c.body)
		}
		if strings.Contains(w.Body.String(), dead) {
			t.Errorf("%q: the page tells the app's address", c.host)
		}
	}
	for _, bad := range []func(*http.Request){
		func(r *http.Request) { r.URL.Path = "*" },
		func(r *http.Request) { r.URL.Path, r.URL.Opaque = "", "@evil.example" },
		func(r *http.Request) { r.Method, r.URL.Path = "CONNECT", "" },
	} {
		if w := ask(p, "GET", "http://blog.example.com/", bad); w.Code != 400 {
			t.Errorf("a request without a path: %d", w.Code)
		}
	}
	p.Apply(nil)
	if w := ask(p, "GET", "http://blog.example.com/", nil); w.Code != 404 {
		t.Errorf("a removed app still answers: %d", w.Code)
	}
}

// A visitor must not be able to choose the address an app sees.
func TestVisitorsCannotPretend(t *testing.T) {
	var got http.Header
	var host, uri string
	p := New(Options{HTTPAddr: ":80"})
	p.Apply([]core.Route{route("a", backend(t, func(_ http.ResponseWriter, r *http.Request) { got, host, uri = r.Header, r.Host, r.RequestURI }), plain("a.example.com"))})
	ask(p, "GET", "http://a.example.com:8080/x%2Fy?a=1;b=2&c", func(r *http.Request) {
		for _, k := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-Port", "X_Forwarded_For", "x_real_ip", "X-Real-Ip", "Forwarded", "Proxy",
			"X-Forwarded", "Forwarded-For", "Client-Ip", "X-Client-Ip", "X_Client_Ip", "True-Client-Ip", "Cf-Connecting-Ip", "X-Cluster-Client-Ip", "Fastly-Client-Ip"} {
			r.Header[k] = []string{"127.0.0.1"}
		}
		r.Header.Set("Connection", "X-Forwarded-For, X-Real-Ip")
		r.Header.Set("Cookie", "a=b")
	})
	want := http.Header{"X-Forwarded-For": {"203.0.113.9"}, "X-Real-Ip": {"203.0.113.9"}, "X-Forwarded-Host": {"a.example.com:8080"}, "X-Forwarded-Proto": {"http"}, "Cookie": {"a=b"}}
	for k, v := range want {
		if strings.Join(got[k], "|") != v[0] {
			t.Errorf("%s = %q, want %q", k, got[k], v[0])
		}
	}
	for k := range got {
		if n := strings.ToLower(strings.ReplaceAll(k, "_", "-")); want[k] == nil && (strings.Contains(n, "forwarded") || strings.HasSuffix(n, "-ip") || n == "proxy") {
			t.Errorf("%s: %q got through", k, got[k])
		}
	}
	if host != "a.example.com:8080" || uri != "/x%2Fy?a=1;b=2&c" {
		t.Errorf("the app saw %q %q", host, uri)
	}
	ask(p, "GET", "http://a.example.com/", func(r *http.Request) { r.TLS = &tls.ConnectionState{} })
	if got.Get("X-Forwarded-Proto") != "https" {
		t.Errorf("proto over TLS = %q", got.Get("X-Forwarded-Proto"))
	}
}

func TestPages(t *testing.T) {
	p := New(Options{HTTPAddr: ":80"})
	p.Apply([]core.Route{route(`<script>alert("x")</script>`, "", plain("a.example.com")), route(" ", "", plain("b.example.com"))})
	get := func(host, accept, lang string) *httptest.ResponseRecorder {
		return ask(p, "GET", "http://"+host+"/", func(r *http.Request) {
			r.Header.Set("Accept", accept)
			r.Header.Set("Accept-Language", lang)
		})
	}
	const browser = "text/html,application/xhtml+xml,*/*;q=0.8"
	w := get("a.example.com", browser, "tr-TR,tr;q=0.9,en;q=0.8")
	body := w.Body.String()
	if w.Code != 503 || !strings.Contains(body, `<html lang="tr">`) || !strings.Contains(body, "durdurulmuş") || !strings.Contains(body, "Tekrar dene") {
		t.Errorf("Turkish page: %d %s", w.Code, body)
	}
	if strings.Contains(body, "<script") || !strings.Contains(body, "&lt;script&gt;") {
		t.Error("the app's name is not escaped")
	}
	if strings.Contains(body, "http://") || strings.Contains(body, "https://") || strings.Contains(body, "src=") {
		t.Error("the page loads something from elsewhere")
	}
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Security-Policy") == "" {
		t.Errorf("headers: %v", w.Header())
	}
	if body := get("b.example.com", browser, "").Body.String(); !strings.Contains(body, "This app is stopped") {
		t.Errorf("an app without a name: %s", body)
	}
	for _, accept := range []string{"", "*/*", "application/json"} {
		w := get("a.example.com", accept, "tr")
		if b := w.Body.String(); !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") || strings.Contains(b, "<html") || strings.Count(b, "\n") != 1 {
			t.Errorf("Accept %q: %q", accept, b)
		}
	}
	for _, pg := range []page{pageUnknown(), pageStopped("x"), pageUnreachable("x"), pageNeedsTLS(), pageStarting(), pageBusy(), pageIncomplete()} {
		for _, s := range []core.Text{pg.title, pg.what, pg.todo} {
			if s.EN == "" || s.TR == "" || s.EN == s.TR || strings.Contains(s.EN+s.TR, "%!") {
				t.Errorf("text is not complete: %+v", s)
			}
		}
	}
}

func TestLanguage(t *testing.T) {
	for in, want := range map[string]string{
		"": "en", "tr": "tr", "TR-tr": "tr", "en-US,en;q=0.9,tr;q=0.8": "en", "tr;q=0.8,en;q=0.7": "tr", "de,tr;q=0.5": "de", "nl": "en",
		"tr;q=0": "en", "tr;q=x": "en", "tr;q=NaN": "en", "tr;q=9": "en", "en;q=0.2, tr; q=0.3": "tr", strings.Repeat("nl,", 50) + "tr": "en",
	} {
		if got := lang.Accept([]string{in}); got != want {
			t.Errorf("%.40q: %s, want %s", in, got, want)
		}
	}
}

func TestStreamsAreNotHeldBack(t *testing.T) {
	next, uploaded := make(chan struct{}), make(chan string)
	p := New(Options{HTTPAddr: "127.0.0.1:0"})
	p.Apply([]core.Route{route("a", backend(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/events" {
			w.Header().Set("Content-Type", "text/event-stream")
			for range 2 {
				_, _ = io.WriteString(w, "data: x\n\n")
				w.(http.Flusher).Flush()
				<-next
			}
			return
		}
		in := bufio.NewReader(r.Body)
		line, _ := in.ReadString('\n')
		uploaded <- line
		rest, _ := io.ReadAll(in)
		_, _ = w.Write(rest)
	}), plain("a.localhost"))})
	start(t, p)
	eventually(t, "the port", listening(&p.http))
	base := p.LocalURL("a")
	addr := p.http.bound.String()

	req, _ := http.NewRequest("GET", "http://"+addr+"/events", nil)
	req.Host = strings.TrimPrefix(base, "http://")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	in := bufio.NewReader(res.Body)
	for range 2 {
		if line, err := in.ReadString('\n'); line != "data: x\n" {
			t.Fatalf("event: %q %v", line, err)
		}
		_, _ = in.ReadString('\n')
		next <- struct{}{}
	}

	c, up := dial(t, addr, "POST /upload HTTP/1.1\nHost: a.localhost\nTransfer-Encoding: chunked\n\n")
	_, _ = io.WriteString(c, "6\r\nfirst\n\r\n")
	select {
	case line := <-uploaded:
		if line != "first\n" {
			t.Fatalf("upload: %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the first part of the upload was held back until the rest arrives")
	}
	_, _ = io.WriteString(c, "7\r\nsecond\n\r\n0\r\n\r\n")
	ures, err := http.ReadResponse(up, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ures.Body.Close()
	if b, _ := io.ReadAll(ures.Body); string(b) != "second\n" {
		t.Errorf("the rest of the upload: %q", b)
	}
}

func TestUpgradeWorksAndEndsWithTheProxy(t *testing.T) {
	p := New(Options{HTTPAddr: "127.0.0.1:0"})
	p.Apply([]core.Route{route("chat", backend(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "websocket" {
			w.WriteHeader(400)
			return
		}
		c, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		_ = rw.Flush()
		_, _ = io.Copy(c, rw)
	}), plain("chat.localhost"))})
	stop := start(t, p)
	eventually(t, "the port", listening(&p.http))
	c, in := dial(t, p.http.bound.String(), "GET / HTTP/1.1\nHost: chat.localhost\nConnection: Upgrade\nUpgrade: websocket\n\n")
	res, err := http.ReadResponse(in, nil)
	if err != nil || res.StatusCode != 101 {
		t.Fatalf("no upgrade: %v %v", res, err)
	}
	_, _ = io.WriteString(c, "hello\n")
	if line, err := in.ReadString('\n'); line != "hello\n" {
		t.Fatalf("echo: %q %v", line, err)
	}
	stop() // must not wait for the open socket
	if _, err := in.ReadByte(); err == nil {
		t.Error("the socket is still open after the proxy stopped")
	}
}

func TestSwitchLetsRunningRequestsFinish(t *testing.T) {
	arrived, release := make(chan struct{}), make(chan struct{})
	p := New(Options{HTTPAddr: ":80"})
	old := backend(t, func(w http.ResponseWriter, _ *http.Request) {
		close(arrived)
		<-release
		_, _ = io.WriteString(w, "old")
	})
	p.Apply([]core.Route{route("a", old, plain("a.example.com"))})
	slow := make(chan string)
	go func() { slow <- ask(p, "GET", "http://a.example.com/", nil).Body.String() }()
	<-arrived
	p.Apply([]core.Route{route("a", backend(t, says("new")), plain("a.example.com"))})
	if got := ask(p, "GET", "http://a.example.com/", nil).Body.String(); got != "new" {
		t.Errorf("after the switch: %q", got)
	}
	close(release)
	if got := <-slow; got != "old" {
		t.Errorf("the running request got %q", got)
	}
}

// Sending an order twice is worse than an error page.
func TestBodiesAreSentOnce(t *testing.T) {
	var tries atomic.Int32
	p := New(Options{HTTPAddr: ":80"})
	p.Apply([]core.Route{route("shop", backend(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		tries.Add(1)
		if c, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = c.Close()
		}
	}), plain("shop.example.com"))})
	w := ask(p, "POST", "http://shop.example.com/order", func(r *http.Request) {
		r.Body, r.ContentLength = io.NopCloser(strings.NewReader("one book")), 8
	})
	if w.Code != 502 || tries.Load() != 1 {
		t.Errorf("status %d after %d tries", w.Code, tries.Load())
	}
}

func TestRedirectToHTTPS(t *testing.T) {
	name := func() string { return "Panel.example.com" }
	p := New(Options{HTTPAddr: ":80", HTTPSAddr: ":443", CertDir: t.TempDir(), PanelHost: name, HookHost: name, Panel: says("panel"), Hooks: says("hook")})
	p.Apply([]core.Route{route("a", backend(t, says("app")), secure("a.example.com"), plain("plain.example.com"), secure("a.localhost"))})

	if w := ask(p, "GET", "http://a.example.com/", nil); w.Code != 200 {
		t.Errorf("without an open https port http must keep working: %d", w.Code)
	}
	if w := ask(p, "GET", "http://panel.example.com/", nil); w.Code != 503 || strings.Contains(w.Body.String(), "panel\n") {
		t.Errorf("the panel must not open without TLS: %d %s", w.Code, w.Body)
	}

	p.https.up.Store(true)
	if w := ask(p, "GET", "http://a.example.com/", nil); w.Code != 200 {
		t.Errorf("without a certificate visitors would only see an error of their browser: %d", w.Code)
	}
	if w := ask(p, "GET", "http://panel.example.com/", nil); w.Code != 503 || strings.Contains(w.Body.String(), "panel\n") {
		t.Errorf("the panel must not open without TLS: %d %s", w.Code, w.Body)
	}
	certify(t, p, "a.example.com", "panel.example.com")
	for _, c := range []struct {
		method, url string
		status      int
		location    string
	}{
		{"GET", "http://a.example.com/x%2Fy?q=1", 308, "https://a.example.com/x%2Fy?q=1"},
		{"POST", "http://A.example.com:80/", 308, "https://a.example.com/"},
		{"GET", "http://a.example.com//evil.example/", 308, "https://a.example.com//evil.example/"},
		{"GET", "http://panel.example.com/login", 308, "https://panel.example.com/login"},
		{"POST", "http://panel.example.com/hooks/git/1", 308, "https://panel.example.com/hooks/git/1"},
		{"GET", "http://plain.example.com/", 200, ""},
		{"GET", "http://unknown.example.com/", 404, ""},
		{"GET", "http://a.example.com/.well-known/acme-challenge/nope", 404, ""}, // answered here, never redirected
	} {
		w := ask(p, c.method, c.url, nil)
		if w.Code != c.status || w.Header().Get("Location") != c.location {
			t.Errorf("%s %s: %d %q", c.method, c.url, w.Code, w.Header().Get("Location"))
		}
		if c.status == 308 && w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: browsers would keep the redirect after https was turned off", c.url)
		}
	}
	if w := ask(p, "GET", "http://a.localhost/", func(r *http.Request) { r.RemoteAddr = "127.0.0.1:1" }); w.Code != 200 {
		t.Errorf("a local name has no certificate, so it must stay on http: %d", w.Code)
	}
	p.https.bound = &net.TCPAddr{Port: 8443} // a router passes 443 on to it; the authority comes through 443 as well
	if got := ask(p, "GET", "http://a.example.com/", nil).Header().Get("Location"); got != "https://a.example.com/" {
		t.Errorf("behind a router: %q", got)
	}
	p.o.HTTPSPort = "8443"
	if got := ask(p, "GET", "http://a.example.com/", nil).Header().Get("Location"); got != "https://a.example.com:8443/" {
		t.Errorf("another https port: %q", got)
	}
}

func TestPanelAndHooks(t *testing.T) {
	panelHost, hookHost := "panel.example.com", "panel.example.com"
	var from string
	p := New(Options{
		HTTPAddr: ":80", HTTPSAddr: ":443", CertDir: t.TempDir(),
		PanelHost: func() string { return panelHost }, HookHost: func() string { return hookHost },
		Panel: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			from = r.RemoteAddr
			if r.TLS == nil || r.Header.Get("X-Forwarded-For") != "1.2.3.4" { // untouched: the panel never trusts it
				t.Error("the panel must get the request as it came")
			}
			_, _ = io.WriteString(w, "panel")
		}),
		Hooks: says("hook"),
	})
	p.Apply([]core.Route{route("app", backend(t, says("app")), secure("app.example.com"), secure("panel.example.com"))})
	check := func(url, want string, status int) {
		t.Helper()
		w := ask(p, "POST", url, func(r *http.Request) {
			r.TLS = &tls.ConnectionState{}
			r.Header.Set("X-Forwarded-For", "1.2.3.4")
		})
		if w.Code != status || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d %q", url, w.Code, w.Body)
		}
	}
	check("https://panel.example.com/apps", "panel", 200) // the panel wins over an app with its name
	if from != "203.0.113.9:4711" {
		t.Errorf("the panel saw %q", from)
	}
	check("https://panel.example.com/hooks/git/1", "hook", 200)
	check("https://app.example.com/hooks/git/1", "app", 200)

	hookHost = "hooks.example.com"
	check("https://hooks.example.com/hooks/git/1", "hook", 200)
	check("https://hooks.example.com/", "nothing", 404)
	check("https://hooks.example.com/hooks", "nothing", 404)
	hookHost = "app.example.com" // shared with an app
	check("https://app.example.com/hooks/git/1", "hook", 200)
	check("https://app.example.com/", "app", 200)
	panelHost, hookHost = "", ""
	check("https://hooks.example.com/hooks/git/1", "nothing", 404)
}

func TestLocalURL(t *testing.T) {
	for addr, want := range map[string]string{
		":80": "http://blog.localhost", "127.0.0.1:8080": "http://blog.localhost:8080", "[::]:81": "http://blog.localhost:81",
		":http": "http://blog.localhost", "off": "", "": "",
	} {
		if got := New(Options{HTTPAddr: addr}).LocalURL("blog"); got != want {
			t.Errorf("%q: %q, want %q", addr, got, want)
		}
	}
}

func TestBusyPortIsRetried(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	addr := l.Addr().String()
	p := New(Options{HTTPAddr: addr, HTTPSAddr: "off"})
	p.retry = 20 * time.Millisecond
	p.Apply([]core.Route{route("a", backend(t, says("app")), plain("a.localhost"))})
	stop := start(t, p)
	_, port, _ := net.SplitHostPort(addr)
	eventually(t, "the reason", func() bool { return !p.Status().HTTP.Problem.IsZero() })
	st := p.Status()
	if st.HTTP.Listening || !strings.Contains(st.HTTP.Problem.EN, "Port "+port+" is already used") || !strings.Contains(st.HTTP.Problem.TR, port+" numaralı port") || !strings.Contains(st.HTTP.Problem.TR, "GOCKER_HTTP") {
		t.Errorf("status: %+v", st.HTTP)
	}
	if !reflect.DeepEqual(st.HTTPS, Listener{Addr: "off"}) {
		t.Errorf("https is off: %+v", st.HTTPS)
	}
	_ = l.Close()
	eventually(t, "the port to open", listening(&p.http))
	if st := p.Status().HTTP; !st.Listening || !st.Problem.IsZero() {
		t.Errorf("status after the port was free: %+v", st)
	}
	stop()
	if p.Status().HTTP.Listening {
		t.Error("still listening after the end")
	}
}

func TestListenProblemsAreExplained(t *testing.T) {
	seen := map[string]bool{}
	_, missing := net.Listen("tcp", "192.0.2.1:0")
	for _, err := range []error{missing, io.ErrUnexpectedEOF} {
		x := explainListen(err, "80", "GOCKER_HTTP", "/data")
		if x.EN == "" || x.TR == "" || x.EN == x.TR || seen[x.EN] || strings.Contains(x.EN+x.TR, "%!") || strings.Contains(x.EN, err.Error()) {
			t.Errorf("%v: %+v", err, x)
		}
		seen[x.EN] = true
	}
}

func TestNamesThatLeadElsewhere(t *testing.T) {
	p := New(Options{HTTPAddr: ":80"})
	to := func(host string, r core.Redirect) core.Route {
		return core.Route{Hosts: []core.RouteHost{plain(host)}, Redirect: &r}
	}
	p.Apply([]core.Route{
		to("www.example.com", core.Redirect{Target: "https://example.com", KeepPath: true, Permanent: true}),
		to("old.example.com", core.Redirect{Target: "https://example.com/new/", KeepPath: true}),
		to("shop.example.com", core.Redirect{Target: "https://shop.example.net/start?from=old"}),
	})
	for _, c := range []struct {
		host, path, want string
		status           int
	}{
		{"www.example.com", "/blog/a%20b?x=1&y=2", "https://example.com/blog/a%20b?x=1&y=2", 301},
		{"www.example.com", "/", "https://example.com/", 301},
		{"www.example.com", "//evil.example.net/x", "https://example.com//evil.example.net/x", 301},
		{"old.example.com", "/a", "https://example.com/new/a", 302},
		{"shop.example.com", "/a?b=c", "https://shop.example.net/start?from=old", 302},
	} {
		w := ask(p, "GET", "http://x/", func(r *http.Request) {
			r.Host = c.host
			path, query, _ := strings.Cut(c.path, "?")
			r.URL.RawPath, r.URL.RawQuery = path, query
			r.URL.Path = strings.ReplaceAll(path, "%20", " ")
		})
		if got := w.Header().Get("Location"); w.Code != c.status || got != c.want {
			t.Errorf("%s%s: %d %q, want %d %q", c.host, c.path, w.Code, got, c.status, c.want)
		}
	}
}

func TestVisitsAreCounted(t *testing.T) {
	target := backend(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bad" {
			w.WriteHeader(500)
		}
		_, _ = io.WriteString(w, "12345")
	})
	var seen []Visit
	p := New(Options{HTTPAddr: ":80", Seen: func(v Visit) { seen = append(seen, v) }})
	p.Apply([]core.Route{route("Blog", target, plain("blog.example.com"))})
	for _, path := range []string{"/", "/bad?secret=1"} {
		ask(p, "GET", path, func(r *http.Request) { r.Host = "blog.example.com" })
	}
	ask(p, "GET", "/", func(r *http.Request) { r.Host = "unknown.example.com" })
	if len(seen) != 2 {
		t.Fatalf("%+v", seen)
	}
	for i, want := range []Visit{{AppID: "app_Blog", Path: "/", Status: 200, Bytes: 5}, {AppID: "app_Blog", Path: "/bad", Status: 500, Bytes: 5}} {
		if got := seen[i]; got.Took <= 0 || got.AppID != want.AppID || got.Path != want.Path || got.Status != want.Status || got.Bytes != want.Bytes {
			t.Errorf("%+v, want %+v", got, want)
		}
	}
}

func TestPagesCanStayOutOfSearchEngines(t *testing.T) {
	addr := backend(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("X-Robots-Tag", "all") }))
	hidden, open := route("Hidden", addr, plain("hidden.example.com")), route("Open", addr, plain("open.example.com"))
	hidden.NoIndex = true
	p := New(Options{HTTPAddr: ":80"})
	p.Apply([]core.Route{hidden, open})
	for host, want := range map[string]string{"hidden.example.com": "noindex, nofollow", "open.example.com": "all"} {
		w, r := httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil)
		r.Host = host
		p.ServeHTTP(w, r)
		if got := w.Header().Values("X-Robots-Tag"); len(got) != 1 || got[0] != want {
			t.Errorf("%s: %q", host, got)
		}
	}
}
