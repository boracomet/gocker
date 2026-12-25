package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

func TestSessionLife(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleOwner)
	c := e.login(p)
	seen := func() int64 { return e.scan(`SELECT last_seen_at FROM sessions`) }
	first := seen()
	e.clock.add(30 * time.Second)
	c.want(200, "", "GET", "/me", nil)
	if seen() != first {
		t.Error("last seen is written more than once a minute")
	}
	for range 5 { // used every 10 days, a 14-day session goes on
		e.clock.add(10 * 24 * time.Hour)
		c.want(200, "", "GET", "/me", nil)
	}
	c.want(403, "confirm_required", "PUT", "/settings/security", obj{"requireTwoFactor": "off", "checkBreaches": false, "sessionDays": 5})
	c.want(200, "", "POST", "/auth/confirm", obj{"password": goodPassword})
	c.want(400, "bad_value", "PUT", "/settings/security", obj{"requireTwoFactor": "off", "checkBreaches": false, "sessionDays": 0})
	c.want(200, "", "PUT", "/settings/security", obj{"requireTwoFactor": "off", "checkBreaches": false, "sessionDays": 5})
	if r := c.want(200, "", "GET", "/settings/security", nil); r.body["sessionDays"] != 5.0 || r.body["requireTwoFactor"] != "off" {
		t.Errorf("settings: %s", r.raw)
	}
	e.clock.add(6 * 24 * time.Hour)
	c.want(401, "unauthorized", "GET", "/me", nil)
	if err := e.s.cleanUp(context.Background()); err != nil || e.scan(`SELECT count(*) FROM sessions`) != 0 {
		t.Errorf("expired session kept: %v", err)
	}
	if again, err := New(e.s.opt); err != nil || again.settings.Load().SessionDays != 5 {
		t.Errorf("setting not kept: %v", err)
	}
}

func TestConfirm(t *testing.T) {
	e := newEnv(t)
	c := e.login(e.addUser("ayse", core.RoleViewer))
	c.want(200, "", "POST", "/me/2fa/start", nil)
	e.clock.add(confirmFor)
	c.want(403, "confirm_required", "POST", "/me/2fa/start", nil)
	c.want(400, "wrong_password", "POST", "/auth/confirm", obj{"password": "nope"})
	c.want(403, "confirm_required", "POST", "/me/2fa/start", nil)
	c.want(200, "", "POST", "/auth/confirm", obj{"password": goodPassword})
	c.want(200, "", "POST", "/me/2fa/start", nil)
	for range guardConfirm.account.free {
		c.want(400, "wrong_password", "POST", "/auth/confirm", obj{"password": "nope"})
	}
	c.want(429, "too_many_requests", "POST", "/auth/confirm", obj{"password": goodPassword})
}

// The clock of a machine can be wrong for a while. A confirmation from "the future" must not last until then.
func TestConfirmEndsWhenTheClockIsSetBack(t *testing.T) {
	e := newEnv(t)
	e.clock.add(48 * time.Hour)
	c := e.login(e.addUser("ayse", core.RoleOwner))
	e.clock.add(-48 * time.Hour)
	token := obj{"name": "x", "readOnly": false, "days": 0}
	c.want(403, "confirm_required", "POST", "/me/tokens", token)
	e.clock.add(47 * time.Hour)
	c.want(403, "confirm_required", "POST", "/me/tokens", token)
	c.want(200, "", "POST", "/auth/confirm", obj{"password": goodPassword})
	c.want(200, "", "POST", "/me/tokens", token)
}

// Only GET /me renews the cookie, and a page that stays open does not ask for it. The session goes on with every
// request, so the browser must not drop its cookie first.
func TestCookieOutlivesTheSession(t *testing.T) {
	e := newEnv(t)
	c := e.visitor()
	p := e.addUser("ayse", core.RoleOwner)
	set := *e.s.settings.Load()
	set.SessionDays = 1
	e.s.settings.Store(&set)
	r := c.want(200, "", "POST", "/auth/login", obj{"email": p.email, "password": goodPassword})
	var life time.Duration
	for _, k := range (&http.Response{Header: r.header}).Cookies() {
		if k.Name == sessionCookie {
			life = time.Duration(k.MaxAge) * time.Second
		}
	}
	const open = 5 * 24 * time.Hour
	for range 10 {
		e.clock.add(open / 10)
		c.want(200, "", "GET", "/users", nil)
	}
	if life <= open {
		t.Errorf("the browser drops the cookie after %v, the session is still good after %v", life, open)
	}
	e.clock.add(24 * time.Hour)
	c.want(401, "unauthorized", "GET", "/users", nil) // the server alone decides when it ends
}

