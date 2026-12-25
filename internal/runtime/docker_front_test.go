package runtime

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

// frontNames lists the fronts there, "+" behind those that run.
func (f *fakeEngine) frontNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.containers {
		name := c.name + " " + c.image
		if c.running {
			name += " +"
		}
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func TestRenewFront(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	name := frontName(panelOf(t, d))
	code := 0
	f.exec = func(_ string, r execRequest, in io.Reader, _ io.Writer) int {
		if strings.Contains(r.Cmd[2], "head -c") {
			_, _ = io.CopyN(io.Discard, in, 2)
			return 0
		}
		return code
	}
	want := func(what string, names ...string) {
		t.Helper()
		if got := f.frontNames(); !slices.Equal(got, names) {
			t.Errorf("%s: %q, want %q", what, got, names)
		}
	}
	if changed, err := d.RenewFront(bg); changed || err != nil {
		t.Errorf("without a front there is nothing to do: %v %v", changed, err)
	}
	f.pullStream, f.pullID = `{"status":"ok"}`, "sha256:old"
	if err := d.Front(bg, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	want("the first one", name+" sha256:old +")
	f.mu.Lock()
	f.images["sha256:old"] = &image{ID: "sha256:old"}
	f.mu.Unlock()
	if changed, err := d.RenewFront(bg); changed || err != nil {
		t.Errorf("there is no newer one: %v %v", changed, err)
	}
	if s, err := d.FrontState(bg); err != nil || !s.Running || s.Start == "" {
		t.Errorf("%+v %v", s, err)
	}

	// The newer one does not answer: the old one goes on, with its volumes.
	f.pullID, code = "sha256:new", 1
	if changed, err := d.RenewFront(bg); changed || err == nil {
		t.Errorf("it did not start: %v %v", changed, err)
	}
	want("back", name+" sha256:old +")
	if f.did("DELETE /volumes/") {
		t.Error("certificates are precious")
	}

	// Somebody removes the server at that moment: he waits, otherwise the newer one would stay there for good.
	code = 0
	f.exec = func(string, execRequest, io.Reader, io.Writer) int {
		ctx, cancel := context.WithTimeout(bg, 10*time.Millisecond)
		defer cancel()
		if err := d.RemoveFront(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("two at once: %v", err)
		}
		return 0
	}
	if changed, err := d.RenewFront(bg); !changed || err != nil {
		t.Errorf("%v %v", changed, err)
	}
	want("the newer one", name+" sha256:new +")
	if !f.did("DELETE /images/sha256:old") {
		t.Error("the old image fills the disk")
	}
	for _, c := range f.containers {
		var mounts []string
		for _, m := range c.req.HostConfig.Mounts {
			mounts = append(mounts, m.Source+":"+m.Target)
		}
		if slices.Sort(mounts); !slices.Equal(mounts, []string{name + "-config:/config", name + "-data:/data"}) {
			t.Errorf("certificates are kept in %v", mounts)
		}
	}
}

// The panel stopped while it changed to a newer front.
func TestRenewFrontCutOff(t *testing.T) {
	for _, x := range []struct {
		what     string
		next     string // the newer one: "", "made", "runs"
		survives string
	}{{"before the newer one was made", "", "old"}, {"before it started", "made", "old"}, {"before the old one was removed", "runs", "new"}} {
		f := newFakeEngine(t)
		d := f.driver(t.TempDir())
		panel := panelOf(t, d)
		name := frontName(panel)
		f.networks[networkFor(panel)] = true
		f.exec = func(_ string, _ execRequest, in io.Reader, _ io.Writer) int {
			_, _ = io.CopyN(io.Discard, in, 2)
			return 0
		}
		f.mu.Lock()
		f.containers[f.addLocked(createRequest{Labels: panelLabels(panel, labels{labelFront: "true"})}, name+frontAside)].image = "old"
		if x.next != "" {
			c := f.containers[f.addLocked(createRequest{Labels: panelLabels(panel, labels{labelFront: "true"})}, name)]
			c.image, c.running = "new", x.next == "runs"
		}
		f.mu.Unlock()
		if err := d.Front(bg, []byte("{}")); err != nil {
			t.Errorf("%s: %v", x.what, err)
		}
		if got := f.frontNames(); !slices.Equal(got, []string{name + " " + x.survives + " +"}) {
			t.Errorf("%s: %q", x.what, got)
		}
	}
}
