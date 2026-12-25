package rent

import (
	"cmp"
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

// hetznerNamesCopy answers as https://docs.hetzner.cloud/reference/cloud says, with the rules for values from
// https://docs.hetzner.com/networking/dns/record-types/overview/.
type hetznerNamesCopy struct {
	*http.ServeMux
	mu        sync.Mutex
	zones     []hetznerNamesZone
	sets      map[string][]*hetznerNamesLine // by domain
	polls     map[string]int                 // how often an action still answers that it runs
	busy      int                            // so many changes are refused, because another one is under way
	slow      int                            // so many questions until a change is done
	fails     bool                           // changes begin and then go wrong
	lost      bool                           // the next change is made, but its answer never arrives
	old       []*hetznerNamesLine            // what still shows while a change is under way
	meanwhile func()                         // somebody else, right before the next change
}

type hetznerNamesZone struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	Mode string `json:"mode"`
}

type hetznerNamesLine struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Type       string            `json:"type"`
	TTL        *int              `json:"ttl"`
	Labels     map[string]string `json:"labels"`
	Protection struct {
		Change bool `json:"change"`
	} `json:"protection"`
	Records []hetznerNamesEntry `json:"records"`
}

type hetznerNamesEntry struct {
	Value   string `json:"value"`
	Comment string `json:"comment,omitempty"`
}

func (c *hetznerNamesCopy) put(zone, name, kind string, ttl *int, values ...string) *hetznerNamesLine {
	l := &hetznerNamesLine{ID: name + "/" + kind, Name: name, Type: kind, TTL: ttl, Labels: map[string]string{}}
	for _, v := range values {
		l.Records = append(l.Records, hetznerNamesEntry{v, "not ours"})
	}
	c.sets[zone] = append(c.sets[zone], l)
	return l
}

func (c *hetznerNamesCopy) at(zone, name, kind string) *hetznerNamesLine {
	for _, l := range c.sets[zone] {
		if l.Name == name && l.Type == kind {
			return l
		}
	}
	return nil
}

func (c *hetznerNamesCopy) running() bool {
	for _, n := range c.polls {
		if n > 0 {
			return true
		}
	}
	return false
}

func (c *hetznerNamesCopy) lines(zone string) (out []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, l := range c.sets[zone] {
		name := strings.TrimPrefix(l.Name+"."+zone, "@.")
		for _, v := range l.Records {
			s := v.Value
			switch l.Type {
			case "TXT":
				s = strings.Trim(s, `"`)
			case "CNAME", "MX":
				if !strings.HasSuffix(s, ".") {
					s += "." + zone
				}
				s = strings.TrimSuffix(s, ".")
			}
			out = append(out, name+" "+l.Type+" "+s)
		}
	}
	return out
}

func hetznerNamesNo(w http.ResponseWriter, status int, code, said string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": said, "details": nil}})
}

const (
	hetznerNamesGood   = "LRK9DAWQ1ZAEFSrCNEEzLCUwhYX1U3g7wMg4dTlkkDC96fyDuyJ39nVbVjCKSDfj"
	hetznerNamesReader = "readonlyZAEFSrCNEEzLCUwhYX1U3g7wMg4dTlkkDC96fyDuyJ39nVbVjCKSDfj00"
)

var hetznerNamesText = regexp.MustCompile(`^"(\\.|[^"\\])*"( "(\\.|[^"\\])*")*$`)

// wrong says what the documentation has against a value.
func (c *hetznerNamesCopy) wrong(zone, name, kind, v string) string {
	switch a, err := netip.ParseAddr(v); {
	case kind == "A" && (err != nil || !a.Is4()), kind == "AAAA" && (err != nil || !a.Is6()):
		return "not an address"
	case kind == "TXT" && !hetznerNamesText.MatchString(v):
		return "the value has to be quoted"
	case kind == "CNAME" && name == "@":
		return "no CNAME at the apex"
	}
	if kind == "TXT" {
		for _, part := range strings.Split(v[1:len(v)-1], `" "`) {
			if len(part) > 255 { // Hetzner's own library counts the backslashes too
				return "a part is longer than 255 characters"
			}
		}
	}
	for _, l := range c.sets[zone] {
		if l.Name == name && l.Type != kind && (l.Type == "CNAME" || kind == "CNAME") {
			return "a CNAME stands alone"
		}
	}
	return ""
}

