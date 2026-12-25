package rent

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// godaddyReplica answers as https://developer.godaddy.com/openapi/domains-v3.json and the guides beside it describe.
// Its pages are smaller than what was asked for, so that every list has several.
type godaddyReplica struct {
	mu      sync.Mutex
	rights  []string
	n       int
	domains []map[string]any
	in      map[string][]map[string]any
	fail    func(w http.ResponseWriter, r *http.Request) bool // true = it answered
	lost    bool                                              // the next record is made, but the answer is an error
	gone    func()                                            // runs once, right before something is deleted
	asked   []string
}

func newGodaddy() *godaddyReplica {
	g := &godaddyReplica{rights: []string{"domains.domain:read", "domains.dns:update"}, in: map[string][]map[string]any{}}
	g.domain("example.com", "ACTIVE", "ns01.domaincontrol.com")
	g.domain("elsewhere.example", "ACTIVE", "ada.ns.cloudflare.com")
	g.domain("sold.example", "TRANSFERRED_OUT", "ns01.domaincontrol.com")
	g.domain("over.example", "CANCELLED_REDEEMABLE", "ns01.domaincontrol.com")
	g.domain("example.org", "ACTIVE", "NS02.domaincontrol.com")
	g.domain("shop.example.com", "ACTIVE", "ns01.domaincontrol.com")
	g.domain("stayed.example", "CANCELLED_TRANSFER", "ns01.domaincontrol.com")
	g.domain("untold.example", "ACTIVE", "ns01.domaincontrol.com")
	delete(g.domains[len(g.domains)-1], "nameServers") // the description does not promise them
	g.put("example.com", map[string]any{"name": "@", "type": "MX", "data": "mail.example.com.", "priority": 10, "ttl": 3600})
	g.put("example.com", map[string]any{"name": "@", "type": "TXT", "data": "v=spf1 mx -all", "ttl": 3600})
	g.put("example.com", map[string]any{"name": "www", "type": "A", "data": "203.0.113.9", "ttl": 3600})
	return g
}

func (g *godaddyReplica) domain(name, status, server string) {
	g.domains = append(g.domains, map[string]any{"domain": name, "status": status, "expiresAt": "2027-06-12T10:02:10Z", "createdAt": "2026-06-12T10:02:10Z", "autoRenew": true, "privacy": false, "nameServers": []string{server}})
	if strings.HasSuffix(strings.ToLower(server), ".domaincontrol.com") {
		g.in[name] = []map[string]any{}
	}
}

func (g *godaddyReplica) put(zone string, r map[string]any) map[string]any {
	g.n++
	r["recordId"] = fmt.Sprintf("Aad7oqdXCms9mlJvm_m6UFYqmwjyP%d", g.n)
	g.in[zone] = append(g.in[zone], r)
	return r
}

func (g *godaddyReplica) lines(zone string) (out []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, r := range g.in[zone] {
		name, data := zone, strings.TrimSuffix(r["data"].(string), ".")
		if s := r["name"].(string); s != "@" {
			name = s + "." + zone
		}
		if p, ok := r["priority"]; ok {
			data = fmt.Sprint(p, " ", data)
		}
		out = append(out, fmt.Sprintf("%s %s %s", name, r["type"], data))
	}
	return out
}

