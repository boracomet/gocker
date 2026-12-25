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
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// The DNS of Hetzner is a part of the Cloud API, so the token that opens servers changes names too. Built from
// https://docs.hetzner.cloud/reference/cloud#tag/zone-rrsets and the OpenAPI description behind it, and from
// https://docs.hetzner.com/networking/dns/record-types/overview/.

// hetznerNamesStep belongs to the steps for the token, hetznerNamesNote to what people should know before.
var (
	hetznerNamesStep = core.T("If Gocker should also look after your domains, make the token in the project that holds them. To let it reach only one domain, first give that domain a project of its own: in the list of zones, click the three dots, then “Transfer to Project”.",
		"Gocker alan adlarınızla da ilgilenecekse token'ı onların bulunduğu projede oluşturun. Yalnızca tek bir alan adına erişmesi için önce o alan adına ayrı bir proje verin: zone listesinde üç noktaya, ardından “Transfer to Project” seçeneğine tıklayın.")
	hetznerNamesNote = core.T("A token of the old DNS Console (dns.hetzner.com) no longer works. Make a new one in Hetzner Console.",
		"Eski DNS Console'un (dns.hetzner.com) token'ı artık çalışmaz. Hetzner Console'da yeni bir tane oluşturun.")
)

const (
	hetznerNamesTTL  = 60 // the least
	hetznerNamesWait = 2 * time.Minute
)

type hetznerNamesBook struct{ *wire }

func hetznerNames(k key, base string, c *http.Client) (book, error) {
	return hetznerNamesBook{&wire{name: "Hetzner", base: base, http: c, sign: bearer(strings.TrimSpace(k["token"])), words: hetznerNamesWords, means: hetznerNamesMeans}}, nil
}

func hetznerNamesWords(_ int, body []byte) (code, said string) {
	var a struct {
		Error struct{ Code, Message string }
	}
	_ = json.Unmarshal(body, &a) // what is no JSON has no words
	return a.Error.Code, a.Error.Message
}

func hetznerNamesMeans(_ int, code, _ string) *core.Error {
	switch code {
	case "maintenance", "locked", "conflict":
		return errAway("Hetzner")
	case "not_found":
		return core.Conflict("zone_gone", core.T("This domain is not in the project of the token at Hetzner. Move it there, or connect the project that holds it.",
			"Bu alan adı Hetzner'de token'ın ait olduğu projede değil. Onu oraya taşıyın ya da bulunduğu projeyi bağlayın."))
	case "incorrect_zone_mode":
		return core.Conflict("domain_elsewhere", core.T("Hetzner only copies the records of this domain from another name server. Change them there.",
			"Hetzner bu alan adının kayıtlarını yalnızca başka bir ad sunucusundan kopyalıyor. Kayıtları orada değiştirin."))
	case "protected":
		return core.Conflict("company_protected", core.T("The records of this name are protected against changes at Hetzner. Switch the protection off there and try again.",
			"Bu adın kayıtları Hetzner'de değişikliğe karşı korunuyor. Korumayı orada kapatıp yeniden deneyin."))
	}
	return nil
}

// try asks for a new domain without saying which. Nothing can come of that, but a token that may only read is refused.
func (h hetznerNamesBook) try(ctx context.Context) error {
	err := h.do(ctx, "POST", "/zones", nil, struct{}{}, nil)
	switch refused(err).Code {
	case "invalid_input", "json_error", "resource_limit_exceeded":
		return nil
	}
	return err
}

// zones leaves out the domains that Hetzner only copies from elsewhere: their records cannot be changed there.
func (h hetznerNamesBook) zones(ctx context.Context) (all []string, err error) {
	q := url.Values{"mode": {"primary"}, "per_page": {"50"}}
	for page := 1; ; {
		q.Set("page", strconv.Itoa(page))
		var a struct {
			Zones []struct{ Name string }
			Meta  struct {
				Pagination struct {
					Next int `json:"next_page"`
				}
			}
		}
		if err := h.do(ctx, "GET", "/zones", q, nil, &a); err != nil {
			return nil, err
		}
		for _, z := range a.Zones {
			all = append(all, strings.ToLower(z.Name))
		}
		if a.Meta.Pagination.Next <= page {
			return all, nil
		}
		page = a.Meta.Pagination.Next
	}
}

