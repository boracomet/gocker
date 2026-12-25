package gitsrc

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// hook sends a signed webhook and returns the answer.
func (b *bench) hook(id, event, secret, body string) (int, string) {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return b.rawHook("POST", "/hooks/git/"+id, event, "sha256="+hex.EncodeToString(mac.Sum(nil)), body)
}

func (b *bench) rawHook(method, path, event, sig, body string) (int, string) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("X-GitHub-Event", event)
	r.Header.Set("X-Hub-Signature-256", sig)
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func push(ref, before, after string) string {
	return fmt.Sprintf(`{"ref":%q,"before":%q,"after":%q,"deleted":%v,"commits":[]}`, ref, before, after, strings.Trim(after, "0") == "")
}

// work handles every waiting push and reports how many there were.
func (b *bench) work() (n int) {
	for {
		select {
		case j := <-b.s.jobs:
			n++
			if err := b.s.handlePush(context.Background(), j); err != nil {
				b.t.Error(err)
			}
		default:
			return n
		}
	}
}

func (b *bench) turnOnHook(id string) (secret string) {
	b.t.Helper()
	if c := b.call("POST", "/repos/"+id+"/webhook", "", nil); c != 200 {
		b.t.Fatalf("webhook: %d", c)
	}
	b.gh.set(func() {
		if len(b.gh.hooks) != 1 {
			b.t.Fatalf("%d hooks on GitHub", len(b.gh.hooks))
		}
		for _, h := range b.gh.hooks {
			if h.URL != "https://hooks.example.com/hooks/git/"+id || h.ContentType != "json" || h.InsecureSSL != "0" || len(h.Secret) < 32 {
				b.t.Fatalf("hook %+v", h)
			}
			secret = h.Secret
		}
	})
	return secret
}

func TestHookAnswersStrangersAlike(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	body := push("refs/heads/main", shaA, shaB)
	_, off := b.hook(id, "push", "guess", body) // no webhook yet
	secret := b.turnOnHook(id)
	want := 0
	for name, try := range map[string]func() (int, string){
		"unknown repository": func() (int, string) { return b.hook("repo_none", "push", secret, body) },
		"wrong secret":       func() (int, string) { return b.hook(id, "push", "guess", body) },
		"empty secret":       func() (int, string) { return b.hook(id, "push", "", body) },
		"no signature":       func() (int, string) { return b.rawHook("POST", "/hooks/git/"+id, "push", "", body) },
		"short signature":    func() (int, string) { return b.rawHook("POST", "/hooks/git/"+id, "push", "sha256=00", body) },
		"get":                func() (int, string) { return b.rawHook("GET", "/hooks/git/"+id, "push", "", "") },
		"other path":         func() (int, string) { return b.rawHook("POST", "/hooks/other", "push", "", body) },
	} {
		status, text := try()
		if want == 0 {
			want = status
		}
		if status != 404 || text != off {
			t.Errorf("%s: %d %s", name, status, text)
		}
	}
	if b.work() != 0 {
		t.Error("a message without a valid signature was used")
	}
	var sealed string
	if b.scan(&sealed, `SELECT webhook_secret_enc FROM repos`); strings.Contains(sealed, secret) {
		t.Error("the secret is stored in plain text")
	}
}

func TestHookEvents(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.app("app_1", id, "main", true, core.StateRunning)
	secret := b.turnOnHook(id)
	zero := strings.Repeat("0", 40)
	for name, c := range map[string]struct {
		event, body string
		status      int
	}{
		"ping":           {"ping", `{"zen":"x"}`, 200},
		"other event":    {"issues", `{}`, 200},
		"deleted tag":    {"push", push("refs/tags/v1", shaA, zero), 200},
		"note":           {"push", push("refs/notes/x", zero, shaB), 200},
		"deleted branch": {"push", push("refs/heads/main", shaA, zero), 200},
		"odd branch":     {"push", push("refs/heads/-x", shaA, shaB), 200},
		"not json":       {"push", `payload=%7B`, 400},
		"too large":      {"push", strings.Repeat(" ", maxHookBody+1), 413},
	} {
		if status, text := b.hook(id, c.event, secret, c.body); status != c.status {
			t.Errorf("%s: %d %s", name, status, text)
		}
		if n := b.work(); n != 0 {
			t.Errorf("%s: caused work", name)
		}
	}
	calls := b.headCalls()
	if b.hook(id, "push", secret, push("refs/tags/v1", zero, shaB)); b.work() != 1 || b.headCalls() != calls || len(b.dep.list()) != 0 {
		t.Error("a tag that no app follows was looked at")
	}
	for range hookQueue {
		if status, _ := b.hook(id, "push", secret, push("refs/heads/main", shaA, shaB)); status != 200 {
			t.Fatal(status)
		}
	}
	if status, _ := b.hook(id, "push", secret, push("refs/heads/main", shaA, shaB)); status != 503 {
		t.Errorf("a full queue answered %d", status)
	}
}

