package deploy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

type fakeBridges struct {
	mu      sync.Mutex
	all     []core.Bridge
	crossed []core.Bridge
	fail    error
}

func (f *fakeBridges) Bridge(all []core.Bridge) { f.mu.Lock(); defer f.mu.Unlock(); f.all = all }
func (f *fakeBridges) Cross(_ context.Context, server string, need []core.Bridge) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.crossed = append(f.crossed, need...)
	return f.fail
}

func (f *fakeBridges) Unhold([]string) {}

// show writes bridges down as "machine:name".
func show(all []core.Bridge) string {
	var out []string
	for _, b := range all {
		out = append(out, b.Server+":"+b.Slug)
	}
	slices.Sort(out)
	return strings.Join(slices.Compact(out), " ")
}

func (f *fakeBridges) now() string { f.mu.Lock(); defer f.mu.Unlock(); return show(f.all) }

// before returns what was crossed since the last call.
func (f *fakeBridges) before() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := show(f.crossed)
	f.crossed = nil
	return out
}

func TestBridgesBetweenMachines(t *testing.T) {
	b, here, there, _ := spreadBench(t)
	both := []*farDriver{here, there}
	f := &fakeBridges{}
	b.o.Bridges = f
	db := b.addApp(func(a *core.App) { a.Name, a.Slug, a.Port = "Main database", "main-database", 5432 }, nil, nil)
	b.live(db.ID)
	shop := b.addApp(func(a *core.App) { a.Name, a.Slug = "Shop", "shop" }, []core.EnvVar{{Key: "DATABASE_URL", Value: "postgres://u:p@main-database:5432/shop", Secret: true}}, nil)
	b.live(shop.ID)
	if f.now() != "" || f.before() != "" {
		t.Fatal("on one machine they find each other by themselves")
	}

	// A copy on the other machine gets its way to the database before it starts.
	b.alsoOn(shop.ID, "srv_far")
	comeTo(b, shop.ID, both, "far-i1", "i2")
	if got := f.before(); got != "srv_far:main-database" {
		t.Errorf("before the start: %q", got)
	}
	if got := f.now(); got != "srv_far:main-database" {
		t.Errorf("for good: %q", got)
	}
	f.mu.Lock()
	if x := f.all[0]; x.AppID != db.ID || x.Port != 5432 {
		t.Errorf("%+v", x)
	}
	f.mu.Unlock()
	if at := b.Where(db.ID); at == "" || at != func() (a string) { here.with(func() { a = here.inst["i1"].Addr }); return }() {
		t.Errorf("the database is at %q", at)
	}

	// The database moves there: now the copy that stayed needs one.
	if d := b.move(db.ID, "srv_far"); d.Status != core.DeployLive {
		t.Fatalf("%+v", d)
	}
	if got := f.now(); got != ":main-database" {
		t.Errorf("after the move: %q", got)
	}

	// Nobody needs one for an app that is stopped.
	b.must(b.Stop(bg, shop.ID))
	b.applyRoutes(bg)
	if got := f.now(); got != "" {
		t.Errorf("for a stopped app: %q", got)
	}
	if at := b.Where(shop.ID); at != "" {
		t.Errorf("a stopped app is at %q", at)
	}
	if b.Where("app_none") != "" {
		t.Error("an app that does not exist")
	}

	// Without the way there the new version starts all the same, and its log says so.
	f.before()
	f.mu.Lock()
	f.fail = errors.New("no image")
	f.mu.Unlock()
	d := b.live(shop.ID)
	if got := f.before(); got != ":main-database" {
		t.Errorf("before the start: %q", got)
	}
	if log, err := b.readLogEnd(d.ID, 1<<20); err != nil || !strings.Contains(log, textNoBridge.EN) {
		t.Errorf("the log says nothing: %s, %v", log, err)
	}
}

func TestNamesInFiles(t *testing.T) {
	apps := []core.App{{ID: "app_db", Slug: "main-database", Port: 5432, Driver: core.DriverDocker, ServerID: "srv_1"}}
	for text, want := range map[string]bool{
		"host = \"main-database\"\nport = 5432":     true,
		"url: redis://main-database:6379/0":         true,
		"servers=[a:1,main-database:2]":             true,
		"host = my-main-database":                   false,
		"host = main-database-2":                    false,
		"# the main databases of the shop":          false,
		"host = main-database.example.com":          false,
		"<Host>main-database</Host>":                true,
		"DSN='tcp(main-database:3306)/shop?x=y'":    true,
		"# main_database is something else, really": false,
	} {
		spec := core.InstanceSpec{App: core.App{ID: "app_1", Driver: core.DriverDocker}, Files: []core.ConfigFile{{Path: "/x", Content: text}}}
		if got := len(bridges(spec, "", apps)) == 1; got != want {
			t.Errorf("%q: %v", text, got)
		}
		spec.Apart = true
		if len(bridges(spec, "", apps)) != 0 {
			t.Errorf("%q: a preview that nobody looked at reaches the others", text)
		}
	}
}
