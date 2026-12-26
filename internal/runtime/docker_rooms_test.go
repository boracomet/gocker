package runtime

import (
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func roomSpec(room string) core.InstanceSpec {
	s := dockerSpec()
	s.Volumes, s.App.Room = nil, room
	return s
}

func listedRooms(t *testing.T, d *Docker) []string {
	t.Helper()
	all, err := d.List(bg)
	if err != nil || len(all) != 1 {
		t.Fatalf("%+v %v", all, err)
	}
	return all[0].Rooms
}

// An app moves into the network of its project and back while it runs, and visitors on a server still find it.
func TestAppChangesItsRoom(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	panel := panelOf(t, d)
	f.images[appImage] = ownImage(panel, "app_1")
	in, err := d.Start(bg, roomSpec(""))
	if err != nil {
		t.Fatal(err)
	}
	if got := listedRooms(t, d); !slices.Equal(got, []string{""}) {
		t.Fatalf("rooms %q", got)
	}
	f.mu.Lock()
	front := f.addLocked(createRequest{Labels: panelLabels(panel, labels{labelFront: "true"})}, frontName(panel))
	f.mu.Unlock()
	f.forget()
	if err := d.Rehouse(bg, roomSpec("prj_a")); err != nil {
		t.Fatal(err)
	}
	c, name := f.containers[in.ID], "gocker-"+panel+"-prj_a"
	if len(c.nets) != 1 || !slices.Equal(c.nets[name], []string{"blog"}) || !c.running {
		t.Errorf("networks %v, running %v", c.nets, c.running)
	}
	if _, in := f.containers[front].nets[name]; !in {
		t.Error("visitors of a server do not find it any more")
	}
	if slices.ContainsFunc(f.calls, func(s string) bool { return strings.HasSuffix(s, "/restart") || strings.HasSuffix(s, "/stop") }) {
		t.Errorf("it was interrupted: %v", f.calls)
	}
	connect, disconnect := slices.Index(f.calls, "POST /networks/"+name+"/connect"), slices.Index(f.calls, "POST /networks/gocker-"+panel+"/disconnect")
	if connect < 0 || disconnect < connect {
		t.Errorf("it was nowhere for a moment: %v", f.calls)
	}
	if got := listedRooms(t, d); !slices.Equal(got, []string{"prj_a"}) {
		t.Errorf("rooms %q", got)
	}
	f.forget()
	if err := d.Rehouse(bg, roomSpec("prj_a")); err != nil || slices.ContainsFunc(f.calls, func(s string) bool { return strings.HasSuffix(s, "connect") }) {
		t.Errorf("twice does the same again: %v %v", f.calls, err)
	}
	if err := d.Rehouse(bg, roomSpec("")); err != nil || !slices.Equal(listedRooms(t, d), []string{""}) {
		t.Errorf("not back: %v %v", c.nets, err)
	}
}

// Cut off in the middle, the app is in both networks. The next attempt finishes.
func TestHalfAMoveIsFinished(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	panel := panelOf(t, d)
	f.images[appImage] = ownImage(panel, "app_1")
	in, err := d.Start(bg, roomSpec(""))
	if err != nil {
		t.Fatal(err)
	}
	f.containers[in.ID].nets["gocker-"+panel+"-prj_a"] = []string{"blog"}
	app := core.App{Room: "prj_a"}
	if got := listedRooms(t, d); app.AtHome(got) || (core.App{}).AtHome(got) {
		t.Errorf("nobody notices %q", got)
	}
	if err := d.Rehouse(bg, roomSpec("prj_a")); err != nil || !app.AtHome(listedRooms(t, d)) {
		t.Errorf("%v %v", f.containers[in.ID].nets, err)
	}
}

func TestLostPortStartsAgain(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	f.images[appImage] = ownImage(panelOf(t, d), "app_1")
	in, err := d.Start(bg, roomSpec(""))
	if err != nil {
		t.Fatal(err)
	}
	f.portless = true
	if err := d.Rehouse(bg, roomSpec("prj_a")); err != nil || !f.did("POST /containers/"+in.ID+"/restart") {
		t.Errorf("nobody can visit it: %v %v", f.calls, err)
	}
}

func TestNoAddressesLeft(t *testing.T) {
	for _, why := range []string{
		"could not find an available, non-overlapping IPv4 address pool among the defaults to assign to the network",
		"all predefined address pools have been fully subsumed", "could not find free subnet from subnet pools",
	} {
		f := newFakeEngine(t)
		d := f.driver(t.TempDir())
		panel := panelOf(t, d)
		f.images[appImage] = ownImage(panel, "app_1")
		in, err := d.Start(bg, roomSpec(""))
		if err != nil {
			t.Fatal(err)
		}
		f.full = why
		wantCode(t, d.MakeRoom(bg, "prj_a"), "no_network_left")
		wantCode(t, d.Rehouse(bg, roomSpec("prj_a")), "no_network_left")
		if c := f.containers[in.ID]; !c.running || len(c.nets) != 1 || c.nets["gocker-"+panel] == nil {
			t.Errorf("it did not stay where it was: %v", c.nets)
		}
	}
}

// A network goes when nothing lives in it any more, but not while a container may be on its way into it.
func TestTidyRooms(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	panel := panelOf(t, d)
	f.images[appImage] = ownImage(panel, "app_1")
	in, err := d.Start(bg, roomSpec("prj_a"))
	if err != nil {
		t.Fatal(err)
	}
	name := "gocker-" + panel + "-prj_a"
	f.mu.Lock()
	f.networks["gocker-"+panel], f.netLabels["gocker-"+panel] = true, panelLabels(panel, nil)
	front := f.addLocked(createRequest{Labels: panelLabels(panel, labels{labelFront: "true"})}, frontName(panel))
	f.containers[front].nets = map[string][]string{name: nil}
	f.mu.Unlock()
	tidy := func(want bool, why string) {
		t.Helper()
		if err := d.TidyRooms(bg); err != nil || f.networks[name] != want {
			t.Errorf("%s: there %v, %v", why, f.networks[name], err)
		}
	}
	d.asked = map[string]time.Time{}
	f.containers[in.ID].running = false
	tidy(true, "a stopped app needs it to start again")
	delete(f.containers, in.ID)
	d.asked[name] = time.Now()
	tidy(true, "asked for a moment ago")
	d.asked[name] = time.Now().Add(-time.Hour)
	tidy(false, "empty")
	if !f.networks["gocker-"+panel] || len(f.containers[front].nets) != 0 {
		t.Errorf("%v %v", f.networks, f.containers[front].nets)
	}
}

func TestBridgeIntoARoom(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	panel := panelOf(t, d)
	f.images[bridgeImage] = &image{ID: "sha256:nginx"}
	f.exec = func(string, execRequest, io.Reader, io.Writer) int { return 0 }
	b := Bridge{Name: "db", Port: 5432, Door: "4000"}
	made := func() (nets []string) {
		if err := d.Lead(bg, b); err != nil {
			t.Fatal(err)
		}
		for _, c := range f.containers {
			if c.name == bridgeName(panel, "db") {
				for n := range c.nets {
					nets = append(nets, n)
				}
			}
		}
		return nets
	}
	if got := made(); !slices.Equal(got, []string{"gocker-" + panel}) {
		t.Errorf("%v", got)
	}
	b.Room = "prj_a"
	if got := made(); !slices.Equal(got, []string{"gocker-" + panel + "-prj_a"}) {
		t.Errorf("the others still reach it: %v", got)
	}
}

func TestRoomNames(t *testing.T) {
	for _, panel := range []string{sharedPanel, "x1"} {
		for _, room := range []string{"", "apart", "prj_a", "prj_a-apart"} {
			if got, ok := roomIn(panel, networkIn(panel, room)); !ok || got != room {
				t.Errorf("%s %q: %q %v", panel, room, got, ok)
			}
		}
	}
	if _, ok := roomIn(sharedPanel, "gocker-other"); ok {
		t.Error("the network of another panel is taken for a room")
	}
	p := core.App{Room: "prj_a", Preview: core.Preview{Of: "app_1"}}
	if !p.AtHome([]string{"prj_a-apart"}) || !p.AtHome([]string{"prj_a"}) || p.AtHome([]string{"apart"}) || p.AtHome([]string{""}) {
		t.Error("a preview of a project that is kept apart")
	}
}

// Of a compose app only those parts move that others have to reach.
func TestComposeChangesItsRoom(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	panel := panelOf(t, d)
	app := core.App{ID: "app_1", Slug: "shop", Driver: core.DriverCompose, Port: 80, Web: true, Room: "prj_a", Compose: core.Compose{Service: "web"}}
	c := NewCompose(ComposeOptions{Docker: d, Dir: t.TempDir(), Store: &oneApp{apps: map[string]core.App{app.ID: app}}})
	f.networks["gocker-"+panel] = true
	part := func(service string, nets map[string][]string) *fakeContainer {
		x := f.containers[f.add(panelLabels(panel, labels{labelApp: app.ID, labelService: service}))]
		x.nets, x.running = nets, true
		return x
	}
	web := part("web", map[string][]string{"shop_default": {"web"}, "gocker-" + panel: {core.InsideName(app.ID, "web"), "shop"}})
	db := part("db", map[string][]string{"shop_default": {"db"}})
	rooms := func() []string {
		all, err := c.List(bg)
		if err != nil || len(all) != 1 {
			t.Fatalf("%+v %v", all, err)
		}
		return all[0].Rooms
	}
	if got := rooms(); !slices.Equal(got, []string{""}) {
		t.Errorf("before: %q", got)
	}
	if err := c.Rehouse(bg, core.InstanceSpec{App: app}); err != nil {
		t.Fatal(err)
	}
	if got := rooms(); !slices.Equal(got, []string{"prj_a"}) || len(web.nets) != 2 || !slices.Contains(web.nets["gocker-"+panel+"-prj_a"], "shop") || len(db.nets) != 1 {
		t.Errorf("after: %q %v %v", got, web.nets, db.nets)
	}
}
