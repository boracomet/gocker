package rent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// hostingerNamesAsk is for how many domains we ask where their DNS is. Hostinger answers 90 questions a minute.
const hostingerNamesAsk = 40

// hostingerNamesKind is Hostinger for names alone.
var hostingerNamesKind = &kind{
	ID: "hostinger", Name: "Hostinger", Base: "https://developers.hostinger.com", Make: "https://hpanel.hostinger.com/profile/api",
	Fields: []Field{{ID: "token", Label: core.T("API token", "API anahtarı"), Secret: true}},
	Steps: []core.Text{
		core.T("Sign in to hPanel, open API under \"Dev tools\" in the side bar, and then \"API tokens\".", "hPanel'de oturum açın, kenar çubuğunda \"Dev tools\" altındaki API'yi, ardından \"API tokens\" bölümünü açın."),
		core.T("Click \"New token\", give it a name of letters, numbers and dashes, and choose when it expires. On that day names stop leading to new apps until you enter a new token here.", "\"New token\" düğmesine tıklayın, harf, rakam ve tirelerden oluşan bir ad verin ve ne zaman sona ereceğini seçin. O günden sonra, buraya yeni bir anahtar girene kadar adlar yeni uygulamalara yönlendirilemez."),
		core.T("Click \"Generate\" and copy the token at once. It is shown only one time.", "\"Generate\" düğmesine tıklayın ve anahtarı hemen kopyalayın. Yalnızca bir kez gösterilir."),
	},
	Note: core.T(
		"Hostinger has no smaller rights for a token: it may do everything your account may do, also buy things, and it cannot be limited to one domain. Only domains that are registered at Hostinger and use its name servers appear here.",
		"Hostinger bir anahtarın yetkilerini daraltmaya izin vermiyor: anahtar, satın alma dahil hesabınızın yapabildiği her şeyi yapabilir ve tek bir alan adıyla sınırlanamaz. Burada yalnızca Hostinger'da kayıtlı olan ve onun ad sunucularını kullanan alan adları görünür."),
	names: hostingerNames,
}

// hostingerNames needs only the field "token".
func hostingerNames(k key, base string, c *http.Client) (book, error) {
	return &hostingerBook{wire{name: "Hostinger", base: base, http: c, sign: bearer(strings.TrimSpace(k["token"])), words: hostingerNamesWords,
		means: func(status int, _, _ string) *core.Error {
			if status == http.StatusConflict { // somebody else changes something there at this moment
				return errAway("Hostinger")
			}
			return nil
		}}}, nil
}

func hostingerNamesWords(_ int, body []byte) (code, said string) {
	var no struct{ Message, Error string }
	_ = json.Unmarshal(body, &no)
	if no.Message == "" {
		no.Message = no.Error
	}
	return "", no.Message
}

type hostingerBook struct{ wire }

// hostingerBookSet is all values of one name and kind. They share one TTL.
type hostingerBookSet struct {
	Name, Type string
	TTL        int
	Records    []struct {
		Content string
		Off     bool `json:"is_disabled"`
	}
}

// off tells whether a value besides this one is switched off. Hostinger switches it on when it writes the set again.
func (s hostingerBookSet) off(besides string) bool {
	for _, l := range s.Records {
		if l.Off && l.Content != besides {
			return true
		}
	}
	return false
}

// hostingerBookPlain writes a value the way it is compared.
func hostingerBookPlain(kind, v string) string {
	switch kind {
	case "TXT":
		return unquoted(v)
	case "CNAME":
		return strings.ToLower(strings.TrimSuffix(v, "."))
	}
	if ip, err := netip.ParseAddr(v); err == nil {
		return ip.String()
	}
	return v
}

func hostingerBookPath(zone string) string { return "/api/dns/v1/zones/" + url.PathEscape(zone) }

func (b *hostingerBook) try(ctx context.Context) error {
	return b.do(ctx, http.MethodGet, "/api/domains/v1/portfolio", nil, nil, nil)
}

// zones leaves out domains whose name servers are somewhere else: Hostinger keeps its old records of them and even
// changes them, but nobody ever sees that. In a very large account not all can be asked about.
func (b *hostingerBook) zones(ctx context.Context) ([]string, error) {
	var list []struct{ Domain, Status string }
	if err := b.do(ctx, http.MethodGet, "/api/domains/v1/portfolio", nil, nil, &list); err != nil {
		return nil, err
	}
	var all, here []string
	for _, d := range list {
		if d.Domain != "" && d.Status == "active" {
			all = append(all, strings.ToLower(strings.TrimSuffix(d.Domain, ".")))
		}
	}
	slices.Sort(all)
	for i, zone := range slices.Compact(all) {
		if i < hostingerNamesAsk {
			if ok, err := b.here(ctx, zone); err != nil {
				return nil, err
			} else if !ok {
				continue
			}
		}
		here = append(here, zone)
	}
	return here, nil
}

