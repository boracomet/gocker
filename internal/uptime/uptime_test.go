package uptime

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/prom"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

type told struct {
	mu   sync.Mutex
	list []core.Event
}

func (n *told) Notify(_ context.Context, e core.Event) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.list = append(n.list, e)
}

func (n *told) kinds() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	var k []string
	for _, e := range n.list {
		k = append(k, e.Kind)
	}
	return strings.Join(k, " ")
}

type world struct {
	t     *testing.T
	s     *Service
	notes *told
	who   *core.Principal
	r     *gin.Engine
}

func setup(t *testing.T) *world {
	box, err := secret.Open(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, filepath.Join(t.TempDir(), "x.db")), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	w := &world{t: t, notes: &told{}, who: &core.Principal{UserID: "u", Caps: []core.Cap{core.CapAlerts}}}
	w.s = New(Options{Store: st, Notify: w.notes, Audit: st})
	gin.SetMode(gin.TestMode)
	w.r = gin.New()
	w.s.Routes(nil, w.r.Group("", func(c *gin.Context) { httpx.SetUser(c, w.who) }))
	return w
}

func (w *world) do(method, url string, in, out any) int {
	w.t.Helper()
	raw, _ := json.Marshal(in)
	rec := httptest.NewRecorder()
	w.r.ServeHTTP(rec, httptest.NewRequest(method, url, strings.NewReader(string(raw))))
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			w.t.Fatalf("%s: %s", err, rec.Body)
		}
	}
	return rec.Code
}

func TestDownAndUpAgain(t *testing.T) {
	w := setup(t)
	var status atomic.Int32
	status.Store(200)
	site := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.WriteHeader(int(status.Load()))
		_, _ = rw.Write([]byte("welcome"))
	}))
	defer site.Close()
	var made struct{ Item view }
	if code := w.do("POST", "/checks", gin.H{"url": site.URL, "keyword": "welcome", "fails": 2}, &made); code != 200 || made.Item.Name == "" || made.Item.Every != 60 {
		t.Fatalf("%d %+v", code, made)
	}
	id := made.Item.ID
	look := func(wantStatus, wantKinds string) {
		t.Helper()
		if code := w.do("POST", "/checks/"+id+"/run", nil, nil); code != 200 {
			t.Fatal(code)
		}
		c, err := w.s.one(t.Context(), id)
		if err != nil || c.Status != wantStatus || w.notes.kinds() != wantKinds {
			t.Fatalf("%v %s %q, want %s %q", err, c.Status, w.notes.kinds(), wantStatus, wantKinds)
		}
	}
	look("up", "")
	page := func() string {
		var out prom.Page
		if err := w.s.Export(t.Context(), w.who, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := page(); !strings.Contains(got, `id="`+id+`"} 1`) || !strings.Contains(got, "gocker_check_response_seconds{") {
		t.Error(got)
	}
	status.Store(503)
	look("up", "") // once can be chance
	look("down", core.EventSiteDown)
	if got := page(); !strings.Contains(got, `id="`+id+`"} 0`) {
		t.Error(got)
	}
	look("down", core.EventSiteDown)
	status.Store(200)
	look("up", core.EventSiteDown+" "+core.EventSiteUp)

	var h struct {
		Points    []point
		Up        float64
		Incidents []incident
	}
	if code := w.do("GET", "/checks/"+id+"/history?range=1h", nil, &h); code != 200 || h.Up != 40 || len(h.Incidents) != 1 || h.Incidents[0].EndedAt == 0 || !strings.Contains(h.Incidents[0].Error, "503") || len(h.Points) != 12 {
		t.Errorf("%d %+v", code, h)
	}
	var list struct{ Items []view }
	if w.do("GET", "/checks", nil, &list); len(list.Items) != 1 || list.Items[0].Up != 40 || list.Items[0].Error != "" {
		t.Errorf("%+v", list)
	}
	status.Store(500)
	look("up", core.EventSiteDown+" "+core.EventSiteUp)
	look("down", core.EventSiteDown+" "+core.EventSiteUp+" "+core.EventSiteDown)
	// Another address starts from the beginning, and nobody is told that the old one is well again.
	if code := w.do("PUT", "/checks/"+id, gin.H{"url": site.URL + "/other", "expect": 500}, nil); code != 200 {
		t.Fatal(code)
	}
	look("up", core.EventSiteDown+" "+core.EventSiteUp+" "+core.EventSiteDown)
	if code := w.do("DELETE", "/checks/"+id, nil, nil); code != 200 {
		t.Fatal(code)
	}
	if code := w.do("GET", "/checks/"+id+"/history", nil, nil); code != 404 {
		t.Error(code)
	}
}

func TestAsk(t *testing.T) {
	w := setup(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(rw http.ResponseWriter, _ *http.Request) { _, _ = rw.Write([]byte("hello")) })
	mux.HandleFunc("/away", func(rw http.ResponseWriter, r *http.Request) { http.Redirect(rw, r, "/ok", http.StatusFound) })
	mux.HandleFunc("/loop", func(rw http.ResponseWriter, r *http.Request) { http.Redirect(rw, r, "/loop", http.StatusFound) })
	mux.HandleFunc("/slow", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	site := httptest.NewServer(mux)
	defer site.Close()
	secure := httptest.NewTLSServer(mux)
	defer secure.Close()
	gone := httptest.NewServer(mux)
	gone.Close()
	for _, c := range []struct {
		name string
		c    check
		want string // part of the reason, "" when all is well
	}{
		{"plain", check{URL: site.URL + "/ok"}, ""},
		{"a redirect is followed", check{URL: site.URL + "/away", Keyword: "hello"}, ""},
		{"or is itself the answer", check{URL: site.URL + "/away", Expect: 302}, ""},
		{"round and round", check{URL: site.URL + "/loop"}, "connection failed"},
		{"word missing", check{URL: site.URL + "/ok", Keyword: "bye"}, "does not contain"},
		{"not found", check{URL: site.URL + "/nope"}, "404"},
		{"other status", check{URL: site.URL + "/ok", Expect: 204}, "200 instead of 204"},
		{"too slow", check{URL: site.URL + "/slow", Timeout: 1}, "within 1 seconds"},
		{"nobody there", check{URL: gone.URL}, "Nothing listens"},
		{"strange certificate", check{URL: secure.URL + "/ok"}, "certificate"},
		{"metadata of a cloud", check{URL: "http://169.254.169.254/latest"}, "connection failed"},
	} {
		c.c.Method = "GET"
		if c.c.Timeout == 0 {
			c.c.Timeout = 5
		}
		if got := w.s.ask(t.Context(), c.c).why.EN; got != c.want && (c.want == "" || !strings.Contains(got, c.want)) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	roots := x509.NewCertPool()
	roots.AddCert(secure.Certificate())
	w.s.http = client(roots)
	if r := w.s.ask(t.Context(), check{URL: secure.URL + "/ok", Method: "GET", Timeout: 5}); !r.why.IsZero() || r.certUntil != secure.Certificate().NotAfter.UnixMilli() {
		t.Errorf("%+v", r)
	}
}

// A site that gives up after ten seconds is broken, not slow.
func TestFailuresAreNotSlowAnswers(t *testing.T) {
	w := setup(t)
	var made struct{ Item view }
	w.do("POST", "/checks", gin.H{"url": "example.com"}, &made)
	for _, r := range []result{{ms: 100}, {ms: 10000, why: core.Plain("too late")}, {ms: 200}} {
		c, err := w.s.one(t.Context(), made.Item.ID)
		if err == nil {
			err = w.s.note(t.Context(), c, r)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	var h struct{ Points []point }
	w.do("GET", "/checks/"+made.Item.ID+"/history?range=30d", nil, &h)
	if last := h.Points[len(h.Points)-1]; last.Total != 3 || last.Bad != 1 || last.Ms != 150 {
		t.Errorf("%+v", last)
	}
}

func TestCertificateEndsSoon(t *testing.T) {
	w := setup(t)
	var made struct{ Item view }
	w.do("POST", "/checks", gin.H{"url": "example.com"}, &made)
	if made.Item.URL != "https://example.com" || made.Item.Name != "example.com" {
		t.Errorf("%+v", made)
	}
	for _, days := range []int{40, 10, 10, 90, 5} {
		c, err := w.s.one(t.Context(), made.Item.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.s.note(t.Context(), c, result{ms: 5, certUntil: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, days).UnixMilli()}); err != nil {
			t.Fatal(err)
		}
		w.s.now = func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) }
	}
	if k := w.notes.kinds(); k != core.EventCertificate+" "+core.EventCertificate {
		t.Errorf("told about each certificate once: %q", k)
	}
}

func TestRunLooksByItself(t *testing.T) {
	w := setup(t)
	var seen atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { seen.Add(1) }))
	defer site.Close()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); w.s.Run(ctx) }()
	w.do("POST", "/checks", gin.H{"url": site.URL}, nil)
	w.do("POST", "/checks", gin.H{"url": site.URL, "enabled": false}, nil)
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if all, err := w.s.all(t.Context()); err == nil && len(all) == 2 && (all[0].Status == "up" || all[1].Status == "up") {
			break
		}
	}
	time.Sleep(300 * time.Millisecond)
	stop()
	<-done
	if n := seen.Load(); n != 1 {
		t.Errorf("looked %d times within the first minute", n)
	}
}

