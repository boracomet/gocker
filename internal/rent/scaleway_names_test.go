package rent

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

const scwNamesSecret = "11111111-2222-4333-8444-555555555555"

var scalewayNamesTrial = namesTrial{
	kind:  &kind{ID: "scaleway", Name: "Scaleway", Fields: []Field{{ID: "secret", Secret: true}}, names: scalewayNames},
	good:  key{"secret": " " + scwNamesSecret + "\n"},
	wrong: key{"secret": "99999999-2222-4333-8444-555555555555"},
	serve: func(*testing.T) namesReplica { return scwNamesNew() },
}

func TestScalewayNames(t *testing.T) { scalewayNamesTrial.run(t) }

// scwNames answers like /domain/v2beta1 of Scaleway.
type scwNames struct {
	sync.Mutex
	zones   []map[string]any
	records map[string][]map[string]any
	made    int
	patches int
	short   bool                           // the second page of a list is lost
	between func()                         // somebody else, after the first page of a list
	before  func(change map[string]any)    // somebody else, a moment before a change
	refuse  func(http.ResponseWriter) bool // instead of a change
}

func scwNamesNew() *scwNames {
	s := &scwNames{records: map[string][]map[string]any{}}
	s.zone("example", "com", nil)
	s.zone("example", "org", nil)
	s.line("example.com", map[string]any{"name": "", "type": "MX", "data": "mail.example.com.", "priority": 10, "ttl": 3600})
	s.line("example.com", map[string]any{"name": "", "type": "TXT", "data": `"v=spf1 mx -all"`, "ttl": 3600, "comment": "mail"})
	s.line("example.com", map[string]any{"name": "www", "type": "A", "data": "203.0.113.9", "ttl": 7200})
	return s
}

func (s *scwNames) zone(name, end string, more map[string]any) {
	own := []any{"ns0.dom.scw.cloud", "ns1.dom.scw.cloud"}
	z := map[string]any{"domain": name + "." + end, "subdomain": "", "ns": own, "ns_default": own, "ns_master": []any{}, "status": "active", "message": nil, "project_id": "p"}
	maps.Copy(z, more)
	s.zones = append(s.zones, z)
	s.records[scwNamesZone(z)] = nil
}

func scwNamesZone(z map[string]any) string {
	return strings.TrimPrefix(fmt.Sprintf("%s.%s", z["subdomain"], z["domain"]), ".")
}

func (s *scwNames) line(zone string, l map[string]any) {
	s.made++
	l["id"] = fmt.Sprintf("00000000-0000-4000-8000-%012d", s.made)
	s.records[zone] = append(s.records[zone], l)
}

func (s *scwNames) lines(zone string) []string {
	s.Lock()
	defer s.Unlock()
	var out []string
	for _, l := range s.records[zone] {
		v := unquoted(strings.TrimSuffix(l["data"].(string), "."))
		if l["type"] == "MX" {
			v = fmt.Sprint(l["priority"], " ", v)
		}
		out = append(out, fmt.Sprintf("%s %s %s", full(zone, l["name"].(string)), l["type"], v))
	}
	return out
}

