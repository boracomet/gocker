package auth

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	testClient = "gocker-panel"
	testSecret = "s3cret/with:odd chars"
)

var testKey = sync.OnceValue(func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
})

// idp is a sign-in provider for tests.
type idp struct {
	*testing.T
	srv    *httptest.Server
	claims obj                     // of the next ID token
	sign   func(claims obj) string // how it is signed
	doc    func(obj)               // changes to what it says about itself
	asked  map[string]int          // how often each address was used
	code   string                  // the code it gave out
	seen   url.Values              // what the browser brought
	noAuth bool                    // the client has no secret
}

func newIDP(t *testing.T) *idp {
	p := &idp{T: t, asked: map[string]int{}, claims: obj{}}
	p.sign = func(c obj) string { return p.rs256(c, testKey()) }
	p.srv = httptest.NewServer(p)
	t.Cleanup(p.srv.Close)
	return p
}

func b64(v any) string {
	b, ok := v.([]byte)
	if !ok {
		b, _ = json.Marshal(v)
	}
	return webText.EncodeToString(b)
}

func (p *idp) rs256(claims obj, key *rsa.PrivateKey) string {
	text := b64(obj{"alg": "RS256", "kid": "one"}) + "." + b64(claims)
	sum := sha256.Sum256([]byte(text))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		p.Error(err)
	}
	return text + "." + b64(sig)
}

