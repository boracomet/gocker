package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

type sender = func(event, data string)

func deploying(f *fakePanel) {
	f.json("POST /apps/app_blog/deploy", `{"deployment":{"id":"dep_13","number":13,"status":"queued"}}`)
	f.json("GET /apps/app_blog", `{"item":{"id":"app_blog","state":"running","url":"https://blog.example.com","current":{"id":"dep_12","number":12}},"volumes":[],"connection":[]}`)
}

func status(s string) string {
	return `{"id":"dep_13","number":13,"status":"` + s + `","error":{"en":"","tr":""}}`
}

func TestDeploy(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	deploying(f)
	for _, c := range []struct {
		last, says string
		code       int
	}{
		{status("live"), "Version 13 of Blog is live.\nhttps://blog.example.com\n", 0},
		{status("replaced"), "is live", 0},
		{`{"id":"dep_13","number":13,"status":"failed","error":{"en":"The build failed.","tr":"Derlenemedi."}}`, "did not go live.\nThe build failed.\n", 1},
		{status("canceled"), "was canceled", 1},
		{status("superseded"), "was skipped", 1},
	} {
		f.streams("GET /deployments/dep_13/stream", func(send sender, _ *http.Request) {
			send("status", status("building"))
			send("log", line("» step 1"))
			send("log", line("\x1b[32mgreen\x1b[0m \x1b]0;title\x07\x1b[2Jdone"))
			send("status", c.last)
			send("end", "{}")
		})
		r := gocker(t, "deploy", "blog")
		r.want(t, c.code, "Version 13 of Blog is on its way.", "» step 1\ngreen done\n", c.says)
		if c.code == 1 {
			r.want(t, 1, "Version 12 is still live.")
		}
	}
	gocker(t, "deploy", "blog", "--commit", "a1b2c3d", "--no-wait").want(t, 0, "gocker versions blog")
	if got := f.body("POST /apps/app_blog/deploy"); got != `{"commitSha":"a1b2c3d"}` {
		t.Errorf("sent %s", got)
	}
	// A commit that would be ignored must not end in another version going live.
	f.json("POST /apps/app_shop/deploy", `{"deployment":{"id":"dep_13","number":13,"status":"queued"}}`)
	gocker(t, "deploy", "shop", "--commit", "a1b2c3d", "--no-wait").want(t, 1, "has no commits", "Nothing was started")
	gocker(t, "deploy", "blog", "--commit", " ", "--no-wait").want(t, 2, "is empty")
	if f.body("POST /apps/app_shop/deploy") != "" {
		t.Error("deployed another version than the one asked for")
	}
	gocker(t, "deploy", "shop", "--no-wait").want(t, 0)
}

func TestDeployReconnectsWithoutRepeating(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	deploying(f)
	f.streams("GET /deployments/dep_13/stream",
		func(send sender, _ *http.Request) { send("log", line("one")); send("log", line("two")); breakOff() },
		func(sender, *http.Request) { breakOff() },
		func(send sender, _ *http.Request) { send("log", line("one")) }, // ended properly, but too early
		func(send sender, _ *http.Request) {
			for _, l := range []string{"one", "two", "two", "three"} {
				send("log", line(l))
			}
			send("status", status("live"))
			send("end", "{}")
		})
	r := gocker(t, "deploy", "blog")
	r.want(t, 0, "is on its way.\none\ntwo\ntwo\nthree\nVersion 13")
	if strings.Count(r.err, "Trying again") != 1 {
		t.Errorf("one break should be told once: %s", r.err)
	}
}

func TestDeployLosesThePanel(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	deploying(f)
	f.streams("GET /deployments/dep_13/stream", func(sender, *http.Request) { breakOff() })
	gocker(t, "deploy", "blog").want(t, 1, "We lost the connection", "gocker versions blog")
	if n := len(slices.DeleteFunc(f.requests(), func(r string) bool { return !strings.HasSuffix(r, "/stream") })); n != maxRetries+1 {
		t.Errorf("connected %d times", n)
	}
	// An answer that will not change is not asked for again.
	f.answer("GET /deployments/dep_13/stream", 401, `{"error":{"code":"unauthorized","message":{"en":"x","tr":"x"}}}`)
	before := len(f.requests())
	r := gocker(t, "deploy", "blog")
	r.want(t, 1, "key in GOCKER_TOKEN", "The deployment itself goes on")
	if n := len(f.requests()) - before; n != 3 { // the apps, the deployment, one stream
		t.Errorf("%d requests", n)
	}
	f.answer("GET /deployments/dep_13/stream", 404, `{"error":{"code":"not_found","message":{"en":"We could not find that.","tr":"x"}}}`)
	gone := gocker(t, "deploy", "blog")
	gone.want(t, 1, "We could not find that.")
	if strings.Contains(r.err+gone.err, "lost the connection") || strings.Contains(gone.err, "goes on") {
		t.Errorf("a clear answer was called a lost connection: %s%s", r.err, gone.err)
	}
}

