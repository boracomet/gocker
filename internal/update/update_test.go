package update

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

type world struct {
	*testing.T
	s        *Service
	h        http.Handler
	who      *core.Principal
	now      time.Time
	answer   string // of GitHub
	status   int
	asked    int
	notReady error
	launched []string // the variables of each run
	noLaunch error
	mu       sync.Mutex
	events   []core.Event
	records  []string
}

func (w *world) Authenticate(*http.Request, string) (*core.Principal, error) { return w.who, nil }
func (w *world) Notify(_ context.Context, e core.Event) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.events = append(w.events, e)
}
func (w *world) Record(_ context.Context, _ *core.Principal, action, _, _ string, _ map[string]any) {
	w.records = append(w.records, action)
}

func newWorld(t *testing.T) *world {
	dir := t.TempDir()
	box, err := secret.Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, dir+"/gocker.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	w := &world{T: t, now: time.Now(), status: 200, who: &core.Principal{UserID: "u", Locale: "tr", Caps: []core.Cap{core.CapAll}},
		answer: `{"tag_name":"v0.4.0","body":"Faster.","html_url":"https://github.com/x/y","published_at":"2026-12-01T00:00:00Z"}`}
	hub := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		w.asked++
		rw.WriteHeader(w.status)
		_, _ = rw.Write([]byte(w.answer))
	}))
	t.Cleanup(hub.Close)
	w.s = New(Options{Store: st, Notify: w, Audit: w, DataDir: dir, Version: "v0.3.0", Confirm: func(*gin.Context) {},
		Ready: func(context.Context) error { return w.notReady },
		Launch: func(_ context.Context, script []byte, env []string, _ string) error {
			if string(script) != "the installer" {
				t.Errorf("another script: %q", script)
			}
			w.launched = append(w.launched, strings.Join(env, " "))
			return w.noLaunch
		}}, []byte("the installer"))
	w.s.now, w.s.url = func() time.Time { return w.now }, hub.URL
	w.h = httpx.New(httpx.Options{Auth: w, Modules: []httpx.Module{w.s}})
	return w
}

func (w *world) want(status int, code, method, path, body string) map[string]any {
	w.Helper()
	r := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
	r.Header.Set("X-Gocker", "1")
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	e, _ := out["error"].(map[string]any)
	if got, _ := e["code"].(string); rec.Code != status || got != code {
		w.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
	}
	return out
}

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"v0.4.0", "v0.3.9", true}, {"v0.10.0", "v0.9.0", true}, {"v1.0.0", "v0.99.99", true}, {"v0.4.0", "v0.4.0-rc.1", true},
		{"v0.3.0", "v0.3.0", false}, {"v0.3.0", "v0.4.0", false}, {"v0.4.0-rc.1", "v0.4.0", false}, {"v9.0.0", "dev", false}, {"latest", "v0.1.0", false},
	} {
		if newer(c.a, c.b) != c.want {
			t.Errorf("newer(%s, %s) is not %v", c.a, c.b, c.want)
		}
	}
}

