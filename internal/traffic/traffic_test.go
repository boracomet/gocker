package traffic

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/prom"
	"github.com/boracomet/gocker/internal/proxy"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

func TestTraffic(t *testing.T) {
	box, err := secret.Open(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, filepath.Join(t.TempDir(), "x.db")), box)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.CreateApp(t.Context(), core.App{ID: "a", Slug: "a", Name: "A", Source: core.SourceImage, Driver: core.DriverDocker}, nil, nil); err != nil {
		t.Fatal(err)
	}
	s := New(st)
	now := time.Date(2026, 12, 24, 10, 1, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	see := func(n int, path string, status int, took time.Duration) {
		for range n {
			s.Seen(proxy.Visit{AppID: "a", Path: path, Status: status, Bytes: 10, Took: took})
		}
	}
	see(90, "/posts/17", 200, 8*time.Millisecond)
	see(5, "/slow", 500, 1200*time.Millisecond)
	see(5, "/nothing", 404, time.Millisecond)
	s.Seen(proxy.Visit{AppID: "gone", Path: "/", Status: 200, Took: 1})
	if failed, slow, ok := s.Recent("a"); !ok || failed != 5 || slow < 5 || slow > 1500 {
		t.Errorf("recent: %v %v %v", failed, slow, ok)
	}
	s.flush(t.Context())
	see(1, "/posts/18", 200, 0) // the same five minutes again, over a connection that stays open

	p := &core.Principal{UserID: "u", Caps: []core.Cap{core.CapAll}}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	s.Routes(nil, r.Group("", func(c *gin.Context) { httpx.SetUser(c, p) }))
	ask := func(url string, out any) int {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", url, nil))
		_ = json.Unmarshal(w.Body.Bytes(), out)
		return w.Code
	}
	var a struct {
		Aside  string
		Points []point
		Total  point
		Paths  []pathItem
	}
	for _, rng := range []string{"1h", "24h", "7d", "30d"} {
		if code := ask("/apps/a/traffic?range="+rng, &a); code != 200 || a.Total.Requests != 101 || a.Total.Failed != 5 || a.Total.Refused != 5 || a.Total.Bytes != 1010 || a.Total.P50 > 10 || a.Total.P99 < 1000 {
			t.Errorf("%s: %d %+v", rng, code, a.Total)
		}
		if last := a.Points[len(a.Points)-1]; last.Requests != 101 || len(a.Points) > 60 {
			t.Errorf("%s: %d points, the last is %+v", rng, len(a.Points), last)
		}
	}
	s.Aside = func(context.Context, core.App) (string, bool) { return "web-2", true }
	if ask("/apps/a/traffic", &a); a.Aside != "web-2" {
		t.Error("nobody hears that the visitors go somewhere else")
	}
	if len(a.Paths) != 3 || a.Paths[0].Path != "/slow" || a.Paths[1].Path != "/posts/*" || a.Paths[1].Requests != 91 {
		t.Errorf("%+v", a.Paths)
	}
	var page prom.Page
	if err := s.Export(t.Context(), p, &page); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`requests_total{app="a",result="ok"} 91`, `requests_total{app="a",result="failed"} 5`, `response_bytes_total{app="a"} 1010`,
		`response_seconds_bucket{app="a",le="0.01"} 95`, `response_seconds_bucket{app="a",le="+Inf"} 100`, `response_seconds_sum{app="a"} 6.725`} {
		if !strings.Contains(page.String(), "gocker_app_"+want+"\n") {
			t.Errorf("%s is missing in\n%s", want, page.String())
		}
	}
	now = now.Add(time.Hour)
	if _, _, ok := s.Recent("a"); ok {
		t.Error("an hour ago is not recent")
	}
	if code := ask("/apps/a/traffic?range=2y", &a); code != 400 {
		t.Error(code)
	}
	p.Caps = nil
	if code := ask("/apps/a/traffic", &a); code != 404 {
		t.Errorf("somebody else sees it: %d", code)
	}
}

