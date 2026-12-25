package rent

import (
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

var ovhNamesKind = &kind{ID: "ovh", Name: "OVHcloud", Make: ovhNamesMake, Steps: ovhNamesSteps, Note: ovhNamesNote, names: ovhNames,
	Fields: []Field{{ID: "app"}, {ID: "secret", Secret: true}, {ID: "consumer", Secret: true}, {ID: "where"}}}

var ovhNamesKey = key{"app": "7kbG7Bk7S9Nt7ZSV", "secret": "EXEgWIz07P0HYwtQDs7cNIqCiQaWSuHF", "consumer": "MtSwSrPpNjqfVSmJhLbPyr2i45lSwPU1", "where": "eu"}

type ovhNamesLine struct {
	ID        int64   `json:"id"`
	Zone      string  `json:"zone"`
	SubDomain *string `json:"subDomain"`
	FieldType string  `json:"fieldType"`
	Target    string  `json:"target"`
	TTL       int     `json:"ttl"`
}

// ovhNamesCopy answers as https://api.eu.ovhcloud.com/1.0/domain.json and auth.json describe it, and signs as the guide
// "First steps with the OVHcloud APIs" says. Its clock is an hour ahead.
type ovhNamesCopy struct {
	mu       sync.Mutex
	zones    []string
	all      []ovhNamesLine
	live     map[string][]ovhNamesLine // what the name servers answer, as of the last refresh
	rules    []map[string]string       // the key may do what the page fills in, and nothing else
	status   string
	nameless bool   // the domain itself is kept with null instead of ""
	fail     string // the next request with this method and end of path gets lost
	next     int64
	asked    []string
}

func ovhNamesNew(t *testing.T) *ovhNamesCopy {
	c := &ovhNamesCopy{zones: []string{"example.com", "example.org"}, live: map[string][]ovhNamesLine{}, status: "validated", next: 5000000000}
	page, err := url.Parse(ovhNamesMake)
	if err != nil {
		t.Fatal(err)
	}
	for method, paths := range page.Query() {
		for _, p := range paths {
			c.rules = append(c.rules, map[string]string{"method": method, "path": p})
		}
	}
	for _, z := range c.zones {
		c.put(z, "", "NS", "dns10.ovh.net.")
	}
	c.put("example.com", "", "MX", "10 mail.example.com.")
	c.put("example.com", "", "TXT", `"v=spf1 mx -all"`)
	c.put("example.com", "www", "A", "203.0.113.9")
	return c
}

func (c *ovhNamesCopy) put(zone, sub, kind, target string) int64 {
	c.next++
	c.all = append(c.all, ovhNamesLine{ID: c.next, Zone: zone, SubDomain: &sub, FieldType: kind, Target: target, TTL: 3600})
	c.refresh(zone)
	return c.next
}

func (c *ovhNamesCopy) refresh(zone string) {
	c.live[zone] = nil
	for _, l := range c.all {
		if l.Zone == zone {
			c.live[zone] = append(c.live[zone], l)
		}
	}
}

// lines leaves out the name servers, which stand in every domain there.
func (c *ovhNamesCopy) lines(zone string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, l := range c.live[zone] {
		if l.FieldType == "NS" {
			continue
		}
		name, target := zone, strings.Trim(l.Target, `"`)
		if *l.SubDomain != "" {
			name = *l.SubDomain + "." + zone
		}
		if l.FieldType == "CNAME" || l.FieldType == "MX" {
			if !strings.HasSuffix(target, ".") {
				target += "." + zone + "." // as the guide "Editing an OVHcloud DNS zone" warns
			}
			target = strings.TrimSuffix(target, ".")
		}
		out = append(out, name+" "+l.FieldType+" "+target)
	}
	return out
}

// ovhNamesLike is ilike of the database behind it: % is any text, _ any letter.
func ovhNamesLike(pattern, s string) bool {
	p := strings.NewReplacer("%", ".*", "_", ".").Replace(regexp.QuoteMeta(pattern))
	return regexp.MustCompile("(?i)^" + p + "$").MatchString(s)
}

func (c *ovhNamesCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	say := func(status int, v any) { w.WriteHeader(status); _ = json.NewEncoder(w).Encode(v) }
	no := func(status int, message string) {
		class := map[int]string{400: "Client::BadRequest", 403: "Client::Forbidden", 404: "Client::NotFound", 500: "Server::InternalServerError"}[status]
		say(status, map[string]string{"class": class, "message": message})
	}
	if r.URL.Path == "/auth/time" {
		say(200, time.Now().Add(time.Hour).Unix())
		return
	}
	c.asked = append(c.asked, r.Method+" "+r.RequestURI)
	h, at := r.Header, r.Header.Get("X-Ovh-Timestamp")
	sec, _ := strconv.ParseInt(at, 10, 64)
	sum := sha1.Sum([]byte(ovhNamesKey["secret"] + "+" + ovhNamesKey["consumer"] + "+" + r.Method + "+http://" + r.Host + r.RequestURI + "+" + string(body) + "+" + at))
	granted := slices.ContainsFunc(c.rules, func(x map[string]string) bool {
		return x["method"] == r.Method && regexp.MustCompile("^"+strings.ReplaceAll(regexp.QuoteMeta(x["path"]), `\*`, ".*")+"$").MatchString(r.URL.Path)
	})
	switch {
	case h.Get("X-Ovh-Application") != ovhNamesKey["app"]:
		no(403, "This application key is invalid")
		return
	case h.Get("X-Ovh-Consumer") != ovhNamesKey["consumer"]:
		no(403, "This credential does not exist")
		return
	case time.Until(time.Unix(sec, 0).Add(-time.Hour)).Abs() > time.Minute:
		no(400, "Query out of time")
		return
	case h.Get("X-Ovh-Signature") != fmt.Sprintf("$1$%x", sum):
		no(400, "Invalid signature")
		return
	case !granted:
		no(403, "This call has not been granted")
		return
	}
	if method, end, _ := strings.Cut(c.fail, " "); c.fail != "" && r.Method == method && strings.HasSuffix(r.URL.Path, end) {
		c.fail = ""
		no(500, "Internal server error")
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /auth/currentCredential":
		say(200, map[string]any{"credentialId": 7, "status": c.status, "rules": c.rules, "expiration": nil, "allowedIPs": nil, "ovhSupport": false})
		return
	case "GET /domain/zone":
		say(200, c.zones)
		return
	}
	p := strings.Split(strings.TrimPrefix(r.URL.Path, "/domain/zone/"), "/")
	if !slices.Contains(c.zones, p[0]) || len(p) < 2 {
		no(404, "This service does not exist")
		return
	}
	n := -1
	if len(p) == 3 {
		n = slices.IndexFunc(c.all, func(l ovhNamesLine) bool { return l.Zone == p[0] && strconv.FormatInt(l.ID, 10) == p[2] })
		if n < 0 {
			no(404, "The requested object (id = "+p[2]+") does not exist")
			return
		}
	}
	q := r.URL.Query()
	switch {
	case r.Method == "POST" && p[1] == "refresh":
		c.refresh(p[0])
		w.WriteHeader(204) // it has answered 200 with null too
	case r.Method == "GET" && len(p) == 2:
		ids := []int64{}
		for _, l := range c.all {
			hidden := c.nameless && *l.SubDomain == ""
			if l.Zone == p[0] && (!q.Has("subDomain") || !hidden && ovhNamesLike(q.Get("subDomain"), *l.SubDomain)) {
				ids = append(ids, l.ID)
			}
		}
		say(200, ids)
	case r.Method == "GET":
		l := c.all[n]
		if c.nameless && *l.SubDomain == "" {
			l.SubDomain = nil
		}
		say(200, l)
	case r.Method == "POST":
		var l ovhNamesLine
		if err := json.Unmarshal(body, &l); err != nil || l.SubDomain == nil || l.TTL < 60 || !slices.Contains([]string{"A", "AAAA", "CNAME", "TXT"}, l.FieldType) {
			no(400, "Invalid parameter")
			return
		}
		c.next++
		l.ID, l.Zone = c.next, p[0]
		c.all = append(c.all, l)
		say(200, l)
	case r.Method == "DELETE":
		c.all = slices.Delete(c.all, n, n+1)
		say(200, nil)
	}
}

func ovhNamesOpen(t *testing.T, change func(*ovhNamesCopy)) (book, *ovhNamesCopy) {
	c := ovhNamesNew(t)
	if change != nil {
		change(c)
	}
	s := httptest.NewServer(c)
	t.Cleanup(s.Close)
	b, err := ovhNames(ovhNamesKey, s.URL, client())
	if err != nil {
		t.Fatal(err)
	}
	return b, c
}

func TestOVHNames(t *testing.T) {
	for part, wrong := range map[string]string{"app": "AAAAAAAAAAAAAAAA", "secret": "wrong-secret", "consumer": "wrong-consumer"} {
		t.Run(part, func(t *testing.T) {
			bad := key{}
			for id, v := range ovhNamesKey {
				bad[id] = v
			}
			bad[part] = wrong
			namesTrial{kind: ovhNamesKind, good: ovhNamesKey, wrong: bad, serve: func(t *testing.T) namesReplica { return ovhNamesNew(t) }}.run(t)
		})
	}
}

func ovhNamesCode(err error) string {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Code
	}
	return fmt.Sprint(err)
}