func newHetznerNamesCopy() *hetznerNamesCopy {
	c := &hetznerNamesCopy{ServeMux: http.NewServeMux(), sets: map[string][]*hetznerNamesLine{}, polls: map[string]int{},
		zones: []hetznerNamesZone{{1, "example.com", "primary"}, {2, "example.org", "primary"}}}
	hour := 3600
	c.put("example.com", "@", "MX", nil, "10 mail.example.com.")
	c.put("example.com", "@", "TXT", &hour, `"v=spf1 mx -all"`)
	c.put("example.com", "www", "A", nil, "203.0.113.9")

	handle := func(pattern string, f func(w http.ResponseWriter, r *http.Request, zone string)) {
		c.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			c.mu.Lock()
			defer c.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if token != hetznerNamesGood && token != hetznerNamesReader {
				hetznerNamesNo(w, 401, "unauthorized", "unable to authenticate")
				return
			}
			if r.Method != "GET" && token == hetznerNamesReader {
				hetznerNamesNo(w, 403, "forbidden", "insufficient permissions for this request")
				return
			}
			if strings.Contains(r.URL.EscapedPath(), "%2A") {
				hetznerNamesNo(w, 404, "not_found", "Hetzner's own library sends a star as it is")
				return
			}
			zone := r.PathValue("zone")
			if zone != "" && zone != "actions" {
				i := slices.IndexFunc(c.zones, func(z hetznerNamesZone) bool { return z.Name == zone })
				if i < 0 {
					hetznerNamesNo(w, 404, "not_found", "zone not found")
					return
				}
				if c.zones[i].Mode != "primary" {
					hetznerNamesNo(w, 422, "incorrect_zone_mode", "not supported for this mode")
					return
				}
			}
			f(w, r, zone)
		})
	}
	meta := func(page, per, total int) map[string]any {
		p := map[string]any{"page": page, "per_page": per, "previous_page": nil, "next_page": nil, "last_page": (total + per - 1) / per, "total_entries": total}
		if page*per < total {
			p["next_page"] = page + 1
		}
		return map[string]any{"pagination": p}
	}
	handle("GET /zones", func(w http.ResponseWriter, r *http.Request, _ string) {
		page, _ := strconv.Atoi(cmp.Or(r.FormValue("page"), "1"))
		per, _ := strconv.Atoi(r.FormValue("per_page"))
		if per < 1 || per > 50 {
			per = 25
		}
		all := slices.DeleteFunc(slices.Clone(c.zones), func(z hetznerNamesZone) bool { return r.FormValue("mode") != "" && z.Mode != r.FormValue("mode") })
		from := min((page-1)*per, len(all))
		_ = json.NewEncoder(w).Encode(map[string]any{"zones": all[from:min(from+per, len(all))], "meta": meta(page, per, len(all))})
	})
	handle("POST /zones", func(w http.ResponseWriter, r *http.Request, _ string) {
		var in struct{ Name, Mode string }
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.Name == "" || in.Mode == "" {
			hetznerNamesNo(w, 422, "invalid_input", "invalid input in field 'name', 'mode'")
			return
		}
		c.zones = append(c.zones, hetznerNamesZone{len(c.zones) + 1, in.Name, in.Mode})
		w.WriteHeader(201)
	})
	answer := func(w http.ResponseWriter, status int, id string) {
		a := map[string]any{"id": json.Number(id), "command": "x", "status": "success", "progress": 100, "error": nil}
		if c.polls[id] > 0 {
			c.polls[id]--
			a["status"] = "running"
		} else if c.fails {
			a["status"], a["error"] = "error", map[string]any{"code": "action_failed", "message": "Action failed"}
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"action": a})
	}
	handle("GET /zones/{zone}/{what}", func(w http.ResponseWriter, r *http.Request, zone string) {
		if zone == "actions" {
			answer(w, 200, r.PathValue("what"))
			return
		}
		if r.PathValue("what") == "actions" && r.FormValue("status") == "running" {
			all := []any{}
			for id, n := range c.polls {
				if n > 0 {
					c.polls[id]--
					all = append(all, map[string]any{"id": json.Number(id), "status": "running"})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"actions": all, "meta": meta(1, 25, len(all))})
			return
		}
		if r.PathValue("what") != "rrsets" {
			hetznerNamesNo(w, 404, "not_found", "no such page")
			return
		}
		some, all := []*hetznerNamesLine{}, c.sets[zone]
		if c.running() {
			all = c.old
		}
		for _, l := range all {
			if n := r.FormValue("name"); n == "" || n == l.Name {
				some = append(some, l)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"rrsets": some, "meta": meta(1, 50, len(some))})
	})
	handle("POST /zones/{zone}/rrsets/{name}/{type}/actions/{what}", func(w http.ResponseWriter, r *http.Request, zone string) {
		if f := c.meanwhile; f != nil {
			c.meanwhile = nil
			f()
		}
		if c.busy > 0 || c.running() {
			c.busy = max(c.busy-1, 0)
			hetznerNamesNo(w, 423, "locked", "there is already an action running")
			return
		}
		name, kind, what := r.PathValue("name"), r.PathValue("type"), r.PathValue("what")
		var in struct {
			TTL     *int                `json:"ttl"`
			Records []hetznerNamesEntry `json:"records"`
		}
		d := json.NewDecoder(r.Body)
		d.DisallowUnknownFields()
		bad := func(said string) { hetznerNamesNo(w, 422, "invalid_input", said) }
		if err := d.Decode(&in); err != nil || len(in.Records) == 0 || len(in.Records) > 50 || in.TTL != nil && (*in.TTL < 60 || what != "add_records") {
			bad(fmt.Sprint("body: ", err))
			return
		}
		if name != strings.ToLower(name) || strings.HasSuffix(name, ".") || strings.HasSuffix(name, zone) {
			bad("name")
			return
		}
		l := c.at(zone, name, kind)
		if l != nil && l.Protection.Change {
			hetznerNamesNo(w, 423, "protected", "protected")
			return
		}
		was, _ := json.Marshal(c.sets[zone])
		c.old = nil
		_ = json.Unmarshal(was, &c.old)
		switch {
		case what == "add_records":
			for _, x := range in.Records {
				if no := c.wrong(zone, name, kind, x.Value); no != "" {
					bad(no)
					return
				}
				if l != nil && slices.ContainsFunc(l.Records, func(y hetznerNamesEntry) bool { return x.Value == y.Value }) {
					bad("records must be distinct")
					return
				}
			}
			if l != nil && l.TTL != nil && in.TTL != nil && *l.TTL != *in.TTL {
				bad("the ttl must be the same")
				return
			}
			if l == nil {
				l = c.put(zone, name, kind, in.TTL)
			} else if in.TTL != nil {
				l.TTL = in.TTL
			}
			l.Records = append(l.Records, in.Records...)
		case what == "remove_records" && l != nil:
			for _, x := range in.Records {
				i := slices.IndexFunc(l.Records, func(y hetznerNamesEntry) bool { return x.Value == y.Value })
				if i < 0 {
					hetznerNamesNo(w, 404, "not_found", "record not found")
					return
				}
				l.Records = slices.Delete(l.Records, i, i+1)
			}
			if len(l.Records) == 0 {
				c.sets[zone] = slices.DeleteFunc(c.sets[zone], func(x *hetznerNamesLine) bool { return x == l })
			}
		default:
			hetznerNamesNo(w, 404, "not_found", "rrset not found")
			return
		}
		id := strconv.Itoa(1000 + len(c.polls))
		c.polls[id] = c.slow
		if c.lost {
			c.lost = false
			hetznerNamesNo(w, 504, "timeout", "the request could not be answered in time")
			return
		}
		answer(w, 201, id)
	})
	return c
}

