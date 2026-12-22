package proxy

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// backend starts an app and returns its host:port.
func backend(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.Listener.Addr().String()
}

func says(text string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, text) }
}

func route(name, target string, hosts ...core.RouteHost) core.Route {
	return core.Route{AppID: "app_" + name, AppName: name, Target: target, Hosts: hosts}
}

func plain(host string) core.RouteHost  { return core.RouteHost{Host: host} }
func secure(host string) core.RouteHost { return core.RouteHost{Host: host, HTTPS: true} }

// ask sends a request through the handler alone, from an address on the internet unless changed.
func ask(p *Proxy, method, url string, change func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, url, nil)
	r.RemoteAddr = "203.0.113.9:4711"
	if change != nil {
		change(r)
	}
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	return w
}

// certify puts certificates where the proxy looks for them after a restart.
func certify(t *testing.T, p *Proxy, hosts ...string) {
	t.Helper()
	for _, host := range hosts {
		if err := p.certs.files.write(host, pair(t, host, time.Now().Add(-time.Hour), time.Now().Add(life))); err != nil {
			t.Fatal(err)
		}
	}
	p.certs.mu.Lock()
	clear(p.certs.state)
	p.certs.mu.Unlock()
}

// start runs the proxy and returns the function that stops it and waits.
func start(t *testing.T, p *Proxy) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("Run did not end")
		}
	}
	t.Cleanup(stop)
	return stop
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("waited too long for: %s", what)
		}
	}
}

func listening(s *side) func() bool { return func() bool { return s.up.Load() } }

// dial opens a raw connection and sends the head of a request.
func dial(t *testing.T, addr, head string) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, strings.ReplaceAll(head, "\n", "\r\n")); err != nil {
		t.Fatal(err)
	}
	return c, bufio.NewReader(c)
}