func (s *scwNames) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.Lock()
	defer s.Unlock()
	say := func(status int, v any) { w.WriteHeader(status); _ = json.NewEncoder(w).Encode(v) }
	no := func(status int, kind, said string) { say(status, map[string]any{"type": kind, "message": said}) }
	if r.Header.Get("X-Auth-Token") != scwNamesSecret {
		no(401, "denied_authentication", "authentication is denied")
		return
	}
	list := func(field string, all []map[string]any) {
		page, size := 1, 20
		if v := r.URL.Query().Get("page"); v != "" {
			page, _ = strconv.Atoi(v)
		}
		if v := r.URL.Query().Get("page_size"); v != "" {
			size, _ = strconv.Atoi(v)
		}
		if page < 1 || size < 1 || size > 100 {
			no(400, "invalid_arguments", "page")
			return
		}
		part := all[min(len(all), (page-1)*size):min(len(all), page*size)]
		if s.short && page > 1 {
			part = nil
		}
		say(200, map[string]any{"total_count": len(all), field: append([]map[string]any{}, part...)})
		if s.between != nil {
			s.between()
			s.between = nil
		}
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/domain/v2beta1/dns-zones")
	if ok && rest == "" && r.Method == "GET" {
		list("dns_zones", s.zones)
		return
	}
	zone, ok := strings.CutSuffix(strings.TrimPrefix(rest, "/"), "/records")
	_, known := s.records[zone]
	switch {
	case !ok || r.Method != "GET" && r.Method != "PATCH":
		no(404, "unknown_resource", "no such path")
	case r.Method == "GET" && !known:
		no(404, "not_found", "resource is not found")
	case r.Method == "GET":
		q := r.URL.Query()
		list("records", slices.DeleteFunc(slices.Clone(s.records[zone]), func(l map[string]any) bool {
			return q.Get("name") != "" && q.Get("name") != l["name"] || q.Get("type") != "" && q.Get("type") != l["type"]
		}))
	default:
		s.patches++
		if s.refuse != nil && s.refuse(w) {
			return
		}
		var in struct {
			Changes []map[string]map[string]any `json:"changes"`
			All     bool                        `json:"return_all_records"`
			Ban     bool                        `json:"disallow_new_zone_creation"`
		}
		d := json.NewDecoder(r.Body)
		d.DisallowUnknownFields()
		if err := d.Decode(&in); err != nil || len(in.Changes) == 0 {
			no(400, "invalid_arguments", "body")
			return
		}
		if !known || !in.Ban { // without the ban the real one makes a new zone
			no(404, "not_found", "resource is not found")
			return
		}
		for _, c := range in.Changes {
			if s.before != nil {
				s.before(map[string]any{"add": c["add"], "delete": c["delete"]})
			}
			if status, said := s.change(zone, c); status != 200 {
				no(status, "invalid_arguments", said)
				return
			}
		}
		say(200, map[string]any{"records": []any{}})
	}
}

func (s *scwNames) change(zone string, c map[string]map[string]any) (int, string) {
	if len(c) != 1 {
		return 400, "one of add, set, delete, clear"
	}
	if d := c["delete"]; d != nil {
		n := len(s.records[zone])
		f, _ := d["id_fields"].(map[string]any)
		s.records[zone] = slices.DeleteFunc(slices.Clone(s.records[zone]), func(l map[string]any) bool {
			if d["id"] != nil {
				return l["id"] == d["id"]
			}
			return f != nil && l["name"] == f["name"] && l["type"] == f["type"] && (f["data"] == nil || f["data"] == l["data"])
		})
		if n == len(s.records[zone]) {
			return 404, "record not found"
		}
		return 200, ""
	}
	if c["add"] == nil {
		return 400, "the trial wants only add and delete"
	}
	for _, x := range c["add"]["records"].([]any) {
		l := x.(map[string]any)
		name, data := l["name"].(string), l["data"].(string)
		if ttl, _ := l["ttl"].(float64); ttl <= 0 || strings.HasSuffix(name, zone) {
			return 400, "ttl or name"
		}
		switch l["type"] {
		case "CNAME":
			if !strings.HasSuffix(data, ".") {
				l["data"] = data + "." + zone + "."
			}
		case "TXT":
			if !strings.HasPrefix(data, `"`) {
				l["data"] = `"` + data + `"`
			}
		}
		for _, o := range s.records[zone] {
			if o["name"] == name && (o["type"] == "CNAME" || l["type"] == "CNAME") {
				return 400, "CNAME beside another record"
			}
		}
		s.line(zone, l)
	}
	return 200, ""
}

func scwNamesOpen(t *testing.T) (book, *scwNames) {
	b, r := scalewayNamesTrial.open(t, scalewayNamesTrial.good, nil)
	return b, r.(*scwNames)
}

func TestScalewayNamesZones(t *testing.T) {
	b, r := scwNamesOpen(t)
	for n := range 230 {
		r.zone(fmt.Sprintf("many%d", n), "net", nil)
	}
	r.zone("example", "com", map[string]any{"subdomain": "shop"})
	r.zone("locked", "com", map[string]any{"status": "locked"})
	r.zone("elsewhere", "com", map[string]any{"ns": []any{"ns1.other.net", "ns2.other.net"}})
	r.zone("müller", "de", nil)
	all, err := b.zones(t.Context())
	if err != nil || len(all) != 233 || !slices.Contains(all, "shop.example.com") || !slices.Contains(all, "many229.net") {
		t.Errorf("%d %v", len(all), err)
	}
	r.short = true
	var told *core.Error
	if all, err := b.zones(t.Context()); !errors.As(err, &told) || told.Code != "company_away" {
		t.Errorf("half a list passes for all: %d %v", len(all), err)
	}
}

