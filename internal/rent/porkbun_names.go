package rent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

const (
	porkbunPage = 1000 // domains in one answer
	porkbunAsk  = 40   // for how many domains we look where their DNS is
	porkbunTTL  = 600  // the usual least; an account may have another
	porkbunMask = "ALIAS "
)

var porkbunKind = &kind{
	ID: "porkbun", Name: "Porkbun", Base: "https://api.porkbun.com/api/json/v3", Make: "https://porkbun.com/account/api",
	Fields: []Field{
		{ID: "key", Label: core.T("API key", "API anahtarı"), Example: "pk1_..."},
		{ID: "secret", Label: core.T("Secret key", "Gizli anahtar"), Help: core.T("It begins with sk1_.", "sk1_ ile başlar."), Secret: true},
	},
	Steps: []core.Text{
		core.T("Sign in to Porkbun, click \"Account\" at the top right and choose \"API Access\".", "Porkbun'da oturum açın, sağ üstte \"Account\" düğmesine tıklayın ve \"API Access\" bölümünü seçin."),
		core.T("Give the key a title. Under \"Permissions\" choose your own set and only \"dns\" in it; reading is always included. Limit the key to the domains you want to use here.", "Anahtara bir ad verin. \"Permissions\" altında kendi seçiminizi yapın ve yalnızca \"dns\" iznini verin; okuma izni her zaman dahildir. Anahtarı burada kullanmak istediğiniz alan adlarıyla sınırlayın."),
		core.T("Click \"Create API Key\" and copy both keys at once. The secret key is shown only one time.", "\"Create API Key\" düğmesine tıklayın ve iki anahtarı da hemen kopyalayın. Gizli anahtar yalnızca bir kez gösterilir."),
		core.T("Open \"Domain Management\", click \"Details\" next to each of these domains and switch on \"API Access\".", "\"Domain Management\" bölümünü açın, bu alan adlarının her birinin yanındaki \"Details\" düğmesine tıklayın ve \"API Access\" seçeneğini açın."),
	},
	Note: core.T(
		"Only domains with \"API Access\" switched on that use Porkbun's name servers appear here. If you limit the key to certain IP addresses, the address of this machine must be among them.",
		"Burada yalnızca \"API Access\" seçeneği açık olan ve Porkbun'un ad sunucularını kullanan alan adları görünür. Anahtarı belirli IP adresleriyle sınırlarsanız bu makinenin adresi de aralarında olmalıdır."),
	names: porkbunNames,
}

var (
	errPorkbunShut = core.Conflict("api_access_off", core.T(
		"Porkbun opens a domain to keys only when you allow it. Click \"Details\" next to the domain under \"Domain Management\" there, and switch on \"API Access\".",
		"Porkbun bir alan adını anahtarlara ancak siz izin verirseniz açar. Orada \"Domain Management\" altında alan adının yanındaki \"Details\" düğmesine tıklayın ve \"API Access\" seçeneğini açın."))
	errPorkbunAddress = core.Conflict("key_address", core.T(
		"This Porkbun key only works from certain IP addresses, and this machine is not among them. Add its address to the key under \"API Access\" there.",
		"Bu Porkbun anahtarı yalnızca belirli IP adreslerinden çalışıyor ve bu makine onların arasında değil. Oradaki \"API Access\" bölümünde bu makinenin adresini anahtara ekleyin."))
	errPorkbunDomain = core.Conflict("key_domain", core.T(
		"This Porkbun key is limited to other domains. Add this one to the key under \"API Access\" there.",
		"Bu Porkbun anahtarı başka alan adlarıyla sınırlı. Oradaki \"API Access\" bölümünde bu alan adını da anahtara ekleyin."))
)

func porkbunNames(k key, base string, c *http.Client) (book, error) {
	return porkbunBook{wire{name: "Porkbun", base: base, http: c,
		sign: func(r *http.Request, _ []byte) error {
			r.Header.Set("X-API-Key", strings.TrimSpace(k["key"]))
			r.Header.Set("X-Secret-API-Key", strings.TrimSpace(k["secret"]))
			return nil
		},
		words: func(_ int, body []byte) (string, string) {
			var no struct{ Code, Message string }
			_ = json.Unmarshal(body, &no)
			return no.Code, no.Message
		},
		means: porkbunMeans}}, nil
}