var hetznerNamesTrial = namesTrial{
	kind: &kind{ID: "hetzner", Name: "Hetzner", Fields: []Field{{ID: "token", Secret: true}}, Steps: []core.Text{hetznerNamesStep}, Note: hetznerNamesNote, names: hetznerNames},
	good: key{"token": hetznerNamesGood + "\n"}, wrong: key{"token": "wrong-token-of-somebody"},
	serve: func(*testing.T) namesReplica { return newHetznerNamesCopy() },
}

func TestHetznerNames(t *testing.T) { hetznerNamesTrial.run(t) }

func hetznerNamesOpen(t *testing.T) (book, *hetznerNamesCopy) {
	b, r := hetznerNamesTrial.open(t, hetznerNamesTrial.good, nil)
	return b, r.(*hetznerNamesCopy)
}

func hetznerNamesCode(err error) string {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Code
	}
	return fmt.Sprint(err)
}

func TestHetznerNamesReadOnlyToken(t *testing.T) {
	b, _ := hetznerNamesTrial.open(t, key{"token": hetznerNamesReader}, nil)
	if got := hetznerNamesCode(b.try(t.Context())); got != "key_rights" {
		t.Error(got)
	}
}

func TestHetznerNamesZones(t *testing.T) {
	b, c := hetznerNamesOpen(t)
	c.zones = append(c.zones, hetznerNamesZone{3, "copied.example", "secondary"})
	for i := range 120 {
		c.zones = append(c.zones, hetznerNamesZone{10 + i, fmt.Sprintf("d%d.example", i), "primary"})
	}
	all, err := b.zones(t.Context())
	if err != nil || len(all) != 122 || all[121] != "d119.example" || slices.Contains(all, "copied.example") {
		t.Errorf("%d %v", len(all), err)
	}
}

