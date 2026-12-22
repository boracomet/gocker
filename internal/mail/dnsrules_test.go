package mail

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// goodKey is an Ed25519 key: any 32 bytes.
const goodKey = "v=DKIM1; k=ed25519; p=AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="

// rsa1024 is a complete RSA key as providers publish it.
const rsa1024 = "MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQDwIRP/UC3SBsEmGqZ9ZJW3/DkMoGeLnQg1fWn7/zYtIxN2SnFCjxOCKG9v3b4jYfcTNh5ijSsq631uBItLa7od+v/RtdC2UzJ1lWT947qR+Rcac2gbto/NMqJ0fzfVjH4OuKhitdY9tf6mcwGjaNBcWToIMmPSPDdQPNUYckcQ2QIDAQAB"

func dnsService(t *testing.T, host string, txt map[string][]string) *Service {
	t.Helper()
	s := New(Options{Store: newStore(t)})
	s.cfg.Store(&config{Host: host, FromAddress: "panel@example.com"})
	s.resolver = zone{txt: txt}
	return s
}

func TestSPFIsReallyFollowed(t *testing.T) {
	many := "v=spf1"
	zoneOf := map[string][]string{
		"_spf.google.com": {"v=spf1 include:_netblocks.google.com ~all"}, "_netblocks.google.com": {"v=spf1 ip4:35.190.247.0/24 ~all"},
		"spf.brevo.com": {"v=spf1 ip4:1.179.112.0/20 -all"}, "loop.example.net": {"v=spf1 include:loop.example.net -all"},
		"two.example.net": {"v=spf1 -all", "v=spf1 ~all"}, "over.example.net": {"v=spf1 include:spf.brevo.com -all"},
	}
	for i := range 11 {
		name := fmt.Sprintf("s%d.example.net", i)
		zoneOf[name] = []string{"v=spf1 -all"}
		many += " include:" + name
	}
	for _, c := range []struct{ record, want, suggestion string }{
		{"v=spf1 include:spf.brevo.com ~all", "ok", ""},
		{"V=SPF1 a mx/24 a:mail.example.com//64 ip4:1.2.3.4/24 ip6:2001:db8::/32 INCLUDE:SPF.brevo.com exp=why.example.com x-y=z -ALL", "ok", ""},
		{"v=spf1 redirect=over.example.net", "ok", ""}, // reached through another record
		{"v=spf1 -all", "bad", "v=spf1 include:spf.brevo.com -all"},
		{"v=spf1 include:_spf.google.com -all", "warn", "v=spf1 include:_spf.google.com include:spf.brevo.com -all"},
		{"v=spf1 mx -all include:spf.brevo.com", "warn", "v=spf1 mx include:spf.brevo.com -all"},
		{"v=spf1 include:_spf.google.com include:servers.mcsv.net +all", "bad", "v=spf1 include:_spf.google.com include:servers.mcsv.net include:spf.brevo.com ~all"},
		{"v=spf1 include:spf.brevo.com", "warn", "v=spf1 include:spf.brevo.com ~all"},
		{"v=spf1 include:spf.brevo.com ?all", "warn", "v=spf1 include:spf.brevo.com ~all"},
		{"v=spf1", "warn", "v=spf1 include:spf.brevo.com ~all"},
		{"v=spf1 redirect=gone.example.net", "bad", ""},
		{"v=spf1 include:two.example.net ~all", "bad", ""},
		{"v=spf1 include: spf.brevo.com ~all", "bad", ""},
		{"v=spf1 include:spf.brevo.com ip4:1.2.3.4,5.6.7.8 ~all", "bad", ""},
		{"v=spf1 include:spf.brevo.com ip4:1.2.3.4/33 ~all", "bad", ""},
		{"v=spf1 include:spf.brevo.com, ~all", "bad", ""},
		{"v=spf1 include:loop.example.net ~all", "bad", ""},
		{many + " ~all", "bad", ""},
		{"v=spf1 include:%{i}._spf.example.net ~all", "unknown", ""},
	} {
		zoneOf["example.com"] = []string{c.record}
		d := dnsService(t, "smtp-relay.brevo.com", zoneOf).checkSPF(context.Background(), "example.com")
		got := ""
		if d.Suggestion != nil {
			got = d.Suggestion.Value
		}
		if d.Status != c.want || got != c.suggestion || d.Explain.EN == "" || d.Explain.TR == "" {
			t.Errorf("%s\n got %s %q (%s)\nwant %s %q", c.record, d.Status, got, d.Explain.EN, c.want, c.suggestion)
		}
	}
}

