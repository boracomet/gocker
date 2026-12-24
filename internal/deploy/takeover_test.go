package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/events"
	"github.com/boracomet/gocker/internal/movein"
)

// oldTown is an engine on which the containers of another panel run beside ours.
type oldTown struct {
	*fakeDriver
	mu       sync.Mutex
	done     []string // what was asked of it, in order
	noCopy   bool
	mounts   []core.Neighbor
	noMounts error
	during   func() // called while data is copied
}

func (o *oldTown) say(format string, a ...any) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.done = append(o.done, fmt.Sprintf(format, a...))
	return nil
}

func (o *oldTown) steps() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.done)
}

func (o *oldTown) Neighbors(context.Context) ([]core.Neighbor, error)               { return nil, nil }
func (o *oldTown) NeighborServices(context.Context) ([]core.NeighborService, error) { return nil, nil }
func (o *oldTown) AskNeighbor(context.Context, string, io.Reader, ...string) (string, error) {
	return "", errors.New("not asked in this test")
}
func (o *oldTown) ReadNeighborFile(context.Context, string, string) ([]byte, error) { return nil, nil }
func (o *oldTown) MountsOfAll(context.Context) ([]core.Neighbor, error)             { return o.mounts, o.noMounts }
func (o *oldTown) SizeOfNeighbor(context.Context, core.NeighborMount) (int64, error) {
	return 1000, nil
}
func (o *oldTown) Adopt(_ context.Context, app core.App, id, _ string) (string, error) {
	return "gocker/" + app.Slug + ":adopted-" + id, o.say("adopt %s", id)
}
func (o *oldTown) CopyFromNeighbor(_ context.Context, m core.NeighborMount, _, volume, _ string) error {
	if o.during != nil {
		o.during()
	}
	if o.noCopy {
		_ = o.say("copy failed")
		return errors.New("the disk is full")
	}
	return o.say("copy %s to %s", m.Name, volume)
}
func (o *oldTown) RestNeighbor(_ context.Context, id string) error { return o.say("rest %s", id) }
func (o *oldTown) WakeNeighbor(_ context.Context, id, restart string, run bool) error {
	if !run {
		return o.say("leave %s %s", id, restart)
	}
	return o.say("wake %s %s", id, restart)
}
func (o *oldTown) ScaleNeighbor(_ context.Context, name string, n int) error {
	return o.say("scale %s %d", name, n)
}

// ports remembers who has the ports for visitors.
type ports struct {
	fakeProxy
	town *oldTown
}

func (p ports) Yield(on bool) {
	_ = p.town.say("%s", map[bool]string{true: "ports: theirs", false: "ports: ours"}[on])
}

func (p ports) Status() ProxyStatus {
	return ProxyStatus{HTTP: "127.0.0.1:1", HTTPS: "off", HTTPProblem: core.T("closed", "kapalı")}
}

type conversion struct {
	*bench
	town  *oldTown
	all   []movein.Holding
	found movein.Found
	p     *core.Principal
}

func newConversion(t *testing.T) *conversion {
	b := newBench(t)
	c := &conversion{bench: b, town: &oldTown{fakeDriver: b.drv}, p: &core.Principal{UserID: "user_1", RoleID: core.RoleOwner, Caps: core.AllCaps}}
	b.o.Drivers = core.NewDrivers(map[string]core.Driver{core.DriverDocker: c.town})
	b.o.Proxy, b.o.Bus = ports{town: c.town}, events.New()
	data := core.NeighborMount{Kind: core.MountVolume, Name: "old_db", Path: "/data"}
	c.all = []movein.Holding{
		{Item: movein.Item{ID: "1", Kind: movein.KindDatabase, Name: "Db", Project: "Shop", Host: "db-abc12345", Source: core.SourceImage, Image: "redis:7", App: core.App{Driver: core.DriverDocker},
			Volumes: []core.Volume{{Name: "data", Path: "/data"}}}, Main: "c-db", Copies: []movein.Copy{{From: data, Volume: "data"}}},
		{Item: movein.Item{ID: "2", Kind: movein.KindApp, Name: "Web", Project: "Shop", Host: "web-abc12345", Source: core.SourceImage, Image: "nginx:1", App: core.App{Driver: core.DriverDocker, Port: 80, Web: true},
			Env: []core.EnvVar{{Key: "DB", Value: "redis://db-abc12345:6379"}}}, Main: "c-web"},
	}
	c.taken.loaded = true
	c.taken.state = &takeState{Panel: movein.Coolify, Phase: takePreparing, Items: []*takeItem{
		{ID: "1", Kind: movein.KindDatabase, Name: "Db", Status: itemWaiting, Main: "c-db", Copies: c.all[0].Copies, Old: []oldPart{{ID: "c-db", Name: "db", Running: true, Restart: "always"}, {ID: "c-old", Name: "old", Restart: "always"}}},
		{ID: "2", Kind: movein.KindApp, Name: "Web", Status: itemWaiting, Main: "c-web", Old: []oldPart{{ID: "c-web", Name: "web", Running: true, Restart: "unless-stopped"}, {Name: "web-svc", Service: true, Running: true, Replicas: 2}}},
	},
		Panels: []oldPart{{ID: "c-panel", Name: "coolify", Running: true, Restart: "always"}}, Fronts: []oldPart{{ID: "c-proxy", Name: "coolify-proxy", Running: true, Restart: "always"}}}
	return c
}

