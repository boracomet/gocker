package rent

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// porkbunCopy answers as https://porkbun.com/api/json/v3/spec (3.149) and https://porkbun.com/llms-full.txt say.
type porkbunCopy struct {
	t       *testing.T
	scopes  []string
	domains []map[string]any
	ns      map[string][]string // what the registry says; nothing = it does not answer
	list    []porkbunCopyLine
	last    int
	wrote   []map[string]any // bodies of dns/create
	mu      sync.Mutex       // of domains, ns and asked: a question that never got an answer may still be at work when the test goes on
	asked   []string
	race    func() // happens just before a line is deleted
	silent  string // for this domain getNs never gets an answer
	least   string // TTL of a line that was sent without one
}

type porkbunCopyLine struct {
	zone string
	ID   string  `json:"id"`
	Name string  `json:"name"`
	Type string  `json:"type"`
	Text string  `json:"content"`
	TTL  string  `json:"ttl"`
	Prio *string `json:"prio"`
	Note *string `json:"notes"`
}

func newPorkbunCopy(t *testing.T) *porkbunCopy {
	c := &porkbunCopy{t: t, scopes: []string{"read", "dns"}, ns: map[string][]string{}, least: "600"}
	for _, d := range []string{"example.com", "example.org"} {
		c.own(d, 1, "maceio.ns.porkbun.com", "salvador.ns.porkbun.com")
	}
	ten := "10"
	c.put("example.com", "example.com", "MX", "mail.example.com").Prio = &ten
	c.put("example.com", "example.com", "TXT", "v=spf1 mx -all")
	c.put("example.com", "www.example.com", "A", "203.0.113.9")
	return c
}

func (c *porkbunCopy) own(domain string, access int, ns ...string) map[string]any {
	d := map[string]any{"domain": domain, "status": "ACTIVE", "tld": "com", "autoRenew": 1, "apiAccess": access, "notLocal": 0}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.domains = append(c.domains, d)
	c.ns[domain] = ns
	return d
}

func (c *porkbunCopy) put(zone, name, kind, text string) *porkbunCopyLine {
	c.last++
	c.list = append(c.list, porkbunCopyLine{zone: zone, ID: strconv.Itoa(1000 + c.last), Name: name, Type: kind, Text: text, TTL: c.least})
	return &c.list[len(c.list)-1]
}

func (c *porkbunCopy) lines(zone string) (out []string) {
	for _, l := range c.list {
		if l.zone == zone {
			text := l.Text
			if l.Prio != nil {
				text = *l.Prio + " " + text
			}
			out = append(out, l.Name+" "+l.Type+" "+text)
		}
	}
	return out
}

// questions returns what was asked since the last time.
func (c *porkbunCopy) questions() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	asked := c.asked
	c.asked = nil
	return asked
}

