package deploy

import (
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func (b *bench) limits(id string, l core.ProjectLimits) {
	b.t.Helper()
	b.must(b.st.SetProjectLimits(bg, id, l))
}

func (b *bench) sized(name string, memory, cpu int) core.App {
	return b.addApp(func(a *core.App) { a.Name, a.Slug, a.MemoryMB, a.CPUMilli = name, strings.ToLower(name), memory, cpu }, nil, nil)
}

func (b *bench) resize(id string, body patchBody) error {
	_, _, err := b.saveApp(bg, boss, id, body)
	return err
}

func refusedAs(t *testing.T, what string, err error, code string, words ...string) {
	t.Helper()
	if !isCode(err, code) {
		t.Errorf("%s: %v, want %s", what, err, code)
		return
	}
	for _, w := range words {
		if !strings.Contains(messageOf(err).EN, w) {
			t.Errorf("%s: %q does not say %q", what, messageOf(err).EN, w)
		}
	}
}

func TestProjectLimits(t *testing.T) {
	b := newBench(t)
	id, env := b.group("Shop")
	one, two := b.sized("One", 256, 500), b.sized("Two", 512, 500)
	b.must(b.into(one.ID, env))
	b.limits(id, core.ProjectLimits{MemoryMB: 700, CPUMilli: 2000})
	refusedAs(t, "moving in", b.into(two.ID, env), "project_limit", "Shop", "700 MB", "444 MB", "512 MB")
	refusedAs(t, "no limit of its own", b.into(b.sized("Free", 0, 100).ID, env), "project_needs_limit", "444 MB")
	refusedAs(t, "no processor limit", b.into(b.sized("Fast", 64, 0).ID, env), "project_needs_limit", "1.5 CPU")
	refusedAs(t, "several containers", b.into(b.addApp(func(a *core.App) { a.Slug, a.Driver = "many", core.DriverCompose }, nil, nil).ID, env), "project_needs_container")
	b.must(b.resize(two.ID, patchBody{MemoryMB: new(444)}))
	b.must(b.into(two.ID, env))
	refusedAs(t, "growing", b.resize(one.ID, patchBody{MemoryMB: new(257)}), "project_limit", "256 MB are left")
	refusedAs(t, "one more copy", b.resize(one.ID, patchBody{Copies: new(2)}), "project_limit", "512 MB")
	refusedAs(t, "one more copy when it is busy", b.resize(one.ID, patchBody{CopiesMax: new(2)}), "project_limit", "512 MB")
	refusedAs(t, "taking the limit away", b.resize(one.ID, patchBody{MemoryMB: new(0)}), "project_needs_limit")
	b.must(b.resize(one.ID, patchBody{MemoryMB: new(128), Copies: new(2)}))

	// A lower limit stops nothing. What is there may shrink and be renamed, but not grow.
	b.limits(id, core.ProjectLimits{MemoryMB: 300})
	b.must(b.resize(two.ID, patchBody{Name: new("Second")}))
	b.must(b.resize(two.ID, patchBody{MemoryMB: new(400)}))
	b.live(two.ID)
	refusedAs(t, "growing above", b.resize(two.ID, patchBody{MemoryMB: new(401)}), "project_limit", "44 MB")
	views, err := b.projectViews(bg, boss)
	b.must(err)
	if u := views[0].Used; u.MemoryMB != 656 || u.Apps != 2 || u.Bare != 0 || views[0].Limits.MemoryMB != 300 {
		t.Errorf("the page shows %+v", views[0])
	}
}

func TestProjectHoldsSoManyApps(t *testing.T) {
	b := newBench(t)
	id, env := b.group("Shop")
	b.limits(id, core.ProjectLimits{Apps: 2})
	one := b.sized("One", 0, 0)
	b.must(b.into(one.ID, env))
	made, err := b.duplicate(bg, boss, one, copyBody{Name: "Copy", Environment: env})
	b.must(err)
	_, err = b.duplicate(bg, boss, one, copyBody{Name: "Third", Environment: env})
	refusedAs(t, "a third", err, "project_full", "has 2")
	d, err := b.likeness(bg, made)
	b.must(err)
	d.app.Name, d.app.Preview = "Copy #1", core.Preview{Of: made.ID, Number: 1}
	_, err = b.insert(bg, d)
	refusedAs(t, "a preview", err, "project_full")
}

// Two requests at the same moment do not both get the last of it.
func TestLastOfTheLimitGoesOnce(t *testing.T) {
	b := newBench(t)
	id, env := b.group("Shop")
	b.limits(id, core.ProjectLimits{MemoryMB: 1024})
	from := b.sized("One", 256, 0)
	errs := make([]error, 8)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() {
			_, errs[i] = b.duplicate(bg, boss, from, copyBody{Name: "Copy", Environment: env})
		})
	}
	wg.Wait()
	good := 0
	for _, err := range errs {
		if err == nil {
			good++
		} else if !isCode(err, "project_limit") {
			t.Error(err)
		}
	}
	if good != 4 {
		t.Errorf("%d of 8 got in, 4 fit", good)
	}
}

// A version on trial runs beside the live one and takes its part.
func TestTrialCountsToo(t *testing.T) {
	b := newBench(t)
	id, env := b.group("Shop")
	app := b.sized("One", 256, 0)
	b.must(b.into(app.ID, env))
	b.limits(id, core.ProjectLimits{MemoryMB: 500})
	b.live(app.ID)
	try := func() core.Deployment {
		d, err := b.Deploy(bg, core.DeployRequest{AppID: app.ID, Trial: true})
		b.must(err)
		return b.wait(d.ID)
	}
	if d := try(); d.Status != core.DeployFailed || !strings.Contains(d.Error.EN, "512 MB") {
		t.Errorf("%s %q", d.Status, d.Error.EN)
	}
	b.limits(id, core.ProjectLimits{MemoryMB: 512})
	if d := try(); d.Status != core.DeployTrial {
		t.Fatalf("%s %q", d.Status, d.Error.EN)
	}
	refusedAs(t, "beside it", b.into(b.sized("Two", 64, 0).ID, env), "project_limit", " 0 MB are left")
	if d := try(); d.Status != core.DeployTrial { // instead of the first one, not beside it
		t.Errorf("%s %q", d.Status, d.Error.EN)
	}
	if len(b.trying) != 0 {
		t.Errorf("counted for good: %v", b.trying)
	}
}

func TestWhoSetsLimits(t *testing.T) {
	w := newWeb(t)
	id, _ := w.project("Shop", "Live")
	w.refuse("owner", "PUT", "/projects/"+id+"/limits", `{"memoryMb":5}`, "bad_memory")
	w.refuse("owner", "PUT", "/projects/"+id+"/limits", `{"apps":-1}`, "bad_apps")
	p := item(w.ok("owner", "PUT", "/projects/"+id+"/limits", `{"memoryMb":512,"apps":3}`), "item").(map[string]any)
	if l := item(p, "limits").(map[string]any); item(l, "memoryMb") != 512.0 || item(l, "apps") != 3.0 || item(l, "cpuMilli") != 0.0 {
		t.Errorf("%v", l)
	}
	if u := item(p, "used").(map[string]any); item(u, "memoryMb") != 0.0 || item(u, "bare") != 0.0 {
		t.Errorf("%v", u)
	}
}