// porkbunMeans is needed because a wrong key is a 400 there, and a 403 has many reasons.
func porkbunMeans(status int, code, said string) *core.Error {
	if strings.HasPrefix(code, "INVALID_API_KEYS") { // some have a number behind it, the one from /ping has none
		return errKey("Porkbun")
	}
	switch code {
	case "API_KEY_REQUIRED", "MISSING_SECRETAPIKEY", "INVALID_USER":
		return errKey("Porkbun")
	case "INSUFFICIENT_SCOPE":
		return errRights("Porkbun")
	case "IP_NOT_ALLOWED":
		return errPorkbunAddress
	case "DOMAIN_NOT_ALLOWED":
		return errPorkbunDomain
	case "API_ACCESS_DISABLED":
		return errPorkbunShut
	}
	if status == http.StatusForbidden && said != "" {
		return errRefused("Porkbun", said)
	}
	return nil
}

type porkbunBook struct{ wire }

// ask is do for a company that also writes into the answer whether it worked.
func (b porkbunBook) ask(ctx context.Context, method, path string, q url.Values, in, out any) error {
	var raw json.RawMessage
	if err := b.do(ctx, method, path, q, in, &raw); err != nil {
		return err
	}
	var how struct{ Status string }
	if err := json.Unmarshal(raw, &how); err != nil || how.Status != "SUCCESS" {
		return b.no(http.StatusBadRequest, raw)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errAway(b.name).With(err)
	}
	return nil
}

func (b porkbunBook) try(ctx context.Context) error {
	var me struct {
		Valid  bool `json:"credentialsValid"` // without a key the answer is friendly too
		Scopes []string
	}
	if err := b.ask(ctx, "GET", "/ping", nil, nil, &me); err != nil {
		return err
	}
	if !me.Valid {
		return errKey(b.name)
	}
	if len(me.Scopes) > 0 && !slices.Contains(me.Scopes, "dns") && !slices.Contains(me.Scopes, "full") {
		return errRights(b.name)
	}
	all, err := b.domains(ctx)
	if err == nil && len(all) > 0 && !slices.ContainsFunc(all, porkbunDomain.open) {
		return errPorkbunShut
	}
	return err
}

type porkbunDomain struct {
	Domain    string
	APIAccess int
	NotLocal  int // Porkbun says that it does not keep the DNS
}

func (d porkbunDomain) open() bool { return d.APIAccess == 1 }

func (b porkbunBook) domains(ctx context.Context) (all []porkbunDomain, err error) {
	for {
		var page struct{ Domains []porkbunDomain }
		q := url.Values{"start": {strconv.Itoa(len(all))}, "sortName": {"domain"}}
		if err := b.ask(ctx, "GET", "/domain/listAll", q, nil, &page); err != nil {
			return nil, err
		}
		if all = append(all, page.Domains...); len(page.Domains) < porkbunPage {
			return all, nil
		}
	}
}

// zones leaves out domains that were only bought there and have their DNS somewhere else. In a very large account that
// would be too many questions, and add says it then.
func (b porkbunBook) zones(ctx context.Context) ([]string, error) {
	all, err := b.domains(ctx)
	if err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(d porkbunDomain) bool { return !d.open() })
	ask := len(all) <= porkbunAsk
	var out []string
	for _, d := range all {
		here := d.NotLocal == 0
		if ask {
			ns, known, err := b.here(ctx, d.Domain)
			if err != nil && ctx.Err() != nil {
				return nil, err
			}
			if known { // one unclear answer does not take a domain away
				here = ns
			}
			ask = err == nil || refused(err).Status == http.StatusBadRequest // too many questions, or a registry is silent
		}
		if here {
			out = append(out, strings.ToLower(strings.TrimSuffix(d.Domain, ".")))
		}
	}
	return out, nil
}