func TestPasswordChangeEndsOtherSessions(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	c, other := e.login(p), e.login(p)
	const next = "yepyeni Bir 73 cümle"
	r := c.want(400, "wrong_password", "POST", "/me/password", obj{"current": "nope", "password": next})
	if r.body["error"].(obj)["field"] != "current" {
		t.Errorf("wrong field: %s", r.raw)
	}
	c.want(400, "weak_password", "POST", "/me/password", obj{"current": goodPassword, "password": "qwerty12345"})
	c.want(400, "same_password", "POST", "/me/password", obj{"current": goodPassword, "password": goodPassword})
	other.want(200, "", "GET", "/me", nil)
	c.want(200, "", "POST", "/me/password", obj{"current": goodPassword, "password": next})
	c.want(200, "", "GET", "/me", nil)
	other.want(401, "unauthorized", "GET", "/me", nil)
}

func TestSessionList(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	c, other, stranger := e.login(p), e.login(p), e.login(e.addUser("can", core.RoleOwner))
	id := hashToken(stranger.cookie)
	c.want(404, "not_found", "DELETE", "/me/sessions/"+id, nil)
	stranger.want(200, "", "GET", "/me", nil)
	items := c.want(200, "", "GET", "/me/sessions", nil).items()
	current := 0
	for _, i := range items {
		if i.(obj)["current"] == true {
			current++
		}
	}
	if len(items) != 2 || current != 1 {
		t.Errorf("sessions: %v", items)
	}
	c.want(200, "", "POST", "/me/sessions/end-others", nil)
	other.want(401, "unauthorized", "GET", "/me", nil)
	c.want(200, "", "DELETE", "/me/sessions/"+hashToken(c.cookie), nil)
	c.want(401, "unauthorized", "GET", "/me", nil)
}

func TestAPITokens(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleOwner)
	e.addUser("can", core.RoleViewer)
	c := e.login(p)
	c.want(400, "bad_name", "POST", "/me/tokens", obj{"name": " ", "days": 0})
	c.want(400, "bad_value", "POST", "/me/tokens", obj{"name": "ci", "days": -1})
	r := c.want(200, "", "POST", "/me/tokens", obj{"name": "ci", "days": 30})
	if r.body["item"].(obj)["readOnly"] != true || r.str("token")[:4] != "gkr_" {
		t.Errorf("a token must be read-only unless asked otherwise: %s", r.raw)
	}
	if e.scan(`SELECT count(*) FROM api_tokens WHERE token_hash = ?`, r.str("token")) != 0 {
		t.Error("the token is stored in the clear")
	}
	reader := &client{e: e, bearer: r.str("token")}
	reader.want(200, "", "GET", "/me", nil)
	reader.want(200, "", "GET", "/users", nil)
	reader.want(403, "forbidden", "PUT", "/settings/security", obj{})

	r = c.want(200, "", "POST", "/me/tokens", obj{"name": "deploy", "readOnly": false, "days": 0})
	writer := &client{e: e, bearer: r.str("token")}
	// The person confirmed their password a moment ago; that must not help the token.
	for _, route := range [][2]string{
		{"POST", "/me/tokens"}, {"GET", "/me/tokens"}, {"POST", "/me/2fa/start"}, {"POST", "/me/2fa/disable"}, {"POST", "/me/password"}, {"PATCH", "/me"},
		{"POST", "/auth/confirm"}, {"GET", "/me/sessions"}, {"POST", "/me/sessions/end-others"}, {"PATCH", "/users/can"}, {"DELETE", "/users/can"}, {"POST", "/users/can/reset-2fa"},
		{"POST", "/invites"}, {"POST", "/roles"}, {"PUT", "/roles/x"}, {"DELETE", "/roles/x"}, {"PUT", "/settings/security"},
	} {
		writer.want(403, "token_not_allowed", route[0], route[1], obj{})
	}
	e.clock.add(10 * 24 * time.Hour)
	c.want(200, "", "GET", "/me", nil)
	e.clock.add(12 * 24 * time.Hour)
	c.want(200, "", "GET", "/me", nil)
	e.clock.add(9 * 24 * time.Hour)
	reader.want(401, "unauthorized", "GET", "/me", nil)
	writer.want(200, "", "GET", "/me", nil)
	e.exec(`UPDATE users SET disabled = 1 WHERE id = 'ayse'`)
	writer.want(401, "unauthorized", "GET", "/me", nil)
	// The session row is still there; it must not count either.
	c.want(401, "unauthorized", "GET", "/me", nil)
}

