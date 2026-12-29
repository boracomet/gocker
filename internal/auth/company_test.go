package auth

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// rules changes what the provider may decide.
func (e *env) rules(p *idp, change obj) *client {
	e.Helper()
	e.useProvider(p)
	owner := e.login(person{email: "boss@example.com"})
	body := obj{"issuer": p.srv.URL, "clientId": testClient, "name": "Work"}
	for k, v := range change {
		body[k] = v
	}
	owner.want(200, "", "PUT", "/settings/oidc", body)
	return owner
}

func (e *env) roleOf(email string) string {
	e.Helper()
	p, err := personByEmail(context.Background(), e.s.store.DB, email)
	if err != nil {
		e.Fatal(err)
	}
	return p.roleID
}

func TestProviderMakesAccounts(t *testing.T) {
	e, p := newEnv(t), newIDP(t)
	e.rules(p, obj{"domains": []string{" @Example.com "}, "role": core.RoleDeveloper})
	v := e.visitor()
	if r := v.through(p, "n1", "New@Example.com", func(obj) { p.claims["name"], p.claims["locale"] = "Neva Yeni", "tr-TR" }); r.code != 200 {
		t.Fatalf("no account was made: %s", r.raw)
	}
	me, _ := v.want(200, "", "GET", "/me", nil).body["user"].(map[string]any)
	if me["email"] != "new@example.com" || me["name"] != "Neva Yeni" || me["locale"] != "tr" || me["roleId"] != core.RoleDeveloper || me["hasPassword"] != false {
		t.Errorf("made as %v", me)
	}
	if e.scan(`SELECT count(*) FROM audit_log WHERE action = 'user.create'`) != 1 {
		t.Error("nothing was written down")
	}
	for name, change := range map[string]func(obj){
		"another domain": func(obj) { p.claims["email"] = "x@evil.test" },
		"a longer one":   func(obj) { p.claims["email"] = "x@notexample.com" },
	} {
		if r := e.visitor().through(p, "s-"+name, "", change); r.errorCode() != "no_account" {
			t.Errorf("%s: %s", name, r.raw)
		}
	}
	for name, change := range map[string]func(obj){
		"not proven": func(obj) { p.claims["email_verified"] = false },
		"unsaid":     func(obj) { delete(p.claims, "email_verified") },
	} {
		if r := e.visitor().through(p, "s-"+name, "x@example.com", change); r.errorCode() != "email_not_verified" {
			t.Errorf("%s: %s", name, r.raw)
		}
	}
	// No password fits an account that has none.
	for _, word := range []string{"", goodPassword} {
		e.visitor().want(400, "bad_credentials", "POST", "/auth/login", obj{"email": "new@example.com", "password": word})
	}
}

