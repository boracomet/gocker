package rent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// netcupKind is netcup, which only keeps names for us. It has two APIs. This is the new one, described at
// https://api.netcup.com/v1/openapi.json. The one with sessions goes away and does not tell everybody their domains.
var netcupKind = &kind{
	ID: "netcup", Name: "netcup", Base: "https://api.netcup.com", Make: "https://www.customercontrolpanel.de/?login_language=en-US",
	Fields: []Field{{ID: "token", Label: core.T("API key", "API anahtarı"), Secret: true,
		Help: core.T("From the section “API Keys”, not from “Legacy API Keys”.", "“Legacy API Keys” bölümünden değil, “API Keys” bölümünden.")}},
	Steps: []core.Text{
		core.T("Sign in to netcup's Customer Control Panel. Open “Master Data” on the left, then “API” at the top right.", "netcup'ın Customer Control Panel'inde oturum açın. Solda “Master Data”, ardından sağ üstte “API” bölümünü açın."),
		core.T("In the section “API Keys”, click “Creating an API Key”. The section “Legacy API Keys” below it has a button with the same name: that key does not work here.", "“API Keys” bölümünde “Creating an API Key” düğmesine tıklayın. Altındaki “Legacy API Keys” bölümünde aynı adda bir düğme daha var: oradaki anahtar burada çalışmaz."),
		core.T("Enter a description, for example Gocker. Read the terms of use, tick the box if you agree, and click “Confirm”.", "Bir açıklama yazın, örneğin Gocker. Kullanım koşullarını okuyun, kabul ediyorsanız kutuyu işaretleyin ve “Confirm” düğmesine tıklayın."),
		core.T("Copy the key from the list in “API Keys”.", "Anahtarı “API Keys” bölümündeki listeden kopyalayın."),
	},
	Note: core.T(
		"This works for domains that have the tab “CloudDNS” at netcup. Older domains with the tab “DNS” do not appear here until netcup moves them to CloudDNS, which it does step by step. A key cannot be limited: it reaches every domain in the account. If you no longer need it, delete it there.",
		"Bu, netcup'ta “CloudDNS” sekmesi olan alan adlarıyla çalışır. “DNS” sekmesi olan eski alan adları, netcup onları CloudDNS'e taşıyana kadar burada görünmez; netcup bunu adım adım yapıyor. Anahtar sınırlandırılamaz: hesaptaki bütün alan adlarına erişir. Artık gerekmiyorsa oradan silin."),
	names: netcupNames,
}

var (
	errNetcupDomain = core.Conflict("domain_missing", core.T(
		"This domain is not among those that netcup keeps in CloudDNS for this account. Look there whether the domain has the tab “CloudDNS”.",
		"Bu alan adı, netcup'ın bu hesap için CloudDNS'te tuttuğu alan adları arasında değil. Orada alan adının “CloudDNS” sekmesi olup olmadığına bakın."))
	errNetcupFixed = core.Conflict("company_protected", core.T(
		"netcup does not allow this record to be changed.", "netcup bu kaydın değiştirilmesine izin vermiyor."))
	errNetcupEmpty = core.Conflict("domain_not_ready", core.T(
		"netcup does not show which records of this domain are in use. Open the tab “CloudDNS” of the domain there, save its records once and try again.",
		"netcup bu alan adının hangi kayıtlarının kullanımda olduğunu göstermiyor. Orada alan adının “CloudDNS” sekmesini açın, kayıtları bir kez kaydedin ve yeniden deneyin."))
	errNetcupPart = core.Unavailable("list_incomplete", core.T(
		"netcup showed only a part of its list, so nothing was changed. Please try again in a moment.",
		"netcup listesinin yalnızca bir bölümünü gösterdi, bu yüzden hiçbir şey değiştirilmedi. Lütfen birazdan yeniden deneyin."))
)

type netcupBook struct{ *wire }

