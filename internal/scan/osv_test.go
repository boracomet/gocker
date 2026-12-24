package scan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// fakeOSV answers like api.osv.dev and writes down what it was asked.
type fakeOSV struct {
	*httptest.Server
	mu       sync.Mutex
	hits     map[string][]string // "name@version" to entries
	entries  map[string]string   // entry to its JSON without the id
	page     int                 // entries per answer
	down     bool
	broken   string // this entry always fails
	batches  []int  // queries per request
	asked    []string
	details  map[string]int
	parallel int
	most     int
	revision string
}

func newFakeOSV(t *testing.T) *fakeOSV {
	f := &fakeOSV{hits: map[string][]string{}, entries: map[string]string{}, page: 1000, details: map[string]int{}, revision: "1"}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeOSV) client() *osvClient {
	c := newOSV(f.URL)
	c.wait = 0
	return c
}

func (f *fakeOSV) with(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *fakeOSV) tried(id string) (n int) {
	f.with(func() { n = f.details[id] })
	return n
}

func (f *fakeOSV) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	}
	if id, ok := strings.CutPrefix(r.URL.Path, "/v1/vulns/"); ok {
		f.parallel++
		f.most = max(f.most, f.parallel)
		defer func() { f.parallel-- }()
		f.details[id]++
		if id == f.broken {
			http.Error(w, "busy", http.StatusInternalServerError)
			return
		}
		body, ok := f.entries[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":%q,%s}`, id, body)
		return
	}
	var q struct{ Queries []map[string]any }
	if r.URL.Path != "/v1/querybatch" || json.NewDecoder(r.Body).Decode(&q) != nil || len(q.Queries) > 1000 {
		http.Error(w, "bad", http.StatusBadRequest)
		return
	}
	f.batches = append(f.batches, len(q.Queries))
	type ref struct {
		ID       string `json:"id"`
		Modified string `json:"modified"`
	}
	type answer struct {
		Vulns []ref  `json:"vulns,omitempty"`
		Next  string `json:"next_page_token,omitempty"`
	}
	out := []answer{}
	for _, one := range q.Queries {
		p := one["package"].(map[string]any)
		f.asked = append(f.asked, fmt.Sprintf("%v %v %v %v %v", slices.Sorted(maps.Keys(one)), slices.Sorted(maps.Keys(p)), p["ecosystem"], p["name"], one["version"]))
		all, from, a := f.hits[fmt.Sprint(p["name"], "@", one["version"])], 0, answer{}
		if t, ok := one["page_token"].(string); ok {
			_, _ = fmt.Sscanf(t, "from-%d", &from)
		}
		for i := from; i < len(all); i++ {
			if i == from+f.page {
				a.Next = fmt.Sprintf("from-%d", i)
				break
			}
			a.Vulns = append(a.Vulns, ref{all[i], f.revision})
		}
		out = append(out, a)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"results": out})
}

// entry writes the JSON of a vulnerability. ranges: "introduced fixed" pairs.
func entry(eco, name, extra string, ranges ...string) string {
	var list []string
	for _, r := range ranges {
		in, fixed, _ := strings.Cut(r, " ")
		e := fmt.Sprintf(`{"introduced":%q}`, in)
		if fixed != "" {
			e += fmt.Sprintf(`,{"fixed":%q}`, fixed)
		}
		list = append(list, `{"type":"ECOSYSTEM","events":[`+e+`]}`)
	}
	s := fmt.Sprintf(`"affected":[{"package":{"ecosystem":%q,"name":%q},"ranges":[%s],"versions":["0"]}]`, eco, name, strings.Join(list, ","))
	if extra != "" {
		s += "," + extra
	}
	return s
}