func TestProviderRoles(t *testing.T) {
	e, p := newEnv(t), newIDP(t)
	owner := e.rules(p, obj{"groups": []obj{{"group": "/ops", "role": core.RoleAdmin}, {"group": "devs", "role": core.RoleDeveloper}}})
	in := func(subject, email string, groups any) {
		t.Helper()
		e.s.limit.reset(guardProvider.ip, "192.0.2.1")
		if r := e.visitor().through(p, subject, email, func(obj) { p.claims["groups"] = groups }); r.code != 200 {
			t.Fatalf("%s: %s", email, r.raw)
		}
	}
	is := func(email, want string) {
		t.Helper()
		if got := e.roleOf(email); got != want {
			t.Errorf("%s is %s, want %s", email, got, want)
		}
	}
	in("1", "new@elsewhere.test", []string{"devs", "/ops"}) // the first line of the table counts, and a group is welcome from anywhere
	is("new@elsewhere.test", core.RoleAdmin)
	in("1", "new@elsewhere.test", "devs")
	is("new@elsewhere.test", core.RoleDeveloper)
	// Too many groups for the token say nothing about this person.
	if r := e.visitor().through(p, "1", "new@elsewhere.test", func(obj) { p.claims["_claim_names"] = obj{"groups": "src1"} }); r.code != 200 {
		t.Fatal(r.raw)
	}
	is("new@elsewhere.test", core.RoleDeveloper)
	in("1", "new@elsewhere.test", nil)
	is("new@elsewhere.test", core.RoleViewer)

	// A role chosen by hand stays while no group says otherwise.
	ada := e.addUser("ada", core.RoleDeveloper)
	in("2", ada.email, []string{"others"})
	is(ada.email, core.RoleDeveloper)

	// Owners stand outside of it, and none is made.
	in("3", "boss@example.com", []string{"devs"})
	is("boss@example.com", core.RoleOwner)
	for body, code := range map[string]obj{
		"only_owner":   {"groups": []obj{{"group": "x", "role": core.RoleOwner}}},
		"unknown_role": {"role": "role_gone"},
		"everybody":    {"domains": []string{"gmail.com"}},
		"bad_domain":   {"domains": []string{"a b"}},
		"bad_groups":   {"groups": []obj{{"group": " ", "role": core.RoleViewer}}},
	} {
		req := obj{"issuer": p.srv.URL, "clientId": testClient}
		for k, v := range code {
			req[k] = v
		}
		owner.want(400, body, "PUT", "/settings/oidc", req)
	}
	owner.want(400, "only_owner", "PUT", "/settings/oidc", obj{"issuer": p.srv.URL, "clientId": testClient, "role": core.RoleOwner})
	if n := len(owner.want(200, "", "GET", "/settings/oidc", nil).body["groups"].([]any)); n != 2 {
		t.Errorf("%d groups left", n)
	}

	// A role the provider gives cannot be deleted, and somebody without a password is made no owner.
	role := owner.want(200, "", "POST", "/roles", obj{"name": "Web", "description": "", "caps": []string{}, "grants": []obj{}}).body["item"].(map[string]any)["id"].(string)
	owner.want(200, "", "PUT", "/settings/oidc", obj{"issuer": p.srv.URL, "clientId": testClient, "groups": []obj{{"group": "web", "role": role}}})
	owner.want(409, "role_in_use", "DELETE", "/roles/"+role, nil)
	made, err := personByEmail(context.Background(), e.s.store.DB, "new@elsewhere.test")
	if err != nil {
		t.Fatal(err)
	}
	owner.want(409, "no_password", "PATCH", "/users/"+made.id, obj{"roleId": core.RoleOwner})
}

// Entra ID does not say whether an address is proven, so the owner may say it for the whole provider.
func TestProviderTrusted(t *testing.T) {
	e, p := newEnv(t), newIDP(t)
	ada := e.addUser("ada", core.RoleAdmin)
	unsaid := func(obj) { delete(p.claims, "email_verified") }
	e.rules(p, nil)
	if r := e.visitor().through(p, "0", ada.email, unsaid); r.errorCode() != "email_not_verified" {
		t.Fatalf("%s", r.raw)
	}
	if r := e.visitor().through(p, "0", ada.email, func(b obj) { unsaid(b); p.claims["xms_edov"] = "1" }); r.code != 200 {
		t.Errorf("a proven domain at Entra: %s", r.raw)
	}
	e.exec(`DELETE FROM user_identities`)
	owner := e.login(person{email: "boss@example.com"})
	owner.want(200, "", "PUT", "/settings/oidc", obj{"issuer": p.srv.URL, "clientId": testClient, "trusted": true})
	if r := e.visitor().through(p, "1", ada.email, unsaid); r.code != 200 {
		t.Errorf("trusted: %s", r.raw)
	}
	if r := e.visitor().through(p, "2", "boss@example.com", unsaid); r.errorCode() != "email_not_verified" {
		t.Errorf("whoever writes an address there became an owner: %s", r.raw)
	}
	if r := e.visitor().through(p, "3", ada.email, func(obj) { p.claims["email_verified"] = false }); r.errorCode() != "email_not_verified" {
		t.Errorf("a no of the provider was not heard: %s", r.raw)
	}
}