// here tells whether the name servers of a domain are Hostinger's. Every domain has its own pair there.
func (b *hostingerBook) here(ctx context.Context, zone string) (bool, error) {
	var d struct {
		Servers struct{ NS1, NS2 string } `json:"name_servers"`
	}
	err := b.do(ctx, http.MethodGet, "/api/domains/v1/portfolio/"+url.PathEscape(zone), nil, nil, &d)
	switch no := refused(err).Status; {
	case no == http.StatusNotFound:
		return false, nil
	case no >= 500: // one unclear answer takes no domain away
		return true, nil
	case err != nil: // whoever goes on asking after "too many" is locked out
		return false, err
	}
	for _, ns := range []string{d.Servers.NS1, d.Servers.NS2} {
		ns = strings.ToLower(strings.TrimSuffix(ns, "."))
		if strings.HasSuffix(ns, ".dns-parking.com") || strings.HasSuffix(ns, ".hostinger.com") {
			return true, nil
		}
	}
	return false, nil
}

// sets returns what stands under one name.
func (b *hostingerBook) sets(ctx context.Context, zone, name string) ([]hostingerBookSet, error) {
	var all []hostingerBookSet
	if err := b.do(ctx, http.MethodGet, hostingerBookPath(zone), nil, nil, &all); err != nil {
		return nil, hostingerBookElsewhere(zone, err)
	}
	return slices.DeleteFunc(all, func(s hostingerBookSet) bool {
		return len(s.Records) == 0 || !strings.EqualFold(full(zone, s.Name), name)
	}), nil
}

func (b *hostingerBook) records(ctx context.Context, zone, name string) (all []record, err error) {
	sets, err := b.sets(ctx, zone, name)
	for _, s := range sets {
		if !slices.Contains([]string{"A", "AAAA", "CNAME", "TXT"}, s.Type) {
			continue
		}
		for _, l := range s.Records {
			if !l.Off {
				all = append(all, record{Type: s.Type, Name: full(zone, s.Name), Value: hostingerBookPlain(s.Type, l.Content), TTL: s.TTL})
			}
		}
	}
	return all, err
}

func (b *hostingerBook) add(ctx context.Context, zone string, r record) error {
	sets, err := b.sets(ctx, zone, r.Name)
	if err != nil {
		return err
	}
	value, ttl := hostingerBookPlain(r.Type, r.Value), r.TTL
	for _, s := range sets {
		if s.Type == r.Type {
			if s.off("") {
				return hostingerBookOff(r.Name)
			}
			for _, l := range s.Records {
				if hostingerBookPlain(s.Type, l.Content) == value {
					return nil
				}
			}
			ttl = 0 // ours would become the TTL of all the others too
		}
		if r.Type == "CNAME" || s.Type == "CNAME" || s.Type == "ALIAS" && r.Type != "TXT" {
			return core.Conflict("record_exists", core.Tf("%s already has a %s record that is in the way. Delete it in hPanel at Hostinger first.", "%s için zaten engel olan bir %s kaydı var. Önce onu Hostinger'daki hPanel'de silin.", r.Name, s.Type))
		}
	}
	if r.Type == "CNAME" {
		value += "."
	}
	in := struct {
		Name    string `json:"name"`
		Type    string `json:"type"`
		Content string `json:"content"`
		TTL     int    `json:"ttl,omitempty"`
	}{under(zone, r.Name, "@"), r.Type, value, ttl}
	err = b.do(ctx, http.MethodPost, hostingerBookPath(zone)+"/records", nil, in, nil)
	if in.TTL > 0 && refused(err).Status == http.StatusUnprocessableEntity {
		in.TTL = 0 // it does not say what its least TTL is, but has a usual one
		err = b.do(ctx, http.MethodPost, hostingerBookPath(zone)+"/records", nil, in, nil)
	}
	return hostingerBookElsewhere(zone, err)
}

func (b *hostingerBook) drop(ctx context.Context, zone string, r record) error {
	sets, err := b.sets(ctx, zone, r.Name)
	if refused(err).Status == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return err
	}
	for _, s := range sets {
		for _, l := range s.Records {
			// Without a content Hostinger deletes everything that has this name and kind.
			if s.Type != r.Type || l.Content == "" || hostingerBookPlain(s.Type, l.Content) != hostingerBookPlain(r.Type, r.Value) {
				continue
			}
			if s.off(l.Content) {
				return hostingerBookOff(r.Name)
			}
			err := b.do(ctx, http.MethodDelete, hostingerBookPath(zone), nil, map[string]any{
				"filters": []map[string]string{{"name": s.Name, "type": s.Type, "content": l.Content}}}, nil)
			if refused(err).Status == http.StatusNotFound {
				return nil
			}
			return err
		}
	}
	return nil
}

// hostingerBookElsewhere says in our words that Hostinger has no DNS for a domain.
func hostingerBookElsewhere(zone string, err error) error {
	var told *core.Error
	if refused(err).Status != http.StatusNotFound || !errors.As(err, &told) {
		return err
	}
	return core.Conflict("dns_elsewhere", core.Tf("Hostinger does not keep the DNS of %s. Set the record where its name servers are.", "%s alan adının DNS'i Hostinger'da tutulmuyor. Kaydı, ad sunucularının bulunduğu yerde oluşturun.", zone)).With(err)
}

func hostingerBookOff(name string) error {
	return core.Conflict("record_off", core.Tf("A record of %s is switched off at Hostinger, and any change here would switch it on. Delete it or switch it on in hPanel first.", "%s için Hostinger'da kapatılmış bir kayıt var ve buradan yapılacak her değişiklik onu yeniden açar. Önce hPanel'de onu silin ya da açın.", name))
}