func (p *idp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.asked[r.URL.Path]++
	answer := func(v obj) { _ = json.NewEncoder(w).Encode(v) }
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		doc := obj{"issuer": p.srv.URL, "authorization_endpoint": p.srv.URL + "/authorize?tenant=x", "token_endpoint": p.srv.URL + "/token", "jwks_uri": p.srv.URL + "/keys"}
		if p.doc != nil {
			p.doc(doc)
		}
		answer(doc)
	case "/keys":
		pub := testKey().PublicKey
		answer(obj{"keys": []obj{{"kty": "EC", "kid": "other", "crv": "P-256"}, {"kty": "RSA", "kid": "one", "use": "sig", "n": b64(pub.N.Bytes()), "e": b64(big.NewInt(int64(pub.E)).Bytes())}}})
	case "/token":
		_ = r.ParseForm()
		id, secret, basic := r.BasicAuth()
		okClient := basic && id == url.QueryEscape(testClient) && secret == url.QueryEscape(testSecret)
		if p.noAuth {
			okClient = !basic && r.Form.Get("client_id") == testClient && !r.Form.Has("client_secret")
		}
		if !okClient || r.Form.Get("code") != p.code || r.Form.Get("redirect_uri") != p.seen.Get("redirect_uri") || challengeS256(r.Form.Get("code_verifier")) != p.seen.Get("code_challenge") {
			w.WriteHeader(http.StatusBadRequest)
			answer(obj{"error": "invalid_grant", "error_description": "no such code"})
			return
		}
		answer(obj{"id_token": p.sign(p.claims), "access_token": "x"})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// visit is what the browser and the person do at the provider. It returns what the page then sends to the panel.
func (p *idp) visit(to, subject, email string) obj {
	p.Helper()
	u, err := url.Parse(to)
	if err != nil {
		p.Fatal(err)
	}
	p.seen, p.code = u.Query(), core.NewSecret(8)
	if p.seen.Get("tenant") != "x" || p.seen.Get("response_type") != "code" || p.seen.Get("code_challenge_method") != "S256" || p.seen.Get("client_id") != testClient {
		p.Fatalf("wrong address: %s", to)
	}
	now := time.Now().Unix()
	p.claims = obj{"iss": p.srv.URL, "sub": subject, "aud": testClient, "exp": now + 300, "iat": now, "nonce": p.seen.Get("nonce"), "email": email, "email_verified": true}
	return obj{"code": p.code, "state": p.seen.Get("state")}
}

func (e *env) useProvider(p *idp) {
	e.Helper()
	owner := e.login(e.addUser("boss", core.RoleOwner))
	owner.want(200, "", "PUT", "/settings/oidc", obj{"issuer": p.srv.URL + "/", "clientId": testClient, "clientSecret": testSecret, "name": "Work"})
}

// through signs in at the provider and brings the answer back.
func (c *client) through(p *idp, subject, email string, change func(back obj)) reply {
	c.e.Helper()
	back := p.visit(c.want(200, "", "POST", "/auth/oidc/start", nil).str("url"), subject, email)
	if change != nil {
		change(back)
	}
	return c.do("POST", "/auth/oidc/finish", back)
}

func (c *client) confirmAtProvider(p *idp, subject, email string) {
	c.e.Helper()
	back := p.visit(c.want(200, "", "POST", "/me/oidc/confirm/start", nil).str("url"), subject, email)
	p.claims["auth_time"] = c.e.clock.now().Unix()
	c.want(200, "", "POST", "/me/oidc/confirm", back)
}

func TestProviderSignIn(t *testing.T) {
	e, p := newEnv(t), newIDP(t)
	v := e.visitor()
	if v.want(200, "", "GET", "/auth/oidc", nil).str("name") != "" {
		t.Error("there is a button without a provider")
	}
	v.want(404, "no_provider", "POST", "/auth/oidc/start", nil)
	e.useProvider(p)
	if v.want(200, "", "GET", "/auth/oidc", nil).str("name") != "Work" {
		t.Error("the button has no name")
	}
	ada := e.addUser("ada", core.RoleViewer)

	// The first time the verified address decides, then the connection does, whatever the address is.
	if r := v.through(p, "sub-1", "Ada@Example.com", nil); r.code != 200 || v.cookie == "" {
		t.Fatalf("not signed in: %d %s", r.code, r.raw)
	}
	if v.want(200, "", "GET", "/me", nil); v.trip != "" {
		t.Error("the trip can be used again")
	}
	if e.post.count(core.EventAccountChanged) != 1 {
		t.Error("ada was not told about the new way in")
	}
	v = e.visitor()
	if r := v.through(p, "sub-1", "new@elsewhere.test", nil); r.code != 200 {
		t.Fatalf("the connection is not remembered: %s", r.raw)
	}
	if e.post.count(core.EventAccountChanged) != 1 || e.scan(`SELECT count(*) FROM user_identities WHERE user_id = ? AND email = 'new@elsewhere.test'`, ada.id) != 1 {
		t.Error("the connection was made again or its address not renewed")
	}
	// Another person at the provider with the address of ada does not get her account.
	if r := e.visitor().through(p, "sub-2", ada.email, nil); r.errorCode() != "other_identity" {
		t.Errorf("somebody else got in: %s", r.raw)
	}
	if r := e.visitor().through(p, "sub-3", "nobody@example.com", nil); r.errorCode() != "no_account" {
		t.Errorf("a stranger got in: %s", r.raw)
	}
	bob := e.addUser("bob", core.RoleViewer)
	for _, email := range []string{bob.email, "nobody@example.com"} {
		if r := e.visitor().through(p, "sub-4", email, func(obj) { p.claims["email_verified"] = false }); r.errorCode() != "email_not_verified" {
			t.Errorf("an address nobody checked counts: %s", r.raw)
		}
	}
	e.exec(`UPDATE users SET disabled = 1 WHERE id = ?`, ada.id)
	if r := e.visitor().through(p, "sub-1", ada.email, nil); r.errorCode() != "account_disabled" {
		t.Errorf("a disabled account got in: %s", r.raw)
	}
	if n := p.asked["/.well-known/openid-configuration"]; n != 1 {
		t.Errorf("asked %d times where the provider is", n)
	}
}

func TestProviderKeepsSecondStep(t *testing.T) {
	e, p := newEnv(t), newIDP(t)
	e.useProvider(p)
	ada := e.addUser("ada", core.RoleViewer)
	e.exec(`UPDATE users SET totp_on = 1 WHERE id = ?`, ada.id)
	v := e.visitor()
	r := v.through(p, "sub-1", ada.email, nil)
	if r.code != 200 || r.body["twoFactor"] != true || r.str("ticket") == "" || v.cookie != "" {
		t.Errorf("the second step was skipped: %s", r.raw)
	}
	v.want(401, "unauthorized", "GET", "/me", nil)
}

func TestProviderTrip(t *testing.T) {
	e, p := newEnv(t), newIDP(t)
	e.useProvider(p)
	ada := e.addUser("ada", core.RoleViewer)
	refused := func(name, code string, act func(c *client) reply) {
		t.Helper()
		c := e.visitor()
		c.ip = "192.0.2." + string(rune('1'+len(name)%9))
		if r := act(c); r.errorCode() != code || c.cookie != "" {
			t.Errorf("%s: got %d %s, want %s", name, r.code, r.raw, code)
		}
	}
	refused("another browser", "trip_expired", func(c *client) reply {
		return c.through(p, "s", ada.email, func(obj) { c.trip = "" })
	})
	refused("a link of somebody else", "trip_expired", func(c *client) reply {
		mine := p.visit(e.visitor().want(200, "", "POST", "/auth/oidc/start", nil).str("url"), "s", ada.email)
		c.want(200, "", "POST", "/auth/oidc/start", nil)
		return c.do("POST", "/auth/oidc/finish", mine)
	})
	refused("too late", "trip_expired", func(c *client) reply {
		return c.through(p, "s", ada.email, func(obj) { e.clock.add(tripLife + time.Second) })
	})
	refused("answer of another provider", "trip_expired", func(c *client) reply {
		return c.through(p, "s", ada.email, func(back obj) { back["iss"] = "https://evil.test" })
	})
	refused("given up", "provider_refused", func(c *client) reply {
		return c.through(p, "s", ada.email, func(back obj) { delete(back, "code"); back["error"] = "access_denied" })
	})
	refused("wrong code", "provider_failed", func(c *client) reply {
		return c.through(p, "s", ada.email, func(back obj) { back["code"] = "guess" })
	})
	refused("a link trip", "trip_expired", func(c *client) reply {
		in := e.login(ada)
		back := p.visit(in.want(200, "", "POST", "/me/oidc/start", nil).str("url"), "s", ada.email)
		c.trip = in.trip
		return c.do("POST", "/auth/oidc/finish", back)
	})
	if e.scan(`SELECT count(*) FROM user_identities`) != 0 {
		t.Error("a refused trip connected somebody")
	}

	r := e.visitor().do("GET", "/auth/oidc/callback?code=a%26b&state=in.x&extra=1", nil)
	if to := r.header.Get("Location"); r.code != http.StatusSeeOther || to != "/#/oidc?code=a%26b&state=in.x" {
		t.Errorf("sent to %q", to)
	}
}

func TestProviderToken(t *testing.T) {
	e, p := newEnv(t), newIDP(t)
	e.useProvider(p)
	ada := e.addUser("ada", core.RoleViewer)
	good := p.sign
	stranger, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	set := func(k string, v any) func(obj) string {
		return func(c obj) string { c[k] = v; return good(c) }
	}
	for name, sign := range map[string]func(obj) string{
		"another key":  func(c obj) string { return p.rs256(c, stranger) },
		"no signature": func(c obj) string { return b64(obj{"alg": "none"}) + "." + b64(c) + "." },
		"changed later": func(c obj) string {
			q := strings.Split(good(c), ".")
			c["sub"] = "x"
			return q[0] + "." + b64(c) + "." + q[2]
		},
		"public as secret": func(c obj) string { return hs256(c, testKey().PublicKey.N.Bytes()) },
		"other issuer":     set("iss", "https://evil.test"),
		"other client":     set("aud", "somebody"),
		"among others":     set("aud", []string{testClient, "somebody"}),
		"other party":      set("azp", "somebody"),
		"expired":          set("exp", time.Now().Add(-time.Hour).Unix()),
		"from the future":  set("iat", time.Now().Add(time.Hour).Unix()),
		"other sign-in":    set("nonce", "x"),
		"nobody":           set("sub", ""),
		"not a token":      func(obj) string { return "hello" },
	} {
		p.sign = sign
		e.s.limit.reset(guardProvider.ip, "192.0.2.1")
		if r := e.visitor().through(p, "s", ada.email, nil); r.errorCode() != "provider_failed" {
			t.Errorf("%s: got %d %s", name, r.code, r.raw)
		}
	}
	e.s.limit.reset(guardProvider.ip, "192.0.2.1")
	p.sign = func(c obj) string { c["aud"], c["azp"] = []string{testClient, "somebody"}, testClient; return good(c) }
	if r := e.visitor().through(p, "s", ada.email, nil); r.code != 200 {
		t.Errorf("a token for two was refused: %s", r.raw)
	}
}

func hs256(claims obj, key []byte) string {
	text := b64(obj{"alg": "HS256", "kid": "one"}) + "." + b64(claims)
	m := hmac.New(sha256.New, key)
	m.Write([]byte(text))
	return text + "." + b64(m.Sum(nil))
}

func TestSignatures(t *testing.T) {
	text := []byte("a.b")
	sum := sha256.Sum256(text)
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	r, s, err := ecdsa.Sign(rand.Reader, ec, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	point, err := ec.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	edPub, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pss, err := rsa.SignPSS(rand.Reader, testKey(), crypto.SHA256, sum[:], &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
	if err != nil {
		t.Fatal(err)
	}
	keys := []webKey{
		{Kty: "EC", Kid: "e", Crv: "P-256", X: b64(point[1:33]), Y: b64(point[33:])},
		{Kty: "OKP", Kid: "d", Crv: "Ed25519", X: b64([]byte(edPub))},
		{Kty: "RSA", Kid: "r", N: b64(testKey().N.Bytes()), E: b64([]byte{1, 0, 1})},
	}
	for alg, sig := range map[string][]byte{"ES256": append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...), "EdDSA": ed25519.Sign(edKey, text), "PS256": pss} {
		if !signed(alg, "", keys, text, sig) {
			t.Errorf("%s: a right signature was refused", alg)
		}
		if signed(alg, "", keys, []byte("a.c"), sig) || signed(alg, "zzz", keys, text, sig) || signed(alg, "", keys, text, sig[1:]) || signed("none", "", keys, text, sig) || signed("RS1", "", keys, text, sig) {
			t.Errorf("%s: a wrong signature was accepted", alg)
		}
	}
	small, _ := new(big.Int).SetString(strings.Repeat("9", 300), 10)
	if (webKey{Kty: "RSA", N: b64(small.Bytes()), E: b64([]byte{1, 0, 1})}).rsa() != nil {
		t.Error("a short RSA key was accepted")
	}
}

func TestProviderSettings(t *testing.T) {
	e, p := newEnv(t), newIDP(t)
	e.useProvider(p)
	owner, admin := e.login(e.addUser("own2", core.RoleOwner)), e.login(e.addUser("adm", core.RoleAdmin))
	set := func(c *client, status int, code string, change obj) {
		t.Helper()
		body := obj{"issuer": p.srv.URL, "clientId": testClient, "name": "Work"}
		for k, v := range change {
			body[k] = v
		}
		c.want(status, code, "PUT", "/settings/oidc", body)
	}
	set(admin, 403, "only_owner", nil) // or an administrator could let themself in as the owner
	admin.want(403, "only_owner", "DELETE", "/settings/oidc", nil)
	set(owner, 400, "bad_issuer", obj{"issuer": "http://login.example.com"})
	set(owner, 400, "bad_client", obj{"clientId": " "})
	p.doc = func(d obj) { d["issuer"] = "https://evil.test" }
	set(owner, 400, "provider_failed", nil)
	p.doc = func(d obj) { d["token_endpoint"] = "http://login.example.com/token" }
	set(owner, 400, "provider_failed", nil)
	p.doc = nil

	r := owner.want(200, "", "GET", "/settings/oidc", nil)
	if strings.Contains(r.raw, "s3cret") || r.body["hasSecret"] != true || r.str("callback") != "http://example.com/api/v1/auth/oidc/callback" {
		t.Errorf("settings: %s", r.raw)
	}
	ada := e.addUser("ada", core.RoleViewer)
	set(owner, 200, "", obj{"name": ""}) // keeps the secret
	if r := e.visitor().through(p, "s", ada.email, nil); r.code != 200 {
		t.Fatalf("the secret was lost: %s", r.raw)
	}
	if e.visitor().want(200, "", "GET", "/auth/oidc", nil).str("name") != "127.0.0.1" {
		t.Error("a provider without a name is not shown by its host")
	}
	p.noAuth = true
	set(owner, 200, "", obj{"clientSecret": ""})
	if r := e.visitor().through(p, "s", ada.email, nil); r.code != 200 {
		t.Errorf("a client without a secret: %s", r.raw)
	}
	set(owner, 200, "", obj{"clientId": "another"})
	if e.scan(`SELECT count(*) FROM user_identities`) != 0 {
		t.Error("connections of another client still count")
	}
	owner.want(200, "", "DELETE", "/settings/oidc", nil)
	e.visitor().want(404, "no_provider", "POST", "/auth/oidc/start", nil)

	e.clock.add(confirmFor + time.Second)
	set(owner, 403, "confirm_required", nil)
}

func TestProviderLink(t *testing.T) {
	e, p := newEnv(t), newIDP(t)
	e.useProvider(p)
	ada, bob := e.login(e.addUser("ada", core.RoleViewer)), e.login(e.addUser("bob", core.RoleViewer))
	link := func(c *client, subject string) reply {
		t.Helper()
		back := p.visit(c.want(200, "", "POST", "/me/oidc/start", nil).str("url"), subject, "private@elsewhere.test")
		p.claims["email_verified"] = false // they are signed in, so the address does not matter
		return c.do("POST", "/me/oidc", back)
	}
	if r := link(ada, "sub-1"); r.code != 200 {
		t.Fatalf("not connected: %s", r.raw)
	}
	if r := ada.want(200, "", "GET", "/me/oidc", nil); r.body["connected"] != true || r.body["onlyWay"] != false || r.str("email") != "private@elsewhere.test" {
		t.Errorf("shown as %s", r.raw)
	}
	if r := link(ada, "sub-2"); r.errorCode() != "other_identity" {
		t.Errorf("a second connection: %s", r.raw)
	}
	if r := link(bob, "sub-1"); r.errorCode() != "identity_taken" {
		t.Errorf("one identity for two people: %s", r.raw)
	}
	// The trip of ada does not connect the account of bob, even in the same browser.
	back := p.visit(ada.want(200, "", "POST", "/me/oidc/start", nil).str("url"), "sub-3", "x@y.test")
	bob.trip = ada.trip
	bob.want(400, "trip_expired", "POST", "/me/oidc", back)
	if r := e.visitor().through(p, "sub-1", "", nil); r.code != 200 {
		t.Errorf("connected, but not let in: %s", r.raw)
	}
	ada.want(200, "", "DELETE", "/me/oidc", nil)
	if r := e.visitor().through(p, "sub-1", "private@elsewhere.test", nil); r.errorCode() != "no_account" {
		t.Errorf("still connected: %s", r.raw)
	}
	e.clock.add(confirmFor + time.Second)
	bob.want(403, "confirm_required", "POST", "/me/oidc/start", nil)
}
