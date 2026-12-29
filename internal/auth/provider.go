package auth

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// This file speaks OpenID Connect with a sign-in provider (Google, Entra ID, Keycloak, Authentik …). It knows nothing
// about the people of the panel.

const (
	providerTimeout = 15 * time.Second
	maxProviderBody = 1 << 20
	knowEndpoints   = time.Hour
	knowFailure     = 10 * time.Second
	clockSlack      = 2 * time.Minute // clocks of two machines never agree
	providerMaxAge  = time.Minute     // how recently the provider must have authenticated the person
	minRSABits      = 2048
)

// errProvider wraps everything that is wrong with the provider or its answer. The text is for the person who sets it up.
var errProvider = errors.New("sign-in provider")

func badProvider(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{errProvider}, args...)...)
}

// endpoints is what a provider says about itself at /.well-known/openid-configuration.
type endpoints struct {
	Issuer        string   `json:"issuer"`
	Authorization string   `json:"authorization_endpoint"`
	Token         string   `json:"token_endpoint"`
	Keys          string   `json:"jwks_uri"`
	TokenAuth     []string `json:"token_endpoint_auth_methods_supported"`
	Scopes        []string `json:"scopes_supported"`
}

// identity is a person as the provider knows them.
type identity struct {
	issuer, subject string
	email           string
	verified        bool // the provider checked that the address belongs to them
	unsaid          bool // it says nothing about that, neither yes nor no
	believed        bool // verified only because the owner of this panel says that its addresses are right
	workspace       bool // the account belongs to a company at Google
	name, locale    string
	groups          []string  // and roles
	manyGroups      bool      // more groups than fit into the token, so none are named
	at              time.Time // when they last proved who they are, zero when it does not say
}

const google = "https://accounts.google.com"

// domain is the one of the address, when having an account there means belonging to it. Where everybody can have an
// account it stays when they leave the company, unless the company itself gave it out.
func (w identity) domain() string {
	_, domain, _ := strings.Cut(w.email, "@")
	if !w.verified || openToWorld(w.issuer) && !w.workspace {
		return ""
	}
	return domain
}

// openToWorld tells that everybody can make an account at a provider.
func openToWorld(issuer string) bool {
	switch hostOf(issuer) {
	case "accounts.google.com", "gitlab.com", "appleid.apple.com", "www.linkedin.com", "api.login.yahoo.com", "id.twitch.tv", "access.line.me", "www.facebook.com", "slack.com":
		return true
	}
	return strings.Contains(issuer, "/9188040d-6c67-4c5b-b112-36a304b66dad/") // private accounts at Microsoft
}

type providerClient struct {
	http *http.Client
	now  func() time.Time

	mu     sync.Mutex // one question at a time
	known  map[string]knownProvider
	failed failedProvider
}

// failedProvider lets nobody wait again for a provider that did not answer a moment ago.
type failedProvider struct {
	issuer string
	at     time.Time
	err    error
}

type knownProvider struct {
	endpoints
	asked time.Time
}

func newProviderClient(now func() time.Time) *providerClient {
	return &providerClient{now: now, known: map[string]knownProvider{}, http: &http.Client{
		Timeout: providerTimeout,
		// The code and the secret go to the address the provider named and nowhere else.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// safeURL accepts https, and http only for this very machine.
func safeURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return nil, false
	}
	if u.Scheme == "https" {
		return u, true
	}
	host := u.Hostname()
	ip, err := netip.ParseAddr(host)
	return u, u.Scheme == "http" && (host == "localhost" || strings.HasSuffix(host, ".localhost") || err == nil && ip.IsLoopback())
}

// find asks the provider for its addresses. It remembers them for a while, so that strangers on the sign-in page
// cannot make this machine ask again and again.
func (p *providerClient) find(ctx context.Context, issuer string, fresh bool) (endpoints, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if k, ok := p.known[issuer]; ok && !fresh && p.now().Sub(k.asked).Abs() < knowEndpoints {
		return k.endpoints, nil
	}
	if f := p.failed; f.issuer == issuer && !fresh && p.now().Sub(f.at).Abs() < knowFailure {
		return endpoints{}, f.err
	}
	e, err := p.look(context.WithoutCancel(ctx), issuer) // somebody who leaves is no failure of the provider
	if err != nil {
		p.failed = failedProvider{issuer, p.now(), err}
		return e, err
	}
	clear(p.known) // there is only one provider; an older one is of no use any more
	p.known[e.Issuer], p.failed = knownProvider{e, p.now()}, failedProvider{}
	return e, nil
}

func (p *providerClient) look(ctx context.Context, issuer string) (endpoints, error) {
	if _, ok := safeURL(issuer); !ok {
		return endpoints{}, badProvider("the address must start with https://")
	}
	var e endpoints
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(issuer, "/")+"/.well-known/openid-configuration", nil)
	if err != nil {
		return e, err
	}
	if err := p.ask(req, &e); err != nil {
		return e, err
	}
	// Whoever answers in the name of another issuer could sign people in as somebody else.
	if strings.TrimRight(e.Issuer, "/") != strings.TrimRight(issuer, "/") {
		return e, badProvider("it calls itself %q", shorten(e.Issuer))
	}
	for _, raw := range []string{e.Authorization, e.Token, e.Keys} {
		if _, ok := safeURL(raw); !ok {
			return e, badProvider("it names an address that is not https: %q", shorten(raw))
		}
	}
	return e, nil
}