func (g *godaddyReplica) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, r.Method+" "+r.URL.Path)
	say := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	no := func(status int, name, said string) {
		say(status, map[string]any{"name": name, "correlationId": "c-1", "message": said, "details": []map[string]any{{"issue": name, "description": "Look at " + name + "."}}})
	}
	if r.Header.Get("Authorization") != "Bearer good-token" {
		w.WriteHeader(401) // without a body, as the real one answers
		return
	}
	if g.fail != nil && g.fail(w, r) {
		return
	}
	right := "domains.dns:update"
	if r.Method == "GET" {
		right = "domains.domain:read"
	}
	if !slices.Contains(g.rights, right) {
		no(403, "FORBIDDEN", "The token lacks a scope.")
		return
	}
	q := r.URL.Query()
	size := func(most int) bool {
		if n, err := strconv.Atoi(q.Get("pageSize")); q.Has("pageSize") && (err != nil || n < 1 || n > most) {
			no(400, "INVALID_PAGE_SIZE", "pageSize is out of range.")
			return false
		}
		return true
	}
	// link is where the next page lies, with everything that was asked for.
	link := func(k, v string) []map[string]any {
		c := url.Values{}
		for k, v := range q {
			c[k] = v
		}
		c.Set(k, v)
		return []map[string]any{{"rel": "self", "href": r.URL.Path}, {"rel": "next", "href": r.URL.Path + "?" + c.Encode()}}
	}
	path, ok := strings.CutPrefix(r.URL.Path, "/v3/domains/")
	parts := strings.Split(path, "/")
	switch {
	case ok && path == "domain-names" && r.Method == "GET":
		if q.Has("page") {
			no(400, "INVALID_PARAMETER", "page is not supported.")
			return
		}
		if !size(200) {
			return
		}
		from, _ := strconv.Atoi(strings.TrimPrefix(q.Get("pageToken"), "after+/="))
		to, links := min(from+2, len(g.domains)), []map[string]any{{"rel": "self", "href": r.URL.Path}}
		if to < len(g.domains) {
			links = link("pageToken", fmt.Sprint("after+/=", to))
		}
		say(200, map[string]any{"items": g.domains[from:to], "links": links})
		return
	case !ok || len(parts) < 3 || parts[0] != "zones" || parts[2] != "dns-records" || g.in[parts[1]] == nil:
		no(404, "NOT_FOUND", "The requested resource was not found.")
		return
	}
	zone := parts[1]
	switch {
	case r.Method == "GET" && len(parts) == 3:
		if !size(100) {
			return
		}
		all := []map[string]any{}
		for _, x := range g.in[zone] {
			if (!q.Has("name") || q.Get("name") == x["name"]) && (!q.Has("type") || q.Get("type") == x["type"]) {
				all = append(all, x)
			}
		}
		n, _ := strconv.Atoi(q.Get("page"))
		from := min((max(n, 1)-1)*2, len(all))
		to, links := min(from+2, len(all)), []map[string]any{{"rel": "self", "href": r.URL.Path}}
		if to < len(all) {
			links = link("page", strconv.Itoa(max(n, 1)+1))
		}
		say(200, map[string]any{"items": all[from:to], "links": links})
	case r.Method == "POST" && len(parts) == 3:
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		name, _ := in["name"].(string)
		kind, _ := in["type"].(string)
		data, _ := in["data"].(string)
		ttl, _ := in["ttl"].(float64)
		switch {
		case name == "" || data == "" || len(data) > 512 || !slices.Contains([]string{"A", "AAAA", "CNAME", "MX", "TXT", "SRV", "CAA"}, kind):
			no(400, "INVALID_BODY", "Request body did not match the expected schema.")
		case ttl < 600 || ttl > 86400:
			no(400, "INVALID_BODY", "ttl must be between 600 and 86400.")
		case strings.EqualFold(name, zone) || strings.HasSuffix(strings.ToLower(name), "."+zone):
			no(400, "INVALID_BODY", "name is relative to the zone.")
		case kind == "CNAME" && !strings.HasSuffix(data, "."):
			no(400, "INVALID_BODY", "data must end with a point.")
		case kind == "CNAME" && name == "@":
			no(422, "INVALID_RECORD", "A CNAME is not permitted at the zone apex.")
		case slices.ContainsFunc(g.in[zone], func(x map[string]any) bool { return x["name"] == name && x["type"] == kind && x["data"] == data }):
			no(409, "DUPLICATE_RECORD", "The record exists already.")
		default:
			x := g.put(zone, in)
			if g.lost {
				g.lost = false
				no(503, "UNAVAILABLE", "Service temporarily unavailable.")
				return
			}
			w.Header().Set("Location", r.URL.Path+"/"+x["recordId"].(string))
			say(201, x)
		}
	case r.Method == "DELETE" && len(parts) == 4:
		if g.gone != nil {
			g.gone()
			g.gone = nil
		}
		i := slices.IndexFunc(g.in[zone], func(x map[string]any) bool { return x["recordId"] == parts[3] })
		if i < 0 {
			no(404, "NOT_FOUND", "The requested resource was not found.")
			return
		}
		if k := g.in[zone][i]["type"]; k == "NS" || k == "SOA" {
			no(409, "dns_record_not_mutable", "The record is read-only.")
			return
		}
		g.in[zone] = slices.Delete(g.in[zone], i, i+1)
		w.WriteHeader(204)
	default:
		no(404, "NOT_FOUND", "The requested resource was not found.")
	}
}

var godaddyTrial = namesTrial{
	kind: godaddyKind, good: key{"token": " good-token\n"}, wrong: key{"token": "wrong-token"},
	serve: func(*testing.T) namesReplica { return newGodaddy() },
}

