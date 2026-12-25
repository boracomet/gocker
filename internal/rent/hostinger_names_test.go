package rent

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// hostingerNamesCopy answers as https://github.com/hostinger/api/blob/main/openapi.json (11.1.1) says.
type hostingerNamesCopy struct {
	sync.Mutex
	portfolio []map[string]any
	zones     map[string][]*hostingerNamesSet
	least     int               // TTL
	asked     []string          // method and path
	servers   map[string]string // the first name server of a domain, "" = Hostinger's
	broken    string            // a domain that answers with an error
	busy      bool              // every deletion meets somebody else's change
}

type hostingerNamesSet struct {
	Name    string               `json:"name"`
	Type    string               `json:"type"`
	TTL     int                  `json:"ttl"`
	Records []hostingerNamesLine `json:"records"`
}

type hostingerNamesLine struct {
	Content string `json:"content"`
	Off     bool   `json:"is_disabled"`
}

func hostingerNamesNew() *hostingerNamesCopy {
	c := &hostingerNamesCopy{zones: map[string][]*hostingerNamesSet{}, servers: map[string]string{}}
	c.domain("example.com", "active")
	c.domain("example.org", "active")
	c.set("example.org", "@", "NS", 86400, "ns1.dns-parking.com.")
	c.set("example.com", "@", "MX", 14400, "10 mail.example.com.")
	c.set("example.com", "@", "TXT", 3600, `"v=spf1 mx -all"`)
	c.set("example.com", "www", "A", 14400, "203.0.113.9")
	return c
}

func (c *hostingerNamesCopy) domain(name any, status string) {
	c.portfolio = append(c.portfolio, map[string]any{"id": len(c.portfolio) + 1, "domain": name, "type": "domain", "status": status, "folders": []any{}})
}

func (c *hostingerNamesCopy) set(zone, name, kind string, ttl int, values ...string) *hostingerNamesSet {
	s := &hostingerNamesSet{Name: name, Type: kind, TTL: ttl}
	for _, v := range values {
		s.Records = append(s.Records, hostingerNamesLine{Content: v})
	}
	c.zones[zone] = append(c.zones[zone], s)
	return s
}

func (c *hostingerNamesCopy) lines(zone string) (all []string) {
	c.Lock()
	defer c.Unlock()
	for _, s := range c.zones[zone] {
		for _, l := range s.Records {
			name := zone
			if s.Name != "@" {
				name = s.Name + "." + zone
			}
			all = append(all, name+" "+s.Type+" "+strings.TrimSuffix(strings.Trim(l.Content, `"`), "."))
		}
	}
	return all
}

// says returns a domain as it stands there, with everything.
func (c *hostingerNamesCopy) says(zone string) string {
	c.Lock()
	defer c.Unlock()
	raw, _ := json.Marshal(c.zones[zone])
	return string(raw)
}