func TestOVHNamesPlaceOfTheAccount(t *testing.T) {
	if _, err := ovhNames(key{"where": "france"}, "https://api.eu.ovhcloud.com/1.0", client()); ovhNamesCode(err) != "bad_place_of_account" {
		t.Error(err)
	}
	b, err := ovhNames(key{"where": " CA "}, "https://api.eu.ovhcloud.com/1.0", client())
	if err != nil || b.(ovhBook).base != "https://api.ca.ovhcloud.com/1.0" {
		t.Errorf("%+v %v", b, err)
	}
}

func TestOVHNamesRightsOfTheKey(t *testing.T) {
	limited := func(c *ovhNamesCopy) {
		c.zones = append(c.zones, "shop.example.com")
		for _, r := range c.rules {
			r["path"] = strings.Replace(r["path"], "*", "example.com", 1)
		}
	}
	b, _ := ovhNamesOpen(t, limited)
	if all, err := b.zones(t.Context()); err != nil || !slices.Equal(all, []string{"example.com"}) {
		t.Errorf("a key for one domain sees %v %v", all, err)
	}
	if err := b.try(t.Context()); err != nil {
		t.Error(err)
	}
	if err := b.add(t.Context(), "example.org", record{Type: "A", Name: "example.org", Value: "198.51.100.7"}); ovhNamesCode(err) != "key_rights" {
		t.Error(err)
	}
	for what, x := range map[string]struct {
		change func(*ovhNamesCopy)
		want   string
	}{
		"only reading": {func(c *ovhNamesCopy) {
			c.rules = slices.DeleteFunc(c.rules, func(r map[string]string) bool { return r["method"] != "GET" })
		}, "key_rights"},
		"no refresh": {func(c *ovhNamesCopy) {
			c.rules = slices.DeleteFunc(c.rules, func(r map[string]string) bool { return strings.HasSuffix(r["path"], "/refresh") })
		}, "key_rights"},
		"only servers": {func(c *ovhNamesCopy) { c.rules = []map[string]string{{"method": "GET", "path": "/cloud/project/*"}} }, "key_rights"},
		"run out":      {func(c *ovhNamesCopy) { c.status = "expired" }, "bad_key"},
		"no domain":    {func(c *ovhNamesCopy) { c.zones = nil }, "<nil>"},
		"everything": {func(c *ovhNamesCopy) {
			c.rules = nil
			for _, m := range []string{"GET", "POST", "PUT", "DELETE"} {
				c.rules = append(c.rules, map[string]string{"method": m, "path": "/*"})
			}
		}, "<nil>"},
	} {
		b, c := ovhNamesOpen(t, x.change)
		if err := b.try(t.Context()); ovhNamesCode(err) != x.want {
			t.Errorf("%s: %v, want %s", what, err, x.want)
		}
		if slices.ContainsFunc(c.asked, func(s string) bool { return !strings.HasPrefix(s, "GET ") }) {
			t.Errorf("%s: trying the key changed something: %v", what, c.asked)
		}
	}
}

