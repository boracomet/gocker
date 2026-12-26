package deploy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// group makes a project with one environment.
func (b *bench) group(name string) (id, env string) {
	b.t.Helper()
	p, err := b.newProject(bg, name, []string{"Live"})
	b.must(err)
	return p.ID, p.Environments[0].ID
}

func (b *bench) into(appID, env string) error {
	_, _, err := b.saveApp(bg, boss, appID, patchBody{EnvironmentID: &env})
	return err
}

func (b *bench) apart(id string, on bool) error {
	_, _, err := b.setApart(bg, boss, id, on)
	return err
}

// roomsOf tells in which networks all instances of an app are.
func roomsAt(d *fakeDriver, app string) string {
	var out []string
	d.with(func() {
		for _, i := range d.inst {
			if i.AppID == app {
				out = append(out, strings.Join(i.Rooms, "+"))
			}
		}
	})
	slices.Sort(out)
	return strings.Join(slices.Compact(out), ",")
}

func (b *bench) comesInto(d *fakeDriver, app, room string) {
	b.t.Helper()
	b.until("the app in the room "+room, func() bool { b.reconcile(bg); return roomsAt(d, app) == room })
}

func TestProjectIsKeptApart(t *testing.T) {
	b := newBench(t)
	id, env := b.group("Shop")
	app := b.addApp(nil, nil, nil)
	b.must(b.into(app.ID, env))
	b.live(app.ID)
	if got := roomsAt(b.drv, app.ID); got != "" {
		t.Fatalf("a usual project got a network of its own: %q", got)
	}
	before := len(b.drv.ids())
	b.must(b.apart(id, true))
	b.comesInto(b.drv, app.ID, id)
	if h := b.drv.history(); len(b.drv.ids()) != before || strings.Contains(h, "stop") || strings.Contains(h, "again") {
		t.Errorf("the app was interrupted: %s", h)
	}
	b.live(app.ID) // a new version starts there
	b.until("one instance", func() bool { return len(b.drv.ids()) == 1 })
	if got := roomsAt(b.drv, app.ID); got != id {
		t.Errorf("the new version is in %q", got)
	}
	b.must(b.into(app.ID, ""))
	b.comesInto(b.drv, app.ID, "")
	b.must(b.into(app.ID, env))
	b.comesInto(b.drv, app.ID, id)
	b.must(b.apart(id, false))
	b.comesInto(b.drv, app.ID, "")
}

// Without addresses for one more network nothing changes. A machine that is away does not stand in the way.
func TestApartWithoutANetwork(t *testing.T) {
	b := newBench(t)
	id, env := b.group("Shop")
	app := b.addApp(nil, nil, nil)
	b.must(b.into(app.ID, env))
	b.live(app.ID)
	b.drv.with(func() { b.drv.full = true })
	if err := b.apart(id, true); !isCode(err, "no_network_left") {
		t.Fatal(err)
	}
	if p, err := b.st.Project(bg, id); err != nil || p.Apart {
		t.Errorf("it is on all the same: %v %v", p.Apart, err)
	}
	b.drv.with(func() { b.drv.full, b.drv.down = false, true })
	b.must(b.apart(id, true))
	b.reconcile(bg)
	g, err := b.Service.group(bg, boss, id, true, core.LevelManage)
	b.must(err)
	if v, err := b.apartView(bg, boss, g); err != nil || len(v.Waiting) != 1 {
		t.Errorf("nobody says that it waits: %+v %v", v, err)
	}
	b.drv.with(func() { b.drv.down = false })
	b.comesInto(b.drv, app.ID, id)
}

// What fails later is told on the page and tried again, not every ten seconds.
func TestRoomIsTriedAgain(t *testing.T) {
	b := newBench(t)
	id, env := b.group("Shop")
	app := b.addApp(nil, nil, nil)
	b.must(b.into(app.ID, env))
	b.live(app.ID)
	now, tries := time.Now(), 0
	b.now = func() time.Time { return now }
	b.drv.with(func() {
		b.drv.trouble = func(_ context.Context, op, _ string) error {
			if op == "rehouse" {
				tries++
				return errors.New("broken")
			}
			return nil
		}
	})
	b.must(b.apart(id, true))
	g, err := b.Service.group(bg, boss, id, true, core.LevelManage)
	b.must(err)
	waiting := func() int {
		v, err := b.apartView(bg, boss, g)
		b.must(err)
		return len(v.Waiting)
	}
	b.until("the trouble on the page", func() bool { b.reconcile(bg); return waiting() == 1 })
	b.reconcile(bg)
	b.reconcile(bg)
	b.wg.Wait()
	if tries != 1 {
		t.Errorf("tried %d times at once", tries)
	}
	b.drv.with(func() { b.drv.trouble = nil })
	now = now.Add(2 * roomAgain)
	b.comesInto(b.drv, app.ID, id)
	b.until("the trouble gone", func() bool { b.reconcile(bg); return waiting() == 0 })
}

// Names across machines keep to the border too.
func TestBridgesStayInTheProject(t *testing.T) {
	b, _, _, _ := spreadBench(t)
	f := &fakeBridges{}
	b.o.Bridges = f
	id, env := b.group("Shop")
	db := b.addApp(func(a *core.App) { a.Name, a.Slug, a.Port = "Main database", "main-database", 5432 }, nil, nil)
	b.live(db.ID)
	url := []core.EnvVar{{Key: "DATABASE_URL", Value: "postgres://u:p@main-database:5432/data"}}
	inside := b.addApp(func(a *core.App) { a.Name, a.Slug, a.ServerID = "Shop", "shop", "srv_far" }, url, nil)
	outside := b.addApp(func(a *core.App) { a.Name, a.Slug, a.ServerID = "Blog", "blog", "srv_far" }, url, nil)
	b.live(inside.ID)
	b.live(outside.ID)
	b.must(b.into(db.ID, env))
	b.must(b.into(inside.ID, env))
	rooms := func() []string {
		f.mu.Lock()
		defer f.mu.Unlock()
		var out []string
		for _, x := range f.all {
			out = append(out, x.Slug+" in "+x.Room)
		}
		return out
	}
	if got := rooms(); !slices.Equal(got, []string{"main-database in "}) {
		t.Fatalf("before: %q", got)
	}
	g, err := b.Service.group(bg, boss, id, true, core.LevelManage)
	b.must(err)
	if v, err := b.apartView(bg, boss, g); err != nil || !slices.Equal(v.Cuts, []border{{"Blog", "Main database"}}) {
		t.Errorf("nobody warns: %+v %v", v.Cuts, err)
	}
	b.must(b.apart(id, true))
	if got := rooms(); !slices.Equal(got, []string{"main-database in " + id}) {
		t.Errorf("after: %q", got)
	}
	b.must(b.into(inside.ID, ""))
	if got := rooms(); len(got) != 0 {
		t.Errorf("a way out of the project: %q", got)
	}
}
