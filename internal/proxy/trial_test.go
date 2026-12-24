package proxy

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

const tryKey = "k3y0fth1str1al"

// twoVersions serves blog.test with an old and a new version.
func twoVersions(t *testing.T, o Options, change func(*core.Route)) *Proxy {
	t.Helper()
	r := route("blog", backend(t, says("old")), plain("blog.test"))
	r.Trial = &core.Trial{Target: backend(t, says("new")), Version: "dep_new", Live: "dep_old", Key: tryKey}
	if change != nil {
		change(&r)
	}
	p := New(o)
	p.Apply([]core.Route{r})
	return p
}

func wantsPage(r *http.Request) { r.Header.Set("Accept", "text/html,*/*;q=0.8") }

func from(addr string) func(*http.Request) {
	return func(r *http.Request) {
		wantsPage(r)
		r.RemoteAddr = netip.AddrPortFrom(netip.MustParseAddr(addr), 4711).String()
	}
}

func given(w *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == trialCookie {
			return c
		}
	}
	return nil
}

func TestTheLinkLeadsToTheNewVersion(t *testing.T) {
	p := twoVersions(t, Options{}, nil)
	if w := ask(p, "GET", "http://blog.test/", wantsPage); w.Body.String() != "old" || given(w) != nil {
		t.Fatalf("without the link: %q %v", w.Body, given(w))
	}
	var in *http.Cookie
	for link, want := range map[string]string{
		"http://blog.test/?gocker-try=" + tryKey:                     "http://blog.test/",
		"http://blog.test/a%2Fb?x=1&gocker-try=" + tryKey + "&y=%20": "http://blog.test/a%2Fb?x=1&y=%20",
		"http://blog.test:8080/?gocker-try=" + tryKey:                "http://blog.test:8080/",
		"http://blog.test//evil.example/?gocker-try=" + tryKey:       "http://blog.test//evil.example/", // never to another site
	} {
		w := ask(p, "GET", link, wantsPage)
		if in = given(w); w.Code != http.StatusSeeOther || w.Header().Get("Location") != want || w.Header().Get("Cache-Control") != "no-store" || in == nil {
			t.Fatalf("%s: %d %q %v", link, w.Code, w.Header().Get("Location"), in)
		}
		if !in.HttpOnly || in.Secure || in.Path != "/" || in.MaxAge <= 0 || strings.Contains(in.Value, tryKey) {
			t.Errorf("cookie: %+v", in)
		}
	}
	with := func(c *http.Cookie) func(*http.Request) {
		return func(r *http.Request) { wantsPage(r); r.AddCookie(c) }
	}
	if w := ask(p, "GET", "http://blog.test/", with(in)); w.Body.String() != "new" || given(w) != nil {
		t.Errorf("after the link: %q %v", w.Body, given(w))
	}
	out := given(ask(p, "GET", "http://blog.test/?gocker-try=off", with(in)))
	if out == nil {
		t.Fatal("no way back")
	}
	if w := ask(p, "GET", "http://blog.test/", with(out)); w.Body.String() != "old" {
		t.Errorf("after leaving: %q", w.Body)
	}
	// Leaving counts more than any rule.
	all := twoVersions(t, Options{}, func(r *core.Route) {
		r.Trial.Percent, r.Trial.From = 100, []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}
	})
	if w := ask(all, "GET", "http://blog.test/", with(out)); w.Body.String() != "old" {
		t.Errorf("after leaving, with rules for everybody: %q", w.Body)
	}
	// A wrong key, a form and the cookie of another trial change nothing.
	for _, u := range []string{"http://blog.test/?gocker-try=wrong", "http://blog.test/?gocker-try=", "http://blog.test/?gocker-try"} {
		if w := ask(p, "GET", u, wantsPage); w.Code != 200 || w.Body.String() != "old" || given(w) != nil {
			t.Errorf("%s: %d %q", u, w.Code, w.Body)
		}
	}
	if w := ask(p, "POST", "http://blog.test/?gocker-try="+tryKey, wantsPage); w.Code != 200 || w.Body.String() != "old" {
		t.Errorf("a form: %d %q", w.Code, w.Body)
	}
	next := twoVersions(t, Options{}, func(r *core.Route) { r.Trial.Key = "an0th3r" })
	if w := ask(next, "GET", "http://blog.test/", with(in)); w.Body.String() != "old" {
		t.Errorf("the cookie of an earlier trial: %q", w.Body)
	}
}

