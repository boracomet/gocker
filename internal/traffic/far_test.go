package traffic

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/proxy"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

type farAnswer struct {
	AsOf           int64
	MissingSeconds int64
	Points         []point
	Total          point
	Paths          []pathItem
}

func TestFar(t *testing.T) {
	ctx := t.Context()
	box, err := secret.Open(t.TempDir(), "test")
	must(t, err)
	st, err := store.Open(storetest.Source(t, filepath.Join(t.TempDir(), "x.db")), box)
	must(t, err)
	defer st.Close()
	_, err = st.DB.ExecContext(ctx, `INSERT INTO servers (id, name, host, port, username, host_key, created_at) VALUES ('srv', 'Far', 'h', 22, 'root', 'k', 1)`)
	must(t, err)
	must(t, st.CreateApp(ctx, core.App{ID: "a", Slug: "a", Name: "A", Source: core.SourceImage, Driver: core.DriverDocker, ServerID: "srv"}, nil, nil))
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	_, err = st.DB.ExecContext(ctx, `UPDATE apps SET created_at=?`, now.Add(-40*time.Minute).UnixMilli())
	must(t, err)
	begin := func() *Service {
		s := New(st)
		s.now = func() time.Time { return now }
		s.Aside = func(context.Context, core.App) (string, bool) { return "Far", true }
		return s
	}
	s := begin()
	ask := func() (a farAnswer) {
		t.Helper()
		r := gin.New()
		s.Routes(nil, r.Group("", func(c *gin.Context) { httpx.SetUser(c, &core.Principal{UserID: "u", Caps: []core.Cap{core.CapAll}}) }))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/apps/a/traffic?range=1h", nil))
		if w.Code != 200 {
			t.Fatal(w.Body)
		}
		must(t, json.Unmarshal(w.Body.Bytes(), &a))
		return a
	}
	if a := ask(); a.AsOf != 0 || a.MissingSeconds != 40*60 || !a.Points[len(a.Points)-2].Missing || a.Points[0].Missing {
		t.Errorf("nobody counted yet: %+v", a)
	}
	times := make([]int64, len(bounds)+1)
	times[3] = 30
	tally := func(from, to time.Duration, n int64) core.Tally {
		at := now.Add(to).Unix()
		x := core.Tally{Server: "srv", From: now.Add(from).Unix(), To: at, Apps: []string{"a", "gone"}}
		if n > 0 {
			x.Rows = []core.TallyRow{{App: "a", Path: "/posts/%C3%A7", At: at / 60 * 60, Requests: n, Failed: 3, Bytes: 100, Took: 900, Times: times}, {App: "gone", At: at, Requests: 1, Times: times}}
		}
		return x
	}
	first := tally(-11*time.Minute, -10*time.Minute, 30)
	s.Count(first)
	s.Count(first)
	s.Count(tally(-10*time.Minute, -9*time.Minute, 0))
	if s.Taken(ctx, "srv") != 0 {
		t.Error("the server would throw away what is only in memory")
	}
	// The panel ends before it wrote anything down, and gets the same again.
	s = begin()
	s.Count(first)
	s.flush(ctx)
	if got := s.Taken(ctx, "srv"); got != first.To {
		t.Errorf("taken: %d", got)
	}
	s = begin()
	s.Count(first)
	s.Count(tally(-10*time.Minute, 0, 30))
	a := ask()
	if a.Total.Requests != 60 || a.Total.Failed != 6 || a.Total.Bytes != 200 || a.AsOf != now.UnixMilli() {
		t.Errorf("each counts once: %+v", a)
	}
	if a.MissingSeconds != 29*60 || a.Points[len(a.Points)-2].Missing {
		t.Errorf("only the time before the first sum is unknown, a quiet one is not: %d %+v", a.MissingSeconds, a.Points)
	}
	if len(a.Paths) != 1 || a.Paths[0].Path != "/posts/ç" {
		t.Errorf("%+v", a.Paths)
	}
	if failed, slow, ok := s.Recent("a"); !ok || failed != 10 || slow < 20 || slow > 35 {
		t.Errorf("a warning needs this: %v %v %v", failed, slow, ok)
	}

	// The server says nothing for a while, and then that it lost something.
	now = now.Add(30 * time.Minute)
	if a := ask(); a.MissingSeconds < 30*60 || !a.Points[len(a.Points)-2].Missing {
		t.Errorf("silence is no zero: %+v", a)
	}
	s.Count(tally(-10*time.Minute, 0, 1))
	a = ask()
	missing := 0
	for _, p := range a.Points {
		if p.Missing {
			missing++
		}
	}
	if missing < 4 || a.Points[len(a.Points)-2].Missing || a.Total.Requests != 61 {
		t.Errorf("%d missing: %+v", missing, a)
	}

	// The database does not answer for a moment: nothing is lost, and the server is not told that it may forget.
	before := s.Taken(ctx, "srv")
	s.Count(tally(0, time.Second, 5))
	cut, cancel := context.WithCancel(ctx)
	cancel()
	s.saveFar(cut)
	if s.Taken(ctx, "srv") != before {
		t.Error("not written down, but thrown away there")
	}
	s.Count(tally(time.Second, 2*time.Second, 5))
	if a := ask(); a.Total.Requests != 71 {
		t.Errorf("%+v", a.Total)
	}
}

// An app that moves to a server was counted here before.
func TestFarAfterMove(t *testing.T) {
	ctx := t.Context()
	box, err := secret.Open(t.TempDir(), "test")
	must(t, err)
	st, err := store.Open(storetest.Source(t, filepath.Join(t.TempDir(), "x.db")), box)
	must(t, err)
	defer st.Close()
	_, err = st.DB.ExecContext(ctx, `INSERT INTO servers (id, name, host, port, username, host_key, created_at) VALUES ('srv', 'Far', 'h', 22, 'root', 'k', 1)`)
	must(t, err)
	must(t, st.CreateApp(ctx, core.App{ID: "a", Slug: "a", Name: "A", Source: core.SourceImage, Driver: core.DriverDocker, ServerID: "srv"}, nil, nil))
	_, err = st.DB.ExecContext(ctx, `UPDATE apps SET created_at=1`)
	must(t, err)
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	s := New(st)
	s.now = func() time.Time { return now }
	s.Seen(proxy.Visit{AppID: "a", Path: "/", Status: 200, Took: 1})
	now = now.Add(5 * time.Minute)
	s.flush(ctx)
	s.Count(core.Tally{Server: "srv", From: now.Unix(), To: now.Unix() + 1, Apps: []string{"a"}})
	s.flush(ctx)
	if gaps, err := s.gaps(ctx, "a", 0); err != nil || len(gaps) != 0 {
		t.Errorf("%v %v", gaps, err)
	}
}

func TestCovered(t *testing.T) {
	gaps := []gap{{50, 80}, {10, 30}, {20, 40}, {15, 18}}
	for _, x := range []struct{ from, to, want int64 }{{0, 100, 60}, {0, 10, 0}, {25, 60, 25}, {90, 100, 0}} {
		if got := covered(gaps, x.from, x.to); got != x.want {
			t.Errorf("%+v: %d", x, got)
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(errors.Join(errors.New(t.Name()), err))
	}
}