// The search of the company finds more than what was asked for, and other people write lines that look like ours.
func TestOVHNamesLeavesOthersAlone(t *testing.T) {
	b, c := ovhNamesOpen(t, func(c *ovhNamesCopy) {
		c.put("example.com", "xacme-challenge", "TXT", "Kx3")
		c.put("example.com", "_acme-challenge.shop", "TXT", "Kx3")
		c.put("example.com", "k1._domainkey", "DKIM", "v=DKIM1")
		c.put("example.com", "*", "SPF", "v=spf1 -all")
		c.put("example.com", "b", "A", "198.51.100.7")
		c.put("example.com", "alias", "CNAME", "b")
	})
	was := c.lines("example.com")
	ctx, zone := t.Context(), "example.com"
	if got, err := b.records(ctx, zone, "alias.example.com"); err != nil || len(got) != 1 || got[0].Value != "b.example.com" {
		t.Errorf("a name inside the domain: %+v %v", got, err)
	}
	for _, r := range []record{
		{Type: "TXT", Name: "_acme-challenge.example.com", Value: "Kx3"},
		{Type: "TXT", Name: "*.example.com", Value: "v=spf1 -all"},
		{Type: "A", Name: "a.b.example.com", Value: "198.51.100.7"},
		{Type: "A", Name: "*.a.b.example.com", Value: "198.51.100.7"},
	} {
		if err := b.add(ctx, zone, r); err != nil {
			t.Fatal(err)
		}
		if got, err := b.records(ctx, zone, r.Name); err != nil || len(got) != 1 || !got[0].same(r) || got[0].TTL != 60 {
			t.Errorf("%s: %+v %v", r.Name, got, err)
		}
		if err := b.drop(ctx, zone, r); err != nil {
			t.Fatal(err)
		}
		if got := c.lines(zone); !slices.Equal(got, was) {
			t.Errorf("%s: there stands\n%v\nwant\n%v", r.Name, got, was)
		}
	}
	// A line that was written again by somebody else has another ID and is not ours any more.
	if err := b.drop(ctx, zone, record{Type: "A", Name: "b.example.com", Value: "198.51.100.7", id: "1"}); err != nil {
		t.Fatal(err)
	}
	if got := c.lines(zone); !slices.Equal(got, was) {
		t.Errorf("there stands %v, want %v", got, was)
	}
}

