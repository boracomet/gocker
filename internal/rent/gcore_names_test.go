package rent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// gcoreNamesFake answers as https://docs.gcore.com/api-reference/dns says, for a free account.
type gcoreNamesFake struct {
	sync.Mutex
	zones  []map[string]any
	sets   map[string][]map[string]any // by domain
	most   int                         // on one page
	reads  int
	onRead func(n int) // after the n-th list of records was sent
	onSet  func()      // after one set was sent
	none   int         // the status for a set that is not there: the documentation does not say which
	role   string
}

func gcoreNamesNew() *gcoreNamesFake {
	f := &gcoreNamesFake{sets: map[string][]map[string]any{}, most: 2, none: 404}
	for _, z := range []string{"example.com", "example.org"} {
		f.zones = append(f.zones, map[string]any{"name": z, "enabled": true})
		f.put(z, z, "NS", `{"ttl":3600,"resource_records":[{"content":["ns1.gcorelabs.net"],"enabled":true},{"content":["ns2.gcdn.services"],"enabled":true}]}`)
	}
	f.put("example.com", "example.com", "MX", `{"ttl":300,"resource_records":[{"content":[10,"mail.example.com."]}]}`)
	f.put("example.com", "example.com", "TXT", `{"ttl":300,"resource_records":[{"content":["v=spf1 mx -all"]}]}`)
	f.put("example.com", "www.example.com", "A", `{"ttl":300,"resource_records":[{"content":["203.0.113.9"],"enabled":true,"meta":{}}]}`)
	return f
}

func (f *gcoreNamesFake) at(zone, name, kind string) int {
	return slices.IndexFunc(f.sets[zone], func(s map[string]any) bool { return s["name"] == name && s["type"] == kind })
}

func (f *gcoreNamesFake) put(zone, name, kind, body string) {
	var s map[string]any
	d := json.NewDecoder(strings.NewReader(body))
	d.UseNumber()
	if err := d.Decode(&s); err != nil {
		panic(err)
	}
	s["name"], s["type"] = name, kind
	if i := f.at(zone, name, kind); i >= 0 {
		f.sets[zone][i] = s
		return
	}
	f.sets[zone] = append(f.sets[zone], s)
}

// says returns a set as JSON, "null" when there is none.
func (f *gcoreNamesFake) says(zone, name, kind string) string {
	f.Lock()
	defer f.Unlock()
	var s map[string]any
	if i := f.at(zone, name, kind); i >= 0 {
		s = f.sets[zone][i]
	}
	raw, _ := json.Marshal(s)
	return string(raw)
}

func (f *gcoreNamesFake) lines(zone string) (all []string) {
	f.Lock()
	defer f.Unlock()
	for _, s := range f.sets[zone] {
		if s["type"] == "NS" { // the company makes these by itself
			continue
		}
		for _, l := range s["resource_records"].([]any) {
			var words []string
			for _, c := range l.(map[string]any)["content"].([]any) {
				words = append(words, strings.TrimSuffix(fmt.Sprint(c), "."))
			}
			all = append(all, fmt.Sprintf("%s %s %s", s["name"], s["type"], strings.Join(words, " ")))
		}
	}
	return all
}

