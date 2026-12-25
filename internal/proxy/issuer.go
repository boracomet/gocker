package proxy

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// The ways in which the authority can check that a name leads here.
const (
	checkTLS  = "tls-alpn-01"
	checkHTTP = "http-01"
	checkDNS  = "dns-01"
)

// patientFor is how long a new DNS record may take when a name can be proven in another way too. It is a little more than
// it takes Prover to find out that this machine may not ask name servers.
const patientFor = 6 * time.Minute

// issuer gets certificates from Let's Encrypt, or from another authority that speaks RFC 8555.
type issuer struct {
	files certFiles
	email func() string
	kinds func(host string) []string
	dns   Prover

	authority func() core.Authority // may be nil
	usual     acme.Client           // for Let's Encrypt

	account sync.Mutex // held while the account is made
	at      core.Authority
	client  *acme.Client // for the authority in at, nil until it knows our key

	mu     sync.Mutex
	tokens map[string]string           // what the authority wants to see over http, by path
	proofs map[string]*tls.Certificate // and over TLS, by host
}

func newIssuer(o Options, kinds func(host string) []string) *issuer {
	i := &issuer{
		files: certFiles(o.CertDir), email: o.Email, kinds: kinds, dns: o.DNS, authority: o.Authority,
		usual:  acme.Client{DirectoryURL: acme.LetsEncryptURL},
		tokens: map[string]string{}, proofs: map[string]*tls.Certificate{},
	}
	if o.ACME != nil {
		i.usual.DirectoryURL, i.usual.HTTPClient = o.ACME.DirectoryURL, o.ACME.HTTPClient
	}
	return i
}

// again tells the ACME client how long to wait before it repeats a request; 0 = give up. Without this
// it would keep asking for minutes, even when the authority has just told us to stop.
func again(n int, _ *http.Request, res *http.Response) time.Duration {
	if n > 3 || res.StatusCode == http.StatusTooManyRequests {
		return 0
	}
	return time.Second << (n - 1)
}

// checksFailed means that the authority looked at a name and was not convinced.
type checksFailed struct {
	count int // it only allows a few of them
	err   error
}

func (e *checksFailed) Error() string { return e.err.Error() }
func (e *checksFailed) Unwrap() error { return e.err }

// issue gets a new certificate and returns it as it is kept on disk.
func (i *issuer) issue(ctx context.Context, host string) ([]byte, error) {
	client, err := i.join(ctx)
	if err != nil {
		return nil, err
	}
	failed := &checksFailed{}
	for kinds := i.kinds(host); len(kinds) > 0; { // a failed check ends the order, so the next kind gets a new one
		order, err := client.AuthorizeOrder(ctx, acme.DomainIDs(host))
		could := kinds
		if err == nil {
			order, kinds, err = i.prove(ctx, client, order, host, kinds)
		}
		if err == nil {
			return i.fetch(ctx, client, order, host)
		}
		var no *acme.AuthorizationError
		if !errors.As(err, &no) {
			failed.err = errors.Join(failed.err, err)
			break
		}
		failed.count++
		e := explainCheck(no)
		if tried := could[len(could)-len(kinds)-1]; tried == checkDNS && e != errCAA {
			if len(kinds) > 0 { // that says nothing about the ports, and the owner can do more about those
				slog.Warn("the authority did not see a DNS record, proving the name in another way", "host", host, "err", err)
				continue
			}
			err = errRecord.With(err)
		}
		failed.err = errors.Join(failed.err, err)
		if e == errCAA || e == errDNS {
			break // it would end the same way with every kind
		}
	}
	if failed.count == 0 {
		return nil, failed.err
	}
	return nil, failed
}

