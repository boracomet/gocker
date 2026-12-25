package rent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const desecToken = "4pnk7uNHvrEkFzrhFDRTjGFyX5Sa"

// desecCopy answers as desec.readthedocs.io/en/latest/dns/rrsets.html and dns/domains.html say.
type desecCopy struct {
	sync.Mutex
	domains []string
	sets    map[string][]desecCopySet // by domain
	locked  string                    // a domain the policies of the token do not let it change
	slow    int                       // so many requests are turned away first
	after   string                    // Retry-After of those
	writes  int
}

type desecCopySet struct {
	Domain  string   `json:"domain"`
	Subname string   `json:"subname"`
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	TTL     int      `json:"ttl"`
	Records []string `json:"records"`
}

func newDesecCopy() *desecCopy {
	return &desecCopy{domains: []string{"example.com", "example.org"}, sets: map[string][]desecCopySet{"example.com": {
		{"example.com", "", "example.com.", "MX", 7200, []string{"10 mail.example.com."}},
		{"example.com", "", "example.com.", "TXT", 7200, []string{`"v=spf1 mx -all"`}},
		{"example.com", "www", "www.example.com.", "A", 3600, []string{"203.0.113.9"}},
	}}}
}

func (d *desecCopy) lines(zone string) (out []string) {
	d.Lock()
	defer d.Unlock()
	for _, s := range d.sets[zone] {
		for _, v := range s.Records {
			if s.Type == "TXT" {
				v = strings.ReplaceAll(strings.Trim(v, `"`), `" "`, "")
			}
			out = append(out, strings.TrimSuffix(s.Name, ".")+" "+s.Type+" "+strings.TrimSuffix(v, "."))
		}
	}
	return out
}

