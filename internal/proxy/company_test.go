package proxy

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// fakeCompany lets in whoever it is told to, for the state it gave out.
type fakeCompany struct {
	m      core.Member
	err    error
	back   string
	groups bool
	n      int
}

func (f *fakeCompany) SendOff(_ context.Context, back, note string, groups bool) (to, state, trip string, err error) {
	f.back, f.groups = back, groups
	f.n++
	state = "app." + strings.Repeat(string(rune('a'+f.n)), 20)
	return "https://login.example/?state=" + state, state, base64.RawURLEncoding.EncodeToString([]byte(state + "\n" + note)), f.err
}

func (f *fakeCompany) Welcome(_ context.Context, trip string, q url.Values) (core.Member, string, error) {
	raw, _ := base64.RawURLEncoding.DecodeString(trip)
	state, note, _ := strings.Cut(string(raw), "\n")
	if f.err != nil || q.Get("state") != state || q.Get("code") != "good" {
		return core.Member{}, "", errors.New("refused")
	}
	return f.m, note, nil
}

func companySite(t *testing.T, g core.Guard) (*Proxy, *fakeCompany) {
	t.Helper()
	app := backend(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "inside|"+strings.Join(r.Header.Values("X-Forwarded-User"), ",")+"|"+r.Header.Get("X-Forwarded-Email")+"|"+r.Header.Get("X_Forwarded_User")+"|"+r.Header.Get("Cookie"))
	})
	f := &fakeCompany{m: core.Member{ID: "id-1", Email: "ada@example.com", Domain: "example.com", Groups: []string{"devs"}}}
	p := New(Options{HTTPAddr: ":80", Company: f})
	r, other := route("blog", app, plain("blog.example.com")), route("shop", app, plain("shop.example.com"))
	r.Guard, other.Guard = &g, &g
	p.Apply([]core.Route{r, other})
	return p, f
}

func list(who ...string) *core.People { return &core.People{Key: "k", Who: who} }

// signIn goes the whole way and returns the last answer and the pass.
func signIn(t *testing.T, p *Proxy, page string) (*httptest.ResponseRecorder, *http.Cookie) {
	t.Helper()
	w := ask(p, "GET", page, browser)
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "https://login.example/") || len(w.Result().Cookies()) != 1 {
		t.Fatalf("not sent to the provider: %d %v", w.Code, w.Header())
	}
	trip := w.Result().Cookies()[0]
	to, _ := url.Parse(w.Header().Get("Location"))
	w = ask(p, "GET", "http://blog.example.com"+backPath+"?code=good&state="+to.Query().Get("state"), func(r *http.Request) { browser(r); r.AddCookie(trip) })
	for _, c := range w.Result().Cookies() {
		if c.Name == memberCookie {
			return w, c
		}
	}
	return w, nil
}

func TestCompany(t *testing.T) {
	p, f := companySite(t, core.Guard{People: list("@example.com"), Open: []string{"/health", "/.well-known/*"}})
	w, pass := signIn(t, p, "http://blog.example.com/a%2Fb?x=1&y")
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "http://blog.example.com/a%2Fb?x=1&y" || pass == nil {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	if f.back != "http://blog.example.com"+core.CompanyBack || f.groups {
		t.Errorf("comes back to %q, groups %v", f.back, f.groups)
	}
	with := func(r *http.Request) {
		browser(r)
		r.AddCookie(pass)
		r.AddCookie(&http.Cookie{Name: "mine", Value: "1"})
		r.Header.Set("X-Forwarded-User", "root@example.com")
		r.Header["X_forwarded_user"] = []string{"root@example.com"}
	}
	w = ask(p, "GET", "http://blog.example.com/", with)
	if got := w.Body.String(); got != "inside|ada@example.com|ada@example.com||mine=1" {
		t.Errorf("the app was told %q", got)
	}
	if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "private") {
		t.Errorf("others may keep the page: %q", cc)
	}
	// Coming back a second time is no error, and an open page never learns a name somebody made up.
	if w := ask(p, "GET", "http://blog.example.com"+backPath+"?code=good&state=app.x", with); w.Header().Get("Location") != "http://blog.example.com/" {
		t.Errorf("%d %v", w.Code, w.Header())
	}
	if w := ask(p, "GET", "http://blog.example.com/health", with); w.Body.String() != "inside||||mine=1" {
		t.Errorf("an open page was told %q", w.Body.String())
	}

	// The pass counts for this app and this list only.
	if w := ask(p, "GET", "http://shop.example.com/", with); w.Code != http.StatusSeeOther {
		t.Errorf("a pass opened another app: %d", w.Code)
	}
	if m, ok := readMember(&http.Request{Header: http.Header{"Cookie": {memberCookie + "=" + pass.Value}}}, &core.People{Key: "new", Who: []string{"@example.com"}}, "app_blog"); ok {
		t.Errorf("a pass outlived its list: %v", m)
	}
	forged := newMember(&core.People{}, "app_blog", member{ID: "x"})
	if _, ok := readMember(&http.Request{Header: http.Header{"Cookie": {memberCookie + "=" + forged}}}, &core.People{}, "app_blog"); ok {
		t.Error("an unreadable list lets somebody in")
	}
	bad := *pass
	bad.Value = strings.Replace(pass.Value, ".", ".A", 1)
	if w := ask(p, "GET", "http://blog.example.com/", func(r *http.Request) { browser(r); r.AddCookie(&bad) }); w.Code != http.StatusSeeOther {
		t.Errorf("a changed pass counts: %d", w.Code)
	}
}