func TestPushDeploysOnce(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.app("app_1", id, "main", true, core.StateRunning)
	secret := b.turnOnHook(id)
	b.round() // records shaA
	calls := b.headCalls()

	msg := push("refs/heads/main", shaA, shaB)
	b.hook(id, "push", secret, msg)
	b.hook(id, "push", secret, msg) // GitHub may send it twice
	b.work()
	got := b.dep.list()
	if len(got) != 1 || got[0].Trigger != core.TriggerPush || got[0].CommitSHA != shaB {
		t.Fatalf("deployed %+v", got)
	}
	if b.headCalls() != calls {
		t.Error("a push that continues from the known commit needs no question to GitHub")
	}
	// The timer sees the same commit a little later. GitHub's API may even still show the old one at first.
	b.round()
	if len(b.dep.list()) != 1 {
		t.Error("the timer deployed right after the webhook")
	}
	b.gh.set(func() { b.gh.heads["main"] = shaB })
	b.sleep(2 * afterPushWait * 2)
	b.round()
	if len(b.dep.list()) != 1 {
		t.Error("the webhook and the timer both deployed")
	}
	// An old message sent again must not bring the old version back: GitHub is asked instead.
	b.gh.set(func() { b.gh.heads["main"] = shaC })
	b.hook(id, "push", secret, push("refs/heads/main", shaC, shaA))
	b.work()
	if got := b.dep.list(); len(got) != 2 || got[1].CommitSHA != shaC || got[1].Trigger != core.TriggerPush {
		t.Errorf("deployed %+v", got)
	}
	// A branch nobody follows is not recorded.
	b.hook(id, "push", secret, push("refs/heads/dev", shaA, shaB))
	b.work()
	if h, _ := b.s.heads(context.Background(), id); len(h) != 1 {
		t.Errorf("heads %v", h)
	}
}

func TestWebhookOnAndOff(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	first := b.turnOnHook(id)
	if second := b.turnOnHook(id); second == first { // also checks that the old one was removed on GitHub
		t.Error("the secret was used again")
	}
	if c := b.call("DELETE", "/repos/"+id+"/webhook", "", nil); c != 200 || len(b.gh.hooks) != 0 {
		t.Errorf("%d, %d hooks left", c, len(b.gh.hooks))
	}
	b.gh.set(func() { b.gh.override = forbidPath("/hooks", `{}`) })
	msg := b.wantFail("POST", "/repos/"+id+"/webhook", "", 409, "github_permission")
	if !strings.Contains(msg.EN, "Webhooks") {
		t.Errorf("%+v", msg)
	}
	var on int
	if b.scan(&on, `SELECT webhook_on + LENGTH(webhook_secret_enc) FROM repos`); on != 0 {
		t.Error("a webhook that was not created is marked as on")
	}
	b.gh.set(func() { b.gh.override = nil })
	b.turnOnHook(id)
	b.gh.set(func() { clear(b.gh.hooks) }) // deleted by hand on GitHub: nothing left to do
	if c := b.call("DELETE", "/repos/"+id+"/webhook", "", nil); c != 200 {
		t.Errorf("already gone on GitHub: %d", c)
	}
	// GitHub answers 403 or 404 when the token may not see webhooks. Both mean that it is still there.
	for _, status := range []int{403, 404} {
		b.gh.set(func() { clear(b.gh.hooks) })
		b.turnOnHook(id)
		b.gh.set(func() {
			b.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
				if !strings.Contains(r.URL.Path, "/hooks") {
					return false
				}
				w.WriteHeader(status)
				return true
			}
		})
		b.wantFail("DELETE", "/repos/"+id+"/webhook", "", 409, "webhook_left_on_github")
		if b.scan(&on, `SELECT webhook_on FROM repos`); on != 0 {
			t.Error("Gocker still listens")
		}
		b.gh.set(func() { b.gh.override = nil })
	}

	b.base = ""
	var out struct{ Webhook webhookInfo }
	if b.call("GET", "/repos/"+id, "", &out); out.Webhook.Reachable || out.Webhook.URL != "" || !strings.Contains(out.Webhook.Help.EN, "every minute") || !strings.Contains(out.Webhook.Help.TR, "her dakika") {
		t.Errorf("%+v", out.Webhook)
	}
	b.wantFail("POST", "/repos/"+id+"/webhook", "", 409, "webhook_not_possible")
}

