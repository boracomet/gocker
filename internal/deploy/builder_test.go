package deploy

import (
	"context"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func (b *bench) buildOn(on string) {
	b.t.Helper()
	b.must(b.st.SetSetting(context.Background(), core.SettingBuilds, buildsOn{On: on}))
}

func TestVersionsAreMadeOnTheChosenMachine(t *testing.T) {
	b, here, there, _ := twoMachines(t)
	app := b.addGitApp("one")
	b.buildOn("srv_far")
	d := b.live(app.ID)
	if far := there.history(); !strings.Contains(far, "build") || !strings.Contains(far, "drop "+d.Artifact) || strings.Contains(far, "start") {
		t.Errorf("on the machine that makes it: %s", far)
	}
	if near := here.history(); strings.Contains(near, "build") || !strings.Contains(near, "load "+d.Artifact) || !strings.Contains(near, "start") {
		t.Errorf("on the app's machine: %s", near)
	}
	if d.ServerID != "" {
		t.Errorf("the app went to %q", d.ServerID)
	}
	if b.move(app.ID, "srv_far"); strings.Count(there.history(), "build") != 1 {
		t.Errorf("a move made it again: %s", there.history())
	}
	b.buildOn(core.BuildsOnPanel)
	if d = b.live(app.ID); d.ServerID != "srv_far" || strings.Count(here.history(), "build") != 1 || !strings.Contains(there.history(), "load "+d.Artifact) {
		t.Errorf("%+v, here %s, there %s", d, here.history(), there.history())
	}
}

func TestVersionsAreMadeWhereTheAppRuns(t *testing.T) {
	for name, change := range map[string]func(b *bench, here, there *farDriver){
		"nothing chosen":       func(b *bench, _, _ *farDriver) { b.buildOn("") },
		"its own machine":      func(b *bench, _, _ *farDriver) { b.buildOn(core.BuildsOnPanel) },
		"a removed server":     func(b *bench, _, _ *farDriver) { b.buildOn("srv_gone") },
		"another processor":    func(b *bench, _, there *farDriver) { b.buildOn("srv_far"); there.machine.Platform = "linux/arm64" },
		"the same one, really": func(b *bench, here, there *farDriver) { b.buildOn("srv_far"); there.machine = here.machine },
	} {
		t.Run(name, func(t *testing.T) {
			b, here, there, _ := twoMachines(t)
			app := b.addGitApp("one")
			change(b, here, there)
			b.live(app.ID)
			if !strings.Contains(here.history(), "build") || there.history() != "" {
				t.Errorf("here %s, there %s", here.history(), there.history())
			}
		})
	}
}

// The live version goes on, and nobody finds the version of a silent machine made on a weak one instead.
func TestTheChosenMachineIsAway(t *testing.T) {
	b, here, there, _ := twoMachines(t)
	app := b.addGitApp("one")
	first := b.live(app.ID)
	b.buildOn("srv_far")
	there.with(func() { there.down = true })
	d := b.wait(b.deploy(app.ID).ID)
	if d.Status != core.DeployFailed || !strings.Contains(d.Error.EN, "does not answer") || !strings.Contains(d.Error.EN, "Far") {
		t.Fatalf("%+v", d)
	}
	if strings.Count(here.history(), "build") != 1 || b.router.target(app.ID) == "" {
		t.Errorf("here %s", here.history())
	}
	if a, err := b.st.App(context.Background(), app.ID); err != nil || a.CurrentID != first.ID {
		t.Errorf("%+v %v", a, err)
	}
}

func TestWhoChoosesTheMachine(t *testing.T) {
	w := newWeb(t)
	for _, who := range []string{"viewer", "dev", "creator", "nobody"} {
		if status, _, _ := w.call(who, "PUT", "/builds", `{"on":"panel"}`); status != 403 {
			t.Errorf("%s: %d", who, status)
		}
	}
	if status, code, _ := w.call("owner", "PUT", "/builds", `{"on":"srv_gone"}`); status != 400 || code != "no_server" {
		t.Errorf("%d %s", status, code)
	}
	w.ok("owner", "PUT", "/builds", `{"on":"panel"}`)
	if out := w.ok("owner", "GET", "/builds", ""); out["on"] != "panel" {
		t.Errorf("%v", out)
	}
}
