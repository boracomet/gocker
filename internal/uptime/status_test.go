package uptime

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store/storetest"
)

var noon = time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)

type answered struct {
	Item    statusPage
	URL     string
	Problem core.Text
	DNS     struct{ OK bool }
	Error   struct{ Code, Field string }
}

// published is a panel with one check, shown as "Shop", at noon.
func published(t *testing.T) (w *world, id string) {
	w = setup(t)
	w.who.Caps = append(w.who.Caps, core.CapSettings)
	w.s.now = func() time.Time { return noon }
	id = w.addCheck("db-7.internal")
	w.set(gin.H{"on": true, "host": "status.example.com", "items": []gin.H{{"id": id, "name": "Shop"}}}, "")
	return w, id
}

func (w *world) addCheck(name string) string {
	w.t.Helper()
	var made struct{ Item view }
	if code := w.do("POST", "/checks", gin.H{"name": name, "url": "http://10.0.0.7:5432/secret-path", "keyword": "hush"}, &made); code != 200 {
		w.t.Fatal(code)
	}
	return made.Item.ID
}

func (w *world) set(in gin.H, wantCode string) (out answered) {
	w.t.Helper()
	code := w.do("PUT", "/status-page", in, &out)
	if out.Error.Code != wantCode || (code == 200) != (wantCode == "") {
		w.t.Fatalf("%d %+v, want %q", code, out, wantCode)
	}
	return out
}

func (w *world) open(path, locale string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("Accept-Language", locale)
	rec := httptest.NewRecorder()
	w.s.ServeStatus(rec, r)
	return rec
}

func (w *world) sql(q string, args ...any) {
	w.t.Helper()
	if _, err := w.s.st.DB.ExecContext(w.t.Context(), q, args...); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) looked(id string, at time.Time, total, bad int) {
	w.t.Helper()
	w.sql(`INSERT INTO check_history (check_id, at, total, bad, ms) VALUES (?,?,?,?,1)`, id, at.UnixMilli(), total, bad)
}

func has(t *testing.T, page string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(page, s) {
			t.Errorf("%q is missing in\n%s", s, page)
		}
	}
}

func TestStatusOffAtFirst(t *testing.T) {
	w := setup(t)
	if w.s.StatusHost() != "" || w.open("/", "en").Code != 404 {
		t.Error("there is a page nobody asked for")
	}
	if code := w.do("GET", "/status-page", nil, nil); code != 403 {
		t.Error("without the right to change settings:", code)
	}
	w.who.Caps = append(w.who.Caps, core.CapSettings)
	id := w.addCheck("a")
	w.set(gin.H{"host": "status.example.com", "items": []gin.H{{"id": id, "name": "A"}}}, "")
	if w.s.StatusHost() != "" || w.open("/", "en").Code != 404 {
		t.Error("saved, but still off")
	}
}

func TestStatusShowsOnlyWhatWasChosen(t *testing.T) {
	w, id := published(t)
	hidden := w.addCheck("nobody-may-know")
	for _, c := range []string{id, hidden} {
		x, err := w.s.one(t.Context(), c)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := w.s.note(t.Context(), x, result{why: core.T("It answered with the error 500 from 10.0.0.7.", "x")}); err != nil {
				t.Fatal(err)
			}
			x, _ = w.s.one(t.Context(), c)
		}
	}
	rec := w.open("/", "en")
	page := rec.Body.String()
	has(t, page, "Shop", "Not reachable", "Something does not work right now.", "for 1 min, not over yet", "2026-05-10 12:00", `<html lang="en">`)
	for _, s := range []string{"internal", "10.0.0.7", "secret", "hush", "500", "nobody-may-know", id, hidden, "<script", "src=", "href=", "url("} {
		if strings.Contains(page, s) {
			t.Errorf("the page tells %q", s)
		}
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.HasPrefix(csp, "default-src 'none'") || strings.Contains(csp, "script") {
		t.Error(csp)
	}
	has(t, w.open("/", "tr").Body.String(), "Açılmıyor", `<html lang="tr">`)
	if got := w.open("/.env", "en"); got.Code != 404 {
		t.Error(got.Code)
	}
	r := httptest.NewRecorder()
	if w.s.ServeStatus(r, httptest.NewRequest("POST", "/", nil)); r.Code != http.StatusMethodNotAllowed {
		t.Error(r.Code)
	}
}

