package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

func (b *bench) rule(appID string, r core.Release) {
	b.t.Helper()
	b.must(b.st.SetRelease(bg, appID, r))
}

// ask requests a version and returns it once nothing works on it any more.
func (b *bench) ask(r core.DeployRequest) core.Deployment {
	b.t.Helper()
	d, err := b.Deploy(bg, r)
	b.must(err)
	return b.wait(d.ID)
}

func (b *bench) push(appID string) core.Deployment {
	b.t.Helper()
	return b.ask(core.DeployRequest{AppID: appID, Trigger: core.TriggerPush})
}

// clock lets the service live at another time; work in the background may look at it at any moment.
func (b *bench) clock(at time.Time) (set func(time.Time)) {
	var now atomic.Int64
	set = func(t time.Time) { now.Store(t.UnixNano()) }
	set(at)
	b.now = func() time.Time { return time.Unix(0, now.Load()) }
	return set
}

func (b *bench) builds() (n int) {
	b.drv.with(func() {
		for _, c := range b.drv.calls {
			if c == "build" {
				n++
			}
		}
	})
	return n
}

func TestVersionWaitsForAnApproval(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	first := b.live(app.ID)
	b.rule(app.ID, core.Release{Approval: core.ApproveOne})

	second := b.push(app.ID)
	if second.Status != core.DeployWaiting || second.WaitsFor != core.WaitsForApproval || second.Artifact == "" || second.FinishedAt != 0 {
		t.Fatalf("%+v", second)
	}
	if k := b.notes.kinds(); k[len(k)-1] != core.EventDeployWaiting {
		t.Errorf("nobody was told: %v", k)
	}
	if st, _ := b.state(app.ID); st != stateRunning || b.Busy() || b.status(first.ID) != core.DeployLive {
		t.Fatalf("the app is %s while a version waits, the live one %s", st, b.status(first.ID))
	}
	b.prune(b.drv, app.ID, "")
	b.recover(bg) // as after a restart
	b.thaw(bg)
	if got := b.status(second.ID); got != core.DeployWaiting {
		t.Fatalf("it is %s although nobody agreed", got)
	}

	builds := b.builds()
	d, err := b.Approve(bg, second.ID, "user_1", false)
	b.must(err)
	got := b.wait(d.ID)
	if got.Status != core.DeployLive || got.ApprovedBy != "user_1" || got.WaitsFor != "" || got.Artifact != second.Artifact || b.builds() != builds {
		t.Fatalf("%+v after %s", got, b.drv.history())
	}
	log, err := os.ReadFile(b.logPath(second.ID))
	b.must(err)
	for _, want := range []string{"Building", "This version is ready", "The waiting is over"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("%q is not in the log:\n%s", want, log)
		}
	}
	if _, err := b.Approve(bg, second.ID, "user_1", false); !errors.Is(err, errNotWaiting) {
		t.Errorf("agreed twice: %v", err)
	}

	// Who may decide does not wait for others.
	if d := b.ask(core.DeployRequest{AppID: app.ID, UserID: "user_1", Agreed: true}); d.Status != core.DeployLive {
		t.Errorf("%s", d.Status)
	}
	// Going back is for emergencies.
	back, err := b.Rollback(bg, app.ID, first.ID, "user_2")
	b.must(err)
	if d := b.wait(back.ID); d.Status != core.DeployLive {
		t.Errorf("going back: %s", d.Status)
	}
}

// The code of a version that waits says how it is started. The settings of the live one stay until it goes live.
func TestWaitingVersionBringsItsSettings(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	first := b.live(app.ID)
	b.rule(app.ID, core.Release{Approval: core.ApproveOne})
	b.git.set(inCode)

	second := b.push(app.ID)
	if a, err := b.st.App(bg, app.ID); err != nil || second.Status != core.DeployWaiting || a.Port == 3000 || a.FromFile != "" {
		t.Fatalf("%s, and the app has %+v already (%v)", second.Status, a, err)
	}
	b.git.set("") // what somebody agreed to counts, not what is in the code by now
	d, err := b.Approve(bg, second.ID, "user_1", false)
	b.must(err)
	got := b.wait(d.ID)
	s := b.spec(got)
	if got.Status != core.DeployLive || s.App.Port != 3000 || value(s.Env, "MODE") != "fast" || len(s.Volumes) != 1 {
		t.Fatalf("%s with %+v %v %v", got.Status, s.App, s.Env, s.Volumes)
	}
	if a, err := b.st.App(bg, app.ID); err != nil || a.Port != 3000 || !a.FromFile.Has("volumes") {
		t.Errorf("the app has %+v (%v)", a, err)
	}
	// It stores data, so the one before has to end first.
	h := b.drv.history()
	if stop, start := strings.LastIndex(h, "stop "+first.InstanceID), strings.LastIndex(h, "start "); stop < 0 || stop > start {
		t.Errorf("two versions had the same data: %s", h)
	}
}