func (f *gcoreNamesFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.Lock()
	defer f.Unlock()
	no := func(status int, said string) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"error":%q}`, said)
	}
	if h := r.Header.Get("Authorization"); h != "APIKey 42_good" {
		no(401, "token is not valid")
		return
	}
	if f.role == "viewer" && r.Method != http.MethodGet {
		no(403, "forbidden")
		return
	}
	q := r.URL.Query()
	page := func(key string, all []map[string]any) {
		from, _ := strconv.Atoi(q.Get("offset"))
		n, _ := strconv.Atoi(q.Get("limit"))
		if n == 0 || n > f.most {
			n = f.most
		}
		from = min(from, len(all))
		_ = json.NewEncoder(w).Encode(map[string]any{key: all[from:min(from+n, len(all))], "total_amount": len(all)})
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/dns/v2/zones"), "/")
	if len(parts) == 1 {
		page("zones", slices.DeleteFunc(slices.Clone(f.zones), func(z map[string]any) bool {
			meta, _ := z["meta"].(map[string]any)
			return q.Get("is_secondary") == "false" && meta["is_secondary"] == true || q.Get("enabled") == "true" && z["enabled"] != true
		}))
		return
	}
	zone := parts[1]
	if f.sets[zone] == nil {
		no(404, "zone is not found")
		return
	}
	if len(parts) == 3 && parts[2] == "rrsets" && r.Method == http.MethodGet {
		// The documentation shows this list without the settings of a set, and sometimes without its values.
		var all []map[string]any
		for _, s := range f.sets[zone] {
			all = append(all, map[string]any{"name": s["name"], "type": s["type"], "ttl": s["ttl"]})
		}
		page("rrsets", all)
		if f.reads++; f.onRead != nil {
			f.onRead(f.reads)
		}
		return
	}
	if len(parts) != 4 {
		no(404, "not found")
		return
	}
	name, kind := parts[2], parts[3]
	i := f.at(zone, name, kind)
	switch {
	case name != zone && !strings.HasSuffix(name, "."+zone):
		no(400, "name is outside of the zone")
	case r.Method == http.MethodGet && i < 0:
		no(f.none, "record is not found")
	case r.Method == http.MethodGet:
		_ = json.NewEncoder(w).Encode(f.sets[zone][i])
		if f.onSet != nil {
			f.onSet()
		}
	case r.Method == http.MethodDelete && i < 0:
		no(404, "record is not found")
	case r.Method == http.MethodDelete:
		f.sets[zone] = slices.Delete(f.sets[zone], i, i+1)
		fmt.Fprint(w, "{}")
	case r.Method == http.MethodPost && i >= 0:
		no(400, "record already exists")
	case r.Method == http.MethodPost, r.Method == http.MethodPut:
		if name == zone && slices.ContainsFunc(f.sets[zone], func(s map[string]any) bool {
			k := s["type"]
			return s["name"] == name && k != kind && k != "NS" && k != "SOA" && (k == "CNAME" || kind == "CNAME")
		}) {
			no(409, "cname can't coexists with other records")
			return
		}
		var raw bytes.Buffer
		_, _ = raw.ReadFrom(r.Body)
		if said := gcoreNamesWrong(kind, raw.Bytes()); said != "" {
			no(400, said)
			return
		}
		f.put(zone, name, kind, raw.String())
		fmt.Fprint(w, raw.String())
	default:
		no(405, "method not allowed")
	}
}

// gcoreNamesWrong checks the body against InputRRSet.
func gcoreNamesWrong(kind string, raw []byte) string {
	var in struct {
		TTL     int                        `json:"ttl"`
		Meta    map[string]json.RawMessage `json:"meta"`
		Pickers []json.RawMessage          `json:"pickers"`
		Lines   []struct {
			Content []any
			Enabled *bool
			Meta    map[string]json.RawMessage
		} `json:"resource_records"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return err.Error()
	}
	if in.TTL < 120 {
		return "ttl is less than allowed"
	}
	if len(in.Lines) == 0 || kind == "CNAME" && len(in.Lines) > 1 {
		return "wrong number of resource records"
	}
	for _, l := range in.Lines {
		if len(l.Content) == 0 {
			return "content is empty"
		}
		if v, _ := l.Content[0].(string); kind == "CNAME" && !strings.HasSuffix(v, ".") {
			return "trailing dot required"
		}
	}
	return ""
}

func gcoreNamesTrial(f func() *gcoreNamesFake) namesTrial {
	return namesTrial{
		kind: &kind{ID: "gcore", Name: "Gcore", Fields: []Field{{ID: "token", Secret: true}}, names: gcoreNames},
		good: key{"token": " 42_good\n"}, wrong: key{"token": "42_wrong"},
		serve: func(*testing.T) namesReplica { return f() },
	}
}

func TestGcoreNames(t *testing.T) {
	gcoreNamesTrial(gcoreNamesNew).run(t)
	t.Run("NotThereIs400", func(t *testing.T) {
		gcoreNamesTrial(func() *gcoreNamesFake { f := gcoreNamesNew(); f.none = 400; return f }).run(t)
	})
}

func gcoreNamesOpen(t *testing.T) (book, *gcoreNamesFake) {
	t.Helper()
	f := gcoreNamesNew()
	b, _ := gcoreNamesTrial(func() *gcoreNamesFake { return f }).open(t, key{"token": "42_good"}, nil)
	return b, f
}

