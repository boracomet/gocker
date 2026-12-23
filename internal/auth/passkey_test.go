package auth

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const webHost = "panel.example.com"

// finger is a device with a fingerprint reader: it answers as a browser would. Its fields
// can be changed to make it lie.
type finger struct {
	key    crypto.Signer
	id     string // base64url
	count  uint32
	host   string // of the page
	name   string // the key belongs to
	flags  byte
	origin string
	cross  bool
}

func newFinger(t *testing.T, key crypto.Signer) *finger {
	t.Helper()
	if key == nil {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		key = k
	}
	id := make([]byte, 20)
	_, _ = rand.Read(id)
	return &finger{key: key, id: webText.EncodeToString(id), name: webHost, flags: flagPresent | flagVerified, origin: "https://" + webHost}
}

func (f *finger) client(kind, challenge string) []byte {
	b, _ := json.Marshal(obj{"type": kind, "challenge": challenge, "origin": f.origin, "crossOrigin": f.cross})
	return b
}

func (f *finger) data(flags byte) []byte {
	name := sha256.Sum256([]byte(f.name))
	return binary.BigEndian.AppendUint32(append(name[:], flags), f.count)
}

func (f *finger) create(challenge string) obj {
	id, _ := webText.DecodeString(f.id)
	data := append(f.data(f.flags|flagCredential), make([]byte, 16)...)
	data = append(binary.BigEndian.AppendUint16(data, uint16(len(id))), id...)
	der, err := x509.MarshalPKIXPublicKey(f.key.Public())
	if err != nil {
		panic(err)
	}
	return obj{"id": f.id, "clientData": webText.EncodeToString(f.client("webauthn.create", challenge)), "authData": webText.EncodeToString(append(data, 0xa5)), "publicKey": webText.EncodeToString(der)}
}

func (f *finger) get(challenge string) obj {
	client, data := f.client("webauthn.get", challenge), f.data(f.flags)
	inner := sha256.Sum256(client)
	sum := sha256.Sum256(append(data[:len(data):len(data)], inner[:]...))
	sig, err := f.key.Sign(rand.Reader, sum[:], crypto.SHA256)
	if err != nil {
		panic(err)
	}
	return obj{"id": f.id, "clientData": webText.EncodeToString(client), "authData": webText.EncodeToString(data), "signature": webText.EncodeToString(sig)}
}

// addFinger adds a device to the account of c.
func (c *client) addFinger(f *finger) reply {
	c.e.Helper()
	r := c.want(200, "", "POST", "/me/passkeys/start", nil)
	if r.str("host") != f.name || r.body["user"].(obj)["id"] == "" {
		c.e.Fatalf("start: %s", r.raw)
	}
	return c.want(200, "", "POST", "/me/passkeys", obj{"ticket": r.str("ticket"), "passkey": f.create(r.str("challenge"))})
}

// at opens the panel under a name.
func (c *client) at(host string) *client { c.host = host; return c }

func (c *client) firstStep(p person) (ticket string, key obj, all obj) {
	c.e.Helper()
	r := c.want(200, "", "POST", "/auth/login", obj{"email": p.email, "password": goodPassword})
	if r.body["twoFactor"] != true || c.cookie != "" {
		c.e.Fatalf("the password alone must not be enough: %s", r.raw)
	}
	key, _ = r.body["passkey"].(obj)
	return r.str("ticket"), key, r.body
}

