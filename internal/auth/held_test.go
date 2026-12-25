package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// transactionsAlone leaves out the check httpx makes when a body has arrived. Between that check and the change
// there is still some time, so the change itself must notice too.
func (e *env) transactionsAlone() {
	e.h = httpx.New(httpx.Options{Auth: struct{ httpx.Authenticator }{e.s}, Modules: []httpx.Module{e.s}})
}

// Somebody holds a request open, loses their rights and then finishes it.
func TestHeldRequestsLoseTheirRights(t *testing.T) {
	invite := obj{"email": "evil@example.com", "roleId": "owner"}
	emptyRole := obj{"name": "Empty", "description": "", "caps": []string{}, "grants": []obj{}}
	settings := obj{"requireTwoFactor": "off", "checkBreaches": false, "sessionDays": 90}
	deleted := func(e *env, a *client) { a.want(200, "", "DELETE", "/users/b", nil) }
	disabled := func(e *env, a *client) { a.want(200, "", "PATCH", "/users/b", obj{"disabled": true}) }
	demoted := func(e *env, a *client) { a.want(200, "", "PATCH", "/users/b", obj{"roleId": "viewer"}) }
	reset := func(e *env, _ *client) {
		if _, err := e.s.ResetPassword(context.Background(), "b@example.com"); err != nil {
			e.Fatal(err)
		}
	}
	cases := []struct {
		name, method, path string
		body               any
		meanwhile          func(e *env, a *client)
		status             int
		check              string // counts what must not be there
	}{
		{"invite, deleted", "POST", "/invites", invite, deleted, 401, `SELECT count(*) FROM invites`},
		{"invite, demoted", "POST", "/invites", invite, demoted, 403, `SELECT count(*) FROM invites`},
		{"enable oneself", "PATCH", "/users/b", obj{"disabled": false}, disabled, 401, `SELECT count(*) FROM users WHERE id = 'b' AND disabled = 0`},
		{"disable the other", "PATCH", "/users/a", obj{"disabled": true}, demoted, 403, `SELECT count(*) FROM users WHERE id = 'a' AND disabled = 1`},
		// Nobody needs rights to give a role without any, so the capability itself must be read again too.
		{"role, demoted", "POST", "/roles", emptyRole, demoted, 403, `SELECT count(*) FROM roles WHERE name = 'Empty'`},
		{"settings, demoted", "PUT", "/settings/security", settings, demoted, 403, `SELECT count(*) FROM settings WHERE key = 'auth.security'`},
		{"token, signed out", "POST", "/me/tokens", obj{"name": "x", "readOnly": false, "days": 0}, reset, 401, `SELECT count(*) FROM api_tokens`},
		{"own name, signed out", "PATCH", "/me", obj{"name": "Evil"}, reset, 401, `SELECT count(*) FROM users WHERE name = 'Evil'`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			a, b := e.login(e.addUser("a", core.RoleOwner)), e.login(e.addUser("b", core.RoleOwner))
			e.transactionsAlone()
			r := b.held(c.method, c.path, c.body, func() { c.meanwhile(e, a) })
			if r.code != c.status {
				t.Errorf("got %d, want %d: %s", r.code, c.status, r.raw)
			}
			if n := e.scan(c.check); n != 0 {
				t.Errorf("the change was made: %d", n)
			}
		})
	}
}

// Otherwise a thief could put their own phone on the account and lock its owner out after the recovery.
func TestHeldTwoFactorSetupEndsWithTheSession(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleOwner)
	thief := e.login(p)
	key, err := totpEncoding.DecodeString(thief.want(200, "", "POST", "/me/2fa/start", nil).str("secret"))
	if err != nil {
		t.Fatal(err)
	}
	e.transactionsAlone()
	r := thief.held("POST", "/me/2fa/enable", obj{"code": e.code(key)}, func() {
		if _, err := e.s.ResetPassword(context.Background(), p.email); err != nil {
			t.Fatal(err)
		}
	})
	if r.code != 401 || e.scan(`SELECT totp_on FROM users`) != 0 {
		t.Errorf("a signed-out browser turned 2FA on: %d %s", r.code, r.raw)
	}
}

