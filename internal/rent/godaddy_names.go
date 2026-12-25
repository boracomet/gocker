package rent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// The DNS of GoDaddy, built from https://developer.godaddy.com/openapi/domains-v3.json and
// https://developer.godaddy.com/docs/api-users/domains/manage/dns. In version 3 every record has an ID of its own and
// is made and deleted alone. Versions 1 and 2 replace whole sets of records, so nothing here uses them.

var godaddyKind = &kind{
	ID:   "godaddy",
	Name: "GoDaddy",
	Fields: []Field{{
		ID:     "token",
		Label:  core.T("Personal Access Token", "Personal Access Token"),
		Help:   core.T("GoDaddy shows it only once. The older pair of key and secret does not work here.", "GoDaddy bunu yalnızca bir kez gösterir. Eski anahtar ve gizli anahtar çifti burada çalışmaz."),
		Secret: true,
	}},
	Make: "https://developer.godaddy.com/personal-access-token",
	Steps: []core.Text{
		core.T("Sign in there and choose “Generate Token”.", "Orada oturum açın ve “Generate Token” seçeneğine basın."),
		core.T("Type a name under “Token Name”. Under “Expires After” choose how long it should work. One year is the longest.", "“Token Name” alanına bir ad yazın. “Expires After” altında ne kadar süre çalışacağını seçin. En uzun süre bir yıldır."),
		core.T("Under “Permissions” open “Domains & DNS” and choose only “domains.domain:read” and “domains.dns:update”. The first shows your domains, the second changes DNS records.", "“Permissions” altında “Domains & DNS” bölümünü açın ve yalnızca “domains.domain:read” ile “domains.dns:update” izinlerini seçin. İlki alan adlarınızı gösterir, ikincisi DNS kayıtlarını değiştirir."),
		core.T("Choose “Create Token”, then “Copy Token”, and paste it here.", "“Create Token”, ardından “Copy Token” seçeneğine basın ve buraya yapıştırın."),
	},
	Note: core.T("GoDaddy opens this only to accounts that hold at least one domain or have a plan that includes it. A token works for every domain of the account and cannot be limited to one. After one year at most it runs out, and you need a new one. Only domains that use the nameservers of GoDaddy appear here.",
		"GoDaddy bunu yalnızca en az bir alan adı olan ya da bunu içeren bir planı bulunan hesaplara açar. Bir token hesaptaki bütün alan adlarında çalışır ve tek bir alan adıyla sınırlanamaz. En geç bir yıl sonra süresi dolar ve yenisi gerekir. Burada yalnızca GoDaddy'nin ad sunucularını kullanan alan adları görünür."),
	Base:  "https://api.godaddy.com",
	names: godaddyNames,
}

func godaddyNames(k key, base string, c *http.Client) (book, error) {
	return godaddyBook{&wire{name: "GoDaddy", base: base + "/v3/domains", http: c, sign: bearer(strings.TrimSpace(k["token"])), words: godaddyWords, means: godaddyMeans}}, nil
}

type godaddyBook struct{ *wire }

// godaddyWords reads both ways in which GoDaddy describes its errors: the OpenAPI has name and details, the guide has
// code and fields.
func godaddyWords(_ int, body []byte) (code, said string) {
	var a struct {
		Name, Code, Message string
		Details             []struct{ Description string }
		Fields              []struct{ Message string }
	}
	_ = json.Unmarshal(body, &a) // some refusals have no body at all
	said = a.Message
	for _, d := range a.Details {
		said += " " + d.Description
	}
	for _, f := range a.Fields {
		said += " " + f.Message
	}
	if a.Code == "" {
		a.Code = a.Name
	}
	return a.Code, said
}

func godaddyMeans(status int, code, _ string) *core.Error {
	switch {
	case status == http.StatusUnauthorized:
		return core.Bad("key", "bad_key", core.T("GoDaddy does not accept this token. Copy it again, or make a new one: a token there runs out after one year at most.",
			"GoDaddy bu token'ı kabul etmiyor. Yeniden kopyalayın ya da yeni bir tane oluşturun: orada bir token'ın süresi en geç bir yıl sonra dolar."))
	case status == http.StatusForbidden && strings.EqualFold(code, "ACCOUNT_NOT_ELIGIBLE"):
		return core.Conflict("account_not_open", core.T("GoDaddy does not open its API to this account. The account needs at least one domain or a plan that includes it.",
			"GoDaddy, API'sini bu hesaba açmıyor. Hesapta en az bir alan adı ya da bunu içeren bir plan olmalı."))
	case status == http.StatusNotFound:
		return core.Conflict("zone_away", core.T("GoDaddy does not keep the DNS of this domain in this account. Look there whether the domain still uses the nameservers of GoDaddy.",
			"GoDaddy bu alan adının DNS'ini bu hesapta tutmuyor. Alan adının hâlâ GoDaddy'nin ad sunucularını kullanıp kullanmadığına oradan bakın."))
	case status == http.StatusTooManyRequests:
		return core.Unavailable("company_away", core.T("GoDaddy was asked too often and answers no more for now. Please try again in half an hour.",
			"GoDaddy'ye çok sık soruldu ve şimdilik yanıt vermiyor. Lütfen yarım saat sonra yeniden deneyin."))
	}
	return nil
}

// godaddyLinks lead to the other pages of a list.
type godaddyLinks []struct{ Rel, Href string }