// The company puts the domain behind every name that does not end with a point, also when it holds the domain already.
func TestOVHNamesWithTheDomainTwice(t *testing.T) {
	b, c := ovhNamesOpen(t, func(c *ovhNamesCopy) {
		c.nameless = true // then the whole list is read
		c.put("example.com", "example.com", "A", "198.51.100.7")
		c.put("example.com", "blog", "CNAME", "shop.example.com")
	})
	ctx, zone := t.Context(), "example.com"
	was := c.lines(zone)
	for _, r := range []record{
		{Type: "A", Name: "example.com", Value: "198.51.100.7"},
		{Type: "CNAME", Name: "blog.example.com", Value: "shop.example.com"},
	} {
		if got, err := b.records(ctx, zone, r.Name); err != nil || slices.ContainsFunc(got, r.same) {
			t.Errorf("%s: %+v %v", r.Name, got, err)
		}
		if err := b.drop(ctx, zone, r); err != nil {
			t.Fatal(err)
		}
		if got := c.lines(zone); !slices.Equal(got, was) {
			t.Errorf("%s: there stands\n%v\nwant\n%v", r.Name, got, was)
		}
	}
}

// When an answer took too long and we asked again, our line can stand there twice. None of the two may stay.
func TestOVHNamesOurLineTwice(t *testing.T) {
	b, c := ovhNamesOpen(t, nil)
	ctx, zone, r := t.Context(), "example.com", record{Type: "A", Name: "shop.example.com", Value: "198.51.100.7"}
	was := c.lines(zone)
	twice := func() { c.put(zone, "shop", "A", r.Value); c.put(zone, "shop", "A", r.Value) }
	twice()
	if err := b.drop(ctx, zone, r); err != nil || !slices.Equal(c.lines(zone), was) {
		t.Errorf("%v %v", c.lines(zone), err)
	}
	twice()
	got, err := b.records(ctx, zone, r.Name)
	if err != nil || len(got) < 2 {
		t.Fatal(got, err)
	}
	n := len(c.lines(zone))
	if err := b.drop(ctx, zone, got[0]); err != nil || len(c.lines(zone)) != n-1 {
		t.Errorf("one of two that were read: %v %v", c.lines(zone), err)
	}
}

// What was written counts only after the refresh. When that gets lost, doing it once more has to be enough.
func TestOVHNamesLostRefresh(t *testing.T) {
	b, c := ovhNamesOpen(t, nil)
	ctx, zone, r := t.Context(), "example.com", record{Type: "A", Name: "shop.example.com", Value: "198.51.100.7", TTL: 300}
	line := "shop.example.com A 198.51.100.7"
	count := func() (n int) {
		for _, l := range c.lines(zone) {
			if l == line {
				n++
			}
		}
		return n
	}
	for i, step := range []func() error{func() error { return b.add(ctx, zone, r) }, func() error { return b.drop(ctx, zone, r) }} {
		c.fail = "POST /refresh"
		if err := step(); ovhNamesCode(err) != "company_away" {
			t.Errorf("a lost refresh: %v", err)
		}
		if count() != i {
			t.Error("it counts already")
		}
		if err := step(); err != nil {
			t.Error(err)
		}
		if count() != 1-i {
			t.Errorf("step %d: %v", i, c.lines(zone))
		}
	}
}

// The description of the API allows null as the name of the domain itself.
func TestOVHNamesDomainWithoutAName(t *testing.T) {
	b, _ := ovhNamesOpen(t, func(c *ovhNamesCopy) { c.nameless = true })
	got, err := b.records(t.Context(), "example.com", "example.com")
	if err != nil || len(got) != 1 || got[0].Value != "v=spf1 mx -all" {
		t.Errorf("%+v %v", got, err)
	}
}