// A slow password change must not overwrite a reset that happened after its password check.
func TestPasswordResetWinsOverRunningChange(t *testing.T) {
	const next, last = "yepyeni Bir 73 cümle", "bambaşka Bir 91 cümle"
	for name, meanwhile := range map[string]func(e *env, c *client){
		"reset on the command line": func(e *env, _ *client) {
			if _, err := e.s.ResetPassword(context.Background(), "ayse@example.com"); err != nil {
				e.Error(err)
			}
		},
		// The session stays in this case, so it alone does not tell that the password is another one.
		"change in the same session": func(e *env, c *client) {
			set := *e.s.settings.Load()
			set.CheckBreaches = false
			e.s.settings.Store(&set)
			c.want(200, "", "POST", "/me/password", obj{"current": goodPassword, "password": last})
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			p := e.addUser("ayse", core.RoleOwner)
			c := e.login(p)
			same := &client{e: e, cookie: c.cookie}
			srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { meanwhile(e, same) }))
			defer srv.Close()
			e.s.breach.base = srv.URL
			set := *e.s.settings.Load()
			set.CheckBreaches = true
			e.s.settings.Store(&set)
			c.want(401, "unauthorized", "POST", "/me/password", obj{"current": goodPassword, "password": next})
			e.visitor().want(400, "bad_credentials", "POST", "/auth/login", obj{"email": p.email, "password": next})
		})
	}
}

func TestInvitationNeedsItsSender(t *testing.T) {
	e := newEnv(t)
	owner := e.login(e.addUser("owner", core.RoleOwner))
	role := func(name string, caps ...string) obj {
		return obj{"name": name, "description": "", "caps": caps, "grants": []obj{}}
	}
	make := func(by *client, r obj) string {
		return by.want(200, "", "POST", "/roles", r).body["item"].(obj)["id"].(string)
	}
	mine := make(owner, role("M", "users.manage", "settings.manage"))
	m := e.login(e.addUser("m", mine))
	high, low := make(m, role("H", "users.manage", "settings.manage")), make(m, role("L", "users.manage"))
	invite := func(email, id string) string {
		link := m.want(200, "", "POST", "/invites", obj{"email": email, "roleId": id}).str("link")
		return "/auth/invite/" + link[strings.LastIndex(link, "/")+1:]
	}
	first, second, third := invite("one@example.com", high), invite("two@example.com", low), invite("three@example.com", low)
	body := obj{"name": "Yeni", "password": goodPassword, "locale": "tr"}

	// The right is taken away while the invitation is being accepted.
	lost := e.visitor().held("POST", first, body, func() {
		owner.want(200, "", "PUT", "/roles/"+mine, role("M", "users.manage"))
	})
	if lost.code != 404 || lost.errorCode() != "invite_invalid" {
		t.Errorf("accepted for a role its sender may not give any more: %d %s", lost.code, lost.raw)
	}
	e.visitor().want(404, "invite_invalid", "GET", first, nil)
	e.visitor().want(200, "", "POST", second, body)
	// The role of the invitation got more rights than its sender has.
	owner.want(200, "", "PUT", "/roles/"+low, role("L", "users.manage", "backups.manage"))
	e.visitor().want(404, "invite_invalid", "POST", third, body)
	owner.want(200, "", "PUT", "/roles/"+low, role("L", "users.manage"))
	e.exec(`UPDATE users SET disabled = 1 WHERE id = 'm'`)
	e.visitor().want(404, "invite_invalid", "GET", third, nil)
}

func TestPatchMeKeepsWhatWasNotSent(t *testing.T) {
	e := newEnv(t)
	owner, c := e.login(e.addUser("ayse", core.RoleOwner)), e.login(e.addUser("can", core.RoleViewer))
	r := c.held("PATCH", "/me", obj{"locale": "tr"}, func() { owner.want(200, "", "PATCH", "/users/can", obj{"name": "New Name"}) })
	if u, _ := r.body["user"].(obj); r.code != 200 || u["name"] != "New Name" || u["locale"] != "tr" {
		t.Errorf("me: %s", r.raw)
	}
}

func TestPeopleChangesNeedThePassword(t *testing.T) {
	e := newEnv(t)
	owner := e.login(e.addUser("ayse", core.RoleOwner))
	e.addUser("can", core.RoleViewer)
	e.clock.add(confirmFor)
	for _, r := range [][2]string{{"POST", "/invites"}, {"PATCH", "/users/can"}, {"POST", "/roles"}, {"PUT", "/roles/x"}} {
		owner.want(403, "confirm_required", r[0], r[1], obj{})
	}
	owner.want(200, "", "POST", "/auth/confirm", obj{"password": goodPassword})
	owner.want(200, "", "PATCH", "/users/can", obj{"roleId": "developer"})
	e.clock.add(time.Minute)
	owner.want(200, "", "POST", "/invites", obj{"email": "x@example.com", "roleId": "viewer"})
}

