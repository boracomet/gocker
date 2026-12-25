package cli

import (
	"strings"
	"testing"
)

const guarded = `{"item":{"password":true,"from":["198.51.100.7"],"both":false,"blocked":["192.0.2.44"],"open":["/hooks/*"],"perMinute":300,"address":"","server":"","user":""}}`

func TestAccess(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	f.json("GET /apps/app_blog/guard", `{"item":{"password":false,"from":[],"both":false,"blocked":[],"open":[],"perMinute":0,"server":""}}`)
	f.json("PATCH /apps/app_blog/guard", guarded)
	gocker(t, "access", "blog").want(t, 0, "everybody")
	gocker(t, "access", "blog", "--json").want(t, 0, `"perMinute": 0`)
	for args, want := range map[string]string{
		"--from 198.51.100.7,10.0.0.0/8 --both":               `{"both":true,"from":["198.51.100.7","10.0.0.0/8"]}`,
		"--from 198.51.100.7":                                 `{"both":false,"from":["198.51.100.7"]}`,
		"--limit 300 --open /health,/hooks/* --block 1.2.3.4": `{"blocked":["1.2.3.4"],"open":["/health","/hooks/*"],"perMinute":300}`,
		"--everybody":                 `{"both":false,"from":[],"password":"","people":[]}`,
		"--people @example.com,,devs": `{"people":["@example.com","devs"]}`,
		"--limit 0":                   `{"perMinute":0}`,
	} {
		gocker(t, append([]string{"access", "blog"}, strings.Fields(args)...)...).want(t, 0, "Saved.", "whoever knows the password, and 198.51.100.7 without it", "192.0.2.44", "/hooks/*", "300 requests per minute")
		if got := f.body("PATCH /apps/app_blog/guard"); got != want {
			t.Errorf("%s sent %s", args, got)
		}
	}
	// An empty value takes the addresses away.
	gocker(t, "access", "blog", "--from", "").want(t, 0, "Saved.")
	if got := f.body("PATCH /apps/app_blog/guard"); got != `{"both":false,"from":[]}` {
		t.Errorf("sent %s", got)
	}
	r := runWith(t, func(s *session) { s.Stdin = strings.NewReader("open sesame\n") }, "access", "blog", "--password")
	r.want(t, 0, "Saved.")
	if got := f.body("PATCH /apps/app_blog/guard"); got != `{"password":"open sesame"}` || strings.Contains(r.out+r.err, "sesame") {
		t.Errorf("sent %s, wrote %s", got, r.out+r.err)
	}
	before := len(f.requests())
	runWith(t, func(s *session) { s.Stdin = strings.NewReader("") }, "access", "blog", "--password").want(t, 1, "Nothing was entered")
	for _, r := range f.requests()[before:] {
		if strings.HasPrefix(r, "PATCH") {
			t.Error("nothing was entered, but the panel was told something")
		}
	}

	f.json("GET /apps/app_blog/guard", `{"item":{"password":false,"people":["@example.com"],"company":"Work","from":["198.51.100.7"],"both":true,"blocked":[],"open":[],"perMinute":0,"server":""}}`)
	gocker(t, "access", "blog").want(t, 0, "whoever signs in with Work (@example.com) and comes from 198.51.100.7")
	gocker(t, "access", "blog", "--people", "devs", "--password").want(t, 2, "not for both")

	f.json("GET /apps/app_blog/guard", strings.Replace(guarded, `"server":"","user":""`, `"server":"Frankfurt","user":"guest"`, 1))
	gocker(t, "access", "blog").want(t, 0, "Frankfurt", "guest", "The limit does not work on Frankfurt")
}
