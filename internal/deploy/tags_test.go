package deploy

import (
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestAppsOfTags(t *testing.T) {
	b := newBench(t)
	app := b.addGitApp("one")
	app.TagPattern = "v*"
	b.must(b.st.UpdateApp(bg, app))
	d := b.live(app.ID)
	if d.Branch != "refs/tags/v1.10.0" || d.CommitSHA != "77777777aa" {
		t.Errorf("by hand: %+v", d)
	}
	n, err := b.Deploy(bg, core.DeployRequest{AppID: app.ID, Trigger: core.TriggerPush, CommitSHA: "88888888aa", Tag: "v1.11.0"})
	b.must(err)
	if d := b.wait(n.ID); d.Branch != "refs/tags/v1.11.0" || d.Status != core.DeployLive {
		t.Errorf("by itself: %+v", d)
	}
	back, err := b.Rollback(bg, app.ID, d.ID, "")
	b.must(err)
	if now := b.wait(back.ID); now.Branch != d.Branch {
		t.Errorf("back: %+v", now)
	}
	again, err := b.Deploy(bg, core.DeployRequest{AppID: app.ID, Trigger: core.TriggerArrive, CommitSHA: "88888888aa"})
	b.must(err)
	if now := b.wait(again.ID); now.Branch != "refs/tags/v1.11.0" {
		t.Errorf("on a new machine: %+v", now)
	}
	for pattern, ok := range map[string]bool{"": true, "*": true, "v*": true, " v*-rc* ": true, "release/2.*": true, "v**": false, "a b*": false, "v*..": false, "-v*": false} {
		a := app
		a.TagPattern = pattern
		if err := checkApp(&a); (err == nil) != ok {
			t.Errorf("%q: %v", pattern, err)
		}
	}
}
