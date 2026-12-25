package rent

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// infomaniakReplica answers as developer.infomaniak.com describes "Domain & Zone" and "Getting started".
type infomaniakReplica struct {
	t      *testing.T
	mu     sync.Mutex
	next   int
	read   bool                        // the key lacks dns:write
	names  []string                    // domains the user may see
	zones  map[string][]map[string]any // some are inside of others
	quotes bool                        // texts come back in quotation marks
	closed map[string]int              // domains the user sees but may not change, and how their DNS says so: 401, 403 or 404
	after  func()                      // what somebody else does right after the records were read
	sent   []string                    // what was asked with other methods than GET
}

func newInfomaniak(t *testing.T) *infomaniakReplica {
	r := &infomaniakReplica{t: t, next: 100, names: []string{"example.com", "example.org"}, zones: map[string][]map[string]any{"example.com": {}, "example.org": {}}}
	r.put("example.com", ".", "MX", "10 mail.example.com")
	r.put("example.com", ".", "TXT", "v=spf1 mx -all")
	r.put("example.com", "www", "A", "203.0.113.9")
	return r
}

func (r *infomaniakReplica) put(zone, source, kind, target string) map[string]any {
	r.next++
	l := map[string]any{"id": r.next, "source": source, "type": kind, "target": target, "ttl": 3600, "updated_at": 1700000000}
	r.zones[zone] = append(r.zones[zone], l)
	return l
}

func (r *infomaniakReplica) lines(zone string) (out []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range r.zones[zone] {
		name := l["source"].(string) + "." + zone
		if l["source"] == "." {
			name = zone
		}
		out = append(out, strings.ToLower(name)+" "+l["type"].(string)+" "+l["target"].(string))
	}
	return out
}

var (
	infomaniakSource = regexp.MustCompile(`^([A-Za-z0-9_*][A-Za-z0-9_*-]{0,62}(\.[A-Za-z0-9_*][A-Za-z0-9_*-]{0,62})*|\.)$`)
	infomaniakPath   = regexp.MustCompile(`^/2/zones/([^/]+)/records(?:/(\d+))?$`)
	infomaniakShow   = regexp.MustCompile(`^/2/zones/([^/]+)()$`)
)

