package deploy

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

type fakeGates struct {
	mu   sync.Mutex
	open []core.Opening
	busy int
}

func (g *fakeGates) Open(all []core.Opening) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.open = all
}
func (g *fakeGates) Trouble(string) core.Text { return core.Text{} }
func (g *fakeGates) CanOpen(port int, _ string) core.Text {
	if port == g.busy {
		return core.T("busy", "dolu")
	}
	return core.Text{}
}
func (g *fakeGates) all() (out []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, o := range g.open {
		out = append(out, fmt.Sprintf("%d/%s %v %v", o.Port, o.Proto, o.From, o.Targets))
	}
	return out
}

func TestOpenAPort(t *testing.T) {
	w := newWeb(t)
	g := &fakeGates{busy: 7000}
	w.o.Gates, w.o.OwnPorts = g, []int{443}
	w.drv.with(func() {
		w.drv.behave = func(s core.InstanceSpec, i *core.Instance) error {
			i.Addr = w.good
			for n, key := range s.Open {
				if i.Ports == nil {
					i.Ports = map[string]string{}
				}
				i.Ports[key] = fmt.Sprintf("127.0.0.1:%d", 50000+n)
			}
			return nil
		}
	})
	app := w.addApp(func(a *core.App) { a.Port = 3000 }, nil, nil)
	w.live(app.ID)
	w.people["net"] = &core.Principal{UserID: "user_net", Caps: []core.Cap{core.CapNetwork}, Grants: grants(core.GrantApp, app.ID, core.LevelManage)}
	w.people["manager"] = &core.Principal{UserID: "user_man", Grants: grants(core.GrantApp, app.ID, core.LevelManage)}
	w.people["watcher"] = &core.Principal{UserID: "user_w", Caps: []core.Cap{core.CapNetwork}, Grants: grants(core.GrantApp, app.ID, core.LevelUse)}
	path := "/apps/" + app.ID + "/ports"
	for _, x := range []struct{ who, body, code string }{
		{"manager", `{"port":5000}`, "forbidden"},
		{"watcher", `{"port":5000}`, "forbidden"},
		{"net", `{"port":0}`, "bad_port"},
		{"net", `{"port":443}`, "port_taken"},
		{"net", `{"port":7000}`, "port_not_free"},
		{"net", `{"port":5000,"proto":"icmp"}`, "bad_proto"},
		{"net", `{"port":5000,"from":["here"]}`, "bad_address"},
		{"net", `{"port":5000,"from":["0.0.0.0/0"]}`, "everybody"},
		{"net", `{"port":5000,"service":"db","inside":5432}`, "no_such_service"},
	} {
		if status, code, _ := w.call(x.who, "POST", path, x.body); status < 400 || code != x.code {
			t.Errorf("%s %s: %d %s", x.who, x.body, status, code)
		}
	}
	if got := g.all(); len(got) != 0 {
		t.Fatalf("open: %v", got)
	}

	made := w.ok("net", "POST", path, `{"port":5000,"from":["203.0.113.7","10.0.0.0/8"]}`)
	if item(made, "item", "open") != true || !strings.Contains(item(made, "item", "who", "en").(string), "Only these addresses") {
		t.Errorf("%v", made)
	}
	if _, code, _ := w.call("net", "POST", path, `{"port":5000}`); code != "port_taken" {
		t.Errorf("twice: %s", code)
	}
	if got := g.all(); !slices.Equal(got, []string{"5000/tcp [203.0.113.7/32 10.0.0.0/8] [" + w.good + "]"}) {
		t.Fatalf("open: %v", got)
	}
	// Another port of the container is only there in the next one.
	made = w.ok("net", "POST", path, `{"port":2222,"inside":22}`)
	w.ok("net", "POST", path, `{"port":5000,"proto":"udp"}`)
	if item(made, "item", "open") != false || !strings.Contains(item(made, "item", "problem", "en").(string), "Publish") || !strings.Contains(item(made, "item", "who", "en").(string), "Everybody") {
		t.Errorf("%v", made)
	}
	w.ok("owner", "PATCH", "/apps/"+app.ID+"/guard", `{"blocked":["198.51.100.9"]}`)
	if o := g.open[0]; len(o.Blocked) != 1 || o.Blocked[0].String() != "198.51.100.9/32" {
		t.Errorf("whoever is blocked for the app: %v", o.Blocked)
	}
	w.people["guest"] = &core.Principal{UserID: "user_g", Grants: grants(core.GrantApp, app.ID, core.LevelView)}
	for who, sees := range map[string]bool{"guest": false, "manager": true} {
		if got := fmt.Sprint(w.ok(who, "GET", path, "")); strings.Contains(got, "10.0.0.0/8") != sees {
			t.Errorf("%s sees who may use a port: %s", who, got)
		}
	}
	w.live(app.ID)
	if got := g.all(); !slices.Equal(got, []string{"2222/tcp [] [127.0.0.1:50000]", "5000/tcp [203.0.113.7/32 10.0.0.0/8] [" + w.good + "]", "5000/udp [] [127.0.0.1:50001]"}) {
		t.Fatalf("after a new version: %v", got)
	}
	w.reconcile(context.Background())
	if got := g.all(); len(got) != 3 || !strings.HasSuffix(got[0], "50000]") {
		t.Errorf("after a look at what runs: %v", got)
	}
	w.must(w.Stop(context.Background(), app.ID))
	if got := g.all(); got[1] != "5000/tcp [203.0.113.7/32 10.0.0.0/8] []" {
		t.Errorf("a stopped app: %v", got)
	}

	w.ok("manager", "DELETE", path+"/"+item(made, "item", "id").(string), "") // closing one takes no special right
	if got := g.all(); len(got) != 2 {
		t.Errorf("after it was closed: %v", got)
	}
	w.o.Confirm = func(c *gin.Context) { httpx.Fail(c, errConfirm) }
	w.ok("owner", "DELETE", "/apps/"+app.ID, "")
	if got := g.all(); len(got) != 0 {
		t.Errorf("the app is gone: %v", got)
	}
}