func (c *conversion) run() {
	c.prepareTakeover(c.p, c.found, c.all, map[string]takeChoice{"1": {ID: "1"}, "2": {ID: "2"}}, nil)
}

// why shows what people would read about the items.
func (c *conversion) why() (out []string) {
	for _, i := range c.taken.state.Items {
		s := i.Name + ": " + i.Status
		if i.Error != nil {
			s += " (" + i.Error.EN + ")"
		}
		out = append(out, s)
	}
	return out
}

func (c *conversion) at(word string) int {
	return slices.IndexFunc(c.town.steps(), func(s string) bool { return s == word })
}

func TestConversionStopsCopiesAndStartsInOrder(t *testing.T) {
	c := newConversion(t)
	c.run()
	st := c.taken.state
	if st.Phase != takeLive || st.Items[0].Status != itemLive || st.Items[1].Status != itemLive {
		t.Fatalf("phase %s: %q", st.Phase, c.why())
	}
	last := -1
	for _, step := range []string{"adopt c-web", "rest c-panel", "rest c-web", "scale web-svc 0", "rest c-db", "rest c-proxy", "ports: ours", "copy old_db to data"} {
		at := c.at(step)
		if at <= last && step != "adopt c-web" {
			t.Errorf("%q comes at %d, not after %d: %q", step, at, last, c.town.steps())
		}
		last = at
	}
	web, err := c.st.Env(context.Background(), st.Items[1].AppID)
	c.must(err)
	db, err := c.st.App(context.Background(), st.Items[0].AppID)
	c.must(err)
	if len(web) != 1 || web[0].Value != "redis://"+db.Slug+":6379" {
		t.Errorf("the variable leads to %+v, want the new name %s", web, db.Slug)
	}
	if db.Desired != core.StateRunning {
		t.Errorf("the database should run from now on: %s", db.Desired)
	}
}

// The result of a version is written down a moment before its app is free again. Whoever goes on in between was refused.
func TestAwaitWaitsUntilTheAppIsFree(t *testing.T) {
	c := newConversion(t)
	c.run()
	ctx, i := context.Background(), c.taken.state.Items[1]
	l := c.lane(i.AppID)
	c.mu.Lock()
	l.running = &job{id: i.Deployment}
	c.mu.Unlock()
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if d, err := c.await(short, i.Deployment); err == nil {
		t.Errorf("%s is said to be ready while its app is still busy", d.Status)
	}
	c.mu.Lock()
	l.running = nil
	c.mu.Unlock()
	if d, err := c.await(ctx, i.Deployment); err != nil || d.Status != core.DeployLive {
		t.Errorf("status %s, error %v", d.Status, err)
	}
}

func TestAnAddressThatLeadsNowhereIsNotFine(t *testing.T) {
	c := newConversion(t)
	c.run()
	web := httptest.NewServer(http.NotFoundHandler()) // like our page for a name that nobody uses, or an app without a start page
	t.Cleanup(web.Close)
	c.o.Proxy = visited{ports{town: c.town}, web.Listener.Addr().String()}
	i := c.taken.state.Items[1]
	c.must(c.st.AddDomain(context.Background(), core.Domain{ID: "dom_1", AppID: i.AppID, Host: "shop.example.com"}))
	i.Domains = []takeDomain{{Host: "shop.example.com"}, {Host: "lost.example.com"}}
	c.reachable(context.Background(), c.taken.state.Items)
	if d := i.Domains; d[0].OK == nil || !*d[0].OK || d[1].OK == nil || *d[1].OK {
		t.Errorf("shop has to be fine and lost not: %v %v", d[0].OK, d[1].OK)
	}
}

// visited is a web server that listens.
type visited struct {
	ports
	addr string
}

func (v visited) Status() ProxyStatus { return ProxyStatus{HTTP: v.addr, HTTPS: "off"} }

