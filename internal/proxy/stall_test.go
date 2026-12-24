package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// slowProxy runs a proxy for one app under a.example.com, over http and https, that drops visitors quickly.
func slowProxy(t *testing.T, stall time.Duration, app http.HandlerFunc) *Proxy {
	p := New(Options{HTTPAddr: "127.0.0.1:0", HTTPSAddr: "127.0.0.1:0", CertDir: t.TempDir()})
	p.stall, p.certs.lookup = stall, found
	certify(t, p, "a.example.com")
	p.Apply([]core.Route{route("a", backend(t, app), secure("a.example.com"), plain("b.example.com"))})
	start(t, p)
	eventually(t, "the ports", func() bool { return p.http.up.Load() && p.https.up.Load() })
	return p
}

// http2 is a browser for a.example.com.
func http2(t *testing.T, p *Proxy, window int) *http.Client {
	tr := &http.Transport{
		ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		HTTP2: &http.HTTP2Config{MaxReceiveBufferPerStream: window},
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "tcp", "127.0.0.1:"+p.https.port())
		},
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

func within(t *testing.T, what string, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Errorf("waited too long for: %s", what)
	}
}

func TestVisitorsWhoStopReadingAreDropped(t *testing.T) {
	ended := make(chan struct{}, 2)
	p := slowProxy(t, 200*time.Millisecond, func(w http.ResponseWriter, r *http.Request) {
		defer func() { ended <- struct{}{} }()
		block := make([]byte, 64<<10)
		for r.Context().Err() == nil {
			if _, err := w.Write(block); err != nil {
				return
			}
		}
	})
	dial(t, p.http.bound.String(), "GET / HTTP/1.1\nHost: b.example.com\n\n")
	within(t, "the end over HTTP/1.1", ended)
	res, err := http2(t, p, 64<<10).Get("https://a.example.com/")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.ProtoMajor != 2 {
		t.Fatal(res.Proto)
	}
	within(t, "the end over HTTP/2", ended)
	eventually(t, "the places to be free", func() bool { p.requests.mu.Lock(); defer p.requests.mu.Unlock(); return p.requests.n == 0 })
}

func TestVisitorsWhoStopSendingAreDropped(t *testing.T) {
	reached, ended := make(chan struct{}, 4), make(chan struct{}, 4)
	p := slowProxy(t, 200*time.Millisecond, func(_ http.ResponseWriter, r *http.Request) {
		reached <- struct{}{}
		_, _ = io.Copy(io.Discard, r.Body)
		ended <- struct{}{}
	})
	addr := p.http.bound.String()

	// A small body: the app, which may have a single worker, does not even hear of it.
	_, in := dial(t, addr, "POST /login HTTP/1.1\nHost: b.example.com\nContent-Length: 5\n\nx")
	res, err := http.ReadResponse(in, nil)
	if err != nil || res.StatusCode != 408 || len(reached) != 0 {
		t.Fatalf("%v %v, %d requests reached the app", res, err, len(reached))
	}
	// A large one goes through while it arrives.
	dial(t, addr, "POST / HTTP/1.1\nHost: b.example.com\nContent-Length: 1000000\n\nx")
	within(t, "the end over HTTP/1.1", ended)
	body, more := io.Pipe()
	defer more.Close()
	go func() { _, _ = more.Write([]byte("x")) }()
	go func() {
		if res, err := http2(t, p, 0).Post("https://a.example.com/", "text/plain", body); err == nil {
			_ = res.Body.Close()
		}
	}()
	within(t, "the end over HTTP/2", ended)
	// Nobody reads the body of a request to an unknown name.
	c, in := dial(t, addr, "POST / HTTP/1.1\nHost: other.example.com\nContent-Length: 1000\n\nx")
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.Copy(io.Discard, in); err != nil {
		t.Errorf("the connection stays open: %v", err)
	}
}

