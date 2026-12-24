package proxy

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

type guard struct {
	stop Stop
	seen []int
	last Caller
}

func (g *guard) Admit(c Caller) Stop       { g.last = c; return g.stop }
func (g *guard) Seen(c Caller, status int) { g.last = c; g.seen = append(g.seen, status) }
func (g *guard) Riddle(Caller) string      { return "abc123" }

func TestShield(t *testing.T) {
	g := &guard{}
	reached := 0
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached++
		if strings.Contains(r.Header.Get("Cookie"), HumanCookie) {
			t.Error("the app sees the cookie of the check")
		}
		w.WriteHeader(http.StatusTeapot)
	}))
	defer app.Close()
	p := New(Options{HTTPAddr: "127.0.0.1:0", HTTPSAddr: "off", CertDir: t.TempDir(), Shield: g})
	p.table.Store(p.build([]core.Route{{AppID: "app_1", Hosts: []core.RouteHost{{Host: "shop.example.com"}}, Target: strings.TrimPrefix(app.URL, "http://")}}))
	ask := func(host string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "http://"+host+"/x", nil)
		r.RemoteAddr = "203.0.113.7:1234"
		r.Header.Set("Accept", "text/html")
		r.Header.Set("Cookie", HumanCookie+"=abc.1; own=1")
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		return w
	}
	if w := ask("shop.example.com"); w.Code != http.StatusTeapot || reached != 1 || len(g.seen) != 1 || g.seen[0] != http.StatusTeapot || g.last.AppID != "app_1" || g.last.Addr != netip.MustParseAddr("203.0.113.7") {
		t.Errorf("%d %d %+v", w.Code, reached, g)
	}
	if w := ask("nobody.example.com"); w.Code != http.StatusNotFound || len(g.seen) != 2 || g.seen[1] != http.StatusNotFound || g.last.AppID != "" {
		t.Errorf("a name nobody has: %d %+v", w.Code, g)
	}
	for stop, code := range map[Stop]int{Banned: 403, Abroad: 403, TooFast: 429, Prove: 503} {
		g.stop = stop
		w := ask("shop.example.com")
		page, policy := w.Body.String(), w.Header().Get("Content-Security-Policy")
		if w.Code != code || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%d: %d", stop, w.Code)
		}
		if script := strings.Contains(page, `<script data-q="abc123">`) && strings.Contains(page, proveJS) && strings.Contains(policy, proveHash); script != (stop == Prove) {
			t.Errorf("%d: script %v, %s", stop, script, policy)
		}
	}
	if reached != 1 || len(g.seen) != 2 {
		t.Errorf("a held request goes on: %d %v", reached, g.seen)
	}
}