func TestPasskey(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	c := e.login(p).at(webHost)
	f := newFinger(t, nil)

	r := c.addFinger(f)
	if codes := r.body["recoveryCodes"].([]any); len(codes) != recoveryCount || r.body["item"].(obj)["host"] != webHost {
		t.Fatalf("the first way brings recovery codes: %s", r.raw)
	}
	if u := c.want(200, "", "GET", "/me", nil).body["user"].(obj); u["twoFactor"] != true || u["twoFactorApp"] != false {
		t.Fatalf("me: %v", u)
	}
	if again := c.want(200, "", "POST", "/me/passkeys/start", nil).body["ids"].([]any); len(again) != 1 || again[0] != f.id {
		t.Errorf("the browser is not told what it already has: %v", again)
	}

	v := e.visitor().at(webHost)
	ticket, key, all := v.firstStep(p)
	if key["host"] != webHost || len(key["ids"].([]any)) != 1 || all["app"] != false {
		t.Fatalf("ways: %v", all)
	}
	answer := obj{"ticket": ticket, "passkey": f.get(key["challenge"].(string))}
	v.want(200, "", "POST", "/auth/login/2fa", answer)
	v.want(200, "", "GET", "/me", nil)
	e.visitor().at(webHost).want(400, "ticket_expired", "POST", "/auth/login/2fa", answer) // nobody can send it again
	if d := e.detail("auth.login"); d["method"] != byPasskey {
		t.Errorf("activity: %v", d)
	}
	if k := c.want(200, "", "GET", "/me/passkeys", nil).items()[0].(obj); k["lastUsedAt"] == 0.0 || k["name"] == "" || k["credential"] != nil {
		t.Errorf("item: %v", k)
	}

	// An authenticator app next to it keeps the recovery codes, and then the key may go.
	id := r.body["item"].(obj)["id"].(string)
	c.want(409, "last_way", "DELETE", "/me/passkeys/"+id, nil)
	secret, err := totpEncoding.DecodeString(c.want(200, "", "POST", "/me/2fa/start", nil).str("secret"))
	if err != nil {
		t.Fatal(err)
	}
	e.visitor().at(webHost).want(400, "wrong_code", "POST", "/auth/login/2fa", obj{"ticket": e.ticket(p), "code": e.code(secret)}) // not turned on yet
	if got := c.want(200, "", "POST", "/me/2fa/enable", obj{"code": e.code(secret)}).body["recoveryCodes"].([]any); len(got) != 0 {
		t.Errorf("new recovery codes: %v", got)
	}
	recovery := r.body["recoveryCodes"].([]any)[0]
	e.visitor().want(200, "", "POST", "/auth/login/2fa", obj{"ticket": e.ticket(p), "code": recovery})
	c.want(200, "", "DELETE", "/me/passkeys/"+id, nil)
	c.want(404, "not_found", "DELETE", "/me/passkeys/"+id, nil)
	if _, key, all := e.visitor().at(webHost).firstStep(p); key != nil || all["app"] != true {
		t.Errorf("after removing it: %v", all)
	}
}

