package runtime

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestBridge(t *testing.T) {
	f := newFakeEngine(t)
	f.pullStream = `{"status":"done"}`
	var asked []string
	code := 0
	f.exec = func(_ string, r execRequest, _ io.Reader, _ io.Writer) int { asked = r.Cmd; return code }
	d := f.driver(t.TempDir())
	panel := panelOf(t, d)
	only := func() (string, *fakeContainer) {
		t.Helper()
		if len(f.containers) != 1 {
			t.Fatalf("%d containers", len(f.containers))
		}
		for id, c := range f.containers {
			return id, c
		}
		return "", nil
	}

	b := Bridge{Name: "main-database", Port: 5432, Folder: "/home/me/.gocker/srv_1", Door: "app_db"}
	if err := d.Lead(bg, b); err != nil {
		t.Fatal(err)
	}
	id, c := only()
	h := c.req.HostConfig
	if !c.running || !f.did("POST /images/create") || c.name != "gocker-bridge-"+panel+"-main-database" {
		t.Errorf("%+v", c)
	}
	if network := "gocker-" + panel; h.NetworkMode != network || !slices.Equal(c.req.NetworkingConfig.EndpointsConfig[network].Aliases, []string{"main-database"}) {
		t.Errorf("network %q %+v", h.NetworkMode, c.req.NetworkingConfig)
	}
	if len(h.PortBindings) != 0 || !slices.Equal(h.CapDrop, []string{"ALL"}) || !slices.Contains(h.SecurityOpt, "no-new-privileges") || h.RestartPolicy.Name != "unless-stopped" {
		t.Errorf("%+v", h)
	}
	if len(h.Mounts) != 1 || h.Mounts[0].Source != b.Folder || !h.Mounts[0].ReadOnly {
		t.Errorf("mounts %+v", h.Mounts)
	}
	if conf := strings.Join(c.req.Env, ""); !strings.Contains(conf, "listen 5432 ") || !strings.Contains(conf, "proxy_pass unix:/bridge/app_db;") {
		t.Error(conf)
	}
	if asked[len(asked)-1] != "1538" { // 5432 as the kernel writes it
		t.Errorf("waited for %q", asked)
	}
	// It is no app.
	if all, err := d.List(bg); err != nil || len(all) != 0 {
		t.Errorf("%+v %v", all, err)
	}
	if names, err := d.Bridges(bg); err != nil || !slices.Equal(names, []string{"main-database"}) {
		t.Errorf("%v %v", names, err)
	}

	// The same once more changes nothing, something else builds it anew.
	if err := d.Lead(bg, b); err != nil {
		t.Fatal(err)
	}
	if again, _ := only(); again != id {
		t.Error("built twice")
	}
	b.Folder, b.Door = "", "43210"
	if err := d.Lead(bg, b); err != nil {
		t.Fatal(err)
	}
	again, c := only()
	if conf := strings.Join(c.req.Env, ""); again == id || len(c.req.HostConfig.Mounts) != 0 || !strings.Contains(conf, "proxy_pass host.docker.internal:43210;") {
		t.Errorf("%v %s", again == id, conf)
	}
	c.running = false
	if err := d.Lead(bg, b); err != nil {
		t.Fatal(err)
	}
	if third, c := only(); third == again || !c.running {
		t.Error("one that ended was left as it is")
	}
	if err := errors.Join(d.EndBridge(bg, b.Name), d.EndBridge(bg, b.Name)); err != nil || len(f.containers) != 0 {
		t.Errorf("%v, %d containers", err, len(f.containers))
	}

	// Nothing is left of one that does not work.
	code = 1
	var e *core.Error
	if err := d.Lead(bg, b); !errors.As(err, &e) || e.Code != "bridge_failed" || len(f.containers) != 0 {
		t.Errorf("%v, %d containers", err, len(f.containers))
	}
	code = 0

	// A container of somebody else keeps its name.
	f.containers["ff"] = &fakeContainer{name: bridgeName(panel, b.Name), running: true}
	if err := d.Lead(bg, b); !errors.As(err, &e) || e.Code != "bridge_failed" {
		t.Error(err)
	}
	if err := d.EndBridge(bg, b.Name); err != nil || len(f.containers) != 1 {
		t.Errorf("%v, %d containers", err, len(f.containers))
	}
	for _, bad := range []Bridge{{Name: "a b", Port: 1, Door: "1"}, {Name: "a", Port: 0, Door: "1"}, {Name: "a", Port: 1}} {
		if err := d.Lead(bg, bad); err == nil {
			t.Errorf("%+v", bad)
		}
	}
}
