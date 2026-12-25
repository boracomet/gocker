package runtime

import (
	"maps"
	"testing"
)

// Ports besides the one an app answers at are published on this machine only, and nobody takes one for the other.
func TestMorePorts(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	f.images[appImage] = ownImage(panelOf(t, d), "app_1")
	s := dockerSpec()
	s.Open = []string{"22/tcp", "3000/udp", "3000/tcp"} // the last one is there anyway
	in, err := d.Start(bg, s)
	if err != nil {
		t.Fatal(err)
	}
	r := f.containers[in.ID].req
	if len(r.HostConfig.PortBindings) != 3 || len(r.ExposedPorts) != 3 || r.Labels[labelPorts] != "22/tcp,3000/udp" {
		t.Fatalf("%v %v", r.HostConfig.PortBindings, r.Labels)
	}
	for key, b := range r.HostConfig.PortBindings {
		if len(b) != 1 || b[0].HostIp != "127.0.0.1" || b[0].HostPort != "" {
			t.Errorf("%s is published on %v", key, b)
		}
	}

	var c container
	c.Config.Labels = labels{labelPorts: "22/tcp,3000/udp"}
	c.NetworkSettings.Ports = map[string][]struct{ HostIp, HostPort string }{
		"22/tcp": {{"127.0.0.1", "40022"}}, "3000/udp": {{"127.0.0.1", "41000"}}, "3000/tcp": {{"127.0.0.1", "43000"}},
	}
	for range 20 { // the order of a map is another one each time
		if in := c.instance(); in.Addr != "127.0.0.1:43000" || !maps.Equal(in.Ports, map[string]string{"22/tcp": "127.0.0.1:40022", "3000/udp": "127.0.0.1:41000"}) {
			t.Fatalf("%q %v", in.Addr, in.Ports)
		}
	}
	d.opts.Forward = func(addr string) string { return "far " + addr }
	if in := d.here(c.instance()); in.Addr != "far 127.0.0.1:43000" || !maps.Equal(in.Ports, map[string]string{"22/tcp": "far 127.0.0.1:40022"}) {
		t.Errorf("on another server: %q %v", in.Addr, in.Ports)
	}
	if in := (container{}).instance(); in.Ports != nil {
		t.Error("an app that needs none has none")
	}
}