func (d *desecCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.Lock()
	defer d.Unlock()
	say := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if v != nil {
			json.NewEncoder(w).Encode(v)
		}
	}
	detail := func(status int, s string) { say(status, map[string]string{"detail": s}) }
	bad := func(field, s string) { say(400, map[string][]string{field: {s}}) }
	if r.Header.Get("Authorization") != "Token "+desecToken {
		say(401, map[string]string{"detail": "Invalid token.", "code": "authentication_failed"})
		return
	}
	if d.slow > 0 {
		d.slow--
		w.Header().Set("Retry-After", d.after)
		detail(429, "Request was throttled. Expected available in "+d.after+" seconds.")
		return
	}
	p := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if p[0] != "domains" || !strings.HasSuffix(r.URL.Path, "/") {
		detail(404, "Not found.")
		return
	}
	if len(p) == 1 {
		q, from := r.URL.Query(), 0
		if q.Has("cursor") {
			from, _ = strconv.Atoi(strings.TrimPrefix(q.Get("cursor"), "p="))
		} else if len(d.domains) > 500 {
			detail(400, "Pagination required. You can query up to 500 items at a time.")
			return
		}
		to := min(from+500, len(d.domains))
		link := `<https://desec.io/api/v1/domains/?cursor=>; rel="first"`
		if from > 0 {
			link += fmt.Sprintf(`, <https://desec.io/api/v1/domains/?cursor=%s>; rel="prev"`, url.QueryEscape("p="+strconv.Itoa(from-500)))
		}
		if to < len(d.domains) {
			link += fmt.Sprintf(`, <https://desec.io/api/v1/domains/?cursor=%s>; rel="next"`, url.QueryEscape("p="+strconv.Itoa(to)))
		}
		w.Header().Set("Link", link)
		page := []map[string]any{}
		for _, name := range d.domains[from:to] {
			page = append(page, map[string]any{"name": name, "minimum_ttl": 3600})
		}
		say(200, page)
		return
	}
	zone := p[1]
	if !slices.Contains(d.domains, zone) {
		detail(404, "Not found.")
		return
	}
	if r.Method != "GET" {
		d.writes++
		if zone == d.locked {
			detail(403, "Insufficient token permissions.")
			return
		}
	}
	find := func(sub, kind string) int {
		return slices.IndexFunc(d.sets[zone], func(s desecCopySet) bool { return s.Subname == sub && s.Type == kind })
	}
	switch {
	case len(p) == 2 && r.Method == "GET":
		say(200, map[string]any{"name": zone, "minimum_ttl": 3600, "keys": []any{}})
	case len(p) == 3 && r.Method == "GET":
		q, out := r.URL.Query(), []desecCopySet{}
		for _, s := range d.sets[zone] {
			if !q.Has("subname") || s.Subname == q.Get("subname") {
				out = append(out, s)
			}
		}
		say(200, out)
	case len(p) == 3 && r.Method == "POST":
		var s desecCopySet
		if err := json.NewDecoder(r.Body).Decode(&s); err != nil || s.Subname == "@" || s.Subname != strings.ToLower(s.Subname) {
			bad("subname", "Subname can only use (lowercase) a-z, 0-9, ., -, and _.")
			return
		}
		if s.TTL < 3600 || s.TTL > 86400 {
			bad("ttl", "Ensure this value is greater than or equal to 3600.")
			return
		}
		if find(s.Subname, s.Type) >= 0 {
			bad("non_field_errors", "Another RRset with the same subdomain and type exists for this domain.")
			return
		}
		for _, o := range d.sets[zone] {
			if o.Subname == s.Subname && (o.Type == "CNAME" || s.Type == "CNAME") {
				bad("non_field_errors", "RRset with conflicting type present: "+o.Type+".")
				return
			}
		}
		if s.Type == "CNAME" && s.Subname == "" {
			bad("non_field_errors", "CNAME RRset cannot have empty subname.")
			return
		}
		s.Domain, s.Name = zone, strings.TrimPrefix(s.Subname+"."+zone+".", ".")
		if why := desecCopyCheck(&s); why != "" || len(s.Records) == 0 {
			bad("records", why)
			return
		}
		d.sets[zone] = append(d.sets[zone], s)
		say(201, s)
	case len(p) == 5 && r.Method == "PATCH":
		sub := p[3]
		if sub == "@" {
			sub = ""
		}
		i := find(sub, p[4])
		if i < 0 {
			detail(404, "Not found.")
			return
		}
		s := d.sets[zone][i]
		s.Records = nil
		if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
			detail(400, "JSON parse error")
			return
		}
		if why := desecCopyCheck(&s); why != "" {
			bad("records", why)
			return
		}
		if len(s.Records) == 0 {
			d.sets[zone] = slices.Delete(d.sets[zone], i, i+1)
			say(204, nil)
			return
		}
		d.sets[zone][i] = s
		say(200, s)
	default:
		detail(405, "Method not allowed.")
	}
}

// desecCopyCheck refuses what is not written as in a zone file, and puts the rest into its usual form.
func desecCopyCheck(s *desecCopySet) string {
	if s.Type == "CNAME" && len(s.Records) > 1 {
		return "CNAME RRset cannot have multiple records."
	}
	for i, v := range s.Records {
		switch s.Type {
		case "A", "AAAA":
			a, err := netip.ParseAddr(v)
			if err != nil || a.Is4() != (s.Type == "A") {
				return "Cannot parse record contents."
			}
			s.Records[i] = a.String()
		case "CNAME":
			if !strings.HasSuffix(v, ".") {
				return "Hostname must be fully qualified (i.e., end in a dot)."
			}
		case "TXT":
			if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
				return "Data for TXT records must be given using quotation marks."
			}
			var plain strings.Builder
			for i, n := 0, 0; i < len(v); i, n = i+1, n+1 {
				if n > 255 && n%255 == 1 && v[i] != '"' && !strings.Contains(v, `" "`) {
					plain.WriteString(`" "`)
				}
				switch c := v[i]; {
				case c < ' ' || c > '~':
					fmt.Fprintf(&plain, `\%03d`, c)
				case c == '\\' && v[i+1] >= '0' && v[i+1] <= '9':
					plain.WriteString(v[i : i+4])
					i += 3
				case c == '\\':
					plain.WriteString(v[i : i+2])
					i++
				default:
					plain.WriteByte(c)
				}
			}
			s.Records[i] = plain.String()
		}
	}
	return ""
}