// Addresses that cannot be read must never turn into everybody.
func TestOpeningWithBadAddresses(t *testing.T) {
	b := newBench(t)
	g := &fakeGates{}
	b.o.Gates = g
	app := b.addApp(nil, nil, nil)
	b.must(b.st.AddOpening(context.Background(), core.AppPort{ID: "open_1", AppID: app.ID, Port: 5000, Proto: core.TCP, From: []string{"nonsense"}}))
	b.applyRoutes(context.Background())
	if got := g.all(); len(got) != 0 {
		t.Errorf("open: %v", got)
	}
}

func TestWhichPorts(t *testing.T) {
	docker, compose, process := core.App{Driver: core.DriverDocker, Port: 80}, core.App{Driver: core.DriverCompose, Port: 80, Compose: core.Compose{Service: "web"}}, core.App{Driver: core.DriverProcess, Port: 80}
	far := docker
	far.ServerID = "srv_1"
	s := &Service{}
	for _, x := range []struct {
		app  core.App
		o    core.AppPort
		code string
		key  string
	}{
		{docker, core.AppPort{Inside: 80}, "", ""},
		{docker, core.AppPort{Proto: core.UDP}, "", "80/udp"},
		{docker, core.AppPort{Inside: 22}, "", "22/tcp"},
		{core.App{Driver: core.DriverDocker}, core.AppPort{}, "bad_port", ""},
		{far, core.AppPort{Inside: 22}, "", "22/tcp"},
		{far, core.AppPort{Proto: core.UDP}, "udp_elsewhere", ""},
		{compose, core.AppPort{Service: "web", Inside: 80}, "", ""},
		{compose, core.AppPort{Service: "db", Inside: 5432}, "", "db:5432"},
		{compose, core.AppPort{Inside: 5432}, "no_such_service", ""},
		{compose, core.AppPort{Proto: core.UDP}, "udp_compose", ""},
		{process, core.AppPort{}, "", ""},
		{process, core.AppPort{Inside: 7878}, "port_without_container", ""},
	} {
		x.o.Port = 5000
		err := s.checkOpening(x.app, &x.o)
		if got := fmt.Sprint(err); (x.code == "") != (err == nil) || err != nil && !strings.Contains(got, x.code) {
			t.Errorf("%+v: %v", x.o, err)
		} else if err == nil && extraPort(x.app, x.o) != x.key {
			t.Errorf("%+v: %q", x.o, extraPort(x.app, x.o))
		}
	}
}