func TestTwoFactorCanBeRequired(t *testing.T) {
	e := newEnv(t)
	owner, viewer := e.login(e.addUser("ayse", core.RoleOwner)), e.login(e.addUser("can", core.RoleViewer))
	token := &client{e: e, bearer: owner.want(200, "", "POST", "/me/tokens", obj{"name": "ci", "days": 0}).str("token")}
	set := func(who string) {
		owner.want(200, "", "PUT", "/settings/security", obj{"requireTwoFactor": who, "checkBreaches": false, "sessionDays": 14})
	}
	owner.want(400, "bad_value", "PUT", "/settings/security", obj{"requireTwoFactor": "some", "checkBreaches": false, "sessionDays": 14})
	set("admins")
	viewer.want(200, "", "GET", "/me/sessions", nil)
	owner.want(403, "two_factor_required", "GET", "/users", nil)
	owner.want(403, "two_factor_required", "GET", "/settings/security", nil)
	owner.want(403, "two_factor_required", "POST", "/me/tokens", obj{"name": "x", "days": 0})
	token.want(403, "two_factor_required", "GET", "/users", nil)
	if u := owner.want(200, "", "GET", "/me", nil).body["user"].(obj); u["mustEnableTwoFactor"] != true {
		t.Errorf("me: %v", u)
	}
	owner.want(200, "", "POST", "/auth/confirm", obj{"password": goodPassword})
	e.enroll(owner)
	owner.want(200, "", "GET", "/users", nil)
	if u := owner.want(200, "", "GET", "/me", nil).body["user"].(obj); u["mustEnableTwoFactor"] != false || u["twoFactor"] != true {
		t.Errorf("me: %v", u)
	}
	set("everyone")
	viewer.want(403, "two_factor_required", "GET", "/me/sessions", nil)
	viewer.want(200, "", "POST", "/auth/logout", nil)
}

func TestMe(t *testing.T) {
	e := newEnv(t)
	c := e.login(e.addUser("ayse", core.RoleDeveloper))
	r := c.want(200, "", "GET", "/me", nil)
	from := r.body["canCreateFrom"].(obj)
	if from["git"] != true || from["image"] != true || from["process"] != false || r.str("os") == "" || r.str("version") == "" {
		t.Errorf("me: %s", r.raw)
	}
	if r.header.Get("Set-Cookie") == "" {
		t.Error("the cookie is not extended together with the session")
	}
	c.want(400, "bad_locale", "PATCH", "/me", obj{"locale": "xx"})
	u := c.want(200, "", "PATCH", "/me", obj{"locale": "tr-TR", "name": " Ayşe "}).body["user"].(obj)
	if u["locale"] != "tr" || u["name"] != "Ayşe" {
		t.Errorf("me: %v", u)
	}
	viewer := e.login(e.addUser("can", core.RoleViewer))
	if from := viewer.want(200, "", "GET", "/me", nil).body["canCreateFrom"].(obj); from["git"] != false || from["template"] != false {
		t.Errorf("a viewer may create: %v", from)
	}
}