func TestRules(t *testing.T) {
	w := setup(t)
	for _, in := range []gin.H{
		{"url": ""}, {"url": "ftp://example.com"}, {"url": "https://a:b@example.com"}, {"url": "example.com", "every": 5},
		{"url": "example.com", "timeout": 99}, {"url": "example.com", "expect": 42}, {"url": "example.com", "fails": 0},
		{"url": "example.com", "method": "DELETE"}, {"url": "example.com", "method": "HEAD", "keyword": "x"},
	} {
		if code := w.do("POST", "/checks", in, nil); code != 400 {
			t.Errorf("%v: %d", in, code)
		}
	}
	w.who.Caps = []core.Cap{core.CapMonitoring}
	if code := w.do("GET", "/checks", nil, nil); code != 403 {
		t.Error(code)
	}
}

// A site of this panel that asks for a password is not down.
func TestGuardedSite(t *testing.T) {
	w := setup(t)
	site := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("pass"); err != nil || c.Value != "own" {
			rw.WriteHeader(401)
		}
	}))
	defer site.Close()
	asked := ""
	w.s.http = site.Client()
	w.s.o.Pass = func(host, _ string) *http.Cookie { asked = host; return &http.Cookie{Name: "pass", Value: "own"} }
	if r := w.s.ask(t.Context(), check{URL: site.URL, Method: "GET", Timeout: 5}); !r.why.IsZero() || asked != "127.0.0.1" {
		t.Errorf("%v, asked for %q", r.why, asked)
	}
	w.s.o.Pass = func(string, string) *http.Cookie { return nil }
	if r := w.s.ask(t.Context(), check{URL: site.URL, Method: "GET", Timeout: 5}); r.why.IsZero() {
		t.Error("somebody else's site must count as it is")
	}
}