func TestScalewayNamesLeavesTheRest(t *testing.T) {
	b, r := scwNamesOpen(t)
	ctx, zone := t.Context(), "example.com"
	r.zone("example", "com", map[string]any{"subdomain": "shop"})
	for n := range 130 {
		r.line(zone, map[string]any{"name": fmt.Sprintf("n%d", n), "type": "A", "data": "203.0.113.1", "ttl": 3600})
	}
	geo := map[string]any{"name": "geo", "type": "A", "data": "198.51.100.7", "ttl": 60, "geo_ip_config": map[string]any{"default": "198.51.100.7", "matches": []any{}}}
	r.line(zone, geo)
	r.line(zone, map[string]any{"name": "", "type": "TXT", "data": `"site=1"`, "ttl": 3600})
	start := r.lines(zone)

	// The last line of the domain itself stands on the second page.
	if got, err := b.records(ctx, zone, zone); err != nil || len(got) != 2 {
		t.Errorf("%+v %v", got, err)
	}
	deep := record{Type: "A", Name: "a.b.c.example.com", Value: "198.51.100.7", TTL: 5}
	text := record{Type: "TXT", Name: zone, Value: `say "hi" \o/ ` + strings.Repeat("ü", 200), TTL: 60}
	for _, x := range []record{deep, text} {
		for range 2 { // the second time it is there already
			if err := b.add(ctx, zone, x); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := b.records(ctx, zone, x.Name); err != nil || !slices.ContainsFunc(got, x.same) {
			t.Errorf("%+v %v", got, err)
		}
	}
	if n := len(r.lines(zone)); n != len(start)+2 || r.patches != 2 {
		t.Errorf("%d lines instead of %d, %d changes", n, len(start)+2, r.patches)
	}
	if l := r.records[zone][len(r.records[zone])-1]; l["ttl"] != float64(3600) {
		t.Errorf("the texts of one name have two different times: %v", l["ttl"])
	}
	for _, x := range []record{deep, text, {Type: "A", Name: "geo.example.com", Value: "198.51.100.7"}, {Type: "A", Name: "www.example.com", Value: "203.0.113.10"}} {
		if err := b.drop(ctx, zone, x); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.lines(zone); !slices.Equal(got, start) {
		t.Errorf("there stands %v", got)
	}
	if got := r.lines("shop.example.com"); len(got) != 0 {
		t.Errorf("the domain inside changed: %v", got)
	}
}

func TestScalewayNamesTwoWriters(t *testing.T) {
	b, r := scwNamesOpen(t)
	ctx, zone := t.Context(), "example.com"
	mine := record{Type: "TXT", Name: "_acme-challenge.example.com", Value: "mine", TTL: 60}
	r.before = func(map[string]any) {
		r.line(zone, map[string]any{"name": "_acme-challenge", "type": "TXT", "data": `"theirs"`, "ttl": 60})
		r.before = nil
	}
	if err := b.add(ctx, zone, mine); err != nil {
		t.Fatal(err)
	}
	r.before = func(map[string]any) { // it goes a moment before we delete it
		r.records[zone] = slices.DeleteFunc(r.records[zone], func(l map[string]any) bool { return l["data"] == `"mine"` })
	}
	if err := b.drop(ctx, zone, mine); err != nil {
		t.Fatal(err)
	}
	if got := r.lines(zone); len(got) != 4 || !slices.Contains(got, "_acme-challenge.example.com TXT theirs") {
		t.Errorf("%v", got)
	}
}

func TestScalewayNamesRefusals(t *testing.T) {
	b, r := scwNamesOpen(t)
	code := func(err error) string {
		var told *core.Error
		if errors.As(err, &told) {
			return told.Code
		}
		return fmt.Sprint(err)
	}
	a := record{Type: "A", Name: "shop.example.com", Value: "198.51.100.7", TTL: 60}
	letters, target := a, record{Type: "CNAME", Name: a.Name, Value: "xn--mnchen-3ya.de", TTL: 60}
	letters.Name = "_acme-challenge.xn--mnchen-3ya.example.com"
	for _, x := range []record{letters, target} {
		if got := code(b.add(t.Context(), "example.com", x)); got != "name_letters" {
			t.Errorf("%s: %s", x.Name, got)
		}
	}
	a.Name = "a.example.net"
	if got := code(b.add(t.Context(), "example.net", a)); got != "company_refused" {
		t.Errorf("no such zone: %s", got)
	}
	r.refuse = func(w http.ResponseWriter) bool {
		w.WriteHeader(403)
		_, _ = w.Write([]byte(`{"type":"permissions_denied","message":"insufficient permissions"}`))
		return true
	}
	a.Name = "shop.example.com"
	if got := code(b.add(t.Context(), "example.com", a)); got != "key_rights" {
		t.Errorf("a key that may only read: %s", got)
	}
	r.refuse = nil
	alias := record{Type: "CNAME", Name: "www.example.com", Value: "shop.example.com", TTL: 60}
	if got := code(b.add(t.Context(), "example.com", alias)); got != "company_refused" {
		t.Errorf("an alias beside an address: %s", got)
	}
	if got := r.lines("example.com"); len(got) != 3 || len(r.records) != 2 {
		t.Errorf("%v", got)
	}
}

// Something else already decides where these names lead, and an address of ours beside it would share the visitors.
func TestScalewayNamesBesideOthers(t *testing.T) {
	b, r := scwNamesOpen(t)
	zone := "example.com"
	r.line(zone, map[string]any{"name": "", "type": "ALIAS", "data": "shop.example.net.", "ttl": 3600})
	r.line(zone, map[string]any{"name": "geo", "type": "A", "data": "203.0.113.5", "ttl": 60, "geo_ip_config": map[string]any{"default": "203.0.113.5"}})
	start := r.lines(zone)
	for _, x := range []record{{Type: "A", Name: zone, Value: "198.51.100.7"}, {Type: "A", Name: "geo.example.com", Value: "198.51.100.7"}, {Type: "AAAA", Name: "geo.example.com", Value: "2001:db8::7"}} {
		var told *core.Error
		if err := b.add(t.Context(), zone, x); !errors.As(err, &told) || told.Code != "name_forwarded" {
			t.Errorf("%s %s: %v", x.Name, x.Type, err)
		}
	}
	if got := r.lines(zone); !slices.Equal(got, start) {
		t.Errorf("there stands %v", got)
	}
	if err := b.add(t.Context(), zone, record{Type: "TXT", Name: zone, Value: "x"}); err != nil {
		t.Errorf("a text is in nobody's way: %v", err)
	}
}

// Names are always short there: "example.com" in example.com is example.com.example.com, a slip people make by hand.
func TestScalewayNamesShortNames(t *testing.T) {
	b, r := scwNamesOpen(t)
	ctx, zone := t.Context(), "example.com"
	r.line(zone, map[string]any{"name": zone, "type": "A", "data": "198.51.100.7", "ttl": 3600})
	x := record{Type: "A", Name: zone, Value: "198.51.100.7", TTL: 60}
	if err := b.drop(ctx, zone, x); err != nil || len(r.lines(zone)) != 4 {
		t.Errorf("somebody else's record is gone: %v %v", r.lines(zone), err)
	}
	if err := b.add(ctx, zone, x); err != nil || len(r.lines(zone)) != 5 {
		t.Errorf("the domain itself leads nowhere: %v %v", r.lines(zone), err)
	}
}

func TestScalewayNamesStaysNotForEver(t *testing.T) {
	b, r := scwNamesOpen(t)
	ctx, zone := t.Context(), "example.com"
	mine := record{Type: "AAAA", Name: "shop.example.com", Value: "2001:db8::7", TTL: 60}
	r.line(zone, map[string]any{"name": "shop", "type": "AAAA", "data": "2001:0DB8:0:0:0:0:0:7", "ttl": 60})
	r.before = func(map[string]any) { // somebody writes the same line anew, and it has another ID
		l := r.records[zone][len(r.records[zone])-1]
		r.records[zone] = r.records[zone][:len(r.records[zone])-1]
		r.line(zone, maps.Clone(l))
		r.before = nil
	}
	if err := b.drop(ctx, zone, mine); err != nil || len(r.lines(zone)) != 3 {
		t.Errorf("ours is still there: %v %v", r.lines(zone), err)
	}

	// While we read, a line on the first page goes, and ours moves from the second page to the first.
	for n := range 97 {
		r.line(zone, map[string]any{"name": fmt.Sprintf("n%d", n), "type": "A", "data": "203.0.113.1", "ttl": 3600})
	}
	apex := record{Type: "A", Name: zone, Value: "198.51.100.7", TTL: 60}
	if err := b.add(ctx, zone, apex); err != nil {
		t.Fatal(err)
	}
	r.between = func() { r.records[zone] = r.records[zone][1:] }
	if err := b.drop(ctx, zone, apex); err == nil && slices.Contains(r.lines(zone), "example.com A 198.51.100.7") {
		t.Error("ours is still there, and nobody hears of it")
	}
}