func (c *porkbunCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.asked = append(c.asked, r.Method+" "+r.URL.Path)
	domains, servers := slices.Clone(c.domains), maps.Clone(c.ns)
	c.mu.Unlock()
	say := func(status int, v map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	no := func(status int, code, said string, more ...any) {
		v := map[string]any{"status": "ERROR", "code": code, "message": said}
		for i := 0; i+1 < len(more); i += 2 {
			v[more[i].(string)] = more[i+1]
		}
		say(status, v)
	}
	yes := func(v map[string]any) { v["status"] = "SUCCESS"; say(200, v) }

	body := map[string]any{}
	if r.Method == "POST" && json.NewDecoder(r.Body).Decode(&body) != nil {
		no(400, "INVALID_OR_EMPTY_JSON", "Request body is missing or not valid JSON.")
		return
	}
	id, secret := r.Header.Get("X-API-Key"), r.Header.Get("X-Secret-API-Key")
	switch {
	case r.URL.Path == "/ping" && id == "":
		yes(map[string]any{"yourIp": "192.0.2.1"})
		return
	case id == "":
		no(400, "API_KEY_REQUIRED", "An API key is required.")
		return
	case secret == "":
		no(400, "MISSING_SECRETAPIKEY", "The secretapikey is missing.")
		return
	case r.URL.Path == "/ping" && (id != "pk1_good" || secret != "sk1_good"):
		no(400, "INVALID_API_KEYS", "Invalid API key.") // in no document, but the real one says it (2026-12-25)
		return
	case id != "pk1_good" || secret != "sk1_good":
		no(400, "INVALID_API_KEYS_001", "Invalid API key. (001)")
		return
	}
	part := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	what := strings.Join(part[:min(2, len(part))], "/")
	need := "read"
	if what == "dns/create" || what == "dns/delete" {
		need = "dns"
		if r.Method != "POST" {
			no(405, "METHOD_NOT_ALLOWED", "Method not allowed.")
			return
		}
	}
	if !slices.Contains(c.scopes, need) && !slices.Contains(c.scopes, "full") {
		no(403, "INSUFFICIENT_SCOPE", "This key may not do that.", "requiredScope", need, "keyScopes", c.scopes)
		return
	}
	switch what {
	case "ping":
		yes(map[string]any{"yourIp": "192.0.2.1", "credentialsValid": true, "account": "somebody", "scopes": c.scopes, "domains": []string{"all"}})
		return
	case "domain/listAll":
		from, _ := strconv.Atoi(r.URL.Query().Get("start"))
		from = min(from, len(domains))
		page := domains[from:min(from+1000, len(domains))]
		yes(map[string]any{"count": len(page), "domains": page})
		return
	}
	if len(part) < 3 {
		no(400, "MISSING_PARAMETER", "A domain is missing.")
		return
	}
	zone := part[2]
	i := slices.IndexFunc(domains, func(d map[string]any) bool { return d["domain"] == zone })
	if i < 0 {
		no(400, "INVALID_DOMAIN", "Invalid domain.", "account", "somebody")
		return
	}
	if domains[i]["apiAccess"] != 1 {
		no(400, "API_ACCESS_DISABLED", "Domain is not opted in to API access.", "account", "somebody")
		return
	}
	if what == "domain/getNs" {
		if zone == c.silent {
			panic(http.ErrAbortHandler)
		}
		if len(servers[zone]) == 0 {
			no(400, "DOMAIN_NOT_ACTIVE", "The registry does not answer for this domain.")
			return
		}
		yes(map[string]any{"ns": servers[zone]})
		return
	}
	switch what {
	case "dns/retrieve":
		mine := []porkbunCopyLine{}
		for _, l := range c.list {
			if l.zone == zone {
				mine = append(mine, l)
			}
		}
		yes(map[string]any{"cloudflare": "disabled", "records": mine})
	case "dns/create":
		c.create(zone, body, no, yes)
	case "dns/delete":
		if c.race != nil {
			c.race()
		}
		at := slices.IndexFunc(c.list, func(l porkbunCopyLine) bool { return l.zone == zone && len(part) == 4 && l.ID == part[3] })
		if at < 0 {
			no(400, "INVALID_RECORD_ID", "Invalid record ID.")
			return
		}
		c.list = slices.Delete(c.list, at, at+1)
		yes(map[string]any{})
	default:
		no(404, "INVALID_PATH", "There is nothing here.")
	}
}

func (c *porkbunCopy) create(zone string, body map[string]any, no func(int, string, string, ...any), yes func(map[string]any)) {
	c.wrote = append(c.wrote, body)
	name, _ := body["name"].(string)
	kind, _ := body["type"].(string)
	text, _ := body["content"].(string)
	if name == zone || strings.HasSuffix(name, "."+zone) || name == "@" {
		c.t.Errorf("the name is written inside its domain and empty for the domain itself, got %q", name)
	}
	if !slices.Contains([]string{"A", "AAAA", "CNAME", "ALIAS", "TXT", "MX"}, kind) || text == "" {
		no(400, "INVALID_TYPE", "Invalid type.")
		return
	}
	whole := strings.TrimPrefix(name+"."+zone, ".")
	for _, l := range c.list {
		if l.zone != zone || l.Name != whole {
			continue
		}
		if l.Type == kind && l.Text == text {
			no(400, "DUPLICATE_RECORD", "This record exists already.", "existingId", l.ID)
			return
		}
		leads := func(k string) bool { return k == "A" || k == "AAAA" || k == "ALIAS" || k == "CNAME" }
		if kind == "CNAME" || l.Type == "CNAME" || (kind == "ALIAS" || l.Type == "ALIAS") && leads(kind) && leads(l.Type) {
			no(400, "RECORD_CONFLICT", "A CNAME or ALIAS record with that host already exists.")
			return
		}
	}
	l := c.put(zone, whole, kind, text)
	if n, ok := body["ttl"].(float64); ok && n > 0 {
		l.TTL = strconv.Itoa(int(n))
	}
	n, _ := strconv.Atoi(l.ID)
	yes(map[string]any{"id": n})
}

var porkbunGood = key{"key": " pk1_good\n", "secret": "sk1_good"}

func porkbunOpen(t *testing.T, c *porkbunCopy) book {
	t.Helper()
	b, _ := namesTrial{kind: porkbunKind, serve: func(*testing.T) namesReplica { return c }}.open(t, porkbunGood, nil)
	return b
}

func porkbunCode(err error) string {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Code
	}
	return fmt.Sprint(err)
}

