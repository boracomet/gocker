package proxy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/acme"
)

// authority is a small certificate authority that speaks just enough of RFC 8555. It really visits
// the proxy to check a name, like Let's Encrypt does, but believes every signature.
type authority struct {
	t        *testing.T
	srv      *httptest.Server
	key      *ecdsa.PrivateKey
	root     *x509.Certificate
	kinds    []string // the checks it offers
	http     func() string
	https    func() string
	mu       sync.Mutex
	orders   []string // names somebody ordered a certificate for
	contacts []string
	csr      []byte
	state    string // of the newest authorization
	refuse   string // problem type for new orders
	detail   string // what it says about that
	deny     string // problem type of every check; it does not visit then
	only     string // the kind of check that is meant, "" = all
	checks   []string
	accounts int           // made here
	eab      string        // the only account it ties ours to, and only once; its secret is "secret"
	noMail   bool          // refuses accounts with a contact
	shift    time.Duration // how far its clock is ahead of ours
}

func newAuthority(t *testing.T, kinds ...string) *authority {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test CA"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	root, _ := x509.ParseCertificate(der)
	a := &authority{t: t, key: key, root: root, kinds: kinds, detail: "no"}
	a.srv = httptest.NewServer(a)
	t.Cleanup(a.srv.Close)
	return a
}

func (a *authority) client() *acme.Client { return &acme.Client{DirectoryURL: a.srv.URL + "/dir"} }

func (a *authority) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.orders)
}

func (a *authority) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	w.Header().Set("Replay-Nonce", "n")
	payload := map[string]any{}
	if r.Method == http.MethodPost {
		var jws struct{ Payload string }
		_ = json.NewDecoder(r.Body).Decode(&jws)
		raw, _ := base64.RawURLEncoding.DecodeString(jws.Payload)
		_ = json.Unmarshal(raw, &payload)
	}
	url, name := a.srv.URL, ""
	if len(a.orders) > 0 {
		name = a.orders[len(a.orders)-1]
	}
	answer := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	order := func(state string) map[string]any {
		return map[string]any{"status": state, "authorizations": []string{url + "/authz"}, "finalize": url + "/finalize", "certificate": url + "/cert"}
	}
	var challenges []any
	for _, kind := range a.kinds {
		c := map[string]any{"type": kind, "url": url + "/challenge/" + kind, "token": "token-1", "status": a.state}
		if a.state == "invalid" {
			c["error"] = map[string]any{"type": a.deny, "detail": "the real reason", "status": 403}
		}
		challenges = append(challenges, c)
	}
	switch r.URL.Path {
	case "/dir":
		answer(200, map[string]string{"newNonce": url + "/nonce", "newAccount": url + "/account", "newOrder": url + "/order"})
	case "/account":
		if payload["onlyReturnExisting"] == true && a.accounts == 0 {
			answer(400, map[string]string{"type": "urn:ietf:params:acme:error:accountDoesNotExist"})
			return
		}
		if a.eab != "" && payload["onlyReturnExisting"] != true {
			bound, _ := payload["externalAccountBinding"].(map[string]any)
			if bound == nil {
				answer(403, map[string]string{"type": "urn:ietf:params:acme:error:externalAccountRequired"})
				return
			}
			head, _ := base64.RawURLEncoding.DecodeString(bound["protected"].(string))
			mac := hmac.New(sha256.New, []byte("secret"))
			_, _ = io.WriteString(mac, bound["protected"].(string)+"."+bound["payload"].(string))
			if !strings.Contains(string(head), `"`+a.eab+`"`) || base64.RawURLEncoding.EncodeToString(mac.Sum(nil)) != bound["signature"] || a.accounts > 0 {
				answer(403, map[string]string{"type": "urn:ietf:params:acme:error:unauthorized", "detail": "no such key"})
				return
			}
		}
		if c, ok := payload["contact"].([]any); ok {
			a.contacts = append(a.contacts, fmt.Sprint(c...))
			if a.noMail {
				answer(400, map[string]string{"type": "urn:ietf:params:acme:error:invalidContact", "detail": "no such domain"})
				return
			}
		}
		w.Header().Set("Location", url+"/account/1")
		if payload["onlyReturnExisting"] == true {
			answer(200, map[string]string{"status": "valid"})
			return
		}
		a.accounts++
		answer(201, map[string]string{"status": "valid"})
	case "/order":
		if a.refuse != "" {
			answer(429, map[string]string{"type": a.refuse, "detail": a.detail})
			return
		}
		id := payload["identifiers"].([]any)[0].(map[string]any)
		a.orders, a.state = append(a.orders, id["value"].(string)), "pending"
		w.Header().Set("Location", url+"/order/1")
		answer(201, order("pending"))
	case "/order/1":
		w.Header().Set("Location", url+"/order/1")
		answer(200, order("ready"))
	case "/authz":
		answer(200, map[string]any{"status": a.state, "identifier": map[string]string{"type": "dns", "value": name}, "challenges": challenges})
	case "/challenge/" + checkHTTP, "/challenge/" + checkTLS, "/challenge/" + checkDNS:
		kind := strings.TrimPrefix(r.URL.Path, "/challenge/")
		a.checks = append(a.checks, kind)
		if a.state = "invalid"; a.deny == "" || a.only != "" && a.only != kind {
			a.state = "valid"
			if err := a.visit(name, kind); err != nil {
				a.t.Errorf("the check of %s failed: %v", name, err)
			}
		}
		answer(200, map[string]any{"type": kind, "url": url + r.URL.Path, "token": "token-1", "status": "processing"})
	case "/finalize":
		a.csr, _ = base64.RawURLEncoding.DecodeString(payload["csr"].(string))
		w.Header().Set("Location", url+"/order/1")
		answer(200, order("valid"))
	case "/cert":
		w.Header().Set("Content-Type", "application/pem-certificate-chain")
		_, _ = w.Write(a.issue())
	}
}

func (a *authority) issue() []byte {
	req, err := x509.ParseCertificateRequest(a.csr)
	if err != nil {
		a.t.Error(err)
		return nil
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: req.DNSNames, NotBefore: time.Now().Add(a.shift - time.Hour), NotAfter: time.Now().Add(a.shift + 20*time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, a.root, req.PublicKey, a.key)
	if err != nil {
		a.t.Error(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func (a *authority) visit(name, kind string) error {
	if kind == checkDNS || a.https == nil { // it has nowhere to look
		return nil
	}
	if kind == checkTLS {
		c, err := tls.Dial("tcp", a.https(), &tls.Config{ServerName: name, NextProtos: []string{acme.ALPNProto}, InsecureSkipVerify: true})
		if err != nil {
			return err
		}
		defer c.Close()
		return c.ConnectionState().PeerCertificates[0].VerifyHostname(name)
	}
	req, _ := http.NewRequest("GET", "http://"+a.http()+challengePath+"token-1", nil)
	req.Host = name
	res, err := http.DefaultTransport.RoundTrip(req) // a redirect would count as a failure
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if b, _ := io.ReadAll(res.Body); res.StatusCode != 200 || !strings.HasPrefix(string(b), "token-1.") {
		return fmt.Errorf("status %d, body %q", res.StatusCode, b)
	}
	return nil
}