func desecOpen(t *testing.T, d *desecCopy, front func(http.Handler) http.Handler) book {
	b, _ := namesTrial{kind: desecKind, good: key{"token": desecToken}, serve: func(*testing.T) namesReplica { return d }}.open(t, key{"token": desecToken}, front)
	return b
}

func TestDesecNames(t *testing.T) {
	namesTrial{
		kind: desecKind, good: key{"token": desecToken}, wrong: key{"token": "wrongwrongwrongwrongwrongwro"},
		serve: func(*testing.T) namesReplica { return newDesecCopy() },
	}.run(t)
	if _, err := desecNames(key{"token": "two\nlines"}, "", client()); err == nil || strings.Contains(err.Error(), "two") {
		t.Error(err)
	}
}

// Everything under one name and type is replaced at once: values and TTL of others have to stay.
func TestDesecKeepsOthers(t *testing.T) {
	d := newDesecCopy()
	b, ctx := desecOpen(t, d, nil), t.Context()
	d.domains = append(d.domains, "shop.example.com")
	strange := `"a\\b \"c\" \195\164" "second"`
	d.sets["example.com"][1].Records = []string{`"v=spf1 mx -all"`, strange}
	long := strings.Repeat("x", 300)
	for _, r := range []record{
		{Type: "TXT", Name: "example.com", Value: "ours", TTL: 60},
		{Type: "TXT", Name: "example.com", Value: long, TTL: 60},
		{Type: "TXT", Name: "example.com", Value: `say "\hi"`, TTL: 60},
	} {
		for range 2 { // the second time it is there already
			if err := b.add(ctx, "example.com", r); err != nil {
				t.Fatal(err)
			}
		}
	}
	s := d.sets["example.com"][1]
	if s.TTL != 7200 || len(s.Records) != 5 || s.Records[1] != strange || d.writes != 3 {
		t.Errorf("%d writes: %+v", d.writes, s)
	}
	for _, v := range []string{"ours", long, `say "\hi"`} {
		if err := b.drop(ctx, "example.com", record{Type: "TXT", Name: "Example.com", Value: v}); err != nil {
			t.Fatal(err)
		}
	}
	if s := d.sets["example.com"][1]; s.TTL != 7200 || !slices.Equal(s.Records, []string{`"v=spf1 mx -all"`, strange}) {
		t.Errorf("%+v", s)
	}

	// An address in another spelling is the same one, and a domain inside of another has names of its own.
	deep := record{Type: "AAAA", Name: "*.a.b.shop.example.com", Value: "2001:DB8:0:0::7"}
	if err := b.add(ctx, "shop.example.com", deep); err != nil {
		t.Fatal(err)
	}
	if s := d.sets["shop.example.com"]; len(s) != 1 || s[0].Subname != "*.a.b" || s[0].TTL != 3600 || len(d.lines("example.com")) != 4 {
		t.Errorf("%+v", s)
	}
	if err := b.drop(ctx, "shop.example.com", deep); err != nil || len(d.sets["shop.example.com"]) != 0 {
		t.Error(err, d.sets)
	}
}

