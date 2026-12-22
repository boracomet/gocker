package deploy

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func TestOldStorageIsDeletedWithTheApp(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(nil, nil, stored)
	w.live(app.ID)
	path := "/apps/" + app.ID
	w.ok("owner", "PUT", path+"/volumes", `{"items":[{"name":"renamed","path":"/data"}]}`)
	w.ok("owner", "PUT", path+"/volumes", `{"items":[]}`)
	w.must(w.Delete(bg, app, true))
	if h := w.drv.history(); strings.Count(h, "volume data") != 1 || strings.Count(h, "volume renamed") != 1 {
		t.Fatalf("driver did: %s", h)
	}
	var left int
	w.must(w.st.DB.QueryRow(`SELECT count(*) FROM settings WHERE key LIKE '%' || ?`, app.ID).Scan(&left))
	if left != 0 {
		t.Fatalf("%d notes about the deleted app", left)
	}
}

func TestLogHidesASecretUntilNothingUsesIt(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(nil, []core.EnvVar{{Key: "TOKEN", Value: "first-hunter2", Secret: true}}, nil)
	w.live(app.ID)
	w.ok("owner", "PUT", "/apps/"+app.ID+"/env", `{"items":[{"key":"TOKEN","value":"second-hunter2","secret":true}]}`)
	w.drv.with(func() { w.drv.logs = "first-hunter2 second-hunter2\n" })
	ctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	line := func(want string) {
		t.Helper()
		if got := <-w.sse(ctx, "viewer", "/apps/"+app.ID+"/logs"); got != `log {"line":"`+want+`"}` {
			t.Fatalf("got %s, want %s", got, want)
		}
	}
	line(maskText + " " + maskText)
	var raw string
	w.must(w.st.DB.QueryRow(`SELECT value FROM settings WHERE key=?`, keyLiveSecrets+app.ID).Scan(&raw))
	if raw == "" || strings.Contains(raw, "hunter2") {
		t.Fatalf("stored as %q", raw)
	}
	w.live(app.ID)
	if used, err := w.liveSecrets(bg, app.ID); err != nil || len(used) != 1 || used[0].Value != "second-hunter2" {
		t.Fatalf("remembered %v, %v", used, err)
	}
}

func TestOpenLogNoticesThatTheAppRunsAgain(t *testing.T) {
	w := newWeb(t)
	w.tm.logLook = 10 * time.Millisecond
	app := w.addApp(nil, nil, nil)
	d := w.live(app.ID)
	running := func(yes bool) { w.drv.with(func() { w.drv.inst[d.InstanceID].Running = yes }) }
	running(false)
	ctx, cancel := context.WithTimeout(bg, 3*time.Second)
	defer cancel()
	msgs := w.sse(ctx, "viewer", "/apps/"+app.ID+"/logs")
	select {
	case m := <-msgs:
		t.Fatalf("the log ended while the app was down: %q", m)
	case <-time.After(60 * time.Millisecond):
	}
	running(true) // the engine started it, and nobody tells us
	if _, open := <-msgs; open || ctx.Err() != nil {
		t.Fatal("the log stays silent")
	}
}

func TestTwoPeopleSaveAtTheSameTime(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(nil, nil, nil)
	body, send := io.Pipe()
	req, _ := http.NewRequest("PATCH", w.srv.URL+"/api/v1/apps/"+app.ID, body)
	req.Header.Set("X-User", "owner")
	done := make(chan error, 1)
	go func() {
		res, err := http.DefaultClient.Do(req)
		if err == nil {
			res.Body.Close()
		}
		done <- err
	}()
	_, err := io.WriteString(send, `{"port":`)
	w.must(err)
	time.Sleep(50 * time.Millisecond) // the first request is on its way ...
	w.ok("owner", "PATCH", "/apps/"+app.ID, `{"name":"New name"}`)
	_, err = io.WriteString(send, `81}`) // ... and ends after the second one
	w.must(err)
	w.must(send.Close())
	w.must(<-done)
	if a, _ := w.st.App(bg, app.ID); a.Name != "New name" || a.Port != 81 {
		t.Fatalf("one change is lost: %q, port %d", a.Name, a.Port)
	}
}

