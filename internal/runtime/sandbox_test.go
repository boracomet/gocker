package runtime

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDockerSandbox(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	f.images[appImage] = ownImage(panelOf(t, d), "app_1", "/var/lib/data") // the image keeps data by itself
	s := dockerSpec()
	id, drop, err := d.Sandbox(bg, s)
	if err != nil {
		t.Fatal(err)
	}
	c := f.containers[id]
	if c == nil || !c.running {
		t.Fatalf("%+v", c)
	}
	// Nothing of the real app: no storage, network, name or port, and no version that visitors could get.
	if h := c.req.HostConfig; h.NetworkMode != "none" || len(h.Mounts) != 0 || h.PortBindings != nil || h.RestartPolicy != nil || c.req.NetworkingConfig != nil || len(c.req.ExposedPorts) != 0 || h.Memory == 0 {
		t.Errorf("%+v", c.req)
	}
	if c.req.Labels[labelApp] != "" || c.req.Labels[labelDeployment] != "" || c.req.Labels[labelHelper] == "" || len(f.volumes) != 0 {
		t.Errorf("labels %v, volumes %v", c.req.Labels, f.volumes)
	}
	if len(c.req.Env) == 0 { // the password of the database
		t.Error("no variables")
	}
	if all, err := d.List(bg); err != nil || len(all) != 0 || f.containers[id] == nil {
		t.Errorf("%v %v: it counts as a version, or was removed while in use", all, err)
	}
	drop()
	drop()
	gone := slices.DeleteFunc(slices.Clone(f.calls), func(c string) bool { return !strings.HasPrefix(c, "DELETE /containers/") })
	if len(gone) != 1 || len(f.containers) != 0 || len(d.helpers) != 0 || !strings.Contains(f.queries["DELETE /containers/"+id], "v=1") {
		t.Errorf("%v, %q, %d left", gone, f.queries["DELETE /containers/"+id], len(f.containers))
	}

	f.startError = "no space left on device"
	if _, _, err := d.Sandbox(bg, s); err == nil || len(f.containers) != 0 {
		t.Errorf("%v, %d left", err, len(f.containers))
	}
	f.startError = ""

	// The panel ended in the middle of a trial: the next look takes the rest away, with its storage.
	id, _, err = d.Sandbox(bg, s)
	if err != nil {
		t.Fatal(err)
	}
	delete(d.helpers, id)
	f.containers[id].started = time.Now().Add(-time.Hour)
	if _, err := d.List(bg); err != nil || f.containers[id] != nil || !strings.Contains(f.queries["DELETE /containers/"+id], "v=1") {
		t.Errorf("%v, still there: %v", err, f.containers[id] != nil)
	}
}
