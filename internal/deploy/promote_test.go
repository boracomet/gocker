package deploy

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// twins are two apps of the same code: one to try things in and one for visitors.
func (b *bench) twins(live string) (test, shop core.App) {
	b.addRepo("repo_x")
	add := func(server string) core.App {
		return b.addApp(func(a *core.App) {
			a.Source, a.Image, a.RepoID, a.Branch, a.BuildMethod, a.ServerID = core.SourceGit, "", "repo_x", "main", core.BuildAuto, server
		}, nil, nil)
	}
	return add(""), add(live)
}

func (b *bench) promote(app core.App, d core.Deployment) core.Deployment {
	b.t.Helper()
	n, err := b.Promote(bg, app.ID, d.ID, core.DeployRequest{UserID: "user_1"})
	b.must(err)
	return b.wait(n.ID)
}

func builds(f *farDriver) int { return strings.Count(f.history(), "build") }

func TestATestedVersionGoesLive(t *testing.T) {
	b, here, there, _ := twoMachines(t)
	marks := &fakeMarks{}
	b.o.Marks = marks
	test, shop := b.twins("srv_far")
	b.must(b.st.SetEnv(bg, shop.ID, []core.EnvVar{{Key: "MODE", Value: "live"}}))
	b.must(b.st.SetEnv(bg, test.ID, []core.EnvVar{{Key: "MODE", Value: "test"}}))
	tried := b.live(test.ID)
	marks.said()

	d := b.promote(shop, tried)
	if d.Status != core.DeployLive || d.Artifact != tried.Artifact || d.CommitSHA != tried.CommitSHA || d.Trigger != core.TriggerPromote || d.MadeFor != test.ID {
		t.Fatalf("%+v", d)
	}
	if builds(here) != 1 || builds(there) != 0 || strings.Count(there.history(), "load") != 1 {
		t.Errorf("built or copied again: %s / %s", here.history(), there.history())
	}
	there.with(func() {
		s := there.specs[d.InstanceID]
		if s.MadeFor != test.ID || s.App.ID != shop.ID || value(s.Env, "MODE") != "live" {
			t.Errorf("%+v", s)
		}
	})
	if states, last := marks.said(); states != "pending good " || last.Name != "gocker/"+shop.Slug {
		t.Errorf("%s %+v", states, last)
	}

	// It stays the version of the first app when it is started again, gone back to, or handed on.
	b.must(b.Restart(bg, shop.ID))
	b.live(shop.ID) // its own build
	if cur, _ := b.st.Deployment(bg, b.live(shop.ID).ID); cur.MadeFor != "" {
		t.Errorf("%+v", cur)
	}
	back, err := b.Rollback(bg, shop.ID, d.ID, "user_1")
	b.must(err)
	if back := b.wait(back.ID); back.Status != core.DeployLive || back.MadeFor != test.ID {
		t.Errorf("%+v", back)
	}
	third := b.addApp(func(a *core.App) {
		a.Source, a.Image, a.RepoID, a.Branch, a.BuildMethod = core.SourceGit, "", "repo_x", "main", core.BuildAuto
	}, nil, nil)
	if n := b.promote(third, b.wait(back.ID)); n.Status != core.DeployLive || n.MadeFor != test.ID {
		t.Errorf("%+v", n)
	}

	// The other app may go: what visitors get stays.
	b.must(b.Delete(bg, test, true))
	if gone := func() (gone bool) { here.with(func() { gone = !here.artifacts[tried.Artifact] }); return }(); gone {
		t.Error("the version went with the app it was tried in")
	}
}

func TestATestedVersionThatCannotGoLive(t *testing.T) {
	b, here, there, _ := twoMachines(t)
	test, shop := b.twins("srv_far")
	tried := b.live(test.ID)
	refused := func(d core.Deployment, want error) {
		t.Helper()
		if _, err := b.Promote(bg, shop.ID, d.ID, core.DeployRequest{}); !errors.Is(err, want) {
			t.Errorf("%v, want %v", err, want)
		}
	}
	there.machine.Platform = "linux/arm64"
	if d := b.promote(shop, tried); d.Status != core.DeployFailed || d.Error.EN != errOtherProcessor.Message.EN {
		t.Errorf("%+v", d)
	}
	there.machine.Platform = here.machine.Platform

	other := b.addGitApp("other")
	refused(b.live(other.ID), errNotPromotable)
	here.build = func(context.Context, core.BuildRequest, io.Writer) (string, error) { return "", errors.New("no") }
	refused(b.wait(b.deploy(test.ID).ID), errNotPromotable)
	moved := test
	moved.RootDir = "apps/web"
	b.must(b.st.UpdateApp(bg, moved))
	refused(tried, errNotPromotable)
	b.must(b.st.UpdateApp(bg, test))

	here.with(func() { delete(here.artifacts, tried.Artifact) })
	if d := b.promote(shop, tried); d.Status != core.DeployFailed || d.Error.EN != errTestedGone.Message.EN || builds(there) != 0 {
		t.Errorf("%+v; %s", d, there.history())
	}
}

