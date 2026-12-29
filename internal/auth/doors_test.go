package auth

import (
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// An invitation is a promise of a role. It must not get lost because somebody takes the other door.
func TestInvitedAtTheProvider(t *testing.T) {
	e, p := newEnv(t), newIDP(t)
	owner := e.rules(p, obj{"domains": []string{"example.com"}})
	invite := func(email, role string) {
		t.Helper()
		owner.want(200, "", "POST", "/invites", obj{"email": email, "roleId": role})
	}
	invite("dev@example.com", core.RoleDeveloper)
	invite("guest@elsewhere.test", core.RoleAdmin) // nobody else from there is welcome
	for i, email := range []string{"dev@example.com", "guest@elsewhere.test"} {
		if r := e.visitor().through(p, string(rune('a'+i)), email, nil); r.code != 200 {
			t.Fatalf("%s: %s", email, r.raw)
		}
		if got, want := e.roleOf(email), []string{core.RoleDeveloper, core.RoleAdmin}[i]; got != want {
			t.Errorf("%s became %s, invited as %s", email, got, want)
		}
	}
	if e.scan(`SELECT count(*) FROM invites WHERE accepted_at = 0`) != 0 {
		t.Error("an invitation is still open")
	}

	// The provider makes no owner, and does not throw the invitation of one away either.
	invite("chief@example.com", core.RoleOwner)
	if r := e.visitor().through(p, "c", "chief@example.com", nil); r.errorCode() != "invited_owner" {
		t.Errorf("%s", r.raw)
	}
	dir := e.visitor()
	dir.bearer = owner.want(200, "", "POST", "/settings/oidc/scim", nil).str("key")
	if r := dir.do("POST", "/scim/v2/Users", obj{"userName": "chief@example.com"}); r.code != 409 {
		t.Errorf("%d %s", r.code, r.raw)
	}
	if e.scan(`SELECT count(*) FROM invites WHERE accepted_at = 0`) != 1 {
		t.Error("the invitation of an owner is gone")
	}
	invite("ops@example.com", core.RoleDeveloper)
	if r := dir.do("POST", "/scim/v2/Users", obj{"userName": "ops@example.com"}); r.code != 201 || e.roleOf("ops@example.com") != core.RoleDeveloper {
		t.Errorf("%d %s", r.code, r.raw)
	}

	// An invitation that no longer counts brings nobody in.
	invite("late@elsewhere.test", core.RoleAdmin)
	e.exec(`UPDATE invites SET expires_at = 1`)
	if r := e.visitor().through(p, "l", "late@elsewhere.test", nil); r.errorCode() != "no_account" {
		t.Errorf("%s", r.raw)
	}
}

func TestDirectoryLeavesAlone(t *testing.T) {
	e, p := newEnv(t), newIDP(t)
	owner := e.rules(p, nil)
	dir := e.visitor()
	dir.bearer = owner.want(200, "", "POST", "/settings/oidc/scim", nil).str("key")
	ada := e.addUser("ada", core.RoleViewer)
	path := "/scim/v2/Users/" + ada.id
	open := func() bool { return e.scan(`SELECT disabled FROM users WHERE id = ?`, ada.id) == 0 }

	// A change without a word about "active" opens and closes nothing.
	dir.do("PUT", path, obj{"userName": ada.email, "active": false})
	if open() {
		t.Fatal("not closed")
	}
	if r := dir.do("PUT", path, obj{"userName": ada.email, "displayName": "Ada"}); r.code != 200 || open() {
		t.Errorf("a new name let somebody in who had left: %s", r.raw)
	}
	dir.do("PUT", path, obj{"userName": ada.email, "active": true})
	if r := dir.do("PATCH", path, obj{"Operations": []obj{{"op": "replace", "path": "active"}}}); r.code != 400 || !open() {
		t.Errorf("closed for nothing: %d %s", r.code, r.raw)
	}

	// Somebody who was made an owner while the account was closed.
	dir.do("DELETE", path, nil)
	owner.want(200, "", "PATCH", "/users/"+ada.id, obj{"roleId": core.RoleOwner})
	if r := dir.do("POST", "/scim/v2/Users", obj{"userName": ada.email}); r.code != 409 || open() {
		t.Errorf("the directory opened the account of an owner: %d %s", r.code, r.raw)
	}

	// The key belongs to the directory of this provider, not to that of the next one.
	next := newIDP(t)
	owner.want(200, "", "PUT", "/settings/oidc", obj{"issuer": next.srv.URL, "clientId": testClient, "clientSecret": testSecret})
	if r := dir.do("GET", "/scim/v2/Users", nil); r.code != 401 {
		t.Errorf("the old directory still gets in: %d", r.code)
	}
}

func TestLinkWithoutPassword(t *testing.T) {
	e, p := newEnv(t), newIDP(t)
	owner := e.rules(p, nil)
	dir, v := e.visitor(), e.visitor()
	dir.bearer = owner.want(200, "", "POST", "/settings/oidc/scim", nil).str("key")
	dir.do("POST", "/scim/v2/Users", obj{"userName": "new@example.com"})
	if r := v.through(p, "1", "new@example.com", nil); r.code != 200 {
		t.Fatal(r.raw)
	}
	e.s.finishJobs()
	for range cap(e.s.jobs) {
		<-e.s.jobs
	}
	for _, m := range e.post.mails {
		if strings.Contains(m.Body.In("en"), "Your password still works") {
			t.Error("a mail speaks of a password that does not exist")
		}
	}
	if v.want(200, "", "GET", "/me/oidc", nil).body["onlyWay"] != true {
		t.Error("the page offers to take away the only way in")
	}
	v.confirmAtProvider(p, "1", "new@example.com")
	v.want(409, "no_password", "DELETE", "/me/oidc", nil)
	if e.scan(`SELECT count(*) FROM user_identities`) != 1 {
		t.Error("the only way in is gone")
	}
}

// At some providers an account outlives the job: whoever once proved an address keeps it.
func TestDomainAtOpenProviders(t *testing.T) {
	who := identity{issuer: "https://gitlab.com", email: "ada@example.com", verified: true}
	if who.domain() != "" {
		t.Error("an account that everybody can have speaks for the company")
	}
	for issuer, want := range map[string][2]bool{"https://gitlab.com": {false, false}, google: {true, false}, "https://id.example.com": {true, true}} {
		for i, set := range []providerSettings{{Issuer: issuer, Domains: []string{"example.com"}}, {Issuer: issuer, Trusted: true}} {
			if err := set.fits(); (err == nil) != want[i] {
				t.Errorf("%s, %d: %v", issuer, i, err)
			}
		}
	}
}