func TestStopWatchingADeployment(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	deploying(f)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.streams("GET /deployments/dep_13/stream", func(send sender, r *http.Request) {
		send("log", line("one"))
		cancel() // Ctrl+C
		<-r.Context().Done()
	})
	runCtx(t, ctx, nil, "deploy", "blog").want(t, 1, "You stopped watching. The deployment goes on", "gocker versions blog")
	for _, r := range f.requests() {
		if strings.Contains(r, "cancel") {
			t.Error("the deployment was canceled")
		}
	}
}

const history = `{"items":[
	{"id":"dep_12","number":12,"status":"live","artifact":"img:12","commitSha":"a1b2c3d4e5","commitMessage":"Fix the header","createdByName":"Bora","createdAt":1700000000000,"canRollback":false},
	{"id":"dep_11","number":11,"status":"failed","artifact":"","commitMessage":"Broken","canRollback":false},
	{"id":"dep_10","number":10,"status":"replaced","artifact":"img:10","commitSha":"0123456789","commitMessage":"New page","canRollback":true},
	{"id":"dep_9","number":9,"status":"replaced","artifact":"img:9","canRollback":true}]}`

func TestVersionsAndRollback(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	f.json("GET /apps/app_blog/deployments", history)
	gocker(t, "versions", "blog").want(t, 0, "NUMBER", "Live", "a1b2c3d", "Fix the header", "Bora", "Earlier version", "gocker rollback blog <number>")
	gocker(t, "versions", "blog", "--json").want(t, 0, `"canRollback": true`)

	f.json("POST /apps/app_blog/rollback", `{"deployment":{"id":"dep_13","number":13,"status":"queued"}}`)
	f.json("GET /apps/app_blog", `{"item":{"id":"app_blog"}}`)
	f.streams("GET /deployments/dep_13/stream", func(send sender, _ *http.Request) { send("status", status("live")); send("end", "{}") })
	for args, id := range map[string]string{"rollback blog": "dep_10", "rollback blog 9": "dep_9", "rollback blog #10 --no-wait": "dep_10"} {
		gocker(t, strings.Fields(args)...).want(t, 0, "Going back to version")
		if got := f.body("POST /apps/app_blog/rollback"); got != fmt.Sprintf(`{"deploymentId":%q}`, id) {
			t.Errorf("%s: sent %s", args, got)
		}
	}
	gocker(t, "rollback", "blog", "11").want(t, 1, "cannot go back to version 11")
	gocker(t, "rollback", "blog", "12").want(t, 1, "live already")
	gocker(t, "rollback", "blog", "99").want(t, 1, "no version 99")
	f.json("GET /apps/app_shop/deployments", `{"items":[]}`)
	gocker(t, "rollback", "shop").want(t, 1, "no earlier version")
}

func TestPromote(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	f.json("GET /apps/app_blog/deployments", history)
	f.json("GET /apps/app_blog/targets", `{"items":[{"id":"app_shop","differs":["VITE_API"]}]}`)
	f.json("POST /apps/app_shop/promote", `{"deployment":{"id":"dep_90","number":90,"status":"queued"}}`)
	gocker(t, "promote", "blog", "shop", "#10", "--no-wait").want(t, 0, "Version 10 of blog goes to shop", "VITE_API")
	if got := f.body("POST /apps/app_shop/promote"); got != `{"deploymentId":"dep_10"}` {
		t.Error(got)
	}
	gocker(t, "promote", "blog", "shop", "--no-wait").want(t, 0, "Version 12 of blog")
	gocker(t, "promote", "blog", "shop", "99").want(t, 1, "no version 99")
	gocker(t, "promote", "blog", "shop", "x").want(t, 2, "is a number")
}

func TestRollbackAfterARollback(t *testing.T) {
	d := func(n int, artifact, trigger string) deployment {
		return deployment{Deployment: core.Deployment{ID: fmt.Sprint("dep_", n), Number: n, Artifact: artifact, Trigger: trigger}, CanRollback: true}
	}
	live := d(4, "img:2", core.TriggerRollback) // 3 was bad, so somebody went back to 2
	app := appView{App: core.App{CurrentID: live.ID, Slug: "blog", Name: "Blog"}, Current: &live.Deployment}
	got, err := target(app, []deployment{live, d(3, "img:3", ""), d(2, "img:2", ""), d(1, "img:1", "")}, 0)
	if err != nil || got.Number != 1 {
		t.Errorf("went to %d, %v; 3 is the version that was just left", got.Number, err)
	}
}

