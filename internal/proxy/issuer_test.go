package proxy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/acme"
)

func newTestIssuer(t *testing.T, ca *authority, email string) *issuer {
	return newIssuer(Options{CertDir: t.TempDir(), ACME: ca.client(), Email: func() string { return email }}, func(string) []string { return []string{checkTLS, checkHTTP} })
}

func TestTheReasonOfTheAuthorityIsKept(t *testing.T) {
	for kind, want := range map[string]struct {
		code   string
		checks int
	}{
		"connection": {"name_not_verified", 2}, // the other port may still work
		"caa":        {"caa_forbids", 1},       // nothing would change with another kind of check
		"dns":        {"name_not_resolved", 1},
	} {
		ca := newAuthority(t, checkHTTP, checkTLS)
		ca.deny = "urn:ietf:params:acme:error:" + kind
		_, err := newTestIssuer(t, ca, "").issue(t.Context(), "a.example.com")
		var no *checksFailed
		if !errors.As(err, &no) || no.count != want.checks || len(ca.checks) != want.checks {
			t.Fatalf("%s: %v after %v", kind, err, ca.checks)
		}
		if e, _ := explainCert(err); e.Code != want.code || !strings.Contains(err.Error(), "the real reason") {
			t.Errorf("%s: %s, log: %v", kind, e.Code, err)
		}
	}
}

func TestRefusedOrders(t *testing.T) {
	ca := newAuthority(t, checkHTTP)
	ca.refuse = "urn:ietf:params:acme:error:rateLimited"
	if _, err := newTestIssuer(t, ca, "").issue(t.Context(), "a.example.com"); err == nil {
		t.Error("no error from an authority that refuses")
	} else if e, wait := explainCert(err); !errors.Is(e, errLimited) || wait != time.Hour {
		t.Errorf("%v: %s, wait %v", err, e.Code, wait)
	}
	other := newAuthority(t, "dns-01")
	if _, err := newTestIssuer(t, other, "").issue(t.Context(), "a.example.com"); !errors.Is(err, errNotOffered) {
		t.Errorf("an authority with other checks only: %v", err)
	}
}

// Let's Encrypt refuses accounts with an address it cannot write to. No site may stay without a certificate for that.
func TestABadMailAddressDoesNotStopCertificates(t *testing.T) {
	ca := newAuthority(t, checkHTTP)
	ca.noMail = true
	i := newTestIssuer(t, ca, "admin@localhost")
	if err := i.register(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ca.contacts, []string{"mailto:admin@localhost"}) || i.client.KID == acme.KeyID("") {
		t.Errorf("contacts %v, account %q", ca.contacts, i.client.KID)
	}
}

// fakeDNS makes records nobody can see.
type fakeDNS struct {
	zone  string
	fail  error
	made  []string
	gone  int
	asked int
	time  time.Duration // it gets, 0 = as long as the whole try
}

func (f *fakeDNS) Covers(host string) bool { return strings.HasSuffix(host, f.zone) }
func (f *fakeDNS) Prove(ctx context.Context, host, text string) (func(), error) {
	f.time = 0
	if end, ok := ctx.Deadline(); ok {
		f.time = time.Until(end)
	}
	if f.asked++; f.fail != nil {
		return nil, f.fail
	}
	f.made = append(f.made, host+"="+text)
	return func() { f.gone++ }, nil
}

func TestProvenByRecord(t *testing.T) {
	private := ""
	ca, dns := newAuthority(t, checkHTTP, checkTLS, checkDNS), &fakeDNS{zone: ".example.com"}
	p := New(Options{HTTPAddr: "127.0.0.1:0", HTTPSAddr: "127.0.0.1:0", CertDir: t.TempDir(), ACME: ca.client(), DNS: dns, PrivateHost: func() string { return private }})
	p.http.up.Store(true)
	i := p.certs.issuer
	if _, err := i.issue(t.Context(), "a.example.com"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ca.checks, []string{checkDNS}) || len(dns.made) != 1 || !strings.HasPrefix(dns.made[0], "a.example.com=") || dns.gone != 1 {
		t.Error(ca.checks, dns)
	}
	// Cloudflare is away: the open ports still work.
	dns.fail, ca.checks = errors.New("away"), nil
	if _, err := i.issue(t.Context(), "b.example.com"); err != nil || !slices.Equal(ca.checks, []string{checkTLS}) {
		t.Error(err, ca.checks)
	}
	if dns.time <= 5*time.Minute || dns.time > patientFor {
		t.Error("a name with another way waits", dns.time)
	}
	// Nobody can reach a private name from outside, so nothing else is tried for it.
	private, ca.checks = "panel.example.com", nil
	if _, err := i.issue(t.Context(), private); err == nil || len(ca.checks) != 0 {
		t.Error(err, ca.checks)
	}
	if dns.time != 0 {
		t.Error("a name without another way waits only", dns.time)
	}
	if _, err := i.issue(t.Context(), "c.example.org"); err != nil || !slices.Equal(ca.checks, []string{checkTLS}) || dns.asked != 3 {
		t.Error("a name of somebody else:", err, ca.checks, dns.asked)
	}
	if !p.wantsCert(private) || !slices.Contains(p.certHosts(), private) {
		t.Error("no certificate for the private name")
	}
}

// This machine may not ask name servers, or two companies think they look after the domain: only the authority notices
// that the record is not there. The ports still prove the name, or a certificate from before would end one day.
func TestARecordTheAuthorityDoesNotSee(t *testing.T) {
	for _, kind := range []string{"dns", "unauthorized"} {
		ca := newAuthority(t, checkHTTP, checkTLS, checkDNS)
		ca.deny, ca.only = "urn:ietf:params:acme:error:"+kind, checkDNS
		i := newIssuer(Options{CertDir: t.TempDir(), ACME: ca.client(), DNS: &fakeDNS{zone: ".example.com"}}, func(host string) []string {
			if host == "*.example.com" {
				return []string{checkDNS}
			}
			return []string{checkDNS, checkTLS, checkHTTP}
		})
		if _, err := i.issue(t.Context(), "a.example.com"); err != nil || !slices.Equal(ca.checks, []string{checkDNS, checkTLS}) {
			t.Errorf("%s: %v after %v", kind, err, ca.checks)
		}
		_, err := i.issue(t.Context(), "*.example.com")
		var no *checksFailed
		if e, _ := explainCert(err); e.Code != "record_not_confirmed" || !errors.As(err, &no) || no.count != 1 || isCheap(e) || !strings.Contains(err.Error(), "the real reason") {
			t.Errorf("%s: %v", kind, err)
		}
		// The ports are closed too: that is what the owner has to know.
		ca.only = ""
		if _, err = i.issue(t.Context(), "b.example.com"); kind == "unauthorized" {
			if e, _ := explainCert(err); e.Code != "name_not_verified" || !errors.As(err, &no) || no.count != 3 {
				t.Errorf("%s: %v", kind, err)
			}
		}
	}
	ca := newAuthority(t, checkTLS, checkDNS)
	ca.deny = "urn:ietf:params:acme:error:caa"
	i := newIssuer(Options{CertDir: t.TempDir(), ACME: ca.client(), DNS: &fakeDNS{zone: ".example.com"}}, func(string) []string { return []string{checkDNS, checkTLS} })
	if e, _ := explainCert(func() error { _, err := i.issue(t.Context(), "a.example.com"); return err }()); e.Code != "caa_forbids" || len(ca.checks) != 1 {
		t.Error(e, ca.checks)
	}
}