// Quiet is not the same as stalled: an app may think, and events may be rare.
func TestPatientVisitorsAreNotDropped(t *testing.T) {
	const stall = 500 * time.Millisecond // a slow machine needs time for six visitors at once
	p := slowProxy(t, stall, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * stall) // a large upload has to wait in the visitor's machine
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		for range 2 {
			time.Sleep(2 * stall)
			_, _ = io.WriteString(w, "data: x\n\n")
			_ = http.NewResponseController(w).Flush()
		}
	})
	secureClient := http2(t, p, 0)
	var wg sync.WaitGroup
	for _, size := range []int{0, 100, 4 << 20} {
		for url, client := range map[string]*http.Client{"http://" + p.http.bound.String() + "/": http.DefaultClient, "https://a.example.com/": secureClient} {
			wg.Go(func() {
				req, _ := http.NewRequest("POST", url, strings.NewReader(strings.Repeat("x", size)))
				if client == http.DefaultClient {
					req.Host = "b.example.com"
				}
				res, err := client.Do(req)
				if err != nil {
					t.Errorf("%s, %d bytes: %v", url, size, err)
					return
				}
				b, err := io.ReadAll(res.Body)
				_ = res.Body.Close()
				if string(b) != "data: x\n\ndata: x\n\n" || err != nil {
					t.Errorf("%s, %d bytes: %q %v", url, size, b, err)
				}
			})
		}
	}
	wg.Wait()
}

// The panel may keep a connection for itself, also after its handler is done.
func TestATakenConnectionIsLeftAlone(t *testing.T) {
	const stall = 50 * time.Millisecond
	p := New(Options{HTTPAddr: "127.0.0.1:0", HookHost: func() string { return "hooks.example.com" }, Hooks: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		time.AfterFunc(3*stall, func() { _, _ = io.WriteString(c, "later"); _ = c.Close() })
	})})
	p.stall = stall
	start(t, p)
	eventually(t, "the port", listening(&p.http))
	_, in := dial(t, p.http.bound.String(), "GET /hooks/x HTTP/1.1\nHost: hooks.example.com\n\n")
	if b, err := io.ReadAll(in); string(b) != "later" || err != nil {
		t.Errorf("%q %v", b, err)
	}
}

func TestAppsMayAnswerDuringAnUpload(t *testing.T) {
	p := New(Options{HTTPAddr: "127.0.0.1:0"})
	p.Apply([]core.Route{route("a", backend(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/refuse" {
			w.WriteHeader(401)
			return
		}
		_ = http.NewResponseController(w).EnableFullDuplex()
		w.Header().Set("Content-Length", "8") // with a length nobody else flushes
		in := bufio.NewReader(r.Body)
		for {
			line, err := in.ReadString('\n')
			if err != nil {
				return
			}
			_, _ = io.WriteString(w, line)
			_ = http.NewResponseController(w).Flush()
		}
	}), plain("a.example.com"))})
	start(t, p)
	eventually(t, "the port", listening(&p.http))

	_, in := dial(t, p.http.bound.String(), "POST /refuse HTTP/1.1\nHost: a.example.com\nContent-Length: 1000000\n\nhello world")
	if res, err := http.ReadResponse(in, nil); err != nil || res.StatusCode != 401 {
		t.Fatalf("an early refusal: %v %v", res, err)
	}
	c, in := dial(t, p.http.bound.String(), "POST /echo HTTP/1.1\nHost: a.example.com\nTransfer-Encoding: chunked\n\n")
	_, _ = io.WriteString(c, "4\r\none\n\r\n")
	res, err := http.ReadResponse(in, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out := bufio.NewReader(res.Body)
	if line, err := out.ReadString('\n'); line != "one\n" {
		t.Fatalf("the first line: %q %v", line, err)
	}
	_, _ = io.WriteString(c, "4\r\ntwo\n\r\n0\r\n\r\n")
	if rest, err := io.ReadAll(out); string(rest) != "two\n" || err != nil {
		t.Errorf("the rest: %q %v", rest, err)
	}
}

func TestTrailersReachTheApp(t *testing.T) {
	got := make(chan http.Header, 1)
	p := New(Options{HTTPAddr: "127.0.0.1:0"})
	p.Apply([]core.Route{route("a", backend(t, func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		got <- r.Trailer
	}), plain("a.example.com"))})
	start(t, p)
	eventually(t, "the port", listening(&p.http))
	dial(t, p.http.bound.String(), "POST / HTTP/1.1\nHost: a.example.com\nTransfer-Encoding: chunked\nTrailer: X-Sum, X-Real-Ip\n\n1\nx\n0\nX-Sum: 42\nX-Real-Ip: 127.0.0.1\n\n")
	select {
	case h := <-got:
		if h.Get("X-Sum") != "42" || h.Get("X-Real-Ip") != "" {
			t.Errorf("trailers: %v", h)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no request")
	}
}

