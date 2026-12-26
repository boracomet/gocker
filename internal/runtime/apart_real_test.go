package runtime

import (
	"bytes"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// TestRealApart proves on a real engine that an app which is kept apart answers its visitors but does not reach the
// others. It runs in CI only:
//
//	GOCKER_DOCKER_TEST=1 go test -run TestRealApart ./internal/runtime/
func TestRealApart(t *testing.T) {
	if os.Getenv("GOCKER_DOCKER_TEST") != "1" {
		t.Skip("set GOCKER_DOCKER_TEST=1 to use the real engine of this machine")
	}
	d := NewDocker(DockerOptions{Dir: t.TempDir()})
	e, panel, err := d.connect(bg)
	if err != nil {
		t.Fatal(err)
	}
	var artifacts []string
	t.Cleanup(func() {
		all, _ := d.List(bg)
		for _, in := range all {
			_ = d.Remove(bg, in.ID)
		}
		for _, a := range artifacts {
			_ = d.RemoveArtifact(bg, a)
		}
		for _, n := range []string{networkFor(panel), apartFrom(panel)} {
			if err := e.call(bg, "DELETE", "/networks/"+n, nil, nil, nil); err != nil {
				t.Errorf("network %s stays: %v", n, err)
			}
		}
	})
	start := func(name string, apart bool) (core.Instance, string) {
		t.Helper()
		id := core.NewID("app")
		app := core.App{ID: id, Slug: "gocker-test-" + name + "-" + strings.ToLower(id[4:12]), Port: 8090, MemoryMB: 64, CPUMilli: 500}
		var log bytes.Buffer
		artifact, err := d.Build(bg, core.BuildRequest{App: app, DeploymentID: "dep_1", Number: 1, Dir: writeFiles(t, t.TempDir(), map[string]string{"index.html": "this is " + name})}, &log)
		if err != nil {
			t.Fatalf("%v\n%s", err, log.String())
		}
		artifacts = append(artifacts, artifact)
		in, err := d.Start(bg, core.InstanceSpec{App: app, DeploymentID: "dep_1", Artifact: artifact, Apart: apart})
		if err != nil {
			t.Fatal(err)
		}
		eventually(t, name+" answers", func() bool { _, body := get(t, "http://"+in.Addr); return strings.Contains(body, "this is "+name) })
		return in, app.Slug
	}
	shop, shopName := start("shop", false)
	blog, _ := start("blog", false)
	preview, previewName := start("preview", true)
	second, _ := start("second", true)

	inside := func(in core.Instance) string { // the address in its own network
		t.Helper()
		var c struct {
			NetworkSettings struct {
				Networks map[string]struct{ IPAddress string }
			}
		}
		if err := e.call(bg, "GET", "/containers/"+in.ID+"/json", nil, nil, &c); err != nil || len(c.NetworkSettings.Networks) != 1 {
			t.Fatalf("%+v %v", c, err)
		}
		for _, n := range c.NetworkSettings.Networks {
			return n.IPAddress
		}
		return ""
	}
	reaches := func(from core.Instance, to string) bool {
		t.Helper()
		var out bytes.Buffer
		if _, err := d.Exec(bg, from.ID, core.ExecSpec{Cmd: []string{"wget", "-q", "-T", "3", "-O", "-", "http://" + to + "/"}, Stdout: &out, Stderr: &out}); err != nil {
			t.Fatal(err)
		}
		return strings.Contains(out.String(), "this is ")
	}
	if !reaches(blog, shopName+":8090") || !reaches(blog, inside(shop)+":8090") {
		t.Error("two usual apps do not reach each other, so the rest proves nothing")
	}
	_, port, err := net.SplitHostPort(shop.Addr)
	if err != nil {
		t.Fatal(err)
	}
	ways := []string{shopName + ":8090", inside(shop) + ":8090"}
	for _, n := range []string{networkFor(panel), apartFrom(panel)} { // the machine itself, as the networks see it
		var net struct {
			IPAM struct{ Config []struct{ Gateway string } }
		}
		if err := e.call(bg, "GET", "/networks/"+n, nil, nil, &net); err != nil || len(net.IPAM.Config) == 0 {
			t.Fatalf("%+v %v", net, err)
		}
		ways = append(ways, net.IPAM.Config[0].Gateway+":"+port)
	}
	ways = append(ways, "host.docker.internal:"+port)
	strict, err := d.KeepsApart(bg)
	if err != nil {
		t.Fatal(err)
	}
	if reaches(preview, ways[0]) {
		t.Error("the app that is kept apart knows the name of another one")
	}
	if !strict { // the panel says so
		t.Log("this engine does not keep networks apart completely")
		return
	}
	for _, to := range slices.Compact(ways) {
		if reaches(preview, to) {
			t.Errorf("the app that is kept apart reaches another one at %s", to)
		}
	}
	if reaches(shop, previewName+":8090") || reaches(shop, inside(preview)+":8090") {
		t.Error("another app reaches the one that is kept apart")
	}
	t.Logf("two that are kept apart reach each other: %v", reaches(second, previewName+":8090"))
}

// TestRealRoom moves running apps into the network of a project and back. It runs in CI only, like the one above.
func TestRealRoom(t *testing.T) {
	if os.Getenv("GOCKER_DOCKER_TEST") != "1" {
		t.Skip("set GOCKER_DOCKER_TEST=1 to use the real engine of this machine")
	}
	d := NewDocker(DockerOptions{Dir: t.TempDir()})
	e, panel, err := d.connect(bg)
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var artifacts []string
	ids := map[string]string{} // containers by app
	t.Cleanup(func() {
		for _, id := range ids {
			_ = d.Remove(bg, id)
		}
		for _, a := range artifacts {
			_ = d.RemoveArtifact(bg, a)
		}
		d.asked = map[string]time.Time{}
		if err := d.TidyRooms(bg); err != nil {
			t.Error(err)
		}
		if left, err := e.roomsOf(bg, panel); err != nil || len(left) != 0 {
			t.Errorf("networks left: %v %v", left, err)
		}
		_ = e.call(bg, "DELETE", "/networks/"+networkFor(panel), nil, nil, nil)
	})
	now := func(app core.App) core.Instance {
		t.Helper()
		all, err := d.List(bg)
		must(err)
		for _, in := range all {
			if in.ID == ids[app.ID] {
				return in
			}
		}
		t.Fatalf("%s is gone", app.Slug)
		return core.Instance{}
	}
	answers := func(app core.App) {
		t.Helper()
		eventually(t, app.Name+" answers its visitors", func() bool {
			in := now(app)
			if in.Addr == "" {
				return false
			}
			_, body := get(t, "http://"+in.Addr)
			return strings.Contains(body, "this is "+app.Name)
		})
	}
	start := func(name string) core.App {
		t.Helper()
		id := core.NewID("app")
		app := core.App{ID: id, Name: name, Slug: "gocker-test-" + name + "-" + strings.ToLower(id[4:12]), Port: 8090, MemoryMB: 64, CPUMilli: 500}
		var log bytes.Buffer
		artifact, err := d.Build(bg, core.BuildRequest{App: app, DeploymentID: "dep_1", Number: 1, Dir: writeFiles(t, t.TempDir(), map[string]string{"index.html": "this is " + name})}, &log)
		if err != nil {
			t.Fatalf("%v\n%s", err, log.String())
		}
		artifacts = append(artifacts, artifact)
		in, err := d.Start(bg, core.InstanceSpec{App: app, DeploymentID: "dep_1", Artifact: artifact})
		must(err)
		ids[id] = in.ID
		answers(app)
		return app
	}
	reaches := func(from, to core.App) bool {
		t.Helper()
		var out bytes.Buffer
		_, err := d.Exec(bg, ids[from.ID], core.ExecSpec{Cmd: []string{"wget", "-q", "-T", "3", "-O", "-", "http://" + to.Slug + ":8090/"}, Stdout: &out, Stderr: &out})
		must(err)
		return strings.Contains(out.String(), "this is "+to.Name)
	}
	shop, stock, blog := start("shop"), start("stock"), start("blog")
	if !reaches(blog, shop) || !reaches(shop, stock) {
		t.Fatal("usual apps do not reach each other, so the rest proves nothing")
	}
	move := func(room string) {
		t.Helper()
		for _, app := range []*core.App{&shop, &stock} {
			begun := now(*app).StartedAt
			app.Room = room
			must(d.Rehouse(bg, core.InstanceSpec{App: *app}))
			if in := now(*app); in.StartedAt != begun || !app.AtHome(in.Rooms) {
				t.Errorf("%s was started again, or is not there: %+v", app.Name, in)
			}
			answers(*app)
		}
	}
	apart := func(when string) {
		t.Helper()
		if !reaches(shop, stock) || !reaches(stock, shop) {
			t.Errorf("%s: apps of one project do not reach each other", when)
		}
		if reaches(blog, shop) || reaches(shop, blog) {
			t.Errorf("%s: the project is not kept apart", when)
		}
	}
	move("prj_test")
	apart("while they run")
	for _, app := range []core.App{shop, stock} { // as after a restart of the machine
		must(d.Stop(bg, ids[app.ID], time.Second))
		_, err := d.StartExisting(bg, ids[app.ID])
		must(err)
		answers(app)
	}
	apart("started again")
	move("")
	if !reaches(blog, shop) || !reaches(shop, stock) {
		t.Error("back in the shared network they do not reach each other")
	}
}