func TestDKIMKeysAreRead(t *testing.T) {
	whole := "v=DKIM1; k=rsa; p=" + rsa1024
	for _, c := range []struct {
		name, host, selector string
		txt                  map[string][]string
		want, says           string
	}{
		{"whole key", "smtp-relay.brevo.com", "", map[string][]string{"brevo1": {whole}}, "ok", ""},
		{"cut off", "smtp-relay.brevo.com", "", map[string][]string{"brevo1": {"v=DKIM1; k=rsa; p=MIIBIjANBgkqh"}}, "bad", "brevo1"},
		{"end is missing", "smtp-relay.brevo.com", "", map[string][]string{"brevo1": {whole[:len(whole)-9]}}, "bad", "brevo1"},
		{"pasted as two records", "smtp-relay.brevo.com", "", map[string][]string{"brevo1": {whole[:120], whole[120:]}}, "bad", "more than one"},
		{"key of the old provider", "smtp-relay.brevo.com", "", map[string][]string{"google": {whole}}, "warn", "Brevo"},
		{"old key next to the right one", "smtp-relay.brevo.com", "", map[string][]string{"google": {"p=x"}, "brevo2": {whole}}, "ok", ""},
		{"provider with names of its own", "smtp.postmarkapp.com", "", map[string][]string{"google": {whole}}, "warn", "Postmark"},
		{"typed name", "smtp.postmarkapp.com", "20260101pm", map[string][]string{"20260101pm": {whole}}, "ok", ""},
		{"unknown provider", "mail.example.com", "", map[string][]string{"default": {goodKey}}, "ok", ""},
		{"other text at every name", "mail.example.com", "x", map[string][]string{"x": {"v=spf1 -all"}}, "bad", "no usable"},
	} {
		txt := map[string][]string{}
		for name, r := range c.txt {
			txt[name+"._domainkey.example.com"] = r
		}
		d := dnsService(t, c.host, txt).checkDKIM(context.Background(), "example.com", c.selector)
		if d.Status != c.want || !strings.Contains(d.Explain.EN, c.says) || d.Explain.TR == "" {
			t.Errorf("%s: %s, %s", c.name, d.Status, d.Explain.EN)
		}
	}
}

func TestDMARCRuleThatCounts(t *testing.T) {
	for _, c := range []struct{ domain, at, record, want, says string }{
		{"example.com", "example.com", "v=DMARC1; p=reject", "ok", "is held back"},
		{"news.example.com", "example.com", "v=DMARC1; p=none; sp=reject", "ok", "is held back"},
		{"news.example.com", "example.com", "v=DMARC1; p=reject; sp=none", "ok", "sp=none to sp=quarantine"},
		{"example.com", "example.com", "v=DMARC1; p=reject; sp=none", "ok", "is held back"},
		{"example.com", "example.com", "v=DMARC1; p=reject; pct=0", "ok", "only watching"},
		{"example.com", "example.com", "v=DMARC1; p=reject; pct=20", "ok", "Only 20 of 100"},
		{"a.b.example.com.tr", "example.com.tr", "v=DMARC1; p=reject", "ok", "is held back"},
		{"council.gov.uk", "gov.uk", "v=DMARC1; p=reject; sp=none", "warn", "missing"},
		{"example.com.tr", "com.tr", "v=DMARC1; p=reject", "warn", "missing"},
		{"example.com", "com", "v=DMARC1; p=reject", "warn", "missing"},
	} {
		d := dnsService(t, "", map[string][]string{"_dmarc." + c.at: {c.record}}).checkDMARC(context.Background(), c.domain)
		if d.Status != c.want || !strings.Contains(d.Explain.EN, c.says) {
			t.Errorf("%s with %q: %s, %s", c.domain, c.record, d.Status, d.Explain.EN)
		}
	}
}
