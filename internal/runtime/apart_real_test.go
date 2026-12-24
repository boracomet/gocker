package runtime

import (
	"bytes"
	"net"
	"os"
	"slices"
	"strings"
	"testing"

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
