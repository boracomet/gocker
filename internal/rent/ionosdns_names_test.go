package rent

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

const ionosdnsGood = "014a58734f704b3fa254d3fb843ce371.nnMiGBa0VK8EjbjImCvsQF9xPYKzlaHT"

type ionosdnsCopyLine struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Root     string `json:"rootName"`
	Type     string `json:"type"`
	Content  string `json:"content"`
	TTL      int    `json:"ttl"`
	Prio     int    `json:"prio"`
	Disabled bool   `json:"disabled"`
}

// ionosdnsCopy answers as assets/kms-swagger-specs/dns.yaml at developer.hosting.ionos.com describes it.
type ionosdnsCopy struct {
	mu    sync.Mutex
	next  int
	zones []map[string]string
	all   []ionosdnsCopyLine
	own   bool // values come back in another form than they were sent: the description leaves that open
	limit int
	spent bool     // the requests of this hour are used up
	raced bool     // somebody else deletes the line a moment before us
	asked []string // what was changed
}

func newIonosdnsCopy() *ionosdnsCopy {
	c := &ionosdnsCopy{limit: 10000}
	for _, z := range []string{"example.com NATIVE", "shop.example.com NATIVE", "copied.example SLAVE", "example.org NATIVE"} {
		name, kind, _ := strings.Cut(z, " ")
		c.zones = append(c.zones, map[string]string{"id": "zone-" + name, "name": name, "type": kind})
	}
	c.put("example.com", ionosdnsCopyLine{Name: "example.com", Type: "MX", Content: "mail.example.com", Prio: 10, TTL: 3600})
	c.put("example.com", ionosdnsCopyLine{Name: "example.com", Type: "TXT", Content: "v=spf1 mx -all", TTL: 3600})
	c.put("example.com", ionosdnsCopyLine{Name: "www.example.com", Type: "A", Content: "203.0.113.9", TTL: 86400})
	return c
}

func (c *ionosdnsCopy) put(zone string, l ionosdnsCopyLine) ionosdnsCopyLine {
	c.next++
	l.ID, l.Root = fmt.Sprintf("22af3414-%04d", c.next), zone
	c.all = append(c.all, l)
	return l
}

func (c *ionosdnsCopy) lines(zone string) (out []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, l := range c.all {
		if l.Root == zone {
			if l.Type == "MX" {
				l.Content = fmt.Sprint(l.Prio, " ", l.Content)
			}
			out = append(out, l.Name+" "+l.Type+" "+l.Content)
		}
	}
	return out
}

func (c *ionosdnsCopy) shown(l ionosdnsCopyLine) ionosdnsCopyLine {
	switch {
	case c.own && l.Type == "TXT":
		l.Content = `"` + l.Content + `"`
	case c.own && l.Type == "AAAA":
		l.Content = strings.ToUpper(netip.MustParseAddr(l.Content).StringExpanded())
	case c.own && l.Type == "CNAME":
		l.Content += "."
	}
	return l
}

func (c *ionosdnsCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	answer := func(status int, x any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(x)
	}
	no := func(status int, code, said string) {
		answer(status, []map[string]string{{"code": code, "message": said}})
	}
	if r.Header.Get("X-API-Key") != ionosdnsGood {
		answer(401, map[string]string{"message": "Missing or invalid API key."})
		return
	}
	if c.spent {
		answer(429, map[string]string{"message": "Rate limit exceeded."})
		return
	}
	if r.Method != "GET" {
		c.asked = append(c.asked, r.Method+" "+r.URL.Path)
	}
	if r.Method == "GET" && r.URL.Path == "/v1/zones" {
		answer(200, c.zones)
		return
	}
	id, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/zones/"), "/")
	at := slices.IndexFunc(c.zones, func(z map[string]string) bool { return z["id"] == id })
	if at < 0 || c.zones[at]["type"] == "SLAVE" {
		no(401, "UNAUTHORIZED", "The customer is not authorized to do this operation.")
		return
	}
	zone := c.zones[at]["name"]
	switch {
	case r.Method == "GET" && rest == "":
		found, name := []ionosdnsCopyLine{}, r.URL.Query().Get("recordName")
		for _, l := range c.all {
			if l.Root == zone && (name == "" || l.Name == name) {
				found = append(found, c.shown(l))
			}
		}
		answer(200, map[string]any{"id": id, "name": zone, "type": "NATIVE", "records": found})
	case r.Method == "POST" && rest == "records":
		var in []ionosdnsCopyLine
		if json.NewDecoder(r.Body).Decode(&in) != nil || len(in) == 0 {
			no(400, "INVALID_DATA", "The request body is invalid or not supported by the endpoint.")
			return
		}
		out := []ionosdnsCopyLine{}
		for _, l := range in {
			switch {
			case l.Name != zone && !strings.HasSuffix(l.Name, "."+zone):
				no(400, "INVALID_DOMAIN_NAME", "Domain is missing/invalid or its tld is not supported yet.")
				return
			case l.Type == "" || l.Content == "" || l.TTL < ionosdnsTTL:
				no(400, "INVALID_RECORD", "Record is invalid.")
				return
			case len(c.all) >= c.limit:
				no(422, "RECORDS_LIMIT_EXCEEDED", "Maximum limit of DNS records reached.")
				return
			}
			out = append(out, c.shown(c.put(zone, l)))
		}
		answer(201, out)
	case r.Method == "DELETE" && strings.HasPrefix(rest, "records/"):
		n := slices.IndexFunc(c.all, func(l ionosdnsCopyLine) bool { return l.Root == zone && "records/"+l.ID == rest })
		if n >= 0 {
			c.all = slices.Delete(c.all, n, n+1)
		}
		if n < 0 || c.raced {
			no(404, "RECORD_NOT_FOUND", "Record does not exist.")
			return
		}
		w.WriteHeader(200)
	default:
		w.WriteHeader(405)
	}
}