func TestAuditList(t *testing.T) {
	e := newEnv(t)
	owner, viewer := e.login(e.addUser("ayse", core.RoleOwner)), e.login(e.addUser("can", core.RoleViewer))
	viewer.want(403, "forbidden", "GET", "/audit", nil)
	for _, name := range []string{"a", "b", "c"} {
		owner.want(200, "", "PATCH", "/me", obj{"name": name})
	}
	page := owner.want(200, "", "GET", "/audit?limit=2", nil).items()
	if len(page) != 2 || page[0].(obj)["detail"].(obj)["name"] != "c" || page[0].(obj)["userEmail"] != "ayse@example.com" {
		t.Fatalf("first page: %v", page)
	}
	next := owner.want(200, "", "GET", "/audit?limit=2&before="+page[1].(obj)["id"].(string), nil).items()
	if len(next) != 2 || next[0].(obj)["detail"].(obj)["name"] != "a" {
		t.Errorf("second page: %v", next)
	}
	owner.want(400, "bad_value", "GET", "/audit?limit=100000", nil)
	owner.want(400, "bad_value", "GET", "/audit?before=x", nil)
}

func TestTokenListBelongsToItsOwner(t *testing.T) {
	e := newEnv(t)
	c, other := e.login(e.addUser("ayse", core.RoleViewer)), e.login(e.addUser("can", core.RoleOwner))
	r := c.want(200, "", "POST", "/me/tokens", obj{"name": "ci", "days": 0})
	id := r.body["item"].(obj)["id"].(string)
	if n := len(other.want(200, "", "GET", "/me/tokens", nil).items()); n != 0 {
		t.Errorf("somebody else sees %d tokens", n)
	}
	other.want(404, "not_found", "DELETE", "/me/tokens/"+id, nil)
	list := c.want(200, "", "GET", "/me/tokens", nil)
	if len(list.items()) != 1 || strings.Contains(list.raw, r.str("token")) {
		t.Errorf("tokens: %s", list.raw)
	}
	c.want(200, "", "DELETE", "/me/tokens/"+id, nil)
	(&client{e: e, bearer: r.str("token")}).want(401, "unauthorized", "GET", "/me", nil)
}

func TestAdministratorResetsTwoFactor(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("can", core.RoleViewer)
	owner, c := e.login(e.addUser("ayse", core.RoleOwner)), e.login(p)
	owner.want(409, "two_factor_off", "POST", "/users/can/reset-2fa", nil)
	e.enroll(c)
	told := e.post.count(core.EventAccountChanged)
	owner.want(200, "", "POST", "/users/can/reset-2fa", nil)
	if e.post.count(core.EventAccountChanged) != told+1 {
		t.Error("the person was not told")
	}
	e.login(p)
	e.clock.add(confirmFor)
	owner.want(403, "confirm_required", "POST", "/users/can/reset-2fa", nil)
	owner.want(403, "confirm_required", "DELETE", "/users/can", nil)
}

func TestResetDeletesTokens(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleOwner)
	other := e.login(e.addUser("can", core.RoleViewer))
	newToken := func(c *client, name string) *client {
		r := c.want(200, "", "POST", "/me/tokens", obj{"name": name, "readOnly": false, "days": 0})
		return &client{e: e, bearer: r.str("token")}
	}
	theirs := newToken(other, "ci")
	last := func() core.Event { return e.post.events[len(e.post.events)-1] }

	// An ordinary change keeps the programs running, but says which ones can still get in.
	c := e.login(p)
	token := newToken(c, "nightly")
	c.want(200, "", "POST", "/me/password", obj{"current": goodPassword, "password": "yepyeni Bir 73 cümle"})
	token.want(200, "", "GET", "/users", nil)
	if b := last().Body; !strings.Contains(b.EN, `"nightly"`) || !strings.Contains(b.TR, `"nightly"`) {
		t.Errorf("the message does not name the token: %s", b.EN)
	}

	if _, err := e.s.ResetPassword(context.Background(), p.email); err != nil {
		t.Fatal(err)
	}
	token.want(401, "unauthorized", "GET", "/users", nil)
	if b := last().Body; !strings.Contains(b.EN, "API tokens were deleted") || !strings.Contains(b.TR, "API anahtarlarınız da silindi") {
		t.Errorf("the message does not say that tokens are gone: %s", b.EN)
	}

	e.exec(`UPDATE users SET password_hash = ?`, goodHash())
	token = newToken(e.login(p), "again")
	if err := e.s.sendReset(context.Background(), p.email); err != nil {
		t.Fatal(err)
	}
	link := e.post.mails[len(e.post.mails)-1].Link
	e.visitor().want(200, "", "POST", "/auth/reset", obj{"token": link[strings.LastIndex(link, "/")+1:], "password": "bambaşka Bir 91 cümle"})
	token.want(401, "unauthorized", "GET", "/users", nil)
	theirs.want(200, "", "GET", "/me", nil)
}

