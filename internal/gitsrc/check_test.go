package gitsrc

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// forbidPath answers 403 to every request whose path contains part.
func forbidPath(part, body string) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.Contains(r.URL.Path, part) {
			return false
		}
		w.WriteHeader(403)
		_, _ = w.Write([]byte(body))
		return true
	}
}

// round lets the timer look once and waits for its checks.
func (b *bench) round() {
	var wg sync.WaitGroup
	b.s.checkDue(context.Background(), &wg, make(chan struct{}, checksAtOnce))
	wg.Wait()
}

func (b *bench) headCalls() (n int) {
	b.gh.set(func() {
		for _, c := range b.gh.calls {
			if strings.Contains(c, "/commits/heads/") {
				n++
			}
		}
	})
	return n
}

func TestTimerDeploysAMovedBranchOnce(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.app("app_auto", id, "main", true, core.StateRunning)
	b.app("app_default", id, "", true, core.StateRunning) // "" follows the default branch
	b.app("app_manual", id, "main", false, core.StateRunning)
	b.app("app_stopped", id, "main", true, core.StateStopped)
	b.app("app_dev", id, "dev", true, core.StateRunning)
	b.gh.set(func() { b.gh.heads["dev"] = shaA })

	b.round() // first look: only recorded
	if got := b.dep.list(); len(got) != 0 {
		t.Fatalf("the first look deployed %v", got)
	}
	before := b.headCalls()
	b.round() // not due yet
	if b.headCalls() != before {
		t.Error("checked again before the interval was over")
	}
	b.sleep(70 * time.Second)
	b.round() // unchanged: answered with 304
	b.gh.set(func() {
		if b.gh.n304 != 2 {
			t.Errorf("%d cheap answers, want 2", b.gh.n304)
		}
		b.gh.heads["main"] = shaB
	})
	b.sleep(70 * time.Second)
	b.round()
	got := b.dep.list()
	if len(got) != 2 || got[0].AppID != "app_auto" || got[1].AppID != "app_default" || got[0].CommitSHA != shaB || got[0].Trigger != core.TriggerPoll || got[0].UserID != "" {
		t.Fatalf("deployed %+v", got)
	}
	b.sleep(70 * time.Second)
	b.round()
	if len(b.dep.list()) != 2 {
		t.Error("the same commit was deployed twice")
	}
	var last int64
	if b.scan(&last, `SELECT last_checked_at FROM repos`); last != b.now().UnixMilli() {
		t.Error("the time of the check was not saved")
	}
}

func TestNothingToFollowMeansNoRequests(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.app("app_manual", id, "main", false, core.StateRunning)
	before := b.headCalls()
	b.round()
	b.exec(`UPDATE apps SET auto_deploy=1`)
	b.exec(`UPDATE repos SET poll_seconds=0`)
	b.round()
	if b.headCalls() != before {
		t.Error("a repository was checked for no reason")
	}
}

func TestAppThatHasTheCommitIsLeftAlone(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.app("app_new", id, "main", true, core.StateRunning)
	b.app("app_old", id, "main", true, core.StateRunning)
	if err := b.s.firstHead(context.Background(), id, "main", shaA); err != nil {
		t.Fatal(err)
	}
	for app, status := range map[string]string{"app_new": core.DeployBuilding, "app_old": core.DeployFailed} {
		if err := b.db.CreateDeployment(context.Background(), &core.Deployment{ID: "dep_" + app, AppID: app, Status: status, CommitSHA: shaB, CreatedAt: 1}); err != nil {
			t.Fatal(err)
		}
	}
	b.gh.set(func() { b.gh.heads["main"] = shaB })
	b.round()
	if got := b.dep.list(); len(got) != 1 || got[0].AppID != "app_old" {
		t.Errorf("deployed %+v", got)
	}
}

func TestFailingChecksBackOff(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.app("app_1", id, "main", true, core.StateRunning)
	b.gh.set(func() { b.gh.override = forbidPath("/", `{"message":"Resource not accessible"}`) })
	st := b.s.state(id)
	last := time.Duration(0)
	for range 9 {
		b.round()
		wait := st.nextAt.Sub(b.now())
		if wait < last-6*time.Second || wait > longestPause+6*time.Second {
			t.Fatalf("pause went from %v to %v", last, wait)
		}
		last = wait
		b.sleep(wait)
	}
	if last < longestPause {
		t.Errorf("the pause grew only to %v", last)
	}
	var problem string
	if b.scan(&problem, `SELECT last_error FROM repos`); unpackText(problem).EN != permissionText(needContents, testToken).EN {
		t.Errorf("last_error %q", problem)
	}
	// GitHub's own waiting time counts more than ours.
	b.gh.set(func() {
		b.gh.override = func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("Retry-After", "7200")
			w.WriteHeader(429)
			return true
		}
	})
	b.round()
	if wait := st.nextAt.Sub(b.now()); wait < 2*time.Hour {
		t.Errorf("asks GitHub again after %v", wait)
	}
	// A renewed token ends the pause.
	b.gh.set(func() { b.gh.override = nil })
	var acc string
	b.scan(&acc, `SELECT id FROM git_accounts`)
	b.call("POST", "/git/accounts", `{"provider":"github","token":"`+testToken+`","accountId":"`+acc+`"}`, nil)
	b.sleep(70 * time.Second)
	b.round()
	if b.scan(&problem, `SELECT last_error FROM repos`); problem != "" || st.failures != 0 {
		t.Errorf("still failing: %q, %d", problem, st.failures)
	}
}