// join returns a client for the authority that is chosen now and tells that authority our key, once per start.
func (i *issuer) join(ctx context.Context) (*acme.Client, error) {
	var at core.Authority
	if i.authority != nil {
		at = i.authority()
	}
	i.account.Lock()
	defer i.account.Unlock()
	if i.client != nil && i.at == at {
		return i.client, nil
	}
	client, err := i.register(ctx, at)
	if err != nil {
		return nil, err
	}
	i.client, i.at = client, at
	return client, nil
}

// elsewhere tells that it is not Let's Encrypt.
func (i *issuer) elsewhere() bool { return i.authority != nil && i.authority().URL != "" }

// register makes our account at an authority, or finds the one from before.
func (i *issuer) register(ctx context.Context, at core.Authority) (*acme.Client, error) {
	hc := &http.Client{Timeout: 30 * time.Second}
	client := &acme.Client{DirectoryURL: at.URL, UserAgent: "gocker", RetryBackoff: again, HTTPClient: hc}
	file := accountFile
	if at.URL == "" {
		client.DirectoryURL = i.usual.DirectoryURL
		if i.usual.HTTPClient != nil {
			hc.Transport = i.usual.HTTPClient.Transport
		}
	} else {
		hc.Transport = httpx.Careful()
		sum := sha256.Sum256([]byte(at.URL + "\n" + at.KeyID)) // another account there is another key here
		file += "-" + hex.EncodeToString(sum[:6])
	}
	if at.Root != "" {
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		pool.AppendCertsFromPEM([]byte(at.Root))
		tr := httpx.Careful()
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
		hc.Transport = tr
	}
	if at.URL != "" { // a wrong address is not the fault of the key
		_, err := client.Discover(ctx)
		var p *acme.Error
		var u *url.Error
		switch {
		case errors.As(err, &p) && (p.StatusCode >= 500 || p.StatusCode == http.StatusTooManyRequests):
			return nil, errOffline.With(err)
		case err != nil && !errors.As(err, &u) && ctx.Err() == nil:
			return nil, errNotACME.With(err)
		case err != nil:
			return nil, err
		}
	}
	key, err := i.files.account(file)
	if err != nil {
		return nil, err
	}
	client.Key = key
	a := &acme.Account{}
	if at.KeyID != "" {
		// Many authorities take such a key only once, so an account that is there already must not show it again.
		if _, err := client.GetReg(ctx, ""); err == nil {
			return client, nil
		} else if p := (*acme.Error)(nil); !errors.Is(err, acme.ErrNoAccount) && !errors.As(err, &p) {
			return nil, err
		}
		secret, err := core.MACKey(at.Key)
		if err != nil {
			return nil, errAccountKey.With(err)
		}
		a.ExternalAccountBinding = &acme.ExternalAccountBinding{KID: at.KeyID, Key: secret}
	}
	if i.email != nil {
		if mail := i.email(); mail != "" {
			a.Contact = []string{"mailto:" + mail}
		}
	}
	_, err = client.Register(ctx, a, acme.AcceptTOS)
	var p *acme.Error
	if errors.As(err, &p) && a.Contact != nil && strings.HasSuffix(p.ProblemType, "Contact") {
		// It does not like the address (invalidContact, unsupportedContact). The certificate matters more.
		_, err = client.Register(ctx, &acme.Account{ExternalAccountBinding: a.ExternalAccountBinding}, acme.AcceptTOS)
	}
	if err == nil || errors.Is(err, acme.ErrAccountAlreadyExists) {
		return client, nil
	}
	if errors.As(err, &p) && p.StatusCode < 500 {
		switch kind := kindOf(p); {
		case kind == "externalaccountrequired":
			return nil, errKeyNeeded.With(err)
		case at.KeyID != "" && kind != "ratelimited" && kind != "badnonce":
			return nil, errAccountKey.With(err)
		}
	}
	return nil, err
}

var errNotOffered = errors.New("the authority offers no check that can work here")

