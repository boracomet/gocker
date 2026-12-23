package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestTunneled(t *testing.T) {
	blog := backend(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "blog|"+r.Host+"|"+r.Header.Get("X-Forwarded-For")+"|"+r.Header.Get("X-Forwarded-Proto")+"|"+r.Header.Get("Cf-Connecting-Ip")+"|"+r.Header.Get("Cookie"))
	})
	p := New(Options{HTTPAddr: "127.0.0.1:0", HTTPSAddr: "off", PanelHost: func() string { return "panel.example.com" }, Panel: says("panel")})
	visit := func(app, url string, change func(*http.Request)) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", url, nil)
		r.RemoteAddr = "127.0.0.1:5000"
		r.Header.Set("Cf-Connecting-Ip", "203.0.113.7")
		r.Header.Set("X-Forwarded-For", "10.9.8.7, 203.0.113.7")
		r.Header.Set("X-Forwarded-Proto", "https")
		if change != nil {
			change(r)
		}
		w := httptest.NewRecorder()
		p.Tunneled(app).ServeHTTP(w, r)
		return w
	}
	const at = "http://quiet-whale.trycloudflare.com/"
	if w := visit("app_blog", at, nil); w.Code != 503 {
		t.Errorf("before the first table: %d", w.Code)
	}
	p.Apply([]core.Route{route("blog", blog, plain("blog.localhost")), route("shop", backend(t, says("shop")), plain("shop.localhost")), route("off", "")})

	w := visit("app_blog", at, func(r *http.Request) { r.Header.Set("Cookie", "gocker_session=secret; a=1") })
	if want := "blog|quiet-whale.trycloudflare.com|203.0.113.7|https||a=1"; w.Code != 200 || w.Body.String() != want {
		t.Errorf("a visitor: %d %q, want %q", w.Code, w.Body, want)
	}
	// Whatever name a request carries, it stays with the one app.
	for _, host := range []string{"shop.localhost", "panel.example.com", "localhost:8080"} {
		if w := visit("app_blog", at, func(r *http.Request) { r.Host = host }); w.Code != 200 || w.Body.String()[:5] != "blog|" {
			t.Errorf("%s: %d %q", host, w.Code, w.Body)
		}
	}
	if w := visit("app_off", at, nil); w.Code != 503 {
		t.Errorf("a stopped app: %d", w.Code)
	}
	if w := visit("app_gone", at, nil); w.Code != 404 {
		t.Errorf("an unknown app: %d", w.Code)
	}
	if w := visit("app_blog", at, func(r *http.Request) { r.Host = "[bad" }); w.Code != 400 {
		t.Errorf("a broken name: %d", w.Code)
	}
	// Without the tunnel nobody is believed, and the name leads nowhere.
	if w := ask(p, "GET", at, nil); w.Code != 404 {
		t.Errorf("the same name at the front door: %d", w.Code)
	}
}