func TestMissingBranchDoesNotStopTheOthers(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.app("app_1", id, "main", true, core.StateRunning)
	b.app("app_2", id, "gone", true, core.StateRunning)
	b.round()
	b.gh.set(func() { b.gh.heads["main"] = shaB })
	b.sleep(70 * time.Second)
	b.round()
	if got := b.dep.list(); len(got) != 1 || got[0].AppID != "app_1" {
		t.Errorf("deployed %+v", got)
	}
	var out struct{ Item repoView }
	if b.call("GET", "/repos/"+id, "", &out); !strings.Contains(out.Item.LastError, "gone") {
		t.Errorf("lastError %q", out.Item.LastError)
	}
}

func TestOneMoveOneDeployment(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	ctx := context.Background()
	if err := b.s.firstHead(ctx, id, "main", shaA); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	winners := 0
	for range 8 {
		wg.Go(func() {
			won, err := b.s.moveHead(ctx, id, "main", shaA, shaB)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Error(err)
			}
			if won {
				winners++
			}
		})
	}
	wg.Wait()
	if winners != 1 {
		t.Errorf("%d callers would deploy", winners)
	}
	if won, _ := b.s.moveHead(ctx, id, "main", shaA, shaC); won {
		t.Error("an answer from before the move won")
	}
	if won, _ := b.s.moveHead(ctx, id, "main", shaB, shaB); won {
		t.Error("no change counted as a move")
	}
}

func TestCheckNow(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.app("app_auto", id, "main", true, core.StateRunning)
	b.app("app_manual", id, "dev", false, core.StateRunning)
	b.gh.set(func() { b.gh.heads["dev"] = shaA })
	var res checkResult
	if c := b.call("POST", "/repos/"+id+"/check", "", &res); c != 200 || res.Moved == nil || len(res.Moved) != 0 {
		t.Fatalf("%d %+v", c, res)
	}
	b.gh.set(func() { b.gh.heads["main"], b.gh.heads["dev"] = shaB, shaC })
	b.call("POST", "/repos/"+id+"/check", "", &res)
	if len(res.Moved) != 2 || res.Deployed != 1 {
		t.Errorf("%+v", res)
	}
	if got := b.dep.list(); len(got) != 1 || got[0].UserID != "user_1" {
		t.Errorf("%+v", got)
	}
	// dev is reported but not marked as handled, so switching the app to automatic still brings the new version.
	if h, _ := b.s.heads(context.Background(), id); h["dev"] != shaA || h["main"] != shaB {
		t.Errorf("heads %v", h)
	}
	// A deployment that cannot start is not hidden.
	b.dep.fail = errors.New("disk on fire")
	b.gh.set(func() { b.gh.heads["main"] = shaC })
	b.call("POST", "/repos/"+id+"/check", "", &res)
	var out struct{ Item repoView }
	if b.call("GET", "/repos/"+id, "", &out); res.Deployed != 0 || out.Item.LastError != errNotDeployed.EN {
		t.Errorf("%+v, %q", res, out.Item.LastError)
	}
	b.s.SetDeployer(nil)
	b.wantFail("POST", "/repos/"+id+"/check", "", 503, "starting")
}