func TestLogs(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	all := func(from, to int) (lines []string) {
		for i := from; i <= to; i++ {
			lines = append(lines, fmt.Sprint("line ", i))
		}
		return lines
	}
	give := func(end func(), lines ...string) func(sender, *http.Request) {
		return func(send sender, _ *http.Request) {
			for _, l := range lines {
				send("log", line(l))
			}
			end()
		}
	}
	f.streams("GET /apps/app_blog/logs",
		give(breakOff, all(8, 10)...),
		give(breakOff, all(1, 5)...),                                       // breaks before it reaches what we know
		give(func() {}, all(1, 12)...),                                     // two lines were written meanwhile
		give(func() {}, all(1, 12)...),                                     // nothing new
		give(func() {}, "new version", "line 1"),                           // the app was deployed again
		func(_ sender, r *http.Request) { cancel(); <-r.Context().Done() }) // Ctrl+C
	r := runCtx(t, ctx, nil, "logs", "blog", "-n", "3")
	r.want(t, 0)
	if want := strings.Join(append(all(8, 12), "new version", "line 1"), "\n") + "\n"; r.out != want {
		t.Errorf("got:\n%s\nwant:\n%s", r.out, want)
	}
	if asked := f.requests(); !strings.HasSuffix(asked[1], "tail=3") || !strings.HasSuffix(asked[2], fmt.Sprint("tail=", 3+maxGap)) {
		t.Errorf("asked for %v", asked)
	}
}

// After a break the earlier lines are held back until we know which ones are new. An app that writes all the time
// must not keep them back for longer than a moment, and Ctrl+C must not throw them away.
func TestLogsOfABusyAppAfterABreak(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	for name, patience := range map[string]time.Duration{"while it writes": 40 * time.Millisecond, "at Ctrl+C": time.Hour} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		out := &safeBuffer{}
		f.streams("GET /apps/app_blog/logs",
			func(send sender, _ *http.Request) { send("log", line("old 1")); send("log", line("old 2")) },
			func(send sender, r *http.Request) {
				send("log", line("old 1"))
				send("log", line("old 2"))
				for i := 1; r.Context().Err() == nil; i++ {
					send("log", line(fmt.Sprint("new ", i)))
					if patience == time.Hour && i == 30 || strings.Contains(out.String(), "new 3\n") {
						cancel()
					} else if i == 300 {
						t.Errorf("%s: 300 new lines and none was shown", name)
						cancel()
					}
					time.Sleep(5 * time.Millisecond) // never a pause
				}
			})
		runCtx(t, ctx, func(s *session) { s.settle = patience; s.out = newSink(out) }, "logs", "blog").want(t, 0)
		if got := out.String(); !strings.HasPrefix(got, "old 1\nold 2\nnew 1\nnew 2\nnew 3\n") {
			t.Errorf("%s:\n%s", name, got)
		}
		cancel()
	}
}

// A full disk ends the command: nobody can see what comes after it.
func TestLogsStopWhenNobodyCanReadThem(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	f.streams("GET /apps/app_blog/logs", func(send sender, r *http.Request) {
		send("log", line("one"))
		<-r.Context().Done()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	runCtx(t, ctx, func(s *session) { s.out = newSink(fullDisk{}) }, "logs", "blog").want(t, 1, "could not be written")
	if ctx.Err() != nil {
		t.Error("it went on until somebody stopped it")
	}
}

// A server that is gone, or that takes the connection and says nothing, must not keep a script waiting for ever.
func TestRetriesEnd(t *testing.T) {
	for name, dial := range map[string]func(context.Context, string, string) (net.Conn, error){
		"packets are dropped": func(ctx context.Context, _, _ string) (net.Conn, error) {
			select {
			case <-time.After(10 * time.Second):
			case <-ctx.Done():
			}
			return nil, errors.New("timed out")
		},
		"silence": func(context.Context, string, string) (net.Conn, error) {
			here, there := net.Pipe()
			go func() {
				_, _ = there.Read(make([]byte, 4096))
				_, _ = io.WriteString(there, "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n")
			}()
			return fakeConn{here, "127.0.0.1:5000", "127.0.0.1:7878"}, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			home(t)
			synctest.Test(t, func(t *testing.T) {
				s := newSession(Env{Stdout: io.Discard, Stderr: io.Discard})
				tries := 0
				s.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
					tries++
					return dial(ctx, network, addr)
				}
				var err error
				if s.panel, err = s.newPanel("http://127.0.0.1:7878", testToken, false); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
				defer cancel()
				if err := s.watch(ctx, &deployWatcher{s: s, id: "dep_1"}); err == nil || ctx.Err() != nil || tries != maxRetries+1 {
					t.Errorf("%d tries, %v", tries, err)
				}
				s.panel.http.CloseIdleConnections()
			})
		})
	}
}