func openGodaddy(t *testing.T) (book, *godaddyReplica) {
	b, r := godaddyTrial.open(t, godaddyTrial.good, nil)
	return b, r.(*godaddyReplica)
}

func TestGodaddyNames(t *testing.T) { godaddyTrial.run(t) }

func TestGodaddyZones(t *testing.T) {
	b, _ := openGodaddy(t)
	got, err := b.zones(t.Context())
	if want := []string{"example.com", "example.org", "shop.example.com", "stayed.example", "untold.example"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("%v %v, want %v: only what GoDaddy keeps, from every page", got, err, want)
	}
}

func TestGodaddyTry(t *testing.T) {
	limit := func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(429); return true }
	closed := func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(403)
		_, _ = w.Write([]byte(`{"code":"ACCOUNT_NOT_ELIGIBLE","message":"no"}`))
		return true
	}
	for name, x := range map[string]struct {
		change func(*godaddyReplica)
		code   string
	}{
		"may only read": {func(g *godaddyReplica) { g.rights = g.rights[:1] }, "key_rights"},
		"may not read":  {func(g *godaddyReplica) { g.rights = g.rights[1:] }, "key_rights"},
		"not open":      {func(g *godaddyReplica) { g.fail = closed }, "account_not_open"},
		"too often":     {func(g *godaddyReplica) { g.fail = limit }, "company_away"},
		"no domain":     {func(g *godaddyReplica) { g.domains = nil }, ""},
		"good":          {func(*godaddyReplica) {}, ""},
	} {
		b, g := openGodaddy(t)
		x.change(g)
		had := g.lines("example.com")
		err, code := b.try(t.Context()), ""
		var told *core.Error
		if errors.As(err, &told) {
			code = told.Code
		}
		if code != x.code || (err == nil) != (x.code == "") {
			t.Errorf("%s: %v, want %q", name, err, x.code)
		}
		if got := g.lines("example.com"); !slices.Equal(got, had) {
			t.Errorf("%s: try changed something: %v", name, got)
		}
	}
}

func TestGodaddyAdd(t *testing.T) {
	b, g := openGodaddy(t)
	ctx := t.Context()
	r := record{Type: "A", Name: "a.b.example.com", Value: "198.51.100.7", TTL: 60}
	g.lost = true
	if err := b.add(ctx, "example.com", r); err == nil {
		t.Error("the answer got lost, and nobody heard of it")
	}
	if err := b.add(ctx, "example.com", r); err != nil {
		t.Errorf("a second try: %v", err)
	}
	got, err := b.records(ctx, "example.com", "a.b.example.com")
	if err != nil || len(got) != 1 || got[0].TTL != 600 {
		t.Errorf("%+v %v, want one with the least time GoDaddy allows", got, err)
	}

	err = b.add(ctx, "example.com", record{Type: "CNAME", Name: "example.com", Value: "other.example.org", TTL: 600})
	var told *core.Error
	if !errors.As(err, &told) || told.Code != "company_refused" || !strings.Contains(told.Message.EN, "not permitted at the zone apex") {
		t.Errorf("want GoDaddy's own words, got %v", err)
	}
	err = b.add(ctx, "elsewhere.example", record{Type: "A", Name: "elsewhere.example", Value: "198.51.100.7", TTL: 600})
	if !errors.As(err, &told) || told.Code != "zone_away" {
		t.Errorf("a domain with other nameservers: %v", err)
	}
}

// One name with more records than fit on a page: all are read, and only the one that was meant goes.
func TestGodaddyDropsOneLine(t *testing.T) {
	b, g := openGodaddy(t)
	ctx := t.Context()
	for i := range 5 {
		g.put("example.com", map[string]any{"name": "_acme-challenge", "type": "TXT", "data": fmt.Sprint("text-", i), "ttl": 900})
	}
	g.put("shop.example.com", map[string]any{"name": "_acme-challenge", "type": "TXT", "data": "text-4", "ttl": 900})
	had := g.lines("example.com")
	r := record{Type: "TXT", Name: "_acme-challenge.example.com", Value: "text-4"}
	if all, err := b.records(ctx, "example.com", r.Name); err != nil || len(all) != 5 {
		t.Fatalf("%+v %v", all, err)
	}
	if err := b.drop(ctx, "example.com", r); err != nil {
		t.Fatal(err)
	}
	if got := g.lines("example.com"); !slices.Equal(got, had[:len(had)-1]) {
		t.Errorf("there stands %v", got)
	}
	if got := g.lines("shop.example.com"); len(got) != 1 {
		t.Errorf("the domain inside the domain lost something: %v", got)
	}
	for _, m := range g.asked {
		if strings.HasPrefix(m, "PUT") {
			t.Errorf("%s: nothing is ever written back", m)
		}
	}
}

