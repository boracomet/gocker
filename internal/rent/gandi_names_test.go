package rent

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// gandiFake answers as https://api.gandi.net/docs/livedns/ and /docs/organization/ say.
type gandiFake struct {
	sync.Mutex
	domains map[string][]string // by organization, "" = the person's own
	sets    map[string][]gandiFakeSet
	locked  string // a domain the token may only read
	alone   bool   // the token may not list organizations
	empty   bool   // a name without records is an empty list and not a 404
	onRead  func() // runs once, after a name was read
	sent    []string
}

type gandiFakeSet struct {
	Name   string   `json:"rrset_name"`
	Type   string   `json:"rrset_type"`
	Values []string `json:"rrset_values"`
	TTL    int      `json:"rrset_ttl,omitempty"`
}

func gandiNew() *gandiFake {
	return &gandiFake{
		domains: map[string][]string{"": {"example.com", "example.org"}},
		sets: map[string][]gandiFakeSet{"example.org": nil, "example.com": {
			{"@", "MX", []string{"10 mail.example.com."}, 10800},
			{"@", "TXT", []string{`"v=spf1 mx -all"`}, 10800},
			{"www", "A", []string{"203.0.113.9"}, 1800},
		}},
	}
}

func (f *gandiFake) lines(zone string) (all []string) {
	f.Lock()
	defer f.Unlock()
	for _, s := range f.sets[zone] {
		for _, v := range s.Values {
			name := strings.TrimPrefix(s.Name+"."+zone, "@.")
			all = append(all, name+" "+s.Type+" "+strings.TrimSuffix(strings.Trim(v, `"`), "."))
		}
	}
	return all
}

var gandiFakeValue = regexp.MustCompile(`^[\x20-\x7E]+$`)

func gandiFakeWrong(name, kind string, ttl *int, values []string) string {
	if ttl != nil && (*ttl < 300 || *ttl > 2592000) {
		return "rrset_ttl must be between 300 and 2592000"
	}
	for _, v := range values {
		switch {
		case !gandiFakeValue.MatchString(v) || len(v) > 16384:
			return "wrong value"
		case kind == "CNAME" && !strings.HasSuffix(v, "."):
			return "the final dot is missing"
		case kind == "TXT" && (v[0] != '"' || slices.ContainsFunc(strings.Split(v, `" "`), func(p string) bool { return len(strings.Trim(p, `"`)) > 255 })):
			return "wrong text"
		}
	}
	if kind == "CNAME" && (name == "@" || len(values) > 1) {
		return "wrong alias"
	}
	return ""
}

func (f *gandiFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.Lock()
	defer f.Unlock()
	say := func(status int, out any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(out)
	}
	no := func(status int, said string) {
		say(status, map[string]any{"cause": http.StatusText(status), "code": status, "message": said, "object": "LocalizedHTTPException"})
	}
	if r.Header.Get("Authorization") != "Bearer pat_good" {
		no(403, "The bearer token has expired, has not enough permissions or does not exist")
		return
	}
	q := r.URL.Query()
	if r.URL.Path == "/v5/organization/organizations" {
		if f.alone {
			no(403, "Access denied")
			return
		}
		all := []map[string]string{}
		for id := range f.domains {
			if id != "" {
				all = append(all, map[string]string{"id": id, "name": "org " + id})
			}
		}
		say(200, all)
		return
	}
	if r.URL.Path == "/v5/livedns/domains" {
		if q.Get("sharing_id") == "closed" {
			no(403, "Access denied")
			return
		}
		page, _ := strconv.Atoi(q.Get("page"))
		n, _ := strconv.Atoi(q.Get("per_page"))
		all, out := f.domains[q.Get("sharing_id")], []map[string]string{}
		from := min((max(page, 1)-1)*n, len(all))
		for _, z := range all[from:min(from+n, len(all))] {
			out = append(out, map[string]string{"fqdn": z})
		}
		say(200, out)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v5/livedns/domains/"), "/")
	sets, known := f.sets[parts[0]]
	if len(parts) < 3 || parts[1] != "records" || !known {
		no(404, "The resource could not be found")
		return
	}
	zone, name := parts[0], parts[2]
	if r.Method == http.MethodGet && len(parts) == 3 {
		out := []gandiFakeSet{}
		for _, s := range sets {
			if s.Name == name {
				out = append(out, s)
			}
		}
		if len(out) == 0 && !f.empty {
			no(404, "Can't find the DNS records")
		} else {
			say(200, out)
		}
		if then := f.onRead; then != nil {
			f.onRead = nil
			then()
		}
		return
	}
	if len(parts) != 4 {
		no(405, "not used here")
		return
	}
	f.sent = append(f.sent, r.Method)
	kind := parts[3]
	i := slices.IndexFunc(sets, func(s gandiFakeSet) bool { return s.Name == name && s.Type == kind })
	if zone == f.locked {
		no(403, "Access denied")
		return
	}
	var in struct {
		Values []string `json:"rrset_values"`
		Add    []string `json:"add_rrset_values"`
		Remove []string `json:"remove_rrset_values"`
		TTL    *int     `json:"rrset_ttl"`
	}
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		no(400, err.Error())
		return
	}
	// Nobody says that a change without a TTL keeps the one that is there, so here it does not.
	set := gandiFakeSet{Name: name, Type: kind, Values: in.Values, TTL: 10800}
	switch {
	case r.Method == http.MethodPost && i >= 0:
		no(409, "A record with that name / type pair already exists")
		return
	case r.Method == http.MethodPatch && i < 0:
		no(404, "Can't find the DNS record")
		return
	case r.Method == http.MethodPatch:
		for _, v := range append(slices.Clone(sets[i].Values), in.Add...) {
			if !slices.Contains(in.Remove, v) {
				set.Values = append(set.Values, v)
			}
		}
	case r.Method != http.MethodPost:
		no(405, "not used here")
		return
	}
	if said := gandiFakeWrong(name, kind, in.TTL, set.Values); said != "" {
		no(400, said)
		return
	}
	if in.TTL != nil {
		set.TTL = *in.TTL
	}
	switch {
	case i < 0:
		f.sets[zone] = append(sets, set)
		say(201, map[string]string{"message": "DNS Record Created"})
	case len(set.Values) == 0:
		f.sets[zone] = slices.Delete(sets, i, i+1)
		w.WriteHeader(204)
	default:
		sets[i] = set
		say(200, set)
	}
}

