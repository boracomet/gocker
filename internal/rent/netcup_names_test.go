package rent

import (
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

// netcupReplica answers as https://api.netcup.com/v1/openapi.json shows. The description does not say what "strict"
// means and how a revision in use is told from others; here strict refuses to delete what is not there and to create
// what is, and only a revision that was put to use has a serial.
type netcupReplica struct {
	mu      sync.Mutex
	token   string
	domains []*netcupReplicaZone
	page    int // so many entries at most in one answer
	sent    []string
	ahead   func(z *netcupReplicaZone) // somebody else who is quicker
}

type netcupReplicaZone struct {
	id        int
	name      string
	managed   bool
	revisions []netcupReplicaRevision
}

type netcupReplicaRevision struct {
	ID      string              `json:"identifier"`
	State   string              `json:"state"`
	Serial  *int64              `json:"serial"`
	records []netcupReplicaLine // never sent with the list
}

type netcupReplicaLine struct {
	ID        string `json:"identifier"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	RData     string `json:"rdata"`
	TTL       int    `json:"ttl"`
	Immutable bool   `json:"immutable"`
}

func (z *netcupReplicaZone) commit(lines []netcupReplicaLine) {
	serial := int64(2026122500 + len(z.revisions))
	z.revisions = append(z.revisions, netcupReplicaRevision{ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", serial), State: "x", Serial: &serial, records: lines})
}

func (z *netcupReplicaZone) live() []netcupReplicaLine {
	for _, r := range slices.Backward(z.revisions) {
		if r.Serial != nil {
			return r.records
		}
	}
	return nil
}

func newNetcup(*testing.T) *netcupReplica {
	r := &netcupReplica{token: "ncGoodKey1", page: 2}
	for i, name := range []string{"old.example", "example.net", "example.com", "shop.example.com", "example.org"} {
		z := &netcupReplicaZone{id: 700 + i, name: name, managed: i > 0}
		z.commit([]netcupReplicaLine{{Name: "@", Type: "A", RData: "192.0.2.1", TTL: 300}}) // how it once was
		lines := []netcupReplicaLine{{Name: "@", Type: "NS", RData: "root-dns.netcup.net.", TTL: 86400, Immutable: true}}
		if name == "example.com" {
			lines = append(lines, netcupReplicaLine{Name: "@", Type: "MX", RData: "10 mail.example.com.", TTL: 7200},
				netcupReplicaLine{Name: "@", Type: "TXT", RData: `"v=spf1 mx -all"`, TTL: 7200}, netcupReplicaLine{Name: "www", Type: "A", RData: "203.0.113.9", TTL: 7200})
		}
		z.commit(lines)
		// Somebody began to change something and never finished.
		z.revisions = append(z.revisions, netcupReplicaRevision{ID: "00000000-0000-4000-8000-999999999999", State: "y", records: []netcupReplicaLine{{Name: "draft", Type: "A", RData: "192.0.2.2", TTL: 300}}})
		r.domains = append(r.domains, z)
	}
	return r
}

func (r *netcupReplica) zone(name string) *netcupReplicaZone {
	return r.domains[slices.IndexFunc(r.domains, func(z *netcupReplicaZone) bool { return z.name == name })]
}

func (r *netcupReplica) lines(zone string) (out []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range r.zone(zone).live() {
		if l.Type == "NS" {
			continue
		}
		name := zone
		if l.Name != "@" {
			name = l.Name + "." + zone
		}
		out = append(out, name+" "+l.Type+" "+netcupAddress(strings.TrimSuffix(strings.Trim(l.RData, `"`), ".")))
	}
	return out
}

func netcupAnswer(w http.ResponseWriter, status int, code, message string, meta, result any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	no := []map[string]string{}
	if code != "" {
		no = append(no, map[string]string{"code": code, "message": message})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"success": code == "", "errors": no, "messages": []string{}, "meta": meta, "result": result})
}

