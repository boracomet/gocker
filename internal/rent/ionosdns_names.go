package rent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// The DNS of the domains at IONOS has an API and a key of its own, apart from IONOS Cloud. Every record has an ID, so one
// line is written or deleted without touching the others. Built from the OpenAPI description behind
// https://developer.hosting.ionos.com/docs/dns and from https://developer.hosting.ionos.com/docs/getstarted.

var ionosdnsKind = &kind{
	ID:   "ionosdns",
	Name: "IONOS",
	Fields: []Field{
		{ID: "prefix", Label: core.T("Public Prefix", "Public Prefix (açık ön ek)"), Help: core.T("The first part of the API key.", "API anahtarının ilk parçası."), Example: "014a58734f704b3fa254d3fb843ce371"},
		{ID: "secret", Label: core.T("Secret", "Secret (gizli parça)"), Help: core.T("The second, longer part. IONOS shows it only once.", "İkinci, daha uzun parça. IONOS bunu yalnızca bir kez gösterir."), Secret: true},
	},
	Make: "https://developer.hosting.ionos.com/keys",
	Steps: []core.Text{
		core.T("Only the first time: open developer.hosting.ionos.com/docs/getstarted and follow the link under “Sign up for the API feature on your account”. IONOS opens the API to your account only then.",
			"Yalnızca ilk seferde: developer.hosting.ionos.com/docs/getstarted sayfasını açın ve “Sign up for the API feature on your account” başlığının altındaki bağlantıyı izleyin. IONOS, API'yi hesabınıza ancak bundan sonra açar."),
		core.T("Open the page for API keys, click “Create New Key”, type a name such as Gocker and click “Continue”.",
			"API anahtarları sayfasını açın, “Create New Key” düğmesine tıklayın, Gocker gibi bir ad yazıp “Continue” düğmesine tıklayın."),
		core.T("Copy the Public Prefix and the Secret into the two fields here. Then tick “I have copied the key” and click “Got it!”.",
			"Public Prefix ve Secret değerlerini buradaki iki alana kopyalayın. Ardından “I have copied the key” kutusunu işaretleyip “Got it!” düğmesine tıklayın."),
	},
	Note: core.T("IONOS offers no way to limit this key to one domain or to DNS, so keep it as safe as a password. When a name gets a new record, IONOS switches off records of its own services that conflict with it, such as those of a website there. A key of IONOS Cloud does not work here.",
		"IONOS bu anahtarı tek bir alan adıyla ya da yalnızca DNS ile sınırlamanın bir yolunu sunmuyor, bu yüzden onu bir parola gibi saklayın. Bir ada yeni kayıt eklendiğinde IONOS, kendi hizmetlerinin bununla çakışan kayıtlarını kapatır; örneğin oradaki bir web sitesinin kayıtlarını. IONOS Cloud anahtarı burada çalışmaz."),
	Base:  "https://api.hosting.ionos.com/dns",
	names: ionosdnsNames,
}

const ionosdnsTTL = 60 // the API names no least value; this is the one of IONOS Cloud DNS

type ionosdnsBook struct{ *wire }

func ionosdnsNames(k key, base string, c *http.Client) (book, error) {
	prefix, secret := strings.TrimSpace(k["prefix"]), strings.TrimSpace(k["secret"])
	whole := prefix + "." + strings.TrimPrefix(secret, prefix+".") // some paste both parts at once
	sign := func(r *http.Request, _ []byte) error { r.Header.Set("X-API-Key", whole); return nil }
	return ionosdnsBook{&wire{name: "IONOS", base: base, http: c, sign: sign, words: ionosdnsWords, means: ionosdnsMeans}}, nil
}

func ionosdnsWords(_ int, body []byte) (code, said string) {
	var all []struct{ Code, Message string }
	if json.Unmarshal(body, &all) != nil || len(all) == 0 {
		return "", ""
	}
	return all[0].Code, all[0].Message
}

func ionosdnsMeans(status int, code, _ string) *core.Error {
	switch {
	case status == http.StatusTooManyRequests:
		return core.Unavailable("company_away", core.T("IONOS allows 1200 requests an hour with one key, and they are used up. Please try again in an hour.",
			"IONOS bir anahtarla saatte 1200 isteğe izin veriyor ve bu hak doldu. Lütfen bir saat sonra yeniden deneyin."))
	case code == "RECORDS_LIMIT_EXCEEDED":
		return core.Conflict("domain_full", core.T("This domain has as many DNS records as IONOS allows. Delete some there that you no longer need.",
			"Bu alan adında IONOS'un izin verdiği en yüksek sayıda DNS kaydı var. Artık gerekmeyenlerden birkaçını orada silin."))
	}
	return nil
}