func TestProviderSessionEnds(t *testing.T) {
	e, p := newEnv(t), newIDP(t)
	e.useProvider(p)
	ada, bob := e.addUser("ada", core.RoleViewer), e.addUser("bob", core.RoleViewer)
	key, _ := e.enroll(e.login(bob))
	e.clock.add(totpPeriod * time.Second)
	v := e.visitor()
	v.through(p, "1", ada.email, nil)
	two := e.visitor()
	r := two.through(p, "2", bob.email, nil)
	two.want(200, "", "POST", "/auth/login/2fa", obj{"ticket": r.str("ticket"), "code": e.code(key)})
	two.want(403, "confirm_required", "POST", "/me/tokens", obj{"name": "x"})
	two.want(200, "", "POST", "/auth/confirm", obj{"password": goodPassword})
	two.want(200, "", "POST", "/me/tokens", obj{"name": "x"})
	byHand := e.login(ada)
	for range 11 {
		e.clock.add(time.Hour)
		v.want(200, "", "GET", "/me", nil)
		two.want(200, "", "GET", "/me", nil)
		byHand.want(200, "", "GET", "/me", nil)
	}
	e.clock.add(time.Hour)
	v.want(401, "unauthorized", "GET", "/me", nil) // however busy they were
	two.want(401, "unauthorized", "GET", "/me", nil)
	byHand.want(200, "", "GET", "/me", nil)
}

func TestOnlyProvider(t *testing.T) {
	e, p := newEnv(t), newIDP(t)
	ada := e.addUser("ada", core.RoleAdmin)
	before, f := e.login(ada), newFinger(t, nil)
	e.login(e.addUser("deniz", core.RoleAdmin)).at(webHost).addFinger(f)
	owner := e.rules(p, obj{"only": true})
	e.visitor().at(webHost).byKey(f, 403, "only_provider")
	before.want(401, "unauthorized", "GET", "/me", nil)
	owner.want(200, "", "GET", "/me", nil)
	e.visitor().want(403, "only_provider", "POST", "/auth/login", obj{"email": ada.email, "password": goodPassword})
	e.visitor().want(400, "bad_credentials", "POST", "/auth/login", obj{"email": ada.email, "password": "wrong"})
	if e.visitor().want(200, "", "GET", "/auth/oidc", nil).body["only"] != true {
		t.Error("the sign-in page is not told")
	}
	e.visitor().want(200, "", "POST", "/auth/forgot", obj{"email": ada.email})
	e.s.finishJobs()
	for range cap(e.s.jobs) {
		<-e.s.jobs
	}
	if len(e.post.mails) != 0 {
		t.Error("a link was sent that leads nowhere")
	}
	// The provider is away for good: an owner still gets in and takes it out.
	p.srv.Close()
	e.login(person{email: "boss@example.com"}).want(200, "", "DELETE", "/settings/oidc", nil)
	e.login(ada)
}

func TestSureWithoutPassword(t *testing.T) {
	e, p := newEnv(t), newIDP(t)
	e.rules(p, obj{"domains": []string{"example.com"}})
	v := e.visitor()
	if r := v.through(p, "1", "new@example.com", func(obj) {
		p.claims["auth_time"] = e.clock.now().Add(-time.Hour).Unix()
	}); r.code != 200 {
		t.Fatal(r.raw)
	}
	v.want(200, "", "GET", "/me", nil)
	v.want(403, "confirm_required", "POST", "/me/tokens", obj{"name": "x"})
	v.want(403, "confirm_required", "POST", "/me/password", obj{"password": goodPassword})
	sure := func(subject string, change func()) reply {
		t.Helper()
		to := v.want(200, "", "POST", "/me/oidc/confirm/start", nil).str("url")
		if !strings.Contains(to, "max_age=") {
			t.Error("the provider is not asked to look again")
		}
		back, now := p.visit(to, subject, "new@example.com"), e.clock.now().Unix()
		p.claims["iat"], p.claims["exp"], p.claims["auth_time"] = now, now+300, now
		if change != nil {
			change()
		}
		return v.do("POST", "/me/oidc/confirm", back)
	}
	if r := sure("2", nil); r.errorCode() != "other_identity" {
		t.Errorf("somebody else confirmed it: %s", r.raw)
	}
	for _, tc := range []struct {
		name   string
		change func()
	}{
		{"missing", func() { delete(p.claims, "auth_time") }},
		{"stale", func() { p.claims["auth_time"] = e.clock.now().Add(-providerMaxAge - time.Second).Unix() }},
		{"future", func() { p.claims["auth_time"] = e.clock.now().Add(clockSlack + time.Minute).Unix() }},
	} {
		if r := sure("1", tc.change); r.errorCode() != "trip_expired" {
			t.Errorf("%s authentication time counts: %s", tc.name, r.raw)
		}
		v.want(403, "confirm_required", "POST", "/me/tokens", obj{"name": "x"})
	}
	if r := sure("1", nil); r.code != 200 {
		t.Fatal(r.raw)
	}
	v.want(200, "", "POST", "/me/password", obj{"password": goodPassword})
	v.want(409, "has_password", "POST", "/me/oidc/confirm/start", nil)
	e.login(person{email: "new@example.com"})
}