func TestStatusNinetyDays(t *testing.T) {
	w, id := published(t)
	w.looked(id, noon, 100, 0)
	w.looked(id, noon.Add(-24*time.Hour), 100, 0)
	w.looked(id, noon.Add(-10*24*time.Hour), 100, 1)
	w.looked(id, noon.Add(-10*24*time.Hour+slot), 9900, 0)
	page := func() string {
		w.s.made.Store(nil)
		return w.open("/", "en").Body.String()
	}
	has(t, page(), "100 % reachable in the last 2 days", "No outage was noticed in the last 2 days.") // older days are added up once a day
	for range 2 {                                                                                     // twice changes nothing
		if err := w.s.rollDays(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	has(t, page(), "99.99 % reachable in the last 11 days")

	// The history is gone after 30 days, the days stay, and one that is half deleted keeps its numbers.
	w.sql(`DELETE FROM check_history WHERE at = ?`, noon.Add(-10*24*time.Hour+slot).UnixMilli())
	if err := w.s.rollDays(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.s.now = func() time.Time { return noon.Add(79 * 24 * time.Hour) }
	has(t, page(), "99.99 % reachable in the last 90 days")
	w.s.now = func() time.Time { return noon.Add(100 * 24 * time.Hour) }
	if err := w.s.rollDays(t.Context()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := w.s.st.DB.QueryRow(`SELECT COUNT(*) FROM check_days WHERE day < ?`, noon.UnixMilli()-24*3600_000).Scan(&n); err != nil || n != 0 {
		t.Error("old days stay:", n, err)
	}
}

func TestStatusAddsUpDaysBeforeDeleting(t *testing.T) {
	w, id := published(t)
	w.sql(`UPDATE checks SET enabled=0`)
	w.looked(id, noon.Add(-40*24*time.Hour), 10, 5) // Gocker was off since
	w.sql(`INSERT INTO check_incidents (id, check_id, started_at, ended_at) VALUES ('i', ?, ?, ?)`, id, noon.Add(-40*24*time.Hour).UnixMilli(), noon.Add(-40*24*time.Hour+90*time.Minute).UnixMilli())
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { w.s.Run(ctx); close(done) }()
	count := func(q string) (n int) {
		if err := w.s.st.DB.QueryRow(q).Scan(&n); err != nil {
			t.Error(err)
		}
		return n
	}
	for end := time.Now().Add(20 * time.Second); count(`SELECT COUNT(*) FROM check_history`) > 0 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	<-done
	if count(`SELECT COUNT(*) FROM check_history`) != 0 || count(`SELECT COALESCE(SUM(bad), 0) FROM check_days`) != 5 {
		t.Error("what was seen 40 days ago is lost")
	}
	has(t, w.open("/", "en").Body.String(), "50 % reachable in the last 41 days", "1 h 30 min", "Not checked right now")
}

func TestStatusIsHonest(t *testing.T) {
	now := noon
	at := func(ago time.Duration) int64 { return now.Add(-ago).UnixMilli() }
	why := core.T("a", "b")
	for name, c := range map[string]struct {
		check
		want string
	}{
		"works":                       {check{Enabled: true, Status: statusUp, Every: 60, LastAt: at(time.Minute)}, statusUp},
		"one look failed":             {check{Enabled: true, Status: statusUp, Every: 60, LastAt: at(time.Minute), Failed: 1, Error: why}, statusUp},
		"down":                        {check{Enabled: true, Status: statusDown, Every: 60, LastAt: at(time.Minute), Failed: 2, Error: why}, statusDown},
		"paused":                      {check{Status: statusUp, Every: 60, LastAt: at(time.Minute)}, statusNew},
		"nobody looked for long":      {check{Enabled: true, Status: statusUp, Every: 60, LastAt: at(time.Hour)}, statusNew},
		"the panel has no internet":   {check{Enabled: true, Status: statusUp, Every: 60, LastAt: at(time.Minute), Error: noLine}, statusNew},
		"failed, then no internet":    {check{Enabled: true, Status: statusUp, Every: 60, LastAt: at(time.Minute), Failed: 1, Error: noLine}, statusNew},
		"changed, looks again now":    {check{Enabled: true, Status: statusUp, Every: 60}, statusUp},
		"new, nobody looked so far":   {check{Enabled: true, Status: statusNew, Every: 60}, statusNew},
		"looked at only once an hour": {check{Enabled: true, Status: statusUp, Every: 3600, LastAt: at(time.Hour)}, statusUp},
	} {
		if got := known(c.check, now); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
	f := &facts{checks: []fact{{state: statusUp}, {state: statusNew}}}
	if mood, _ := f.summary(); mood != statusNew {
		t.Error("everything works, although nobody knows about one")
	}
	c := fact{}
	c.days[shownDays-1] = dayFact{100000, 1}
	if got := c.share().EN; got != "99.99 % reachable today" {
		t.Error(got)
	}
}

func TestStatusIsMadeOnceForARush(t *testing.T) {
	w, _ := published(t)
	first := w.open("/", "en").Body.String()
	made := w.s.made.Load()
	var all sync.WaitGroup
	for range 50 {
		all.Go(func() {
			if w.open("/", "en").Body.String() != first {
				t.Error("another page")
			}
		})
	}
	all.Wait()
	if w.s.made.Load() != made {
		t.Error("made again for a visitor")
	}

	// It got old, and somebody makes it anew right now: nobody else waits for that.
	w.s.now = func() time.Time { return noon.Add(time.Minute) }
	w.s.making.Lock()
	if w.open("/", "en").Body.String() != first {
		t.Error("another page")
	}
	w.s.making.Unlock()
	if w.open("/", "en"); w.s.made.Load() == made {
		t.Error("never made again")
	}
}

func TestStatusWithoutDatabase(t *testing.T) {
	storetest.FileOnly(t)
	w, _ := published(t)
	first := w.open("/", "en").Body.String()
	_ = w.s.st.Close()
	w.s.now = func() time.Time { return noon.Add(time.Minute) }
	if got := w.open("/", "en"); got.Code != 200 || got.Body.String() != first {
		t.Error("the last page is gone:", got.Code)
	}
	w.s.now = func() time.Time { return noon.Add(time.Hour) }
	if got := w.open("/", "en"); got.Code != 503 || got.Header().Get("Cache-Control") != "no-store" {
		t.Error("an old page passes as new:", got.Code)
	}
}

// While the database is away the visitors of a rush do not line up to ask it one after the other.
func TestStatusAsksABrokenDatabaseRarely(t *testing.T) {
	w, _ := published(t)
	w.sql(`ALTER TABLE check_days RENAME TO away`)
	if got := w.open("/", "en").Code; got != 503 {
		t.Fatal(got)
	}
	w.sql(`ALTER TABLE away RENAME TO check_days`)
	if got := w.open("/", "en").Code; got != 503 {
		t.Error("asked again for the next visitor:", got)
	}
	w.s.now = func() time.Time { return noon.Add(pause) }
	if got := w.open("/", "en").Code; got != 200 {
		t.Error("still not shown:", got)
	}
}

func TestStatusSaysWhenOutagesAreLeftOut(t *testing.T) {
	w, id := published(t)
	for i := range maxShown + 1 {
		if i == maxShown {
			w.s.made.Store(nil)
			if strings.Contains(w.open("/", "en").Body.String(), "newest") {
				t.Error("nothing is left out yet")
			}
		}
		at := noon.Add(-time.Duration(i+1) * time.Hour).UnixMilli()
		w.sql(`INSERT INTO check_incidents (id, check_id, started_at, ended_at) VALUES (?, ?, ?, ?)`, core.NewID("inc"), id, at, at+60_000)
	}
	w.s.made.Store(nil)
	page := w.open("/", "en").Body.String()
	has(t, page, "Only the 50 newest outages are shown.")
	if n := strings.Count(page, "1 min"); n != maxShown {
		t.Error(n)
	}
}

func TestStatusChanges(t *testing.T) {
	w, id := published(t)
	w.open("/", "en")
	in := gin.H{"on": true, "host": "status.example.com", "title": "Ours", "message": "We move <b>today</b>.", "items": []gin.H{{"id": id, "name": "Shop"}}}
	if got := w.set(in, "").Item; got.MessageAt != noon.UnixMilli() {
		t.Error(got)
	}
	has(t, w.open("/", "en").Body.String(), "<title>Ours</title>", "We move &lt;b&gt;today&lt;/b&gt;.", "Written on 2026-05-10 12:00") // at once
	w.s.now = func() time.Time { return noon.Add(time.Hour) }
	if got := w.set(in, "").Item; got.MessageAt != noon.UnixMilli() {
		t.Error("the same words look new", got)
	}

	in["items"] = []gin.H{{"id": id, "name": " "}}
	w.set(in, "bad_item_name")
	in["items"] = []gin.H{{"id": "chk_gone", "name": "x"}}
	w.set(in, "no_check")
	in["items"] = []gin.H{}
	w.set(in, "no_items")

	// The name of the page stays free for the page itself, and only for that.
	w.s.o.Free = func(_ context.Context, typed, mine string) (string, error) {
		typed = strings.TrimPrefix(typed, "https://")
		if typed != "news.example.com" && (typed == "" || typed != mine) {
			return "", core.Bad("host", "taken", core.T("a", "b"))
		}
		return typed, nil
	}
	in["items"] = []gin.H{{"id": id, "name": "Shop"}}
	w.set(in, "")
	in["host"] = "https://status.example.com"
	if got := w.set(in, "").Item.Host; got != "status.example.com" {
		t.Error("typed in another way:", got)
	}
	in["host"] = "blog.example.com"
	w.set(in, "taken")
	in["host"] = ""
	w.set(in, "taken")
	in["host"] = "news.example.com"
	if w.set(in, ""); w.s.StatusHost() != "news.example.com" {
		t.Error(w.s.StatusHost())
	}

	// While it is off an app may take the name. Turning the page on again must not take it back.
	in["on"] = false
	w.set(in, "")
	free := w.s.o.Free
	w.s.o.Free = func(context.Context, string, string) (string, error) {
		return "", core.Bad("host", "taken", core.T("a", "b"))
	}
	in["on"] = true
	if w.set(in, "taken"); w.s.StatusHost() != "" {
		t.Error("the page took the name of an app")
	}
	w.s.o.Free = free
	w.set(in, "")

	// It is still there after a restart, and a deleted check disappears from it.
	if again := New(w.s.o); again.StatusHost() != "news.example.com" {
		t.Error("forgotten")
	}
	w.do("DELETE", "/checks/"+id, nil, nil)
	w.s.made.Store(nil)
	if page := w.open("/", "en").Body.String(); strings.Contains(page, "Shop") || strings.Contains(page, "Everything works") {
		t.Error(page)
	}
	var out answered
	if w.do("GET", "/status-page", nil, &out); len(out.Item.Items) != 0 || !out.Item.On {
		t.Errorf("%+v", out)
	}
}

func TestStatusKeepsTheOldChoiceWhenSavingFails(t *testing.T) {
	storetest.FileOnly(t)
	w, id := published(t)
	w.s.o.Free = func(context.Context, string, string) (string, error) { return "", errors.New("away") }
	if code := w.do("PUT", "/status-page", gin.H{"on": true, "host": "b.example.com", "items": []gin.H{{"id": id, "name": "B"}}}, nil); code < 500 || w.s.StatusHost() != "status.example.com" {
		t.Error(code, w.s.StatusHost())
	}
}