func TestAuditListStaysBounded(t *testing.T) {
	e := newEnv(t)
	owner, c := e.login(e.addUser("ayse", core.RoleOwner)), e.login(e.addUser("can", core.RoleViewer))
	owner.want(200, "", "PATCH", "/me", obj{"name": "Real entry"})
	rows := func(where string) int64 { return e.scan(`SELECT count(*) FROM audit_log WHERE ` + where) }

	before := rows("1 = 1")
	c.want(200, "", "PATCH", "/me", obj{"name": "Person can", "locale": "en"}) // the values it has already
	if n := rows("1 = 1"); n != before {
		t.Errorf("%d entries for a change that changed nothing", n-before)
	}
	for i := range 200 {
		c.do("PATCH", "/me", obj{"name": string(rune('a' + i%20))})
	}
	c.want(429, "too_many_requests", "PATCH", "/me", obj{"name": "x"})
	if n := rows("user_id = 'can'"); n > 60 {
		t.Errorf("%d entries from one person in a moment", n)
	}

	// One noisy person pushes out their own entries only.
	e.exec(`INSERT INTO audit_log (at, user_id, user_email, ip, action, target_kind, target_id)
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?) SELECT ?, 'can', '', '', 'noise', '', '' FROM n`, maxAuditRows+500, e.clock.now().UnixMilli())
	clean := func() {
		t.Helper()
		if err := e.s.cleanUp(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	clean()
	if can, real := rows("user_id = 'can'"), rows("detail LIKE '%Real entry%'"); can != maxAuditRows || real != 1 {
		t.Errorf("%d noisy entries and %d real ones left", can, real)
	}
	e.clock.add(rememberSeen + time.Hour)
	clean()
	if rows("detail LIKE '%Real entry%'") != 1 {
		t.Error("an entry of the last months was removed")
	}
	e.clock.add(auditLife)
	clean()
	if n := rows("1 = 1"); n != 0 {
		t.Errorf("%d old entries kept", n)
	}
}

func TestPublicPanelNeedsTwoFactorForAdmins(t *testing.T) {
	e := newEnv(t)
	public := false
	e.s.opt.Public = func() bool { return public }
	owner, viewer := e.login(e.addUser("ayse", core.RoleOwner)), e.login(e.addUser("can", core.RoleViewer))
	owner.want(200, "", "GET", "/users", nil)
	public = true
	owner.want(403, "two_factor_required", "GET", "/users", nil)
	viewer.want(200, "", "GET", "/me/sessions", nil)
	if u := owner.want(200, "", "GET", "/me", nil).body["user"].(obj); u["mustEnableTwoFactor"] != true {
		t.Errorf("me: %v", u)
	}
	e.enroll(owner)
	owner.want(200, "", "GET", "/users", nil)
}

func TestLocalToken(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.s.LocalToken(ctx, "gocker laptop"); !errors.Is(err, errNoOwner) {
		t.Errorf("a token without an owner: %v", err)
	}
	e.addUser("admin", core.RoleAdmin)
	e.addUser("first", core.RoleOwner)
	e.addUser("second", core.RoleOwner)
	e.exec(`UPDATE users SET disabled = 1 WHERE id = 'first'`)
	token, err := e.s.LocalToken(ctx, "gocker "+strings.Repeat("long-host-name.", 10))
	if err != nil {
		t.Fatal(err)
	}
	c := &client{e: e, bearer: token}
	if u := c.want(200, "", "GET", "/me", nil).body["user"].(obj); u["id"] != "second" {
		t.Errorf("made for %v", u["id"])
	}
	if e.scan(`SELECT read_only FROM api_tokens`) != 0 || e.scan(`SELECT count(*) FROM audit_log WHERE action = 'token.create'`) != 1 {
		t.Error("it must be able to change things and leave a trace")
	}
	if days := time.UnixMilli(e.scan(`SELECT expires_at FROM api_tokens`)).Sub(e.clock.now()).Hours() / 24; days < 364 || days > 366 {
		t.Errorf("valid for %.0f days, want a year", days)
	}
}

// Every "gocker login" makes a token; without this the 51st would fail.
func TestLocalTokenReplacesItsPredecessor(t *testing.T) {
	e := newEnv(t)
	e.addUser("ayse", core.RoleOwner)
	other := e.login(e.addUser("can", core.RoleViewer))
	theirs := &client{e: e, bearer: other.want(200, "", "POST", "/me/tokens", obj{"name": "gocker laptop", "days": 0}).str("token")}
	login := func(name string) *client {
		t.Helper()
		token, err := e.s.LocalToken(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		return &client{e: e, bearer: token}
	}
	desk, first := login("gocker desk"), login("gocker laptop")
	last := first
	for range maxTokens {
		last = login("gocker laptop")
	}
	first.want(401, "unauthorized", "GET", "/me", nil)
	for _, c := range []*client{last, desk, theirs} {
		c.want(200, "", "GET", "/me", nil)
	}
	if n := e.scan(`SELECT count(*) FROM api_tokens WHERE user_id = 'ayse'`); n != 2 {
		t.Errorf("%d tokens, want 2", n)
	}
}

// A key for some apps is worth nothing anywhere else, whoever made it.
func TestTokenForSomeApps(t *testing.T) {
	e := newEnv(t)
	for _, id := range []string{"app_blog", "app_shop", "app_api"} {
		if err := e.s.store.CreateApp(t.Context(), core.App{ID: id, Slug: id[4:], Name: id[4:], Source: core.SourceImage, Driver: core.DriverDocker, CreatedBy: "ayse"}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	app := func(id string) core.App {
		a, err := e.s.store.App(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	owner := e.login(e.addUser("ayse", core.RoleOwner))
	for _, body := range []obj{
		{"apps": []string{}, "level": "use"}, {"apps": []string{"app_gone"}, "level": "use"}, {"apps": []string{"app_blog", "app_blog"}, "level": "use"}, {"level": "use"},
	} {
		body["name"] = "x"
		owner.want(400, "bad_apps", "POST", "/me/tokens", body)
	}
	owner.want(400, "bad_level", "POST", "/me/tokens", obj{"name": "x", "apps": []string{"app_blog"}})
	owner.want(400, "bad_level", "POST", "/me/tokens", obj{"name": "x", "apps": []string{"app_blog"}, "level": "everything"})
	owner.want(400, "bad_level", "POST", "/me/tokens", obj{"name": "x", "apps": []string{"app_blog"}, "level": "manage", "full": true})

	who := func(token string) *core.Principal {
		t.Helper()
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		p, err := e.s.Authenticate(r, "10.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	r := owner.want(200, "", "POST", "/me/tokens", obj{"name": "ci", "apps": []string{"app_blog", "app_shop"}, "level": "use"})
	p := who(r.str("token"))
	if p.LevelOn(app("app_blog")) != core.LevelUse || p.LevelOn(app("app_shop")) != core.LevelUse || p.LevelOn(app("app_api")) != core.LevelNone || p.RepoLevel("repo_1") != core.LevelNone {
		t.Errorf("levels: %+v", p)
	}
	if p.IsOwner() || p.ReadOnly || len(p.Caps) != 0 || p.Can(core.CapAppsCreate) || !e.s.Still(t.Context(), p) {
		t.Errorf("it kept rights of the owner: %+v", p)
	}
	ci := &client{e: e, bearer: r.str("token")}
	ci.want(200, "", "GET", "/me", nil)
	for _, route := range [][2]string{{"GET", "/users"}, {"GET", "/audit"}, {"GET", "/settings/security"}, {"GET", "/settings/oidc"}, {"DELETE", "/settings/oidc"}} {
		ci.want(403, "forbidden", route[0], route[1], nil)
	}
	ci.want(403, "token_not_allowed", "GET", "/me/tokens", nil)
	r = owner.want(200, "", "POST", "/me/tokens", obj{"name": "look", "apps": []string{"app_api"}, "level": "view", "readOnly": false})
	if p := who(r.str("token")); !p.ReadOnly || p.LevelOn(app("app_api")) != core.LevelView {
		t.Errorf("%+v", p)
	}

	// Never more than its person has, also when they have less later. An app that is gone takes its right along.
	can := e.login(e.addUser("can", core.RoleDeveloper))
	most := can.want(200, "", "POST", "/me/tokens", obj{"name": "all", "apps": []string{"app_blog"}, "level": "manage"}).str("token")
	before := who(most)
	if before.LevelOn(app("app_blog")) != core.LevelUse {
		t.Errorf("more than its person: %+v", before)
	}
	e.exec(`UPDATE users SET role_id = 'viewer' WHERE id = 'can'`)
	if p := who(most); p.LevelOn(app("app_blog")) != core.LevelView || e.s.Still(t.Context(), before) {
		t.Errorf("the role changed, the key did not: %+v", p)
	}
	e.exec(`DELETE FROM apps WHERE id = 'app_blog'`)
	if p := who(most); len(p.Grants) != 0 || len(p.Caps) != 0 {
		t.Errorf("%+v", p)
	}
	list := owner.want(200, "", "GET", "/me/tokens", nil).items()
	for _, x := range list {
		if x := x.(obj); x["name"] == "ci" && (x["limited"] != true || x["level"] != "use" || len(x["apps"].([]any)) != 1) {
			t.Errorf("%v", x)
		}
	}
}

// guarded is a part of the panel that asks for the password.
type guarded struct{}

func (guarded) Routes(_, api *gin.RouterGroup) {
	api.POST("/confirmed", RequireConfirm(), func(c *gin.Context) { httpx.OK(c, nil) })
	api.POST("/person", RequirePerson(), func(c *gin.Context) { httpx.OK(c, nil) })
}

// Only a key with full rights may do what needs the password, and no key can touch accounts or keys.
func TestFullToken(t *testing.T) {
	e := newEnv(t)
	e.h = httpx.New(httpx.Options{Auth: e.s, Modules: []httpx.Module{e.s, guarded{}}})
	owner := e.login(e.addUser("ayse", core.RoleOwner))
	e.addUser("can", core.RoleViewer)
	make := func(in obj) (*client, obj) {
		in["name"], in["days"] = "claude", 0
		r := owner.want(200, "", "POST", "/me/tokens", in)
		return &client{e: e, bearer: r.str("token")}, r.body["item"].(obj)
	}
	look, item := make(obj{})
	if item["readOnly"] != true || item["full"] != false {
		t.Errorf("a key without a choice: %v", item)
	}
	work, _ := make(obj{"readOnly": false})
	full, item := make(obj{"full": true})
	if item["readOnly"] != false || item["full"] != true {
		t.Errorf("%v", item)
	}
	for name, x := range map[string]struct {
		c    *client
		code int
		want string
	}{"look": {look, 403, "forbidden"}, "work": {work, 403, "token_not_allowed"}, "full": {full, 200, ""}} {
		x.c.want(x.code, x.want, "POST", "/confirmed", obj{})
		x.c.want(403, map[bool]string{true: "forbidden", false: "token_not_allowed"}[name == "look"], "POST", "/person", obj{})
		if name == "look" {
			continue
		}
		for _, r := range [][2]string{{"POST", "/me/tokens"}, {"POST", "/me/password"}, {"POST", "/invites"}, {"DELETE", "/users/can"}, {"PUT", "/settings/oidc"}, {"PUT", "/settings/security"}} {
			x.c.want(403, "token_not_allowed", r[0], r[1], obj{})
		}
	}
	owner.want(200, "", "POST", "/person", obj{})
	e.clock.add(confirmFor)
	owner.want(403, "confirm_required", "POST", "/person", obj{})
	owner.want(403, "confirm_required", "POST", "/me/tokens", obj{"name": "late", "full": true, "days": 0})
}
