package auth

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// attack uses up the attempts for an address from many networks, the way a stranger can.
func (e *env) attack(path string, body obj, rounds int) {
	e.Helper()
	for i := range rounds {
		c := e.visitor()
		c.ip = "198.51.100." + string(rune('1'+i%8))
		c.do("POST", path, body)
	}
}

func TestStrangerCannotKeepSomebodyOut(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleOwner)
	home := e.login(p)
	home.want(200, "", "POST", "/auth/logout", nil)
	right, wrong := obj{"email": p.email, "password": goodPassword}, obj{"email": p.email, "password": "nope"}
	stranger := func() { e.attack("/auth/login", wrong, 12) }

	stranger()
	// A browser that never signed in to this account still waits, also with the right password.
	e.visitor().want(429, "too_many_requests", "POST", "/auth/login", right)
	other := e.login(e.addUser("can", core.RoleViewer))
	other.want(429, "too_many_requests", "POST", "/auth/login", right)
	home.ip = "203.0.113.7" // at home the address changes every day
	home.want(200, "", "POST", "/auth/login", right)

	// The note is no way to guess: its own attempts are counted per network.
	for range guardLogin.account.free {
		home.want(400, "bad_credentials", "POST", "/auth/login", wrong)
	}
	home.want(429, "too_many_requests", "POST", "/auth/login", right)

	// A new password starts with a new counter, also when the command line set it in another process.
	e.visitor().want(429, "too_many_requests", "POST", "/auth/login", right)
	password, err := e.s.ResetPassword(context.Background(), p.email)
	if err != nil {
		t.Fatal(err)
	}
	e.visitor().want(200, "", "POST", "/auth/login", obj{"email": p.email, "password": password})
}

func TestStrangerOnTheSameAddressCannotKeepSomebodyOut(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleOwner)
	home := e.visitor()
	home.ip = "127.0.0.1" // everybody who comes through an SSH tunnel, and every program on this machine
	right := obj{"email": p.email, "password": goodPassword}
	home.want(200, "", "POST", "/auth/login", right)
	local := e.visitor()
	local.ip = "127.0.0.1"
	for i := range 3 * guardLogin.ip.free {
		local.do("POST", "/auth/login", obj{"email": string(rune('a'+i%20)) + "@example.com", "password": "nope"})
	}
	local.want(429, "too_many_requests", "POST", "/auth/login", right)
	home.want(200, "", "POST", "/auth/login", right)

	key, _ := e.enroll(home)
	e.clock.add(totpPeriod * time.Second)
	ticket := home.want(200, "", "POST", "/auth/login", right).str("ticket")
	for range 2 * guardCode.ip.free {
		local.do("POST", "/auth/login/2fa", obj{"ticket": "x", "code": "123456"})
	}
	local.want(429, "too_many_requests", "POST", "/auth/login/2fa", obj{"ticket": "x", "code": "123456"})
	home.want(200, "", "POST", "/auth/login/2fa", obj{"ticket": ticket, "code": e.code(key)})
}

func TestStrangerCannotUseUpResetMails(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleOwner)
	home := e.login(p)
	e.attack("/auth/forgot", obj{"email": p.email}, 6)
	e.visitor().want(429, "too_many_requests", "POST", "/auth/forgot", obj{"email": p.email})
	home.want(200, "", "POST", "/auth/forgot", obj{"email": p.email})
}

func TestKnownBrowserNote(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleOwner)
	c := e.login(p)
	known := func(value, email string) bool {
		r := httptest.NewRequest("POST", "/", nil)
		r.AddCookie(&http.Cookie{Name: knownCookie, Value: value})
		return e.s.knownBrowser(r, email)
	}
	if !known(c.known, p.email) || known(c.known, "can@example.com") || known("", p.email) || known("v1:AAAA", p.email) {
		t.Error("the note must count for one address only")
	}
	e.clock.add(knownFor - time.Hour)
	if !known(c.known, p.email) {
		t.Error("the note ended early")
	}
	e.clock.add(time.Hour)
	if known(c.known, p.email) {
		t.Error("the note never ends")
	}
}

// An app on shop.example.com can set cookies for example.com, which browsers also send to panel.example.com.
func TestSiblingCannotPlantASession(t *testing.T) {
	e := newEnv(t)
	owner, evil := e.visitor(), e.login(e.addUser("evil", core.RoleViewer))
	owner.tls = true
	r := owner.want(200, "", "POST", "/auth/login", obj{"email": e.addUser("ayse", core.RoleOwner).email, "password": goodPassword})
	for _, cookie := range r.header.Values("Set-Cookie") {
		if !strings.HasPrefix(cookie, "__Host-") || !strings.Contains(cookie, "; Secure") || !strings.Contains(cookie, "; Path=/;") || strings.Contains(cookie, "Domain") {
			t.Errorf("a sibling can set this cookie too: %s", cookie)
		}
	}
	for _, planted := range []string{"junk", strings.Repeat("a", secretLen), evil.cookie} {
		r := httptest.NewRequest("GET", "https://panel.example.com/api/v1/me", nil)
		r.Header.Set("Cookie", "gocker_session="+planted+"; __Host-gocker_session="+owner.cookie)
		if p, err := e.s.Authenticate(r, "192.0.2.1"); err != nil || p.UserID != "ayse" {
			t.Errorf("planted %.10s: %+v %v", planted, p, err)
		}
		r.Header.Set("Cookie", "gocker_session="+planted)
		if p, err := e.s.Authenticate(r, "192.0.2.1"); err == nil {
			t.Errorf("a planted cookie signed %s in", p.UserID)
		}
	}
}

func TestTwoPanelsOnTwoPortsKeepTheirCookies(t *testing.T) {
	for host, want := range map[string]string{
		"gocker.localhost:7878": sessionCookie, "gocker.localhost": sessionCookie, "gocker.localhost:17878": sessionCookie + "_17878", "a:b;c": sessionCookie, "a:": sessionCookie,
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Host = host
		if got := cookieName(r, sessionCookie); got != want {
			t.Errorf("%s: %s", host, got)
		}
	}

	// From before the names had a port. The own one goes first, and over TLS only the protected name counts.
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Host = "gocker.localhost:17878"
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "old"})
	if c, err := readCookie(r, sessionCookie); err != nil || c.Value != "old" {
		t.Errorf("the cookie from before: %v, %v", c, err)
	}
	r.AddCookie(&http.Cookie{Name: sessionCookie + "_17878", Value: "new"})
	if c, err := readCookie(r, sessionCookie); err != nil || c.Value != "new" {
		t.Errorf("the own cookie: %v, %v", c, err)
	}
	r.TLS = &tls.ConnectionState{}
	if c, err := readCookie(r, sessionCookie); err == nil {
		t.Errorf("over TLS: %v", c)
	}
}
