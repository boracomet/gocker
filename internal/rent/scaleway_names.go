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

// scalewayBook changes single lines: every change names the one record it adds or deletes, so that two who write at
// the same moment do not undo each other.
type scalewayBook struct{ wire }

func scalewayNames(k key, base string, c *http.Client) (book, error) {
	token := strings.TrimSpace(k["secret"])
	return &scalewayBook{wire{name: "Scaleway", base: base, http: c, words: scalewayNamesWords, means: scalewayNamesMeans,
		sign: func(r *http.Request, _ []byte) error { r.Header.Set("X-Auth-Token", token); return nil }}}, nil
}

func scalewayNamesWords(_ int, body []byte) (code, said string) {
	var no struct{ Type, Message string }
	_ = json.Unmarshal(body, &no)
	return no.Type, no.Message
}

func scalewayNamesMeans(_ int, code, _ string) *core.Error {
	if code == "denied_authentication" {
		return errKey("Scaleway")
	}
	return nil
}

type scalewayBookZone struct {
	Domain    string   `json:"domain"`
	Subdomain string   `json:"subdomain"`
	NS        []string `json:"ns"`
	NSDefault []string `json:"ns_default"`
	Status    string   `json:"status"`
}

type scalewayBookLine struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name"` // always as it stands inside the zone, "" for the zone itself
	Type string `json:"type"`
	Data string `json:"data"`
	TTL  int    `json:"ttl"`

	// These answer differently from visitor to visitor. No line of ours does.
	Geo    *struct{} `json:"geo_ip_config,omitempty"`
	Health *struct{} `json:"http_service_config,omitempty"`
	Weight *struct{} `json:"weighted_config,omitempty"`
	View   *struct{} `json:"view_config,omitempty"`
}

func (l scalewayBookLine) plain() bool {
	return l.Geo == nil && l.Health == nil && l.Weight == nil && l.View == nil
}