// A version that waits for an approval stays the one that was tried, also when the app moves meanwhile.
func TestATestedVersionWaits(t *testing.T) {
	b, here, there, _ := twoMachines(t)
	test, shop := b.twins("")
	tried := b.live(test.ID)
	b.live(shop.ID)
	b.must(b.st.SetRelease(bg, shop.ID, core.Release{Approval: core.ApproveOne}))
	n, err := b.Promote(bg, shop.ID, tried.ID, core.DeployRequest{UserID: "user_1"})
	b.must(err)
	b.until("the waiting version", func() bool { d, _ := b.st.Deployment(bg, n.ID); return d.Status == core.DeployWaiting && b.told(d) })
	if d := b.move(shop.ID, "srv_far"); d.Status != core.DeployLive {
		t.Fatalf("%+v", d)
	}
	made := builds(here) + builds(there)
	_, err = b.Approve(bg, n.ID, "user_2", false)
	b.must(err)
	d := b.wait(n.ID)
	// Clearing up after the move may already have forgotten it. Then it is refused, and never replaced by a new build.
	if made != builds(here)+builds(there) || d.Status == core.DeployLive && d.Artifact != tried.Artifact {
		t.Errorf("%+v; %s", d, there.history())
	}
}

func TestPromoteOverHTTP(t *testing.T) {
	w := newWeb(t)
	far := newFar(w.good, "here")
	w.drv = far.fakeDriver
	w.o.Drivers.Set(core.DriverDocker, far)
	test, shop := w.twins("")
	w.must(w.st.SetEnv(bg, test.ID, []core.EnvVar{{Key: "VITE_API", Value: "https://test"}, {Key: "PASSWORD", Value: "a", Secret: true}, {Key: "SAME", Value: "1"}, {Key: "ONLY_HERE", Value: "1"}}))
	w.must(w.st.SetEnv(bg, shop.ID, []core.EnvVar{{Key: "VITE_API", Value: "https://live"}, {Key: "PASSWORD", Value: "b", Secret: true}, {Key: "SAME", Value: "1"}}))
	tried := w.live(test.ID)

	items := w.ok("owner", "GET", "/apps/"+test.ID+"/targets", "")["items"].([]any)
	if len(items) != 1 {
		t.Fatal(items)
	}
	first := items[0].(map[string]any)
	if got := first["differs"].([]any); first["id"] != shop.ID || !slices.Equal(got, []any{"ONLY_HERE", "VITE_API"}) {
		t.Error(first)
	}
	body := `{"deploymentId":"` + tried.ID + `"}`
	if status, _, _ := w.call("dev", "POST", "/apps/"+shop.ID+"/promote", body); status != 403 {
		t.Error(status)
	}
	w.people["shopkeeper"] = &core.Principal{UserID: "user_s", Grants: grants(core.GrantApp, shop.ID, core.LevelManage)}
	if status, _, _ := w.call("shopkeeper", "POST", "/apps/"+shop.ID+"/promote", body); status != 404 {
		t.Error("a version of an app that is not theirs", status)
	}
	// Inside the version may be what the first app got while it was built, and here it could be read.
	w.people["both"] = &core.Principal{UserID: "user_b", Grants: append(grants(core.GrantApp, shop.ID, core.LevelManage), grants(core.GrantApp, test.ID, core.LevelUse)...)}
	for _, x := range [][3]string{{"POST", shop.ID + "/promote", body}, {"GET", test.ID + "/targets", ""}} {
		if status, _, _ := w.call("both", x[0], "/apps/"+x[1], x[2]); status != 403 {
			t.Errorf("%s: %d", x[1], status)
		}
	}
	d := w.ok("owner", "POST", "/apps/"+shop.ID+"/promote", body)["deployment"].(map[string]any)
	if got := w.wait(d["id"].(string)); got.Status != core.DeployLive || got.Artifact != tried.Artifact {
		t.Errorf("%+v", got)
	}
}
