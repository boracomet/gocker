package httpx

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/events"
)

type fakeAuth struct{ p *core.Principal }

func (f fakeAuth) Authenticate(*http.Request, string) (*core.Principal, error) {
	if f.p == nil {
		return nil, core.ErrUnauthorized
	}
	return f.p, nil
}

type fakeNet struct{}

func (fakeNet) Allowed(ip netip.Addr) bool   { return ip.IsLoopback() }
func (fakeNet) HostAllowed(host string) bool { return host == "localhost" || host == "::1" }

type mod struct{}

func (mod) Routes(open, api *gin.RouterGroup) {
	open.GET("/hello", func(c *gin.Context) { OK(c, nil) })
	api.POST("/change", func(c *gin.Context) {
		var in struct {
			Name string `json:"name"`
		}
		if Bind(c, &in) {
			OK(c, gin.H{"name": in.Name})
		}
	})
	api.GET("/mail", Need(core.CapMail), func(c *gin.Context) { OK(c, nil) })
	api.GET("/panic", func(*gin.Context) { panic("boom") })
}

func TestGuards(t *testing.T) {
	owner := &core.Principal{RoleID: core.RoleOwner, Caps: []core.Cap{core.CapAll}}
	cases := []struct {
		name, method, path, host, ip, body string
		user                               *core.Principal
		header                             map[string]string
		want                               int
	}{
		{name: "open route", path: "/api/v1/hello", want: 200},
		{name: "ipv6 host with port", path: "/api/v1/hello", host: "[::1]:7878", want: 200},
		{name: "other address", path: "/api/v1/hello", ip: "8.8.8.8:1", want: 403},
		{name: "dns rebinding", path: "/api/v1/hello", host: "evil.example", want: 421},
		{name: "signed out", path: "/api/v1/mail", want: 401},
		{name: "role without the capability", path: "/api/v1/mail", user: &core.Principal{}, want: 403},
		{name: "owner", path: "/api/v1/mail", user: owner, want: 200},
		{name: "change without the header", method: "POST", path: "/api/v1/change", user: owner, body: `{"name":"x"}`, want: 403},
		{name: "change from another site", method: "POST", path: "/api/v1/change", user: owner, body: `{"name":"x"}`, header: map[string]string{"X-Gocker": "1", "Origin": "https://evil.example"}, want: 403},
		{name: "change from the panel", method: "POST", path: "/api/v1/change", user: owner, body: `{"name":"x"}`, header: map[string]string{"X-Gocker": "1", "Origin": "http://localhost"}, want: 200},
		{name: "unknown field", method: "POST", path: "/api/v1/change", user: owner, body: `{"nope":1}`, header: map[string]string{"X-Gocker": "1"}, want: 400},
		{name: "read-only token", method: "POST", path: "/api/v1/change", user: &core.Principal{Caps: []core.Cap{core.CapAll}, ReadOnly: true}, body: `{}`, header: map[string]string{"Authorization": "Bearer x"}, want: 403},
		{name: "panic", path: "/api/v1/panic", user: owner, want: 500},
		{name: "unknown path", path: "/api/v1/none", want: 404},
		{name: "slash at the end", path: "/api/v1/hello/", want: 404},
		{name: "slash at the end, other name", path: "/api/v1/hello/", host: "evil.example", want: 421},
		{name: "slash at the end, other address", path: "/api/v1/hello/", ip: "8.8.8.8:1", want: 403},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := New(Options{Auth: fakeAuth{c.user}, Net: fakeNet{}, Modules: []Module{mod{}}})
			if c.method == "" {
				c.method = "GET"
			}
			r := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
			r.Host, r.RemoteAddr = "localhost", "127.0.0.1:5000"
			if c.host != "" {
				r.Host = c.host
			}
			if c.ip != "" {
				r.RemoteAddr = c.ip
			}
			for k, v := range c.header {
				r.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != c.want {
				t.Errorf("got %d %s, want %d", w.Code, w.Body, c.want)
			}
			if w.Header().Get("X-Frame-Options") == "" {
				t.Error("the answer has no security headers")
			}
		})
	}
}