func TestDesecRefuses(t *testing.T) {
	d := newDesecCopy()
	d.locked = "example.org"
	b, ctx := desecOpen(t, d, nil), t.Context()
	for _, x := range []struct {
		zone, code, said string
		r                record
	}{
		{"example.org", "key_rights", "", record{Type: "A", Name: "example.org", Value: "198.51.100.7"}},
		{"example.net", "company_refused", "not in your account", record{Type: "A", Name: "example.net", Value: "198.51.100.7"}},
		{"example.com", "company_refused", "conflicting type", record{Type: "CNAME", Name: "www.example.com", Value: "example.org"}},
		{"example.com", "company_refused", "conflicting type", record{Type: "CNAME", Name: "example.com", Value: "example.org"}},
		{"example.com", "company_refused", "records: Cannot parse", record{Type: "A", Name: "x.example.com", Value: "nonsense"}},
	} {
		var told *core.Error
		if err := b.add(ctx, x.zone, x.r); !errors.As(err, &told) || told.Code != x.code || !strings.Contains(told.Message.EN, x.said) {
			t.Errorf("%+v: %v", x.r, err)
		}
	}
	if len(d.lines("example.com")) != 3 || len(d.lines("example.org")) != 0 {
		t.Error(d.sets)
	}
}

func TestDesecManyDomains(t *testing.T) {
	d := newDesecCopy()
	for i := range 1200 {
		d.domains = append(d.domains, fmt.Sprintf("d%d.example", i))
	}
	b := desecOpen(t, d, nil)
	all, err := b.zones(t.Context())
	if err != nil || !slices.Equal(all, d.domains) {
		t.Error(len(all), err)
	}
	if err := b.try(t.Context()); err != nil {
		t.Error(err)
	}
}

func TestDesecPause(t *testing.T) {
	defer func(old time.Duration) { desecSecond = old }(desecSecond)
	desecSecond = time.Microsecond
	d := newDesecCopy()
	b := desecOpen(t, d, nil)
	d.slow, d.after = 2, "50"
	r := record{Type: "A", Name: "shop.example.com", Value: "198.51.100.7"}
	if err := b.add(t.Context(), "example.com", r); err != nil || len(d.lines("example.com")) != 4 {
		t.Error(err)
	}
	d.slow, d.after = 5, "3000"
	var told *core.Error
	if err := b.drop(t.Context(), "example.com", r); !errors.As(err, &told) || told.Code != "company_away" || !strings.Contains(told.Message.EN, "later") || d.slow != 4 {
		t.Error(d.slow, err)
	}
}

// While we wait for our turn to write, somebody else changes the same set: what we read before the pause is old.
func TestDesecPauseBeforeWriting(t *testing.T) {
	defer func(old time.Duration) { desecSecond = old }(desecSecond)
	desecSecond = time.Microsecond
	d := newDesecCopy()
	theirs, turn := "", false
	b := desecOpen(t, d, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "PATCH" && turn {
				turn = false
				d.Lock()
				d.slow, d.after = 1, "50"
				d.sets["example.com"][1].Records = append(d.sets["example.com"][1].Records, `"`+theirs+`"`)
				d.Unlock()
			}
			h.ServeHTTP(w, r)
		})
	})
	ours := record{Type: "TXT", Name: "example.com", Value: "ours"}
	theirs, turn = "one", true
	if err := b.add(t.Context(), "example.com", ours); err != nil {
		t.Fatal(err)
	}
	theirs, turn = "two", true
	if err := b.drop(t.Context(), "example.com", ours); err != nil {
		t.Fatal(err)
	}
	if s := d.sets["example.com"][1]; !slices.Equal(s.Records, []string{`"v=spf1 mx -all"`, `"one"`, `"two"`}) {
		t.Errorf("%+v", s)
	}
}

// Somebody deletes the last other value between our reading and our writing, and with it the whole set.
func TestDesecSetIsGone(t *testing.T) {
	d := newDesecCopy()
	b := desecOpen(t, d, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "PATCH" {
				d.Lock()
				d.sets["example.com"] = d.sets["example.com"][:2]
				d.Unlock()
			}
			h.ServeHTTP(w, r)
		})
	})
	if err := b.add(t.Context(), "example.com", record{Type: "A", Name: "www.example.com", Value: "198.51.100.7"}); err != nil {
		t.Fatal(err)
	}
	if s := d.sets["example.com"]; len(s) != 3 || !slices.Equal(s[2].Records, []string{"198.51.100.7"}) {
		t.Errorf("%+v", s)
	}
}