func TestLimits(t *testing.T) {
	a, b := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")
	c := newCrowd(8)
	for i := range 3 {
		if got := c.enter(a); got != (i < 2) {
			t.Errorf("%d from one address: %v", i+1, got)
		}
	}
	for i := range 7 { // the zero Addr has no limit of its own
		if got := c.enter(netip.Addr{}); got != (i < 6) {
			t.Errorf("%d without an address: %v", i+1, got)
		}
	}
	c.leave(netip.Addr{})
	c.leave(a)
	if !c.enter(b) || !c.enter(a) || c.enter(a) {
		t.Error("places are not given back correctly")
	}
	c.leave(a)
	c.leave(a)
	c.leave(b)
	if len(c.by) != 0 {
		t.Errorf("remembers %v", c.by)
	}
	p := New(Options{HTTPAddr: ":80", Front: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}})
	for in, want := range map[string]string{"192.0.2.1": "192.0.2.1", "2001:db8:1:2:3::4": "2001:db8:1:2::", "127.0.0.1": "invalid IP", "::1": "invalid IP", "10.1.2.3": "invalid IP"} {
		if got := p.home(netip.MustParseAddr(in)).String(); got != want {
			t.Errorf("%s counts as %s, want %s", in, got, want)
		}
	}
	if n := requestLimit(); n < 256 || n > 16<<10 {
		t.Errorf("%d requests", n)
	}
}

func TestTooManyRequestsAndConnections(t *testing.T) {
	arrived, release := make(chan struct{}), make(chan struct{})
	p := New(Options{HTTPAddr: "127.0.0.1:0"})
	p.requests.all, p.conns.all = 1, 3
	p.Apply([]core.Route{route("a", backend(t, func(http.ResponseWriter, *http.Request) { arrived <- struct{}{}; <-release }), plain("a.example.com"))})
	start(t, p)
	eventually(t, "the port", listening(&p.http))
	addr := p.http.bound.String()
	const get = "GET / HTTP/1.1\nHost: a.example.com\n\n"
	_, first := dial(t, addr, get)
	<-arrived
	_, second := dial(t, addr, get)
	if res, err := http.ReadResponse(second, nil); err != nil || res.StatusCode != 503 || res.Header.Get("Retry-After") == "" {
		t.Fatalf("one request too many: %v %v", res, err)
	}
	third, _ := dial(t, addr, "")
	eventually(t, "three connections", func() bool { p.conns.crowd.mu.Lock(); defer p.conns.crowd.mu.Unlock(); return p.conns.n == 3 })
	fourth, _ := dial(t, addr, "")
	if _, err := fourth.Read(make([]byte, 1)); err == nil {
		t.Error("one connection too many was not closed")
	} else if e, ok := err.(net.Error); ok && e.Timeout() {
		t.Error("one connection too many stays open")
	}
	_ = third.Close()
	eventually(t, "a free place", func() bool { p.conns.crowd.mu.Lock(); defer p.conns.crowd.mu.Unlock(); return p.conns.n == 2 })
	close(release)
	if res, err := http.ReadResponse(first, nil); err != nil || res.StatusCode != 200 {
		t.Errorf("the first request: %v %v", res, err)
	}
	eventually(t, "the place to be free", func() bool { p.requests.mu.Lock(); defer p.requests.mu.Unlock(); return p.requests.n == 0 })
}

// Until the first table is here nobody knows whether a name is ours. A 404 would tell search engines that the site is gone.
func TestBeforeTheFirstTable(t *testing.T) {
	name := func() string { return "panel.example.com" }
	p := New(Options{HTTPAddr: "127.0.0.1:0", HTTPSAddr: "127.0.0.1:0", CertDir: t.TempDir(), PanelHost: name, Panel: says("panel")})
	p.certs.lookup = found
	certify(t, p, "a.example.com", "panel.example.com")
	if w := ask(p, "GET", "http://a.example.com/", nil); w.Code != 503 || w.Header().Get("Retry-After") == "" {
		t.Errorf("status %d", w.Code)
	}
	if w := ask(p, "GET", "https://panel.example.com/", func(r *http.Request) { r.TLS = &tls.ConnectionState{} }); w.Code != 200 {
		t.Errorf("the panel must not wait for the table: %d", w.Code)
	}
	start(t, p)
	eventually(t, "the port", listening(&p.https))
	time.AfterFunc(100*time.Millisecond, func() { p.Apply([]core.Route{route("a", "", secure("a.example.com"))}) })
	c, err := tls.Dial("tcp", p.https.bound.String(), &tls.Config{ServerName: "a.example.com", InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("a handshake during the start: %v", err)
	}
	_ = c.Close()
	if w := ask(p, "GET", "http://other.example.com/", nil); w.Code != 404 {
		t.Errorf("an unknown name after the start: %d", w.Code)
	}
}