// try reads the list of domains. A key has no rights of its own at IONOS: one that may read may also change.
func (b ionosdnsBook) try(ctx context.Context) error {
	_, err := b.zones(ctx)
	return err
}

type ionosdnsZone struct{ ID, Name, Type string }

// all lists the domains, all in one answer. It leaves out those that IONOS only copies from another name server.
func (b ionosdnsBook) all(ctx context.Context) (all []ionosdnsZone, err error) {
	err = b.do(ctx, "GET", "/v1/zones", nil, nil, &all)
	return slices.DeleteFunc(all, func(z ionosdnsZone) bool { return z.Type == "SLAVE" }), err
}

func (b ionosdnsBook) zones(ctx context.Context) (names []string, err error) {
	all, err := b.all(ctx)
	for _, z := range all {
		names = append(names, strings.ToLower(strings.TrimSuffix(z.Name, ".")))
	}
	return names, err
}

// path is where a domain stands in the API.
func (b ionosdnsBook) path(ctx context.Context, zone string) (string, error) {
	all, err := b.all(ctx)
	if err != nil {
		return "", err
	}
	for _, z := range all {
		if strings.EqualFold(strings.TrimSuffix(z.Name, "."), zone) {
			return "/v1/zones/" + url.PathEscape(z.ID), nil
		}
	}
	return "", core.Conflict("zone_gone", core.Tf("IONOS no longer keeps the DNS of %s in this account, or it cannot be changed there.", "IONOS bu hesapta artık %s alan adının DNS'ini tutmuyor ya da kayıtlar orada değiştirilemiyor.", zone))
}

type ionosdnsLine struct {
	ID       string `json:"id,omitempty"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Content  string `json:"content"`
	TTL      int    `json:"ttl"`
	Disabled bool   `json:"disabled"`
}

func (l ionosdnsLine) record(zone string) record {
	r := record{Type: strings.ToUpper(l.Type), Name: full(zone, l.Name), Value: strings.TrimSuffix(l.Content, "."), TTL: l.TTL, id: l.ID}
	if r.Type == "TXT" {
		r.Value = unquoted(l.Content)
	} else if ip, err := netip.ParseAddr(r.Value); err == nil {
		r.Value = ip.String() // an IPv6 address has several forms, and ours has to be found again
	}
	return r
}

// under returns what stands under one name, also what is switched off and so not seen by anybody.
func (b ionosdnsBook) under(ctx context.Context, path, zone, name string) ([]ionosdnsLine, error) {
	var a struct{ Records []ionosdnsLine }
	err := b.do(ctx, "GET", path, url.Values{"recordName": {name}}, nil, &a)
	return slices.DeleteFunc(a.Records, func(l ionosdnsLine) bool { return !strings.EqualFold(full(zone, l.Name), name) }), err
}

func (b ionosdnsBook) records(ctx context.Context, zone, name string) (out []record, err error) {
	path, err := b.path(ctx, zone)
	if err != nil {
		return nil, err
	}
	lines, err := b.under(ctx, path, zone, name)
	for _, l := range lines {
		if r := l.record(zone); !l.Disabled && slices.Contains([]string{"A", "AAAA", "CNAME", "TXT"}, r.Type) {
			out = append(out, r)
		}
	}
	return out, err
}

func (b ionosdnsBook) add(ctx context.Context, zone string, r record) error {
	path, err := b.path(ctx, zone)
	if err != nil {
		return err
	}
	return b.do(ctx, "POST", path+"/records", nil, []ionosdnsLine{{Name: r.Name, Type: r.Type, Content: r.Value, TTL: max(r.TTL, ionosdnsTTL)}}, nil)
}

// drop looks again before it deletes: somebody may have given the line another value since, and its ID stays the same.
func (b ionosdnsBook) drop(ctx context.Context, zone string, r record) error {
	path, err := b.path(ctx, zone)
	if err != nil {
		return err
	}
	lines, err := b.under(ctx, path, zone, r.Name)
	if err != nil {
		return err
	}
	gone := ""
	for _, l := range lines {
		// IONOS may have switched ours off, so that one counts too, but only when no other says the same.
		if l.record(zone).same(r) && (gone == "" || !l.Disabled) {
			gone = l.ID
		}
	}
	if gone == "" {
		return nil
	}
	err = b.do(ctx, "DELETE", path+"/records/"+url.PathEscape(gone), nil, nil, nil)
	if refused(err).Code == "RECORD_NOT_FOUND" {
		return nil
	}
	return err
}
