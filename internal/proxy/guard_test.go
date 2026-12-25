package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const siteWord = "open sesame"

// guardedSite is a proxy with one app that tells what it received.
func guardedSite(t *testing.T, g core.Guard) *Proxy {
	t.Helper()
	app := backend(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60, s-maxage=600")
		w.Header().Set("Cloudflare-CDN-Cache-Control", "max-age=600")
		body, _ := io.ReadAll(r.Body)
		_, _ = io.WriteString(w, "secret page|"+r.Header.Get("Authorization")+"|"+r.Header.Get("Cookie")+"|"+string(body))
	})
	p := New(Options{HTTPAddr: ":80"})
	r := route("blog", app, plain("blog.example.com"))
	r.Guard = &g
	p.Apply([]core.Route{r, route("open", app, plain("open.example.com"))})
	return p
}

func nets(all ...string) (out []netip.Prefix) {
	for _, s := range all {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

func browser(r *http.Request) {
	r.Header.Set("Accept", "text/html,*/*")
	r.Header.Set("Sec-Fetch-Mode", "navigate")
}

// enter sends the password the way the page does.
func enter(p *Proxy, url, word string, change func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", url, strings.NewReader("password="+strings.ReplaceAll(word, " ", "+")))
	r.RemoteAddr = "203.0.113.9:4711"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	browser(r)
	if change != nil {
		change(r)
	}
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	return w
}

func in(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == passCookie {
			return c
		}
	}
	t.Fatalf("no pass in %d %v", w.Code, w.Header())
	return nil
}

func TestPassword(t *testing.T) {
	p := guardedSite(t, core.Guard{Lock: core.NewLock(siteWord)})
	w := ask(p, "GET", "http://blog.example.com/a//b?x=1&y=%2F", browser)
	page := w.Body.String()
	if w.Code != 401 || strings.Contains(page, "secret page") || !strings.Contains(page, `action="?x=1&amp;y=%2F&amp;gocker-enter=1"`) || !strings.Contains(page, `type="password"`) {
		t.Fatalf("%d %s", w.Code, page)
	}
	if h := w.Header(); h.Get("WWW-Authenticate") != "" || h.Get("Cache-Control") != "no-store" || !strings.Contains(h.Get("Content-Security-Policy"), "form-action 'self'") {
		t.Errorf("a browser would open a window of its own, or the form does not work: %v", h)
	}
	if strings.Contains(page, "blog") {
		t.Error("the page tells the name of the app to strangers")
	}

	if w := enter(p, "http://blog.example.com/?gocker-enter=1", "wrong", nil); w.Code != 401 || len(w.Result().Cookies()) > 0 || !strings.Contains(w.Body.String(), "not right") {
		t.Errorf("wrong password: %d %s", w.Code, w.Body)
	}
	w = enter(p, "http://blog.example.com//evil.example.org/a?x=1&gocker-enter=1&y=2", siteWord, nil)
	if w.Code != 303 || w.Header().Get("Location") != "http://blog.example.com//evil.example.org/a?x=1&y=2" {
		t.Fatalf("%d to %q", w.Code, w.Header().Get("Location"))
	}
	pass := in(t, w)
	if !pass.HttpOnly || pass.SameSite != http.SameSiteLaxMode || pass.Path != "/" {
		t.Errorf("%+v", pass)
	}
	with := func(r *http.Request) {
		browser(r)
		r.AddCookie(pass)
		r.AddCookie(&http.Cookie{Name: "mine", Value: "1"})
	}
	w = ask(p, "GET", "http://blog.example.com/", with)
	if w.Code != 200 || w.Body.String() != "secret page||mine=1|" {
		t.Errorf("%d %q", w.Code, w.Body)
	}
	if h := w.Header(); h.Get("Cache-Control") != "private, max-age=60" || h.Get("Cloudflare-CDN-Cache-Control") != "" {
		t.Errorf("a shared cache could give the page to others: %v", h)
	}
	// The password never reaches the app, also when somebody sends it once more.
	if w := enter(p, "http://blog.example.com/?gocker-enter=1", siteWord, func(r *http.Request) { r.AddCookie(pass) }); w.Code != 303 {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if w := ask(p, "GET", "http://open.example.com/", browser); w.Code != 200 || w.Header().Get("Cache-Control") != "public, max-age=60, s-maxage=600" {
		t.Errorf("another app: %d %v", w.Code, w.Header())
	}
	if h := httptest.NewRecorder(); true {
		r := httptest.NewRequest("GET", "http://x.trycloudflare.com/", nil)
		r.Header.Set("Cf-Connecting-Ip", "198.51.100.4")
		if p.Tunneled("app_blog").ServeHTTP(h, r); h.Code != 401 {
			t.Errorf("the temporary address is open: %d", h.Code)
		}
	}
}

func TestPassIsOnlyGoodForItsLock(t *testing.T) {
	lock := core.NewLock(siteWord)
	p := guardedSite(t, core.Guard{Lock: lock})
	until := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	old := strconv.FormatInt(time.Now().Add(-time.Second).Unix(), 10)
	for name, value := range map[string]string{
		"empty": "", "no signature": until + ".", "another password": newPass(*core.NewLock(siteWord), "pass", "app_blog", time.Hour),
		"another app": newPass(*lock, "pass", "app_open", time.Hour), "another use": newPass(*lock, "own", "app_blog", time.Hour),
		"over": old + "." + lock.Sign("pass", "app_blog\n"+old), "longer than given": until + "9." + lock.Sign("pass", "app_blog\n"+until),
		"own check of another panel": newPass(*core.NewLock(""), "own", "app_blog", time.Hour),
	} {
		if w := ask(p, "GET", "http://blog.example.com/", func(r *http.Request) { r.Header.Set("Cookie", passCookie+"="+value) }); w.Code != 401 {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	// A lock that could not be read lets nobody in, whatever somebody signs with its empty key.
	p = guardedSite(t, core.Guard{Lock: &core.Lock{}})
	forged := newPass(core.Lock{}, "pass", "app_blog", time.Hour)
	if w := ask(p, "GET", "http://blog.example.com/", func(r *http.Request) { r.Header.Set("Cookie", passCookie+"="+forged) }); w.Code != 401 {
		t.Errorf("%d", w.Code)
	}
	if w := enter(p, "http://blog.example.com/?gocker-enter=1", "", nil); w.Code != 401 {
		t.Errorf("%d", w.Code)
	}
}

func TestPrograms(t *testing.T) {
	p := guardedSite(t, core.Guard{Lock: core.NewLock(siteWord)})
	if w := ask(p, "GET", "http://blog.example.com/", nil); w.Code != 401 || !strings.HasPrefix(w.Header().Get("WWW-Authenticate"), "Basic ") {
		t.Errorf("%d %v", w.Code, w.Header())
	}
	w := ask(p, "GET", "http://blog.example.com/", func(r *http.Request) { r.SetBasicAuth("anyone", siteWord) })
	if w.Code != 200 || w.Body.String() != "secret page|||" {
		t.Errorf("%d %q", w.Code, w.Body)
	}
	if w := ask(p, "GET", "http://blog.example.com/", func(r *http.Request) { r.SetBasicAuth("anyone", "no") }); w.Code != 401 {
		t.Errorf("%d", w.Code)
	}
	// What a browser remembered for the app itself is no try of ours.
	for range 3 * wrongTries {
		ask(p, "GET", "http://blog.example.com/", func(r *http.Request) { browser(r); r.SetBasicAuth("app", "its own") })
	}
	pass := in(t, enter(p, "http://blog.example.com/?gocker-enter=1", siteWord, nil))
	w = ask(p, "GET", "http://blog.example.com/", func(r *http.Request) { r.AddCookie(pass); r.Header.Set("Authorization", "Bearer abc") })
	if w.Code != 200 || w.Body.String() != "secret page|Bearer abc||" {
		t.Errorf("the app needs its own header: %d %q", w.Code, w.Body)
	}
}

func TestTryingPasswords(t *testing.T) {
	p := guardedSite(t, core.Guard{Lock: core.NewLock(siteWord)})
	now := time.Now()
	p.visits.now = func() time.Time { return now }
	const at = "http://blog.example.com/?gocker-enter=1"
	for i := range wrongTries {
		if w := enter(p, at, "no", nil); w.Code != 401 {
			t.Fatalf("try %d: %d", i, w.Code)
		}
	}
	if w := enter(p, at, siteWord, nil); w.Code != 429 {
		t.Errorf("trying on would pay off: %d", w.Code)
	}
	if w := ask(p, "GET", "http://blog.example.com/", func(r *http.Request) { r.SetBasicAuth("x", siteWord) }); w.Code != 429 {
		t.Errorf("the other way in: %d", w.Code)
	}
	if w := enter(p, at, siteWord, from("203.0.113.10")); w.Code != 303 {
		t.Errorf("somebody else: %d", w.Code)
	}
	now = now.Add(61 * time.Second)
	if w := enter(p, at, siteWord, nil); w.Code != 303 {
		t.Errorf("a minute later: %d", w.Code)
	}
}

func TestLongForm(t *testing.T) {
	p := guardedSite(t, core.Guard{Lock: core.NewLock(siteWord)})
	if w := enter(p, "http://blog.example.com/?gocker-enter=1", strings.Repeat("x", 3*maxPassForm)+"&password="+siteWord, nil); w.Code != 401 {
		t.Errorf("%d", w.Code)
	}
}

func TestAddresses(t *testing.T) {
	lock, office := core.NewLock(siteWord), nets("198.51.100.0/24", "2001:db8:1::/48")
	const at = "http://blog.example.com/"
	for _, c := range []struct {
		name string
		g    core.Guard
		who  string
		word bool
		want int
	}{
		{"only these, inside", core.Guard{From: office}, "198.51.100.7", false, 200},
		{"only these, inside with IPv6", core.Guard{From: office}, "2001:db8:1:2::9", false, 200},
		{"only these, IPv4 written as IPv6", core.Guard{From: office}, "::ffff:198.51.100.7", false, 200},
		{"only these, outside", core.Guard{From: office}, "203.0.113.9", true, 403},
		{"only these, this machine", core.Guard{From: office}, "127.0.0.1", false, 403},
		{"without password, inside", core.Guard{From: office, Lock: lock}, "198.51.100.7", false, 200},
		{"without password, outside", core.Guard{From: office, Lock: lock}, "203.0.113.9", false, 401},
		{"without password, outside but knows it", core.Guard{From: office, Lock: lock}, "203.0.113.9", true, 200},
		{"both, inside", core.Guard{From: office, Lock: lock, Both: true}, "198.51.100.7", false, 401},
		{"both, inside and knows it", core.Guard{From: office, Lock: lock, Both: true}, "198.51.100.7", true, 200},
		{"both, outside", core.Guard{From: office, Lock: lock, Both: true}, "203.0.113.9", true, 403},
		{"both without addresses", core.Guard{Lock: lock, Both: true}, "203.0.113.9", true, 200},
		{"blocked", core.Guard{Blocked: office}, "198.51.100.7", false, 403},
		{"blocked and knows it", core.Guard{Blocked: office, Lock: lock}, "198.51.100.7", true, 403},
		{"not blocked", core.Guard{Blocked: office}, "203.0.113.9", false, 200},
	} {
		p := guardedSite(t, c.g)
		w := ask(p, "GET", at, func(r *http.Request) {
			from(c.who)(r)
			if c.word {
				r.SetBasicAuth("x", siteWord)
			}
		})
		if w.Code != c.want || (c.want != 200) == strings.Contains(w.Body.String(), "secret page") {
			t.Errorf("%s: %d %q", c.name, w.Code, w.Body)
		}
	}
	// Nobody gets in by claiming to be somebody else.
	p := guardedSite(t, core.Guard{From: office})
	if w := ask(p, "GET", at, func(r *http.Request) {
		r.Header.Set("X-Forwarded-For", "198.51.100.7")
		r.Header.Set("Cf-Connecting-Ip", "198.51.100.7")
	}); w.Code != 403 {
		t.Errorf("a claimed address: %d", w.Code)
	}
	if w := ask(p, "GET", at, browser); !strings.Contains(w.Body.String(), "203.0.113.9") {
		t.Error("the page does not tell the address to ask for")
	}
}

func TestOpenPages(t *testing.T) {
	p := guardedSite(t, core.Guard{Lock: core.NewLock(siteWord), Blocked: nets("198.51.100.7/32"), Open: []string{"/health", "/hooks/*"}})
	for path, want := range map[string]int{
		"/health": 200, "/hooks/": 200, "/hooks/pay?id=1": 200, "/hooks/a/b": 200,
		"/": 401, "/healthy": 401, "/health/x": 401, "/hooks": 401, "/hooksx": 401, "/HEALTH": 401,
		"/hooks/../admin": 401, "/hooks/%2e%2e/admin": 401, "/hooks/..%2fadmin": 401, "/hooks//admin": 401, "/hooks/./a": 401, `/hooks/..\admin`: 401, "/hooks/..;/admin": 401,
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "http://blog.example.com/", nil)
		u, err := url.Parse("http://blog.example.com" + path)
		if err != nil {
			t.Fatal(err)
		}
		r.URL = u
		r.RemoteAddr = "203.0.113.9:1"
		if p.ServeHTTP(w, r); w.Code != want {
			t.Errorf("%s: %d instead of %d", path, w.Code, want)
		}
		if want == 200 && strings.Contains(w.Header().Get("Cache-Control"), "private") {
			t.Errorf("%s is open to everybody", path)
		}
	}
	if w := ask(p, "GET", "http://blog.example.com/health", from("198.51.100.7")); w.Code != 403 {
		t.Errorf("a blocked address: %d", w.Code)
	}
	if w := ask(p, "POST", "http://blog.example.com/hooks/pay", nil); w.Code != 200 {
		t.Errorf("a payment service: %d", w.Code)
	}
}

func TestRequestLimit(t *testing.T) {
	p := guardedSite(t, core.Guard{PerMinute: 10})
	now := time.Now()
	p.visits.now = func() time.Time { return now }
	get := func(who string) int { return ask(p, "GET", "http://blog.example.com/", from(who)).Code }
	for i := range 10 {
		if c := get("2001:db8::1"); c != 200 {
			t.Fatalf("request %d: %d", i, c)
		}
	}
	w := ask(p, "GET", "http://blog.example.com/", from("2001:db8::2")) // the same home
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Errorf("%d %v", w.Code, w.Header())
	}
	if c := get("2001:db8:0:1::1"); c != 200 {
		t.Errorf("a neighbour: %d", c)
	}
	p.Apply([]core.Route{p2route(p)}) // a new version of another app changes nothing
	if c := get("2001:db8::1"); c != 429 {
		t.Errorf("after a new table: %d", c)
	}
	now = now.Add(7 * time.Second)
	if a, b := get("2001:db8::1"), get("2001:db8::1"); a != 200 || b != 429 {
		t.Errorf("six seconds are good for one: %d %d", a, b)
	}
	for range 50 {
		if c := get("127.0.0.1"); c != 200 {
			t.Fatalf("a web server in front speaks for many: %d", c)
		}
	}
}

func p2route(p *Proxy) core.Route {
	a := p.place("blog.example.com").app
	return core.Route{AppID: a.id, AppName: a.name, Target: a.target, Guard: a.guard, Hosts: []core.RouteHost{plain("blog.example.com")}}
}

func TestOwnPass(t *testing.T) {
	p := guardedSite(t, core.Guard{Lock: core.NewLock(siteWord), From: nets("198.51.100.0/24"), Both: true})
	if p.OwnPass("open.example.com", "/") != nil || p.OwnPass("other.example.com", "/") != nil {
		t.Error("a pass for a site that needs none")
	}
	c := p.OwnPass("Blog.example.com", "/")
	if c == nil {
		t.Fatal("no pass")
	}
	with := func(r *http.Request) { r.AddCookie(c) }
	if w := ask(p, "GET", "http://blog.example.com/", with); w.Code != 200 || strings.Contains(w.Body.String(), passCookie) {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if w := ask(p, "POST", "http://blog.example.com/", with); w.Code != 403 {
		t.Errorf("it is for looking only: %d", w.Code)
	}
}

func TestStoppedSiteStaysGuarded(t *testing.T) {
	p := New(Options{HTTPAddr: ":80"})
	r := route("Launch plan", "", plain("blog.example.com"))
	r.Guard = &core.Guard{Lock: core.NewLock(siteWord)}
	p.Apply([]core.Route{r})
	if w := ask(p, "GET", "http://blog.example.com/", browser); w.Code != 401 || strings.Contains(w.Body.String(), "Launch") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestMeterStaysSmall(t *testing.T) {
	m := newMeter()
	now := time.Now()
	m.now = func() time.Time { return now }
	a := netip.MustParseAddr("10.0.0.0")
	for range 3 * maxCallers {
		a = a.Next()
		if !m.take(caller{app: "a", from: a}, 10, time.Minute) {
			t.Fatal("a new visitor has to wait")
		}
	}
	if len(m.until) > maxCallers {
		t.Errorf("%d visitors are remembered", len(m.until))
	}
	now = now.Add(2 * time.Minute)
	m.take(caller{app: "b", from: a}, 10, time.Minute)
	if len(m.until) != 1 {
		t.Errorf("%d are left after their time", len(m.until))
	}
}