func TestRunEnds(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.app("app_1", id, "main", true, core.StateRunning)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { b.s.Run(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not end with its context")
	}
}

func apps(got []core.DeployRequest) string {
	var names []string
	for _, d := range got {
		names = append(names, d.AppID+"@"+d.CommitSHA[:1])
	}
	return strings.Join(names, " ")
}

// What an app was deployed from decides whether it needs the newest commit, here shaB.
func TestCompare(t *testing.T) {
	const live, replaced, failed, queued, building = core.DeployLive, core.DeployReplaced, core.DeployFailed, core.DeployQueued, core.DeployBuilding
	type dep struct{ branch, status, sha string }
	for name, c := range map[string]struct {
		deps  []dep // oldest first
		still appState
		moved appState
	}{
		"never deployed":                    {nil, appCurrent, appBehind},
		"runs an older one":                 {[]dep{{"main", live, shaA}}, appBehind, appBehind},
		"runs it":                           {[]dep{{"main", live, shaB}}, appCurrent, appCurrent},
		"is getting it":                     {[]dep{{"main", live, shaA}, {"main", building, shaB}}, appCurrent, appCurrent},
		"it did not work":                   {[]dep{{"main", live, shaA}, {"main", failed, shaB}}, appCurrent, appBehind},
		"rolled back":                       {[]dep{{"main", replaced, shaA}, {"main", replaced, shaB}, {"main", live, shaA}}, appCurrent, appBehind},
		"commit not known yet":              {[]dep{{"main", live, shaA}, {"main", queued, ""}}, appUndecided, appUndecided},
		"first download did not work":       {[]dep{{"main", failed, ""}}, appCurrent, appBehind},
		"later download did not work":       {[]dep{{"main", live, shaA}, {"main", failed, ""}}, appBehind, appBehind},
		"branch changed, not deployed yet":  {[]dep{{"old", live, shaA}}, appCurrent, appBehind},
		"branch changed back":               {[]dep{{"main", replaced, shaA}, {"old", live, shaC}}, appCurrent, appBehind},
		"deployed with the default setting": {[]dep{{"", live, shaA}}, appBehind, appBehind},
	} {
		b := newBench(t)
		b.app("app_1", b.connect(), "", true, core.StateRunning)
		a, _ := b.db.App(context.Background(), "app_1")
		for _, d := range c.deps {
			b.deployment("app_1", d.branch, d.status, d.sha)
		}
		for moved, want := range map[bool]appState{false: c.still, true: c.moved} {
			if got, err := b.s.compare(context.Background(), a, "main", shaB, moved); err != nil || got != want {
				t.Errorf("%s, moved=%v: %v, want %v (%v)", name, moved, got, want, err)
			}
		}
	}
}

func TestAppsOnOneBranchAreServedOneByOne(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	for _, a := range []string{"app_web", "app_api", "app_manual"} {
		b.app(a, id, "main", true, core.StateRunning)
		b.deployment(a, "main", core.DeployLive, shaA)
	}
	b.round()
	b.exec(`UPDATE apps SET desired='stopped' WHERE id='app_api'`)
	b.exec(`UPDATE apps SET auto_deploy=0 WHERE id='app_manual'`)
	b.gh.set(func() { b.gh.heads["main"] = shaB })
	b.rounds(3)
	if got := apps(b.dep.list()); got != "app_web@b" {
		t.Fatalf("deployed %s", got)
	}
	b.exec(`UPDATE apps SET desired='running', auto_deploy=1`)
	b.rounds(3)
	if got := apps(b.dep.list()); got != "app_web@b app_api@b app_manual@b" {
		t.Errorf("deployed %s", got)
	}
}

// A deployment that cannot be recorded is tried again, also when only webhooks tell about new versions.
func TestDeploymentThatDidNotStartIsTriedAgain(t *testing.T) {
	for _, poll := range []string{"60", "0"} {
		for _, history := range []bool{true, false} {
			b := newBench(t)
			id := b.connect()
			b.app("app_1", id, "main", true, core.StateRunning)
			if history {
				b.deployment("app_1", "main", core.DeployLive, shaA)
			}
			secret := b.turnOnHook(id)
			b.round()
			b.call("PATCH", "/repos/"+id, `{"pollSeconds":`+poll+`}`, nil)
			b.dep.fail = errors.New("database is locked")
			b.gh.set(func() { b.gh.heads["main"] = shaB })
			b.hook(id, "push", secret, push("refs/heads/main", shaA, shaB))
			b.work()
			b.sleep(2 * afterPushWait)
			b.round()
			var problem string
			if b.scan(&problem, `SELECT last_error FROM repos`); unpackText(problem).EN != errNotDeployed.EN {
				t.Errorf("poll %s: last_error %q", poll, problem)
			}
			b.dep.fail = nil
			b.sleep(2 * afterPushWait)
			b.round()
			b.rounds(3)
			if got := apps(b.dep.list()); got != "app_1@b" {
				t.Errorf("poll %s, history %v: deployed %q", poll, history, got)
			}
			if b.scan(&problem, `SELECT last_error FROM repos`); problem != "" {
				t.Errorf("poll %s: last_error stays %q", poll, problem)
			}
		}
	}
}

// While a deployment has not said which commit it takes, a second one could build the same commit again.
func TestUndecidedDeploymentIsWaitedFor(t *testing.T) {
	for _, took := range []string{shaA, shaB} {
		b := newBench(t)
		id := b.connect()
		b.app("app_1", id, "main", true, core.StateRunning)
		b.deployment("app_1", "main", core.DeployLive, shaA)
		b.round()
		dep := b.deployment("app_1", "main", core.DeployBuilding, "") // somebody pressed "Deploy"
		b.gh.set(func() { b.gh.heads["main"] = shaB })
		b.rounds(2)
		if got := b.dep.list(); len(got) != 0 {
			t.Fatalf("deployed %+v", got)
		}
		b.exec(`UPDATE deployments SET commit_sha=? WHERE id=?`, took, dep)
		b.sleep(2 * afterPushWait)
		b.round()
		b.rounds(2)
		want := ""
		if took == shaA {
			want = "app_1@b"
		}
		if got := apps(b.dep.list()); got != want {
			t.Errorf("it took %.1s: deployed %q, want %q", took, got, want)
		}
	}
}

func TestPushDuringTheFirstDownload(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.app("app_1", id, "main", true, core.StateRunning)
	dep := b.deployment("app_1", "main", core.DeployBuilding, "")
	secret := b.turnOnHook(id)
	b.exec(`UPDATE repos SET poll_seconds=0`)
	b.gh.set(func() {
		b.gh.tarball = archive(t, file{name: "r/a", body: "x"})
		b.gh.override = func(_ http.ResponseWriter, r *http.Request) bool {
			if strings.Contains(r.URL.Path, "/tarball/") {
				b.gh.heads["main"] = shaB
			}
			return false
		}
	})
	b.s.gh.files.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/archive" { // the code is on its way
			if h, _ := b.s.heads(context.Background(), id); h["main"] != shaA {
				t.Errorf("before the download %q is recorded", h["main"])
			}
			b.hook(id, "push", secret, push("refs/heads/main", shaA, shaB))
			b.work()
		}
		return http.DefaultTransport.RoundTrip(r)
	})
	c, err := b.s.Checkout(context.Background(), id, "main", "", t.TempDir(), nil)
	if err != nil || c.SHA != shaA {
		t.Fatalf("%+v, %v", c, err)
	}
	b.exec(`UPDATE deployments SET commit_sha=?, status='live' WHERE id=?`, c.SHA, dep)
	b.rounds(3)
	if got := apps(b.dep.list()); got != "app_1@b" {
		t.Errorf("deployed %q", got)
	}

	// The same when a check was faster than the checkout and recorded the new commit as the first one.
	b.exec(`DELETE FROM repo_heads`)
	b.exec(`UPDATE repos SET poll_seconds=60`)
	b.gh.set(func() { b.gh.override, b.gh.heads["main"] = nil, shaC })
	b.rounds(3)
	if got := apps(b.dep.list()); got != "app_1@b app_1@c" {
		t.Errorf("deployed %q", got)
	}
}