func TestPorkbunNames(t *testing.T) {
	namesTrial{kind: porkbunKind, good: porkbunGood, wrong: key{"key": "pk1_good", "secret": "sk1_wrong"},
		serve: func(t *testing.T) namesReplica { return newPorkbunCopy(t) }}.run(t)
}

func TestPorkbunKey(t *testing.T) {
	c := newPorkbunCopy(t)
	b := porkbunOpen(t, c)
	c.scopes = []string{"read"}
	if got := porkbunCode(b.try(t.Context())); got != "key_rights" {
		t.Errorf("a key that only reads: %s", got)
	}
	c.scopes = []string{"full"}
	c.domains[0]["apiAccess"] = 0
	if err := b.try(t.Context()); err != nil {
		t.Errorf("one domain is open: %v", err)
	}
	c.domains[1]["apiAccess"] = 0
	if got := porkbunCode(b.try(t.Context())); got != "api_access_off" {
		t.Errorf("no domain is open: %s", got)
	}
	s := httptest.NewServer(c)
	defer s.Close()
	empty, _ := porkbunNames(key{}, s.URL, client())
	if got := porkbunCode(empty.try(t.Context())); got != "bad_key" {
		t.Errorf("no key at all: %s", got)
	}
	for code, want := range map[string]string{"IP_NOT_ALLOWED": "key_address", "DOMAIN_NOT_ALLOWED": "key_domain", "ACCOUNT_VERIFICATION_REQUIRED": "company_refused"} {
		if e := porkbunMeans(403, code, "Because."); e == nil || e.Code != want {
			t.Errorf("%s: %v", code, e)
		}
	}
	for _, q := range c.questions() {
		if strings.HasPrefix(q, "POST") {
			t.Errorf("try sent %s", q)
		}
	}
}

func TestPorkbunZones(t *testing.T) {
	c := newPorkbunCopy(t)
	b := porkbunOpen(t, c)
	c.own("shop.example.com", 1, "Maceio.NS.Porkbun.com.")
	c.own("closed.example", 0, "maceio.ns.porkbun.com")
	c.own("moved.example", 1, "ada.ns.cloudflare.com", "bob.ns.cloudflare.com")
	c.own("unclear.example", 1)
	c.own("outside.example", 1)["notLocal"] = 1
	got, err := b.zones(t.Context())
	if want := []string{"example.com", "example.org", "shop.example.com", "unclear.example"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("%v %v, want %v", got, err, want)
	}

	// Porkbun would take the record and nobody would ever see it.
	r := record{Type: "A", Name: "www.moved.example", Value: "198.51.100.7", TTL: 300}
	if got := porkbunCode(b.add(t.Context(), "moved.example", r)); got != "dns_elsewhere" || len(c.wrote) > 0 {
		t.Errorf("a domain with other name servers: %s, wrote %v", got, c.wrote)
	}
	r.Name = "www.closed.example"
	if got := porkbunCode(b.add(t.Context(), "closed.example", r)); got != "api_access_off" {
		t.Errorf("a domain that is not open to keys: %s", got)
	}

	// A registry that is silent for one domain does not hide the others, and nobody waits for it again and again.
	c.silent = "example.org"
	c.questions()
	got, err = b.zones(t.Context())
	if asked := c.questions(); err != nil || !slices.Contains(got, "example.com") || !slices.Contains(got, "example.org") || slices.Contains(asked, "GET /domain/getNs/shop.example.com") {
		t.Errorf("%v %v after %q", got, err, asked)
	}

	for i := range 2100 {
		c.own(fmt.Sprintf("d%04d.example", i), 1, "maceio.ns.porkbun.com")
	}
	c.questions()
	got, err = b.zones(t.Context())
	if asked := c.questions(); err != nil || !slices.Contains(got, "d2099.example") || slices.Contains(got, "outside.example") || len(asked) != 3 {
		t.Errorf("%d domains with %d questions: %v", len(got), len(asked), err)
	}
}