// Everything about the records of others stays: their TTL, their notes, and the way they are written.
func TestHetznerNamesLeavesOthersAlone(t *testing.T) {
	b, c := hetznerNamesOpen(t)
	ctx, zone, day := t.Context(), "example.com", 86400
	c.put(zone, "a.b", "A", &day, "192.0.2.1")
	c.put(zone, "b", "A", nil, "192.0.2.2")
	c.put(zone, "b", "AAAA", nil, "2001:0db8:0:0::0002")
	c.put(zone, "old", "CNAME", nil, "www")
	state := func() string { s, _ := json.Marshal(c.sets[zone]); return string(s) }
	was := state()
	ours := []record{
		{Type: "TXT", Name: "example.com", Value: `say "hi" \o/ ` + strings.Repeat(`ş\"`, 200), TTL: 60},
		{Type: "A", Name: "a.b.example.com", Value: "198.51.100.7", TTL: 5},
		{Type: "A", Name: "B.Example.com", Value: "198.51.100.7", TTL: 300},
		{Type: "A", Name: "new.b.example.com", Value: "198.51.100.7", TTL: 5},
	}
	for range 2 { // the second time everything stands there already
		for _, r := range ours {
			if err := b.add(ctx, zone, r); err != nil {
				t.Fatal(err)
			}
		}
	}
	if l := c.at(zone, "@", "TXT"); len(l.Records) != 2 || *l.TTL != 3600 {
		t.Errorf("%+v", l)
	}
	if l := c.at(zone, "b", "A"); len(l.Records) != 2 || l.TTL != nil {
		t.Errorf("%+v", l)
	}
	if l := c.at(zone, "new.b", "A"); l == nil || *l.TTL != 60 {
		t.Errorf("%+v", l)
	}
	for _, r := range ours {
		got, err := b.records(ctx, zone, r.Name)
		if err != nil || !slices.ContainsFunc(got, r.same) {
			t.Errorf("%s: %+v %v", r.Name, got, err)
		}
	}
	if got, _ := b.records(ctx, zone, "old.example.com"); len(got) != 1 || got[0].Value != "www.example.com" {
		t.Errorf("a name without a point at the end is one of the domain: %+v", got)
	}
	for _, r := range ours {
		if err := b.drop(ctx, zone, r); err != nil {
			t.Fatal(err)
		}
	}
	if now := state(); now != was {
		t.Errorf("there stood\n%s\nnow\n%s", was, now)
	}
	if err := b.drop(ctx, zone, record{Type: "AAAA", Name: "b.example.com", Value: "2001:db8::2"}); err != nil || c.at(zone, "b", "AAAA") != nil {
		t.Errorf("an address written in another way: %v", err)
	}
}