func TestOnlineFindings(t *testing.T) {
	f := newFakeOSV(t)
	f.page = 2
	f.hits = map[string][]string{
		"lodash@4.17.15": {"GHSA-aaaa", "GHSA-gone", "GHSA-old", "GHSA-bbbb", "GHSA-cccc"},
		"minimist@1.2.0": {"GHSA-dddd"},
		"flask@1.0":      {"PYSEC-1", "GHSA-ffff"},
		"evil@1.0.0":     {"MAL-2024-1"},
		"stdlib@1.25.1":  {"GO-2025-1"},
		"v4@1.0.0":       {"GHSA-v4v4"},
	}
	f.entries = map[string]string{
		"GHSA-aaaa":  entry("npm", "lodash", `"summary":"Prototype\u001b pollution","aliases":["CVE-2020-1"],"database_specific":{"severity":"HIGH"}`, "0 4.17.19"),
		"GHSA-old":   entry("npm", "lodash", `"withdrawn":"2021-01-01T00:00:00Z"`, "0"),
		"GHSA-bbbb":  entry("npm", "lodash", `"database_specific":{"severity":"MODERATE"}`, "0 4.17.12", "4.17.14 4.17.20", "4.17.20 4.17.21"),
		"GHSA-cccc":  entry("npm", "lodash", `"severity":[{"type":"CVSS_V3","score":"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"}]`, "0"),
		"GHSA-dddd":  entry("npm", "minimist", `"database_specific":{"severity":"CRITICAL"}`, "0 1.2.6"),
		"PYSEC-1":    entry("PyPI", "Flask", `"details":"Long text.\nMore.","aliases":["CVE-2023-2","GHSA-ffff"]`, "0 2.2.5"),
		"GHSA-ffff":  entry("PyPI", "flask", `"aliases":["CVE-2023-2"],"database_specific":{"severity":"LOW"}`, "0 2.2.4"),
		"MAL-2024-1": entry("npm", "evil", "", "0"),
		"GO-2025-1":  entry("Go", "stdlib", `"summary":"Slow parser"`, "0 1.24.9", "1.25.0-0 1.25.3"),
		"GHSA-v4v4":  entry("npm", "v4", `"severity":[{"type":"CVSS_V4","score":"CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N"}]`, "0 weird"),
	}
	client := f.client()
	files := map[string]string{
		"package-lock.json": `{"packages":{"node_modules/lodash":{"version":"4.17.15"},"node_modules/minimist":{"version":"1.2.0","dev":true},
			"node_modules/evil":{"version":"1.0.0"},"node_modules/fine":{"version":"1.0.0"},"node_modules/v4":{"version":"1.0.0"}}}`,
		"requirements.txt": "Flask==1.0",
		"go.mod":           "module x\ngo 1.25.1\n",
	}
	r := scanFiles(t, files, func(o *options) { o.osv = client })
	want := `critical package-lock.json lodash 4.17.15 GHSA-cccc fixed:
critical package-lock.json evil 1.0.0 MAL-2024-1 fixed:
high package-lock.json lodash 4.17.15 GHSA-aaaa fixed:4.17.19
high package-lock.json minimist 1.2.0 GHSA-dddd fixed:1.2.6
medium go.mod stdlib 1.25.1 GO-2025-1 fixed:1.25.3
medium package-lock.json lodash 4.17.15 GHSA-bbbb fixed:4.17.21
medium package-lock.json v4 1.0.0 GHSA-v4v4 fixed:
low requirements.txt flask 1.0 GHSA-ffff fixed:2.2.4`
	if got := brief(r.Findings); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if !r.Online || !r.full || len(r.Notes) != 0 || r.Packages != 7 {
		t.Errorf("online %v, complete %v, %d packages, notes %v", r.Online, r.full, r.Packages, r.Notes)
	}
	a := has(r.Findings, "lodash 4.17.15")
	if a == nil || a.Link != "https://osv.dev/vulnerability/GHSA-cccc" || a.Line != 1 {
		t.Errorf("%+v", a)
	}
	for _, x := range r.Findings {
		if strings.Contains(x.Detail.EN+x.Title.EN, "\x1b") {
			t.Error("a control character came through")
		}
		if x.Package == "minimist" && !strings.Contains(x.Detail.EN, "developing") {
			t.Errorf("not marked as a development package: %s", x.Detail.EN)
		}
	}
	// Names, versions and ecosystems; nothing about the files or the project.
	f.mu.Lock()
	for _, q := range f.asked {
		if !strings.HasPrefix(q, "[package version] [ecosystem name] ") && !strings.HasPrefix(q, "[package page_token version] [ecosystem name] ") {
			t.Errorf("sent %s", q)
		}
	}
	if fmt.Sprint(f.batches) != "[7 1 1]" {
		t.Errorf("questions per request: %v", f.batches)
	}
	if f.most > osvParallel {
		t.Errorf("%d requests at once", f.most)
	}
	f.mu.Unlock()

	// The second time the entries come from memory, until one is changed.
	before := f.tried("GHSA-aaaa")
	scanFiles(t, files, func(o *options) { o.osv = client })
	if f.tried("GHSA-aaaa") != before {
		t.Error("an entry we have was asked for again")
	}
	f.with(func() { f.revision = "2" })
	scanFiles(t, files, func(o *options) { o.osv = client })
	if f.tried("GHSA-aaaa") != before+1 {
		t.Error("a changed entry was not asked for again")
	}
}

