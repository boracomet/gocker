package auth

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// actions lists what is in the activity list, each once.
func (e *env) actions(where string) []string {
	e.Helper()
	rows, err := e.s.store.DB.Query(`SELECT DISTINCT action FROM audit_log WHERE ` + where + ` ORDER BY action`)
	if err != nil {
		e.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			e.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

// detail reads the newest entry of an action.
func (e *env) detail(action string) (d obj) {
	e.Helper()
	var raw string
	if err := e.s.store.DB.QueryRow(`SELECT detail FROM audit_log WHERE action = ? ORDER BY id DESC LIMIT 1`, action).Scan(&raw); err != nil {
		e.Fatal(err)
	}
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		e.Fatal(err)
	}
	return d
}

// After a deletion the ID says nothing any more, so every entry keeps the name.
func TestEveryAuditEntryHasAName(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	setup, _, err := e.s.SetupToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	owner := e.visitor()
	owner.want(200, "", "POST", "/setup", obj{"token": setup, "name": "Ayşe", "email": "ayse@example.com", "password": goodPassword, "locale": "tr"})
	owner.want(200, "", "PATCH", "/me", obj{"locale": "en"})
	owner.want(400, "wrong_password", "POST", "/auth/confirm", obj{"password": "nope"})
	owner.want(200, "", "PUT", "/settings/security", obj{"requireTwoFactor": "off", "checkBreaches": false, "sessionDays": 14})

	role := obj{"name": "Team", "description": "", "caps": []string{}, "grants": []obj{}}
	path := "/roles/" + owner.want(200, "", "POST", "/roles", role).body["item"].(obj)["id"].(string)
	owner.want(200, "", "PUT", path, role)
	owner.want(200, "", "DELETE", path, nil)
	invite := func(email string) string {
		link := owner.want(200, "", "POST", "/invites", obj{"email": email, "roleId": "viewer"}).str("link")
		return link[strings.LastIndex(link, "/")+1:]
	}
	invite("late@example.com")
	owner.want(200, "", "DELETE", "/invites/"+owner.want(200, "", "GET", "/invites", nil).items()[0].(obj)["id"].(string), nil)
	e.visitor().want(200, "", "POST", "/auth/invite/"+invite("new@example.com"), obj{"name": "Yeni", "password": goodPassword, "locale": "tr"})

	p := e.addUser("can", core.RoleViewer)
	c := e.login(p)
	key, codes := e.enroll(c)
	e.clock.add(totpPeriod * time.Second)
	e.visitor().want(400, "wrong_code", "POST", "/auth/login/2fa", obj{"ticket": e.ticket(p), "code": "00000a"})
	e.visitor().want(200, "", "POST", "/auth/login/2fa", obj{"ticket": e.ticket(p), "code": e.code(key)})
	codes[0] = c.want(200, "", "POST", "/me/2fa/recovery", nil).body["recoveryCodes"].([]any)[0].(string)
	c.want(200, "", "POST", "/me/2fa/disable", obj{"code": codes[0]})
	e.enroll(c)
	owner.want(200, "", "POST", "/users/can/reset-2fa", nil)
	e.enroll(c)
	c.at(webHost).addFinger(newFinger(t, nil))
	finger := "/me/passkeys/" + c.want(200, "", "GET", "/me/passkeys", nil).items()[0].(obj)["id"].(string)
	c.want(200, "", "PATCH", finger, obj{"alone": false})
	c.want(200, "", "DELETE", finger, nil)
	if err := e.s.DisableTwoFactor(ctx, p.email); err != nil {
		t.Fatal(err)
	}
	token := c.want(200, "", "POST", "/me/tokens", obj{"name": "ci", "days": 1}).body["item"].(obj)["id"].(string)
	c.want(200, "", "DELETE", "/me/tokens/"+token, nil)
	c.want(200, "", "DELETE", "/me/sessions/"+hashToken(e.login(p).cookie), nil)
	c.want(200, "", "POST", "/me/sessions/end-others", nil)
	c.want(200, "", "POST", "/me/password", obj{"current": goodPassword, "password": "yepyeni Bir 73 cümle"})
	c.want(200, "", "POST", "/auth/logout", nil)
	if err := e.s.sendReset(ctx, p.email); err != nil {
		t.Fatal(err)
	}
	link := e.post.mails[len(e.post.mails)-1].Link
	e.visitor().want(200, "", "POST", "/auth/reset", obj{"token": link[strings.LastIndex(link, "/")+1:], "password": goodPassword})
	if _, err := e.s.ResetPassword(ctx, p.email); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.LocalToken(ctx, "gocker laptop"); err != nil {
		t.Fatal(err)
	}
	owner.want(200, "", "DELETE", "/users/can", nil)

	want := []string{"auth.2fa_disable", "auth.2fa_enable", "auth.2fa_recovery", "auth.confirm_failed", "auth.login", "auth.login_failed", "auth.logout",
		"auth.passkey_add", "auth.passkey_change", "auth.passkey_delete", "auth.password_change", "auth.password_reset", "invite.accept", "invite.create", "invite.delete", "role.create", "role.delete", "role.update",
		"session.end", "session.end_others", "settings.security", "setup.complete", "token.create", "token.delete", "user.delete", "user.reset_2fa", "user.update"}
	if got := e.actions("1 = 1"); !slices.Equal(got, want) {
		t.Errorf("this test should see every action:\n%v\n%v", got, want)
	}
	if got := e.actions(`COALESCE(json_extract(detail, '$.name'), '') = '' AND target_kind <> 'settings'`); len(got) > 0 {
		t.Errorf("entries without a name: %v", got)
	}
}

func TestRenameKeepsTheOldName(t *testing.T) {
	e := newEnv(t)
	c := e.login(e.addUser("ayse", core.RoleViewer))
	c.want(200, "", "PATCH", "/me", obj{"name": "Ayşe"})
	if d := e.detail("user.update"); d["name"] != "Ayşe" || d["oldName"] != "Person ayse" {
		t.Errorf("detail: %v", d)
	}
}

// Otherwise nobody can find out later who gave which access to which app.
func TestRoleEntriesShowTheAccessBeforeAndAfter(t *testing.T) {
	e := newEnv(t)
	e.helpdesk()
	owner := e.login(e.addUser("ayse", core.RoleOwner))
	role := func(level string, caps ...string) obj {
		return obj{"name": "Small", "description": "", "caps": caps, "grants": []obj{grant("app", "app_1", level), grant("repo", "*", "view")}}
	}
	owner.want(200, "", "PUT", "/roles/role_small", role("manage", "audit.view"))
	raw, _ := json.Marshal(e.detail("role.update"))
	want := `{"caps":["audit.view"],"grants":[{"kind":"app","level":"manage","targetId":"app_1"},{"kind":"repo","level":"view","targetId":"*"}],"grantsTotal":2,"name":"Small","oldCaps":["monitoring.view"],"oldGrants":[{"kind":"app","level":"use","targetId":"app_1"}],"oldGrantsTotal":1,"oldName":"Small"}`
	if string(raw) != want {
		t.Errorf("got  %s\nwant %s", raw, want)
	}

	// A long list is cut, and the entry says so.
	many := role("view")
	many["name"] = "Many"
	var grants []obj
	for i := range maxAuditGrants + 5 {
		id := "app_many" + strconv.Itoa(i)
		e.exec(`INSERT INTO apps (id, slug, name, source, driver, created_by, created_at, updated_at) VALUES (?1,?1,?1,'image','docker','',1,1)`, id)
		grants = append(grants, grant("app", id, "view"))
	}
	many["grants"] = grants
	owner.want(200, "", "POST", "/roles", many)
	if d := e.detail("role.create"); len(d["grants"].([]any)) != maxAuditGrants || d["grantsTotal"] != float64(maxAuditGrants+5) || d["oldCaps"] != nil {
		t.Errorf("detail: %v", d)
	}
}

// Both are signs that somebody has, or is looking for, a password that is not theirs.
func TestFailedConfirmAndDisabledSignInLeaveATrace(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	c := e.login(p)
	c.want(400, "wrong_password", "POST", "/auth/confirm", obj{"password": "nope"})
	c.want(400, "wrong_password", "POST", "/me/password", obj{"current": "nope", "password": goodPassword})
	if n := e.scan(`SELECT count(*) FROM audit_log WHERE action = 'auth.confirm_failed' AND user_id = 'ayse'`); n != 2 {
		t.Errorf("%d wrong passwords in the list, want 2", n)
	}
	e.exec(`UPDATE users SET disabled = 1`)
	right := obj{"email": p.email, "password": goodPassword}
	for range guardLogin.account.free {
		e.visitor().want(403, "account_disabled", "POST", "/auth/login", right)
	}
	if d := e.detail("auth.login_failed"); d["reason"] != "disabled" {
		t.Errorf("detail: %v", d)
	}
	// Each one writes an entry, so there must be an end to it.
	e.visitor().want(429, "too_many_requests", "POST", "/auth/login", right)
}