func TestCompanyKeepsOut(t *testing.T) {
	p, f := companySite(t, core.Guard{People: list("bob@example.com", "admins")})
	if w, pass := signIn(t, p, "http://blog.example.com/"); w.Code != 403 || pass != nil || !strings.Contains(w.Body.String(), "ada@example.com") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if !f.groups {
		t.Error("the groups were not asked for")
	}
	// A script of the page and a program cannot sign in.
	for _, change := range []func(*http.Request){nil, func(r *http.Request) { r.Header.Set("Sec-Fetch-Mode", "cors") }} {
		if w := ask(p, "GET", "http://blog.example.com/api", change); w.Code != 401 {
			t.Errorf("%d %v", w.Code, w.Header())
		}
	}
	if w := ask(p, "POST", "http://blog.example.com/", browser); w.Code != 401 {
		t.Errorf("what was sent got lost without a word: %d", w.Code)
	}
	// An answer without the cookie of its trip is one from another browser.
	if w := ask(p, "GET", "http://blog.example.com"+backPath+"?code=good&state=app.bbbbbbbbbbbbbbbbbbbb", browser); w.Code != 400 {
		t.Errorf("%d", w.Code)
	}
	f.err = errors.New("provider away")
	if w := ask(p, "GET", "http://blog.example.com/", browser); w.Code != 503 || strings.Contains(w.Body.String(), "inside") {
		t.Errorf("%d", w.Code)
	}
	p.o.Company = nil
	if w := ask(p, "GET", "http://blog.example.com/", browser); w.Code != 503 {
		t.Errorf("without a provider: %d", w.Code)
	}
}

func TestCompanyWithAddresses(t *testing.T) {
	office := func(r *http.Request) { browser(r); r.RemoteAddr = "198.51.100.7:1" }
	p, _ := companySite(t, core.Guard{People: list(core.AnyAccount), From: nets("198.51.100.0/24")})
	if w := ask(p, "GET", "http://blog.example.com/", office); w.Code != 200 {
		t.Errorf("the office has to sign in: %d", w.Code)
	}
	if w := ask(p, "GET", "http://blog.example.com/", browser); w.Code != http.StatusSeeOther {
		t.Errorf("outside: %d", w.Code)
	}
	p, _ = companySite(t, core.Guard{People: list(core.AnyAccount), From: nets("198.51.100.0/24"), Both: true})
	if w := ask(p, "GET", "http://blog.example.com/", office); w.Code != http.StatusSeeOther {
		t.Errorf("both, from the office: %d", w.Code)
	}
	if w := ask(p, "GET", "http://blog.example.com/", browser); w.Code != 403 {
		t.Errorf("both, from outside: %d", w.Code)
	}
}

// Two apps of one name sign in for themselves: nobody lands at the other one, and nobody is signed out there.
func TestCompanyBelowAPath(t *testing.T) {
	app := backend(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "inside "+r.URL.Path) })
	f := &fakeCompany{m: core.Member{ID: "id-1", Email: "ada@example.com", Domain: "example.com"}}
	p := New(Options{HTTPAddr: ":80", Company: f})
	root, api := route("root", app, plain("shop.example.com")), route("api", app, core.RouteHost{Host: "shop.example.com", Path: "/api", Strip: true})
	well := route("well", app, core.RouteHost{Host: "shop.example.com", Path: "/.well-known"})
	root.Guard, api.Guard = &core.Guard{People: list("@example.com")}, &core.Guard{People: list("@example.com")}
	p.Apply([]core.Route{root, api, well})
	enter := func(page, back, folder string) *http.Cookie {
		t.Helper()
		w := ask(p, "GET", "http://shop.example.com"+page, browser)
		if f.back != "http://shop.example.com"+back || len(w.Result().Cookies()) != 1 || w.Result().Cookies()[0].Path != back {
			t.Fatalf("%s comes back to %s, %v", page, f.back, w.Result().Cookies())
		}
		trip := w.Result().Cookies()[0]
		to, _ := url.Parse(w.Header().Get("Location"))
		w = ask(p, "GET", f.back+"?code=good&state="+to.Query().Get("state"), func(r *http.Request) { browser(r); r.AddCookie(trip) })
		if w.Header().Get("Location") != "http://shop.example.com"+page {
			t.Fatalf("%s: %d %v", page, w.Code, w.Header())
		}
		for _, c := range w.Result().Cookies() {
			if c.Name == memberCookie && c.Path == folder {
				return c
			}
		}
		t.Fatalf("%s: no pass for %s: %v", page, folder, w.Result().Cookies())
		return nil
	}
	one, two := enter("/page", backPath, "/"), enter("/api/users", "/api"+backPath, "/api")
	w := ask(p, "GET", "http://shop.example.com/api/users", func(r *http.Request) { browser(r); r.AddCookie(two); r.AddCookie(one) })
	if w.Body.String() != "inside /users" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if w = ask(p, "GET", "http://shop.example.com/api/users", func(r *http.Request) { browser(r); r.AddCookie(one) }); w.Code != http.StatusSeeOther {
		t.Errorf("the pass of the other app opens this one: %d", w.Code)
	}
}