func TestVisitors(t *testing.T) {
	e, p := newEnv(t), newIDP(t)
	ctx := context.Background()
	if _, _, _, err := e.s.SendOff(ctx, "https://a.test/back", "n", false); err == nil {
		t.Error("sent off without a provider")
	}
	e.rules(p, nil)
	p.doc = func(d obj) { d["scopes_supported"] = []string{"openid", "groups"} }
	clear(e.s.oidc.known)
	visit := func(groups bool, change func(back obj)) (core.Member, string, error) {
		t.Helper()
		to, state, trip, err := e.s.SendOff(ctx, "https://a.test/back", "app\n/x", groups)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(to, "scope=openid+email+profile+groups") != groups {
			t.Errorf("asks for the wrong things: %s", to)
		}
		back := p.visit(to, "7", "Eve@Example.com")
		back["state"] = state
		if change != nil {
			change(back)
		}
		q := url.Values{}
		for k, v := range back {
			q.Set(k, v.(string))
		}
		return e.s.Welcome(ctx, trip, q)
	}
	m, note, err := visit(true, func(obj) { p.claims["roles"] = []string{"r"}; p.claims["groups"] = "g" })
	if err != nil || note != "app\n/x" || m.ID != "7" || m.Email != "eve@example.com" || m.Domain != "example.com" || strings.Join(m.Groups, ",") != "g,r" || m.World {
		t.Errorf("%+v %q %v", m, note, err)
	}
	if m, _, err := visit(false, func(obj) { p.claims["email_verified"] = false }); err != nil || m.Email != "" || m.Domain != "" {
		t.Errorf("an address nobody checked: %+v %v", m, err)
	}
	if _, _, err := visit(false, func(back obj) { back["state"] = "app.x" }); err == nil {
		t.Error("the answer of another trip counts")
	}
	// A trip to open an app does not open the panel.
	to, state, trip, err := e.s.SendOff(ctx, "http://example.com/api/v1/auth/oidc/callback", "", false)
	if err != nil {
		t.Fatal(err)
	}
	back := p.visit(to, "7", "boss@example.com")
	back["state"] = state
	v := e.visitor()
	v.trip = trip
	v.want(400, "trip_expired", "POST", "/auth/oidc/finish", back)
}

func TestGoogleDomain(t *testing.T) {
	who := identity{issuer: google, email: "ada@example.com", verified: true}
	if who.domain() != "" {
		t.Error("a private account at Google counts as one of the company")
	}
	if who.workspace = true; who.domain() != "example.com" {
		t.Error("an account of the company does not")
	}
	if !openToWorld(google) || openToWorld("https://login.microsoftonline.com/11111111-2222-3333-4444-555555555555/v2.0") || !openToWorld("https://login.microsoftonline.com/9188040d-6c67-4c5b-b112-36a304b66dad/v2.0") {
		t.Error("wrong idea of who can have an account")
	}
}