func (l scalewayBookLine) record(name string) record {
	v := l.Data
	switch l.Type {
	case "TXT":
		v = strings.ReplaceAll(unquoted(v), `\\`, `\`)
	case "CNAME":
		v = strings.ToLower(strings.TrimSuffix(v, "."))
	case "AAAA":
		if ip, err := netip.ParseAddr(v); err == nil {
			v = ip.String()
		}
	}
	return record{Type: l.Type, Name: name, Value: v, TTL: l.TTL, id: l.ID}
}

func (s *scalewayBook) try(ctx context.Context) error {
	return s.do(ctx, "GET", "/domain/v2beta1/dns-zones", url.Values{"page_size": {"1"}}, nil, nil)
}

// zones leaves out what cannot be changed: Scaleway edits records only where its own name servers answer. It writes
// names with letters such as ü as they are read, and Gocker knows such names only in their other spelling.
func (s *scalewayBook) zones(ctx context.Context) ([]string, error) {
	var out []string
	err := s.pages(ctx, "/domain/v2beta1/dns-zones", url.Values{}, func(raw json.RawMessage) error {
		var z scalewayBookZone
		if err := json.Unmarshal(raw, &z); err != nil {
			return err
		}
		name := full(strings.ToLower(strings.TrimSuffix(z.Domain, ".")), z.Subdomain)
		ascii := !strings.ContainsFunc(name, func(r rune) bool { return r > 127 })
		if name != "" && ascii && z.Status != "locked" && scalewayBookOurs(z.NS, z.NSDefault) {
			out = append(out, name)
		}
		return nil
	})
	slices.Sort(out)
	return slices.Compact(out), err
}

// scalewayBookOurs tells whether one of Scaleway's name servers answers for a zone. When it does not say, we believe so.
func scalewayBookOurs(ns, own []string) bool {
	return len(ns) == 0 || len(own) == 0 || slices.ContainsFunc(ns, func(a string) bool {
		return slices.ContainsFunc(own, func(b string) bool {
			return strings.EqualFold(strings.TrimSuffix(a, "."), strings.TrimSuffix(b, "."))
		})
	})
}

func (s *scalewayBook) records(ctx context.Context, zone, name string) ([]record, error) {
	lines, err := s.lines(ctx, zone, name)
	var out []record
	for _, l := range lines {
		if slices.Contains([]string{"A", "AAAA", "CNAME", "TXT"}, l.Type) {
			out = append(out, l.record(name))
		}
	}
	return out, err
}

func (s *scalewayBook) add(ctx context.Context, zone string, r record) error {
	l := scalewayBookLine{Name: under(zone, r.Name, ""), Type: r.Type, Data: r.Value, TTL: max(r.TTL, 60)}
	switch r.Type {
	case "TXT":
		l.Data = scalewayBookText(r.Value)
	case "CNAME":
		l.Data = strings.TrimSuffix(r.Value, ".") + "." // without the point Scaleway puts the zone behind it
	}
	if strings.Contains("."+l.Name, ".xn--") || r.Type == "CNAME" && strings.Contains("."+l.Data, ".xn--") {
		return core.Conflict("name_letters", core.T("Scaleway spells names with letters such as ü differently, so Gocker cannot add this one. Please add the record there by hand.", "Scaleway ü gibi harfler içeren adları farklı yazdığı için Gocker bu adı ekleyemiyor. Lütfen kaydı orada elle ekleyin."))
	}
	lines, err := s.lines(ctx, zone, r.Name)
	if err != nil {
		return err
	}
	for _, o := range lines {
		switch {
		case r.Type != "TXT" && (o.Type == "ALIAS" || !o.plain()): // ours beside it would take a part of the visitors
			return core.Conflict("name_forwarded", core.Tf(
				"At Scaleway %s already leads somewhere else through a special record (%s). Delete it there first, under “DNS zones”.",
				"Scaleway'de %s zaten özel bir kayıtla (%s) başka bir yere yönleniyor. Önce oradaki “DNS zones” bölümünde bu kaydı silin.", r.Name, o.Type))
		case o.Type != r.Type:
		case o.record(r.Name).same(r):
			return nil
		default:
			l.TTL = o.TTL // all values of one name and kind share it, and the others keep theirs
		}
	}
	return s.change(ctx, zone, map[string]any{"add": map[string]any{"records": []scalewayBookLine{l}}})
}

// drop looks again when the line it wanted to delete is not there any more: a line that somebody writes anew at the
// same moment may have another ID.
func (s *scalewayBook) drop(ctx context.Context, zone string, r record) error {
	var gone error
	for range 3 {
		lines, err := s.lines(ctx, zone, r.Name)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(lines, func(l scalewayBookLine) bool { return l.ID != "" && l.plain() && l.record(r.Name).same(r) })
		if i < 0 {
			return nil
		}
		gone = s.change(ctx, zone, map[string]any{"delete": map[string]any{"id": lines[i].ID}})
		if refused(gone).Status != http.StatusNotFound {
			return gone
		}
	}
	return gone
}

// change sends one change. Without the ban, Scaleway makes a new zone when there is none of this name.
func (s *scalewayBook) change(ctx context.Context, zone string, what map[string]any) error {
	return s.do(ctx, "PATCH", scalewayBookPath(zone), nil, map[string]any{
		"changes": []any{what}, "return_all_records": false, "disallow_new_zone_creation": true,
	}, nil)
}

// lines returns everything under exactly this name.
func (s *scalewayBook) lines(ctx context.Context, zone, name string) (out []scalewayBookLine, err error) {
	q, short := url.Values{}, under(zone, name, "")
	if short != "" { // an empty filter is none, so for the zone itself we read it all
		q.Set("name", short)
	}
	err = s.pages(ctx, scalewayBookPath(zone), q, func(raw json.RawMessage) error {
		var l scalewayBookLine
		err := json.Unmarshal(raw, &l)
		if err == nil && strings.EqualFold(strings.TrimPrefix(l.Name, "@"), short) {
			out = append(out, l)
		}
		return err
	})
	return out, err
}

func scalewayBookPath(zone string) string {
	return "/domain/v2beta1/dns-zones/" + url.PathEscape(zone) + "/records"
}

// pages reads a list to its end. A list that ends too early or changes meanwhile is an error: what we missed would look
// deleted.
func (s *scalewayBook) pages(ctx context.Context, path string, q url.Values, each func(json.RawMessage) error) error {
	q.Set("page_size", "100")
	for page, got, total := 1, 0, -1; ; page++ {
		q.Set("page", strconv.Itoa(page))
		var in struct {
			Total   *int              `json:"total_count"`
			Zones   []json.RawMessage `json:"dns_zones"`
			Records []json.RawMessage `json:"records"`
		}
		if err := s.do(ctx, "GET", path, q, nil, &in); err != nil {
			return err
		}
		part := append(in.Zones, in.Records...)
		for _, raw := range part {
			if err := each(raw); err != nil {
				return errAway(s.name).With(err)
			}
		}
		got += len(part)
		switch {
		case in.Total == nil || len(part) == 0 && got < *in.Total || total >= 0 && total != *in.Total:
			return errAway(s.name).With(errors.New("the list is not complete"))
		case got >= *in.Total:
			return nil
		}
		total = *in.Total
	}
}

// scalewayBookText writes a text as it stands in a zone file: in quotation marks, in pieces of at most 255 bytes.
func scalewayBookText(v string) string {
	out, size := `"`, 0
	for _, r := range v {
		c := string(r)
		if size += len(c); size > 255 {
			out, size = out+`" "`, len(c)
		}
		if c == `"` || c == `\` {
			c = `\` + c
		}
		out += c
	}
	return out + `"`
}