// A key for some apps has lost the capabilities of its person when its rights are read. The question for the second step
// needs them, and an open stream must not get another answer than a new request.
func TestStillAsksForTwoFactorWithAKeyForSomeApps(t *testing.T) {
	e := newEnv(t)
	owner := e.login(e.addUser("ayse", core.RoleOwner))
	if err := e.s.store.CreateApp(t.Context(), core.App{ID: "app_shop", Slug: "shop", Name: "shop", Source: core.SourceImage, Driver: core.DriverDocker, CreatedBy: "ayse"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	key := owner.want(200, "", "POST", "/me/tokens", obj{"name": "logs", "days": 0, "apps": []string{"app_shop"}, "level": "use"}).str("token")
	ask := func() (*core.Principal, error) {
		r := httptest.NewRequest("GET", "/api/v1/apps", nil)
		r.Header.Set("Authorization", "Bearer "+key)
		return e.s.Authenticate(r, "192.0.2.1")
	}
	p, err := ask()
	if err != nil || !e.s.Still(t.Context(), p) {
		t.Fatalf("the key does not work: %v", err)
	}
	owner.want(200, "", "PUT", "/settings/security", obj{"requireTwoFactor": "admins", "checkBreaches": false, "sessionDays": 14})
	if _, err := ask(); err == nil {
		t.Error("a new request goes through")
	}
	if e.s.Still(t.Context(), p) {
		t.Error("an open stream goes on")
	}
}

func TestStill(t *testing.T) {
	e := newEnv(t)
	e.helpdesk()
	ctx := context.Background()
	owner, p := e.login(e.addUser("ayse", core.RoleOwner)), e.addUser("can", "role_small")
	c := e.login(p)
	made := c.want(200, "", "POST", "/me/tokens", obj{"name": "ci", "days": 30}).body
	who := func(c *client) *core.Principal {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/v1/apps", nil)
		if c.bearer != "" {
			r.Header.Set("Authorization", "Bearer "+c.bearer)
		} else {
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: c.cookie})
		}
		p, err := e.s.Authenticate(r, "192.0.2.1")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	browser, program, boss := who(c), who(&client{e: e, bearer: made["token"].(string)}), who(owner)
	check := func(what string, wantBrowser, wantProgram bool) {
		t.Helper()
		if b, p := e.s.Still(ctx, browser), e.s.Still(ctx, program); b != wantBrowser || p != wantProgram {
			t.Errorf("%s: browser %v, program %v, want %v and %v", what, b, p, wantBrowser, wantProgram)
		}
	}
	small := obj{"name": "Small", "description": "", "caps": []string{"monitoring.view"}, "grants": []obj{grant("app", "app_1", "use")}}
	change := func(key string, value any) {
		body := obj{}
		for k, v := range small {
			body[k] = v
		}
		if key != "" {
			body[key] = value
		}
		owner.want(200, "", "PUT", "/roles/role_small", body)
	}

	check("nothing changed", true, true)
	if !e.s.Still(ctx, boss) {
		t.Error("the owner lost something")
	}
	e.clock.add(time.Hour)
	seen := `SELECT last_seen_at FROM sessions WHERE user_id = 'can'`
	before := e.scan(seen)
	check("an hour later", true, true)
	if e.scan(seen) != before {
		t.Error("asking kept the session alive")
	}
	owner.want(200, "", "POST", "/auth/confirm", obj{"password": goodPassword})
	change("description", "Only the words are new")
	check("another description", true, true)
	change("grants", []obj{grant("app", "app_1", "view")})
	check("a lower level", false, false)
	change("caps", []string{})
	check("one right less", false, false)
	change("", nil)
	check("as before", true, true)
	owner.want(200, "", "PATCH", "/users/can", obj{"roleId": "viewer"})
	check("another role", false, false)
	owner.want(200, "", "PATCH", "/users/can", obj{"roleId": "role_small"})
	check("the old role again", true, true)

	set := func(who string) {
		s := *e.s.settings.Load()
		s.RequireTwoFactor = who
		e.s.settings.Store(&s)
	}
	set(twoFactorEveryone)
	check("2FA became a must", false, false)
	set(twoFactorOff)
	e.exec(`UPDATE users SET disabled = 1 WHERE id = 'can'`)
	check("disabled", false, false)
	e.exec(`UPDATE users SET disabled = 0 WHERE id = 'can'`)
	e.exec(`DELETE FROM sessions WHERE user_id = 'can'`)
	check("signed out", false, true)
	e.clock.add(30 * 24 * time.Hour)
	check("token expired", false, false)
	e.exec(`DELETE FROM users WHERE id = 'can'`)
	check("deleted", false, false)
	if e.s.Still(ctx, boss) {
		t.Error("an expired session still counts")
	}
}

// The whole way through httpx.
func TestHeldRequestIsRefusedByHTTPX(t *testing.T) {
	e := newEnv(t)
	a, b := e.login(e.addUser("a", core.RoleOwner)), e.login(e.addUser("b", core.RoleOwner))
	r := b.held("POST", "/invites", obj{"email": "evil@example.com", "roleId": "owner"}, func() { a.want(200, "", "DELETE", "/users/b", nil) })
	if r.code != 403 || r.errorCode() != "rights_changed" {
		t.Errorf("got %d %s", r.code, r.raw)
	}
}