func TestForgottenListDeletesNothing(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(nil, []core.EnvVar{{Key: "A", Value: "1"}}, stored)
	for _, part := range []string{"env", "volumes"} {
		for _, body := range []string{`{}`, `{"items":null}`} {
			if status, code, _ := w.call("owner", "PUT", "/apps/"+app.ID+"/"+part, body); status != 400 || code != "missing_items" {
				t.Errorf("%s %s: %d %s", part, body, status, code)
			}
		}
	}
	env, _ := w.st.Env(bg, app.ID)
	vols, _ := w.st.Volumes(bg, app.ID)
	if len(env) != 1 || len(vols) != 1 {
		t.Fatalf("left: %v %v", env, vols)
	}
	w.ok("owner", "PUT", "/apps/"+app.ID+"/env", `{"items":[]}`)
	if env, _ = w.st.Env(bg, app.ID); len(env) != 0 {
		t.Fatalf("an empty list left %v", env)
	}
}

func TestNewestIsTheHighestNumber(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(nil, nil, nil)
	first := w.live(app.ID)
	second := w.live(app.ID)
	// The clock was wrong during the first deployment.
	_, err := w.st.DB.Exec(`UPDATE deployments SET created_at=created_at+86400000 WHERE id=?`, first.ID)
	w.must(err)
	latest, err := w.latest(bg, app.ID)
	w.must(err)
	list := w.ok("viewer", "GET", "/apps/"+app.ID+"/deployments", "")["items"].([]any)
	if latest.ID != second.ID || len(list) != 2 || list[0].(map[string]any)["id"] != second.ID {
		t.Fatalf("latest is #%d, list %v", latest.Number, list)
	}
}

func TestOnlyWholeCommitNumbers(t *testing.T) {
	w := newWeb(t)
	app := w.addGitApp("one")
	path := "/apps/" + app.ID + "/deploy"
	for sha, want := range map[string]int{strings.Repeat("a1", 20): 200, strings.Repeat("a1", 32): 200, "a1b2c3d": 400, strings.Repeat("a", 41): 400} {
		if status, code, _ := w.call("owner", "POST", path, `{"commitSha":"`+sha+`"}`); status != want {
			t.Errorf("%s: %d %s", sha, status, code)
		}
	}
}

func TestLostRightsAndReadOnlyTokens(t *testing.T) {
	w := newWeb(t)
	out := w.ok("dev", "POST", "/apps", `{"name":"DB","source":"template","templateId":"postgres"}`)
	id := item(out, "item", "id").(string)
	env, _ := w.st.Env(bg, id)
	secret := env[0].Value
	sees := func() bool {
		_, _, out := w.call("dev", "GET", "/apps/"+id, "")
		raw := ""
		for _, c := range out["connection"].([]any) {
			raw += c.(map[string]any)["value"].(string)
		}
		return strings.Contains(raw, secret)
	}
	if !sees() {
		t.Fatal("the person who made the app must see its password")
	}
	dev := *w.people["dev"]
	reader := dev
	reader.ReadOnly = true
	w.people["dev"] = &reader
	if sees() {
		t.Error("a read-only token sees the password")
	}
	// The role lost the right to create apps: what is left is "use".
	dev.Caps = nil
	w.people["dev"] = &dev
	if status, _, _ := w.call("dev", "PUT", "/apps/"+id+"/env", `{"items":[]}`); status != 403 || sees() {
		t.Errorf("after the right is gone: %d", status)
	}
	// Without any grant the app is not even visible any more, also not in the live messages.
	dev.Grants = nil
	if status, _, _ := w.call("dev", "GET", "/apps/"+id, ""); status != 404 {
		t.Errorf("without a grant: %d", status)
	}
	ctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	msgs := w.sse(ctx, "dev", "/events")
	w.live(id)
	select {
	case m := <-msgs:
		t.Errorf("still told about the app: %s", m)
	case <-time.After(50 * time.Millisecond):
	}
}