func TestNewIntervalCountsAtOnce(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.app("app_1", id, "main", true, core.StateRunning)
	b.call("PATCH", "/repos/"+id, `{"pollSeconds":900}`, nil)
	st := b.s.state(id)
	b.round()
	b.call("PATCH", "/repos/"+id, `{"pollSeconds":30}`, nil)
	b.s.schedule(st, 900*time.Second, nil) // a check that was running at that moment ends
	before := b.headCalls()
	b.sleep(29 * time.Second)
	if b.round(); b.headCalls() != before {
		t.Error("checked before the new interval was over")
	}
	b.sleep(time.Second)
	if b.round(); b.headCalls() != before+1 {
		t.Error("the old interval still counts")
	}
	if wait := st.nextAt.Sub(b.now()); wait > 40*time.Second {
		t.Errorf("the check after that comes in %v", wait)
	}
}

// Without the timer, a push to one branch must not make Gocker forget an app that waits on another one.
func TestPushDoesNotHideAWaitingApp(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.gh.set(func() { b.gh.heads["next"] = shaA })
	b.app("app_main", id, "main", true, core.StateRunning)
	b.app("app_next", id, "next", true, core.StateRunning)
	secret := b.turnOnHook(id)
	b.round()
	b.exec(`UPDATE repos SET poll_seconds=0`)
	b.gh.set(func() { b.gh.heads["main"], b.gh.heads["next"] = shaB, shaC })
	b.dep.fail = errors.New("database is locked")
	b.hook(id, "push", secret, push("refs/heads/main", shaA, shaB))
	b.work()
	b.dep.fail = nil
	b.hook(id, "push", secret, push("refs/heads/next", shaA, shaC))
	b.work()
	b.sleep(2 * afterPushWait)
	b.round()
	if got := apps(b.dep.list()); got != "app_next@c app_main@b" {
		t.Errorf("deployed %q", got)
	}
	calls := b.headCalls()
	if b.rounds(3); b.headCalls() != calls {
		t.Error("the timer is off and nobody waits, but the branches are still checked")
	}
}