func TestVersionsAreCountedApart(t *testing.T) {
	box, err := secret.Open(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, filepath.Join(t.TempDir(), "x.db")), box)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.CreateApp(t.Context(), core.App{ID: "a", Slug: "a", Name: "A", Source: core.SourceImage, Driver: core.DriverDocker}, nil, nil); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"old", "new"} {
		if _, err := st.DB.ExecContext(t.Context(), `INSERT INTO deployments (id, app_id, number, status, trigger, created_at) VALUES (?,?,?,?,?,?)`, id, "a", i+1, "live", "manual", i+1); err != nil {
			t.Fatal(err)
		}
	}
	s := New(st)
	now := time.Date(2026, 12, 24, 10, 1, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	see := func(n int, version string, status int) {
		for range n {
			s.Seen(proxy.Visit{AppID: "a", Version: version, Path: "/", Status: status, Bytes: 10, Took: 8 * time.Millisecond})
		}
	}
	see(7, "", 200) // before the second one started
	see(90, "old", 200)
	see(8, "new", 200)
	s.flush(t.Context())
	see(2, "new", 500) // the same five minutes again
	see(1, "gone", 200)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	s.Routes(nil, r.Group("", func(c *gin.Context) { httpx.SetUser(c, &core.Principal{UserID: "u", Caps: []core.Cap{core.CapAll}}) }))
	ask := func(more string) (a struct {
		Total    point
		Versions []versionItem
	}) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/apps/a/traffic?range=1h"+more, nil))
		if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || w.Code != 200 || a.Versions == nil {
			t.Fatalf("%d %v %s", w.Code, err, w.Body)
		}
		return a
	}
	a := ask("")
	if a.Total.Requests != 108 || a.Total.Failed != 2 {
		t.Errorf("the app: %+v", a.Total)
	}
	if v := a.Versions; len(v) != 2 || v[0].Deployment != "new" || v[0].Requests != 10 || v[0].Failed != 2 || v[0].Bytes != 100 ||
		v[1].Deployment != "old" || v[1].Requests != 90 || v[1].Failed != 0 || v[1].P95 < 5 || v[1].P95 > 10 {
		t.Errorf("%+v", v)
	}
	// Compared from a moment on, only what came since then counts, and the chart stays whole.
	begin := now
	now = now.Add(10 * time.Minute)
	see(3, "new", 200)
	a = ask(fmt.Sprintf("&since=%d", now.UnixMilli()))
	if len(a.Versions) != 1 || a.Versions[0].Deployment != "new" || a.Versions[0].Requests != 3 || a.Total.Requests < 100 {
		t.Errorf("since the second time: %+v, in all %+v", a.Versions, a.Total)
	}
	if a, all := ask(fmt.Sprintf("&since=%d", begin.UnixMilli())), ask(""); len(a.Versions) != len(all.Versions) || a.Versions[0].Requests != all.Versions[0].Requests || a.Versions[0].Requests != 13 {
		t.Errorf("since the beginning: %+v, want %+v", a.Versions, all.Versions)
	}

	now = now.Add(2 * time.Hour)
	if a := ask(""); len(a.Versions) != 0 {
		t.Errorf("two hours later: %+v", a.Versions)
	}
}

func TestNumbersSurviveAFailedWrite(t *testing.T) {
	box, err := secret.Open(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, filepath.Join(t.TempDir(), "x.db")), box)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, id := range []string{"a", "b"} {
		if err := st.CreateApp(t.Context(), core.App{ID: id, Slug: id, Name: id, Source: core.SourceImage, Driver: core.DriverDocker}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	s := New(st)
	see := func(app string) {
		s.Seen(proxy.Visit{AppID: app, Path: "/", Status: 200, Bytes: 10, Took: 8 * time.Millisecond})
	}
	see("a")
	gone, cancel := context.WithCancel(t.Context())
	cancel() // like a browser that leaves while the page is made, or a full disk
	s.flush(gone)
	see("a")
	see("b")
	s.flush(t.Context())
	var n, bytes int64
	if err := st.DB.QueryRow(`SELECT SUM(requests), SUM(bytes) FROM traffic WHERE app_id='a'`).Scan(&n, &bytes); err != nil || n != 2 || bytes != 20 {
		t.Errorf("%d visits with %d bytes, %v", n, bytes, err)
	}

	if err := st.DeleteApp(t.Context(), "b"); err != nil {
		t.Fatal(err)
	}
	s.forget(t.Context())
	if s.apps["a"] == nil || s.apps["b"] != nil {
		t.Error("only what belongs to a deleted app is forgotten")
	}
}
