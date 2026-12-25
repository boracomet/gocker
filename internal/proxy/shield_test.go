package proxy

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

type guard struct {
	stop Stop
	seen []int
	last Caller
	away atomic.Bool // nobody may use an open port
}

func (g *guard) Admit(c Caller) Stop       { g.last = c; return g.stop }
func (g *guard) Seen(c Caller, status int) { g.last = c; g.seen = append(g.seen, status) }
func (g *guard) Knock(Caller) bool         { return !g.away.Load() }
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

// The shield stands before the door of an app: whoever is shut out does not reach the question for the password, and
// wrong passwords there are told to it.
func TestShieldBeforeTheDoor(t *testing.T) {
	g := &guard{}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) }))
	defer app.Close()
	p := New(Options{HTTPAddr: "127.0.0.1:0", HTTPSAddr: "off", CertDir: t.TempDir(), Shield: g})
	target := strings.TrimPrefix(app.URL, "http://")
	p.table.Store(p.build([]core.Route{
		{AppID: "app_1", Hosts: []core.RouteHost{{Host: "shop.example.com"}}, Target: target, Guard: &core.Guard{Lock: core.NewLock("open sesame")}},
		{AppID: "app_2", Hosts: []core.RouteHost{{Host: "work.example.com"}}, Target: target, Notice: &core.Notice{On: true}},
		{AppID: "app_3", Hosts: []core.RouteHost{{Host: "off.example.com"}}},
	}))
	ask := func(host, password string) (int, Caller) {
		r := httptest.NewRequest("GET", "http://"+host+"/x", nil)
		r.RemoteAddr = "203.0.113.7:1234"
		if password != "" {
			r.SetBasicAuth("me", password)
		}
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		return w.Code, g.last
	}
	for i, x := range []struct {
		host, password string
		code           int
		door, wrong    bool
	}{
		{"shop.example.com", "", 401, true, false},
		{"shop.example.com", "guess", 401, true, true},
		{"shop.example.com", "open sesame", 404, false, false},
		{"work.example.com", "", 503, true, false},
		{"off.example.com", "", 503, true, false},
	} {
		if code, c := ask(x.host, x.password); code != x.code || c.Door != x.door || c.Wrong != x.wrong || len(g.seen) != i+1 || g.seen[i] != code {
			t.Errorf("%+v: %d, %+v, seen %v", x, code, c, g.seen)
		}
	}
	for range wrongTries {
		ask("shop.example.com", "guess")
	}
	if code, c := ask("shop.example.com", "open sesame"); code != 429 || !c.Wrong {
		t.Errorf("after too many tries: %d %+v", code, c)
	}
	n := len(g.seen)
	g.stop = Banned
	for _, host := range []string{"shop.example.com", "work.example.com", "off.example.com"} {
		if code, _ := ask(host, "open sesame"); code != 403 {
			t.Errorf("%s answers somebody who is shut out: %d", host, code)
		}
	}
	if len(g.seen) != n {
		t.Error("a held request goes on")
	}
}
