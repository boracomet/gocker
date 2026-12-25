package rent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// digitaloceanNamesCopy answers as docs.digitalocean.com/reference/api/reference/domain-records and the published
// OpenAPI say. The token decides which scopes a request has.
type digitaloceanNamesCopy struct {
	mu    sync.Mutex
	last  int64
	order []string
	zone  map[string][]digitaloceanNamesLine
	small bool // lists texts in small letters, as in gist.github.com/jokester/e1152fd90ace2f71d767af1d96d802dc
}

type digitaloceanNamesLine struct {
	ID       int64  `json:"id"`
	Type     string `json:"type"`
	Name     string `json:"name"`
	Data     string `json:"data"`
	Priority *int   `json:"priority"`
	TTL      int    `json:"ttl"`
}

var digitaloceanNamesScopes = map[string]string{
	"dop_v1_good": "read update", "dop_v1_read": "read", "dop_v1_nodelete": "read create", "dop_v1_other": "",
}

func newDigitaloceanNamesCopy() *digitaloceanNamesCopy {
	s := &digitaloceanNamesCopy{last: 28448428, order: []string{"example.com", "example.org"}, zone: map[string][]digitaloceanNamesLine{}}
	ten := 10
	for _, z := range s.order {
		s.put(z, digitaloceanNamesLine{Type: "SOA", Name: "@", Data: "1800", TTL: 1800})
		s.put(z, digitaloceanNamesLine{Type: "NS", Name: "@", Data: "ns1.digitalocean.com", TTL: 1800})
	}
	s.put("example.com", digitaloceanNamesLine{Type: "MX", Name: "@", Data: "mail.example.com", Priority: &ten, TTL: 3600})
	s.put("example.com", digitaloceanNamesLine{Type: "TXT", Name: "@", Data: "v=spf1 mx -all", TTL: 3600})
	s.put("example.com", digitaloceanNamesLine{Type: "A", Name: "www", Data: "203.0.113.9", TTL: 3600})
	return s
}

func (s *digitaloceanNamesCopy) put(zone string, l digitaloceanNamesLine) digitaloceanNamesLine {
	s.last++
	l.ID = s.last
	s.zone[zone] = append(s.zone[zone], l)
	return l
}

func (s *digitaloceanNamesCopy) lines(zone string) (out []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.zone[zone] {
		if l.Type == "NS" || l.Type == "SOA" {
			continue
		}
		value := l.Data
		if l.Priority != nil {
			value = fmt.Sprintf("%d %s", *l.Priority, value)
		}
		out = append(out, digitaloceanNamesFull(zone, l.Name)+" "+l.Type+" "+value)
	}
	return out
}

func digitaloceanNamesFull(zone, name string) string {
	if name == "@" {
		return zone
	}
	return name + "." + zone
}