// prove lets the authority check that the name leads to this server. It uses the first kind that the authority
// offers and returns those that are left for another try.
func (i *issuer) prove(ctx context.Context, client *acme.Client, order *acme.Order, host string, kinds []string) (*acme.Order, []string, error) {
	if order.Status == acme.StatusReady {
		return order, nil, nil // it remembers an earlier check
	}
	for _, url := range order.AuthzURLs { // one, because there is one name
		z, err := client.GetAuthorization(ctx, url)
		if err != nil {
			return nil, nil, err
		}
		if z.Status == acme.StatusValid {
			continue
		}
		var check *acme.Challenge
		for check == nil {
			if len(kinds) == 0 {
				return nil, nil, errNotOffered
			}
			if n := slices.IndexFunc(z.Challenges, func(c *acme.Challenge) bool { return c.Type == kinds[0] }); n >= 0 {
				check = z.Challenges[n]
			}
			kinds = kinds[1:]
		}
		pctx, cancel := ctx, context.CancelFunc(func() {})
		if check.Type == checkDNS && len(kinds) > 0 { // there is another way, which may be quicker by now
			pctx, cancel = context.WithTimeout(ctx, patientFor)
		}
		forget, err := i.prepare(pctx, client, check, host)
		cancel()
		if err != nil && check.Type == checkDNS && len(kinds) > 0 {
			slog.Warn("no DNS record for a certificate, proving the name in another way", "host", host, "err", err)
			return i.prove(ctx, client, order, host, kinds)
		}
		if err != nil {
			return nil, nil, err
		}
		defer forget()
		if _, err := client.Accept(ctx, check); err != nil {
			return nil, nil, err
		}
		if _, err := client.WaitAuthorization(ctx, url); err != nil {
			return nil, kinds, err
		}
	}
	order, err := client.WaitOrder(ctx, order.URI)
	return order, nil, err
}

// prepare puts the answer to a check where the authority will look for it.
func (i *issuer) prepare(ctx context.Context, client *acme.Client, c *acme.Challenge, host string) (forget func(), err error) {
	if c.Type == checkDNS {
		text, err := client.DNS01ChallengeRecord(c.Token)
		if err != nil {
			return nil, err
		}
		return i.dns.Prove(ctx, host, text)
	}
	if c.Type == checkTLS {
		proof, err := client.TLSALPN01ChallengeCert(c.Token, host)
		if err != nil {
			return nil, err
		}
		i.mu.Lock()
		defer i.mu.Unlock()
		i.proofs[host] = &proof
		return func() { i.mu.Lock(); defer i.mu.Unlock(); delete(i.proofs, host) }, nil
	}
	text, err := client.HTTP01ChallengeResponse(c.Token)
	if err != nil {
		return nil, err
	}
	path := client.HTTP01ChallengePath(c.Token)
	i.mu.Lock()
	defer i.mu.Unlock()
	i.tokens[path] = text
	return func() { i.mu.Lock(); defer i.mu.Unlock(); delete(i.tokens, path) }, nil
}

// answerHTTP answers the authority over plain http. Strangers may ask for anything here, so the answer only
// comes from memory.
func (i *issuer) answerHTTP(w http.ResponseWriter, r *http.Request) {
	i.mu.Lock()
	text, ok := i.tokens[r.URL.Path]
	i.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = io.WriteString(w, text)
}

// answerTLS is the same for a check over TLS.
func (i *issuer) answerTLS(host string) (*tls.Certificate, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if proof := i.proofs[host]; proof != nil {
		return proof, nil
	}
	return nil, errNotOurs
}

// fetch turns a finished order into a certificate with a key of its own.
func (i *issuer) fetch(ctx context.Context, client *acme.Client, order *acme.Order, host string) ([]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: []string{host}}, key)
	if err != nil {
		return nil, err
	}
	chain, _, err := client.CreateCertFromOrder(ctx, order, csr, true)
	if err != nil {
		return nil, err
	}
	data, err := keyPEM(key)
	if err != nil {
		return nil, err
	}
	for _, der := range chain {
		data = append(data, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	return data, nil
}
