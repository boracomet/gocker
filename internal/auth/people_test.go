package auth

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// helpdesk is a custom role that may manage people but little else.
func (e *env) helpdesk() {
	e.exec(`INSERT INTO repos (id, provider, full_name, clone_url, default_branch, created_at) VALUES ('repo_1','git','a/one','https://x/1','main',1), ('repo_2','git','a/two','https://x/2','main',1)`)
	for _, a := range [][3]string{{"app_1", "one", "repo_1"}, {"app_2", "two", "repo_2"}, {"app_3", "three", ""}} {
		e.exec(`INSERT INTO apps (id, slug, name, source, driver, repo_id, created_by, created_at, updated_at) VALUES (?,?,?,'git','docker',NULLIF(?,''),'',1,1)`, a[0], a[1], a[1], a[2])
	}
	e.exec(`INSERT INTO roles (id, name, caps, created_at) VALUES ('role_help','Helpdesk','["users.manage","monitoring.view"]',1), ('role_small','Small','["monitoring.view"]',2)`)
	e.exec(`INSERT INTO role_grants (role_id, kind, target_id, level) VALUES ('role_help','repo','repo_1',2), ('role_help','app','app_3',1), ('role_small','app','app_1',2)`)
}

func TestWhoMayChangeWhom(t *testing.T) {
	e := newEnv(t)
	e.helpdesk()
	people := map[string]*client{}
	for id, role := range map[string]string{"owner": core.RoleOwner, "owner2": core.RoleOwner, "admin": core.RoleAdmin, "admin2": core.RoleAdmin, "help": "role_help", "small": "role_small", "viewer": core.RoleViewer} {
		people[id] = e.login(e.addUser(id, role))
	}
	cases := []struct {
		by, method, path string
		body             any
		status           int
		code             string
	}{
		{"viewer", "GET", "/users", nil, 403, "forbidden"},
		{"viewer", "PATCH", "/users/small", obj{"name": "x"}, 403, "forbidden"},
		{"admin", "PATCH", "/users/owner", obj{"name": "x"}, 403, "only_owner"},
		{"admin", "PATCH", "/users/owner", obj{"disabled": true}, 403, "only_owner"},
		{"admin", "DELETE", "/users/owner", nil, 403, "only_owner"},
		{"admin", "POST", "/users/owner/reset-2fa", nil, 403, "only_owner"},
		{"admin", "PATCH", "/users/viewer", obj{"roleId": "owner"}, 403, "only_owner"},
		{"admin", "POST", "/invites", obj{"email": "x@example.com", "roleId": "owner"}, 403, "only_owner"},
		{"admin", "PATCH", "/users/admin", obj{"roleId": "viewer"}, 403, "own_role"},
		{"admin", "PATCH", "/users/admin", obj{"disabled": true}, 403, "own_account"},
		{"admin", "DELETE", "/users/admin", nil, 403, "own_account"},
		{"admin", "POST", "/users/admin/reset-2fa", nil, 403, "own_account"},
		{"owner", "PATCH", "/users/owner", obj{"roleId": "viewer"}, 403, "own_role"},
		{"owner", "PATCH", "/users/nobody", obj{"name": "x"}, 404, "not_found"},
		{"owner", "PATCH", "/users/viewer", obj{"roleId": "role_nope"}, 400, "unknown_role"},
		{"owner", "PATCH", "/users/viewer", obj{"name": ""}, 400, "bad_name"},
		{"help", "PATCH", "/users/small", obj{"roleId": "admin"}, 403, "more_than_you_have"},
		{"help", "PATCH", "/users/small", obj{"roleId": "viewer"}, 403, "more_than_you_have"}, // viewer sees every app
		{"help", "PATCH", "/users/admin", obj{"disabled": true}, 403, "more_than_you_have"},
		{"help", "DELETE", "/users/viewer", nil, 403, "more_than_you_have"},
		{"help", "PATCH", "/users/help", obj{"roleId": "role_small"}, 403, "own_role"},
		{"help", "POST", "/invites", obj{"email": "x@example.com", "roleId": "admin"}, 403, "more_than_you_have"},
		{"help", "POST", "/invites", obj{"email": "x@example.com", "roleId": "role_small"}, 200, ""},
		{"help", "PATCH", "/users/small", obj{"disabled": true}, 200, ""},
		{"help", "PATCH", "/users/small", obj{"disabled": false}, 200, ""},
		{"owner", "POST", "/invites", obj{"email": "viewer@example.com", "roleId": "viewer"}, 409, "already_member"},
		{"owner", "POST", "/invites", obj{"email": "viewer", "roleId": "viewer"}, 400, "bad_email"},
		{"admin", "PATCH", "/users/admin2", obj{"roleId": "viewer"}, 200, ""},
		{"owner", "PATCH", "/users/owner2", obj{"roleId": "admin"}, 200, ""},
		{"owner", "DELETE", "/users/owner2", nil, 200, ""},
	}
	for _, c := range cases {
		people[c.by].want(c.status, c.code, c.method, c.path, c.body)
	}
}

