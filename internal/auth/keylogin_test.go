package auth

import (
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// ask begins a sign-in without a name or a password.
func (c *client) ask() (ticket, challenge string) {
	c.e.Helper()
	r := c.want(200, "", "POST", "/auth/passkey/start", nil)
	if r.str("host") != webHost || len(r.body["ids"].([]any)) != 0 {
		c.e.Fatalf("start: %s", r.raw)
	}
	return r.str("ticket"), r.str("challenge")
}

func (c *client) byKey(f *finger, status int, code string) reply {
	c.e.Helper()
	ticket, challenge := c.ask()
	return c.want(status, code, "POST", "/auth/passkey", obj{"ticket": ticket, "passkey": f.get(challenge)})
}

func TestSignInWithAKeyAlone(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleOwner)
	offered := func() any { return e.visitor().at(webHost).want(200, "", "GET", "/auth/oidc", nil).body["passkey"] }
	if offered() != false {
		t.Error("offered although nobody has a key")
	}
	c := e.login(p).at(webHost)
	f := newFinger(t, nil)
	id := c.addFinger(f).body["item"].(obj)["id"].(string)
	if offered() != true || e.visitor().at("other.example.com").want(200, "", "GET", "/auth/oidc", nil).body["passkey"] != false {
		t.Error("offered under the wrong name, or not at all")
	}

	v := e.visitor().at(webHost)
	if u := v.byKey(f, 200, "").body["user"].(obj); u["id"] != p.id || v.cookie == "" {
		t.Fatalf("signed in as %v", u)
	}
	v.want(200, "", "GET", "/me", nil)
	v.want(403, "confirm_required", "POST", "/me/passkeys/start", nil) // nobody typed the password

	// An answer counts once, for its own question, from its own device and page.
	v = e.visitor().at(webHost)
	ticket, challenge := v.ask()
	answer := obj{"ticket": ticket, "passkey": f.get(challenge)}
	v.want(200, "", "POST", "/auth/passkey", answer)
	e.visitor().at(webHost).want(400, "ticket_expired", "POST", "/auth/passkey", answer)
	ticket, _ = v.ask()
	v.want(400, "passkey_refused", "POST", "/auth/passkey", obj{"ticket": ticket, "passkey": f.get(challenge)})
	v.want(400, "ticket_expired", "POST", "/auth/passkey", obj{"ticket": ticket, "passkey": f.get(challengeOf(ticket))})
	ticket, challenge = v.ask()
	e.clock.add(ticketLife + time.Second)
	v.want(400, "ticket_expired", "POST", "/auth/passkey", obj{"ticket": ticket, "passkey": f.get(challenge)})
	v.byKey(newFinger(t, nil), 400, "passkey_refused")
	liar := newFinger(t, nil)
	liar.id = f.id
	v.byKey(liar, 400, "passkey_refused")
	f.flags = flagPresent // touched, but the device does not know by whom
	v.byKey(f, 400, "passkey_refused")
	f.flags |= flagVerified

	// The ticket of one way is no good for the other.
	second, key, _ := e.visitor().at(webHost).firstStep(p)
	v.want(400, "ticket_expired", "POST", "/auth/passkey", obj{"ticket": second, "passkey": f.get(key["challenge"].(string))})
	ticket, challenge = v.ask()
	v.want(400, "ticket_expired", "POST", "/auth/login/2fa", obj{"ticket": ticket, "passkey": f.get(challenge)})

	// The person can ask for the password again, and only they can.
	e.login(e.addUser("mert", core.RoleAdmin)).want(404, "not_found", "PATCH", "/me/passkeys/"+id, obj{"alone": false})
	c = e.visitor().at(webHost)
	c.byKey(f, 200, "")
	c.want(200, "", "POST", "/auth/confirm", obj{"password": goodPassword})
	c.want(200, "", "PATCH", "/me/passkeys/"+id, obj{"alone": false})
	v.byKey(f, 403, "passkey_second_step")
	if offered() != false {
		t.Error("offered although every key needs the password")
	}
	v = e.visitor().at(webHost)
	second, key, _ = v.firstStep(p)
	v.want(200, "", "POST", "/auth/login/2fa", obj{"ticket": second, "passkey": f.get(key["challenge"].(string))})
	c.want(200, "", "PATCH", "/me/passkeys/"+id, obj{"alone": true})
	e.visitor().at(webHost).byKey(f, 200, "")

	// A new password takes it back: somebody else may have added the key.
	c.want(200, "", "POST", "/me/password", obj{"current": goodPassword, "password": "another long password 42"})
	e.visitor().at(webHost).byKey(f, 403, "passkey_second_step")
}

func TestKeyAloneOfSomebodyWhoMayNotCome(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	c := e.login(p).at(webHost)
	f := newFinger(t, nil)
	c.addFinger(f)
	e.exec(`UPDATE users SET disabled = 1 WHERE id = ?`, p.id)
	e.visitor().at(webHost).byKey(f, 403, "account_disabled")
	e.visitor().at("127.0.0.1:7878").want(409, "passkey_address", "POST", "/auth/passkey/start", nil)
}

// Passkeys are offered only at a configured authority, even on the same hostname.
func TestPasskeyAuthority(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	f := newFinger(t, nil)
	f.name, f.origin = "localhost", "http://localhost:7878"
	e.login(p).at("localhost:7878").addFinger(f)

	v := e.visitor().at("localhost:3000")
	v.want(409, "passkey_address", "POST", "/auth/passkey/start", nil)
	if _, key, _ := v.firstStep(p); key != nil {
		t.Fatal("offered a passkey on an undeclared port")
	}
	v = e.visitor().at("localhost:7878")
	start := v.want(200, "", "POST", "/auth/passkey/start", nil)
	v.want(200, "", "POST", "/auth/passkey", obj{"ticket": start.str("ticket"), "passkey": f.get(start.str("challenge"))})
	if v.cookie == "" {
		t.Fatal("no session at the configured authority")
	}
}