func netcupList[T any](w http.ResponseWriter, q *http.Request, most int, all []T) {
	if len(all) == 0 {
		netcupAnswer(w, 404, "resourceDoesNotExist", "The requested resource does not exist.", nil, nil)
		return
	}
	page, per := 1, most
	for name, to := range map[string]*int{"page": &page, "perPage": &per} {
		if v := q.URL.Query().Get(name); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				netcupAnswer(w, 400, "validationError", name, nil, nil)
				return
			}
			*to = n
		}
	}
	per = min(per, most)
	last := (len(all) + per - 1) / per
	from := min((page-1)*per, len(all))
	netcupAnswer(w, 200, "", "", map[string]any{"pagination": map[string]int{"page": page, "perPage": per, "totalEntries": len(all), "lastPage": last}}, all[from:min(from+per, len(all))])
}

func (r *netcupReplica) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if q.Header.Get("Authorization") != "Bearer "+r.token {
		netcupAnswer(w, 400, "authenticationError", "Authentication token is not valid or has expired.", nil, nil)
		return
	}
	parts := strings.Split(strings.TrimPrefix(q.URL.Path, "/v1/domain"), "/")
	if len(parts) == 1 && q.Method == "GET" {
		var all []map[string]any
		for _, z := range r.domains {
			if f := q.URL.Query().Get("fqdn"); f == "" || f == z.name {
				all = append(all, map[string]any{"id": z.id, "fqdn": z.name, "isDnsManaged": z.managed})
			}
		}
		netcupList(w, q, r.page, all)
		return
	}
	i := slices.IndexFunc(r.domains, func(z *netcupReplicaZone) bool { return strconv.Itoa(z.id) == parts[1] })
	if i < 0 || !r.domains[i].managed {
		netcupAnswer(w, 400, "domainError", "The domain cannot be managed.", nil, nil)
		return
	}
	z := r.domains[i]
	switch what := q.Method + " " + strings.Join(parts[2:], "/"); {
	case what == "GET dns/revision":
		netcupList(w, q, r.page, z.revisions)
	case len(parts) == 6 && strings.HasPrefix(what, "GET dns/revision/") && parts[5] == "record":
		for _, v := range z.revisions {
			if v.ID == parts[4] {
				netcupList(w, q, r.page, v.records)
				return
			}
		}
		netcupAnswer(w, 400, "resourceDoesNotExist", "no such revision", nil, nil)
	case what == "POST changeset":
		if r.ahead != nil {
			r.ahead(z)
		}
		status, said := r.changeset(z, q)
		if said != "" {
			netcupAnswer(w, status, "validationError", said, nil, nil)
			return
		}
		netcupAnswer(w, 200, "", "", nil, z.revisions[len(z.revisions)-1])
	default:
		netcupAnswer(w, 404, "resourceDoesNotExist", what, nil, nil)
	}
}

