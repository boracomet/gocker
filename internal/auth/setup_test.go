package auth

import (
	"context"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func setupBody(token, email string) obj {
	return obj{"token": token, "name": "Ayşe", "email": email, "password": goodPassword, "locale": "tr"}
}

func TestSetup(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	token, needed, err := e.s.SetupToken(ctx)
	if err != nil || !needed || len(token) != secretLen {
		t.Fatalf("%q %v %v", token, needed, err)
	}
	if again, _, _ := e.s.SetupToken(ctx); again != token {
		t.Error("the token changed between two calls")
	}
	if st, err := os.Stat(e.s.setupFile()); err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Errorf("file: %v %v", st, err)
	}
	v := e.visitor()
	if r := v.want(200, "", "GET", "/setup", nil); r.body["needed"] != true {
		t.Error("setup should be needed")
	}
	for _, bad := range []string{"", "x", token[:51], strings.ToUpper(token)} {
		v.want(400, "bad_setup_token", "POST", "/setup", setupBody(bad, "a@example.com"))
	}
	weak := setupBody(token, "a@example.com")
	weak["password"] = "sifre12345"
	v.want(400, "weak_password", "POST", "/setup", weak)

	// Two people send the right token at the same moment.
	codes := make([]string, 2)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Go(func() {
			codes[i] = e.visitor().do("POST", "/setup", setupBody(token, string(rune('a'+i))+"@example.com")).errorCode()
		})
	}
	wg.Wait()
	if codes[0]+codes[1] != "already_set_up" || e.scan(`SELECT count(*) FROM users`) != 1 {
		t.Errorf("answers %q, %d users", codes, e.scan(`SELECT count(*) FROM users`))
	}
	if _, err := os.Stat(e.s.setupFile()); !os.IsNotExist(err) {
		t.Errorf("the token file is still there: %v", err)
	}
	if token, needed, err := e.s.SetupToken(ctx); token != "" || needed || err != nil {
		t.Errorf("a token after setup: %q %v %v", token, needed, err)
	}
	if r := v.want(200, "", "GET", "/setup", nil); r.body["needed"] != false {
		t.Error("setup should not be needed")
	}
	v.want(409, "already_set_up", "POST", "/setup", setupBody(token, "c@example.com"))
}

func TestShortSetupTokenIsReplaced(t *testing.T) {
	e := newEnv(t)
	if err := os.WriteFile(e.s.setupFile(), []byte("abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	token, needed, err := e.s.SetupToken(context.Background())
	if err != nil || !needed || len(token) != secretLen {
		t.Errorf("%q %v %v", token, needed, err)
	}
	e.visitor().want(400, "bad_setup_token", "POST", "/setup", setupBody("abc", "a@example.com"))
}

func TestSetupSignsTheOwnerIn(t *testing.T) {
	e := newEnv(t)
	token, _, err := e.s.SetupToken(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	c := e.visitor()
	c.tls = true
	r := c.want(200, "", "POST", "/setup", setupBody(" "+token+"\n", "Owner@Example.com"))
	cookie := r.header.Get("Set-Cookie")
	for _, part := range []string{"HttpOnly", "SameSite=Strict", "Path=/", "Secure"} {
		if !strings.Contains(cookie, part) {
			t.Errorf("cookie without %s: %s", part, cookie)
		}
	}
	u := c.want(200, "", "GET", "/me", nil).body["user"].(obj)
	if u["email"] != "owner@example.com" || u["roleId"] != core.RoleOwner || u["locale"] != "tr" || u["caps"].([]any)[0] != "*" {
		t.Errorf("me: %v", u)
	}
	if e.scan(`SELECT count(*) FROM sessions WHERE id_hash = ?`, c.cookie) != 0 || e.scan(`SELECT count(*) FROM sessions WHERE id_hash = ?`, hashToken(c.cookie)) != 1 {
		t.Error("the database must hold only the hash of the session")
	}
	// The password was typed just now, so a protected step works without asking again.
	c.want(200, "", "POST", "/me/2fa/start", nil)
}