func TestAddressesThatGetTheNewVersion(t *testing.T) {
	p := twoVersions(t, Options{Front: []netip.Prefix{netip.MustParsePrefix("10.0.0.1/32")}}, func(r *core.Route) {
		r.Trial.From = []netip.Prefix{netip.MustParsePrefix("198.51.100.7/32"), netip.MustParsePrefix("2001:db8:1::/48")}
	})
	for addr, want := range map[string]string{
		"198.51.100.7": "new", "::ffff:198.51.100.7": "new", "198.51.100.8": "old",
		"2001:db8:1:2::3": "new", "2001:db8:2::3": "old",
	} {
		if w := ask(p, "GET", "http://blog.test/", from(addr)); w.Body.String() != want || given(w) != nil {
			t.Errorf("%s: %q %v", addr, w.Body, given(w))
		}
	}
	for peer, want := range map[string]string{"10.0.0.1": "new", "203.0.113.9": "old"} { // only a known server in front is believed
		w := ask(p, "GET", "http://blog.test/", func(r *http.Request) {
			from(peer)(r)
			r.Header.Set("X-Forwarded-For", "198.51.100.7")
		})
		if w.Body.String() != want {
			t.Errorf("through %s: %q", peer, w.Body)
		}
	}
}

func TestAPartOfTheVisitors(t *testing.T) {
	share := func(percent int) *Proxy {
		return twoVersions(t, Options{}, func(r *core.Route) { r.Trial.Percent = percent })
	}
	few, half, all := share(5), share(50), share(100)
	const people = 1000
	news, halves := 0, 0
	for i := range people {
		who := from(fmt.Sprintf("203.0.%d.%d", i/250, i%250+1))
		w := ask(few, "GET", "http://blog.test/", who)
		got, c := w.Body.String(), given(w)
		if c == nil {
			t.Fatal("nothing remembers the choice")
		}
		// Parts of the page, and programs without cookies, get the same version, and no cookie.
		if w := ask(few, "GET", "http://blog.test/logo.png", func(r *http.Request) { who(r); r.Header.Set("Accept", "image/*") }); w.Body.String() != got || given(w) != nil {
			t.Fatalf("a picture came from %q, the page from %q", w.Body, got)
		}
		// Somebody on the move keeps his version, and is not asked to remember it again.
		moved := func(r *http.Request) { from("2001:db8::1")(r); r.AddCookie(c) }
		if w := ask(few, "GET", "http://blog.test/", moved); w.Body.String() != got || given(w) != nil {
			t.Fatalf("with another address: %q instead of %q", w.Body, got)
		}
		later := ask(half, "GET", "http://blog.test/", moved).Body.String()
		if got == "new" {
			news++
			if later != "new" {
				t.Fatal("a higher percentage took the new version away from somebody")
			}
		}
		if later == "new" {
			halves++
		}
		if w := ask(all, "GET", "http://blog.test/", moved); w.Body.String() != "new" {
			t.Fatal("100% is not everybody")
		}
	}
	if news < 25 || news > 80 || halves < 430 || halves > 570 {
		t.Errorf("of %d visitors %d instead of 50 and %d instead of 500 got the new version", people, news, halves)
	}
	for number, want := range map[string]string{"0": "new", "4": "new", "5": "old", "99": "old"} { // 5 of 100
		w := ask(few, "GET", "http://blog.test/", func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: trialCookie, Value: number + newTrial(nil, &core.Trial{Key: tryKey}).tail})
		})
		if w.Body.String() != want {
			t.Errorf("number %s of 5%%: %q", number, w.Body)
		}
	}
	for _, bad := range []string{"-1", "100", "x", ""} { // written by hand
		w := ask(all, "GET", "http://blog.test/", func(r *http.Request) {
			wantsPage(r)
			r.AddCookie(&http.Cookie{Name: trialCookie, Value: bad + newTrial(nil, &core.Trial{Key: tryKey}).tail})
		})
		if w.Body.String() != "new" || given(w) == nil {
			t.Errorf("cookie %q: %q %v", bad, w.Body, given(w))
		}
	}
}

func TestATrialThatDoesNotRunChangesNothing(t *testing.T) {
	for name, change := range map[string]func(*core.Route){
		"stopped": func(r *core.Route) { r.Trial.Target = "" },
		"no key":  func(r *core.Route) { r.Trial.Key = "" },
	} {
		p := twoVersions(t, Options{}, func(r *core.Route) { r.Trial.Percent = 100; change(r) })
		if w := ask(p, "GET", "http://blog.test/?gocker-try=", wantsPage); w.Code != 200 || w.Body.String() != "old" || given(w) != nil {
			t.Errorf("%s: %d %q", name, w.Code, w.Body)
		}
	}
	p := twoVersions(t, Options{}, func(r *core.Route) { r.Trial.Percent = 100; r.Target = "" })
	if w := ask(p, "GET", "http://blog.test/", wantsPage); w.Body.String() == "new" {
		t.Error("a stopped app answers")
	}
}