// A new domain has these two for the parking page. An address for the domain itself is refused as long as the first is
// there, so people have to see it, and it has to come back as what it was.
func TestPorkbunParking(t *testing.T) {
	c := newPorkbunCopy(t)
	b, ctx := porkbunOpen(t, c), t.Context()
	c.put("example.com", "example.com", "ALIAS", "pixie.porkbun.com")
	c.put("example.com", "*.example.com", "CNAME", "pixie.porkbun.com")
	c.put("example.com", "cdn.example.com", "ALIAS", "cdn.example.net")
	c.put("example.com", "cdn.example.com", "TXT", "hello")
	c.least = "300"
	start := c.lines("example.com")
	slices.Sort(start)
	for _, name := range []string{"example.com", "*.example.com", "cdn.example.com"} {
		got, err := b.records(ctx, "example.com", name)
		i := slices.IndexFunc(got, func(r record) bool { return r.Type == "CNAME" })
		if err != nil || i < 0 {
			t.Fatalf("%s: %+v %v", name, got, err)
		}
		a := record{Type: "A", Name: name, Value: "198.51.100.7", TTL: 300}
		if got := porkbunCode(b.add(ctx, "example.com", a)); got != "company_refused" {
			t.Errorf("%s: %s", name, got)
		}
		for _, err := range []error{b.drop(ctx, "example.com", got[i]), b.add(ctx, "example.com", a), b.drop(ctx, "example.com", a), b.add(ctx, "example.com", got[i])} {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	if i := slices.IndexFunc(c.list, func(l porkbunCopyLine) bool { return l.Type == "ALIAS" && l.TTL != "600" }); i >= 0 {
		t.Errorf("came back with another TTL: %+v", c.list[i])
	}
	end := c.lines("example.com")
	slices.Sort(end)
	if !slices.Equal(start, end) {
		t.Errorf("there stands %q, was %q", end, start)
	}
}

// In older versions a refusal came with status 200.
func TestPorkbunFriendlyNo(t *testing.T) {
	b, _ := namesTrial{kind: porkbunKind, serve: func(t *testing.T) namesReplica { return newPorkbunCopy(t) }}.open(t, porkbunGood, func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"status":"ERROR","code":"API_ACCESS_DISABLED","message":"No."}`)
		})
	})
	r := record{Type: "A", Name: "www.example.com", Value: "203.0.113.9"}
	_, err := b.records(t.Context(), "example.com", r.Name)
	for _, err := range []error{err, b.add(t.Context(), "example.com", r), b.drop(t.Context(), "example.com", r)} {
		if got := porkbunCode(err); got != "api_access_off" {
			t.Error(got)
		}
	}
}

func TestPorkbunLines(t *testing.T) {
	c := newPorkbunCopy(t)
	b, ctx := porkbunOpen(t, c), t.Context()
	deep := record{Type: "AAAA", Name: "a.b.example.com", Value: "2001:DB8:0::7", TTL: 60}
	for range 2 { // the answer to the first try got lost
		if err := b.add(ctx, "example.com", deep); err != nil {
			t.Fatal(err)
		}
	}
	long := record{Type: "TXT", Name: "a.b.example.com", Value: "x", TTL: 3600}
	if err := b.add(ctx, "example.com", long); err != nil {
		t.Fatal(err)
	}
	if first, last := c.wrote[0], c.wrote[2]; first["name"] != "a.b" || first["content"] != "2001:db8::7" || first["ttl"] != nil || last["ttl"] != 3600.0 {
		t.Errorf("sent %v and %v", first, last)
	}
	got, err := b.records(ctx, "example.com", "a.b.example.com")
	if err != nil || len(got) != 2 || got[1].TTL != 3600 {
		t.Fatalf("%+v %v", got, err)
	}

	// Somebody gives our line another value: it keeps its ID and is theirs now.
	i := slices.IndexFunc(c.list, func(l porkbunCopyLine) bool { return l.ID == got[0].id })
	c.list[i].Text = "2001:db8::99"
	if err := b.drop(ctx, "example.com", got[0]); err != nil || !slices.Contains(c.lines("example.com"), "a.b.example.com AAAA 2001:db8::99") {
		t.Errorf("%v %q", err, c.lines("example.com"))
	}

	// Somebody else deletes the same line at the same moment.
	c.race = func() { c.list = slices.DeleteFunc(c.list, func(l porkbunCopyLine) bool { return l.ID == got[1].id }) }
	if err := b.drop(ctx, "example.com", got[1]); err != nil {
		t.Error(err)
	}
}