// hetznerNamesSet is all values of one name and kind. They share one TTL; nil means that of the domain.
type hetznerNamesSet struct {
	Name, Type string
	TTL        *int
	Records    []hetznerNamesValue
}

type hetznerNamesValue struct {
	Value string `json:"value"`
}

func hetznerNamesPath(zone string) string { return "/zones/" + url.PathEscape(strings.ToLower(zone)) }

// hetznerNamesIn is a full name as Hetzner writes it: in small letters and without the domain.
func hetznerNamesIn(zone, name string) string {
	return under(strings.ToLower(zone), strings.ToLower(name), "@")
}

// sets returns what stands under a name. There are fewer kinds of records than fit on one page.
func (h hetznerNamesBook) sets(ctx context.Context, zone, name string) ([]hetznerNamesSet, error) {
	var a struct{ RRSets []hetznerNamesSet }
	err := h.do(ctx, "GET", hetznerNamesPath(zone)+"/rrsets", url.Values{"name": {hetznerNamesIn(zone, name)}, "per_page": {"50"}}, nil, &a)
	return a.RRSets, err
}

func (h hetznerNamesBook) records(ctx context.Context, zone, name string) (out []record, err error) {
	sets, err := h.sets(ctx, zone, name)
	for _, s := range sets {
		if !slices.Contains([]string{"A", "AAAA", "CNAME", "TXT"}, s.Type) {
			continue
		}
		for _, v := range s.Records {
			r := record{Type: s.Type, Name: full(zone, s.Name), Value: hetznerNamesRead(zone, s.Type, v.Value)}
			if s.TTL != nil {
				r.TTL = *s.TTL
			}
			out = append(out, r)
		}
	}
	return out, err
}

func (h hetznerNamesBook) add(ctx context.Context, zone string, r record) error {
	return h.change(ctx, zone, r, "add_records", func(s *hetznerNamesSet, there string) map[string]any {
		if there != "" {
			return nil
		}
		in := map[string]any{"records": []hetznerNamesValue{{hetznerNamesWrite(r)}}}
		switch { // where others stand already, their TTL has to be ours
		case s == nil && r.TTL > 0: // 0 is how records tells that a name used the TTL of the domain
			in["ttl"] = max(r.TTL, hetznerNamesTTL)
		case s != nil && s.TTL != nil:
			in["ttl"] = *s.TTL
		}
		return in
	})
}

func (h hetznerNamesBook) drop(ctx context.Context, zone string, r record) error {
	return h.change(ctx, zone, r, "remove_records", func(_ *hetznerNamesSet, there string) map[string]any {
		if there == "" {
			return nil
		}
		return map[string]any{"records": []hetznerNamesValue{{there}}}
	})
}