// here tells whether a domain uses Porkbun's name servers. It is not known when the registry does not say.
func (b porkbunBook) here(ctx context.Context, zone string) (here, known bool, err error) {
	var a struct{ NS []string }
	err = b.ask(ctx, "GET", "/domain/getNs/"+url.PathEscape(zone), nil, nil, &a)
	return slices.ContainsFunc(a.NS, func(s string) bool {
		return strings.HasSuffix(strings.ToLower(strings.TrimSuffix(s, ".")), ".porkbun.com")
	}), len(a.NS) > 0, err
}

// records shows an ALIAS as a CNAME. It leads the whole name somewhere just the same, no address can stand beside it,
// and every new domain has one for the parking page.
func (b porkbunBook) records(ctx context.Context, zone, name string) (out []record, err error) {
	var a struct {
		Records []struct{ ID, Name, Type, Content, TTL string }
	}
	if err := b.ask(ctx, "GET", "/dns/retrieve/"+url.PathEscape(zone), nil, nil, &a); err != nil {
		return nil, err
	}
	for _, l := range a.Records {
		ttl, _ := strconv.Atoi(l.TTL)
		r := record{Type: l.Type, Name: full(zone, l.Name), Value: l.Content, TTL: ttl, id: l.ID}
		if r.Type == "ALIAS" {
			r.Type, r.id = "CNAME", porkbunMask+l.ID
		}
		if strings.EqualFold(r.Name, name) && slices.Contains([]string{"A", "AAAA", "CNAME", "TXT"}, r.Type) {
			r.Value = porkbunPlain(r)
			out = append(out, r)
		}
	}
	return out, nil
}

// porkbunPlain writes a value the way it is compared.
func porkbunPlain(r record) string {
	switch r.Type {
	case "TXT":
		return unquoted(r.Value)
	case "CNAME":
		return strings.TrimSuffix(r.Value, ".")
	}
	if ip, err := netip.ParseAddr(r.Value); err == nil {
		return ip.String()
	}
	return r.Value
}

// add asks first where the DNS of the domain is: Porkbun takes a record also when nobody will ever see it.
func (b porkbunBook) add(ctx context.Context, zone string, r record) error {
	if here, known, _ := b.here(ctx, zone); known && !here {
		return core.Conflict("dns_elsewhere", core.Tf(
			"%s does not use Porkbun's name servers, so a record there would change nothing. Connect the company that keeps its DNS, or choose Porkbun's name servers for it.",
			"%s Porkbun'un ad sunucularını kullanmıyor; bu yüzden oradaki bir kayıt hiçbir şeyi değiştirmez. DNS'ini tutan şirketi bağlayın ya da bu alan adı için Porkbun'un ad sunucularını seçin.", zone))
	}
	in := struct {
		Name    string `json:"name"`
		Type    string `json:"type"`
		Content string `json:"content"`
		TTL     int    `json:"ttl,omitempty"` // none = the least this account may have
	}{under(zone, r.Name, ""), r.Type, porkbunPlain(r), r.TTL}
	if in.TTL < porkbunTTL {
		in.TTL = 0
	}
	if r.Type == "CNAME" && (in.Name == "" || strings.HasPrefix(r.id, porkbunMask)) {
		in.Type = "ALIAS"
	}
	err := b.ask(ctx, "POST", "/dns/create/"+url.PathEscape(zone), nil, in, nil)
	if refused(err).Code == "DUPLICATE_RECORD" {
		return nil
	}
	return err
}

// drop reads first, also when it knows the ID: a line keeps it when somebody gives it another value.
func (b porkbunBook) drop(ctx context.Context, zone string, r record) error {
	all, err := b.records(ctx, zone, r.Name)
	if err != nil {
		return err
	}
	r.Value = porkbunPlain(r)
	for _, l := range all {
		if !l.same(r) {
			continue
		}
		err := b.ask(ctx, "POST", "/dns/delete/"+url.PathEscape(zone)+"/"+url.PathEscape(strings.TrimPrefix(l.id, porkbunMask)), nil, struct{}{}, nil)
		if refused(err).Code == "INVALID_RECORD_ID" { // somebody was faster
			return nil
		}
		return err
	}
	return nil
}
