package rent

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// namecomCopy answers as https://docs.name.com/api/v1/reference/dns and .../domains/list-domains say.
type namecomCopy struct {
	mu      sync.Mutex // a question whose answer got lost may still be at work when the next one comes
	t       *testing.T
	shut    int // the status for a wrong key: the documentation names both 401 and 403
	domains []namecomCopyDomain
	list    []*namecomCopyLine
	last    int
	race    func() // happens just before a line is deleted
}

type namecomCopyDomain struct {
	Name string   `json:"domainName"`
	NS   []string `json:"nameservers"`
}

type namecomCopyLine struct {
	ID       int    `json:"id"`
	Zone     string `json:"domainName"`
	Host     string `json:"host"`
	FQDN     string `json:"fqdn"`
	Type     string `json:"type"`
	Answer   string `json:"answer"`
	TTL      int    `json:"ttl"`
	Priority int    `json:"priority,omitempty"`
}

func newNamecomCopy(t *testing.T) *namecomCopy {
	c := &namecomCopy{t: t, shut: 401}
	for _, d := range []string{"example.com", "example.org"} {
		c.domains = append(c.domains, namecomCopyDomain{d, []string{"ns1abc.name.com", "ns2def.name.com"}})
	}
	c.put("example.com", "", "MX", "mail.example.com").Priority = 10
	c.put("example.com", "", "TXT", "v=spf1 mx -all")
	c.put("example.com", "www", "A", "203.0.113.9")
	return c
}

func (c *namecomCopy) put(zone, host, kind, answer string) *namecomCopyLine {
	c.last++
	name := strings.TrimPrefix(host+"."+zone, ".")
	l := &namecomCopyLine{ID: 1000 + c.last, Zone: zone, Host: host, FQDN: name + ".", Type: kind, Answer: answer, TTL: 300}
	c.list = append(c.list, l)
	return l
}

func (c *namecomCopy) lines(zone string) (out []string) {
	for _, l := range c.list {
		if l.Zone == zone {
			text := l.Answer
			if l.Priority > 0 {
				text = strconv.Itoa(l.Priority) + " " + text
			}
			out = append(out, strings.TrimSuffix(l.FQDN, ".")+" "+l.Type+" "+text)
		}
	}
	return out
}

func (c *namecomCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	say := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	no := func(status int, said, details string) {
		say(status, map[string]string{"message": said, "details": details})
	}
	if user, token, _ := r.BasicAuth(); user != "somebody" || token != "good" {
		if c.shut == 403 {
			no(403, "Permission denied", "Failed authentication")
		} else {
			say(401, map[string]string{"message": "Unauthorized"})
		}
		return
	}
	path, ok := strings.CutPrefix(r.URL.Path, "/core/v1/domains")
	if !ok {
		no(404, "Not Found", "")
		return
	}
	part := strings.Split(strings.Trim(path, "/"), "/")
	if path == "" {
		namecomCopyPage(w, r, "domains", 250, c.domains)
		return
	}
	zone := part[0]
	if !slices.ContainsFunc(c.domains, func(d namecomCopyDomain) bool { return d.Name == zone }) {
		no(404, "Not Found", "The requested domain does not exist.")
		return
	}
	switch {
	case len(part) == 2 && part[1] == "records" && r.Method == "GET":
		var here []*namecomCopyLine
		for _, l := range c.list {
			if l.Zone == zone {
				here = append(here, l)
			}
		}
		namecomCopyPage(w, r, "records", 500, here)
	case len(part) == 2 && part[1] == "records" && r.Method == "POST":
		if r.Header.Get("Content-Type") != "application/json" {
			no(415, "Unsupported Media Type", "")
			return
		}
		var in struct {
			Host         *string
			Type, Answer string
			TTL          *int
		}
		ttl := 300
		if err := json.NewDecoder(r.Body).Decode(&in); err == nil && in.TTL != nil {
			ttl = *in.TTL
		}
		ip, bad := netip.ParseAddr(in.Answer)
		switch {
		case in.Host == nil || in.Answer == "":
			no(400, "Invalid Argument", "'host' and 'answer' cannot be null")
		case !slices.Contains([]string{"A", "AAAA", "ANAME", "CNAME", "MX", "NS", "SRV", "TXT"}, in.Type):
			no(400, "Invalid Argument", "'type' is not known")
		case ttl < 300:
			no(400, "Invalid Argument", "'ttl' is too low")
		case in.Type == "A" && (bad != nil || !ip.Is4()):
			no(400, "Invalid Argument", "Parameter Value Error - Invalid Ipv4")
		case in.Type == "CNAME" && strings.Trim(*in.Host, "@") == "":
			no(400, "Invalid Argument", "a CNAME cannot be set up on the bare domain")
		case slices.ContainsFunc(c.list, func(l *namecomCopyLine) bool {
			return l.Zone == zone && l.Host == strings.Trim(*in.Host, "@") && l.Type == in.Type && l.Answer == in.Answer
		}): // the changelog (1.6.0) names 409 for a second equal line
			no(409, "Conflict", "Duplicate record")
		default:
			l := c.put(zone, strings.Trim(*in.Host, "@"), in.Type, in.Answer)
			l.TTL = ttl
			say(200, l)
		}
	case len(part) == 3 && part[1] == "records" && r.Method == "DELETE":
		if c.race != nil {
			c.race()
		}
		n := len(c.list)
		c.list = slices.DeleteFunc(c.list, func(l *namecomCopyLine) bool { return l.Zone == zone && strconv.Itoa(l.ID) == part[2] })
		if len(c.list) == n {
			no(404, "Not Found", "")
			return
		}
		w.WriteHeader(204)
	default:
		c.t.Errorf("%s %s", r.Method, r.URL.Path)
		no(405, "Method Not Allowed", "")
	}
}