// next returns the questions of the link to the next page, nil on the last one. Only these are used, never the address:
// the token must not travel to another one.
func (l godaddyLinks) next() url.Values {
	for _, x := range l {
		if u, err := url.Parse(x.Href); x.Rel == "next" && err == nil {
			return u.Query()
		}
	}
	return nil
}

// godaddyLine is a record as GoDaddy writes it. The name of the domain itself is "@".
type godaddyLine struct {
	ID   string `json:"recordId,omitempty"`
	Type string `json:"type"`
	Name string `json:"name"`
	Data string `json:"data"`
	TTL  int    `json:"ttl"`
}

func godaddyPath(zone string) string { return "/zones/" + url.PathEscape(zone) + "/dns-records" }

func godaddyName(zone, name string) string { return under(zone, strings.ToLower(name), "@") }

// try lists the domains, then asks for a record without anything in it, which GoDaddy cannot make. It says no in any
// case, but another no when the token may not change records.
func (g godaddyBook) try(ctx context.Context) error {
	all, err := g.zones(ctx)
	if err != nil {
		return err
	}
	err = g.do(ctx, "POST", godaddyPath(append(all, "example.invalid")[0]), nil, struct{}{}, nil)
	var told *core.Error
	if errors.As(err, &told) && slices.Contains([]string{"bad_key", "key_rights", "account_not_open", "company_away"}, told.Code) {
		return err
	}
	return nil
}

// zones leaves out domains that lead to the nameservers of somebody else: GoDaddy sold them, but does not keep their DNS.
// When it does not name the nameservers, which it does not promise, the domain stays in the list.
func (g godaddyBook) zones(ctx context.Context) (all []string, err error) {
	q := url.Values{"pageSize": {"200"}}
	for {
		var page struct {
			Items []struct {
				Domain, Status string
				NameServers    []string
			}
			Links godaddyLinks
		}
		if err := g.do(ctx, "GET", "/domain-names", q, nil, &page); err != nil {
			return nil, err
		}
		for _, d := range page.Items {
			gone := slices.Contains([]string{"CANCELLED", "CANCELLED_REDEEMABLE", "TRANSFERRED_OUT"}, d.Status)
			if !gone && (len(d.NameServers) == 0 || slices.ContainsFunc(d.NameServers, godaddyServer)) {
				all = append(all, strings.ToLower(strings.TrimSuffix(d.Domain, ".")))
			}
		}
		next := page.Links.next()
		if token := next.Get("pageToken"); token == "" || token == q.Get("pageToken") {
			return all, nil
		}
		q = next
	}
}

func godaddyServer(host string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSuffix(host, ".")), ".domaincontrol.com")
}

func (g godaddyBook) records(ctx context.Context, zone, name string) (out []record, err error) {
	q := url.Values{"pageSize": {"100"}, "name": {godaddyName(zone, name)}}
	for n := 1; ; n++ {
		q.Set("page", strconv.Itoa(n))
		var page struct {
			Items []godaddyLine
			Links godaddyLinks
		}
		if err := g.do(ctx, "GET", godaddyPath(zone), q, nil, &page); err != nil {
			return nil, err
		}
		for _, l := range page.Items {
			r := record{Type: l.Type, Name: full(zone, l.Name), TTL: l.TTL, id: l.ID}
			if !strings.EqualFold(r.Name, name) {
				continue
			}
			switch r.Type {
			case "TXT":
				r.Value = unquoted(l.Data)
			case "CNAME":
				r.Value = strings.TrimSuffix(l.Data, ".")
				if l.Data == "@" { // so people write the domain itself on GoDaddy's own page
					r.Value = zone
				}
			case "A", "AAAA":
				r.Value = l.Data
				if ip, err := netip.ParseAddr(l.Data); err == nil {
					r.Value = ip.String() // one address of version 6 has many spellings
				}
			default:
				continue
			}
			out = append(out, r)
		}
		if len(page.Items) == 0 || page.Links.next() == nil {
			return out, nil
		}
	}
}

// add looks first: when the answer to an earlier try got lost, the record is there already, and GoDaddy may refuse a
// second one or keep both.
func (g godaddyBook) add(ctx context.Context, zone string, r record) error {
	all, err := g.records(ctx, zone, r.Name)
	if err != nil || slices.ContainsFunc(all, r.same) {
		return err
	}
	l := godaddyLine{Type: r.Type, Name: godaddyName(zone, r.Name), Data: r.Value, TTL: min(max(r.TTL, 600), 86400)}
	if r.Type == "CNAME" { // GoDaddy wants the point at the end
		l.Data = strings.TrimSuffix(r.Value, ".") + "."
	}
	return g.do(ctx, "POST", godaddyPath(zone), nil, l, nil)
}

// drop looks first, also when it was given an ID: an ID stays when somebody changes that line at GoDaddy, and then it is
// no longer ours. GoDaddy may hold the same line twice after an answer got lost, so all that say the same go.
func (g godaddyBook) drop(ctx context.Context, zone string, r record) error {
	all, err := g.records(ctx, zone, r.Name)
	for _, x := range all {
		if !x.same(r) {
			continue
		}
		if x.id == "" { // the address would be that of all records
			return errAway(g.name).With(errors.New("a record without recordId"))
		}
		err = g.do(ctx, "DELETE", godaddyPath(zone)+"/"+url.PathEscape(x.id), nil, nil, nil)
		if err != nil && refused(err).Status != http.StatusNotFound {
			return err
		}
	}
	if refused(err).Status == http.StatusNotFound {
		return nil // the line is gone, or the whole domain from this account
	}
	return err
}
