package cli

import (
	"testing"
	"time"
)

func TestTemporaryAddress(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	fast := func(s *session) { s.every = time.Millisecond }
	f.json("POST /apps/app_blog/share", `{"share":{"status":"preparing"}}`)
	f.json("GET /apps/app_blog", `{"item":{"id":"app_blog","slug":"blog","share":{"status":"open","url":"https://quiet-whale.trycloudflare.com"}}}`)
	r := runWith(t, fast, "share", "blog")
	r.want(t, 0, "https://quiet-whale.trycloudflare.com", "only the first time", "gocker share blog --stop")
	if r.out != "https://quiet-whale.trycloudflare.com\n" { // a script can use it as it is
		t.Errorf("output: %q", r.out)
	}
	f.json("GET /apps/app_blog", `{"item":{"id":"app_blog","share":{"status":"failed","problem":{"en":"Cloudflare did not give out an address.","tr":"Cloudflare bir adres vermedi."}}}}`)
	runWith(t, fast, "share", "blog").want(t, 1, "did not give out an address")
	f.json("GET /apps/app_blog", `{"item":{"id":"app_blog","share":null}}`)
	runWith(t, fast, "share", "blog").want(t, 1, "Somebody closed")
	f.json("GET /apps/app_blog", `{"item":{"id":"app_blog","share":{"status":"open","url":"javascript:alert(1)"}}}`)
	runWith(t, fast, "share", "blog").want(t, 1)

	f.json("POST /apps/app_blog/domains/ip", `{"item":{"host":"blog.203-0-113-7.sslip.io"},"url":"http://blog.203-0-113-7.sslip.io"}`)
	if r := gocker(t, "share", "blog", "--sslip"); r.out != "http://blog.203-0-113-7.sslip.io\n" {
		t.Errorf("a name from the IP address: %q %q", r.out, r.err)
	}
	gocker(t, "share", "blog", "--sslip", "--stop").want(t, 2, "not both")

	f.json("DELETE /apps/app_blog/share", `{}`)
	gocker(t, "share", "blog", "--stop").want(t, 0, "The temporary address of Blog is closed.")
	f.answer("POST /apps/app_shop/share", 409, `{"error":{"code":"not_web","message":{"en":"This app has no web page.","tr":"Web sayfası yok."}}}`)
	gocker(t, "share", "shop").want(t, 1, "no web page")
}
