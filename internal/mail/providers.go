package mail

import "strings"

// provider is what the DNS check knows about a mail service.
type provider struct {
	host string   // part of its SMTP server's name
	name string   // as people know it
	spf  []string // names its customers include in SPF; the first is the one to add
	dkim []string // key names (selectors) it uses; empty when every customer gets other ones
}

var providers = []provider{
	{"gmail.com", "Google", []string{"_spf.google.com"}, []string{"google"}},
	{"office365.com", "Microsoft 365", []string{"spf.protection.outlook.com"}, []string{"selector1", "selector2"}},
	{"yandex.", "Yandex", []string{"_spf.yandex.net"}, []string{"mail"}},
	{"brevo.com", "Brevo", []string{"spf.brevo.com", "spf.sendinblue.com"}, []string{"brevo1", "brevo2", "mail"}},
	{"mailgun.org", "Mailgun", []string{"mailgun.org", "eu.mailgun.org"}, []string{"k1", "pdk1", "pdk2", "smtp", "mailo"}},
	{"postmarkapp.com", "Postmark", []string{"spf.mtasv.net"}, nil},
	{"resend.com", "Resend", nil, []string{"resend"}}, // its SPF record belongs to a subdomain of its own
	{"amazonaws.com", "Amazon SES", []string{"amazonses.com"}, nil},
	{"zoho.eu", "Zoho Mail", []string{"zoho.eu", "zohomail.eu", "zohomail.com", "one.zoho.eu"}, []string{"zoho", "zmail"}},
	{"zoho.com", "Zoho Mail", []string{"zohomail.com", "zoho.com", "one.zoho.com"}, []string{"zoho", "zmail"}},
}

// providerOf finds the service behind an SMTP server; an unknown one has no name.
func providerOf(host string) provider {
	for _, p := range providers {
		if strings.Contains(host, p.host) {
			return p
		}
	}
	return provider{}
}