func namecomCopyPage[T any](w http.ResponseWriter, r *http.Request, what string, usual int, all []T) {
	size, _ := strconv.Atoi(cmp.Or(r.URL.Query().Get("perPage"), strconv.Itoa(usual)))
	page, _ := strconv.Atoi(cmp.Or(r.URL.Query().Get("page"), "1"))
	w.Header().Set("Content-Type", "application/json")
	if size < 1 || size > 1000 || page < 1 {
		w.WriteHeader(400)
		fmt.Fprint(w, `{"message":"Bad Request"}`)
		return
	}
	from := min((page-1)*size, len(all))
	to := min(from+size, len(all))
	a := map[string]any{what: append([]T{}, all[from:to]...), "from": from + 1, "to": to, "totalCount": len(all)}
	if to < len(all) {
		a["nextPage"], a["lastPage"] = page+1, (len(all)+size-1)/size
	}
	_ = json.NewEncoder(w).Encode(a)
}

func namecomTrial(serve func(*testing.T) *namecomCopy) namesTrial {
	return namesTrial{kind: namecomKind, good: key{"user": "somebody", "token": " good\n"}, wrong: key{"user": "somebody", "token": "tok-wrong"},
		serve: func(t *testing.T) namesReplica { return serve(t) }}
}

func openNamecom(t *testing.T) (book, *namecomCopy) {
	b, r := namecomTrial(newNamecomCopy).open(t, key{"user": "somebody", "token": "good"}, nil)
	return b, r.(*namecomCopy)
}

func TestNamecomNames(t *testing.T) {
	namecomTrial(newNamecomCopy).run(t)
}

func TestNamecomShut(t *testing.T) {
	x := namecomTrial(func(t *testing.T) *namecomCopy { c := newNamecomCopy(t); c.shut = 403; return c })
	b, _ := x.open(t, x.wrong, nil)
	for want, err := range map[string]error{"bad_key": b.try(t.Context()), "key_rights": b.add(t.Context(), "example.com", record{Type: "A", Name: "a.example.com", Value: "192.0.2.1"})} {
		var told *core.Error
		if !errors.As(err, &told) || told.Code != want || !strings.Contains(told.Message.EN, "name.com API Access") {
			t.Errorf("want %s, got %v", want, err)
		}
	}
}

func TestNamecomZones(t *testing.T) {
	b, c := openNamecom(t)
	for i := range 1100 {
		c.domains = append(c.domains, namecomCopyDomain{fmt.Sprintf("d%d.example", i), []string{"NS1.NAME.COM."}})
	}
	c.domains = append(c.domains, namecomCopyDomain{"elsewhere.example", []string{"ns1.notname.com", "a.ns.example.net"}}, namecomCopyDomain{"last.example", nil})
	all, err := b.zones(t.Context())
	if err != nil || len(all) != 1103 || all[1102] != "last.example" || slices.Contains(all, "elsewhere.example") {
		t.Errorf("%d %v", len(all), err)
	}
}

