package proxy

import (
	"net/http"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestMaintenance(t *testing.T) {
	p := New(Options{HTTPAddr: ":80"})
	target := backend(t, says("the app"))
	set := func(to string, n core.Notice, g *core.Guard) {
		r := route("blog", to, plain("blog.example.com"))
		r.Notice, r.Guard = &n, g
		p.Apply([]core.Route{r})
	}
	const at = "http://blog.example.com/a?b=1"

	set(target, core.Notice{Title: "Closed", Text: "x"}, nil)
	if w := ask(p, "GET", at, browser); w.Code != 200 || w.Body.String() != "the app" {
		t.Errorf("written, but not switched on: %d %q", w.Code, w.Body)
	}
	set(target, core.Notice{On: true}, nil)
	w := ask(p, "GET", at, browser)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "We will be right back") || w.Header().Get("Retry-After") == "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("the ready-made page: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if w := ask(p, "GET", at, func(r *http.Request) { browser(r); r.Header.Set("Accept-Language", "tr") }); !strings.Contains(w.Body.String(), "Birazdan döneriz") {
		t.Errorf("in Turkish: %s", w.Body)
	}
	if w := ask(p, "POST", at, nil); w.Code != 503 {
		t.Errorf("nothing may change while somebody works on it: %d", w.Code)
	}

	own := core.Notice{On: true, Title: "Back at 6 <b>pm</b>!", Text: "New shelves.\n\n<script>alert(1)</script>{{.}}", From: nets("198.51.100.0/24")}
	set(target, own, nil)
	page := ask(p, "GET", at, browser).Body.String()
	if !strings.Contains(page, "Back at 6 &lt;b&gt;pm") || !strings.Contains(page, "New shelves.\n\n&lt;script&gt;") || strings.Contains(page, "<script") || strings.Contains(page, "little later") {
		t.Errorf("in the owner's words: %s", page)
	}
	if w := ask(p, "GET", at, nil); w.Body.String() != own.Title+" "+own.Text+"\n" {
		t.Errorf("for programs: %q", w.Body)
	}
	if w := ask(p, "GET", at, from("198.51.100.9")); w.Code != 200 {
		t.Errorf("whoever works on it: %d", w.Code)
	}
	if c := p.OwnPass("blog.example.com", "/"); c == nil || ask(p, "GET", at, func(r *http.Request) { r.AddCookie(c) }).Code != 200 {
		t.Error("the panel's own check would call the site down")
	}
	set(target, core.Notice{On: true, Title: "Only a heading"}, nil)
	if w := ask(p, "GET", at, nil); !strings.HasPrefix(w.Body.String(), "Only a heading. This site is being worked on.") {
		t.Errorf("%q", w.Body)
	}

	// The same words when the app is stopped or does not answer, also when the page is not switched on.
	own.On = false
	for name, c := range map[string]struct {
		target string
		want   int
	}{"stopped": {"", 503}, "does not answer": {"127.0.0.1:1", 502}} {
		set(c.target, own, nil)
		if w := ask(p, "GET", at, browser); w.Code != c.want || !strings.Contains(w.Body.String(), "New shelves.") || strings.Contains(w.Body.String(), "blog is") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		set(c.target, core.Notice{}, nil)
		if w := ask(p, "GET", at, browser); w.Code != c.want || !strings.Contains(w.Body.String(), "blog is") {
			t.Errorf("%s without own words: %d %s", name, w.Code, w.Body)
		}
	}

	// Whoever may not open the site does not read the page either.
	own.On = true
	set(target, own, &core.Guard{Lock: core.NewLock(siteWord), Blocked: nets("192.0.2.1/32")})
	if w := ask(p, "GET", at, browser); w.Code != 401 || strings.Contains(w.Body.String(), "shelves") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if w := ask(p, "GET", at, from("192.0.2.1")); w.Code != 403 || strings.Contains(w.Body.String(), "shelves") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}