func TestNewerVersionTakesThePlaceInTheWaitingRoom(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	live := b.live(app.ID)
	b.rule(app.ID, core.Release{Approval: core.ApproveOne})
	one := b.push(app.ID)

	// A newer one that does not even build changes nothing.
	b.drv.with(func() {
		b.drv.build = func(context.Context, core.BuildRequest, io.Writer) (string, error) { return "", errors.New("boom") }
	})
	if d := b.push(app.ID); d.Status != core.DeployFailed || b.status(one.ID) != core.DeployWaiting {
		t.Fatalf("%s, and the one that waits is %s", d.Status, b.status(one.ID))
	}
	b.drv.with(func() { b.drv.build = nil })
	two := b.push(app.ID)
	if b.status(one.ID) != core.DeploySuperseded || two.Status != core.DeployWaiting {
		t.Fatalf("%s and %s", b.status(one.ID), two.Status)
	}
	if _, err := b.Approve(bg, one.ID, "user_1", false); !errors.Is(err, errNotWaiting) {
		t.Fatalf("an older one: %v", err)
	}
	b.must(b.Cancel(bg, two))
	if got := b.status(two.ID); got != core.DeployCanceled || b.status(live.ID) != core.DeployLive {
		t.Fatalf("%s", got)
	}
	if err := b.Cancel(bg, two); !errors.Is(err, errFinished) {
		t.Fatalf("canceled twice: %v", err)
	}
}

func TestTwoPeopleForAVersion(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	b.live(app.ID)
	b.rule(app.ID, core.Release{Approval: core.ApproveTwo})
	d := b.ask(core.DeployRequest{AppID: app.ID, UserID: "user_1", Agreed: true})
	if d.Status != core.DeployWaiting {
		t.Fatalf("%s", d.Status)
	}
	if _, err := b.Approve(bg, d.ID, "user_1", true); !errors.Is(err, errOwnVersion) {
		t.Fatalf("their own: %v", err)
	}
	_, err := b.Approve(bg, d.ID, "user_2", false)
	b.must(err)
	if got := b.wait(d.ID); got.Status != core.DeployLive || got.CreatedBy != "user_1" || got.ApprovedBy != "user_2" {
		t.Fatalf("%+v", got)
	}
}

func TestNothingGoesLiveInAFreeze(t *testing.T) {
	b := newBench(t)
	set := b.clock(time.Date(2026, 12, 24, 19, 0, 0, 0, time.Local))
	app := b.addGitApp("one")
	b.live(app.ID)
	b.rule(app.ID, core.Release{First: "2026-12-24", Last: "2026-12-26"})

	d := b.push(app.ID)
	if d.Status != core.DeployWaiting || d.WaitsFor != core.WaitsForFreeze {
		t.Fatalf("%+v", d)
	}
	if k := b.notes.kinds(); slices.Contains(k, core.EventDeployWaiting) {
		t.Errorf("nobody has to do anything, but %v", k)
	}
	set(time.Date(2026, 12, 26, 23, 59, 0, 0, time.Local))
	b.thaw(bg)
	if got := b.status(d.ID); got != core.DeployWaiting {
		t.Fatalf("a minute too early: %s", got)
	}
	set(time.Date(2026, 12, 27, 0, 0, 0, 0, time.Local))
	builds := b.builds()
	b.thaw(bg)
	b.until("the version to go live", func() bool { return b.status(d.ID) == core.DeployLive })
	if b.builds() != builds {
		t.Error("it was built again")
	}

	// A stopped app stays stopped; its version goes on waiting.
	b.wait(d.ID)
	set(time.Date(2026, 12, 25, 1, 0, 0, 0, time.Local))
	d = b.push(app.ID)
	b.must(b.Stop(bg, app.ID))
	set(time.Date(2027, 1, 1, 0, 0, 0, 0, time.Local))
	b.thaw(bg)
	if got := b.status(d.ID); got != core.DeployWaiting {
		t.Fatalf("the app is stopped, but its version is %s", got)
	}
}