func TestWebhookLeftFromALostAnswerIsTakenOver(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	patched := ""
	b.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.Method + " " + r.URL.Path {
		case "POST /repos/acme/blog/hooks":
			w.WriteHeader(422)
			_, _ = w.Write([]byte(`{"message":"Validation Failed","errors":[{"message":"Hook already exists on this repository"}]}`))
		case "GET /repos/acme/blog/hooks":
			_, _ = fmt.Fprintf(w, `[{"id":1,"config":{"url":"https://other"}},{"id":42,"config":{"url":"https://hooks.example.com/hooks/git/%s"}}]`, id)
		case "PATCH /repos/acme/blog/hooks/42":
			patched = r.URL.Path
			_, _ = w.Write([]byte(`{"id":42}`))
		default:
			return false
		}
		return true
	}
	if c := b.call("POST", "/repos/"+id+"/webhook", "", nil); c != 200 || patched == "" {
		t.Fatalf("%d, patched %q", c, patched)
	}
	var remote string
	if b.scan(&remote, `SELECT webhook_remote_id FROM repos`); remote != "42" {
		t.Errorf("remote ID %q", remote)
	}
}

// slowBody says when somebody waits for it and then sends nothing until it is closed.
type slowBody struct {
	started chan struct{}
	*io.PipeReader
}

func (s slowBody) Read(p []byte) (int, error) {
	s.started <- struct{}{}
	return s.PipeReader.Read(p)
}

func TestSlowSendersDoNotBlockWebhooks(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.app("app_1", id, "main", true, core.StateRunning)
	secret := b.turnOnHook(id)
	b.round()
	var wg sync.WaitGroup
	defer wg.Wait()
	slow := func(from, repo string) {
		pr, pw := io.Pipe()
		t.Cleanup(func() { _ = pw.Close() })
		body := slowBody{make(chan struct{}, 1), pr}
		r := httptest.NewRequest("POST", "/hooks/git/"+repo, body)
		r.RemoteAddr = from
		r.Header.Set("X-Hub-Signature-256", "sha256="+strings.Repeat("0", 64))
		w := httptest.NewRecorder()
		done := make(chan struct{})
		go func() { b.h.ServeHTTP(w, r); close(done) }()
		select {
		case <-body.started:
		case <-done: // refused at once
			if w.Code != 503 {
				t.Errorf("a slow sender got %d", w.Code)
			}
		}
	}
	for i := range 3 * hookReaders {
		slow(fmt.Sprintf("198.51.100.%d:1", i), "nobody") // does not know a webhook
		slow(fmt.Sprintf("[2001:db8::%d]:1", i), id)      // knows one, but has a single network
	}
	if status, text := b.hook(id, "push", secret, push("refs/heads/main", shaA, shaB)); status != 200 {
		t.Fatalf("a real push got %d %s", status, text)
	}
	if b.work(); len(b.dep.list()) != 1 {
		t.Error("the push was not used")
	}
}

func TestSender(t *testing.T) {
	for remote, want := range map[string]string{
		"203.0.113.7:4000": "203.0.113.7", "[::ffff:203.0.113.7]:1": "203.0.113.7", "[2001:db8:1:2:3::4]:1": "2001:db8:1:2::/64",
		"127.0.0.1:9": "", "[::1]:9": "", "172.17.0.1:9": "",
	} {
		if got := sender(remote); got != want {
			t.Errorf("%s: %q, want %q", remote, got, want)
		}
	}
	var p places
	for range hookReaders {
		if !p.take("", hookReaders) {
			t.Error("a tunnel is treated as one sender")
		}
	}
	if p.take("", hookReaders) {
		t.Error("there is no limit")
	}
	for range hookReaders {
		p.give("")
	}
	if p.all != 0 || len(p.from) != 0 {
		t.Errorf("%+v is left", p.from)
	}
}
