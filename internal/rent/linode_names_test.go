package rent

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

const (
	linodeBookGood = "a1c1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f"
	linodeBookRead = "b2c1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e00"
	linodeBookNone = "c3c1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e11"
)

var linodeBookKind = &kind{ID: "linode", Name: "Akamai Cloud (Linode)", Fields: []Field{{ID: "token", Secret: true}},
	Steps: linodeNamesSteps, Note: linodeNamesNote, names: linodeNames}

type linodeBookCopyZone struct {
	id               int64
	name, kind, does string
}

type linodeBookCopyLine struct {
	zone, id           int64
	kind, name, target string
	priority, ttl      int
}

// linodeBookCopy answers as https://techdocs.akamai.com/linode-api/reference describes it. It gives out two entries a
// page, so that everything has several.
type linodeBookCopy struct {
	mu     sync.Mutex
	next   int64
	zones  []linodeBookCopyZone
	all    []linodeBookCopyLine
	grants map[int64]any // what a restricted user may do, nil = a user who may do everything
	lost   bool          // the next answer to a POST does not arrive
	shut   int           // the status with which it refuses to tell the grants, 0 = it tells them
	listed func()        // somebody else at work, right after the next page of records was given out
}

func newLinodeBookCopy() *linodeBookCopy {
	c := &linodeBookCopy{next: 500}
	for n, x := range []string{"example.com master active", "copied.example master active", "shop.example.com master active", "elsewhere.example slave active", "off.example master disabled", "example.org master active"} {
		f := strings.Fields(x)
		c.zones = append(c.zones, linodeBookCopyZone{int64(n + 1), f[0], f[1], f[2]})
	}
	c.put(1, "MX", "", "mail.example.com", 10, 0)
	c.put(1, "TXT", "", "v=spf1 mx -all", 0, 0)
	c.put(1, "A", "www", "203.0.113.9", 0, 86400)
	return c
}

func (c *linodeBookCopy) put(zone int64, kind, name, target string, priority, ttl int) linodeBookCopyLine {
	c.next++
	x := linodeBookCopyLine{zone, c.next, kind, name, target, priority, ttl}
	c.all = append(c.all, x)
	return x
}

func (c *linodeBookCopy) lines(zone string) (out []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, z := range c.zones {
		for _, x := range c.all {
			if z.name != zone || x.zone != z.id {
				continue
			}
			name, value := z.name, x.target
			if x.name != "" {
				name = x.name + "." + z.name
			}
			if x.kind == "MX" {
				value = fmt.Sprint(x.priority, " ", value)
			}
			out = append(out, name+" "+x.kind+" "+value)
		}
	}
	return out
}

func (x linodeBookCopyLine) json() map[string]any {
	return map[string]any{"id": x.id, "type": x.kind, "name": x.name, "target": x.target, "priority": x.priority, "weight": 0, "port": 0,
		"service": nil, "protocol": nil, "tag": nil, "ttl_sec": x.ttl, "created": "2018-01-01T00:01:01", "updated": "2018-01-01T00:01:01"}
}

var (
	linodeBookPath = regexp.MustCompile(`^/domains/(\d+)/records(?:/(\d+))?$`)
	linodeBookHost = regexp.MustCompile(`^(\*|[A-Za-z0-9_][A-Za-z0-9_-]{0,62})(\.[A-Za-z0-9_][A-Za-z0-9_-]{0,62})*$`)
	linodeBookTTLs = []int{300, 3600, 7200, 14400, 28800, 57600, 86400, 172800, 345600, 604800, 1209600, 2419200}
)