// ask sends a request and reads the JSON of a good answer.
func (p *providerClient) ask(req *http.Request, into any) error {
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "gocker")
	res, err := p.http.Do(req)
	if err != nil {
		var u *url.Error
		if errors.As(err, &u) { // without the address, which the reader knows
			err = u.Err
		}
		return badProvider("no answer from %s: %v", req.URL.Host, err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxProviderBody))
	if err != nil {
		return badProvider("the answer of %s broke off: %v", req.URL.Host, err)
	}
	if res.StatusCode != http.StatusOK {
		var e struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		_ = json.Unmarshal(body, &e)
		return badProvider("%s answered %d %s", req.URL.Host, res.StatusCode, shorten(strings.TrimSpace(e.Error+" "+e.Description)))
	}
	if err := json.Unmarshal(body, into); err != nil {
		return badProvider("%s did not answer with JSON", req.URL.Host)
	}
	return nil
}

// shorten makes words of the provider fit for one line.
func shorten(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	return cut(s, 200)
}

// client is this panel as the provider knows it.
type oidcClient struct{ id, secret string }

// trip is one way to the provider and back.
type trip struct {
	State    string `json:"state"`
	Nonce    string `json:"nonce"`
	Verifier string `json:"verifier"`
	Redirect string `json:"redirect"`

	groups bool // ask for the groups of the person, where the provider only names them then
	again  bool // they have to prove who they are, also when the provider still knows them
}

