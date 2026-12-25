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
	gandiLeastTTL = 300 // seconds
	gandiPage     = 100 // domains in one answer
)

// gandiKind is Gandi, which only keeps names for us.
var gandiKind = &kind{
	ID: "gandi", Name: "Gandi", Base: "https://api.gandi.net", Make: "https://admin.gandi.net/organizations/account/pat",
	Fields: []Field{{ID: "token", Label: core.T("Personal access token", "Kişisel erişim anahtarı"), Secret: true}},
	Steps: []core.Text{
		core.T("Sign in to Gandi, click \"Create a token\" and choose the organization your domain belongs to.", "Gandi'de oturum açın, \"Create a token\" düğmesine tıklayın ve alan adınızın ait olduğu kuruluşu seçin."),
		core.T("Give it a name. At \"Expires in\", \"1 year\" is the longest. On that day names stop leading to new apps until you enter a new token here.", "Bir ad verin. \"Expires in\" bölümünde en uzun süre \"1 year\" seçeneğidir. O günden sonra, buraya yeni bir anahtar girene kadar adlar yeni uygulamalara yönlendirilemez."),
		core.T("At \"Token resources\" choose \"Restrict to selected products\" and add only the domains you want to use here.", "\"Token resources\" bölümünde \"Restrict to selected products\" seçeneğini seçin ve yalnızca burada kullanmak istediğiniz alan adlarını ekleyin."),
		core.T("At \"Permissions\" turn on only \"Manage domain name technical configurations\". If Gandi does not accept the token or your domain does not appear here, turn on \"See and renew domain names\" too.", "\"Permissions\" bölümünde yalnızca \"Manage domain name technical configurations\" iznini açın. Gandi anahtarı kabul etmezse ya da alan adınız burada görünmezse \"See and renew domain names\" iznini de açın."),
		core.T("Click \"Create\", then \"Copy\". The token is shown only one time.", "\"Create\", ardından \"Copy\" düğmesine tıklayın. Anahtar yalnızca bir kez gösterilir."),
	},
	Note: core.T(
		"The domain has to use Gandi's own name servers (LiveDNS). A token belongs to one organization at Gandi: for domains of another one, connect a second account with a token from there.",
		"Alan adının Gandi'nin kendi ad sunucularını (LiveDNS) kullanması gerekir. Bir anahtar Gandi'de tek bir kuruluşa aittir: başka bir kuruluşun alan adları için oradan alınan bir anahtarla ikinci bir hesap bağlayın."),
	names: gandiNames,
}

// gandiNames needs only the field "token".
func gandiNames(k key, base string, c *http.Client) (book, error) {
	return &gandiBook{wire{name: "Gandi", base: base, http: c, sign: bearer(strings.TrimSpace(k["token"])), words: gandiWords, means: gandiMeans}}, nil
}

func gandiWords(_ int, body []byte) (code, said string) {
	var no struct{ Message, Cause string }
	_ = json.Unmarshal(body, &no)
	if no.Message == "" {
		no.Message = no.Cause
	}
	return "", no.Message
}

// gandiMeans exists because Gandi answers the same for a token that is wrong, too old, or not allowed to do something.
func gandiMeans(status int, _, _ string) *core.Error {
	if status != http.StatusForbidden {
		return nil
	}
	return core.Conflict("key_rights", core.T(
		"Gandi does not let this token do that. It may have expired, or it was not made for this domain. Make a new one with the rights that are shown where you connect the account.",
		"Gandi bu anahtarın bunu yapmasına izin vermiyor. Süresi dolmuş olabilir ya da bu alan adı için oluşturulmamıştır. Hesabı bağladığınız yerde gösterilen izinlerle yeni bir tane oluşturun."))
}

type gandiBook struct{ wire }

// gandiSet is all values of one name and kind. They share one TTL.
type gandiSet struct {
	Type   string   `json:"rrset_type"`
	Values []string `json:"rrset_values"`
	TTL    int      `json:"rrset_ttl"`
}

// gandiChange leaves every value alone that it does not name.
type gandiChange struct {
	Add    []string `json:"add_rrset_values,omitempty"`
	Remove []string `json:"remove_rrset_values,omitempty"`
	TTL    int      `json:"rrset_ttl,omitempty"`
}

func (b *gandiBook) try(ctx context.Context) error {
	err := b.do(ctx, http.MethodGet, "/v5/livedns/domains", url.Values{"per_page": {"1"}}, nil, nil)
	if no := refused(err); no.Status == http.StatusForbidden {
		return errKey(b.name).With(&no)
	}
	return err
}

// zones asks for every organization as well, because without one Gandi lists only what belongs to the person.
func (b *gandiBook) zones(ctx context.Context) (all []string, err error) {
	if all, err = b.zonesOf(ctx, "", all); err != nil {
		return nil, err
	}
	var groups []struct{ ID string }
	if err := b.do(ctx, http.MethodGet, "/v5/organization/organizations", nil, nil, &groups); err != nil && refused(err).Status != http.StatusForbidden {
		return nil, err
	}
	for _, g := range groups {
		if all, err = b.zonesOf(ctx, g.ID, all); err != nil && refused(err).Status != http.StatusForbidden {
			return nil, err
		}
	}
	return all, nil
}