func gandiTrial(f func() *gandiFake) namesTrial {
	return namesTrial{kind: gandiKind, good: key{"token": " pat_good\n"}, wrong: key{"token": "pat_wrong"},
		serve: func(*testing.T) namesReplica { return f() }}
}

func TestGandiNames(t *testing.T) {
	gandiTrial(gandiNew).run(t)
	t.Run("EmptyList", gandiTrial(func() *gandiFake { f := gandiNew(); f.empty = true; return f }).run)
}

func gandiOpen(t *testing.T) (book, *gandiFake) {
	t.Helper()
	f := gandiNew()
	b, _ := gandiTrial(func() *gandiFake { return f }).open(t, key{"token": "pat_good"}, nil)
	return b, f
}

func gandiCode(err error) string {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Code
	}
	return fmt.Sprint(err)
}

func TestGandiZones(t *testing.T) {
	b, f := gandiOpen(t)
	for i := range 230 {
		f.domains["firm"] = append(f.domains["firm"], fmt.Sprintf("d%d.example", i))
	}
	f.domains["firm"] = append(f.domains["firm"], "example.com", "shop.example.com")
	f.domains["closed"] = []string{"secret.example"}
	all, err := b.zones(t.Context())
	if err != nil || len(all) != 2+230+1 || !slices.Contains(all, "d229.example") || !slices.Contains(all, "shop.example.com") {
		t.Errorf("%d %v", len(all), err)
	}
	f.alone = true
	if all, err := b.zones(t.Context()); err != nil || !slices.Equal(all, []string{"example.com", "example.org"}) {
		t.Errorf("%v %v", all, err)
	}
}

