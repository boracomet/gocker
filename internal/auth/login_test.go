package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/secret"
)

func TestLoginAnswers(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	off := e.addUser("off", core.RoleViewer)
	e.exec(`UPDATE users SET disabled = 1 WHERE id = 'off'`)
	v := e.visitor()
	wrong := v.want(400, "bad_credentials", "POST", "/auth/login", obj{"email": p.email, "password": "nope"})
	unknown := v.want(400, "bad_credentials", "POST", "/auth/login", obj{"email": "nobody@example.com", "password": "nope"})
	if wrong.raw != unknown.raw {
		t.Errorf("the answers tell known and unknown addresses apart:\n%s\n%s", wrong.raw, unknown.raw)
	}
	v.want(400, "bad_credentials", "POST", "/auth/login", obj{"email": off.email, "password": "nope"})
	v.want(403, "account_disabled", "POST", "/auth/login", obj{"email": off.email, "password": goodPassword})
	r := v.want(200, "", "POST", "/auth/login", obj{"email": " AYSE@example.com", "password": goodPassword})
	if u := r.body["user"].(obj); u["id"] != "ayse" || u["twoFactor"] != false {
		t.Errorf("user: %v", u)
	}
	if strings.Contains(r.header.Get("Set-Cookie"), "Secure") {
		t.Error("a Secure cookie over plain http would be dropped by the browser")
	}
	old := v.cookie
	v.want(200, "", "POST", "/auth/login", obj{"email": p.email, "password": goodPassword})
	if v.cookie == old {
		t.Error("the session token was reused")
	}
	(&client{e: e, cookie: old}).want(401, "unauthorized", "GET", "/me", nil)
	v.want(200, "", "POST", "/auth/logout", nil)
	if v.cookie != "" {
		t.Error("the cookie was not removed")
	}
}

func TestLoginRenewsOldHash(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	e.exec(`UPDATE users SET password_hash = ?`, weakHash(goodPassword))
	e.login(p)
	p, _ = personByID(context.Background(), e.s.store.DB, p.id)
	if !strings.Contains(p.passwordHash, "m=19456,t=2,p=1") {
		t.Errorf("hash not renewed: %s", p.passwordHash)
	}
	e.login(p)
}

func TestLoginSlowsDownGuessing(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	wrong := obj{"email": p.email, "password": "nope"}
	for i := range guardLogin.account.free {
		// Another address each time: the limit belongs to the account.
		c := e.visitor()
		c.ip = "198.51.100." + string(rune('1'+i))
		c.want(400, "bad_credentials", "POST", "/auth/login", wrong)
	}
	v := e.visitor()
	r := v.want(429, "too_many_requests", "POST", "/auth/login", obj{"email": p.email, "password": goodPassword})
	if r.header.Get("Retry-After") != "5" {
		t.Errorf("Retry-After %q", r.header.Get("Retry-After"))
	}
	// An address without an account is held back in the same way.
	for range guardLogin.account.free {
		v.want(400, "bad_credentials", "POST", "/auth/login", obj{"email": "nobody@example.com", "password": "nope"})
	}
	v.want(429, "too_many_requests", "POST", "/auth/login", obj{"email": "nobody@example.com", "password": "nope"})
	e.clock.add(6 * time.Second)
	e.login(p)
	v.want(400, "bad_credentials", "POST", "/auth/login", wrong)
}

func TestNewBrowserIsReported(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	const firefox = "Mozilla/5.0 (X11; Linux x86_64; rv:130.0) Gecko/20100101 Firefox/130.0"
	for i, c := range []struct {
		ip, agent string
		want      int
	}{{"192.0.2.1", "curl/8", 1}, {"192.0.2.1", "curl/8", 1}, {"192.0.2.1", firefox, 2}, {"192.0.2.9", firefox, 3}, {"192.0.2.1", firefox, 3}} {
		v := e.visitor()
		v.ip, v.agent = c.ip, c.agent
		v.want(200, "", "POST", "/auth/login", obj{"email": p.email, "password": goodPassword})
		if n := e.post.count(core.EventSignIn); n != c.want {
			t.Errorf("sign-in %d: %d messages, want %d", i, n, c.want)
		}
	}
}