func (r *netcupReplica) changeset(z *netcupReplicaZone, q *http.Request) (int, string) {
	type line struct {
		Name, Type, RData *string
		TTL               *int
	}
	var in struct {
		AutoCommit, Strict *bool
		Create, Delete     []line
	}
	d := json.NewDecoder(q.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil || in.AutoCommit == nil || in.Strict == nil {
		return 400, fmt.Sprintf("body: %v", err)
	}
	now := slices.Clone(z.live())
	find := func(l line) int {
		return slices.IndexFunc(now, func(o netcupReplicaLine) bool {
			return o.Name == *l.Name && o.Type == *l.Type && o.RData == netcupPresent(o.Type, *l.RData)
		})
	}
	for _, l := range slices.Concat(in.Create, in.Delete) {
		if l.Name == nil || l.Type == nil || l.RData == nil || l.TTL == nil || *l.TTL < 1 {
			return 400, "a record needs name, type, rdata and ttl"
		}
		if *l.Name != strings.ToLower(*l.Name) || *l.Type != "TXT" && *l.RData != strings.ToLower(*l.RData) {
			return 422, "small letters only"
		}
		ip, err := netip.ParseAddr(*l.RData)
		if *l.Type == "A" && (err != nil || !ip.Is4()) || *l.Type == "AAAA" && (err != nil || !ip.Is6()) {
			return 422, "rdata is no address"
		}
		r.sent = append(r.sent, fmt.Sprintf("%s %s %s %d", *l.Name, *l.Type, *l.RData, *l.TTL))
	}
	for _, l := range in.Delete {
		i := find(l)
		if i < 0 || now[i].TTL != *l.TTL || now[i].Immutable {
			return 422, "record to delete does not exist"
		}
		now = slices.Delete(now, i, i+1)
	}
	for _, l := range in.Create {
		if find(l) >= 0 {
			return 422, "record exists"
		}
		for _, o := range now {
			if o.Name == *l.Name && (o.Type == "CNAME" || *l.Type == "CNAME") {
				return 422, "a CNAME stands alone"
			}
		}
		now = append(now, netcupReplicaLine{Name: *l.Name, Type: *l.Type, RData: netcupPresent(*l.Type, *l.RData), TTL: *l.TTL})
	}
	if *in.AutoCommit {
		z.commit(now)
	}
	return 200, ""
}

// netcupPresent is how a zone file writes a value.
func netcupPresent(kind, v string) string {
	switch {
	case kind == "TXT" && !strings.HasPrefix(v, `"`):
		return `"` + v + `"`
	case kind == "AAAA":
		return netip.MustParseAddr(v).StringExpanded()
	case kind == "CNAME" && !strings.HasSuffix(v, "."):
		return v + "."
	}
	return v
}

var netcupTrial = namesTrial{kind: netcupKind, good: key{"token": "ncGoodKey1"}, wrong: key{"token": "ncWrongKey1"},
	serve: func(t *testing.T) namesReplica { return newNetcup(t) }}

func TestNetcupNames(t *testing.T) { netcupTrial.run(t) }

func TestNetcupDomains(t *testing.T) {
	b, h := netcupTrial.open(t, netcupTrial.good, nil)
	all, err := b.zones(t.Context())
	if want := []string{"example.net", "example.com", "shop.example.com", "example.org"}; err != nil || !slices.Equal(all, want) {
		t.Errorf("%v %v, want %v", all, err, want)
	}
	// A domain that is still in the old DNS is left alone.
	var told *core.Error
	err = b.add(t.Context(), "old.example", record{Type: "A", Name: "a.old.example", Value: "198.51.100.7", TTL: 300})
	if !errors.As(err, &told) || told.Code != "domain_missing" {
		t.Errorf("%v", err)
	}
	r := h.(*netcupReplica)
	r.mu.Lock()
	r.domains = nil
	r.mu.Unlock()
	if err := b.try(t.Context()); err != nil {
		t.Errorf("a good key without domains: %v", err)
	}
	if all, err := b.zones(t.Context()); err != nil || len(all) > 0 {
		t.Errorf("%v %v", all, err)
	}
}

func TestNetcupSendsOneLine(t *testing.T) {
	b, h := netcupTrial.open(t, netcupTrial.good, nil)
	r, ctx, zone := h.(*netcupReplica), t.Context(), "example.com"
	for _, x := range []record{
		{Type: "A", Name: "www.example.com", Value: "198.51.100.7", TTL: 300}, // beside one that is remembered for longer
		{Type: "A", Name: "*.a.b.example.com", Value: "198.51.100.7", TTL: 300},
		{Type: "TXT", Name: "t.example.com", Value: `say "hi" twice`, TTL: 60},
		{Type: "CNAME", Name: "blog.example.com", Value: "Shop.Example.org", TTL: 300},
		{Type: "AAAA", Name: "six.example.com", Value: "2001:DB8:0::7", TTL: 300},
	} {
		for range 2 { // the second time there is nothing left to do
			if err := b.add(ctx, zone, x); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := b.records(ctx, zone, x.Name); err != nil || !slices.ContainsFunc(got, func(o record) bool { return strings.EqualFold(o.Value, netcupAddress(x.Value)) }) {
			t.Errorf("%s: %+v %v", x.Name, got, err)
		}
		if err := b.drop(ctx, zone, x); err != nil {
			t.Fatal(err)
		}
	}
	one := func(s string) []string { return []string{s, s} } // once to create it, once to delete it
	var want []string
	want = append(want, one("www A 198.51.100.7 7200")...)
	want = append(want, one("*.a.b A 198.51.100.7 300")...)
	want = append(want, one(`t TXT "say \"hi\" twice" 60`)...)
	want = append(want, one("blog CNAME shop.example.org. 300")...)
	want = append(want, "six AAAA 2001:db8::7 300", "six AAAA 2001:0db8:0000:0000:0000:0000:0000:0007 300")
	if !slices.Equal(r.sent, want) {
		t.Errorf("sent\n%s\nwant\n%s", strings.Join(r.sent, "\n"), strings.Join(want, "\n"))
	}
	if got := r.lines(zone); len(got) != len(before) {
		t.Errorf("%v", got)
	}
}

// When two do the same at once, the slower one is refused and still has what it wanted.
func TestNetcupTwoAtOnce(t *testing.T) {
	b, h := netcupTrial.open(t, netcupTrial.good, nil)
	r, ctx := h.(*netcupReplica), t.Context()
	x := record{Type: "A", Name: "shop.example.com", Value: "198.51.100.7", TTL: 300}
	r.ahead = func(z *netcupReplicaZone) {
		z.commit(append(slices.Clone(z.live()), netcupReplicaLine{Name: "shop", Type: "A", RData: x.Value, TTL: 300}))
	}
	if err := b.add(ctx, "example.com", x); err != nil {
		t.Errorf("add: %v", err)
	}
	r.ahead = func(z *netcupReplicaZone) { z.commit(z.live()[:len(z.live())-1]) }
	if err := b.drop(ctx, "example.com", x); err != nil {
		t.Errorf("drop: %v", err)
	}
	// A refusal that has another reason is told.
	r.ahead = nil
	err := b.add(ctx, "example.com", record{Type: "CNAME", Name: "www.example.com", Value: "example.org", TTL: 300})
	var told *core.Error
	if !errors.As(err, &told) || told.Code != "company_refused" || !strings.Contains(told.Error(), "stands alone") {
		t.Errorf("%v", err)
	}
}

func TestNetcupWithoutRecordsInUse(t *testing.T) {
	b, h := netcupTrial.open(t, netcupTrial.good, nil)
	z := h.(*netcupReplica).zone("example.com")
	z.revisions = z.revisions[2:] // only the one that nobody finished
	err := b.add(t.Context(), "example.com", record{Type: "A", Name: "a.example.com", Value: "198.51.100.7", TTL: 300})
	var told *core.Error
	if !errors.As(err, &told) || told.Code != "domain_not_ready" || len(z.revisions) != 1 {
		t.Errorf("%v", err)
	}
}

// A name there is always meant inside the domain: who typed the whole name got shop.example.com.example.com, and that
// is another record than shop.example.com.
func TestNetcupWholeNameInsideTheDomain(t *testing.T) {
	b, h := netcupTrial.open(t, netcupTrial.good, nil)
	r, ctx, zone := h.(*netcupReplica), t.Context(), "example.com"
	z := r.zone(zone)
	z.commit(append(slices.Clone(z.live()), netcupReplicaLine{Name: "example.com", Type: "A", RData: "198.51.100.7", TTL: 300},
		netcupReplicaLine{Name: "shop.example.com", Type: "A", RData: "198.51.100.7", TTL: 300}))
	others := r.lines(zone)
	for _, name := range []string{"example.com", "shop.example.com"} {
		x := record{Type: "A", Name: name, Value: "198.51.100.7", TTL: 300}
		if err := b.drop(ctx, zone, x); err != nil {
			t.Fatal(err)
		}
		if got := r.lines(zone); !slices.Equal(got, others) {
			t.Fatalf("%s: a record of somebody else is gone: %v", name, got)
		}
		if err := b.add(ctx, zone, x); err != nil {
			t.Fatal(err)
		}
		if got := r.lines(zone); len(got) != len(others)+1 {
			t.Errorf("%s was not made: %v", name, got)
		}
		if err := b.drop(ctx, zone, x); err != nil {
			t.Fatal(err)
		}
	}
}

// The description names no page for the list of records. When netcup shows the first one again and again, a record must
// not count as gone.
func TestNetcupHalfAList(t *testing.T) {
	b, h := netcupTrial.open(t, netcupTrial.good, func(real http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			if strings.HasSuffix(q.URL.Path, "/record") {
				q.URL.RawQuery = ""
			}
			real.ServeHTTP(w, q)
		})
	})
	err := b.drop(t.Context(), "example.com", record{Type: "A", Name: "www.example.com", Value: "203.0.113.9"})
	var told *core.Error
	if !errors.As(err, &told) || told.Code != "list_incomplete" || len(h.lines("example.com")) != len(before) {
		t.Errorf("%v", err)
	}
}
