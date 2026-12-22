package httpx

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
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
		})
	}
}