func TestConversionGoesBackWhenDataCannotBeCopied(t *testing.T) {
	c := newConversion(t)
	c.town.noCopy = true
	c.run()
	st := c.taken.state
	if st.Phase != takeReturned || st.Error == nil || !strings.Contains(st.Error.EN, "Db") {
		t.Fatalf("phase %s, error %+v: %q", st.Phase, st.Error, c.why())
	}
	failed := c.at("copy failed")
	last := failed
	for _, step := range []string{"wake c-proxy always", "wake c-db always", "wake c-web unless-stopped", "scale web-svc 2", "wake c-panel always"} {
		if at := c.at(step); at <= last {
			t.Errorf("%q comes at %d, not after %d: %q", step, at, last, c.town.steps())
		} else {
			last = at
		}
	}
	if c.at("leave c-old always") < 0 || c.at("wake c-old always") >= 0 {
		t.Errorf("what stood still has to stand still again: %q", c.town.steps())
	}
	if got := c.drv.ids(); len(got) != 0 {
		t.Errorf("nothing of ours may run: %v", got)
	}
}

func TestConversionGoesOnAfterARestart(t *testing.T) {
	c := newConversion(t)
	c.town.noCopy = true
	// As if the machine had stopped in the middle: everything is prepared, nothing is copied.
	c.taken.state.Items[1].Status = itemWaiting
	dir := c.o.DataDir
	func() {
		c.prepareOnly()
	}()
	st := c.taken.state
	if st.Items[0].Status != itemReady || st.Items[1].Status != itemReady {
		t.Fatalf("not ready: %q", c.why())
	}
	_ = c.note(func(st *takeState) { st.Phase, st.Touched, st.DownFrom = takeSwitching, true, 1 })

	again := c.open(c.st, dir)
	c.town.noCopy = false
	again.o.Drivers, again.o.Proxy = c.o.Drivers, c.o.Proxy
	close(again.ready)
	again.resumeTakeover(context.Background())
	c.until("the conversion to end", func() bool {
		again.taken.mu.Lock()
		defer again.taken.mu.Unlock()
		return again.taken.state != nil && again.taken.state.Phase == takeLive
	})
	if i := again.taken.state.Items; i[0].Status != itemLive || i[1].Status != itemLive || !i[0].Copied {
		t.Errorf("items: %+v %+v", i[0], i[1])
	}
	if again.taken.state.DownFrom != 1 {
		t.Error("the time without the apps began before the restart")
	}
}

// prepareOnly gets everything ready without the switch.
func (c *conversion) prepareOnly() {
	c.all = append(c.all, movein.Holding{Item: movein.Item{ID: "3", Kind: movein.KindApp, Name: "Broken", Blocked: core.T("no", "hayır")}})
	c.taken.state.Items = append(c.taken.state.Items, &takeItem{ID: "3", Name: "Broken", Status: itemWaiting})
	c.prepareTakeover(c.p, c.found, c.all, map[string]takeChoice{"1": {}, "2": {}, "3": {}}, nil)
	if c.taken.state.Phase != takeAsking {
		c.t.Fatalf("it should ask what to do about the broken app: %s", c.taken.state.Phase)
	}
}

func TestAPersonCanEndTheConversionWhileItRuns(t *testing.T) {
	c := newConversion(t)
	c.town.during = func() { // as the button does, in the middle of the copying
		c.taken.mu.Lock()
		defer c.taken.mu.Unlock()
		c.taken.back = true
		c.taken.cancel()
	}
	c.run()
	if st := c.taken.state; st.Phase != takeReturned || st.Error != nil {
		t.Fatalf("phase %s, error %+v: %q", st.Phase, st.Error, c.why())
	}
	if c.at("wake c-web unless-stopped") < 0 || c.at("wake c-panel always") < 0 || len(c.drv.ids()) != 0 {
		t.Errorf("not everything is back: %q", c.town.steps())
	}
}

func TestEveryAppIsKnownFromTheMomentItIsMade(t *testing.T) {
	c := newConversion(t)
	st := c.taken.state
	items := []movein.Item{c.all[0].Item, c.all[1].Item}
	c.makeAll(context.Background(), c.p, movein.Coolify, items, map[string]string{"1": "", "2": ""}, map[string]bool{}) // and here Gocker is killed
	apps, err := c.st.Apps(context.Background())
	c.must(err)
	if len(apps) != 2 {
		t.Fatalf("%d apps", len(apps))
	}
	for _, i := range st.Items {
		if !slices.ContainsFunc(apps, func(a core.App) bool { return a.ID == i.AppID }) {
			t.Errorf("%s was made, but is not written down: %q", i.Name, i.AppID)
		}
	}
}

func TestCommandsNeverDeleteWhatStayedInTheOldPanel(t *testing.T) {
	c := newConversion(t)
	c.run()
	c.lookAround(context.Background())
	last := func() string {
		all := c.taken.state.commands()
		return all[len(all)-1]["command"].(string)
	}
	if got := last(); got != "sudo rm -rf /data/coolify" {
		t.Errorf("with everything here the folder can go: %q", got)
	}
	c.taken.state.Items[1].Status = itemFailed
	for _, one := range c.taken.state.commands() {
		if s := one["command"].(string); strings.Contains(s, "rm -rf") || strings.Contains(s, " web") {
			t.Errorf("an app that did not come along loses something: %q", s)
		}
	}
}