func TestApprovalInAFreeze(t *testing.T) {
	b := newBench(t)
	b.clock(time.Date(2026, 12, 24, 19, 0, 0, 0, time.Local))
	app := b.addGitApp("one")
	b.live(app.ID)
	b.rule(app.ID, core.Release{Approval: core.ApproveTwo, First: "2026-12-24", Last: "2026-12-26"})
	d := b.ask(core.DeployRequest{AppID: app.ID, UserID: "user_1"})
	if d.WaitsFor != core.WaitsForApproval {
		t.Fatalf("%+v", d)
	}
	d, err := b.Approve(bg, d.ID, "user_2", false)
	b.must(err)
	if d.Status != core.DeployWaiting || d.WaitsFor != core.WaitsForFreeze || d.ApprovedBy != "user_2" {
		t.Fatalf("%+v", d)
	}
	_, err = b.Approve(bg, d.ID, "user_1", true) // the second pair of eyes was there already
	b.must(err)
	if got := b.wait(d.ID); got.Status != core.DeployLive || !got.InFreeze || got.ApprovedBy != "user_2" {
		t.Fatalf("%+v", got)
	}
}

// What was built on one machine cannot start on another one.
func TestWaitingVersionAfterAMove(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	b.live(app.ID)
	b.rule(app.ID, core.Release{Approval: core.ApproveOne})
	d := b.push(app.ID)
	_, err := b.st.DB.Exec(`UPDATE deployments SET artifact='' WHERE id=?`, d.ID) // as when the panel arrives on a new machine
	b.must(err)
	builds := b.builds()
	_, err = b.Approve(bg, d.ID, "user_1", false)
	b.must(err)
	if got := b.wait(d.ID); got.Status != core.DeployLive || got.CommitSHA != d.CommitSHA || b.builds() != builds+1 {
		t.Fatalf("%+v after %s", got, b.drv.history())
	}
}

func TestTrialAndApproval(t *testing.T) {
	w := newWeb(t)
	app := w.addGitApp("one")
	w.live(app.ID)
	w.rule(app.ID, core.Release{Approval: core.ApproveTwo})
	second, _ := w.try(app.ID) // testers may look at it before anybody agrees
	path := "/apps/" + app.ID + "/trial"
	w.people["lead"] = &core.Principal{UserID: "user_1", Grants: grants(core.GrantApp, "*", core.LevelManage)} // asked for it
	for _, c := range []struct{ who, method, path, body, code string }{
		{"dev", "PATCH", path, `{"percent":50}`, "needs_approval"},
		{"dev", "POST", path + "/open", "", "needs_approval"},
		{"lead", "PATCH", path, `{"percent":50}`, "own_version"},
		{"lead", "POST", path + "/open", "", "own_version"},
	} {
		if status, code, _ := w.call(c.who, c.method, c.path, c.body); status != 403 || code != c.code {
			t.Errorf("%s %s %s: %d %s", c.who, c.path, c.body, status, code)
		}
	}
	w.ok("dev", "PATCH", path, `{"from":["203.0.113.9"]}`)
	w.ok("owner", "PATCH", path, `{"percent":50}`)
	if third := w.push(app.ID); third.Status != core.DeployWaiting || w.status(second.ID) != core.DeployTrial {
		t.Errorf("half of the visitors would get a version nobody agreed to: %s", third.Status)
	}
	w.ok("dev", "PATCH", path, `{"percent":0}`) // less is always possible
	w.ok("owner", "POST", path+"/open", "")
	if got := w.status(second.ID); got != core.DeployLive {
		t.Errorf("%s", got)
	}
}