func ionosdnsKey(whole string) key {
	prefix, secret, _ := strings.Cut(whole, ".")
	return key{"prefix": prefix, "secret": secret}
}

func TestIonosdnsNames(t *testing.T) {
	for _, own := range []bool{false, true} {
		t.Run(fmt.Sprintf("own=%v", own), func(t *testing.T) {
			namesTrial{kind: ionosdnsKind, good: ionosdnsKey(ionosdnsGood), wrong: ionosdnsKey("014a58734f704b3fa254d3fb843ce371.wrong-secret"),
				serve: func(*testing.T) namesReplica { c := newIonosdnsCopy(); c.own = own; return c }}.run(t)
		})
	}
}

func ionosdnsOpen(t *testing.T, k key) (book, *ionosdnsCopy) {
	t.Helper()
	c := newIonosdnsCopy()
	s := httptest.NewServer(c)
	t.Cleanup(s.Close)
	b, err := ionosdnsNames(k, s.URL, client())
	if err != nil {
		t.Fatal(err)
	}
	return b, c
}

func TestIonosdnsWholeKeyInOneField(t *testing.T) {
	b, _ := ionosdnsOpen(t, key{"prefix": " 014a58734f704b3fa254d3fb843ce371 ", "secret": ionosdnsGood + "\n"})
	if err := b.try(t.Context()); err != nil {
		t.Error(err)
	}
}

func TestIonosdnsZones(t *testing.T) {
	b, c := ionosdnsOpen(t, ionosdnsKey(ionosdnsGood))
	all, err := b.zones(t.Context())
	if err != nil || !slices.Equal(all, []string{"example.com", "shop.example.com", "example.org"}) {
		t.Errorf("%v %v", all, err)
	}
	// Each of two domains inside of each other keeps its own lines.
	r := record{Type: "A", Name: "a.b.shop.example.com", Value: "198.51.100.7", TTL: 300}
	if err := b.add(t.Context(), "shop.example.com", r); err != nil {
		t.Fatal(err)
	}
	if got := c.lines("shop.example.com"); !slices.Equal(got, []string{"a.b.shop.example.com A 198.51.100.7"}) || len(c.lines("example.com")) != len(before) {
		t.Errorf("%v %v", got, c.lines("example.com"))
	}
	var told *core.Error
	for _, zone := range []string{"copied.example", "gone.example"} {
		if err := b.add(t.Context(), zone, record{Type: "A", Name: zone, Value: "198.51.100.7"}); !errors.As(err, &told) || told.Code != "zone_gone" {
			t.Errorf("%s: %v", zone, err)
		}
	}
}

func TestIonosdnsDropsOneLine(t *testing.T) {
	b, c := ionosdnsOpen(t, ionosdnsKey(ionosdnsGood))
	ctx, ours := t.Context(), record{Type: "A", Name: "www.example.com", Value: "198.51.100.7", TTL: 5}
	if err := b.add(ctx, "example.com", ours); err != nil {
		t.Fatal(err)
	}
	got, err := b.records(ctx, "example.com", ours.Name)
	if err != nil || len(got) != 2 || got[1].TTL != ionosdnsTTL {
		t.Fatalf("%+v %v", got, err)
	}
	// Somebody gives our line another value: it is no longer ours, though its ID is the same.
	c.all[3].Content = "192.0.2.44"
	if err := b.drop(ctx, "example.com", got[1]); err != nil || len(c.asked) != 1 {
		t.Errorf("%v %v", err, c.asked)
	}
	// Ours was switched off by IONOS: nobody sees it, and it can still be deleted.
	c.all[3].Content, c.all[3].Disabled = ours.Value, true
	if got, err := b.records(ctx, "example.com", ours.Name); err != nil || len(got) != 1 {
		t.Errorf("%+v %v", got, err)
	}
	c.raced = true
	if err := b.drop(ctx, "example.com", ours); err != nil {
		t.Error(err)
	}
	left := c.lines("example.com")
	slices.Sort(left)
	if !slices.Equal(left, before) {
		t.Errorf("%v", left)
	}
}

func TestIonosdnsSaysWhatToDo(t *testing.T) {
	b, c := ionosdnsOpen(t, ionosdnsKey(ionosdnsGood))
	r := record{Type: "A", Name: "shop.example.com", Value: "198.51.100.7", TTL: 300}
	for _, x := range []struct {
		code, words string
		set         func()
	}{
		{"domain_full", "as many DNS records", func() { c.limit = 3 }},
		{"company_away", "1200 requests", func() { c.spent = true }},
	} {
		x.set()
		var told *core.Error
		if err := b.add(t.Context(), "example.com", r); !errors.As(err, &told) || told.Code != x.code || !strings.Contains(fmt.Sprint(told.Message), x.words) {
			t.Errorf("%s: %v", x.code, err)
		}
	}
}