func TestGandiKeepsOthers(t *testing.T) {
	b, f := gandiOpen(t)
	ctx := t.Context()
	f.sets["shop.example.com"] = nil
	f.sets["example.com"] = append(f.sets["example.com"],
		gandiFakeSet{"a.b", "AAAA", []string{"2001:DB8:0:0::1", "2001:db8::2"}, 7200},
		gandiFakeSet{"x", "TXT", []string{`"first " "half"`, `"say \"hi\""`}, 7200})
	was := slices.Clone(f.sets["example.com"])
	six := record{Type: "AAAA", Name: "a.b.example.com", Value: "2001:db8::7", TTL: 60}
	text := record{Type: "TXT", Name: "X.example.com", Value: strings.Repeat("k", 300) + `"`, TTL: 60}
	for _, r := range []record{six, text} {
		for range 2 { // the second time it is there already
			if err := b.add(ctx, "example.com", r); err != nil {
				t.Fatal(err)
			}
		}
		got, err := b.records(ctx, "example.com", r.Name)
		if err != nil || len(got) != 3 || !got[2].same(r) || got[2].TTL != 7200 {
			t.Errorf("%+v %v", got, err)
		}
		if err := b.drop(ctx, "example.com", r); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(f.sent, []string{"PATCH", "PATCH", "PATCH", "PATCH"}) {
		t.Error(f.sent)
	}
	if fmt.Sprint(f.sets["example.com"]) != fmt.Sprint(was) {
		t.Errorf("there stands\n%v\nwant\n%v", f.sets["example.com"], was)
	}
	// The same address and the same text in another spelling go alone.
	for _, r := range []record{{Type: "AAAA", Name: "a.b.example.com", Value: "2001:db8::1"}, {Type: "TXT", Name: "x.example.com", Value: "first half"}} {
		if err := b.drop(ctx, "example.com", r); err != nil {
			t.Fatal(err)
		}
		if got, err := b.records(ctx, "example.com", r.Name); err != nil || len(got) != 1 {
			t.Errorf("%+v %v", got, err)
		}
	}
	// A domain inside of a domain has names of its own.
	deep := record{Type: "TXT", Name: "_acme-challenge.a.shop.example.com", Value: "v", TTL: 60}
	if err := b.add(ctx, "shop.example.com", deep); err != nil {
		t.Fatal(err)
	}
	if got := f.sets["shop.example.com"]; len(got) != 1 || got[0].Name != "_acme-challenge.a" || got[0].TTL != 300 {
		t.Error(got)
	}
}

// Somebody else makes or deletes the same set between our question and our change.
func TestGandiSomebodyFaster(t *testing.T) {
	b, f := gandiOpen(t)
	r := record{Type: "TXT", Name: "_acme-challenge.example.com", Value: "ours", TTL: 60}
	theirs := gandiFakeSet{"_acme-challenge", "TXT", []string{`"theirs"`}, 600}
	f.onRead = func() { f.sets["example.com"] = append(f.sets["example.com"], theirs) }
	if err := b.add(t.Context(), "example.com", r); err != nil {
		t.Fatal(err)
	}
	if got, err := b.records(t.Context(), "example.com", r.Name); err != nil || len(got) != 2 || got[0].Value != "theirs" || got[0].TTL != 600 {
		t.Errorf("%+v %v", got, err)
	}
	gone := func() { f.sets["example.com"] = f.sets["example.com"][:3] }
	f.onRead = gone
	if err := b.drop(t.Context(), "example.com", r); err != nil {
		t.Error(err)
	}
	f.sets["example.com"] = append(f.sets["example.com"], theirs)
	f.onRead = gone
	if err := b.add(t.Context(), "example.com", r); err != nil {
		t.Error(err)
	}
	if got := f.lines("example.com"); len(got) != 4 || got[3] != r.Name+" TXT ours" {
		t.Error(got)
	}
	// One proof ends and another begins while ours is written.
	gone()
	f.sets["example.com"] = append(f.sets["example.com"], theirs)
	f.onRead = func() {
		gone()
		f.onRead = func() { f.sets["example.com"] = append(f.sets["example.com"], theirs) }
	}
	if err := b.add(t.Context(), "example.com", r); err != nil {
		t.Error(err)
	}
	if got := f.lines("example.com"); len(got) != 5 {
		t.Error(got)
	}
}

func TestGandiRefusals(t *testing.T) {
	b, f := gandiOpen(t)
	ctx := t.Context()
	f.sets["example.com"] = append(f.sets["example.com"], gandiFakeSet{"blog", "CNAME", []string{"pages.example.net."}, 300}, gandiFakeSet{"in", "CNAME", []string{"www"}, 300})
	f.sets["example.org"] = []gandiFakeSet{{"@", "ALIAS", []string{"pages.example.net."}, 300}}
	was := fmt.Sprint(f.sets)
	for _, r := range []record{
		{Type: "CNAME", Name: "blog.example.com", Value: "shop.example.com"},
		{Type: "A", Name: "blog.example.com", Value: "192.0.2.1"},
		{Type: "CNAME", Name: "example.com", Value: "shop.example.net"}, // mail would stop
		{Type: "A", Name: "example.org", Value: "192.0.2.1"},
		{Type: "AAAA", Name: "example.org", Value: "2001:db8::7"},
	} {
		if got := gandiCode(b.add(ctx, r.Name[strings.Index(r.Name, "example."):], r)); got != "record_exists" {
			t.Errorf("%+v: %s", r, got)
		}
	}
	for _, r := range []record{{Type: "CNAME", Name: "blog.example.com", Value: "Pages.example.net"}, {Type: "CNAME", Name: "in.example.com", Value: "www.example.com"}} {
		if err := b.add(ctx, "example.com", r); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	a := record{Type: "A", Name: "new.example.org", Value: "192.0.2.1"}
	f.locked = "example.org"
	if got := gandiCode(b.add(ctx, "example.org", a)); got != "key_rights" {
		t.Error(got)
	}
	if got := gandiCode(b.add(ctx, "example.info", record{Type: "A", Name: "example.info", Value: "192.0.2.1"})); got != "company_refused" {
		t.Error(got)
	}
	if now := fmt.Sprint(f.sets); now != was {
		t.Errorf("there stands\n%s\nwant\n%s", now, was)
	}
}