// Every part of the answer is checked, both when a key is made and when it is used.
func TestPasskeyRefusals(t *testing.T) {
	e := newEnv(t)
	p, other := e.addUser("ayse", core.RoleViewer), e.addUser("can", core.RoleViewer)
	c := e.login(p).at(webHost)
	lies := map[string]func(f *finger){
		"not touched":        func(f *finger) { f.flags &^= flagPresent },
		"no fingerprint":     func(f *finger) { f.flags &^= flagVerified },
		"key of another":     func(f *finger) { f.name = "example.com" },
		"page of another":    func(f *finger) { f.origin = "https://evil.example.com" },
		"another port":       func(f *finger) { f.origin = "https://" + webHost + ":8443" },
		"without encryption": func(f *finger) { f.origin = "http://" + webHost },
		"inside a page":      func(f *finger) { f.cross = true },
	}
	for name, lie := range lies {
		f := newFinger(t, nil)
		lie(f)
		r := c.want(200, "", "POST", "/me/passkeys/start", nil)
		if got := c.do("POST", "/me/passkeys", obj{"ticket": r.str("ticket"), "passkey": f.create(r.str("challenge"))}); got.errorCode() != "passkey_refused" {
			t.Errorf("new key, %s: %s", name, got.raw)
		}
		e.clock.add(time.Minute)
	}
	small, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	_, edwards, _ := ed25519.GenerateKey(rand.Reader)
	curve, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	for name, k := range map[string]crypto.Signer{"short": small, "another kind": edwards, "another curve": curve} {
		t.Log(name)
		r := c.want(200, "", "POST", "/me/passkeys/start", nil)
		c.want(400, "passkey_refused", "POST", "/me/passkeys", obj{"ticket": r.str("ticket"), "passkey": newFinger(t, k).create(r.str("challenge"))})
		e.clock.add(time.Minute)
	}
	if n := e.scan(`SELECT count(*) FROM passkeys`); n != 0 {
		t.Fatalf("%d keys were saved", n)
	}

	f := newFinger(t, nil)
	e.login(p).at(webHost).addFinger(f)
	theirs := newFinger(t, nil)
	e.login(other).at(webHost).addFinger(theirs)
	try := func(name string, change func(f *finger), edit func(o obj)) {
		t.Helper()
		e.clock.add(time.Hour) // so that the limit for wrong answers does not decide
		v := e.visitor().at(webHost)
		ticket, key, _ := v.firstStep(p)
		g := *f
		if change != nil {
			change(&g)
		}
		in := g.get(key["challenge"].(string))
		if edit != nil {
			edit(in)
		}
		if got := v.do("POST", "/auth/login/2fa", obj{"ticket": ticket, "passkey": in}); got.errorCode() != "passkey_refused" || v.cookie != "" {
			t.Errorf("%s: %s", name, got.raw)
		}
	}
	for name, lie := range lies {
		try(name, lie, nil)
	}
	try("another key", func(g *finger) { g.key = theirs.key }, nil)
	try("key of somebody else", func(g *finger) { *g = *theirs }, nil)
	try("old challenge", nil, func(o obj) { o["clientData"] = f.get(challengeOf("old"))["clientData"] })
	try("whole old answer", nil, func(o obj) { maps.Copy(o, f.get(challengeOf("old"))) })
	try("answer for making a key", nil, func(o obj) { o["clientData"] = webText.EncodeToString(f.client("webauthn.create", "x")) })
	try("changed data", nil, func(o obj) { g := *f; g.count = 9; o["authData"] = webText.EncodeToString(g.data(g.flags)) })
	for _, part := range []string{"id", "clientData", "authData", "signature"} {
		try("no "+part, nil, func(o obj) { o[part] = "" })
		try("broken "+part, nil, func(o obj) { o[part] = "%%" })
	}
	try("", nil, func(o obj) { o["authData"] = "AAAA" })
	if d := e.detail("auth.login_failed"); d["method"] != byPasskey {
		t.Errorf("activity: %v", d)
	}
}

func TestPasskeyKinds(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	big, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := newFinger(t, big) // Windows Hello
	f.count = 1
	e.login(p).at(webHost).addFinger(f)
	enter := func(want int) {
		t.Helper()
		v := e.visitor().at(webHost)
		ticket, key, _ := v.firstStep(p)
		if r := v.do("POST", "/auth/login/2fa", obj{"ticket": ticket, "passkey": f.get(key["challenge"].(string))}); r.code != want {
			t.Fatalf("counter %d: %s", f.count, r.raw)
		}
	}
	f.count = 2
	enter(200)
	enter(400) // a copy of the key is as far as the real one was
	f.count = 0
	enter(400)
	f.count = 7
	enter(200)
}

// On this machine the panel has no certificate; browsers allow that for localhost only.
func TestPasskeyOnThisMachine(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	c := e.login(p)
	c.at("127.0.0.1:7878").want(409, "passkey_address", "POST", "/me/passkeys/start", nil)
	c.at("[::1]:7878").want(409, "passkey_address", "POST", "/me/passkeys/start", nil)
	f := newFinger(t, nil)
	f.name, f.origin = "localhost", "http://localhost:7878"
	c.at("localhost:7878").addFinger(f)

	v := e.visitor().at("localhost:7878")
	ticket, key, _ := v.firstStep(p)
	stranger := *f
	stranger.origin = "http://localhost:3000" // another program with a page on this machine
	v.want(400, "passkey_refused", "POST", "/auth/login/2fa", obj{"ticket": ticket, "passkey": stranger.get(key["challenge"].(string))})
	v.want(200, "", "POST", "/auth/login/2fa", obj{"ticket": ticket, "passkey": f.get(key["challenge"].(string))})

	// Under another name the key cannot be used, and the page can say so.
	if _, key, all := e.visitor().at(webHost).firstStep(p); key != nil || all["elsewhere"].([]any)[0] != "localhost" {
		t.Errorf("elsewhere: %v", all)
	}
}