func (c *hostingerNamesCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.Lock()
	defer c.Unlock()
	c.asked = append(c.asked, r.Method+" "+r.URL.Path)
	say := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	no := func(status int, said string) {
		say(status, map[string]any{"message": said, "correlation_id": "26a91bd9-f8c8-4a83-9df9-83e23d696fe3"})
	}
	if r.Header.Get("Authorization") != "Bearer good-token" {
		no(401, "Unauthenticated")
		return
	}
	if len(c.asked) > 90 {
		no(429, "Too Many Requests")
		return
	}
	if name, ok := strings.CutPrefix(r.URL.Path, "/api/domains/v1/portfolio/"); ok && r.Method == http.MethodGet {
		switch {
		case name == c.broken:
			no(500, "Error message")
		case !slices.ContainsFunc(c.portfolio, func(d map[string]any) bool { return d["domain"] == name }):
			no(404, "Domain is not registered at Hostinger")
		default:
			say(200, map[string]any{"domain": name, "status": "active", "name_servers": map[string]string{
				"ns1": cmp.Or(c.servers[name], "pixel.dns-parking.com"), "ns2": cmp.Or(c.servers[name], "byte.dns-parking.com")}})
		}
		return
	}
	if r.URL.Path == "/api/domains/v1/portfolio" && r.Method == http.MethodGet {
		say(200, c.portfolio)
		return
	}
	zone, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/dns/v1/zones/"), "/")
	if zone == c.broken {
		no(500, "Error message")
		return
	}
	sets, known := c.zones[zone]
	if !known {
		no(404, "DNS zone not found")
		return
	}
	switch r.Method + " " + rest {
	case "GET ":
		say(200, sets)
	case "POST records":
		var in struct {
			Name, Type, Content string
			TTL                 *int
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.Name == "" || in.Type == "" || in.Content == "" {
			no(422, "The name field is required. (and 1 more error)")
			return
		}
		if in.Type == "CNAME" && !strings.HasSuffix(in.Content, ".") {
			no(422, "CNAME must end with a point.")
			return
		}
		if in.TTL != nil && *in.TTL < c.least {
			no(422, "The ttl is too small.")
			return
		}
		name, text := strings.ToLower(strings.TrimSuffix(in.Name, "."+zone)), in.Content
		if name == zone {
			name = "@"
		}
		if in.Type == "TXT" {
			text = `"` + strings.Trim(text, `"`) + `"`
		}
		i := slices.IndexFunc(sets, func(s *hostingerNamesSet) bool { return s.Name == name && s.Type == in.Type })
		if i < 0 {
			c.set(zone, name, in.Type, 14400)
			i = len(c.zones[zone]) - 1
		}
		s := c.zones[zone][i]
		if in.TTL != nil {
			s.TTL = *in.TTL
		}
		s.Records = append(s.Records, hostingerNamesLine{Content: text})
		for i := range s.Records {
			s.Records[i].Off = false // the set is written as a whole
		}
		say(200, map[string]string{"message": "Request accepted"})
	case "DELETE ":
		var in struct {
			Filters []struct{ Name, Type, Content string }
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || len(in.Filters) != 1 {
			no(422, "The filters field is required.")
			return
		}
		f := in.Filters[0]
		i := slices.IndexFunc(sets, func(s *hostingerNamesSet) bool { return s.Name == f.Name && s.Type == f.Type })
		if i < 0 {
			no(404, "Record not found")
			return
		}
		left := slices.DeleteFunc(slices.Clone(sets[i].Records), func(l hostingerNamesLine) bool { return f.Content == "" || l.Content == f.Content })
		switch {
		case len(left) == len(sets[i].Records):
			no(404, "Record not found")
			return
		case c.busy || slices.ContainsFunc(left, func(l hostingerNamesLine) bool { return l.Off }):
			no(409, "Another value is disabled")
			return
		}
		if sets[i].Records = left; len(left) == 0 {
			c.zones[zone] = slices.Delete(sets, i, i+1)
		}
		say(200, map[string]string{"message": "Request accepted"})
	default:
		no(405, "Method not allowed")
	}
}

var hostingerNamesTrial = namesTrial{
	kind: hostingerNamesKind, good: key{"token": " good-token\n"}, wrong: key{"token": "token-of-somebody"},
	serve: func(*testing.T) namesReplica { return hostingerNamesNew() },
}

func TestHostingerNames(t *testing.T) { hostingerNamesTrial.run(t) }

func hostingerNamesOpen(t *testing.T) (book, *hostingerNamesCopy) {
	b, r := hostingerNamesTrial.open(t, hostingerNamesTrial.good, nil)
	return b, r.(*hostingerNamesCopy)
}

func hostingerNamesCode(t *testing.T, err error, code string) {
	t.Helper()
	var told *core.Error
	if !errors.As(err, &told) || told.Code != code {
		t.Errorf("want %s, got %v", code, err)
	}
}

func TestHostingerNamesZones(t *testing.T) {
	b, c := hostingerNamesOpen(t)
	c.domain(nil, "active") // a free domain nobody has chosen yet
	c.domain("shop.example.com", "active")
	c.set("shop.example.com", "@", "A", 300, "203.0.113.1")
	c.domain("elsewhere.example", "active") // Hostinger still has its old records
	c.set("elsewhere.example", "@", "A", 300, "203.0.113.1")
	c.servers["elsewhere.example"] = "bob.ns.cloudflare.com"
	c.domain("older.example", "active")
	c.servers["older.example"] = "NS1.Hostinger.com."
	c.domain("late.example", "expired")
	c.set("late.example", "@", "A", 300, "203.0.113.1")
	c.broken = "example.org"
	got, err := b.zones(t.Context())
	if want := []string{"example.com", "example.org", "older.example", "shop.example.com"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("%v %v", got, err)
	}
	for i := range 100 { // not all can be asked about
		c.domain(fmt.Sprintf("n%d.example", i), "active")
	}
	c.asked = nil
	if got, err = b.zones(t.Context()); err != nil || len(got) != 104 || len(c.asked) != hostingerNamesAsk+1 {
		t.Errorf("%d domains after %d questions, %v", len(got), len(c.asked), err)
	}
	c.asked = make([]string, 80)
	_, err = b.zones(t.Context())
	if hostingerNamesCode(t, err, "company_away"); len(c.asked) != 91 {
		t.Errorf("asked %d times, also after it was too much", len(c.asked))
	}
}

func TestHostingerNamesElsewhere(t *testing.T) {
	b, _ := hostingerNamesOpen(t)
	r := record{Type: "A", Name: "www.elsewhere.example", Value: "198.51.100.7", TTL: 300}
	_, err := b.records(t.Context(), "elsewhere.example", r.Name)
	hostingerNamesCode(t, err, "dns_elsewhere")
	hostingerNamesCode(t, b.add(t.Context(), "elsewhere.example", r), "dns_elsewhere")
	if err := b.drop(t.Context(), "elsewhere.example", r); err != nil {
		t.Error(err)
	}
}

// The values of somebody else under the same name stay, and so does their TTL.
func TestHostingerNamesBeside(t *testing.T) {
	b, c := hostingerNamesOpen(t)
	c.set("example.com", "a.b", "TXT", 7200, `"their text"`)
	was := c.says("example.com")
	for _, r := range []record{
		{Type: "A", Name: "www.example.com", Value: "198.51.100.7", TTL: 60},
		{Type: "TXT", Name: "example.com", Value: "ours", TTL: 60},
		{Type: "TXT", Name: "a.b.example.com", Value: "ours", TTL: 60},
	} {
		for range 2 { // the second time nothing is left to do
			if err := b.add(t.Context(), "example.com", r); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := b.records(t.Context(), "example.com", r.Name); err != nil || len(got) != 2 || got[0].TTL < 3600 {
			t.Errorf("%+v %v", got, err)
		}
		if err := b.drop(t.Context(), "example.com", record{Type: r.Type, Name: r.Name, Value: r.Value}); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.drop(t.Context(), "example.com", record{Type: "TXT", Name: "example.com"}); err != nil {
		t.Error(err)
	}
	if is := c.says("example.com"); is != was {
		t.Errorf("there stands\n%s\nbefore\n%s", is, was)
	}
	if slices.ContainsFunc(c.asked, func(s string) bool { return strings.HasPrefix(s, "PUT") }) {
		t.Error("whole sets were replaced")
	}
}

func TestHostingerNamesLeastTTL(t *testing.T) {
	b, c := hostingerNamesOpen(t)
	c.least = 600
	for ttl, want := range map[int]int{60: 14400, 900: 900} {
		name := fmt.Sprintf("t%d.example.com", ttl)
		if err := b.add(t.Context(), "example.com", record{Type: "A", Name: name, Value: "198.51.100.7", TTL: ttl}); err != nil {
			t.Fatal(err)
		}
		if got, err := b.records(t.Context(), "example.com", name); err != nil || len(got) != 1 || got[0].TTL != want {
			t.Errorf("%d: %+v %v", ttl, got, err)
		}
	}
}

func TestHostingerNamesInTheWay(t *testing.T) {
	b, c := hostingerNamesOpen(t)
	c.set("example.com", "blog", "CNAME", 300, "elsewhere.example.")
	c.set("example.com", "@", "ALIAS", 300, "cdn.example.")
	c.set("example.com", "off", "A", 300, "203.0.113.1", "203.0.113.2").Records[1].Off = true
	was := c.says("example.com")
	for _, x := range []struct {
		r    record
		code string
	}{
		{record{Type: "A", Name: "blog.example.com", Value: "198.51.100.7"}, "record_exists"},
		{record{Type: "CNAME", Name: "blog.example.com", Value: "shop.example.com"}, "record_exists"},
		{record{Type: "CNAME", Name: "www.example.com", Value: "shop.example.com"}, "record_exists"},
		{record{Type: "A", Name: "example.com", Value: "198.51.100.7"}, "record_exists"},
		{record{Type: "A", Name: "off.example.com", Value: "198.51.100.7"}, "record_off"},
	} {
		hostingerNamesCode(t, b.add(t.Context(), "example.com", x.r), x.code)
	}
	hostingerNamesCode(t, b.drop(t.Context(), "example.com", record{Type: "A", Name: "off.example.com", Value: "203.0.113.1"}), "record_off")
	if got, err := b.records(t.Context(), "example.com", "off.example.com"); err != nil || len(got) != 1 || got[0].Value != "203.0.113.1" {
		t.Errorf("%+v %v", got, err)
	}
	c.busy = true
	hostingerNamesCode(t, b.drop(t.Context(), "example.com", record{Type: "A", Name: "www.example.com", Value: "203.0.113.9"}), "company_away")
	if is := c.says("example.com"); is != was {
		t.Errorf("there stands\n%s\nbefore\n%s", is, was)
	}
}

// A record of ours that somebody switched off does not stay for ever.
func TestHostingerNamesDropsWhatIsOff(t *testing.T) {
	b, c := hostingerNamesOpen(t)
	was := c.says("example.com")
	c.set("example.com", "shop", "A", 300, "198.51.100.7").Records[0].Off = true
	if err := b.drop(t.Context(), "example.com", record{Type: "A", Name: "shop.example.com", Value: "198.51.100.7"}); err != nil {
		t.Error(err)
	}
	if is := c.says("example.com"); is != was {
		t.Errorf("there stands\n%s\nbefore\n%s", is, was)
	}
}