// address is where the browser goes to sign in.
func (e endpoints) address(cl oidcClient, t trip) (string, error) {
	u, err := url.Parse(e.Authorization)
	if err != nil {
		return "", err
	}
	q, scope := u.Query(), "openid email profile"
	if t.groups && slices.Contains(e.Scopes, "groups") {
		scope += " groups"
	}
	if t.again {
		q.Set("max_age", strconv.FormatInt(int64(providerMaxAge/time.Second), 10))
	}
	for k, v := range map[string]string{
		"response_type": "code", "client_id": cl.id, "redirect_uri": t.Redirect, "scope": scope,
		"state": t.State, "nonce": t.Nonce, "code_challenge": challengeS256(t.Verifier), "code_challenge_method": "S256",
	} {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// redeem turns the code the browser brought back into the person it stands for.
func (p *providerClient) redeem(ctx context.Context, e endpoints, cl oidcClient, t trip, code string) (identity, error) {
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {t.Redirect}, "code_verifier": {t.Verifier}}
	inBody := cl.secret == "" || !slices.Contains(e.TokenAuth, "client_secret_basic") && slices.Contains(e.TokenAuth, "client_secret_post")
	if inBody {
		form.Set("client_id", cl.id)
		if cl.secret != "" {
			form.Set("client_secret", cl.secret)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.Token, strings.NewReader(form.Encode()))
	if err != nil {
		return identity{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if !inBody {
		req.SetBasicAuth(url.QueryEscape(cl.id), url.QueryEscape(cl.secret))
	}
	var answer struct {
		IDToken string `json:"id_token"`
	}
	if err := p.ask(req, &answer); err != nil {
		return identity{}, err
	}
	if req, err = http.NewRequestWithContext(ctx, http.MethodGet, e.Keys, nil); err != nil {
		return identity{}, err
	}
	var keys struct {
		Keys []webKey `json:"keys"`
	}
	if err := p.ask(req, &keys); err != nil {
		return identity{}, err
	}
	return readIDToken(answer.IDToken, keys.Keys, e.Issuer, cl.id, t.Nonce, p.now())
}

// webKey is a public key of the provider (JWK).
type webKey struct {
	Kid string `json:"kid"`
	Kty string `json:"kty"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	Crv string `json:"crv"`
	N   string `json:"n"`
	E   string `json:"e"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// audience is written as one word or as a list.
type audience []string

func (a *audience) UnmarshalJSON(b []byte) error {
	if bytes.HasPrefix(b, []byte(`"`)) {
		*a = audience{""}
		return json.Unmarshal(b, &(*a)[0])
	}
	return json.Unmarshal(b, (*[]string)(a))
}

// truth reads a boolean that some providers send as text.
type truth bool

func (t *truth) UnmarshalJSON(b []byte) error {
	*t = truth(slices.Contains([]string{"true", `"true"`, "1", `"1"`}, strings.ToLower(string(b))))
	return nil
}

// someWords reads a list that some providers send as one word.
type someWords []string

func (w *someWords) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*w = someWords{one}
		return nil
	}
	_ = json.Unmarshal(b, (*[]string)(w)) // anything else names no group, and is no reason to keep somebody out
	return nil
}

// readIDToken checks who signed the token, for whom, when and for which sign-in, and returns the person in it.
func readIDToken(token string, keys []webKey, issuer, client, nonce string, now time.Time) (who identity, err error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return who, badProvider("it sent no ID token")
	}
	var raw [3][]byte
	for i, p := range parts {
		if raw[i], err = base64.RawURLEncoding.DecodeString(p); err != nil {
			return who, badProvider("its ID token is not readable")
		}
	}
	var head struct {
		Alg  string   `json:"alg"`
		Kid  string   `json:"kid"`
		Crit []string `json:"crit"`
	}
	if err := json.Unmarshal(raw[0], &head); err != nil || len(head.Crit) > 0 {
		return who, badProvider("its ID token is not readable")
	}
	if !signed(head.Alg, head.Kid, keys, []byte(parts[0]+"."+parts[1]), raw[2]) {
		return who, badProvider("the signature of its ID token (%s) does not fit any of its keys", shorten(head.Alg))
	}
	var c struct {
		Issuer   string          `json:"iss"`
		Subject  string          `json:"sub"`
		Audience audience        `json:"aud"`
		Party    string          `json:"azp"`
		Expires  float64         `json:"exp"`
		Issued   float64         `json:"iat"`
		Nonce    string          `json:"nonce"`
		Email    string          `json:"email"`
		Verified *truth          `json:"email_verified"`
		EntraOwn truth           `json:"xms_edov"` // Entra ID: the domain of the address was proven
		Google   string          `json:"hd"`       // Google: the company the account belongs to
		Name     string          `json:"name"`
		Locale   json.RawMessage `json:"locale"` // LinkedIn sends more than a word

		Groups   someWords       `json:"groups"`
		Roles    someWords       `json:"roles"`
		Aside    json.RawMessage `json:"_claim_names"` // what Entra ID left out because it was too much
		ProvedAt float64         `json:"auth_time"`
	}
	if err := json.Unmarshal(raw[1], &c); err != nil {
		return who, badProvider("its ID token is not readable")
	}
	at := func(sec float64) time.Time { return time.Unix(int64(sec), 0) }
	switch {
	case c.Issuer != issuer:
		return who, badProvider("its ID token comes from %q", shorten(c.Issuer))
	case !slices.Contains(c.Audience, client), len(c.Audience) > 1 && c.Party != client, c.Party != "" && c.Party != client:
		return who, badProvider("its ID token is meant for another program")
	case !at(c.Expires).After(now.Add(-clockSlack)), at(c.Issued).After(now.Add(clockSlack)):
		return who, badProvider("its ID token is not valid now; is the clock of this machine right?")
	case c.Nonce == "" || c.Nonce != nonce:
		return who, badProvider("its ID token belongs to another sign-in")
	case c.Subject == "" || len(c.Subject) > 255 || hasHidden(c.Subject):
		return who, badProvider("its ID token names nobody")
	}
	who = identity{issuer: c.Issuer, subject: c.Subject, email: normalEmail(c.Email), name: c.Name, workspace: c.Google != "", groups: slices.Concat(c.Groups, c.Roles)}
	who.verified = emailRule.MatchString(who.email) && (c.Verified != nil && bool(*c.Verified) || c.Verified == nil && bool(c.EntraOwn))
	who.unsaid = c.Verified == nil && !who.verified
	_ = json.Unmarshal(c.Locale, &who.locale)
	who.manyGroups = bytes.Contains(c.Aside, []byte(`"groups"`))
	if c.ProvedAt > 0 {
		who.at = at(c.ProvedAt)
	}
	return who, nil
}

// signed reports whether one of the keys made the signature. Only algorithms with a public key count: with "none" or
// HS256 anybody could write a token.
func signed(alg, kid string, keys []webKey, text, sig []byte) bool {
	hash := map[string]crypto.Hash{"256": crypto.SHA256, "384": crypto.SHA384, "512": crypto.SHA512}[strings.TrimLeft(alg, "RSPE")]
	for _, k := range keys {
		if kid != "" && k.Kid != "" && k.Kid != kid || k.Use != "" && k.Use != "sig" || k.Alg != "" && k.Alg != alg {
			continue
		}
		var sum []byte
		if hash != 0 {
			h := hash.New()
			h.Write(text)
			sum = h.Sum(nil)
		}
		switch alg {
		case "RS256", "RS384", "RS512":
			if pub := k.rsa(); pub != nil && rsa.VerifyPKCS1v15(pub, hash, sum, sig) == nil {
				return true
			}
		case "PS256", "PS384", "PS512":
			if pub := k.rsa(); pub != nil && rsa.VerifyPSS(pub, hash, sum, sig, nil) == nil {
				return true
			}
		case "ES256", "ES384":
			pub := k.ecdsa(map[string]string{"ES256": "P-256", "ES384": "P-384"}[alg])
			if pub == nil {
				continue
			}
			if n := (pub.Curve.Params().BitSize + 7) / 8; len(sig) == 2*n &&
				ecdsa.Verify(pub, sum, new(big.Int).SetBytes(sig[:n]), new(big.Int).SetBytes(sig[n:])) {
				return true
			}
		case "EdDSA":
			x, err := base64.RawURLEncoding.DecodeString(k.X)
			if k.Kty == "OKP" && k.Crv == "Ed25519" && err == nil && len(x) == ed25519.PublicKeySize && ed25519.Verify(x, text, sig) {
				return true
			}
		}
	}
	return false
}

func (k webKey) rsa() *rsa.PublicKey {
	n, err1 := base64.RawURLEncoding.DecodeString(k.N)
	e, err2 := base64.RawURLEncoding.DecodeString(k.E)
	if k.Kty != "RSA" || err1 != nil || err2 != nil || len(e) == 0 || len(e) > 4 {
		return nil
	}
	pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	if pub.N.BitLen() < minRSABits || pub.N.BitLen() > 8192 || pub.E < 3 {
		return nil
	}
	return pub
}

func (k webKey) ecdsa(curve string) *ecdsa.PublicKey {
	x, err1 := base64.RawURLEncoding.DecodeString(k.X)
	y, err2 := base64.RawURLEncoding.DecodeString(k.Y)
	if k.Kty != "EC" || k.Crv != curve || err1 != nil || err2 != nil {
		return nil
	}
	c := elliptic.P256()
	if curve == "P-384" {
		c = elliptic.P384()
	}
	n := (c.Params().BitSize + 7) / 8
	if len(x) != n || len(y) != n {
		return nil
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(c, slices.Concat([]byte{4}, x, y)) // refuses a point beside the curve
	if err != nil {
		return nil
	}
	return pub
}

// hostOf is how people know a provider that has no name of its own.
func hostOf(issuer string) string {
	u, err := url.Parse(issuer)
	if err != nil {
		return issuer
	}
	if h, _, err := net.SplitHostPort(u.Host); err == nil {
		return h
	}
	return u.Host
}
