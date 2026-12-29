package auth

import (
	"encoding/csv"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func TestDirectory(t *testing.T) {
	e, p := newEnv(t), newIDP(t)
	owner := e.rules(p, obj{"role": core.RoleDeveloper})
	dir := e.visitor()
	dir.bearer = "guess"
	if r := dir.do("GET", "/scim/v2/Users", nil); r.code != 401 {
		t.Fatalf("open without a key: %d", r.code)
	}
	e.login(e.addUser("adm", core.RoleAdmin)).want(403, "only_owner", "POST", "/settings/oidc/scim", nil)
	r := owner.want(200, "", "POST", "/settings/oidc/scim", nil)
	dir.bearer = r.str("key")
	if got := owner.want(200, "", "GET", "/settings/oidc", nil); got.body["scim"] != true || strings.Contains(got.raw, dir.bearer) || got.str("scimUrl") != "http://example.com/api/v1/scim/v2" {
		t.Errorf("%s", got.raw)
	}
	find := func(email string) reply {
		return dir.want(200, "", "GET", "/scim/v2/Users?filter="+url.QueryEscape(`userName eq "`+email+`"`), nil)
	}
	if find("ada@example.com").body["totalResults"] != 0.0 || dir.want(200, "", "GET", "/scim/v2/Users?count=1", nil).body["totalResults"] != 2.0 {
		t.Error("wrong numbers")
	}
	// The key of the directory opens nothing else.
	dir.want(401, "unauthorized", "GET", "/users", nil)

	made := dir.do("POST", "/scim/v2/Users", obj{"schemas": []string{scimUser}, "userName": "Ada@Example.com", "name": obj{"givenName": "Ada", "familyName": "L"}, "active": true, "title": "x"})
	id := made.str("id")
	if made.code != 201 || id == "" || e.roleOf("ada@example.com") != core.RoleDeveloper || find("ada@example.com").body["totalResults"] != 1.0 {
		t.Fatalf("%d %s", made.code, made.raw)
	}
	if r := dir.do("POST", "/scim/v2/Users", obj{"userName": "ada@example.com"}); r.code != 409 {
		t.Errorf("twice: %d", r.code)
	}
	ada := e.visitor()
	if r := ada.through(p, "1", "ada@example.com", nil); r.code != 200 {
		t.Fatal(r.raw)
	}
	ada.confirmAtProvider(p, "1", "ada@example.com")
	robot := e.visitor()
	robot.bearer = ada.want(200, "", "POST", "/me/tokens", obj{"name": "ci", "days": 30}).str("token")
	robot.want(200, "", "GET", "/me", nil)

	// Both ways of writing it, and nobody stays in: neither they nor their keys.
	patch := func(id string, op obj) reply {
		return dir.do("PATCH", "/scim/v2/Users/"+id, obj{"Operations": []obj{op}})
	}
	if r := patch(id, obj{"op": "Replace", "path": "active", "value": "False"}); r.code != 200 || r.body["active"] != false {
		t.Fatalf("%d %s", r.code, r.raw)
	}
	ada.want(401, "unauthorized", "GET", "/me", nil)
	robot.want(401, "unauthorized", "GET", "/me", nil)
	if r := e.visitor().through(p, "1", "ada@example.com", nil); r.errorCode() != "account_disabled" {
		t.Errorf("%s", r.raw)
	}
	if r := patch(id, obj{"op": "replace", "value": obj{"active": true}}); r.body["active"] != true {
		t.Errorf("not opened again: %s", r.raw)
	}
	if r := patch(id, obj{"op": "replace", "path": "displayName", "value": "x"}); r.code != 200 || r.body["active"] != true {
		t.Errorf("another field: %s", r.raw)
	}
	if r := dir.do("DELETE", "/scim/v2/Users/"+id, nil); r.code != 204 || e.scan(`SELECT disabled FROM users WHERE id = ?`, id) != 1 {
		t.Errorf("%d", r.code)
	}
	if r := dir.do("POST", "/scim/v2/Users", obj{"userName": "ada@example.com"}); r.code != 201 || r.str("id") != id || r.body["active"] != true {
		t.Errorf("came back: %d %s", r.code, r.raw)
	}

	// What somebody here closed by hand stays closed.
	owner.want(200, "", "PATCH", "/users/"+id, obj{"disabled": true})
	if r := patch(id, obj{"op": "replace", "path": "active", "value": true}); r.code != 200 || r.body["active"] != false {
		t.Errorf("opened against the owner: %s", r.raw)
	}
	if r := dir.do("POST", "/scim/v2/Users", obj{"userName": "ada@example.com"}); r.code != 409 {
		t.Errorf("opened against the owner: %d", r.code)
	}
	// Nobody closes an owner from there.
	if r := patch("boss", obj{"op": "replace", "path": "active", "value": false}); r.code != 403 {
		t.Errorf("%d %s", r.code, r.raw)
	}
	if r := dir.do("DELETE", "/scim/v2/Users/boss", nil); r.code != 403 {
		t.Errorf("%d", r.code)
	}
	owner.want(200, "", "GET", "/me", nil)

	owner.want(200, "", "DELETE", "/settings/oidc", nil)
	if r := dir.do("GET", "/scim/v2/Users", nil); r.code != 401 {
		t.Errorf("the key outlived the provider: %d", r.code)
	}
}

func TestAuditFile(t *testing.T) {
	e := newEnv(t)
	owner := e.login(e.addUser("boss", core.RoleOwner))
	e.exec(`DELETE FROM audit_log`)
	for i := range auditPage + 2 {
		e.exec(`INSERT INTO audit_log (at, user_id, user_email, ip, action, target_kind, target_id, detail) VALUES (?, 'boss', '=cmd()', '192.0.2.1', 'app.deploy', 'app', 'a', '{"name":"Şık, blog"}')`, 1000+i)
	}
	get := func(from, to int) [][]string {
		t.Helper()
		r := owner.do("GET", "/audit/file?from="+strconv.Itoa(from)+"&to="+strconv.Itoa(to), nil)
		if r.code != 200 || !strings.HasPrefix(r.header.Get("Content-Disposition"), "attachment") {
			t.Fatalf("%d %v", r.code, r.header)
		}
		rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(r.raw, "\ufeff"))).ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	rows := get(1000, 1000+auditPage+1)
	if len(rows) != auditPage+2 { // with the heading, and without the last one
		t.Errorf("%d rows", len(rows))
	}
	if r := rows[1]; r[0] != time.UnixMilli(1000+auditPage).UTC().Format(time.RFC3339) || r[1] != "'=cmd()" || r[6] != `{"name":"Şık, blog"}` {
		t.Errorf("%q", r)
	}
	if rows := get(5, 6); len(rows) != 1 {
		t.Errorf("an empty period: %q", rows)
	}
	owner.want(400, "bad_period", "GET", "/audit/file?from=5&to=5", nil)
	e.login(e.addUser("ada", core.RoleViewer)).want(403, "forbidden", "GET", "/audit/file?from=1&to=2", nil)
}