func (r *infomaniakReplica) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	say := func(status int, v map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(v)
	}
	no := func(status int, code, words string) {
		say(status, map[string]any{"result": "error", "error": map[string]any{"code": code, "description": words}})
	}
	paged := func(all []map[string]any) {
		page, _ := strconv.Atoi(q.FormValue("page"))
		per, _ := strconv.Atoi(q.FormValue("per_page"))
		if page < 1 || per < 1 {
			r.t.Errorf("%s asks for no page", q.URL)
			page, per = 1, 15
		}
		from := min((page-1)*per, len(all))
		say(200, map[string]any{"result": "success", "data": all[from:min(from+per, len(all))], "total": len(all), "page": page, "pages": (len(all) + per - 1) / per, "items_per_page": per})
	}
	if q.Header.Get("Authorization") != "Bearer good-token" {
		no(401, "not_authorized", "Not authorized.")
		return
	}
	var in struct {
		Source *string `json:"source"`
		Type   string  `json:"type"`
		Target string  `json:"target"`
		TTL    int     `json:"ttl"`
	}
	if q.Method != http.MethodGet {
		r.sent = append(r.sent, q.Method+" "+q.URL.Path)
		if r.read {
			no(401, "not_authorized", "Not authorized.")
			return
		}
		if json.NewDecoder(q.Body).Decode(&in) != nil {
			r.t.Errorf("%s %s without a JSON body", q.Method, q.URL)
		}
	}
	if q.URL.Path == "/2/domains/domains" && q.Method == http.MethodGet {
		all := []map[string]any{}
		for i, n := range r.names {
			all = append(all, map[string]any{"id": i + 1, "name": n})
		}
		paged(all)
		return
	}
	path := infomaniakPath
	if q.Method == http.MethodGet {
		path = infomaniakShow
	}
	m := path.FindStringSubmatch(q.URL.Path)
	if m == nil {
		no(404, "object_not_found", "Object not found")
		return
	}
	zone := m[1]
	if status := r.closed[zone]; status != 0 {
		no(status, map[int]string{401: "not_authorized", 403: "forbidden", 404: "object_not_found"}[status], "Not for you")
		return
	}
	all, ok := r.zones[zone]
	if !ok {
		no(404, "zone_does_not_exists", "Zone does not exist")
		return
	}
	id, _ := strconv.Atoi(m[2])
	at := slices.IndexFunc(all, func(l map[string]any) bool { return l["id"] == id })
	switch {
	case q.Method == http.MethodGet:
		out := []map[string]any{}
		for _, l := range all {
			l := map[string]any{"id": l["id"], "source": l["source"], "type": l["type"], "target": l["target"], "ttl": l["ttl"]}
			if r.quotes && l["type"] == "TXT" {
				l["target"] = strconv.Quote(l["target"].(string))
			}
			out = append(out, l)
		}
		data := map[string]any{"id": 1, "fqdn": zone, "nameservers": []string{"ns11.infomaniak.ch", "ns12.infomaniak.ch"}}
		if q.FormValue("with") == "records" {
			data["records"] = out
		}
		say(200, map[string]any{"result": "success", "data": data})
		if r.after != nil {
			r.after()
		}
	case q.Method == http.MethodPost && m[2] == "":
		source := "."
		if in.Source != nil {
			source = *in.Source
		}
		if in.Target == "" || in.TTL < 60 || in.TTL > 86400 || !infomaniakSource.MatchString(source) {
			no(422, "validation_failed", "Validation failed")
			return
		}
		for _, l := range all {
			if !strings.EqualFold(l["source"].(string), source) {
				continue
			}
			if l["type"] == in.Type && l["target"] == in.Target {
				no(400, "dns_record_already_exists", "This record exists")
				return
			}
			if l["type"] == "CNAME" || in.Type == "CNAME" {
				no(400, "dns_record_mutual_exclusion", "A CNAME stands alone")
				return
			}
		}
		l := r.put(zone, source, in.Type, in.Target)
		l["ttl"] = in.TTL
		say(201, map[string]any{"result": "success", "data": l})
	case at < 0:
		no(404, "object_not_found", "Object not found")
	case q.Method == http.MethodDelete:
		r.zones[zone] = slices.Delete(slices.Clone(all), at, at+1)
		say(200, map[string]any{"result": "success", "data": true})
	default:
		r.t.Errorf("nobody should ask %s %s", q.Method, q.URL)
		no(405, "method_not_allowed", "")
	}
}

func infomaniakTrial(r func(t *testing.T) *infomaniakReplica) namesTrial {
	return namesTrial{
		kind: infomaniakKind, good: key{"token": " good-token\n"}, wrong: key{"token": "wrong-token"},
		serve: func(t *testing.T) namesReplica { return r(t) },
	}
}

func TestInfomaniakNames(t *testing.T) {
	infomaniakTrial(newInfomaniak).run(t)
	t.Run("Quoted", func(t *testing.T) {
		infomaniakTrial(func(t *testing.T) *infomaniakReplica { r := newInfomaniak(t); r.quotes = true; return r }).run(t)
	})
}

func infomaniakOpen(t *testing.T) (book, *infomaniakReplica) {
	b, r := infomaniakTrial(newInfomaniak).open(t, key{"token": "good-token"}, nil)
	return b, r.(*infomaniakReplica)
}

func infomaniakCode(err error) string {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Code
	}
	return ""
}

func TestInfomaniakTry(t *testing.T) {
	b, r := infomaniakOpen(t)
	r.read = true
	if err := b.try(t.Context()); infomaniakCode(err) != "key_rights" {
		t.Errorf("a key that may only read: %v", err)
	}
	r.read = false
	delete(r.zones, "example.com")
	if err := b.try(t.Context()); err != nil {
		t.Errorf("a domain whose DNS is elsewhere: %v", err)
	}
	r.read = true
	if err := b.try(t.Context()); infomaniakCode(err) != "key_rights" {
		t.Errorf("a key that may only read, and a domain whose DNS is elsewhere: %v", err)
	}
	r.read = false
	for _, status := range []int{401, 403} {
		r.closed = map[string]int{"example.com": status}
		if err := b.try(t.Context()); err != nil {
			t.Errorf("the first of two domains belongs to a colleague, %d: %v", status, err)
		}
	}
	r.closed["example.org"] = 403
	if err := b.try(t.Context()); infomaniakCode(err) != "key_rights" {
		t.Errorf("no domain may be changed: %v", err)
	}
	r.names = nil
	if err := b.try(t.Context()); err != nil {
		t.Errorf("an account without domains: %v", err)
	}
}