func TestTwoVersionsOfOnePackage(t *testing.T) {
	f := newFakeOSV(t)
	f.hits = map[string][]string{"semver@5.7.1": {"GHSA-1111"}, "semver@7.5.1": {"GHSA-1111"}}
	f.entries["GHSA-1111"] = entry("npm", "semver", `"database_specific":{"severity":"HIGH"}`, "0 5.7.2", "7.0.0 7.5.2")
	r := scanFiles(t, map[string]string{"package-lock.json": `{"packages":{"node_modules/semver":{"version":"5.7.1"},"node_modules/a/node_modules/semver":{"version":"7.5.1"}}}`},
		func(o *options) { o.osv = f.client() })
	if got := brief(r.Findings); got != "high package-lock.json semver 5.7.1, 7.5.1 GHSA-1111 fixed:5.7.2, 7.5.2" {
		t.Errorf("got:\n%s", got)
	}
}

func TestManyPackagesGoInParts(t *testing.T) {
	f := newFakeOSV(t)
	var b strings.Builder
	for i := range 1500 {
		fmt.Fprintf(&b, "p%d==1.0\n", i)
	}
	r := scanFiles(t, map[string]string{"requirements.txt": b.String()}, func(o *options) { o.osv = f.client() })
	f.mu.Lock()
	defer f.mu.Unlock()
	if fmt.Sprint(f.batches) != "[1000 500]" || !r.full {
		t.Errorf("questions per request: %v, complete %v", f.batches, r.full)
	}
}