func TestGcoreNamesKeepsSettings(t *testing.T) {
	b, f := gcoreNamesOpen(t)
	const theirs = `{"ttl":3600,"meta":{"geodns_link":"cl-1.gcdn.co","big":12345678901234567890},"pickers":[{"type":"geodns","strict":true},{"type":"first_n","limit":1}],"resource_records":[` +
		`{"content":["192.0.2.1","192.0.2.2"],"enabled":true,"meta":{"countries":["de"],"weight":1.50}},{"content":["192.0.2.3"],"enabled":false,"meta":{"notes":"spare"}}]}`
	f.put("example.com", "geo.example.com", "A", theirs)
	was := f.says("example.com", "geo.example.com", "A")
	r := record{Type: "A", Name: "geo.example.com", Value: "198.51.100.7", TTL: 60}
	if err := b.add(t.Context(), "example.com", r); err != nil {
		t.Fatal(err)
	}
	got, err := b.records(t.Context(), "example.com", r.Name)
	if err != nil || len(got) != 3 || got[2].Value != r.Value || got[2].TTL != 3600 {
		t.Errorf("%+v %v", got, err)
	}
	if err := b.drop(t.Context(), "example.com", r); err != nil {
		t.Fatal(err)
	}
	if now := f.says("example.com", "geo.example.com", "A"); now != was {
		t.Errorf("there stands\n%s\nwant\n%s", now, was)
	}
	// One of two addresses in one line goes alone.
	if err := b.drop(t.Context(), "example.com", record{Type: "A", Name: r.Name, Value: "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	if now := f.says("example.com", r.Name, "A"); now != strings.Replace(was, `"192.0.2.1",`, "", 1) {
		t.Error(now)
	}
	// What is switched off is not in the DNS. Adding it makes it count.
	spare := record{Type: "A", Name: r.Name, Value: "192.0.2.3"}
	if err := b.add(t.Context(), "example.com", spare); err != nil {
		t.Fatal(err)
	}
	if got, err := b.records(t.Context(), "example.com", r.Name); err != nil || len(got) != 2 || !got[1].same(spare) {
		t.Errorf("%+v %v", got, err)
	}
}

func TestGcoreNamesZones(t *testing.T) {
	b, f := gcoreNamesOpen(t)
	f.zones = append(f.zones,
		map[string]any{"name": "copy.example", "enabled": true, "meta": map[string]any{"is_secondary": true}},
		map[string]any{"name": "off.example", "enabled": false},
		map[string]any{"name": "shop.example.com", "enabled": true},
		map[string]any{"name": "example.net", "enabled": true},
		map[string]any{"name": "example.dev", "enabled": true})
	want := []string{"example.com", "example.org", "shop.example.com", "example.net", "example.dev"}
	if all, err := b.zones(t.Context()); err != nil || !slices.Equal(all, want) {
		t.Errorf("%v %v", all, err)
	}
	// A name far down in the outer domain, while the inner one is kept there too.
	f.put("shop.example.com", "shop.example.com", "NS", `{"ttl":3600,"resource_records":[{"content":["ns1.gcorelabs.net"]}]}`)
	r := record{Type: "TXT", Name: "_acme-challenge.a.b.shop.example.com", Value: `say "hi" & <go>`, TTL: 60}
	if err := b.add(t.Context(), "shop.example.com", r); err != nil {
		t.Fatal(err)
	}
	if got, err := b.records(t.Context(), "shop.example.com", r.Name); err != nil || len(got) != 1 || !got[0].same(r) || got[0].TTL != 120 {
		t.Errorf("%+v %v", got, err)
	}
	if got := f.lines("example.com"); len(got) != 3 {
		t.Error(got)
	}
}

// Somebody else makes the same name between our question and our answer.
func TestGcoreNamesSomebodyFaster(t *testing.T) {
	b, f := gcoreNamesOpen(t)
	r := record{Type: "TXT", Name: "_acme-challenge.example.com", Value: "ours", TTL: 60}
	f.most, f.onRead = 100, func(n int) {
		if n == 1 {
			f.put("example.com", r.Name, "TXT", `{"ttl":300,"resource_records":[{"content":["theirs"]}]}`)
		}
	}
	if err := b.add(t.Context(), "example.com", r); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{r.Name + " TXT theirs", r.Name + " TXT ours"} {
		if got := f.lines("example.com"); !slices.Contains(got, want) {
			t.Errorf("%s is missing in %v", want, got)
		}
	}
	// A change of somebody else while the list is read is seen, because the set itself is read last.
	f.reads, f.onRead = 0, func(n int) {
		f.put("example.com", r.Name, "TXT", `{"ttl":600,"resource_records":[{"content":["theirs"]},{"content":["late"]},{"content":["ours"]}]}`)
	}
	if err := b.drop(t.Context(), "example.com", r); err != nil {
		t.Fatal(err)
	}
	if now := f.says("example.com", r.Name, "TXT"); !strings.Contains(now, "late") || !strings.Contains(now, "600") || strings.Contains(now, "ours") {
		t.Error(now)
	}
	// It goes between the last look and the deleting.
	f.onRead = nil
	f.put("example.com", r.Name, "TXT", `{"ttl":300,"resource_records":[{"content":["ours"]}]}`)
	f.onSet = func() {
		i := f.at("example.com", r.Name, "TXT")
		f.sets["example.com"] = slices.Delete(f.sets["example.com"], i, i+1)
	}
	if err := b.drop(t.Context(), "example.com", r); err != nil {
		t.Error(err)
	}
	f.onSet = nil
	// It goes while the list is read.
	f.put("example.com", r.Name, "TXT", `{"ttl":300,"resource_records":[{"content":["ours"]}]}`)
	f.reads, f.onRead = 0, func(n int) {
		if n == 1 {
			f.sets["example.com"] = slices.Delete(f.sets["example.com"], f.at("example.com", r.Name, "TXT"), f.at("example.com", r.Name, "TXT")+1)
		}
	}
	if err := b.drop(t.Context(), "example.com", r); err != nil {
		t.Error(err)
	}
}

// A set before ours goes between two pages, everything moves up by one, and the list never shows ours.
func TestGcoreNamesListMoves(t *testing.T) {
	b, f := gcoreNamesOpen(t)
	r := record{Type: "TXT", Name: "_acme-challenge.example.com", Value: "ours"}
	f.put("example.com", r.Name, "TXT", `{"ttl":300,"resource_records":[{"content":["ours"]},{"content":["theirs"]}]}`)
	f.onRead = func(n int) {
		if n == 2 {
			i := f.at("example.com", "www.example.com", "A")
			f.sets["example.com"] = slices.Delete(f.sets["example.com"], i, i+1)
		}
	}
	if err := b.drop(t.Context(), "example.com", r); err != nil {
		t.Fatal(err)
	}
	if got := f.lines("example.com"); slices.Contains(got, r.Name+" TXT ours") || !slices.Contains(got, r.Name+" TXT theirs") {
		t.Error(got)
	}
}

func TestGcoreNamesManyAtOnce(t *testing.T) {
	f := gcoreNamesNew()
	s := httptest.NewServer(f)
	defer s.Close()
	var all sync.WaitGroup
	for i := range 8 {
		all.Go(func() {
			b, _ := gcoreNames(key{"token": "42_good"}, s.URL, client())
			if err := b.add(t.Context(), "example.com", record{Type: "TXT", Name: "_acme-challenge.example.com", Value: "v" + strconv.Itoa(i)}); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	if got := f.lines("example.com"); len(got) != 3+8 {
		t.Error(got)
	}
}

func TestGcoreNamesRefusals(t *testing.T) {
	b, f := gcoreNamesOpen(t)
	code := func(err error) string {
		var told *core.Error
		if errors.As(err, &told) {
			return told.Code
		}
		return fmt.Sprint(err)
	}
	f.put("example.com", "blog.example.com", "CNAME", `{"ttl":300,"resource_records":[{"content":["pages.example.net."]}]}`)
	was := f.says("example.com", "blog.example.com", "CNAME")
	alias := record{Type: "CNAME", Name: "blog.example.com", Value: "shop.example.com"}
	if got := code(b.add(t.Context(), "example.com", alias)); got != "record_exists" {
		t.Error(got)
	}
	if now := f.says("example.com", "blog.example.com", "CNAME"); now != was {
		t.Error(now)
	}
	if err := b.add(t.Context(), "example.com", record{Type: "CNAME", Name: "blog.example.com", Value: "Pages.example.net"}); err != nil {
		t.Error(err)
	}
	if got := code(b.add(t.Context(), "example.info", record{Type: "A", Name: "example.info", Value: "192.0.2.1"})); got != "company_refused" {
		t.Error(got)
	}
	// Nothing may stand beside a CNAME, and the documentation shows a refusal only for the domain itself.
	for _, r := range []record{
		{Type: "TXT", Name: "blog.example.com", Value: "x"},
		{Type: "CNAME", Name: "www.example.com", Value: "shop.example.com"},
		{Type: "CNAME", Name: "example.com", Value: "shop.example.com"},
	} {
		if got := code(b.add(t.Context(), "example.com", r)); got != "record_exists" {
			t.Errorf("%+v: %s", r, got)
		}
	}
	if got := f.lines("example.com"); len(got) != 4 {
		t.Error(got)
	}
	f.role = "viewer"
	if got := code(b.add(t.Context(), "example.com", record{Type: "A", Name: "example.com", Value: "192.0.2.1"})); got != "key_rights" {
		t.Error(got)
	}
}