// When the company fails while the rights are looked at, nobody knows them.
func TestInfomaniakTryBreaksOff(t *testing.T) {
	for code, want := range map[string]string{"": "company_away", "cannot_update_object": ""} {
		b, _ := infomaniakTrial(newInfomaniak).open(t, key{"token": "good-token"}, func(h http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
				if q.Method == http.MethodGet {
					h.ServeHTTP(w, q)
					return
				}
				w.WriteHeader(500)
				w.Write([]byte(`{"result":"error","error":{"code":"` + code + `","description":"Something wrong"}}`))
			})
		})
		if err := b.try(t.Context()); infomaniakCode(err) != want {
			t.Errorf("%q: %v", code, err)
		}
		if err := b.add(t.Context(), "example.com", record{Type: "A", Name: "app.example.com", Value: "198.51.100.7", TTL: 300}); code != "" && (infomaniakCode(err) != "company_refused" || !strings.Contains(err.Error(), "Something wrong")) {
			t.Errorf("their reason is lost: %v", err)
		}
	}
}

// Our record must not slip through while somebody else deletes one, and it is not gone because we may not see it now.
func TestInfomaniakDropsForSure(t *testing.T) {
	b, r := infomaniakOpen(t)
	ctx := t.Context()
	for i := range 97 {
		r.put("example.com", "n"+strconv.Itoa(i), "A", "203.0.113.1")
	}
	mine := record{Type: "TXT", Name: "_acme-challenge.example.com", Value: "Kx3-9_aZ", TTL: 60}
	if err := b.add(ctx, "example.com", mine); err != nil {
		t.Fatal(err)
	}
	there := func() bool { return slices.Contains(r.lines("example.com"), mine.Name+" TXT "+mine.Value) }
	for _, status := range []int{401, 403, 404} {
		r.closed = map[string]int{"example.com": status}
		if err := b.drop(ctx, "example.com", mine); err == nil || !there() {
			t.Errorf("%d: %v", status, err)
		}
	}
	r.closed = nil
	r.after = func() {
		r.after = nil
		r.zones["example.com"] = slices.Delete(slices.Clone(r.zones["example.com"]), 0, 1)
	}
	if err := b.drop(ctx, "example.com", mine); err != nil || there() {
		t.Errorf("it stays for ever: %v", err)
	}
}

func TestInfomaniakTooManyRequests(t *testing.T) {
	b, _ := infomaniakTrial(newInfomaniak).open(t, key{"token": "good-token"}, func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) })
	})
	if _, err := b.zones(t.Context()); infomaniakCode(err) != "company_away" || !strings.Contains(err.Error(), "60") {
		t.Errorf("%v", err)
	}
}