// When osv.dev does not answer, the rest of the scan still counts and the report says what is missing.
func TestServiceNotReachable(t *testing.T) {
	files := map[string]string{"requirements.txt": "a==1.0\nb==1.0", "a.txt": token(1)}
	f := newFakeOSV(t)
	f.down = true
	r := scanFiles(t, files, func(o *options) { o.osv = f.client() })
	if brief(r.Findings) != "critical a.txt" || r.full || len(r.Notes) != 1 || !strings.Contains(r.Notes[0].EN, "about 2 packages") {
		t.Errorf("complete %v, notes %v, found:\n%s", r.full, r.Notes, brief(r.Findings))
	}

	f = newFakeOSV(t) // one entry cannot be read
	f.hits, f.broken = map[string][]string{"a@1.0": {"X-1"}, "b@1.0": {"Y-1"}}, "Y-1"
	f.entries["X-1"] = entry("PyPI", "a", "", "0 2.0")
	r = scanFiles(t, files, func(o *options) { o.osv = f.client() })
	if r.full || len(r.Notes) != 1 || f.tried("Y-1") != 2 {
		t.Errorf("complete %v, notes %v, tried %d times", r.full, r.Notes, f.tried("Y-1"))
	}

	wrong := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"results":[]}`)) }))
	defer wrong.Close()
	c := newOSV(wrong.URL)
	c.wait = 0
	if r := scanFiles(t, files, func(o *options) { o.osv = c }); r.full {
		t.Error("an answer that does not fit the questions was taken as complete")
	}
}

func TestLookupStops(t *testing.T) {
	entered := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // only then the server notices that the other side left
		entered <- struct{}{}
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, stop := context.WithCancel(context.Background())
	go func() { <-entered; stop() }()
	if _, err := newOSV(srv.URL).lookup(ctx, []pkg{{Eco: ecoNPM, Name: "a", Version: "1.0.0"}}); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
}

func TestCacheIsBounded(t *testing.T) {
	f := newFakeOSV(t)
	c := f.client()
	var pkgs []pkg
	for i := range 20 {
		id := fmt.Sprintf("X-%d", i)
		f.hits[fmt.Sprintf("p%d@1.0", i)], f.entries[id] = []string{id}, entry("PyPI", "p", "")
		pkgs = append(pkgs, pkg{Eco: ecoPyPI, Name: fmt.Sprintf("p%d", i), Version: "1.0"})
	}
	for i := range maxCached {
		id := fmt.Sprintf("old-%d", i)
		c.cache[id], c.order = &advisory{}, append(c.order, id)
	}
	if _, err := c.lookup(context.Background(), pkgs); err != nil {
		t.Fatal(err)
	}
	if len(c.cache) != maxCached || len(c.order) != maxCached || c.cache["X-3"] == nil || c.cache["old-0"] != nil {
		t.Errorf("%d entries, %d in order", len(c.cache), len(c.order))
	}
}

func TestFixedIn(t *testing.T) {
	at := func(eco, version string, ranges ...[]event) string {
		a := &advisory{affected: []affected{{eco: eco, name: "p", ranges: ranges}, {eco: eco, name: "other", ranges: [][]event{{{"introduced", "0"}, {"fixed", "0.0.1"}}}}}}
		return a.fixedIn(pkgID{eco, "p", version})
	}
	for name, c := range map[string]struct{ got, want string }{
		"events in any order":  {at(ecoNPM, "2.1.0", []event{{"fixed", "2.2.0"}, {"introduced", "2.0.0"}, {"fixed", "1.0.1"}, {"introduced", "0"}}), "2.2.0"},
		"fix in another range": {at(ecoNPM, "1.0.0", []event{{"introduced", "0"}, {"fixed", "2.0.0"}}, []event{{"introduced", "1.5.0"}, {"fixed", "2.1.0"}}), "2.1.0"},
		"not in the range":     {at(ecoNPM, "3.0.0", []event{{"introduced", "0"}, {"fixed", "2.0.0"}}), ""},
		"never fixed":          {at(ecoNPM, "3.0.0", []event{{"introduced", "0"}, {"last_affected", "4.0.0"}}), ""},
		"10 is after 9":        {at(ecoRuby, "1.9.0", []event{{"introduced", "0"}, {"fixed", "1.10.0"}}), "1.10.0"},
		"not comparable":       {at(ecoComposer, "1.0.0", []event{{"introduced", "0"}, {"fixed", "dev-main"}}), ""},
		"unknown ecosystem":    {at("Hex", "1.0.0", []event{{"introduced", "0"}, {"fixed", "2.0.0"}}), ""},
	} {
		if c.got != c.want {
			t.Errorf("%s: %q, want %q", name, c.got, c.want)
		}
	}
}

func TestSeverityOfAdvisory(t *testing.T) {
	const score = `"severity":[{"type":"CVSS_V3","score":"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:N/A:H"}]`
	for name, c := range map[string]struct{ id, text, want string }{
		"own word before the score": {"GHSA-1", `"database_specific":{"severity":"LOW"},` + score, Low},
		"score":                     {"PYSEC-1", score, High},
		"score of the package":      {"RUSTSEC-1", `"affected":[{` + score + `}]`, High},
		"not a vulnerability":       {"RUSTSEC-2", `"affected":[{"database_specific":{"informational":"unmaintained"}}]`, Low},
		"nothing said":              {"GO-1", `"database_specific":{"url":"x","severity":7}`, ""},
		"harmful":                   {"MAL-1", `"summary":"x"`, Critical},
	} {
		var v osvEntry
		if err := json.Unmarshal([]byte(`{"id":"`+c.id+`",`+c.text+`}`), &v); err != nil {
			t.Fatal(name, err)
		}
		if got := v.shorten("").severity; got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