// The guide says that a second POST after a lost answer may leave the same line twice. Both are ours.
func TestGodaddyDropsALineThatStandsTwice(t *testing.T) {
	b, g := openGodaddy(t)
	had := g.lines("example.com")
	for range 2 {
		g.put("example.com", map[string]any{"name": "app", "type": "A", "data": "198.51.100.7", "ttl": 600})
	}
	err := b.drop(t.Context(), "example.com", record{Type: "A", Name: "app.example.com", Value: "198.51.100.7"})
	if got := g.lines("example.com"); err != nil || !slices.Equal(got, had) {
		t.Errorf("%v, there stands %v", err, got)
	}
}

func TestGodaddyDropsNothingWithoutAnID(t *testing.T) {
	b, g := openGodaddy(t)
	delete(g.put("example.com", map[string]any{"name": "app", "type": "A", "data": "198.51.100.7", "ttl": 600}), "recordId")
	err := b.drop(t.Context(), "example.com", record{Type: "A", Name: "app.example.com", Value: "198.51.100.7"})
	if err == nil || slices.ContainsFunc(g.asked, func(m string) bool { return strings.HasPrefix(m, "DELETE") }) {
		t.Errorf("%v, asked %v", err, g.asked)
	}
}

// Whatever way a line is written there, it is found again, or it would stay for ever.
func TestGodaddyOtherSpellings(t *testing.T) {
	b, g := openGodaddy(t)
	ctx, had := t.Context(), g.lines("example.com")
	g.put("example.com", map[string]any{"name": "six", "type": "AAAA", "data": "2001:0DB8:0:0:0:0:0:7", "ttl": 600})
	g.put("example.com", map[string]any{"name": "home", "type": "CNAME", "data": "@", "ttl": 600})
	g.put("example.com", map[string]any{"name": "text", "type": "TXT", "data": `"one" "two"`, "ttl": 600})
	big := record{Type: "A", Name: "Big.Example.com", Value: "198.51.100.7", TTL: 600}
	if err := b.add(ctx, "example.com", big); err != nil {
		t.Fatal(err)
	}
	for _, r := range []record{
		{Type: "AAAA", Name: "six.example.com", Value: "2001:db8::7"},
		{Type: "CNAME", Name: "home.example.com", Value: "example.com"},
		{Type: "TXT", Name: "text.example.com", Value: "onetwo"},
		big,
	} {
		if got, err := b.records(ctx, "example.com", r.Name); err != nil || len(got) != 1 || !got[0].same(r) {
			t.Errorf("%+v %v, want %+v", got, err, r)
		}
		if err := b.drop(ctx, "example.com", r); err != nil {
			t.Error(err)
		}
	}
	if got := g.lines("example.com"); !slices.Equal(got, had) {
		t.Errorf("there stands %v", got)
	}
}

func TestGodaddyDropAfterSomebodyElse(t *testing.T) {
	b, g := openGodaddy(t)
	ctx := t.Context()
	x := g.put("example.com", map[string]any{"name": "app", "type": "A", "data": "198.51.100.7", "ttl": 600})
	got, err := b.records(ctx, "example.com", "app.example.com")
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	g.mu.Lock()
	x["data"] = "192.0.2.55" // its ID stays the same
	g.mu.Unlock()
	if err := b.drop(ctx, "example.com", got[0]); err != nil || !slices.Contains(g.lines("example.com"), "app.example.com A 192.0.2.55") {
		t.Errorf("a line that somebody changed is no longer ours: %v %v", err, g.lines("example.com"))
	}

	g.put("example.com", map[string]any{"name": "late", "type": "A", "data": "198.51.100.7", "ttl": 600})
	g.gone = func() { g.in["example.com"] = g.in["example.com"][:len(g.in["example.com"])-1] }
	if err := b.drop(ctx, "example.com", record{Type: "A", Name: "late.example.com", Value: "198.51.100.7"}); err != nil {
		t.Errorf("somebody was faster: %v", err)
	}
	if err := b.drop(ctx, "left.example", record{Type: "A", Name: "left.example", Value: "198.51.100.7"}); err != nil {
		t.Errorf("the domain left the account: %v", err)
	}
}
