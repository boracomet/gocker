package proxy

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/acme"
)

func newTestIssuer(t *testing.T, ca *authority, email string) *issuer {
	return newIssuer(Options{CertDir: t.TempDir(), ACME: ca.client(), Email: func() string { return email }}, func() []string { return []string{checkTLS, checkHTTP} })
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