// netcupNames needs only the field "token".
func netcupNames(k key, base string, c *http.Client) (book, error) {
	return netcupBook{&wire{name: "netcup", base: base, http: c, sign: bearer(strings.TrimSpace(k["token"])),
		words: func(_ int, body []byte) (string, string) {
			var no struct {
				Errors []struct{ Code, Message string }
			}
			_ = json.Unmarshal(body, &no)
			var said []string
			for _, e := range no.Errors {
				said = append(said, e.Message)
			}
			if len(said) == 0 {
				return "", ""
			}
			return no.Errors[0].Code, strings.Join(said, " ")
		},
		means: func(_ int, code, _ string) *core.Error {
			if code == "authenticationError" { // it comes with status 400
				return errKey("netcup")
			}
			return nil
		}}}, nil
}

// netcupAll reads a list to its end. The first question goes without a page, because not every list documents one.
func netcupAll[T any](ctx context.Context, n netcupBook, path string, q url.Values) (all []T, err error) {
	for page := 1; ; page++ {
		if page > 1 {
			q.Set("page", strconv.Itoa(page))
		}
		var a struct {
			Result []T
			Meta   struct{ Pagination struct{ Page, LastPage int } }
		}
		if err := n.do(ctx, "GET", path, q, nil, &a); err != nil {
			return nil, err
		}
		if page > 1 && a.Meta.Pagination.Page != page { // the same part again
			return nil, errNetcupPart
		}
		all = append(all, a.Result...)
		if len(a.Result) == 0 || page >= a.Meta.Pagination.LastPage {
			return all, nil
		}
	}
}

type netcupDomain struct {
	ID           int
	FQDN         string
	IsDNSManaged bool // it is in CloudDNS
}

// domains returns those whose records can be changed. An account without any gets the status 404.
func (n netcupBook) domains(ctx context.Context, q url.Values) ([]netcupDomain, error) {
	q.Set("perPage", "100")
	all, err := netcupAll[netcupDomain](ctx, n, "/v1/domain", q)
	if refused(err).Status == http.StatusNotFound {
		return nil, nil
	}
	return slices.DeleteFunc(all, func(d netcupDomain) bool { return !d.IsDNSManaged }), err
}

// try can only ask whether the key is known: keys have no rights of their own there.
func (n netcupBook) try(ctx context.Context) error {
	_, err := n.domains(ctx, url.Values{})
	return err
}

func (n netcupBook) zones(ctx context.Context) (out []string, err error) {
	all, err := n.domains(ctx, url.Values{})
	for _, d := range all {
		out = append(out, strings.ToLower(strings.TrimSuffix(d.FQDN, ".")))
	}
	return out, err
}

type netcupRecord struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	RData     string `json:"rdata"`
	TTL       *int   `json:"ttl"`
	Immutable bool   `json:"immutable,omitempty"`
}

// at is the full name. A name there is always meant inside the domain, even when it looks like a whole one.
func (x netcupRecord) at(zone string) string {
	if x.Name == "@" {
		return zone
	}
	return strings.ToLower(x.Name) + "." + zone
}

// ours puts a record into our words. The id keeps the value as netcup wrote it.
func (x netcupRecord) ours(zone string) record {
	r := record{Type: x.Type, Name: x.at(zone), Value: x.RData, id: x.RData}
	if x.TTL != nil {
		r.TTL = *x.TTL
	}
	switch x.Type {
	case "TXT":
		r.Value = unquoted(x.RData)
	case "CNAME":
		r.Value = strings.TrimSuffix(x.RData, ".")
	default:
		r.Value = netcupAddress(x.RData)
	}
	return r
}

// netcupAddress makes different spellings of one IPv6 address equal.
func netcupAddress(v string) string {
	if ip, err := netip.ParseAddr(v); err == nil {
		return ip.String()
	}
	return v
}

