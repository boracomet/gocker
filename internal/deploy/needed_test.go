package deploy

import (
	"context"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// arrives sends a commit the way a webhook does and returns how the deployment ended.
func (b *bench) arrives(app core.App, sha string) core.Deployment {
	b.t.Helper()
	d, err := b.Deploy(context.Background(), core.DeployRequest{AppID: app.ID, Trigger: core.TriggerPush, CommitSHA: sha})
	b.must(err)
	return b.wait(d.ID)
}

func TestPushBuildsOnlyWhatChanged(t *testing.T) {
	b := newBench(t)
	b.git.put("apps/web/index.html", "one", core.Commit{})
	b.git.put("apps/docs/index.html", "one", core.Commit{})
	app := b.addGitApp("shop")
	app.RootDir = "apps/web"
	b.must(b.st.UpdateApp(context.Background(), app))
	live := b.live(app.ID)
	builds := func() int { return strings.Count(b.drv.history(), "build") }

	b.git.put("apps/docs/index.html", "two", core.Commit{})
	if d := b.arrives(app, "c2"); d.Status != core.DeploySkipped || d.CommitSHA != "c2" || !d.Error.IsZero() || builds() != 1 {
		t.Fatalf("a change of another app: %s, %s, %d builds", d.Status, d.Error.EN, builds())
	}
	if a, _ := b.st.App(context.Background(), app.ID); a.CurrentID != live.ID || b.router.target(app.ID) == "" {
		t.Fatal("what was live does not answer any more")
	}
	if kinds := b.notes.kinds(); len(kinds) != 1 {
		t.Errorf("nobody needs a message about nothing: %v", kinds)
	}
	if d := b.wait(b.deploy(app.ID).ID); d.Status != core.DeployLive || builds() != 2 {
		t.Fatalf("a person asked: %s, %d builds", d.Status, builds())
	}
	b.git.put("apps/web/index.html", "two", core.Commit{})
	if d := b.arrives(app, "c3"); d.Status != core.DeployLive || builds() != 3 {
		t.Fatalf("a change of this app: %s, %d builds", d.Status, builds())
	}

	// Another way to build is a change too, although the code is the same.
	app.BuildCmd = "make"
	b.must(b.st.UpdateApp(context.Background(), app))
	if d := b.arrives(app, "c4"); d.Status != core.DeployLive {
		t.Fatalf("new settings: %s", d.Status)
	}
}

// A version that failed leaves the older code live. What comes next must not be compared with it.
func TestPushAfterAFailureBuilds(t *testing.T) {
	b := newBench(t)
	b.git.put("apps/web/index.html", "one", core.Commit{})
	app := b.addGitApp("shop")
	app.RootDir = "apps/web"
	b.must(b.st.UpdateApp(context.Background(), app))
	b.live(app.ID)
	b.git.put("apps/web/index.html", "two", core.Commit{})
	b.drv.with(func() { b.drv.behave = func(core.InstanceSpec, *core.Instance) error { return errDown } })
	if d := b.arrives(app, "c2"); d.Status != core.DeployFailed {
		t.Fatalf("it should have failed: %s", d.Status)
	}
	b.drv.with(func() {
		b.drv.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = b.good; return nil }
	})
	b.git.put("README.md", "words", core.Commit{})
	if d := b.arrives(app, "c3"); d.Status != core.DeployLive {
		t.Fatalf("the new code never went live: %s", d.Status)
	}
}