func TestTurnOffWithPasskey(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	c := e.login(p).at(webHost)
	c.want(409, "two_factor_off", "POST", "/me/2fa/ask", nil)
	f := newFinger(t, nil)
	c.addFinger(f)

	// A ticket is good for one purpose only.
	signIn, key, _ := e.visitor().at(webHost).firstStep(p)
	c.want(400, "ticket_expired", "POST", "/me/2fa/disable", obj{"ticket": signIn, "passkey": f.get(key["challenge"].(string))})
	ask := c.want(200, "", "POST", "/me/2fa/ask", nil)
	challenge := ask.body["passkey"].(obj)["challenge"].(string)
	e.visitor().at(webHost).want(400, "ticket_expired", "POST", "/auth/login/2fa", obj{"ticket": ask.str("ticket"), "passkey": f.get(challenge)})
	c.want(400, "wrong_code", "POST", "/me/2fa/disable", obj{"code": "123456"})
	c.want(200, "", "POST", "/me/2fa/disable", obj{"ticket": ask.str("ticket"), "passkey": f.get(challenge)})
	if n := e.scan(`SELECT (SELECT count(*) FROM passkeys) + (SELECT count(*) FROM recovery_codes)`); n != 0 {
		t.Errorf("%d rows left", n)
	}
	e.login(p)
}

func TestPasskeyLimits(t *testing.T) {
	e := newEnv(t)
	p := e.addUser("ayse", core.RoleViewer)
	c := e.login(p).at(webHost)
	f := newFinger(t, nil)
	c.addFinger(f)
	r := c.want(200, "", "POST", "/me/passkeys/start", nil)
	c.want(409, "passkey_known", "POST", "/me/passkeys", obj{"ticket": r.str("ticket"), "passkey": f.create(r.str("challenge"))})
	c.want(400, "ticket_expired", "POST", "/me/passkeys", obj{"ticket": r.str("ticket"), "passkey": f.create(r.str("challenge"))})
	r = c.want(200, "", "POST", "/me/passkeys/start", nil)
	for range maxPasskeys - 1 {
		c.addFinger(newFinger(t, nil))
	}
	c.want(409, "too_many_passkeys", "POST", "/me/passkeys/start", nil)
	c.want(409, "too_many_passkeys", "POST", "/me/passkeys", obj{"ticket": r.str("ticket"), "passkey": newFinger(t, nil).create(r.str("challenge"))})
	e.clock.add(confirmFor)
	c.want(403, "confirm_required", "POST", "/me/passkeys/start", nil)
	c.want(403, "confirm_required", "DELETE", "/me/passkeys/x", nil)
}

// Somebody who has to turn on two-step sign-in can do that with a fingerprint.
func TestPasskeyWhenRequired(t *testing.T) {
	e := newEnv(t)
	owner := e.login(e.addUser("ayse", core.RoleOwner)).at(webHost)
	owner.want(200, "", "PUT", "/settings/security", obj{"requireTwoFactor": twoFactorEveryone, "checkBreaches": false, "sessionDays": 14})
	owner.want(403, "two_factor_required", "GET", "/users", nil)
	owner.want(200, "", "GET", "/me/passkeys", nil)
	owner.addFinger(newFinger(t, nil))
	if u := owner.want(200, "", "GET", "/users", nil).items()[0].(obj); u["twoFactor"] != true {
		t.Errorf("list of people: %v", u)
	}
}