func TestHetznerNamesWaits(t *testing.T) {
	b, c := hetznerNamesOpen(t)
	c.busy, c.slow = 2, 3
	r := record{Type: "TXT", Name: "_acme-challenge.example.com", Value: "Kx3-9_aZ", TTL: 60}
	if err := b.add(t.Context(), "example.com", r); err != nil || c.busy != 0 || c.polls["1000"] != 0 {
		t.Errorf("%v, %+v", err, c.polls)
	}
	c.fails = true
	if err := b.drop(t.Context(), "example.com", r); hetznerNamesCode(err) != "company_refused" || !strings.Contains(err.Error(), "Action failed") {
		t.Error(err)
	}
}

// A record that is taken away and put back, because the change after it failed, is remembered as long as before.
func TestHetznerNamesPutsBack(t *testing.T) {
	b, c := hetznerNamesOpen(t)
	ctx, zone := t.Context(), "example.com"
	got, err := b.records(ctx, zone, "www.example.com")
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	if err := errors.Join(b.drop(ctx, zone, got[0]), b.add(ctx, zone, got[0])); err != nil {
		t.Fatal(err)
	}
	if l := c.at(zone, "www", "A"); l == nil || l.TTL != nil {
		t.Errorf("it used the TTL of the domain, now %+v", l)
	}
}

// The answer to a change gets lost and the change is still under way, so what we read is old.
func TestHetznerNamesLostAnswer(t *testing.T) {
	b, c := hetznerNamesOpen(t)
	ctx, zone := t.Context(), "example.com"
	r := record{Type: "A", Name: "shop.example.com", Value: "198.51.100.7", TTL: 300}
	c.slow, c.lost = 3, true
	if err := b.add(ctx, zone, r); hetznerNamesCode(err) != "company_away" {
		t.Fatal(err)
	}
	if err := b.drop(ctx, zone, r); err != nil || c.at(zone, "shop", "A") != nil {
		t.Errorf("the record stays for ever: %v", err)
	}
	if err := b.add(ctx, zone, r); err != nil {
		t.Fatal(err)
	}
	c.lost = true
	if err := b.drop(ctx, zone, r); hetznerNamesCode(err) != "company_away" {
		t.Fatal(err)
	}
	if err := b.add(ctx, zone, r); err != nil || c.at(zone, "shop", "A") == nil {
		t.Errorf("the name leads nowhere: %v", err)
	}
}

// Somebody else writes or deletes between our look and our change.
func TestHetznerNamesTwoAtOnce(t *testing.T) {
	b, c := hetznerNamesOpen(t)
	ctx, zone, ttl := t.Context(), "example.com", 120
	r := record{Type: "TXT", Name: "_acme-challenge.example.com", Value: "ours", TTL: 60}
	c.meanwhile = func() { c.put(zone, "_acme-challenge", "TXT", &ttl, `"theirs"`) }
	if err := b.add(ctx, zone, r); err != nil {
		t.Fatal(err)
	}
	if l := c.at(zone, "_acme-challenge", "TXT"); len(l.Records) != 2 || *l.TTL != 120 {
		t.Errorf("%+v", l)
	}
	c.meanwhile = func() { c.sets[zone] = nil }
	if err := b.drop(ctx, zone, r); err != nil {
		t.Error(err)
	}
}

func TestHetznerNamesRefusals(t *testing.T) {
	b, c := hetznerNamesOpen(t)
	c.zones = append(c.zones, hetznerNamesZone{3, "copied.example", "secondary"})
	c.at("example.com", "www", "A").Protection.Change = true
	for name, want := range map[string]string{"copied.example": "domain_elsewhere", "missing.example": "zone_gone", "example.com": "company_protected"} {
		r := record{Type: "A", Name: "www." + name, Value: "198.51.100.7", TTL: 60}
		if got := hetznerNamesCode(b.add(t.Context(), name, r)); got != want {
			t.Errorf("%s: %s", name, got)
		}
	}
	r := record{Type: "CNAME", Name: "www.example.com", Value: "shop.example.com", TTL: 60}
	if err := b.add(t.Context(), "example.com", r); hetznerNamesCode(err) != "company_refused" {
		t.Error(err)
	}
}