// enroll turns 2FA on and returns the secret and the recovery codes.
func (e *env) enroll(c *client) (key []byte, codes []string) {
	e.Helper()
	r := c.want(200, "", "POST", "/me/2fa/start", nil)
	key, err := totpEncoding.DecodeString(r.str("secret"))
	if err != nil || !strings.HasPrefix(r.str("uri"), "otpauth://totp/Gocker:") || !strings.HasPrefix(r.str("qr"), "data:image/png;base64,") {
		e.Fatalf("start: %v %s", err, r.raw)
	}
	r = c.want(200, "", "POST", "/me/2fa/enable", obj{"code": e.code(key)})
	for _, v := range r.body["recoveryCodes"].([]any) {
		codes = append(codes, v.(string))
	}
	if len(codes) != recoveryCount {
		e.Fatalf("%d recovery codes", len(codes))
	}
	return key, codes
}

func (e *env) code(key []byte) string { return totpAt(key, e.clock.now().Unix()/totpPeriod) }

func (e *env) ticket(p person) string {
	e.Helper()
	c := e.visitor()
	r := c.want(200, "", "POST", "/auth/login", obj{"email": p.email, "password": goodPassword})
	if r.body["twoFactor"] != true || r.str("ticket") == "" || r.body["user"] != nil || c.cookie != "" {
		e.Fatalf("the password alone must only give a ticket: %s", r.raw)
	}
	return r.str("ticket")
}

func TestTwoFactor(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	c := e.login(p)

	c.want(409, "two_factor_not_started", "POST", "/me/2fa/enable", obj{"code": "123456"})
	secret := c.want(200, "", "POST", "/me/2fa/start", nil).str("secret")
	var sealed string
	if err := e.s.store.DB.QueryRow(`SELECT totp_enc FROM users`).Scan(&sealed); err != nil || strings.Contains(sealed, secret) || !strings.HasPrefix(sealed, "v1:") {
		t.Errorf("the secret is not sealed: %q %v", sealed, err)
	}
	e.login(p) // a started but not finished setup changes nothing
	c.want(400, "wrong_code", "POST", "/me/2fa/enable", obj{"code": "000000"})
	key, codes := e.enroll(c)
	c.want(409, "two_factor_on", "POST", "/me/2fa/start", nil)
	if e.scan(`SELECT count(*) FROM recovery_codes WHERE code_hash = ?`, codes[0]) != 0 {
		t.Error("recovery codes are stored in the clear")
	}

	v := e.visitor()
	ticket := e.ticket(p)
	(&client{e: e, cookie: ticket}).want(401, "unauthorized", "GET", "/me", nil)
	(&client{e: e, bearer: ticket}).want(401, "unauthorized", "GET", "/me", nil)
	// The code that turned 2FA on was used once already.
	v.want(400, "wrong_code", "POST", "/auth/login/2fa", obj{"ticket": ticket, "code": e.code(key)})
	e.clock.add(totpPeriod * time.Second)
	code := e.code(key)
	v.want(200, "", "POST", "/auth/login/2fa", obj{"ticket": ticket, "code": code[:3] + " " + code[3:]})
	v.want(200, "", "GET", "/me", nil)
	v.want(400, "ticket_expired", "POST", "/auth/login/2fa", obj{"ticket": ticket, "code": code})
	e.visitor().want(400, "wrong_code", "POST", "/auth/login/2fa", obj{"ticket": e.ticket(p), "code": code})

	// A recovery code works once, in any spelling.
	e.visitor().want(200, "", "POST", "/auth/login/2fa", obj{"ticket": e.ticket(p), "code": strings.ToUpper(strings.ReplaceAll(codes[0], "-", ""))})
	e.visitor().want(400, "wrong_code", "POST", "/auth/login/2fa", obj{"ticket": e.ticket(p), "code": codes[0]})

	c.want(400, "wrong_code", "POST", "/me/2fa/disable", obj{"code": code})
	fresh := c.want(200, "", "POST", "/me/2fa/recovery", nil).body["recoveryCodes"].([]any)
	c.want(400, "wrong_code", "POST", "/me/2fa/disable", obj{"code": codes[1]})
	c.want(200, "", "POST", "/me/2fa/disable", obj{"code": fresh[0]})
	e.login(p)
	if n := e.scan(`SELECT count(*) FROM recovery_codes`); n != 0 {
		t.Errorf("%d recovery codes left", n)
	}
}