func TestDisabledAndDemotedAtOnce(t *testing.T) {
	e := newEnv(t)
	owner, admin := e.login(e.addUser("owner", core.RoleOwner)), e.login(e.addUser("admin", core.RoleAdmin))
	admin.want(200, "", "GET", "/users", nil)
	invited := admin.want(200, "", "POST", "/invites", obj{"email": "second@example.com", "roleId": "admin"}).str("link")
	owner.want(200, "", "PATCH", "/users/admin", obj{"roleId": "viewer"})
	admin.want(403, "forbidden", "GET", "/users", nil)
	// The invitation would have brought them back as an administrator.
	e.visitor().want(404, "invite_invalid", "GET", "/auth/invite/"+invited[strings.LastIndex(invited, "/")+1:], nil)
	owner.want(200, "", "PATCH", "/users/admin", obj{"disabled": true})
	admin.want(401, "unauthorized", "GET", "/me", nil)
	owner.want(200, "", "PATCH", "/users/admin", obj{"disabled": false})
	admin.want(401, "unauthorized", "GET", "/me", nil) // old sessions stay closed
}

func TestLastOwnerStays(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.addUser("a", core.RoleOwner), e.addUser("b", core.RoleOwner)
	ca, cb := e.login(a), e.login(b)
	// Both owners remove each other at the same moment.
	var wg sync.WaitGroup
	wg.Go(func() { ca.do("PATCH", "/users/b", obj{"roleId": "viewer"}) })
	wg.Go(func() { cb.do("DELETE", "/users/a", nil) })
	wg.Wait()
	if n := e.scan(`SELECT count(*) FROM users WHERE role_id = 'owner' AND disabled = 0`); n != 1 {
		t.Fatalf("%d owners left", n)
	}
	// The second lock on the same door.
	var last string
	if err := e.s.store.DB.QueryRow(`SELECT id FROM users WHERE role_id = 'owner'`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	if err := e.s.store.Tx(ctx, func(tx *sql.Tx) error { return otherOwner(ctx, tx, last) }); !errors.Is(err, errLastOwner) {
		t.Errorf("the last owner may go: %v", err)
	}
}

func TestInvitation(t *testing.T) {
	e := newEnv(t)
	owner := e.login(e.addUser("owner", core.RoleOwner))
	r := owner.want(200, "", "POST", "/invites", obj{"email": "New@Example.com", "roleId": "viewer"})
	first := strings.TrimPrefix(r.str("link"), "http://panel.test/#/invite/")
	if r.body["mailed"] != true || len(e.post.mails) != 1 || e.post.mails[0].To != "new@example.com" || e.post.mails[0].Link != r.str("link") {
		t.Fatalf("invite: %s %+v", r.raw, e.post.mails)
	}
	e.post.off = true
	r = owner.want(200, "", "POST", "/invites", obj{"email": "new@example.com", "roleId": "developer"})
	token := strings.TrimPrefix(r.str("link"), "http://panel.test/#/invite/")
	if r.body["mailed"] != false {
		t.Error("mailed without mail")
	}
	v := e.visitor()
	v.want(404, "invite_invalid", "GET", "/auth/invite/"+first, nil) // replaced by the second one
	if r := v.want(200, "", "GET", "/auth/invite/"+token, nil); r.str("email") != "new@example.com" || r.str("roleName") != "developer" {
		t.Errorf("invite: %s", r.raw)
	}
	if n := len(owner.want(200, "", "GET", "/invites", nil).items()); n != 1 {
		t.Errorf("%d open invitations", n)
	}
	body := obj{"name": "Yeni Kişi", "password": "newexample1", "locale": "tr"}
	v.want(400, "weak_password", "POST", "/auth/invite/"+token, body)
	body["password"] = goodPassword
	v.want(200, "", "POST", "/auth/invite/"+token, body)
	if u := v.want(200, "", "GET", "/me", nil).body["user"].(obj); u["roleId"] != "developer" || u["email"] != "new@example.com" {
		t.Errorf("me: %v", u)
	}
	e.visitor().want(404, "invite_invalid", "POST", "/auth/invite/"+token, body)

	link := owner.want(200, "", "POST", "/invites", obj{"email": "late@example.com", "roleId": "viewer"}).str("link")
	e.clock.add(inviteLife)
	e.visitor().want(404, "invite_invalid", "GET", "/auth/invite/"+link[strings.LastIndex(link, "/")+1:], nil)
}

func grant(kind, id, level string) obj { return obj{"kind": kind, "targetId": id, "level": level} }

func TestRoles(t *testing.T) {
	e := newEnv(t)
	e.helpdesk()
	owner, help := e.login(e.addUser("owner", core.RoleOwner)), e.login(e.addUser("help", "role_help"))
	e.addUser("small", "role_small")
	make := func(name string, caps []string, grants ...obj) obj {
		if grants == nil {
			grants = []obj{}
		}
		return obj{"name": name, "description": "", "caps": caps, "grants": grants}
	}
	cases := []struct {
		by           *client
		method, path string
		body         any
		status       int
		code         string
	}{
		{owner, "POST", "/roles", make("", nil), 400, "bad_name"},
		{owner, "POST", "/roles", make("All", []string{"*"}), 400, "unknown_cap"},
		{owner, "POST", "/roles", make("X", []string{"nope"}), 400, "unknown_cap"},
		{owner, "POST", "/roles", make("X", nil, grant("app", "app_1", "root")), 400, "bad_level"},
		{owner, "POST", "/roles", make("X", nil, grant("app", "app_1", "none")), 400, "bad_grant"},
		{owner, "POST", "/roles", make("X", nil, grant("db", "*", "view")), 400, "bad_grant"},
		{owner, "POST", "/roles", make("X", nil, grant("app", "*", "view"), grant("app", "*", "use")), 400, "bad_grant"},
		{owner, "POST", "/roles", make("X", nil, grant("app", "app_9", "view")), 404, "not_found"},
		{owner, "POST", "/roles", make("helpDESK", nil), 409, "name_taken"},
		{owner, "PUT", "/roles/admin", make("X", nil), 409, "builtin_role"},
		{owner, "DELETE", "/roles/viewer", nil, 409, "builtin_role"},
		{owner, "PUT", "/roles/role_9", make("X", nil), 404, "not_found"},
		{owner, "DELETE", "/roles/role_small", nil, 409, "role_in_use"},

		{help, "POST", "/roles", make("X", []string{"settings.manage"}), 403, "more_than_you_have"},
		{help, "POST", "/roles", make("X", nil, grant("repo", "repo_1", "manage")), 403, "more_than_you_have"},
		{help, "POST", "/roles", make("X", nil, grant("repo", "*", "view")), 403, "more_than_you_have"},
		{help, "POST", "/roles", make("X", nil, grant("app", "*", "view")), 403, "more_than_you_have"},
		{help, "POST", "/roles", make("X", nil, grant("app", "app_3", "use")), 403, "more_than_you_have"},
		// Something that exists but is hidden from them looks exactly like something that does not exist.
		{help, "POST", "/roles", make("X", nil, grant("app", "app_2", "view")), 404, "not_found"},
		{help, "POST", "/roles", make("X", nil, grant("app", "app_9", "view")), 404, "not_found"},
		{help, "PUT", "/roles/role_help", make("Helpdesk", []string{"users.manage"}), 403, "own_role"},
		// app_1 comes from repo_1, so "use" on the repository is enough to pass on "use" on the app.
		{help, "POST", "/roles", make("Team", []string{"monitoring.view"}, grant("app", "app_1", "use"), grant("app", "app_3", "view")), 200, ""},
		{help, "PUT", "/roles/role_small", make("Small", nil, grant("app", "app_1", "view")), 200, ""},
	}
	for _, c := range cases {
		c.by.want(c.status, c.code, c.method, c.path, c.body)
	}

	id := owner.want(200, "", "POST", "/roles", make("Big", []string{"settings.manage"}, grant("repo", "repo_2", "manage"))).body["item"].(obj)["id"].(string)
	help.want(403, "more_than_you_have", "PUT", "/roles/"+id, make("Big", nil))
	help.want(403, "more_than_you_have", "DELETE", "/roles/"+id, nil)
	owner.want(200, "", "POST", "/invites", obj{"email": "x@example.com", "roleId": id})
	owner.want(409, "role_in_use", "DELETE", "/roles/"+id, nil)
	invite := owner.want(200, "", "GET", "/invites", nil).items()[0].(obj)["id"].(string)
	help.want(403, "more_than_you_have", "DELETE", "/invites/"+invite, nil)
	owner.want(200, "", "DELETE", "/invites/"+invite, nil)
	owner.want(200, "", "DELETE", "/roles/"+id, nil)

	// A grant on something that was deleted neither shows up nor gets in the way.
	e.exec(`DELETE FROM apps WHERE id = 'app_1'`)
	for _, r := range help.want(200, "", "GET", "/roles", nil).items() {
		if r := r.(obj); r["id"] == "role_small" && (len(r["grants"].([]any)) != 0 || r["users"] != 1.0) {
			t.Errorf("role: %v", r)
		}
	}
}

func TestRoleOptionsShowOnlyWhatTheRoleMaySee(t *testing.T) {
	e := newEnv(t)
	e.helpdesk()
	owner, help := e.login(e.addUser("owner", core.RoleOwner)), e.login(e.addUser("help", "role_help"))
	r := help.want(200, "", "GET", "/roles/options", nil)
	if apps, repos := r.body["apps"].([]any), r.body["repos"].([]any); len(apps) != 2 || len(repos) != 1 || strings.Contains(r.raw, "app_2") || strings.Contains(r.raw, "a/two") {
		t.Errorf("options: %v %v", apps, repos)
	}
	r = owner.want(200, "", "GET", "/roles/options", nil)
	if len(r.body["apps"].([]any)) != 3 || len(r.body["repos"].([]any)) != 2 || len(r.body["caps"].([]any)) != len(core.AllCaps) {
		t.Errorf("options: %s", r.raw)
	}
}

// A role for a project covers what is in it, and nobody passes on more than they have there.
func TestRolesForProjects(t *testing.T) {
	e := newEnv(t)
	e.helpdesk()
	e.exec(`INSERT INTO projects (id, name, created_at) VALUES ('prj_1','Shop',1), ('prj_2','Blog',1)`)
	e.exec(`INSERT INTO environments (id, project_id, name, position) VALUES ('env_1','prj_1','Live',1), ('env_2','prj_1','Test',2), ('env_3','prj_2','Live',1)`)
	e.exec(`UPDATE apps SET environment_id = CASE id WHEN 'app_1' THEN 'env_1' WHEN 'app_2' THEN 'env_2' ELSE 'env_3' END`)
	owner := e.login(e.addUser("owner", core.RoleOwner))
	role := func(caps []string, grants ...obj) obj {
		return obj{"name": core.NewID("r"), "description": "", "caps": caps, "grants": grants}
	}
	id := owner.want(200, "", "POST", "/roles", role([]string{"users.manage"}, grant("project", "prj_1", "use"), grant("environment", "env_3", "view"))).body["item"].(obj)["id"].(string)
	lead := e.login(e.addUser("lead", id))
	for _, c := range []struct {
		by     *client
		grant  obj
		status int
		code   string
	}{
		{owner, grant("project", "*", "view"), 400, "bad_grant"},
		{owner, grant("environment", "*", "view"), 400, "bad_grant"},
		{owner, grant("project", "prj_9", "view"), 404, "not_found"},
		{owner, grant("environment", "prj_1", "view"), 404, "not_found"},
		{lead, grant("project", "prj_1", "use"), 200, ""},
		{lead, grant("project", "prj_1", "manage"), 403, "more_than_you_have"},
		{lead, grant("environment", "env_2", "use"), 200, ""},
		{lead, grant("app", "app_2", "use"), 200, ""},
		{lead, grant("app", "app_2", "manage"), 403, "more_than_you_have"},
		{lead, grant("app", "app_3", "view"), 200, ""},
		{lead, grant("environment", "env_3", "use"), 403, "more_than_you_have"},
		{lead, grant("project", "prj_2", "view"), 404, "not_found"},
		{lead, grant("repo", "repo_1", "view"), 404, "not_found"},
	} {
		c.by.want(c.status, c.code, "POST", "/roles", role([]string{}, c.grant))
	}
	r := lead.want(200, "", "GET", "/roles/options", nil)
	if p := r.body["projects"].([]any); len(p) != 2 || p[0].(obj)["id"] != "" || p[1].(obj)["id"] != "prj_1" || len(p[1].(obj)["environments"].([]any)) != 2 || len(r.body["apps"].([]any)) != 3 {
		t.Errorf("%s", r.raw)
	}

	e.exec(`DELETE FROM environments WHERE id = 'env_3'`)
	for _, r := range owner.want(200, "", "GET", "/roles", nil).items() {
		if r := r.(obj); r["id"] == id && len(r["grants"].([]any)) != 1 {
			t.Errorf("role: %v", r)
		}
	}
}