func (c *linodeBookCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	answer := func(status int, x any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(x)
	}
	no := func(status int, field, reason string) {
		e := map[string]string{"reason": reason}
		if field != "" {
			e["field"] = field
		}
		answer(status, map[string]any{"errors": []any{e}})
	}
	scopes := map[string]string{"Bearer " + linodeBookGood: "domains:read_write", "Bearer " + linodeBookRead: "domains:read_only", "Bearer " + linodeBookNone: "linodes:read_write"}[r.Header.Get("Authorization")]
	if scopes == "" {
		no(401, "", "Invalid Token")
		return
	}
	w.Header().Set("X-OAuth-Scopes", scopes)
	list := func(all []map[string]any) {
		page, size := 1, 100
		if v := r.URL.Query().Get("page"); v != "" {
			page, _ = strconv.Atoi(v)
		}
		if v := r.URL.Query().Get("page_size"); v != "" {
			size, _ = strconv.Atoi(v)
		}
		if page < 1 || size < 25 || size > 500 {
			no(400, "page_size", "Must be 25-500")
			return
		}
		pages := max(1, (len(all)+1)/2)
		from := min((page-1)*2, len(all))
		answer(200, map[string]any{"data": append([]map[string]any{}, all[from:min(from+2, len(all))]...), "page": page, "pages": pages, "results": len(all)})
	}
	if r.Method == "GET" && r.URL.Path == "/profile/grants" {
		if c.shut != 0 {
			no(c.shut, "", "Your OAuth token is not authorized to use this endpoint.")
			return
		}
		if c.grants == nil {
			w.WriteHeader(204)
			return
		}
		var out []map[string]any
		for id, p := range c.grants {
			out = append(out, map[string]any{"id": id, "label": "x", "permissions": p})
		}
		answer(200, map[string]any{"global": map[string]any{}, "domain": out, "linode": []any{}})
		return
	}
	if !strings.Contains(scopes, "domains:") { // the documentation names 403 for this, too
		no(403, "", "Forbidden")
		return
	}
	if !strings.Contains(scopes, "domains:read_write") && r.Method != "GET" {
		no(401, "", "Your OAuth token is not authorized to use this endpoint.")
		return
	}
	if r.Method == "GET" && r.URL.Path == "/domains" {
		var out []map[string]any
		for _, z := range c.zones {
			out = append(out, map[string]any{"id": z.id, "domain": z.name, "type": z.kind, "status": z.does, "ttl_sec": 0, "tags": []any{}, "description": nil})
		}
		list(out)
		return
	}
	m := linodeBookPath.FindStringSubmatch(r.URL.Path)
	if m == nil {
		no(404, "", "Not found")
		return
	}
	id, _ := strconv.ParseInt(m[1], 10, 64)
	at := slices.IndexFunc(c.zones, func(z linodeBookCopyZone) bool { return z.id == id })
	if at < 0 {
		no(404, "", "Not found")
		return
	}
	if p, ok := c.grants[id]; ok && p != "read_write" && r.Method != "GET" {
		no(403, "", "Unauthorized")
		return
	}
	switch {
	case r.Method == "GET" && m[2] == "":
		var out []map[string]any
		for _, x := range c.all {
			if x.zone == id {
				out = append(out, x.json())
			}
		}
		list(out)
		if c.listed != nil {
			c.listed()
			c.listed = nil
		}
	case r.Method == "DELETE" && m[2] != "":
		n := slices.IndexFunc(c.all, func(x linodeBookCopyLine) bool { return x.zone == id && strconv.FormatInt(x.id, 10) == m[2] })
		if n < 0 {
			no(404, "", "Not found")
			return
		}
		c.all = slices.Delete(c.all, n, n+1)
		answer(200, struct{}{})
	case r.Method == "POST" && m[2] == "":
		var in struct {
			Type         string
			Name, Target *string
			TTL          *int `json:"ttl_sec"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.Target == nil {
			no(400, "target", "target is required")
			return
		}
		if in.Name == nil {
			no(400, "name", "name is required for non-SRV records")
			return
		}
		name := strings.TrimSuffix(strings.TrimSuffix(*in.Name, c.zones[at].name), ".")
		if name != "" && !linodeBookHost.MatchString(name) || len(name) > 100 {
			no(400, "name", "Name contains invalid characters")
			return
		}
		ip, err := netip.ParseAddr(*in.Target)
		if in.Type == "A" && (err != nil || !ip.Is4()) || in.Type == "AAAA" && (err != nil || !ip.Is6()) {
			no(400, "target", "Invalid IP address")
			return
		}
		if in.Type == "CNAME" && name == "" {
			no(400, "name", "CNAME records must have a hostname")
			return
		}
		for _, x := range c.all {
			if x.zone == id && x.name == name && (x.kind == "CNAME" || in.Type == "CNAME") {
				no(400, "name", "Hostname is in use")
				return
			}
		}
		ttl := 0 // the default of the domain
		if in.TTL != nil {
			if *in.TTL <= 0 { // no valid value; only leaving it out is described
				no(400, "ttl_sec", "Invalid TTL")
				return
			}
			far := func(v int) int { return max(v-*in.TTL, *in.TTL-v) }
			ttl = slices.MinFunc(linodeBookTTLs, func(a, b int) int { return far(a) - far(b) })
		}
		x := c.put(id, in.Type, name, *in.Target, 0, ttl)
		if c.lost {
			c.lost = false
			panic(http.ErrAbortHandler)
		}
		answer(200, x.json())
	default:
		no(405, "", "Method Not Allowed")
	}
}

func linodeBookTrial(c *linodeBookCopy) namesTrial {
	return namesTrial{kind: linodeBookKind, good: key{"token": " " + linodeBookGood + "\n"}, wrong: key{"token": "nobodys-key"},
		serve: func(*testing.T) namesReplica { return c }}
}

func TestLinodeNames(t *testing.T) {
	x := linodeBookTrial(nil)
	x.serve = func(*testing.T) namesReplica { return newLinodeBookCopy() }
	x.run(t)
}

func linodeBookCode(t *testing.T, err error, want string) {
	t.Helper()
	var told *core.Error
	if !errors.As(err, &told) || told.Code != want {
		t.Errorf("want %s, got %v", want, err)
	}
}

func TestLinodeNamesRights(t *testing.T) {
	for _, token := range []string{linodeBookRead, linodeBookNone} {
		c := newLinodeBookCopy()
		b, _ := linodeBookTrial(c).open(t, key{"token": token}, nil)
		linodeBookCode(t, b.try(t.Context()), "key_rights")
	}
}

// Names are only offered where they can be changed and are seen by visitors.
func TestLinodeNamesZones(t *testing.T) {
	c := newLinodeBookCopy()
	b, _ := linodeBookTrial(c).open(t, key{"token": linodeBookGood}, nil)
	zones := func(want ...string) {
		t.Helper()
		if got, err := b.zones(t.Context()); err != nil || !slices.Equal(got, want) {
			t.Errorf("%v %v, want %v", got, err, want)
		}
	}
	zones("example.com", "copied.example", "shop.example.com", "example.org")
	c.grants = map[int64]any{1: "read_only", 2: nil, 3: "read_write", 6: "read_write"}
	zones("shop.example.com", "example.org")
	// A token that may not ask for its grants still has its domains.
	for _, c.shut = range []int{401, 403} {
		zones("example.com", "copied.example", "shop.example.com", "example.org")
	}

	r := record{Type: "A", Name: "a.example.com", Value: "198.51.100.7", TTL: 300}
	linodeBookCode(t, b.add(t.Context(), "example.com", r), "key_rights")
	for _, zone := range []string{"elsewhere.example", "off.example", "unknown.example"} {
		r.Name = "a." + zone
		linodeBookCode(t, b.add(t.Context(), zone, r), "zone_gone")
	}
}

func TestLinodeNamesLines(t *testing.T) {
	c := newLinodeBookCopy()
	b, _ := linodeBookTrial(c).open(t, key{"token": linodeBookGood}, nil)
	ctx := t.Context()
	// Lines as people leave them: a name written in full, an address the long way, a text in pieces, two values.
	c.put(3, "A", "deep.er.shop.example.com", "198.51.100.1", 0, 3600)
	c.put(3, "AAAA", "deep.er", "2001:0db8:0:0::0001", 0, 3600)
	c.put(3, "TXT", "deep.er", `"one" "two"`, 0, 3600)
	c.put(3, "CAA", "deep.er", "ca.example", 0, 3600)
	c.put(3, "A", "deep.er", "198.51.100.2", 0, 3600)
	got, err := b.records(ctx, "shop.example.com", "deep.er.shop.example.com")
	if err != nil || len(got) != 4 || got[1].Value != "2001:db8::1" || got[2].Value != "onetwo" || got[0].TTL != 3600 {
		t.Fatalf("%+v %v", got, err)
	}

	// Somebody who knows only kind, name and value takes away that line and no other.
	for _, r := range []record{{Type: "AAAA", Name: got[1].Name, Value: "2001:DB8::1"}, {Type: "TXT", Name: got[1].Name, Value: "onetwo"}, {Type: "A", Name: got[1].Name, Value: "198.51.100.1"}} {
		if err := b.drop(ctx, "shop.example.com", r); err != nil {
			t.Fatal(err)
		}
	}
	if got := c.lines("shop.example.com"); !slices.Equal(got, []string{"deep.er.shop.example.com CAA ca.example", "deep.er.shop.example.com A 198.51.100.2"}) {
		t.Errorf("%q", got)
	}
	// A line somebody made again is not the one that was read.
	if err := b.drop(ctx, "shop.example.com", record{Type: "A", Name: "deep.er.shop.example.com", Value: "198.51.100.2", id: "1"}); err != nil || len(c.lines("shop.example.com")) != 2 {
		t.Errorf("%v %q", err, c.lines("shop.example.com"))
	}

	// What the company refuses comes in its own words.
	err = b.add(ctx, "example.com", record{Type: "CNAME", Name: "www.example.com", Value: "shop.example.com"})
	if linodeBookCode(t, err, "company_refused"); !strings.Contains(err.Error(), "Hostname is in use") {
		t.Error(err)
	}
}

// While somebody else deletes a line, all later ones move forward, and one slips from the second page to the first.
func TestLinodeNamesLineSlips(t *testing.T) {
	c := newLinodeBookCopy()
	b, _ := linodeBookTrial(c).open(t, key{"token": linodeBookGood}, nil)
	c.listed = func() { c.all = c.all[1:] }
	if err := b.drop(t.Context(), "example.com", record{Type: "A", Name: "www.example.com", Value: "203.0.113.9"}); err != nil {
		t.Fatal(err)
	}
	if got := c.lines("example.com"); !slices.Equal(got, []string{"example.com TXT v=spf1 mx -all"}) {
		t.Errorf("%q", got)
	}
}

// A line of ours in a domain that was switched off would lead somewhere again as soon as it is switched on.
func TestLinodeNamesDropSwitchedOff(t *testing.T) {
	c := newLinodeBookCopy()
	b, _ := linodeBookTrial(c).open(t, key{"token": linodeBookGood}, nil)
	c.put(5, "A", "a", "198.51.100.7", 0, 300)
	if err := b.drop(t.Context(), "off.example", record{Type: "A", Name: "a.off.example", Value: "198.51.100.7"}); err != nil || len(c.lines("off.example")) != 0 {
		t.Errorf("%v %q", err, c.lines("off.example"))
	}
}

// Whoever puts back a line of somebody else puts back how long it is remembered, also when that is the default.
func TestLinodeNamesPutBack(t *testing.T) {
	c := newLinodeBookCopy()
	b, _ := linodeBookTrial(c).open(t, key{"token": linodeBookGood}, nil)
	for name, ttl := range map[string]int{"blog": 0, "docs": 3600} {
		c.put(1, "CNAME", name, "pages.example", 0, ttl)
		got, err := b.records(t.Context(), "example.com", name+".example.com")
		if err != nil || len(got) != 1 {
			t.Fatalf("%+v %v", got, err)
		}
		if err := errors.Join(b.drop(t.Context(), "example.com", got[0]), b.add(t.Context(), "example.com", got[0])); err != nil {
			t.Fatal(err)
		}
		if x := c.all[len(c.all)-1]; x.name != name || x.ttl != ttl {
			t.Errorf("%+v, want %d seconds", x, ttl)
		}
	}
}

func TestLinodeNamesAnswerLost(t *testing.T) {
	c := newLinodeBookCopy()
	b, _ := linodeBookTrial(c).open(t, key{"token": linodeBookGood}, nil)
	r := record{Type: "TXT", Name: "_acme-challenge.example.com", Value: "Kx3-9_aZ", TTL: 60}
	c.lost = true
	linodeBookCode(t, b.add(t.Context(), "example.com", r), "company_away")
	if err := b.add(t.Context(), "example.com", r); err != nil || len(c.lines("example.com")) != 4 {
		t.Errorf("%v %q", err, c.lines("example.com"))
	}
	if at := len(c.all) - 1; c.all[at].ttl != 300 {
		t.Errorf("remembered for %d seconds", c.all[at].ttl)
	}
	if err := b.drop(t.Context(), "example.com", r); err != nil || len(c.lines("example.com")) != 3 {
		t.Errorf("%v %q", err, c.lines("example.com"))
	}
}
