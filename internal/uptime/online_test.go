package uptime

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
)

// When the panel's own machine has no internet, no site is called down for it.
func TestOwnLineIsGone(t *testing.T) {
	w := setup(t)
	now := time.UnixMilli(1_700_000_000_000)
	w.s.now = func() time.Time { return now }
	open, knocks := true, 0
	w.s.knock = func(context.Context) bool { knocks++; return open }
	var made struct{ Item view }
	w.do("POST", "/checks", gin.H{"url": "https://example.com", "fails": 1}, &made)
	settle := func(r result, status string, bad bool, kinds string) {
		t.Helper()
		now = now.Add(time.Minute)
		c, err := w.s.one(t.Context(), made.Item.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.s.settle(t.Context(), c, r); err != nil {
			t.Fatal(err)
		}
		c, _ = w.s.one(t.Context(), c.ID)
		if c.Status != status || !c.Error.IsZero() != bad || c.LastAt != now.UnixMilli() || w.notes.kinds() != kinds {
			t.Fatalf("%s %q %q, want %s %q", c.Status, c.Error.EN, w.notes.kinds(), status, kinds)
		}
	}
	good, silent := result{public: true}, result{away: true, why: core.T("No answer.", "Yanıt yok.")}
	settle(good, "up", false, "")
	settle(good, "up", false, "")
	if knocks != 1 {
		t.Errorf("asked %d times whether the doors can be reached", knocks)
	}
	open = false
	for range 10 {
		settle(silent, "up", true, "")
	}
	if c, _ := w.s.one(t.Context(), made.Item.ID); c.Failed != 0 || !strings.Contains(c.Error.EN, "no internet") {
		t.Errorf("%d %s", c.Failed, c.Error.EN)
	}
	// A restart in the middle: it is known that the doors can be reached.
	again := New(w.s.o)
	again.now, again.knock = w.s.now, w.s.knock
	w.s = again
	for range 5 {
		settle(silent, "up", true, "")
	}
	open = true
	settle(good, "up", false, core.EventSiteDown)
	if e := w.notes.list[0]; e.Severity != core.SeverityWarning || !strings.Contains(e.Body.EN, "5 minutes") {
		t.Errorf("%+v", e)
	}
	// The line is fine, the site is not.
	settle(silent, "down", true, core.EventSiteDown+" "+core.EventSiteDown)
}

// In a network that keeps connections in, the silence of the doors says nothing.
func TestClosedNetworkStillTells(t *testing.T) {
	w := setup(t)
	w.s.knock = func(context.Context) bool { return false }
	c := check{ID: "c", URL: "http://x.example", Status: "up", Fails: 1}
	if _, err := w.s.st.DB.Exec(`INSERT INTO checks (id, name, url, method, every, timeout, expect, keyword, fails, enabled, status, created_at) VALUES ('c','x','http://x.example','GET',60,10,0,'',1,1,'up',1)`); err != nil {
		t.Fatal(err)
	}
	w.s.prove(t.Context())
	if err := w.s.settle(t.Context(), c, result{away: true, why: core.T("No answer.", "Yanıt yok.")}); err != nil || w.notes.kinds() != core.EventSiteDown {
		t.Fatal(err, w.notes.kinds())
	}
}

// The panel moved into such a network, or it was closed later: what was known about the doors is no longer true.
func TestNetworkThatWasClosedLater(t *testing.T) {
	for name, restart := range map[string]bool{"moved": true, "closed while it runs": false} {
		w := setup(t)
		now, open := time.UnixMilli(1_700_000_000_000), true
		w.s.now, w.s.knock = func() time.Time { return now }, func(context.Context) bool { return open }
		if _, err := w.s.st.DB.Exec(`INSERT INTO checks (id, name, url, method, every, timeout, expect, keyword, fails, enabled, status, created_at) VALUES ('c','x','http://x.example','GET',60,10,0,'',1,1,'up',1)`); err != nil {
			t.Fatal(err)
		}
		look := func(r result) {
			t.Helper()
			now = now.Add(time.Minute)
			c, err := w.s.one(t.Context(), "c")
			if err == nil {
				err = w.s.settle(t.Context(), c, r)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		good, silent := result{public: true}, result{away: true, why: core.T("No answer.", "Yanıt yok.")}
		look(good)
		open = false
		if restart {
			again := New(w.s.o)
			again.now, again.knock = w.s.now, w.s.knock
			w.s = again
		} else {
			for range 3 {
				look(silent) // here the doors are believed
			}
		}
		look(good)
		if w.notes.kinds() != "" {
			t.Errorf("%s: a break that never was: %+v", name, w.notes.list)
		}
		look(silent)
		if w.notes.kinds() != core.EventSiteDown || w.notes.list[0].Severity != core.SeverityCritical {
			t.Errorf("%s: the outage stays hidden: %+v", name, w.notes.list)
		}
	}
}

func TestWhatALookProves(t *testing.T) {
	w := setup(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
	if r := w.s.ask(t.Context(), check{URL: "http://" + l.Addr().String(), Method: "GET", Timeout: 5}); r.why.IsZero() || r.away || r.public {
		t.Errorf("a silent address of one's own network is not about the internet: %+v", r)
	}
	w.s.http.Transport = trip(func(*http.Request) (*http.Response, error) {
		return nil, &net.DNSError{Err: "no such host", Name: "example.com"}
	})
	if r := w.s.ask(t.Context(), check{URL: "http://example.com", Method: "GET", Timeout: 5}); !r.away {
		t.Errorf("a name that cannot be looked up may be the line: %+v", r)
	}
	for at, want := range map[string]bool{"1.1.1.1:443": true, "[2606:4700::1111]:443": true, "10.0.0.1:80": false, "100.64.1.1:80": false, "[fd00::1]:80": false, "127.0.0.1:80": false, "x": false} {
		if outside(at) != want {
			t.Error(at)
		}
	}
}

type trip func(*http.Request) (*http.Response, error)

func (f trip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A server that asks for a password or shows the maintenance page does what its owner wants.
func TestSiteThatIsClosedOnPurpose(t *testing.T) {
	w := setup(t)
	var status atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(int(status.Load())) }))
	defer site.Close()
	w.s.o.Refuses = func(_ context.Context, host, _ string, status int) bool { return host == "127.0.0.1" && status == 503 }
	for _, c := range []struct {
		status int32
		c      check
		ok     bool
	}{
		{503, check{}, true}, {503, check{Expect: 200, Keyword: "welcome"}, true}, {503, check{Expect: 503}, true},
		{500, check{}, false}, {401, check{}, false}, {200, check{Keyword: "welcome"}, false},
	} {
		status.Store(c.status)
		c.c.URL, c.c.Method, c.c.Timeout = site.URL, "GET", 5
		if r := w.s.ask(t.Context(), c.c); r.why.IsZero() != c.ok {
			t.Errorf("%d %+v: %s", c.status, c.c, r.why.EN)
		}
	}
}

func TestSignOfLife(t *testing.T) {
	w := setup(t)
	var signs atomic.Int32
	var refuse atomic.Bool
	service := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if refuse.Load() || r.URL.Path != "/secret-token" {
			rw.WriteHeader(404)
			return
		}
		signs.Add(1)
	}))
	defer service.Close()
	well := true
	w.s.o.Well = func() bool { return well }
	var l life
	if w.do("GET", "/heartbeat", nil, &l); l != (life{}) {
		t.Errorf("%+v", l)
	}
	if code := w.do("PUT", "/heartbeat", gin.H{"url": "nonsense"}, nil); code != 400 {
		t.Error(code)
	}
	if code := w.do("PUT", "/heartbeat", gin.H{"url": service.URL + "/secret-token"}, &l); code != 200 || l.LastAt == 0 || l.Problem != "" || !strings.HasPrefix(service.URL, "http://"+l.Host) || signs.Load() != 1 {
		t.Fatalf("%d %+v", code, l)
	}
	var raw string
	if err := w.s.st.DB.QueryRow(`SELECT value FROM settings WHERE key=?`, settingLife).Scan(&raw); err != nil || strings.Contains(raw, "secret-token") {
		t.Error("the address lies open in the database", raw, err)
	}
	at := service.URL + "/secret-token"
	well = false
	if why := w.s.sign(t.Context(), at); why.IsZero() || signs.Load() != 1 {
		t.Error("a sign although the web server does not listen")
	}
	well = true
	refuse.Store(true)
	if why := w.s.sign(t.Context(), at); why.IsZero() {
		t.Error("nobody hears that the service refused it")
	}
	l = life{}
	if w.do("GET", "/heartbeat", nil, &l); l.Problem == "" || strings.Contains(l.Problem, "secret") {
		t.Errorf("%+v", l)
	}
	refuse.Store(false)
	if _, err := w.s.st.DB.Exec(`DROP TABLE settings`); err != nil {
		t.Fatal(err)
	}
	if why := w.s.sign(t.Context(), at); why.IsZero() || signs.Load() != 1 {
		t.Error("a sign although nothing can be written")
	}
	w.who.Caps = nil
	if code := w.do("GET", "/heartbeat", nil, nil); code != 403 {
		t.Error(code)
	}
}

