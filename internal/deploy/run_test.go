package deploy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// run starts a command and returns its messages as "event data"; leave hangs up.
func (w *web) run(who, appID, cmd string) (msgs <-chan string, leave func()) {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(bg, 20*time.Second)
	w.t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "POST", w.srv.URL+"/api/v1/apps/"+appID+"/run", strings.NewReader(`{"command":"`+cmd+`"}`))
	req.Header.Set("X-User", who)
	res, err := http.DefaultClient.Do(req)
	w.must(err)
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
		w.t.Fatalf("run: %d", res.StatusCode)
	}
	out := make(chan string, 100)
	go func() {
		defer res.Body.Close()
		defer close(out)
		in, event := bufio.NewScanner(res.Body), ""
		for in.Scan() {
			if e, ok := strings.CutPrefix(in.Text(), "event: "); ok {
				event = e
			} else if d, ok := strings.CutPrefix(in.Text(), "data: "); ok {
				out <- event + " " + d
			}
		}
	}()
	return out, cancel
}

func all(msgs <-chan string) string {
	var b strings.Builder
	for m := range msgs {
		b.WriteString(m + "\n")
	}
	return b.String()
}

func TestRunOnce(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(nil, []core.EnvVar{{Key: "TOKEN", Value: "hunter2hunter2", Secret: true}}, []core.Volume{{Name: "data", Path: "/data"}})
	d := w.live(app.ID)
	var got core.InstanceSpec
	w.drv.with(func() {
		w.drv.calls = nil
		w.drv.first = func(_ context.Context, s core.InstanceSpec, _ string, out io.Writer) (int, error) {
			got = s
			fmt.Fprint(out, "one\ntoken=hunter2hunter2\nno end")
			return 3, nil
		}
	})
	msgs, _ := w.run("owner", app.ID, "npm run migrate")
	want := `log {"line":"one"}` + "\n" + `log {"line":"token=` + maskText + `"}` + "\n" + `log {"line":"no end"}` + "\n" + `exit {"code":3,"problem":{"en":"","tr":""}}` + "\n"
	if s := all(msgs); s != want {
		t.Errorf("got\n%s\nwant\n%s", s, want)
	}
	if got.Artifact != d.Artifact || got.DeploymentID != d.ID || len(got.Env) != 2 || value(got.Env, "GOCKER_VERSION") != "1" || len(got.Volumes) != 1 {
		t.Errorf("the command got %+v", got)
	}
	if h := w.drv.history(); h != "first npm run migrate" { // the live version is not touched
		t.Errorf("driver did: %s", h)
	}
	if w.Commands() != 0 {
		t.Error("it still counts")
	}
	var audit string
	w.must(w.st.DB.QueryRow(`SELECT detail FROM audit_log WHERE action='app.run'`).Scan(&audit))
	if strings.Contains(audit, "migrate") {
		t.Errorf("audit: %s", audit)
	}

	for text, err := range map[string]error{"has no shell inside": &core.Error{Code: "no_shell", Message: core.T("before", "önce")}, "before you run it again": errors.New("no such socket /run/x")} {
		w.drv.with(func() {
			w.drv.first = func(context.Context, core.InstanceSpec, string, io.Writer) (int, error) { return 0, err }
		})
		msgs, _ := w.run("owner", app.ID, "x")
		if s := all(msgs); !strings.Contains(s, text) || strings.Contains(s, "socket") {
			t.Errorf("%v: %s", err, s)
		}
	}
}

func TestRunOnceRefused(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(nil, nil, nil)
	path := "/apps/" + app.ID + "/run"
	w.refuse("owner", "POST", path, `{"command":"x"}`, "not_deployed")
	w.live(app.ID)
	w.people["manager"] = &core.Principal{UserID: "user_manager", Grants: grants(core.GrantApp, app.ID, core.LevelManage)}
	w.refuse("nobody", "POST", path, `{"command":"x"}`, "not_found")
	w.refuse("dev", "POST", path, `{"command":"x"}`, "forbidden")
	w.refuse("owner", "POST", path, `{"command":" "}`, "no_command")
	w.refuse("owner", "POST", path, `{"command":"a\nb"}`, "command_one_line")
	msgs, _ := w.run("manager", app.ID, "x")
	all(msgs)

	bare := w.addApp(func(a *core.App) { a.Driver = core.DriverProcess }, nil, nil)
	w.people["manager"].Grants = grants(core.GrantApp, "*", core.LevelManage)
	w.refuse("manager", "POST", "/apps/"+bare.ID+"/run", `{"command":"x"}`, "forbidden")
	parts := w.addApp(func(a *core.App) { a.Driver = core.DriverCompose }, nil, nil)
	w.refuse("owner", "POST", "/apps/"+parts.ID+"/run", `{"command":"x"}`, "no_single_container")

	release := w.Hold(app.ID)
	w.refuse("owner", "POST", path, `{"command":"x"}`, "app_held")
	release()
}

// Nothing goes on that nobody sees, and nothing writes to data that is being saved, restored or deleted.
func TestRunOnceEnds(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(nil, nil, nil)
	w.live(app.ID)
	begun, ended := make(chan struct{}), make(chan struct{})
	w.drv.with(func() {
		w.drv.first = func(ctx context.Context, _ core.InstanceSpec, _ string, _ io.Writer) (int, error) {
			begun <- struct{}{}
			err := hang(ctx)
			ended <- struct{}{}
			return 0, err
		}
	})
	_, leave := w.run("owner", app.ID, "sleep 1000")
	<-begun
	leave()
	<-ended

	msgs, _ := w.run("owner", app.ID, "sleep 1000")
	<-begun
	held := make(chan func())
	go func() { held <- w.Hold(app.ID) }()
	<-ended
	(<-held)()
	if s := all(msgs); !strings.Contains(s, "The command was stopped, because") {
		t.Error(s)
	}

	_, _ = w.run("owner", app.ID, "sleep 1000")
	<-begun
	now, err := w.st.App(bg, app.ID)
	w.must(err)
	over := make(chan struct{})
	go func() {
		defer close(over)
		w.must(w.Delete(bg, now, false))
	}()
	<-ended
	<-over
	if h := w.drv.history(); !strings.Contains(h, "remove") {
		t.Errorf("driver did: %s", h)
	}
}

// What a command still wrote after the copy would stay behind on the old machine.
func TestRunOnceEndsBeforeAMove(t *testing.T) {
	b, here, there, _ := twoMachines(t)
	app := b.addApp(nil, nil, []core.Volume{{Name: "data", Path: "/data"}})
	b.live(app.ID)
	ctx, stop := context.WithCancelCause(bg)
	l := b.lane(app.ID)
	o, err := b.enterRun(l, stop)
	b.must(err)
	key := app.ID + "/data"
	go func() {
		defer b.leaveRun(l, o)
		<-ctx.Done()
		here.vmu.Lock()
		defer here.vmu.Unlock()
		here.volumes[key] = map[string]string{"last": "words"}
	}()
	b.move(app.ID, "srv_far")
	there.vmu.Lock()
	defer there.vmu.Unlock()
	if there.volumes[key]["last"] != "words" || !errors.Is(context.Cause(ctx), errOnceEnded) {
		t.Errorf("%v, moved %v", context.Cause(ctx), there.volumes)
	}
}
