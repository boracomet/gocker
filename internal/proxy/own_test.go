package proxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/acme"

	"github.com/boracomet/gocker/internal/core"
)

func brought(t *testing.T, host string, from, to time.Time) *tls.Certificate {
	t.Helper()
	c, err := readPair(host, pair(t, host, from, to))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// greet opens a connection like a browser and returns what the proxy chose for it.
func greet(b *bench, name string) (got *tls.Certificate, err error) {
	near, far := net.Pipe()
	defer near.Close()
	defer far.Close()
	go func() { _ = tls.Client(near, &tls.Config{ServerName: name, InsecureSkipVerify: true}).Handshake() }()
	_ = tls.Server(far, &tls.Config{GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
		got, err = b.get(h)
		return got, err
	}}).Handshake()
	return got, err
}

// A certificate somebody brought along is used as long as it works, and nobody asks an authority meanwhile.
func TestOwnCertificate(t *testing.T) {
	b := newBench(t, "a.example.com")
	day := 24 * time.Hour
	mine := brought(t, "a.example.com", b.clock.Add(-day), b.clock.Add(365*day))
	b.kept = func(host string) *tls.Certificate {
		if mine != nil && mine.Leaf.VerifyHostname(host) == nil {
			return mine
		}
		return nil
	}
	get := func() *tls.Certificate {
		t.Helper()
		c, err := greet(b, "a.example.com")
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	b.round(t.Context())
	if get() != mine || !b.usable("a.example.com") || b.tries.Load() != 0 {
		t.Fatalf("not the own certificate, %d tries", b.tries.Load())
	}
	if v := b.list()[0]; !v.Own || !v.Error.IsZero() || v.ExpiresAt != mine.Leaf.NotAfter.UnixMilli() {
		t.Errorf("shown as %+v", v)
	}
	b.clock = b.clock.Add(345 * day)
	b.round(t.Context())
	if v := b.list()[0]; v.Error.EN != errOwnEnds.Message.EN || v.NextTry != 0 || b.tries.Load() != 0 {
		t.Errorf("three weeks before the end: %+v, %d tries", v, b.tries.Load())
	}

	b.fail = failure(1, "connection")
	b.clock = b.clock.Add(21 * day)
	b.round(t.Context())
	if get() != mine || b.tries.Load() == 0 || b.usable("a.example.com") {
		t.Errorf("after the end, without another one: %d tries", b.tries.Load())
	}
	if v := b.list()[0]; !strings.HasPrefix(v.Error.EN, "Your own certificate for this name has ended") || !strings.Contains(v.Error.EN, "ports 80 and 443") {
		t.Errorf("after the end: %+v", v)
	}
	b.fail = nil
	b.clock = b.clock.Add(2 * day)
	b.round(t.Context())
	if get() == mine || !b.usable("a.example.com") || b.list()[0].Own {
		t.Error("the new one of the authority is not used")
	}

	mine = brought(t, "a.example.com", b.clock.Add(-day), b.clock.Add(365*day))
	if get() != mine {
		t.Error("a new own one does not count at once")
	}
	mine = nil
	if c := get(); c == nil {
		t.Error("nothing after the own one was removed")
	}
	if _, err := greet(b, "other.example.com"); !errors.Is(err, errNotOurs) {
		t.Errorf("a name that is not ours: %v", err)
	}
}

func TestAccountKey(t *testing.T) {
	ca := newAuthority(t, checkHTTP)
	ca.eab = "kid-1"
	dir := t.TempDir()
	at := core.Authority{URL: ca.srv.URL + "/dir", KeyID: "kid-1", Key: base64.StdEncoding.EncodeToString([]byte("secret"))}
	o := Options{CertDir: dir, HTTPSAddr: "off", Authority: func() core.Authority { return at }}
	if err := New(o).TryAuthority(t.Context(), core.Authority{URL: at.URL}); !errors.Is(err, errKeyNeeded) {
		t.Errorf("without a key: %v", err)
	}
	if err := New(o).TryAuthority(t.Context(), core.Authority{URL: at.URL, KeyID: "kid-1", Key: "d3Jvbmc"}); !errors.Is(err, errAccountKey) || strings.Contains(err.Error(), "d3Jvbmc") {
		t.Errorf("with a wrong one: %v", err)
	}
	if err := New(o).TryAuthority(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the authority takes the key only once, also after a restart
		if _, err := newIssuer(o, nil).join(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if ca.accounts != 1 {
		t.Errorf("%d accounts", ca.accounts)
	}
	key, _ := newIssuer(o, nil).files.account(accountFile)
	if c, err := newIssuer(o, nil).join(t.Context()); err != nil || key.Equal(c.Key) {
		t.Errorf("Let's Encrypt and another authority know us by the same key: %v", err)
	}
}

// The address of a company's own authority has a certificate that no other machine knows.
func TestAuthorityWithItsOwnRoot(t *testing.T) {
	ca := newAuthority(t, checkHTTP)
	srv := httptest.NewUnstartedServer(ca)
	srv.Config.ErrorLog = New(Options{}).log
	srv.StartTLS()
	defer srv.Close()
	p := New(Options{CertDir: t.TempDir()})
	at := core.Authority{URL: srv.URL + "/dir"}
	if err := p.TryAuthority(t.Context(), at); !errors.Is(err, errStranger) {
		t.Errorf("without the root: %v", err)
	}
	at.Root = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	if err := p.TryAuthority(t.Context(), at); err != nil {
		t.Errorf("with the root: %v", err)
	}
	srv.Close()
	if err := p.TryAuthority(t.Context(), at); !errors.Is(err, errOffline) || strings.Contains(err.(*core.Error).Message.EN, "Let's Encrypt") {
		t.Errorf("while it is away: %v", err)
	}
}

// Whoever chooses another authority does not wait for what the first one asked.
func TestAnotherAuthorityStartsOver(t *testing.T) {
	b := newBench(t, "a.example.com")
	b.fail = &acme.Error{StatusCode: 429, ProblemType: "urn:ietf:params:acme:error:rateLimited"}
	b.round(t.Context())
	b.round(t.Context())
	if b.tries.Load() != 1 {
		t.Fatalf("%d tries", b.tries.Load())
	}
	url := ""
	b.issuer.authority = func() core.Authority { return core.Authority{URL: url} }
	url = "https://ca.example.com"
	b.startOver()
	if len(b.files.pauses()) != 0 {
		t.Error("the wait is still on the disk")
	}
	b.round(t.Context())
	if v := b.list()[0]; b.tries.Load() != 2 || strings.Contains(v.Error.EN, "Let's Encrypt") || v.Error.IsZero() {
		t.Errorf("%d tries, %q", b.tries.Load(), v.Error.EN)
	}
	b.fail = nil
	b.startOver()
	b.round(t.Context())
	if v := b.list()[0]; !v.Error.IsZero() || v.ExpiresAt == 0 {
		t.Errorf("in the end %+v", v)
	}
}

func TestEndsSoon(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		life, left time.Duration
		want       bool
	}{{365, 31, false}, {365, 29, true}, {90, 31, false}, {6, 3, false}, {6, 1, true}} {
		end := now.Add(c.left * 24 * time.Hour)
		if got := EndsSoon(&x509.Certificate{NotBefore: end.Add(-c.life * 24 * time.Hour), NotAfter: end}, now); got != c.want {
			t.Errorf("%d of %d days left: %v", c.left, c.life, got)
		}
	}
}

// After the end nobody waits for the authority: a visitor gets the old one at once, while a try runs beside.
func TestNobodyWaitsAfterTheEnd(t *testing.T) {
	b := newBench(t, "a.example.com")
	mine := brought(t, "a.example.com", b.clock.Add(-48*time.Hour), b.clock.Add(-24*time.Hour))
	b.kept = func(string) *tls.Certificate { return mine }
	asked, answer := make(chan struct{}), make(chan struct{})
	issue := b.issue
	b.issue = func(ctx context.Context, host string) ([]byte, error) {
		close(asked)
		<-answer
		return issue(ctx, host)
	}
	got := make(chan *tls.Certificate, 1)
	go func() { c, _ := greet(b, "a.example.com"); got <- c }()
	select {
	case c := <-got:
		if c != mine {
			t.Error("not the old one")
		}
	case <-time.After(patience / 2):
		t.Error("the visitor waits")
	}
	<-asked
	close(answer)
	b.busy.Wait()
	if c, err := greet(b, "a.example.com"); err != nil || c == mine {
		t.Errorf("the new one is not used: %v", err)
	}
	b.clock = b.clock.Add(2 * life) // both have ended
	if v := b.list()[0]; !v.Own || !strings.HasPrefix(v.Error.EN, "Your own certificate") {
		t.Errorf("shown as %+v", v)
	}
}

// What the authority from before answers after the change says nothing about the new one.
func TestLateAnswerOfTheOldAuthority(t *testing.T) {
	b := newBench(t, "a.example.com")
	asked, answer := make(chan struct{}, 2), make(chan struct{})
	b.issue = func(context.Context, string) ([]byte, error) {
		asked <- struct{}{}
		<-answer
		return nil, &acme.Error{StatusCode: 429, ProblemType: "urn:ietf:params:acme:error:rateLimited"}
	}
	done := make(chan struct{})
	go func() { b.round(t.Context()); close(done) }()
	<-asked
	b.startOver()
	close(answer)
	<-done
	b.busy.Wait()
	if len(b.files.pauses()) != 0 || !b.list()[0].Error.IsZero() {
		t.Errorf("the new authority has to wait for what the old one said: %+v", b.list()[0])
	}
	b.round(t.Context())
	if len(asked) != 1 {
		t.Error("the new one is not asked")
	}
}

// A wrong address is not the fault of the account key.
func TestAddressThatIsNoAuthority(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page":
			_, _ = w.Write([]byte("<html>"))
		case "/empty":
			_, _ = w.Write([]byte("{}"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p := New(Options{CertDir: t.TempDir()})
	for path, want := range map[string]*core.Error{"/": errNotACME, "/page": errNotACME, "/empty": errNotACME} {
		for _, id := range []string{"", "kid-1"} {
			if err := p.TryAuthority(t.Context(), core.Authority{URL: srv.URL + path, KeyID: id, Key: "c2VjcmV0"}); !errors.Is(err, want) {
				t.Errorf("%s with key %q: %v", path, id, err)
			}
		}
	}
	if files, _ := os.ReadDir(string(p.certs.files)); len(files) != 0 {
		t.Errorf("%d keys for accounts nobody has", len(files))
	}
}

// Whoever may choose the authority cannot make the panel ask the address where a cloud machine gets its keys.
func TestAuthorityAtNoCloudKeys(t *testing.T) {
	away := httptest.NewTLSServer(http.RedirectHandler("http://169.254.169.254/latest", http.StatusFound))
	defer away.Close()
	root := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: away.Certificate().Raw}))
	for _, at := range []core.Authority{{URL: "https://169.254.169.254/dir"}, {URL: away.URL, Root: root}} {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		_, err := newIssuer(Options{CertDir: t.TempDir()}, nil).register(ctx, at)
		cancel()
		if err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Errorf("%s: %v", at.URL, err)
		}
	}
}