// zonesOf puts the domains of one organization into the list. The page after the last one is empty.
func (b *gandiBook) zonesOf(ctx context.Context, group string, all []string) ([]string, error) {
	q := url.Values{"per_page": {strconv.Itoa(gandiPage)}}
	if group != "" {
		q.Set("sharing_id", group)
	}
	for page := 1; ; page++ {
		q.Set("page", strconv.Itoa(page))
		var some []struct{ FQDN string }
		if err := b.do(ctx, http.MethodGet, "/v5/livedns/domains", q, nil, &some); err != nil || len(some) == 0 {
			return all, err
		}
		for _, z := range some {
			if name := strings.ToLower(strings.TrimSuffix(z.FQDN, ".")); !slices.Contains(all, name) {
				all = append(all, name)
			}
		}
	}
}

func gandiPath(zone, name string) string {
	return "/v5/livedns/domains/" + url.PathEscape(zone) + "/records/" + url.QueryEscape(under(zone, strings.ToLower(name), "@"))
}

// sets returns everything that stands under one name, of every kind.
func (b *gandiBook) sets(ctx context.Context, zone, name string) (all []gandiSet, err error) {
	err = b.do(ctx, http.MethodGet, gandiPath(zone, name), nil, nil, &all)
	if refused(err).Status == http.StatusNotFound {
		return nil, nil
	}
	return all, err
}

func (b *gandiBook) records(ctx context.Context, zone, name string) (all []record, err error) {
	sets, err := b.sets(ctx, zone, name)
	for _, s := range sets {
		if !slices.Contains([]string{"A", "AAAA", "CNAME", "TXT"}, s.Type) {
			continue
		}
		for _, v := range s.Values {
			all = append(all, record{Type: s.Type, Name: strings.ToLower(name), Value: gandiPlain(zone, s.Type, v), TTL: s.TTL})
		}
	}
	return all, err
}

// add makes a new set only where Gandi agrees that there is none, and otherwise adds one value to the set that is there.
func (b *gandiBook) add(ctx context.Context, zone string, r record) error {
	return b.change(ctx, zone, r, func(sets []gandiSet) error {
		var there *gandiSet
		for i, s := range sets {
			if s.Type == r.Type {
				if there = &sets[i]; len(s.spelled(zone, r)) > 0 {
					return nil
				}
			}
			// Beside a CNAME nothing else counts, and an ALIAS stands for the addresses: one of the two would stop working.
			if s.Type == "CNAME" || r.Type == "CNAME" || s.Type == "ALIAS" && r.Type != "TXT" {
				return core.Conflict("record_exists", core.Tf("%s already has another record at Gandi that does not go together with this one. Delete that record there first.", "%s için Gandi'de bununla birlikte kullanılamayan başka bir kayıt var. Önce oradaki kaydı silin.", r.Name))
			}
		}
		value, path := gandiSpell(r), gandiPath(zone, r.Name)+"/"+r.Type
		if there != nil {
			return b.do(ctx, http.MethodPatch, path, nil, gandiChange{Add: []string{value}, TTL: there.TTL}, nil)
		}
		return b.do(ctx, http.MethodPost, path, nil, map[string]any{"rrset_values": []string{value}, "rrset_ttl": max(r.TTL, gandiLeastTTL)}, nil)
	})
}

func (b *gandiBook) drop(ctx context.Context, zone string, r record) error {
	return b.change(ctx, zone, r, func(sets []gandiSet) error {
		for _, s := range sets {
			if s.Type != r.Type {
				continue
			}
			if ours := s.spelled(zone, r); len(ours) > 0 {
				return b.do(ctx, http.MethodPatch, gandiPath(zone, r.Name)+"/"+r.Type, nil, gandiChange{Remove: ours, TTL: s.TTL}, nil)
			}
		}
		return nil
	})
}

// change reads a name and lets do change it. When somebody else made or deleted the same set in between, it looks again:
// the proofs for several certificates come and go under one name.
func (b *gandiBook) change(ctx context.Context, zone string, r record, do func([]gandiSet) error) (no error) {
	for range 3 {
		sets, err := b.sets(ctx, zone, r.Name)
		if err != nil {
			return err
		}
		no = do(sets)
		if s := refused(no).Status; s != http.StatusConflict && s != http.StatusNotFound {
			return no
		}
	}
	return no
}

// spelled returns the values that say the same as a record, the way Gandi writes them.
func (s gandiSet) spelled(zone string, r record) (all []string) {
	r.Value = gandiPlain(zone, r.Type, gandiSpell(r))
	for _, v := range s.Values {
		if (record{Type: s.Type, Name: r.Name, Value: gandiPlain(zone, s.Type, v)}).same(r) {
			all = append(all, v)
		}
	}
	return all
}

// gandiSpell writes a value as it stands in the file of a domain: a text in quotation marks and in pieces of at most 255
// characters, a name with a point at the end.
func gandiSpell(r record) string {
	switch r.Type {
	case "CNAME":
		return strings.TrimSuffix(r.Value, ".") + "."
	case "TXT":
		var parts []string
		for p := range slices.Chunk([]byte(r.Value), 255) {
			parts = append(parts, `"`+strings.ReplaceAll(string(p), `"`, `\"`)+`"`)
		}
		return strings.Join(parts, " ")
	}
	return r.Value
}

func gandiPlain(zone, kind, v string) string {
	switch kind {
	case "TXT":
		return unquoted(v)
	case "CNAME":
		if !strings.HasSuffix(v, ".") { // without a point at the end it is a name inside the domain
			return full(zone, v)
		}
		return strings.ToLower(strings.TrimSuffix(v, "."))
	}
	if ip, err := netip.ParseAddr(v); err == nil {
		return ip.String()
	}
	return v
}