func TestSameCodeAtOnceWorksOnce(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	key, _ := e.enroll(e.login(p))
	e.clock.add(totpPeriod * time.Second)
	code := e.code(key)
	tickets := []string{e.ticket(p), e.ticket(p), e.ticket(p)}
	var mu sync.Mutex
	in := 0
	var wg sync.WaitGroup
	for _, ticket := range tickets {
		wg.Go(func() {
			if r := e.visitor().do("POST", "/auth/login/2fa", obj{"ticket": ticket, "code": code}); r.code == 200 {
				mu.Lock()
				in++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if in != 1 {
		t.Errorf("one code let %d sign-ins through", in)
	}
}

func TestTicketEndsWithTriesAndPasswordChange(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	key, _ := e.enroll(e.login(p))
	e.clock.add(totpPeriod * time.Second)
	ticket, v := e.ticket(p), e.visitor()
	for range ticketTries {
		v.want(400, "wrong_code", "POST", "/auth/login/2fa", obj{"ticket": ticket, "code": "00000a"})
	}
	v.want(400, "ticket_expired", "POST", "/auth/login/2fa", obj{"ticket": ticket, "code": e.code(key)})
	// New tickets do not give new tries without end.
	ticket = e.ticket(p)
	v.want(400, "wrong_code", "POST", "/auth/login/2fa", obj{"ticket": ticket, "code": "00000a"})
	v.want(429, "too_many_requests", "POST", "/auth/login/2fa", obj{"ticket": ticket, "code": e.code(key)})

	e.clock.add(time.Hour)
	ticket = e.ticket(p)
	if _, err := e.s.ResetPassword(context.Background(), p.email); err != nil {
		t.Fatal(err)
	}
	v.want(400, "ticket_expired", "POST", "/auth/login/2fa", obj{"ticket": ticket, "code": e.code(key)})
}

func TestForgotAndReset(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	c, v := e.login(p), e.visitor()
	e.post.off = true
	v.want(503, "mail_not_configured", "POST", "/auth/forgot", obj{"email": p.email})
	e.post.off = false
	known := v.want(200, "", "POST", "/auth/forgot", obj{"email": p.email})
	unknown := v.want(200, "", "POST", "/auth/forgot", obj{"email": "nobody@example.com"})
	if known.raw != "{}" || unknown.raw != "{}" {
		t.Errorf("answers %q and %q", known.raw, unknown.raw)
	}
	e.s.finishJobs()
	for range cap(e.s.jobs) {
		<-e.s.jobs
	}
	if len(e.post.mails) != 1 || e.post.mails[0].To != p.email {
		t.Fatalf("mails: %+v", e.post.mails)
	}
	token, ok := strings.CutPrefix(e.post.mails[0].Link, "http://panel.test/#/reset/")
	if !ok || e.scan(`SELECT count(*) FROM password_resets WHERE token_hash = ?`, token) != 0 {
		t.Fatalf("link %s", e.post.mails[0].Link)
	}
	const next = "yepyeni Bir 73 cümle"
	v.want(400, "reset_invalid", "POST", "/auth/reset", obj{"token": "x", "password": next})
	v.want(400, "weak_password", "POST", "/auth/reset", obj{"token": token, "password": "ayse123456"})
	v.want(200, "", "POST", "/auth/reset", obj{"token": token, "password": next})
	v.want(400, "reset_invalid", "POST", "/auth/reset", obj{"token": token, "password": next + "2"})
	c.want(401, "unauthorized", "GET", "/me", nil)
	v.want(400, "bad_credentials", "POST", "/auth/login", obj{"email": p.email, "password": goodPassword})
	v.want(200, "", "POST", "/auth/login", obj{"email": p.email, "password": next})
	if e.post.count(core.EventAccountChanged) != 1 {
		t.Error("the person was not told")
	}

	if err := e.s.sendReset(context.Background(), p.email); err != nil {
		t.Fatal(err)
	}
	token = strings.TrimPrefix(e.post.mails[1].Link, "http://panel.test/#/reset/")
	e.clock.add(resetLife)
	v.want(400, "reset_invalid", "POST", "/auth/reset", obj{"token": token, "password": next})
}

func TestCommandLine(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.addUser("ayse", core.RoleOwner)
	c := e.login(p)
	e.enroll(c)
	if _, err := e.s.ResetPassword(ctx, "nobody@example.com"); err == nil {
		t.Error("an unknown address got a password")
	}
	password, err := e.s.ResetPassword(ctx, "AYSE@example.com")
	if err != nil || !judge(password, p.email, p.name).OK {
		t.Fatalf("%q %v", password, err)
	}
	c.want(401, "unauthorized", "GET", "/me", nil)
	if err := e.s.DisableTwoFactor(ctx, p.email); err != nil {
		t.Fatal(err)
	}
	if r := e.visitor().want(200, "", "POST", "/auth/login", obj{"email": p.email, "password": password}); r.body["user"] == nil {
		t.Errorf("still asks for a code: %s", r.raw)
	}
}

// A request with a bearer token skips the origin check of httpx, so the cookie must not count for it.
func TestBearerNeverFallsBackToCookie(t *testing.T) {
	e := newEnv(t)
	c := e.login(e.addUser("ayse", core.RoleOwner))
	for _, header := range []string{"Bearer x", "bearer gkr_" + strings.Repeat("a", 52), "Bearer "} {
		r := httptest.NewRequest("GET", "/api/v1/me", nil)
		r.Header.Set("Authorization", header)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: c.cookie})
		if _, err := e.s.Authenticate(r, "192.0.2.1"); err == nil {
			t.Errorf("%q was let in through the cookie", header)
		}
	}
}

// Whoever types wrong codes already has the password, so its owner must hear about it.
func TestWrongCodesLeaveATrace(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	key, _ := e.enroll(e.login(p))
	e.clock.add(totpPeriod * time.Second)
	told := e.post.count(core.EventAccountChanged)
	wrong := func() {
		e.visitor().want(400, "wrong_code", "POST", "/auth/login/2fa", obj{"ticket": e.ticket(p), "code": "00000a"})
	}
	wrong()
	wrong()
	if n := e.post.count(core.EventAccountChanged); n != told {
		t.Error("two typing mistakes are no reason to worry somebody")
	}
	// A right code ends the count.
	e.visitor().want(200, "", "POST", "/auth/login/2fa", obj{"ticket": e.ticket(p), "code": e.code(key)})
	for range 5 {
		wrong()
	}
	if n := e.post.count(core.EventAccountChanged); n != told+1 {
		t.Errorf("told %d times, want once", n-told)
	}
	if n := e.scan(`SELECT count(*) FROM audit_log WHERE action = 'auth.login_failed' AND user_id = 'ayse' AND json_extract(detail, '$.method') = '2fa'`); n != 7 {
		t.Errorf("%d entries, want 7", n)
	}
}

// GOCKER_SECRET was changed or the key file was lost: the secrets of the phones cannot be read any more.
func TestTwoFactorWithAnotherKey(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	c := e.login(p)
	key, codes := e.enroll(c)
	box, err := secret.Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	e.s.store.Box = box
	e.clock.add(totpPeriod * time.Second)
	// Nothing was guessed, so it must not use up the attempts for the recovery code.
	for range guardCode.account.free + 2 {
		r := e.visitor().want(503, "code_unreadable", "POST", "/auth/login/2fa", obj{"ticket": e.ticket(p), "code": e.code(key)})
		if strings.Count(r.raw, "gocker disable-2fa") != 2 {
			t.Fatalf("no way out is named: %s", r.raw)
		}
		c.want(503, "code_unreadable", "POST", "/me/2fa/disable", obj{"code": e.code(key)})
	}
	e.visitor().want(200, "", "POST", "/auth/login/2fa", obj{"ticket": e.ticket(p), "code": codes[0]})
	c.want(200, "", "POST", "/me/2fa/disable", obj{"code": codes[1]})

	// A setup that was started under the old key starts again.
	c.want(200, "", "POST", "/me/2fa/start", nil)
	if e.s.store.Box, err = secret.Open(t.TempDir(), ""); err != nil {
		t.Fatal(err)
	}
	c.want(409, "two_factor_not_started", "POST", "/me/2fa/enable", obj{"code": "123456"})
	e.enroll(c)
}
