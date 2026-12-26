package proxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func TestVisitorWakesASleepingApp(t *testing.T) {
	var got atomic.Int64
	target := backend(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got.Add(1)
		_, _ = w.Write(append([]byte("here: "), body...))
	})
	p := New(Options{HTTPAddr: "off", HTTPSAddr: "off"})
	var wakes int
	var d *core.Doze
	r := route("blog", "", plain("blog.example.com"))
	d = core.NewDoze(true, func(context.Context) error {
		wakes++
		r.Target = target
		p.Apply([]core.Route{r})
		d.SetAsleep(false)
		return nil
	})
	r.Doze = d
	p.Apply([]core.Route{r})

	const at = "http://blog.example.com/a?b=c"
	c := p.OwnPass("blog.example.com", "/a")
	if c == nil {
		t.Fatal("Gocker's own check would wake the app")
	}
	before := d.LastUse()
	if w := ask(p, "GET", at, func(r *http.Request) { r.AddCookie(c) }); w.Code != 503 || w.Header().Get(asleepHeader) == "" || wakes != 0 || d.LastUse() != before {
		t.Fatalf("own check: %d %v, woken %d times", w.Code, w.Header(), wakes)
	}
	send := httptest.NewRequest("POST", at, strings.NewReader("order"))
	send.RemoteAddr = "203.0.113.9:4711"
	w := httptest.NewRecorder()
	p.ServeHTTP(w, send)
	if w.Code != 200 || w.Body.String() != "here: order" || wakes != 1 || got.Load() != 1 {
		t.Fatalf("%d %q, woken %d times, arrived %d times", w.Code, w.Body, wakes, got.Load())
	}
	if d.InUse() || !d.LastUse().After(before) {
		t.Error("the visit was not counted")
	}
	if w := ask(p, "GET", at, func(r *http.Request) { r.AddCookie(c) }); w.Code != 200 || w.Header().Get(asleepHeader) != "" {
		t.Errorf("own check while it is awake: %d", w.Code)
	}
}

// A visitor who read the table while the app slept goes to where it answers now.
func TestVisitorWhoComesWhileAnAppWakes(t *testing.T) {
	p := New(Options{HTTPAddr: "off", HTTPSAddr: "off"})
	r := route("blog", "", plain("blog.example.com"))
	r.Doze = core.NewDoze(true, func(context.Context) error { return errors.New("it is awake") })
	p.Apply([]core.Route{r})
	req := httptest.NewRequest("GET", "http://blog.example.com/", nil)
	old := p.find(p.table.Load(), "blog.example.com").at("/").app
	r.Target = "127.0.0.1:4000"
	p.Apply([]core.Route{r})
	r.Doze.SetAsleep(false)
	now, leave := p.enter(&answer{ResponseWriter: httptest.NewRecorder()}, req, old)
	leave()
	if old.target != "" || now == nil || now.target != r.Target {
		t.Errorf("sent from %+v to %+v", old, now)
	}
}

func TestWaitingPageOfAnAppThatWakesSlowly(t *testing.T) {
	p := New(Options{HTTPAddr: "off", HTTPSAddr: "off"})
	p.hold = 5 * time.Millisecond
	r := route("blog", "", plain("blog.example.com"))
	wake := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	r.Doze = core.NewDoze(true, func(ctx context.Context) error { return wake(ctx) })
	p.Apply([]core.Route{r})
	const at, again = "http://blog.example.com/", `http-equiv="refresh"`
	browser := func(r *http.Request) { r.Header.Set("Accept", "text/html,*/*") }

	w := ask(p, "GET", at, browser)
	if w.Code != 503 || w.Header().Get("Retry-After") != "5" || !strings.Contains(w.Body.String(), "blog is waking up") || !strings.Contains(w.Body.String(), again) {
		t.Errorf("in a browser: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if w := ask(p, "POST", at, browser); w.Code != 503 || strings.Contains(w.Body.String(), again) || !strings.Contains(w.Body.String(), "did not reach the app") {
		t.Errorf("a form: %d %s", w.Code, w.Body)
	}
	if w := ask(p, "GET", at, nil); w.Code != 503 || w.Header().Get("Retry-After") != "5" || strings.Contains(w.Body.String(), "<") {
		t.Errorf("a program: %d %s", w.Code, w.Body)
	}
	wake = func(context.Context) error { return errors.New("broken") }
	if w := ask(p, "GET", at, browser); w.Code != 502 || !strings.Contains(w.Body.String(), "not answering") {
		t.Errorf("one that does not come up: %d %s", w.Code, w.Body)
	}

	// Whoever may not come in does not wake it either.
	wake = func(context.Context) error { t.Error("woken by somebody who may not come in"); return nil }
	r.Notice = &core.Notice{On: true}
	p.Apply([]core.Route{r})
	ask(p, "GET", at, browser)
	if r.Doze.InUse() {
		t.Error("somebody is still counted")
	}
}