func TestUpdate(t *testing.T) {
	w := newWorld(t)
	if out := w.want(200, "", "GET", "/update", ""); out["latest"] != nil || w.asked != 0 {
		t.Errorf("GitHub was asked without being told to: %v", out)
	}
	w.want(409, "newest", "POST", "/update", `{"version":"v0.4.0"}`) // nobody looked yet
	out := w.want(200, "", "POST", "/update/look", "")
	if out["newer"] != true || out["latest"].(map[string]any)["version"] != "v0.4.0" {
		t.Errorf("found %v", out)
	}
	w.want(409, "newest", "POST", "/update", `{"version":"v0.5.0"}`)
	w.notReady = ErrByHand
	if out := w.want(200, "", "GET", "/update", ""); out["problem"] == nil {
		t.Error("the page is not told that this Gocker cannot replace itself")
	}
	w.want(409, "by_hand", "POST", "/update", `{"version":"v0.4.0"}`)
	w.notReady, w.noLaunch = nil, errors.New("no systemd-run")
	w.want(503, "not_started", "POST", "/update", `{"version":"v0.4.0"}`)
	w.noLaunch = nil
	w.want(200, "", "POST", "/update", `{"version":"v0.4.0"}`)
	if len(w.launched) != 2 || w.launched[1] != "VERSION=v0.4.0 GOCKER_LANG=tr" {
		t.Errorf("launched %q", w.launched)
	}
	w.want(409, "update_running", "POST", "/update", `{"version":"v0.4.0"}`)
	last := func() string {
		return w.want(200, "", "GET", "/update", "")["last"].(map[string]any)["state"].(string)
	}
	if last() != outRunning {
		t.Error("not shown as running")
	}
	// The old program answers again: the installer went back.
	if err := os.WriteFile(w.s.logFile(), []byte("gocker: the update was undone\n"+endMark+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if o := w.s.last(); o.State != outFailed || o.Log != "gocker: the update was undone" {
		t.Errorf("after going back: %+v", o)
	}
	// The new one answers.
	w.s.o.Version = "v0.4.0"
	if last() != outDone {
		t.Error("not shown as done")
	}
	w.want(409, "newest", "POST", "/update", `{"version":"v0.4.0"}`)
	w.s.o.Version = "dev"
	w.want(409, "own_build", "POST", "/update", `{"version":"v0.4.0"}`)

	w.who = &core.Principal{UserID: "v", Caps: []core.Cap{core.CapSettings}}
	w.want(403, "forbidden", "POST", "/update", `{"version":"v0.4.0"}`)
}

func TestLostUpdate(t *testing.T) {
	w := newWorld(t)
	w.want(200, "", "POST", "/update/look", "")
	w.want(200, "", "POST", "/update", `{"version":"v0.4.0"}`)
	w.now = w.now.Add(giveUp + time.Minute) // the machine lost power
	if w.s.last().State != outFailed {
		t.Error("an update without an end blocks the next one")
	}
	w.want(200, "", "POST", "/update", `{"version":"v0.4.0"}`)
}

func TestStrangeAnswers(t *testing.T) {
	w := newWorld(t)
	w.answer = `{"tag_name":"v1.0.0; rm -rf /"}`
	w.want(503, "no_answer", "POST", "/update/look", "")
	w.answer = `<html>`
	w.want(503, "no_answer", "POST", "/update/look", "")
	w.status = 404
	w.want(503, "not_public", "POST", "/update/look", "")
	w.status, w.answer = 200, `{"tag_name":"v0.4.0","html_url":"javascript:alert(1)"}`
	if out := w.want(200, "", "POST", "/update/look", ""); out["latest"].(map[string]any)["url"] != "" {
		t.Errorf("a strange address: %v", out)
	}
}

func TestDaily(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	day := func() {
		t.Helper()
		if _, err := w.s.daily(ctx); err != nil {
			t.Fatal(err)
		}
		w.now = w.now.Add(lookEvery + time.Minute)
	}
	if day(); w.asked != 0 {
		t.Error("asked without being told to")
	}
	w.want(200, "", "PUT", "/update", `{"daily":true}`)
	day()
	day()
	if w.asked != 2 || len(w.events) != 1 || w.events[0].Kind != core.EventUpdate {
		t.Errorf("asked %d times, told %v", w.asked, w.events)
	}
	w.answer = `{"tag_name":"v0.4.1"}`
	if day(); len(w.events) != 2 {
		t.Error("the next version was not told")
	}
	w.now = w.now.Add(-lookEvery / 2)
	if wait, err := w.s.daily(ctx); err != nil || w.asked != 3 || wait <= 0 || wait > lookEvery {
		t.Errorf("asked %d times, waits %s, %v", w.asked, wait, err)
	}
}

func TestLaunch(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("PowerShell runs it on Windows")
	}
	dir := filepath.Join(t.TempDir(), "it's a folder")
	log := filepath.Join(dir, "update.log")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Launch(context.Background(), Way{}, dir, []byte("echo \"to $VERSION\"; echo oops >&2; exit 3\n"), []string{"VERSION=v9"}, log); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		if strings.Contains(tail(log, 1000), endMark) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := tail(log, 1000); got != "to v9\noops\n"+endMark+"\n" {
		t.Errorf("the log says %q", got)
	}
}
