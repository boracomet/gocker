package rent

import (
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

// vultrNamesReplica answers as https://www.vultr.com/api/#tag/dns describes it. How it refuses texts comes from public
// reports of people who used the API; its words for other refusals are ours.
type vultrNamesReplica struct {
	mu     sync.Mutex
	marks  bool // a text comes back with its quotation marks
	refuse int  // this status and these words instead of an answer
	said   string
	n      int
	zones  []string
	in     map[string][]map[string]any
	gone   func() // runs once, right before something is deleted
}

func newVultrNames() *vultrNamesReplica {
	v := &vultrNamesReplica{zones: []string{"example.com", "example.org"}, in: map[string][]map[string]any{}}
	v.put("example.com", "", "MX", "mail.example.com", 10)
	v.put("example.com", "", "TXT", "v=spf1 mx -all", 0)
	v.put("example.com", "www", "A", "203.0.113.9", 0)
	return v
}

func (v *vultrNamesReplica) put(zone, name, kind, data string, priority int) map[string]any {
	v.n++
	r := map[string]any{"id": fmt.Sprintf("cb676a46-66fd-4dfb-b839-%012d", v.n), "type": kind, "name": name, "data": data, "priority": priority, "ttl": 300}
	v.in[zone] = append(v.in[zone], r)
	return r
}

func (v *vultrNamesReplica) lines(zone string) (out []string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, r := range v.in[zone] {
		name, data := zone, r["data"].(string)
		if s := r["name"].(string); s != "" {
			name = s + "." + zone
		}
		if r["type"] == "MX" {
			data = fmt.Sprint(r["priority"], " ", data)
		}
		out = append(out, fmt.Sprintf("%s %s %s", name, r["type"], data))
	}
	return out
}

func (v *vultrNamesReplica) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	defer v.mu.Unlock()
	say := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	no := func(status int, said string) { say(status, map[string]any{"error": said, "status": status}) }
	if r.Header.Get("Authorization") != "Bearer good-token" {
		no(401, "Invalid API token.")
		return
	}
	if v.refuse != 0 {
		no(v.refuse, v.said)
		return
	}
	// list cuts a page of two out of everything, however many were asked for.
	list := func(name string, all []map[string]any) {
		if n, err := strconv.Atoi(r.URL.Query().Get("per_page")); err != nil || n < 1 || n > 500 {
			no(400, "Invalid per_page")
			return
		}
		from := 0
		if c := r.URL.Query().Get("cursor"); c != "" {
			from, _ = strconv.Atoi(strings.TrimPrefix(c, "next__"))
		}
		to, next := min(from+2, len(all)), ""
		if to < len(all) {
			next = fmt.Sprint("next__", to)
		}
		say(200, map[string]any{name: all[from:to], "meta": map[string]any{"total": len(all), "links": map[string]any{"next": next, "prev": ""}}})
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) == 1 && parts[0] == "domains" && r.Method == "GET" {
		all := []map[string]any{}
		for _, z := range v.zones {
			all = append(all, map[string]any{"domain": z, "date_created": "2026-10-10T01:56:20+00:00", "dns_sec": "disabled"})
		}
		list("domains", all)
		return
	}
	if len(parts) < 3 || parts[0] != "domains" || parts[2] != "records" || !slices.Contains(v.zones, parts[1]) {
		no(404, "Not found")
		return
	}
	zone := parts[1]
	switch {
	case r.Method == "GET" && len(parts) == 3:
		all := []map[string]any{}
		for _, x := range v.in[zone] {
			c := map[string]any{}
			for k, s := range x {
				c[k] = s
			}
			if v.marks && c["type"] == "TXT" {
				c["data"] = strconv.Quote(c["data"].(string))
			}
			all = append(all, c)
		}
		list("records", all)
	case r.Method == "POST" && len(parts) == 3:
		var in struct {
			Name, Type, Data *string
			TTL              int
			Priority         int
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.Name == nil || in.Type == nil || in.Data == nil {
			no(400, "name, type and data are required")
			return
		}
		if !slices.Contains([]string{"A", "AAAA", "CNAME", "NS", "MX", "SRV", "TXT", "CAA", "SSHFP"}, *in.Type) {
			no(400, "Invalid type")
			return
		}
		data := *in.Data
		if *in.Type == "TXT" {
			if len(data) < 2 || data[0] != '"' || data[len(data)-1] != '"' {
				no(400, "Unable to add record: Record data must be enclosed in quotes")
				return
			}
			if data = data[1 : len(data)-1]; strings.Contains(data, `"`) {
				no(400, "Unable to add record: Quotes may only appear at the beginning and end of the data")
				return
			}
		}
		made := v.put(zone, *in.Name, *in.Type, data, in.Priority)
		if in.TTL != 0 {
			made["ttl"] = in.TTL
		}
		say(201, map[string]any{"record": made})
	case r.Method == "DELETE" && len(parts) == 4:
		if v.gone != nil {
			v.gone()
			v.gone = nil
		}
		at := slices.IndexFunc(v.in[zone], func(x map[string]any) bool { return x["id"] == parts[3] })
		if at < 0 {
			no(404, "Invalid record")
			return
		}
		v.in[zone] = slices.Delete(v.in[zone], at, at+1)
		w.WriteHeader(204)
	default:
		no(405, "Method not allowed")
	}
}

func vultrNamesTrial(v *vultrNamesReplica) namesTrial {
	return namesTrial{
		kind:  &kind{ID: "vultr", Name: "Vultr", Fields: []Field{{ID: "token", Secret: true}}, names: vultrNames},
		good:  key{"token": " good-token\n"},
		wrong: key{"token": "wrong-token"},
		serve: func(*testing.T) namesReplica {
			if v != nil {
				return v
			}
			return newVultrNames()
		},
	}
}

func TestVultrNames(t *testing.T) {
	vultrNamesTrial(nil).run(t)
	t.Run("TextsWithMarks", func(t *testing.T) {
		x := vultrNamesTrial(nil)
		x.serve = func(*testing.T) namesReplica { v := newVultrNames(); v.marks = true; return v }
		x.run(t)
	})
}

func TestVultrNamesManyPages(t *testing.T) {
	v := newVultrNames()
	v.zones = append(v.zones, "shop.example.com", "example.net", "example.info")
	v.put("shop.example.com", "", "A", "203.0.113.20", 0)
	for i := range 7 {
		v.put("example.com", fmt.Sprint("host", i), "A", "203.0.113.30", 0)
	}
	v.put("example.com", "a.b.c", "A", "203.0.113.40", 0)
	x := vultrNamesTrial(v)
	b, _ := x.open(t, x.good, nil)
	all, err := b.zones(t.Context())
	if err != nil || !slices.Equal(all, v.zones) {
		t.Errorf("%v %v", all, err)
	}
	got, err := b.records(t.Context(), "example.com", "a.b.c.example.com")
	if err != nil || len(got) != 1 || got[0].Value != "203.0.113.40" || got[0].TTL != 300 {
		t.Errorf("%+v %v", got, err)
	}
	// The same full name stands in the inner domain only.
	r := record{Type: "A", Name: "shop.example.com", Value: "203.0.113.20"}
	if err := b.drop(t.Context(), "example.com", r); err != nil || len(v.lines("shop.example.com")) != 1 {
		t.Errorf("%v %v", err, v.lines("shop.example.com"))
	}
	if err := b.drop(t.Context(), "shop.example.com", r); err != nil || len(v.lines("shop.example.com")) != 0 || len(v.lines("example.com")) != 11 {
		t.Errorf("%v %v", err, v.lines("example.com"))
	}
}

func TestVultrNamesDropsOnlyOurs(t *testing.T) {
	v := newVultrNames()
	x := vultrNamesTrial(v)
	b, _ := x.open(t, x.good, nil)
	ctx := t.Context()
	ours := record{Type: "A", Name: "www.example.com", Value: "198.51.100.7", TTL: 300}
	if err := b.add(ctx, "example.com", ours); err != nil {
		t.Fatal(err)
	}
	if err := b.drop(ctx, "example.com", ours); err != nil || !slices.Contains(v.lines("example.com"), "www.example.com A 203.0.113.9") || len(v.lines("example.com")) != 3 {
		t.Errorf("%v %v", err, v.lines("example.com"))
	}

	// We read a line, and then somebody gives it another address at Vultr.
	got, err := b.records(ctx, "example.com", "www.example.com")
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	v.in["example.com"][2]["data"] = "203.0.113.99"
	if err := b.drop(ctx, "example.com", got[0]); err != nil || len(v.lines("example.com")) != 3 {
		t.Errorf("%v %v", err, v.lines("example.com"))
	}

	// The line we read is gone, and somebody else has written the same one anew.
	got[0].Value = "203.0.113.99"
	was := got[0]
	was.id = "cb676a46-66fd-4dfb-b839-000000000099"
	if err := b.drop(ctx, "example.com", was); err != nil || len(v.lines("example.com")) != 3 {
		t.Errorf("%v %v", err, v.lines("example.com"))
	}

	// Somebody else deletes the line between our two questions, and later the whole domain.
	v.gone = func() { v.in["example.com"] = v.in["example.com"][:2] }
	if err := b.drop(ctx, "example.com", got[0]); err != nil || len(v.lines("example.com")) != 2 {
		t.Errorf("%v %v", err, v.lines("example.com"))
	}
	v.zones = v.zones[1:]
	if err := b.drop(ctx, "example.com", got[0]); err != nil {
		t.Error(err)
	}
}

// Names at Vultr stand inside their domain. Whoever types a full one there has made shop.example.com.example.com.
func TestVultrNamesTypedInFull(t *testing.T) {
	v := newVultrNames()
	v.put("example.com", "shop.example.com", "A", "198.51.100.7", 0)
	v.put("example.com", "example.com", "A", "198.51.100.7", 0)
	v.put("example.com", "@", "A", "198.51.100.8", 0)
	b, _ := vultrNamesTrial(v).open(t, key{"token": "good-token"}, nil)
	for _, name := range []string{"shop.example.com", "example.com"} {
		r := record{Type: "A", Name: name, Value: "198.51.100.7"}
		got, err := b.records(t.Context(), "example.com", name)
		if err != nil || slices.ContainsFunc(got, r.same) {
			t.Errorf("%s: %+v %v", name, got, err)
		}
		if err := b.drop(t.Context(), "example.com", r); err != nil || len(v.lines("example.com")) != 6 {
			t.Errorf("%s: %v %v", name, err, v.lines("example.com"))
		}
	}
	if err := b.drop(t.Context(), "example.com", record{Type: "A", Name: "example.com", Value: "198.51.100.8"}); err != nil || len(v.lines("example.com")) != 5 {
		t.Errorf("%v %v", err, v.lines("example.com"))
	}
}

func TestVultrNamesRefusals(t *testing.T) {
	r := record{Type: "TXT", Name: "example.com", Value: "hello", TTL: 60}
	for _, c := range []struct {
		status     int
		said, code string
	}{
		{401, "Unauthorized IP address: 192.0.2.4", "bad_key"},
		{403, "Forbidden", "key_rights"},
		{429, "Too many requests", "company_away"},
		{400, "A CNAME already stands there", "company_refused"},
	} {
		v := newVultrNames()
		x := vultrNamesTrial(v)
		b, _ := x.open(t, x.good, nil)
		v.refuse, v.said = c.status, c.said
		var told *core.Error
		if err := b.add(t.Context(), "example.com", r); !errors.As(err, &told) || told.Code != c.code {
			t.Errorf("%d: %v", c.status, err)
		}
		if c.code == "company_refused" && !strings.Contains(told.Error(), c.said) {
			t.Errorf("people do not see why: %v", told)
		}
		v.refuse = 0
		if err := b.add(t.Context(), "example.com", r); err != nil || !slices.Contains(v.lines("example.com"), "example.com TXT hello") {
			t.Errorf("%v %v", err, v.lines("example.com"))
		}
	}
	b, _ := vultrNamesTrial(nil).open(t, key{"token": "good-token"}, nil)
	r.Value = `say "hi"`
	if err := b.add(t.Context(), "example.com", r); err == nil || !strings.Contains(err.Error(), "Quotes may only appear") {
		t.Errorf("a text Vultr cannot keep: %v", err)
	}
}