func TestNamecomRecords(t *testing.T) {
	b, c := openNamecom(t)
	ctx, zone := t.Context(), "example.com"
	is := func(name string, want ...string) {
		t.Helper()
		all, err := b.records(ctx, zone, name)
		var got []string
		for _, r := range all {
			got = append(got, r.Type+" "+r.Value)
		}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %q %v, want %q", name, got, err, want)
		}
	}
	for i := range 1100 {
		c.put(zone, fmt.Sprintf("h%d", i), "A", "192.0.2.1")
	}
	c.put(zone, "example.com", "A", "192.0.2.2") // example.com.example.com
	c.put(zone, "a.b.c", "AAAA", "2001:0db8:0:0::7")
	c.put(zone, "a.b.c", "SRV", "1 5061 sip.example.org")
	is("h1099.example.com", "A 192.0.2.1")
	is("example.com", "TXT v=spf1 mx -all")
	is("example.com.example.com", "A 192.0.2.2")
	is("a.b.c.example.com", "AAAA 2001:db8::7")
	if err := b.drop(ctx, zone, record{Type: "AAAA", Name: "a.b.c.example.com", Value: "2001:db8::7"}); err != nil {
		t.Fatal(err)
	}
	is("a.b.c.example.com")

	// An ANAME leads the name elsewhere, and comes back as one.
	c.put(zone, "old", "ANAME", "parking.example.net").TTL = 900
	is("old.example.com", "CNAME parking.example.net")
	all, _ := b.records(ctx, zone, "old.example.com")
	if err := errors.Join(b.drop(ctx, zone, all[0]), b.add(ctx, zone, all[0])); err != nil {
		t.Fatal(err)
	}
	if l := c.list[len(c.list)-1]; l.Host != "old" || l.Type != "ANAME" || l.TTL != 900 {
		t.Errorf("%+v", l)
	}
}

// The answer to the first try got lost, so the caller tries again.
func TestNamecomAddTwice(t *testing.T) {
	b, c := openNamecom(t)
	r := record{Type: "TXT", Name: "_acme-challenge.example.com", Value: "one", TTL: 60}
	for range 2 {
		if err := b.add(t.Context(), "example.com", r); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.list) != 4 {
		t.Error(c.lines("example.com"))
	}
}

func TestNamecomInside(t *testing.T) {
	b, c := openNamecom(t)
	c.domains = append(c.domains, namecomCopyDomain{"shop.example.com", nil})
	one := record{Type: "A", Name: "shop.example.com", Value: "192.0.2.7", TTL: 60}
	if err := b.add(t.Context(), "shop.example.com", one); err != nil {
		t.Fatal(err)
	}
	if got := c.lines("shop.example.com"); len(got) != 1 || got[0] != "shop.example.com A 192.0.2.7" || len(c.lines("example.com")) != 3 {
		t.Error(got)
	}
	if err := b.drop(t.Context(), "shop.example.com", one); err != nil || len(c.lines("shop.example.com")) != 0 {
		t.Error(err, c.lines("shop.example.com"))
	}
}

func TestNamecomDrop(t *testing.T) {
	b, c := openNamecom(t)
	ctx, zone := t.Context(), "example.com"
	first := c.put(zone, "x", "TXT", "one")
	second := c.put(zone, "x", "TXT", "one")
	all, err := b.records(ctx, zone, "x.example.com")
	if err != nil || len(all) != 2 {
		t.Fatal(all, err)
	}
	if err := b.drop(ctx, zone, all[1]); err != nil || !slices.Contains(c.list, first) || slices.Contains(c.list, second) {
		t.Errorf("the other one of two equal lines went: %v", err)
	}
	first.Answer = "of somebody else"
	if err := b.drop(ctx, zone, all[0]); err != nil || !slices.Contains(c.list, first) {
		t.Errorf("a line went that says something else by now: %v", err)
	}
	c.race = func() { c.list = slices.DeleteFunc(c.list, func(l *namecomCopyLine) bool { return l == first }) }
	if err := b.drop(ctx, zone, record{Type: "TXT", Name: "x.example.com", Value: "of somebody else"}); err != nil {
		t.Errorf("somebody was faster: %v", err)
	}
	var told *core.Error
	if err := b.drop(ctx, "gone.example", record{Type: "TXT", Name: "x.gone.example", Value: "one"}); !errors.As(err, &told) || told.Code != "company_refused" {
		t.Errorf("a domain that is not there: %v", err)
	}
}