// Without an address nothing runs, and the loop ends with the panel.
func TestLifeLoopEnds(t *testing.T) {
	w := setup(t)
	ctx, cancel := context.WithCancelCause(t.Context())
	done := make(chan struct{})
	go func() { w.s.runLife(ctx); close(done) }()
	w.do("PUT", "/heartbeat", gin.H{"url": ""}, nil)
	cancel(errors.New("over"))
	<-done
}

// A sleeping app answers our own checks without being woken. That is neither an outage nor a good answer.
func TestSleepingAppIsNotDown(t *testing.T) {
	w := setup(t)
	var asleep atomic.Bool
	site := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			http.Redirect(rw, r, "/", http.StatusFound)
		} else if asleep.Load() {
			rw.Header().Set("Gocker-Asleep", "1")
			rw.WriteHeader(503)
		}
	}))
	defer site.Close()
	ours := true
	var asked []string
	w.s.o.Pass = func(_, path string) *http.Cookie {
		if asked = append(asked, path); !ours {
			return nil
		}
		return &http.Cookie{Name: "pass", Value: "x"}
	}
	c := check{ID: "c", Name: "Shop", URL: site.URL + "/old", Method: "GET", Every: 60, Timeout: 5, Fails: 1, Enabled: true, Status: statusNew}
	if _, err := w.s.st.DB.Exec(`INSERT INTO checks (id, name, url, method, every, timeout, expect, keyword, fails, enabled, status, since, failed, error, last_at, last_ms, cert_until, cert_told, created_at) VALUES ('c','Shop',?,'GET',60,5,0,'',1,1,'new',0,0,'{}',0,0,0,0,1)`, c.URL); err != nil {
		t.Fatal(err)
	}
	look := func() check {
		t.Helper()
		if err := w.s.look(context.Background(), c); err != nil {
			t.Fatal(err)
		}
		var err error
		if c, err = w.s.one(context.Background(), "c"); err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := look(); c.Status != statusUp || strings.Join(asked, " ") != "/old /" {
		t.Fatalf("awake: %+v, passes for %v", c, asked)
	}
	asleep.Store(true)
	if c := look(); c.Status != statusUp || c.Failed != 0 || c.Error.EN != sleeps.EN || w.notes.kinds() != "" {
		t.Errorf("asleep: %+v", c)
	}
	if got := known(c, w.s.now()); got != statusUp {
		t.Errorf("the status page says %s", got)
	}
	ours = false // the header of a stranger's site says nothing
	if c := look(); c.Status != statusDown {
		t.Errorf("a strange site: %+v", c)
	}
}