func TestWatchedFolders(t *testing.T) {
	b := newBench(t)
	b.git.put("package.json", `{"workspaces":["apps/*","packages/*"]}`, core.Commit{})
	b.git.put("package-lock.json", `{}`, core.Commit{})
	b.git.put("apps/web/package.json", `{"scripts":{"start":"node ."}}`, core.Commit{})
	b.git.put("packages/shared/index.js", "one", core.Commit{})
	b.git.put("packages/other/index.js", "one", core.Commit{})
	app := b.addGitApp("shop")
	app.RootDir = "apps/web"
	b.must(b.st.UpdateApp(context.Background(), app))
	b.live(app.ID)

	// The build gets the whole workspace, so as long as nobody says more, everything may matter.
	b.git.put("packages/other/index.js", "two", core.Commit{})
	if d := b.arrives(app, "c2"); d.Status != core.DeployLive {
		t.Fatalf("a part it may use: %s", d.Status)
	}

	app.Watch = watchList([]string{" packages/shared/ ", "packages/gone", "", "packages/shared"})
	b.must(checkApp(&app))
	if app.Watch != "packages/gone,packages/shared" {
		t.Fatalf("not tidy: %q", app.Watch)
	}
	b.must(b.st.UpdateApp(context.Background(), app))
	b.live(app.ID)
	for i, c := range []struct {
		file, text, want string
	}{
		{"packages/other/index.js", "three", core.DeploySkipped},
		{"packages/shared/index.js", "two", core.DeployLive},
		{"package-lock.json", `{"a":1}`, core.DeployLive},
		{"apps/web/new.js", "x", core.DeployLive},
		{"apps/other/new.js", "x", core.DeploySkipped},
	} {
		b.git.put(c.file, c.text, core.Commit{})
		if d := b.arrives(app, "d"+string(rune('0'+i))); d.Status != c.want {
			t.Errorf("%s changed: %s, want %s", c.file, d.Status, c.want)
		}
	}
	app.Watch = "../other"
	if checkApp(&app) == nil {
		t.Error("a folder outside of the repository was taken")
	}
}

func TestAWholeRepositoryAlwaysBuilds(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("shop")
	b.live(app.ID)
	if d := b.arrives(app, "c2"); d.Status != core.DeployLive { // an empty commit is how some people ask for a new version
		t.Fatal(d.Status)
	}
}

func TestCommitThatAsksForNoVersion(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("shop")
	ctx := context.Background()
	if d := b.arrives(app, "c1"); d.Status != core.DeployLive {
		t.Fatal(d.Status)
	}
	b.git.put("x", "1", core.Commit{Message: "Words [Skip CI]", Parent: "c1"})
	if d := b.arrives(app, "c2"); d.Status != core.DeploySkipped {
		t.Errorf("not left alone: %s", d.Status)
	}
	b.git.put("x", "2", core.Commit{Message: "[skip ci] more", Parent: "c2"})
	if d := b.arrives(app, "c3"); d.Status != core.DeploySkipped {
		t.Errorf("the second one in a row: %s", d.Status)
	}
	// The commit before it never reached us, so its changes would be lost.
	b.git.put("x", "3", core.Commit{Message: "release [skip ci]", Parent: "unseen"})
	if d := b.arrives(app, "c5"); d.Status != core.DeployLive {
		t.Errorf("changes were left out: %s", d.Status)
	}
	b.git.put("x", "4", core.Commit{Message: "release [skip ci]", Parent: "c5"})
	d, err := b.Deploy(ctx, core.DeployRequest{AppID: app.ID, Trigger: core.TriggerManual, UserID: "user_1"})
	b.must(err)
	if d := b.wait(d.ID); d.Status != core.DeployLive {
		t.Errorf("a person asked: %s", d.Status)
	}
}

// In a busy repository a quiet app would soon have a list of nothing but these, and nowhere to go back to.
func TestVersionsThatWereNotNeededDoNotPileUp(t *testing.T) {
	b := newBench(t)
	ctx := context.Background()
	b.git.put("apps/web/index.html", "one", core.Commit{})
	app := b.addGitApp("shop")
	app.RootDir = "apps/web"
	b.must(b.st.UpdateApp(ctx, app))
	live := b.live(app.ID)
	var last core.Deployment
	for _, sha := range []string{"c2", "c3", "c4"} {
		b.git.put("README.md", sha, core.Commit{})
		last = b.arrives(app, sha)
	}
	b.until("the others to go", func() bool {
		all, err := b.newest(ctx, app.ID, 10)
		b.must(err)
		return len(all) == 2 && all[0].ID == last.ID && all[1].ID == live.ID
	})
}