func TestReleaseSettings(t *testing.T) {
	w := newWeb(t)
	set := w.clock(time.Date(2026, 12, 24, 19, 0, 0, 0, time.Local)) // a Thursday
	app := w.addGitApp("one")
	w.live(app.ID)
	path := "/apps/" + app.ID + "/release"
	show := func(v map[string]any) string {
		x := v["item"].(map[string]any)
		delete(x, "clock")
		raw, _ := json.Marshal(x)
		return string(raw)
	}
	if s := show(w.ok("owner", "GET", path, "")); s != `{"approval":"","days":[],"first":"","from":"","last":"","to":"","until":0}` {
		t.Errorf("%s", s)
	}
	for _, who := range []string{"dev", "viewer"} {
		if status, _, _ := w.call(who, "PATCH", path, `{"approval":"one"}`); status != 403 {
			t.Errorf("%s changes the rules: %d", who, status)
		}
	}
	for body, want := range map[string]string{
		`{"approval":"three"}`: "bad_approval", `{"days":[7]}`: "bad_day", `{"days":[1],"from":"18:00"}`: "bad_time", `{"days":[1],"from":"9:00","to":"10:00"}`: "bad_time",
		`{"days":[1],"from":"18:00","to":"18:00"}`: "bad_time", `{"days":[0,1,2,3,4,5,6]}`: "always_frozen", `{"first":"2026-12-24"}`: "bad_date",
		`{"first":"2026-12-24","last":"2026-12-23"}`: "bad_date", `{"first":"2026-02-30","last":"2026-03-01"}`: "bad_date",
	} {
		if status, code, _ := w.call("owner", "PATCH", path, body); status != 400 || code != want {
			t.Errorf("%s: %d %s", body, status, code)
		}
	}
	w.ok("owner", "PATCH", path, `{"approval":"one","days":[5,4,4],"from":"18:00","to":"08:00"}`)
	until := time.Date(2026, 12, 25, 8, 0, 0, 0, time.Local)
	if x := w.ok("owner", "GET", path, "")["item"].(map[string]any); x["until"] != float64(until.UnixMilli()) || len(x["days"].([]any)) != 2 {
		t.Errorf("%v", x)
	}

	deploy := "/apps/" + app.ID + "/deploy"
	for _, c := range []struct{ who, body string }{{"dev", ""}, {"owner", ""}, {"dev", `{"inFreeze":true}`}} {
		if status, code, _ := w.call(c.who, "POST", deploy, c.body); status != 409 || code != "frozen" {
			t.Errorf("%s %s: %d %s", c.who, c.body, status, code)
		}
	}
	id := item(w.ok("owner", "POST", deploy, `{"inFreeze":true}`), "deployment", "id").(string)
	if d := w.wait(id); d.Status != core.DeployLive {
		t.Errorf("the owner in a hurry: %s", d.Status)
	}

	set(until)
	id = item(w.ok("dev", "POST", deploy, ""), "deployment", "id").(string)
	if d := w.wait(id); d.WaitsFor != core.WaitsForApproval {
		t.Fatalf("%+v", d)
	}
	see := func(who string) map[string]any {
		return item(w.ok(who, "GET", "/apps/"+app.ID, ""), "item", "waiting").(map[string]any)
	}
	if x := see("dev"); x["mayApprove"] != false || item(x, "deployment", "id") != id {
		t.Errorf("%v", x)
	}
	if x := see("owner"); x["mayApprove"] != true || x["own"] != false {
		t.Errorf("%v", x)
	}
	if status, _, _ := w.call("dev", "POST", "/deployments/"+id+"/approve", ""); status != 403 {
		t.Errorf("whoever only publishes agrees to it: %d", status)
	}
	if status, _, _ := w.call("nobody", "POST", "/deployments/"+id+"/approve", ""); status != 404 {
		t.Errorf("a stranger: %d", status)
	}
	w.ok("owner", "POST", "/deployments/"+id+"/approve", "")
	if d := w.wait(id); d.Status != core.DeployLive {
		t.Errorf("%s", d.Status)
	}
	if v := w.ok("owner", "GET", "/apps/"+app.ID, ""); item(v, "item", "waiting") != nil {
		t.Errorf("%v", item(v, "item", "waiting"))
	}
	w.ok("owner", "PATCH", path, `{"approval":"","days":[]}`)
	var n int
	w.must(w.st.DB.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM app_releases`).Scan(&n))
	if n != 0 {
		t.Error("a rule that says nothing is kept")
	}
}

// The rule of the second person must not end by the word of one person who manages the app.
func TestSecondPersonIsNotSwitchedOffAlone(t *testing.T) {
	w := newWeb(t)
	app := w.addGitApp("one")
	path := "/apps/" + app.ID + "/release"
	w.people["manager"] = &core.Principal{UserID: "user_manager", Grants: grants(core.GrantApp, app.ID, core.LevelManage)}
	w.ok("manager", "PATCH", path, `{"approval":"two"}`)
	for _, body := range []string{`{"approval":""}`, `{"approval":"one"}`} {
		if status, code, _ := w.call("manager", "PATCH", path, body); status != 403 || code != "needs_admin" {
			t.Errorf("%s: %d %s", body, status, code)
		}
	}
	w.ok("manager", "PATCH", path, `{"approval":"two","days":[0]}`) // the rest stays theirs

	open := w.o.Confirm
	w.o.Confirm = func(c *gin.Context) { httpx.Fail(c, errConfirm) }
	if status, code, _ := w.call("owner", "PATCH", path, `{"approval":""}`); status != 403 || code != "confirm_required" {
		t.Errorf("without the password: %d %s", status, code)
	}
	if x := w.ok("owner", "GET", path, "")["item"].(map[string]any); x["approval"] != core.ApproveTwo {
		t.Errorf("%v", x)
	}
	w.o.Confirm = open
	w.ok("owner", "PATCH", path, `{"approval":"one"}`)
	w.ok("manager", "PATCH", path, `{"approval":""}`) // this one they could always do without
}
