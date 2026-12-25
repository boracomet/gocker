package cli

import (
	"net/http"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	ends := func(data string) {
		f.streams("POST /apps/app_blog/run", func(send func(event, data string), _ *http.Request) {
			send("log", line("one\x1b[2J"))
			send("exit", data)
		})
	}
	ends(`{"code":0,"problem":{"en":"","tr":""}}`)
	for args, want := range map[string]string{
		"npm run migrate -- --force --help": `npm run migrate -- --force --help`,
		"-- npm run -n 3":                   `npm run -n 3`,
		"node|-e|log('a b', $X)":            `node -e 'log('\''a b'\'', $X)'`,
		"npm run a && npm run b":            `npm run a && npm run b`,
	} {
		words := strings.Fields(args)
		if strings.Contains(args, "|") {
			words = strings.Split(args, "|")
		} else if strings.Contains(args, "&&") { // in quotes
			words = []string{args}
		}
		r := gocker(t, append([]string{"run", "blog"}, words...)...)
		r.want(t, 0)
		if r.out != "one\n" || r.err != "" {
			t.Errorf("%s: %+v", args, r)
		}
		if got := f.bodies["POST /apps/app_blog/run"]; got != `{"command":`+quoted(want)+`}` {
			t.Errorf("%s: sent %s", args, got)
		}
	}
	ends(`{"code":3,"problem":{"en":"","tr":""}}`)
	gocker(t, "run", "blog", "false").want(t, 3, "one", "ended with the code 3")
	ends(`{"code":256,"problem":{"en":"","tr":""}}`) // would look like 0
	gocker(t, "run", "blog", "false").want(t, 1, "code 256")
	ends(`{"code":0,"problem":{"en":"No shell.","tr":"Kabuk yok."}}`)
	gocker(t, "run", "blog", "false").want(t, 1, "No shell.")
	f.answer("POST /apps/app_blog/run", 409, `{"error":{"code":"not_deployed","message":{"en":"Not live yet.","tr":"x"}}}`)
	gocker(t, "run", "blog", "x").want(t, 1, "Not live yet.")
	gocker(t, "run", "blog", "--help").want(t, 1, "Not live yet.") // the words after the app are not ours
}

func quoted(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `&`, `\u0026`).Replace(s) + `"`
}

// A broken connection must never run the command a second time.
func TestRunIsNotRepeated(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	f.streams("POST /apps/app_blog/run", func(send func(event, data string), _ *http.Request) {
		send("log", line("one"))
		breakOff()
	})
	gocker(t, "run", "blog", "migrate").want(t, 1, "one", "broke before the command had ended")
	f.streams("POST /apps/app_blog/run", func(func(event, data string), *http.Request) {}) // ends without a result
	gocker(t, "run", "blog", "migrate").want(t, 1, "broke before the command had ended")
	if n := strings.Count(strings.Join(f.requests(), "\n"), "/run"); n != 2 {
		t.Errorf("asked %d times", n)
	}
	f.handle("GET /apps", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Connection", "close")
		_, _ = w.Write([]byte(`{"items":[{"id":"app_blog","slug":"blog","name":"Blog"}]}`))
		_ = f.Listener.Close() // gone before the command was sent
	})
	if r := gocker(t, "run", "blog", "migrate"); r.code != 1 || strings.Contains(r.err, "before the command had ended") || !strings.Contains(r.err, "does not answer") {
		t.Errorf("%+v", r)
	}
}