// netcupWrite is the other way round. What was read there goes back letter by letter.
func netcupWrite(r record) string {
	switch {
	case r.id != "":
		return r.id
	case r.Type == "CNAME":
		return strings.ToLower(strings.TrimSuffix(r.Value, ".")) + "." // netcup asks for small letters
	case r.Type == "TXT" && (r.Value == "" || strings.ContainsAny(r.Value, " \t\";()\\@$")):
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(r.Value) + `"`
	}
	return r.Value
}

// read returns the number of a domain and what stands under one name, of the kinds that concern us. Every change makes
// a new revision of the domain. The one in use has the highest serial, and one that nobody has put to use has none.
func (n netcupBook) read(ctx context.Context, zone, name string) (path string, out []netcupRecord, err error) {
	all, err := n.domains(ctx, url.Values{"fqdn": {strings.ToLower(zone)}})
	if err != nil {
		return "", nil, err
	}
	i := slices.IndexFunc(all, func(d netcupDomain) bool { return strings.EqualFold(strings.TrimSuffix(d.FQDN, "."), zone) })
	if i < 0 {
		return "", nil, errNetcupDomain
	}
	path = fmt.Sprintf("/v1/domain/%d", all[i].ID)
	type revision struct {
		Identifier string
		Serial     *int64
	}
	revisions, err := netcupAll[revision](ctx, n, path+"/dns/revision", url.Values{"perPage": {"100"}})
	if err != nil && refused(err).Status != http.StatusNotFound {
		return "", nil, err
	}
	var live revision
	for _, r := range revisions {
		if r.Serial != nil && (live.Serial == nil || *r.Serial > *live.Serial) {
			live = r
		}
	}
	if live.Serial == nil {
		return "", nil, errNetcupEmpty
	}
	lines, err := netcupAll[netcupRecord](ctx, n, path+"/dns/revision/"+url.PathEscape(live.Identifier)+"/record", url.Values{})
	for _, l := range lines {
		if strings.EqualFold(l.at(zone), name) && slices.Contains([]string{"A", "AAAA", "CNAME", "TXT"}, l.Type) {
			out = append(out, l)
		}
	}
	return path, out, err
}

func (n netcupBook) records(ctx context.Context, zone, name string) (out []record, err error) {
	_, lines, err := n.read(ctx, zone, name)
	for _, l := range lines {
		out = append(out, l.ours(zone))
	}
	return out, err
}

func (n netcupBook) add(ctx context.Context, zone string, r record) error {
	return n.change(ctx, zone, r, "create")
}

func (n netcupBook) drop(ctx context.Context, zone string, r record) error {
	return n.change(ctx, zone, r, "delete")
}

// change sends netcup only the one line that comes or goes, never the others.
func (n netcupBook) change(ctx context.Context, zone string, r record, what string) error {
	if r.Type == "AAAA" {
		r.Value = netcupAddress(r.Value)
	}
	stands := func(l netcupRecord) bool { return l.ours(zone).same(r) }
	path, lines, err := n.read(ctx, zone, r.Name)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(lines, stands)
	if (i >= 0) == (what == "create") {
		return nil
	}
	var line netcupRecord
	if what == "delete" {
		if line = lines[i]; line.Immutable {
			return errNetcupFixed
		}
	} else {
		ttl := max(r.TTL, 1)
		line = netcupRecord{Name: strings.ToLower(under(zone, r.Name, "@")), Type: r.Type, RData: netcupWrite(r), TTL: &ttl}
		for _, l := range lines { // values of one name and kind have to share their TTL
			if l.Type == r.Type && l.TTL != nil {
				line.TTL = l.TTL
			}
		}
	}
	err = n.do(ctx, "POST", path+"/changeset", nil, map[string]any{"autoCommit": true, "strict": true, what: []netcupRecord{line}}, nil)
	if s := refused(err).Status; s == http.StatusBadRequest || s == http.StatusUnprocessableEntity {
		// Somebody may have done the same a moment before us.
		if _, now, e := n.read(ctx, zone, r.Name); e == nil && slices.ContainsFunc(now, stands) == (what == "create") {
			return nil
		}
	}
	return err
}