func TestCommandsLeaveWhatIsStillUsed(t *testing.T) {
	ctx, shared := context.Background(), "/data/coolify/shared/uploads"
	uses := func(kind, source string) []core.NeighborMount {
		return []core.NeighborMount{{Kind: kind, Name: source, Source: source, Path: "/up"}}
	}
	trusted := func(source, text string) func(*conversion) {
		return func(c *conversion) {
			a := core.App{ID: "app_before", Name: "Before", Slug: "before", Driver: core.DriverCompose, Source: source, Desired: core.StateStopped, Compose: core.Compose{Trusted: true, Text: text}}
			c.must(c.st.CreateApp(ctx, a, nil, nil))
		}
	}
	for name, x := range map[string]struct {
		change         func(*conversion)
		folder, volume bool // may be deleted
		keep           string
	}{
		"everything was copied":  {func(*conversion) {}, true, true, ""},
		"storage of a moved app": {func(c *conversion) { c.taken.state.Items[0].Held.Volumes = []string{"old_db"} }, true, false, ""},
		"folder of a moved app":  {func(c *conversion) { c.taken.state.Items[1].Held.Paths = []string{shared} }, false, true, shared},
		"an app that was here": {func(c *conversion) {
			c.town.mounts = []core.Neighbor{{Name: "ours", AppID: "app_x", Mounts: uses(core.MountBind, shared)}}
		}, false, true, shared},
		"a container of somebody": {func(c *conversion) {
			c.town.mounts = []core.Neighbor{{Name: "mine", Mounts: uses(core.MountVolume, "old_db")}}
		}, true, false, ""},
		"the old ones themselves": {func(c *conversion) {
			c.town.mounts = []core.Neighbor{{Name: "coolify", Mounts: uses(core.MountBind, "/data/coolify/source")}, {Name: "db", Mounts: uses(core.MountVolume, "old_db")}, {Name: "web-svc.1.x", Service: "web-svc", Mounts: uses(core.MountBind, shared)}}
		}, true, true, ""},
		"an app that stands still": {trusted(core.SourceCompose, "services: {a: {image: x, volumes: ['"+shared+":/up', 'old_db:/db']}}"), false, false, shared},
		"one nobody can read":      {trusted(core.SourceGit, ""), false, false, "/data/coolify"},
		"an engine without answer": {func(c *conversion) { c.town.noMounts = errors.New("gone") }, false, false, "/data/coolify"},
		"an app that stayed": {func(c *conversion) {
			c.taken.state.Items = append(c.taken.state.Items, &takeItem{ID: "3", Name: "Stayed", Status: itemLeft, Copies: c.taken.state.Items[0].Copies})
		}, false, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			c := newConversion(t)
			c.run()
			x.change(c)
			if all := c.taken.state.commands(); strings.Contains(fmt.Sprint(all), "rm -rf") || strings.Contains(fmt.Sprint(all), "volume rm") {
				t.Errorf("nobody has looked yet: %v", all)
			}
			c.lookAround(ctx)
			st := c.taken.state
			all := fmt.Sprint(st.commands())
			if got := strings.Contains(all, "rm -rf /data/coolify"); got != x.folder {
				t.Errorf("the folder may go: %v, want %v: %s", got, x.folder, all)
			}
			if got := strings.Contains(all, "volume rm old_db"); got != x.volume {
				t.Errorf("the storage may go: %v, want %v: %s", got, x.volume, all)
			}
			if got := strings.Join(st.keep(), " "); got != x.keep {
				t.Errorf("keep %q, want %q", got, x.keep)
			}
		})
	}
}

func TestPreparedVersionCannotStartBeforeItsData(t *testing.T) {
	c := newConversion(t)
	c.prepareOnly()
	d, err := c.Approve(context.Background(), c.taken.state.Items[0].Deployment, "user_1", true)
	if err != nil || d.Status != core.DeployWaiting || d.WaitsFor != core.WaitsForSwitch {
		t.Errorf("an approval put it live: %s %s %v", d.Status, d.WaitsFor, err)
	}
	c.giveBack(nil) // somebody gives up instead; nothing was stopped, so nothing is started
	if st := c.taken.state; st.Phase != takeReturned || c.at("wake c-proxy always") >= 0 {
		t.Errorf("phase %s: %q", st.Phase, c.town.steps())
	}
	if d, _ := c.st.Deployment(context.Background(), c.taken.state.Items[0].Deployment); d.Status != core.DeployCanceled {
		t.Errorf("the prepared version is still %s", d.Status)
	}
}