// deSEC gives texts back in a spelling of its own, and two different lines can read alike.
func TestDesecTexts(t *testing.T) {
	d := newDesecCopy()
	b, ctx := desecOpen(t, d, nil), t.Context()
	for _, v := range []string{"grün", `a\b`, `a\\b`, "onetwo", strings.Repeat("ü", 200)} {
		r := record{Type: "TXT", Name: "Text.Example.com", Value: v}
		theirs := []string{`"one" "two"`, `"a\\b\""`}
		if v == `a\b` {
			theirs = append(theirs, `"a\\\\b"`)
		} else if v == `a\\b` {
			theirs = append(theirs, `"a\\b"`)
		}
		d.sets["example.com"] = append(d.sets["example.com"][:3], desecCopySet{"example.com", "text", "text.example.com.", "TXT", 3600, append(slices.Clone(theirs), desecValue(r))})
		desecCopyCheck(&d.sets["example.com"][3])
		if err := b.add(ctx, "example.com", r); err != nil || len(d.sets["example.com"][3].Records) != len(theirs)+1 {
			t.Errorf("%s: there twice: %v %q", v, err, d.sets["example.com"][3].Records)
		}
		if all, err := b.records(ctx, "example.com", "text.example.com"); err != nil || !all[len(all)-1].same(r) {
			t.Errorf("%s: %v %+v", v, err, all)
		}
		if err := b.drop(ctx, "example.com", r); err != nil || !slices.Equal(d.sets["example.com"][3].Records, theirs) {
			t.Errorf("%s: %v %q", v, err, d.sets["example.com"][3].Records)
		}
	}
}

// Somebody makes the set between our reading and our writing: deSEC refuses a second one, and ours goes beside theirs.
func TestDesecSomebodyIsFaster(t *testing.T) {
	d := newDesecCopy()
	first := true
	b := desecOpen(t, d, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" && first {
				first = false
				d.Lock()
				d.sets["example.com"] = append(d.sets["example.com"], desecCopySet{"example.com", "shop", "shop.example.com.", "A", 5000, []string{"192.0.2.1"}})
				d.Unlock()
			}
			h.ServeHTTP(w, r)
		})
	})
	if err := b.add(t.Context(), "example.com", record{Type: "A", Name: "shop.example.com", Value: "198.51.100.7"}); err != nil {
		t.Fatal(err)
	}
	if s := d.sets["example.com"][3]; s.TTL != 5000 || !slices.Equal(s.Records, []string{"192.0.2.1", "198.51.100.7"}) {
		t.Errorf("%+v", s)
	}
}

// Two certificates are proven at once: nobody may write while another is between reading and writing.
func TestDesecOneAfterTheOther(t *testing.T) {
	d := newDesecCopy()
	var mu sync.Mutex
	busy, reads := false, 0
	front := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			mu.Lock()
			if r.URL.Query().Has("subname") {
				if reads++; busy {
					t.Error("two are at work at the same time")
				}
				busy = true
			}
			if r.Method == "PATCH" {
				busy = false
			}
			mu.Unlock()
			h.ServeHTTP(w, r)
		})
	}
	const n = 8
	var all sync.WaitGroup
	for i := range n {
		b := desecOpen(t, d, front) // every caller has its own
		all.Go(func() {
			if err := b.add(t.Context(), "example.com", record{Type: "TXT", Name: "example.com", Value: fmt.Sprint("text", i)}); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	if reads != n || len(d.lines("example.com")) != 3+n {
		t.Error(reads, d.lines("example.com"))
	}
}