func (s *digitaloceanNamesCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	say := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	no := func(status int, id, message string) { say(status, map[string]string{"id": id, "message": message}) }
	scopes, known := digitaloceanNamesScopes[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
	if !known {
		no(401, "unauthorized", "Unable to authenticate you.")
		return
	}
	need := map[string][]string{"GET": {"read"}, "POST": {"create", "update"}, "DELETE": {"delete", "update"}}[r.Method]
	if !slices.ContainsFunc(need, func(n string) bool { return slices.Contains(strings.Fields(scopes), n) }) {
		no(403, "forbidden", "You are not authorized to perform this operation")
		return
	}
	part := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(part) == 1 && r.Method == "GET" {
		var all []any
		for _, z := range s.order {
			all = append(all, map[string]any{"name": z, "ttl": 1800, "zone_file": nil})
		}
		say(200, digitaloceanNamesPageOf(r, "domains", all))
		return
	}
	if len(part) < 3 || part[2] != "records" || s.zone[part[1]] == nil {
		no(404, "not_found", "The resource you requested could not be found.")
		return
	}
	zone := part[1]
	switch r.Method {
	case "GET":
		all := []any{}
		for _, l := range s.zone[zone] {
			if name := r.URL.Query().Get("name"); name == "" || name == digitaloceanNamesFull(zone, l.Name) {
				if s.small && l.Type == "TXT" {
					l.Data = strings.ToLower(l.Data)
				}
				all = append(all, l)
			}
		}
		say(200, digitaloceanNamesPageOf(r, "domain_records", all))
	case "POST":
		var l digitaloceanNamesLine
		_ = json.NewDecoder(r.Body).Decode(&l)
		switch {
		case !slices.Contains([]string{"A", "AAAA", "CAA", "CNAME", "MX", "NS", "SRV", "TXT"}, l.Type):
			no(422, "unprocessable_entity", "Type is not included in the list")
		case l.Name == "" || l.Data == "":
			no(422, "unprocessable_entity", "Name and data can't be blank")
		case l.Type == "CNAME" && !strings.HasSuffix(l.Data, "."):
			no(422, "unprocessable_entity", "Data needs to end with a dot (.)")
		case l.TTL < 30:
			no(422, "unprocessable_entity", "Ttl must be at least 30")
		default:
			if l.Type == "CNAME" {
				l.Data = strings.TrimSuffix(l.Data, ".")
			}
			say(201, map[string]any{"domain_record": s.put(zone, l)})
		}
	case "DELETE":
		i := slices.IndexFunc(s.zone[zone], func(l digitaloceanNamesLine) bool { return strconv.FormatInt(l.ID, 10) == part[3] })
		if i < 0 {
			no(404, "not_found", "The resource you requested could not be found.")
			return
		}
		s.zone[zone] = slices.Delete(s.zone[zone], i, i+1)
		w.WriteHeader(204)
	}
}

func digitaloceanNamesPageOf(r *http.Request, field string, all []any) map[string]any {
	number := func(name string, usual int) int {
		if n, err := strconv.Atoi(r.URL.Query().Get(name)); err == nil {
			return n
		}
		return usual
	}
	size, page := min(number("per_page", 20), 200), number("page", 1)
	from, to := min((page-1)*size, len(all)), min(page*size, len(all))
	pages := map[string]string{}
	if to < len(all) {
		pages["next"] = fmt.Sprintf("https://api.digitalocean.com/v2/%s?page=%d", field, page+1)
	}
	return map[string]any{field: all[from:to], "links": map[string]any{"pages": pages}, "meta": map[string]int{"total": len(all)}}
}

func digitaloceanNamesTrial(s *digitaloceanNamesCopy) namesTrial {
	return namesTrial{
		kind: &kind{ID: "digitalocean", Name: "DigitalOcean", names: digitaloceanNames, Steps: digitaloceanNamesSteps, Note: digitaloceanNamesNote,
			Fields: []Field{{ID: "token", Secret: true}}},
		good: key{"token": "dop_v1_good"}, wrong: key{"token": "dop_v1_wrong"},
		serve: func(*testing.T) namesReplica {
			if s != nil {
				return s
			}
			return newDigitaloceanNamesCopy()
		},
	}
}

func TestDigitaloceanNames(t *testing.T) { digitaloceanNamesTrial(nil).run(t) }

func TestDigitaloceanNamesRights(t *testing.T) {
	for _, empty := range []bool{false, true} {
		for token, want := range map[string]string{"dop_v1_good": "", "dop_v1_read": "key_rights", "dop_v1_nodelete": "key_rights", "dop_v1_other": "key_rights"} {
			s := newDigitaloceanNamesCopy()
			if empty {
				s.order, s.zone = nil, map[string][]digitaloceanNamesLine{}
			}
			was := s.lines("example.com")
			b, _ := digitaloceanNamesTrial(s).open(t, key{"token": token}, nil)
			err, code := b.try(t.Context()), ""
			var told *core.Error
			if errors.As(err, &told) {
				code = told.Code
			}
			if code != want || (err == nil) != (want == "") {
				t.Errorf("%s, no domains %v: %v, want %q", token, empty, err, want)
			}
			if !slices.Equal(was, s.lines("example.com")) {
				t.Errorf("%s changed something", token)
			}
		}
	}
}

func TestDigitaloceanNamesPages(t *testing.T) {
	s := newDigitaloceanNamesCopy()
	for i := range 450 {
		s.order = append(s.order, fmt.Sprintf("d%d.example", i))
		s.put("example.com", digitaloceanNamesLine{Type: "A", Name: fmt.Sprintf("h%d", i), Data: "203.0.113.1", TTL: 60})
	}
	s.put("example.com", digitaloceanNamesLine{Type: "A", Name: "*", Data: "203.0.113.2", TTL: 60})
	b, _ := digitaloceanNamesTrial(s).open(t, key{"token": "dop_v1_good"}, nil)
	if all, err := b.zones(t.Context()); err != nil || len(all) != 452 || all[451] != "d449.example" {
		t.Errorf("%d domains, %v", len(all), err)
	}
	if got, err := b.records(t.Context(), "example.com", "*.example.com"); err != nil || len(got) != 1 || got[0].Value != "203.0.113.2" {
		t.Errorf("%+v %v", got, err)
	}
}

func TestDigitaloceanNamesOfOthers(t *testing.T) {
	s := newDigitaloceanNamesCopy()
	s.order = append(s.order, "shop.example.com")
	s.put("shop.example.com", digitaloceanNamesLine{Type: "A", Name: "@", Data: "203.0.113.5", TTL: 60})
	doubled := s.put("example.com", digitaloceanNamesLine{Type: "A", Name: "www.example.com", Data: "203.0.113.9", TTL: 60})
	s.put("example.com", digitaloceanNamesLine{Type: "CNAME", Name: "home", Data: "@", TTL: 60})
	b, _ := digitaloceanNamesTrial(s).open(t, key{"token": "dop_v1_good"}, nil)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if got, err := b.records(ctx, "example.com", "home.example.com"); err != nil || len(got) != 1 || got[0].Value != "example.com" {
		t.Errorf("an alias of the domain itself: %+v %v", got, err)
	}

	// Only the www of the trial goes, not the name that somebody wrote with the domain twice.
	must(b.drop(ctx, "example.com", record{Type: "A", Name: "www.example.com", Value: "203.0.113.9"}))
	if all := s.lines("example.com"); slices.Contains(all, "www.example.com A 203.0.113.9") || !slices.Contains(all, "www.example.com.example.com A 203.0.113.9") {
		t.Errorf("%v (kept %d)", all, doubled.ID)
	}

	// The same name can stand in both domains. Only the one that was named changes.
	deep := record{Type: "A", Name: "a.b.shop.example.com", Value: "198.51.100.7", TTL: 1}
	must(b.add(ctx, "shop.example.com", deep))
	must(b.add(ctx, "example.com", deep))
	must(b.drop(ctx, "example.com", deep))
	if got, err := b.records(ctx, "shop.example.com", deep.Name); err != nil || len(got) != 1 || got[0].TTL != 30 {
		t.Errorf("%+v %v", got, err)
	}

	// Somebody gave our record another value after we read it.
	got, err := b.records(ctx, "shop.example.com", deep.Name)
	must(err)
	s.mu.Lock()
	z := s.zone["shop.example.com"]
	z[len(z)-1].Data = "203.0.113.77"
	s.mu.Unlock()
	must(b.drop(ctx, "shop.example.com", got[0]))
	if !slices.Contains(s.lines("shop.example.com"), "a.b.shop.example.com A 203.0.113.77") {
		t.Error("a record that is no longer ours was deleted")
	}

	// A domain that left the account.
	must(b.drop(ctx, "gone.example", record{Type: "A", Name: "gone.example", Value: "198.51.100.7"}))
	var told *core.Error
	if err := b.add(ctx, "gone.example", record{Type: "A", Name: "gone.example", Value: "198.51.100.7"}); !errors.As(err, &told) || told.Code != "zone_gone" {
		t.Errorf("%v", err)
	}
}

func TestDigitaloceanNamesSmallLetters(t *testing.T) {
	const name = "_acme-challenge.example.com"
	for _, small := range []bool{true, false} {
		s := newDigitaloceanNamesCopy()
		s.small = small
		b, _ := digitaloceanNamesTrial(s).open(t, key{"token": "dop_v1_good"}, nil)
		do := func(ask func(context.Context, string, record) error, name, value string) {
			t.Helper()
			if err := ask(t.Context(), "example.com", record{Type: "TXT", Name: name, Value: value}); err != nil {
				t.Fatal(err)
			}
		}
		do(b.add, name, "b7q_-lm2")
		do(b.add, name, "Kx3-9_aZ")
		do(b.drop, name, "Kx3-9_aZ")
		do(b.drop, "example.com", "V=SPF1 mx -all") // not a text of ours
		if got, want := s.lines("example.com"), append(slices.Clone(before), name+" TXT b7q_-lm2"); !slices.Equal(got, want) {
			t.Errorf("small letters %v: %v, want %v", small, got, want)
		}
	}
}

func TestDigitaloceanNamesInCapitals(t *testing.T) {
	s := newDigitaloceanNamesCopy()
	b, _ := digitaloceanNamesTrial(s).open(t, key{"token": "dop_v1_good"}, nil)
	r := record{Type: "A", Name: "Shop.Example.com", Value: "198.51.100.7"}
	if err := b.add(t.Context(), "example.com", r); err != nil || !slices.Contains(s.lines("example.com"), "shop.example.com A 198.51.100.7") {
		t.Errorf("%v %v", s.lines("example.com"), err)
	}
	if err := b.drop(t.Context(), "example.com", r); err != nil || !slices.Equal(s.lines("example.com"), before) {
		t.Errorf("%v %v", s.lines("example.com"), err)
	}
}