func TestBothVersionsAreTreatedAlike(t *testing.T) {
	seen := make(chan Visit, 8)
	app := func(name string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			http.SetCookie(w, &http.Cookie{Name: "mine", Value: "1"})
			w.Header().Set("Link", "</a.css>; rel=preload")
			w.WriteHeader(http.StatusEarlyHints)
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, name+" "+r.Header.Get("Cookie"))
		}
	}
	p := twoVersions(t, Options{Seen: func(v Visit) { seen <- v }}, func(r *core.Route) {
		r.NoIndex, r.Trial.Percent = true, 100
		r.Target, r.Trial.Target = backend(t, app("old")), backend(t, app("new"))
	})
	tail := newTrial(nil, &core.Trial{Key: tryKey}).tail
	for value, want := range map[string]string{"": "new", "7" + tail: "new", "out" + tail: "old"} {
		s := httptest.NewServer(p)
		u, _ := url.Parse(s.URL)
		r, _ := http.NewRequest("GET", s.URL, nil)
		r.Host = "blog.test:" + u.Port()
		wantsPage(r)
		r.Header.Set("Cookie", "a=1")
		if value != "" {
			r.Header.Set("Cookie", "a=1; "+trialCookie+"="+value)
		}
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		s.Close()
		if string(body) != want+" a=1" {
			t.Errorf("%q: the app got %q", value, body)
		}
		names := map[string]int{}
		for _, c := range res.Cookies() {
			names[c.Name]++
		}
		if asked := value == ""; names["mine"] != 1 || (names[trialCookie] == 1) != asked {
			t.Errorf("%q: cookies %v", value, names)
		}
		if res.Header.Get("X-Robots-Tag") == "" {
			t.Errorf("%q: search engines may list it", value)
		}
		if v := <-seen; v.AppID != "app_blog" || v.Version != "dep_"+want || v.Status != 200 {
			t.Errorf("%q: %+v", value, v)
		}
	}
	// The link is no visit, and a tunnel follows the same rules.
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "http://any.example/?gocker-try="+tryKey, nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	p.Tunneled("app_blog").ServeHTTP(w, r)
	if c := given(w); w.Header().Get("Location") != "https://any.example/" || c == nil || !c.Secure || len(seen) != 0 {
		t.Errorf("tunnel: %q %v, %d visits", w.Header().Get("Location"), c, len(seen))
	}
}

// A version on trial that crashes must not cost anybody a page, and nothing may be done twice.
func TestTheLiveVersionAnswersForACrashedOne(t *testing.T) {
	var asked atomic.Int32
	hangsUp := func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		c, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			_ = c.Close()
		}
	}
	echo := func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, _ = io.WriteString(w, "old "+r.Method+" "+string(b))
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	nobody := gone.Listener.Addr().String()
	gone.Close()
	large := strings.Repeat("x", smallBody+1)
	for _, c := range []struct {
		name, target, method, body string
		code                       int
		want                       string
	}{
		{"nothing listens", nobody, "GET", "", 200, "old GET "},
		{"nothing listens, a form", nobody, "POST", "a=1", 200, "old POST a=1"},
		{"nothing listens, a large upload", nobody, "POST", large, 502, ""},
		{"hangs up", "", "GET", "", 200, "old GET "},
		{"hangs up on a form", "", "POST", "a=1", 502, ""},
		{"hangs up on an empty order", "", "DELETE", "", 502, ""},
		{"hangs up on a question with a body", "", "GET", "q=1", 502, ""},
	} {
		asked.Store(0)
		seen := make(chan Visit, 1)
		target := c.target
		if target == "" {
			target = backend(t, hangsUp)
		}
		var live atomic.Int32
		p := twoVersions(t, Options{Seen: func(v Visit) { seen <- v }}, func(r *core.Route) {
			r.Target = backend(t, func(w http.ResponseWriter, r *http.Request) { live.Add(1); echo(w, r) })
			r.Trial.Target, r.Trial.Percent = target, 100
		})
		s := httptest.NewServer(p)
		r, _ := http.NewRequest(c.method, s.URL, strings.NewReader(c.body))
		r.Host = "blog.test"
		wantsPage(r)
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		s.Close()
		if res.StatusCode != c.code || c.want != "" && string(body) != c.want {
			t.Errorf("%s: %d %.60q", c.name, res.StatusCode, body)
		}
		if want := int32(1); c.code == 200 && live.Load() != want || c.code != 200 && live.Load() != 0 || asked.Load() > 1 {
			t.Errorf("%s: the new version was asked %d times, the live one %d times", c.name, asked.Load(), live.Load())
		}
		// The figures must show that the new version fails, though nobody noticed.
		if v := <-seen; v.Version != "dep_new" || v.Status != 502 {
			t.Errorf("%s: counted as %+v", c.name, v)
		}
		if c.code == 200 && given(&httptest.ResponseRecorder{Code: 200, HeaderMap: res.Header}) == nil {
			t.Errorf("%s: the visitor does not keep his version", c.name)
		}
	}
}