// People are told that the details are in the log, so the log must say where it happened.
func TestPanicLogsTheLine(t *testing.T) {
	var log bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	r := httptest.NewRequest("GET", "/api/v1/panic", nil)
	New(Options{Auth: fakeAuth{&core.Principal{}}, Modules: []Module{mod{}}}).ServeHTTP(httptest.NewRecorder(), r)
	if !strings.Contains(log.String(), "httpx_test.go:") {
		t.Errorf("the log does not say where: %s", &log)
	}
}

// The time limit for sending a body must not end work or live streams that take longer.
func TestBodyTimeDoesNotEndLongWork(t *testing.T) {
	old := bodyTime
	bodyTime = 150 * time.Millisecond
	defer func() { bodyTime = old }()
	owner := &core.Principal{RoleID: core.RoleOwner, Caps: []core.Cap{core.CapAll}}
	srv := httptest.NewServer(New(Options{Auth: fakeAuth{owner}, Net: fakeNet{}, Modules: []Module{slowMod{}}}))
	defer srv.Close()
	addr := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)

	req, _ := http.NewRequest("POST", addr+"/api/v1/slow", strings.NewReader(`{}`))
	req.Header.Set("X-Gocker", "1")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if b, _ := io.ReadAll(res.Body); res.StatusCode != 200 {
		t.Fatalf("long work was cancelled: %d %s", res.StatusCode, b)
	}

	// Somebody who never finishes sending is cut off.
	pr, pw := io.Pipe()
	defer pw.Close()
	go func() { _, _ = pw.Write([]byte(`{`)) }()
	req, _ = http.NewRequest("POST", addr+"/api/v1/slow", pr)
	req.Header.Set("X-Gocker", "1")
	start := time.Now()
	if res, err := http.DefaultClient.Do(req); err == nil {
		res.Body.Close()
		if res.StatusCode == 200 {
			t.Fatal("an unfinished body was accepted")
		}
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("a slow sender may hold the connection forever")
	}
}

type slowMod struct{}

func (slowMod) Routes(_, api *gin.RouterGroup) {
	api.POST("/slow", func(c *gin.Context) {
		if !Bind(c, &struct{}{}) {
			return
		}
		select {
		case <-c.Request.Context().Done():
			c.Status(http.StatusGatewayTimeout)
		case <-time.After(400 * time.Millisecond):
			OK(c, nil)
		}
	})
}

type fickleAuth struct {
	fakeAuth
	gone *atomic.Bool
}

func (f fickleAuth) Still(context.Context, *core.Principal) bool { return !f.gone.Load() }

type liveMod struct{ ch chan events.Message }

func (l liveMod) Routes(_, api *gin.RouterGroup) {
	api.GET("/live", func(c *gin.Context) { Stream(c, l.ch) })
}

// Somebody who loses their rights must not go on through a request that was already open.
func TestRightsTakenAway(t *testing.T) {
	defer func(d time.Duration) { pingEvery = d }(pingEvery)
	pingEvery = 10 * time.Millisecond
	var gone atomic.Bool
	owner := &core.Principal{Caps: []core.Cap{core.CapAll}}
	srv := httptest.NewServer(New(Options{Auth: fickleAuth{fakeAuth{owner}, &gone}, Modules: []Module{mod{}, liveMod{make(chan events.Message)}}}))
	defer srv.Close()

	body, slow := io.Pipe()
	req, _ := http.NewRequest("POST", srv.URL+"/api/v1/change", body)
	req.Header.Set("X-Gocker", "1")
	answer := make(chan int, 1)
	go func() {
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			answer <- 0
			return
		}
		res.Body.Close()
		answer <- res.StatusCode
	}()
	_, _ = io.WriteString(slow, `{"name":`)
	live, err := http.Get(srv.URL + "/api/v1/live")
	if err != nil {
		t.Fatal(err)
	}
	defer live.Body.Close()
	first := make([]byte, 6)
	if _, err := io.ReadFull(live.Body, first); err != nil || string(first) != ": ping" {
		t.Fatalf("the stream does not run: %q %v", first, err)
	}

	gone.Store(true)
	_, _ = io.WriteString(slow, `"x"}`)
	_ = slow.Close()
	if code := <-answer; code != http.StatusForbidden {
		t.Errorf("a change whose body arrived after the rights were taken away: status %d", code)
	}
	ended := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, live.Body); close(ended) }()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Error("the live stream goes on after the rights were taken away")
	}
}