// change reads what stands under the name, lets body say what to ask for, nil = nothing, and waits until it is done.
// Hetzner adds and removes single values by itself, so nobody else's are ever sent back. body gets the set, nil when
// there is none, and our record as Hetzner writes it, "" when it is not there.
func (h hetznerNamesBook) change(ctx context.Context, zone string, r record, what string, body func(s *hetznerNamesSet, there string) map[string]any) error {
	ctx, cancel := context.WithTimeout(ctx, hetznerNamesWait)
	defer cancel()
	// Hetzner's own library sends a star as it is.
	path := hetznerNamesPath(zone) + "/rrsets/" + strings.ReplaceAll(url.PathEscape(hetznerNamesIn(zone, r.Name)), "%2A", "*") + "/" + r.Type + "/actions/" + what
	look := func() (map[string]any, error) {
		sets, err := h.sets(ctx, zone, r.Name)
		if err != nil {
			return nil, err
		}
		if i := slices.IndexFunc(sets, func(s hetznerNamesSet) bool { return s.Type == r.Type }); i >= 0 {
			return body(&sets[i], sets[i].find(zone, r)), nil
		}
		return body(nil, ""), nil
	}
	second := false
	err := until(ctx, func() (bool, error) {
		in, err := look()
		if err == nil && in == nil { // perhaps only because a change of ours, whose answer got lost, is still under way
			if err = h.calm(ctx, zone); err == nil {
				in, err = look()
			}
		}
		if err != nil || in == nil {
			return true, err
		}
		var a struct{ Action hetznerNamesAction }
		err = h.do(ctx, "POST", path, nil, in, &a)
		switch refused(err).Code {
		case "locked", "conflict":
			return false, nil
		case "invalid_input", "uniqueness_error", "not_found": // perhaps somebody else changed the name since we read it
			if !second {
				second = true
				return false, nil
			}
		}
		if err != nil {
			return true, err
		}
		return true, h.wait(ctx, a.Action)
	})
	if err != nil && err == ctx.Err() {
		return errAway(h.name).With(err)
	}
	return err
}

// calm waits until nothing is under way in a domain. Before that, what we read may be old.
func (h hetznerNamesBook) calm(ctx context.Context, zone string) error {
	return until(ctx, func() (bool, error) {
		var a struct{ Actions []hetznerNamesAction }
		err := h.do(ctx, "GET", hetznerNamesPath(zone)+"/actions", url.Values{"status": {"running"}}, nil, &a)
		return len(a.Actions) == 0, err
	})
}

// find returns a record as it stands in the set, "" when it is not there.
func (s *hetznerNamesSet) find(zone string, r record) string {
	r.Value = hetznerNamesRead(zone, r.Type, hetznerNamesWrite(r))
	for _, v := range s.Records {
		if r.same(record{Type: r.Type, Name: r.Name, Value: hetznerNamesRead(zone, r.Type, v.Value)}) {
			return v.Value
		}
	}
	return ""
}

type hetznerNamesAction struct {
	ID     int64
	Status string
	Error  struct{ Message string }
}

func (h hetznerNamesBook) wait(ctx context.Context, a hetznerNamesAction) error {
	ask := false
	return until(ctx, func() (bool, error) {
		if ask {
			var next struct{ Action hetznerNamesAction }
			if err := h.do(ctx, "GET", "/zones/actions/"+strconv.FormatInt(a.ID, 10), nil, nil, &next); err != nil {
				return true, err
			}
			a = next.Action
		}
		ask = true
		if a.Status == "error" {
			return true, errRefused(h.name, a.Error.Message)
		}
		return a.Status == "success", nil
	})
}

// hetznerNamesWrite writes a value as a zone file does: a text in quotation marks, in pieces of at most 255 bytes
// with their backslashes, and a name with a point at the end, because without one Hetzner puts the domain behind it.
func hetznerNamesWrite(r record) string {
	switch r.Type {
	case "CNAME":
		return strings.TrimSuffix(r.Value, ".") + "."
	case "TXT":
		var done, piece string
		for _, c := range r.Value {
			next := string(c)
			if c == '"' || c == '\\' {
				next = `\` + next
			}
			if len(piece)+len(next) > 255 {
				done, piece = done+`"`+piece+`" `, ""
			}
			piece += next
		}
		return done + `"` + piece + `"`
	}
	return r.Value
}

func hetznerNamesRead(zone, kind, v string) string {
	switch kind {
	case "CNAME":
		if v == "@" {
			return zone
		}
		if name, whole := strings.CutSuffix(v, "."); whole {
			return name
		}
		return v + "." + zone
	case "TXT":
		return strings.ReplaceAll(unquoted(v), `\\`, `\`)
	}
	if a, err := netip.ParseAddr(v); err == nil {
		return a.String()
	}
	return v
}