// An answer without the records must not look like an empty domain: a record of ours would be forgotten.
func TestInfomaniakAnswerWithoutRecords(t *testing.T) {
	b, _ := infomaniakTrial(newInfomaniak).open(t, key{"token": "good-token"}, func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{"result":"success","data":{"id":1}}`)) })
	})
	if err := b.drop(t.Context(), "example.com", record{Type: "A", Name: "app.example.com", Value: "198.51.100.7"}); infomaniakCode(err) != "company_away" {
		t.Errorf("%v", err)
	}
}

func TestInfomaniakManyPages(t *testing.T) {
	b, r := infomaniakOpen(t)
	for i := range 230 {
		r.names = append(r.names, "d"+strconv.Itoa(i)+".example")
	}
	if all, err := b.zones(t.Context()); err != nil || len(all) != 232 || all[231] != "d229.example" {
		t.Errorf("%d %v", len(all), err)
	}
}

func TestInfomaniakDomainInADomain(t *testing.T) {
	b, r := infomaniakOpen(t)
	ctx := t.Context()
	r.put("example.com", "shop", "NS", "ns11.infomaniak.ch")
	r.put("example.com", "away", "NS", "ns1.example.net")
	r.zones["shop.example.com"] = nil
	r.put("shop.example.com", ".", "TXT", "theirs")
	parent := r.lines("example.com")

	one := record{Type: "A", Name: "a.b.shop.example.com", Value: "198.51.100.7", TTL: 1}
	apex := record{Type: "A", Name: "shop.example.com", Value: "198.51.100.7", TTL: 300}
	for _, x := range []record{one, apex, apex} {
		if err := b.add(ctx, "example.com", x); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.lines("shop.example.com"); !slices.Equal(got, []string{"shop.example.com TXT theirs", "a.b.shop.example.com A 198.51.100.7", "shop.example.com A 198.51.100.7"}) {
		t.Errorf("%v", got)
	}
	if got, err := b.records(ctx, "example.com", one.Name); err != nil || len(got) != 1 || !got[0].same(one) || got[0].TTL != 60 {
		t.Errorf("%v %v", got, err)
	}
	for _, x := range []record{one, apex} {
		if err := b.drop(ctx, "example.com", x); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.lines("shop.example.com"); len(got) != 1 {
		t.Errorf("%v", got)
	}

	// A name that other name servers answer for: a record here would do nothing. An old one can still be cleaned up.
	x := record{Type: "A", Name: "app.away.example.com", Value: "198.51.100.7", TTL: 300}
	if err := b.add(ctx, "example.com", x); infomaniakCode(err) != "company_refused" {
		t.Errorf("%v", err)
	}
	if _, err := b.records(ctx, "example.com", x.Name); infomaniakCode(err) != "company_refused" {
		t.Errorf("%v", err)
	}
	r.closed = map[string]int{"shop.example.com": 403}
	if err := b.drop(ctx, "example.com", one); infomaniakCode(err) != "key_rights" {
		t.Errorf("nobody can see whether ours is still in the inner domain: %v", err)
	}
	r.put("example.com", "app.away", "A", x.Value)
	if err := b.drop(ctx, "example.com", x); err != nil {
		t.Error(err)
	}
	if got := r.lines("example.com"); !slices.Equal(got, parent) {
		t.Errorf("%v, want %v", got, parent)
	}
}

func TestInfomaniakLeavesOthersAlone(t *testing.T) {
	b, r := infomaniakOpen(t)
	ctx := t.Context()
	r.put("example.com", "app", "A", "203.0.113.1")
	r.put("example.com", "app", "AAAA", "2001:0DB8:0::7")
	was := r.lines("example.com")
	mine := record{Type: "A", Name: "app.example.com", Value: "198.51.100.7", TTL: 300}
	if err := b.add(ctx, "example.com", mine); err != nil {
		t.Fatal(err)
	}
	// Somebody turned our record into theirs: its number is the same, and it is not ours any more.
	l := r.zones["example.com"][len(r.zones["example.com"])-1]
	l["target"] = "203.0.113.2"
	if err := b.drop(ctx, "example.com", mine); err != nil {
		t.Fatal(err)
	}
	if got := r.lines("example.com"); !slices.Equal(got, append(was, "app.example.com A 203.0.113.2")) {
		t.Errorf("%v", got)
	}
	if err := b.add(ctx, "example.com", record{Type: "CNAME", Name: "app.example.com", Value: "www.example.com", TTL: 300}); infomaniakCode(err) != "company_refused" {
		t.Errorf("%v", err)
	}
	r.sent = nil
	if err := b.add(ctx, "example.com", record{Type: "AAAA", Name: "app.example.com", Value: "2001:db8::7", TTL: 300}); err != nil || len(r.sent) > 0 {
		t.Errorf("the same address, written in another way, was sent again: %v %v", r.sent, err)
	}
	if err := b.drop(ctx, "gone.example", mine); err != nil {
		t.Errorf("a domain that left the account: %v", err)
	}
}
