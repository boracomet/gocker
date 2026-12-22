package mail

import (
	"context"
	"net"
	"strings"
	"testing"
)

type zone struct {
	mx    map[string][]*net.MX
	txt   map[string][]string
	broke bool
}

var errNXDomain = &net.DNSError{Err: "no such host", IsNotFound: true}

func (z zone) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	if z.broke {
		return nil, &net.DNSError{Err: "timeout", IsTimeout: true}
	}
	if r, ok := z.mx[name]; ok {
		return r, nil
	}
	return nil, errNXDomain
}

func (z zone) LookupTXT(_ context.Context, name string) ([]string, error) {
	if z.broke {
		return nil, &net.DNSError{Err: "timeout", IsTimeout: true}
	}
	if r, ok := z.txt[name]; ok {
		return r, nil
	}
	return nil, errNXDomain
}

func TestDNS(t *testing.T) {
	mx := map[string][]*net.MX{"example.com": {{Host: "mx.example.com."}}}
	cases := []struct {
		name, domain, selector string
		zone                   zone
		want                   string // mx spf dkim dmarc
	}{
		{"all good", "example.com", "", zone{mx: mx, txt: map[string][]string{
			"example.com":                   {"hello", "v=spf1 include:_spf.google.com ~all"},
			"_spf.google.com":               {"v=spf1 ip4:35.190.247.0/24 ~all"},
			"google._domainkey.example.com": {goodKey},
			"_dmarc.example.com":            {"v=DMARC1; p=reject"},
		}}, "ok ok ok ok"},
		{"nothing there", "example.com", "", zone{}, "warn bad warn warn"},
		{"lookup failed", "example.com", "", zone{broke: true}, "unknown unknown unknown unknown"},
		{"open spf, two dmarc, named selector missing", "example.com", "abc", zone{mx: mx, txt: map[string][]string{
			"example.com":        {"v=spf1 +all"},
			"_dmarc.example.com": {"v=DMARC1; p=none", "v=DMARC1; p=reject"},
		}}, "ok bad bad bad"},
		{"two spf, revoked key, subdomain inherits dmarc", "news.example.com", "", zone{txt: map[string][]string{
			"news.example.com":                  {"v=spf1 -all", "v=spf1 mx -all"},
			"mail._domainkey.news.example.com":  {"v=DKIM1; p="},
			"_dmarc.example.com":                {"v=DMARC1; p=quarantine"},
			"unrelated._domainkey.news.example": {"p=x"},
		}}, "warn bad warn ok"},
	}
	for _, c := range cases {
		s := New(Options{Store: newStore(t)})
		s.resolver = c.zone
		var got []string
		for _, check := range s.checkDomain(context.Background(), c.domain, c.selector) {
			got = append(got, check.Status)
			if check.Found == nil || check.Title.TR == "" || check.Explain.TR == "" || check.Explain.EN == "" {
				t.Errorf("%s: %s is incomplete", c.name, check.ID)
			}
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("%s: %v, want %s", c.name, got, c.want)
		}
	}
}

func TestDomainValidation(t *testing.T) {
	for domain, ok := range map[string]bool{
		"example.com": true, "a.b.example.com.tr": true, "xn--rnek-4qa.com": true,
		"localhost": false, "1.2.3.4": false, "a_b.com": false, "http://example.com": false, "a..com": false,
	} {
		if validDomain(domain) != ok {
			t.Errorf("validDomain(%q) = %v", domain, !ok)
		}
	}
}
