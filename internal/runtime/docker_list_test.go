package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// oneSetting is a store with settings that are all text.
type oneSetting map[string]string

func (o oneSetting) Setting(_ context.Context, key string, v any) (bool, error) {
	text, ok := o[key]
	*v.(*string) = text
	return ok, nil
}

func (o oneSetting) SetSetting(_ context.Context, key string, v any) error {
	o[key] = v.(string)
	return nil
}

// One container that hangs is no reason to lose sight of all the others.
func TestListWithOneContainerThatHangs(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	good, bad := f.add(panelLabels(sharedPanel, labels{labelApp: "app_1"})), f.add(panelLabels(sharedPanel, labels{labelApp: "app_2", labelDeployment: "dpl_2"}))
	e, _, err := d.connect(bg)
	if err != nil {
		t.Fatal(err)
	}
	e.quick = 500 * time.Millisecond
	f.mu.Lock()
	for _, c := range f.containers {
		c.running, c.port = true, 40001
	}
	f.hang = "GET /containers/" + bad
	f.mu.Unlock()
	all, err := d.List(bg)
	if err != nil || len(all) != 2 {
		t.Fatalf("%+v %v", all, err)
	}
	if in := all[0]; in.ID != good || !in.Running || in.Restarts != 2 {
		t.Errorf("%+v", in)
	}
	if in := all[1]; in.AppID != "app_2" || in.DeploymentID != "dpl_2" || !in.Running || in.Addr != "127.0.0.1:40001" || in.Restarts != -1 {
		t.Errorf("%+v", in)
	}
}

func TestComposeListWithOneContainerThatHangs(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	app := core.App{ID: "app_1", Driver: core.DriverCompose, Port: 80, Compose: core.Compose{Service: "web"}}
	other := core.App{ID: "app_2", Driver: core.DriverCompose}
	c := NewCompose(ComposeOptions{Docker: d, Dir: t.TempDir(), Store: &oneApp{apps: map[string]core.App{app.ID: app, other.ID: other}}})
	web := f.add(panelLabels(sharedPanel, labels{labelApp: app.ID, labelService: "web"}))
	job := f.add(panelLabels(sharedPanel, labels{labelApp: app.ID, labelService: "job"}))
	f.add(panelLabels(sharedPanel, labels{labelApp: other.ID, labelService: "db"}))
	e, _, err := d.connect(bg)
	if err != nil {
		t.Fatal(err)
	}
	e.quick = 500 * time.Millisecond
	f.mu.Lock()
	for id, c := range f.containers {
		c.running, c.port = id != job, 40001
		c.req.HostConfig.PortBindings = map[string][]portBinding{"80/tcp": nil}
	}
	f.mu.Unlock()
	for _, bad := range []string{web, job} { // the one that answers visitors, and one that is done
		f.mu.Lock()
		f.hang = "GET /containers/" + bad
		f.mu.Unlock()
		all, err := c.List(bg)
		if err != nil || len(all) != 2 {
			t.Fatalf("%+v %v", all, err)
		}
		if in := all[0]; !in.Running || in.Addr != "127.0.0.1:40001" || in.Restarts != -1 || in.StartedAt < 0 {
			t.Errorf("%+v", in)
		}
		if !all[1].Running || all[1].Restarts < 0 {
			t.Errorf("%+v", all[1])
		}
		if _, err := c.Parts(bg, app.ID); err == nil {
			t.Error("a guess is not good enough for one app")
		}
	}
}