func TestLogsThePanelCannotRead(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	f.answer("GET /apps/app_blog/logs", 503, `{"error":{"code":"engine","message":{"en":"Docker is not running.","tr":"x"}}}`)
	gocker(t, "logs", "blog").want(t, 1, "Docker is not running.")
	if n := len(f.requests()); n != 2 {
		t.Errorf("%d requests: a clear answer was asked for again", n)
	}
	gocker(t, "logs", "shop").want(t, 1, "has not been live yet")
}

func TestLogsJSONAndEnd(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	f.streams("GET /apps/app_blog/logs", func(send sender, _ *http.Request) { send("log", line("a\x1b[31mb\u009b")) },
		func(sender, *http.Request) {
			f.answer("GET /apps/app_blog/logs", 404, `{"error":{"code":"not_found","message":{"en":"We could not find that.","tr":"x"}}}`)
		})
	r := gocker(t, "logs", "blog", "--json")
	r.want(t, 1, "We could not find that.") // the app was deleted
	if r.out != `{"line":"a\u001b[31mb\u009b"}`+"\n" {
		t.Errorf("%q", r.out)
	}
}

// Each case: what was printed, what the panel sends after the break, how many of those are old.
func TestKnownLines(t *testing.T) {
	for name, c := range map[string]struct {
		tail     int
		seen     string
		held     string
		complete bool // the panel sent as many lines as asked for, so there may be older ones
		want     int
	}{
		"short log":                    {300, "abc", "abcde", false, 3},
		"nothing new":                  {300, "abc", "abc", false, 3},
		"a line that repeats itself":   {300, "aa", "aaaa", false, 2},
		"older lines before":           {3, "xyz", "uvwxyzab", true, 6},
		"part of what we know is gone": {3, "xyz", "yzabcdefg", true, 2},
		"everything is new":            {3, "xyz", "abcdefghi", true, 0},
		"a new version of the app":     {300, "abc", "xc", false, 0},
	} {
		w := &logWatcher{tail: c.tail, printed: len(c.seen), want: len(c.held) + 1}
		if c.complete {
			w.want = len(c.held)
		}
		for _, r := range c.seen {
			w.seen = append(w.seen, uint64(r))
		}
		for _, r := range c.held {
			w.heldSums = append(w.heldSums, uint64(r))
		}
		if got := w.known(); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}

func TestApprove(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	gocker(t, "approve", "blog").want(t, 1, "No version of Blog waits")
	f.json("GET /apps/app_blog", `{"item":{"id":"app_blog","name":"Blog","slug":"blog","waiting":{"deployment":{"id":"dep_9","number":9,"status":"waiting","waitsFor":"approval"},"until":1798185600000}}}`)
	f.json("GET /apps", `{"items":[{"id":"app_blog","name":"Blog","slug":"blog","waiting":{"deployment":{"id":"dep_9","number":9,"status":"waiting","waitsFor":"approval"},"until":1798185600000}}]}`)
	f.json("POST /deployments/dep_9/approve", `{"deployment":{"id":"dep_9","number":9,"status":"waiting","waitsFor":"freeze"}}`)
	gocker(t, "approve", "blog").want(t, 0, "Version 9 goes live by itself on "+when(1798185600000))
	if got := f.body("POST /deployments/dep_9/approve"); got != `{"now":false}` {
		t.Errorf("sent %s", got)
	}
	f.json("POST /deployments/dep_9/approve", `{"deployment":{"id":"dep_9","number":9,"status":"queued"}}`)
	gocker(t, "approve", "blog", "--anyway", "--no-wait").want(t, 0, "Version 9 of Blog is on its way.")
	if got := f.body("POST /deployments/dep_9/approve"); got != `{"now":true}` {
		t.Errorf("sent %s", got)
	}
}

func TestDeployShortCommit(t *testing.T) {
	const whole = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	f := newFake(t)
	signIn(t, f)
	deploying(f)
	f.json("GET /apps/app_blog/deployments", `{"items":[{"id":"dep_2","number":2,"commitSha":"`+whole+`"},{"id":"dep_1","number":1,"commitSha":"`+whole+`"},
		{"id":"dep_0","number":0,"commitSha":"ffffffff00000000000000000000000000000001"},{"id":"dep_3","number":3,"commitSha":"ffffffff00000000000000000000000000000002"}]}`)
	for typed, sent := range map[string]string{"A1b2c3d": whole, whole: whole, "ffffffff": "ffffffff", "1234567": "1234567"} {
		gocker(t, "deploy", "blog", "--commit", typed, "--no-wait")
		if got := f.body("POST /apps/app_blog/deploy"); !strings.Contains(got, `"commitSha":"`+sent+`"`) {
			t.Errorf("%s: sent %s", typed, got)
		}
	}
}
