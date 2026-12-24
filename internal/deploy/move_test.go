package deploy

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/runtime"
)

// farDriver is a fakeDriver with storage and images that can travel.
type farDriver struct {
	*fakeDriver
	machine runtime.Machine
	vmu     sync.Mutex
	volumes map[string]map[string]string // app/volume → file → content
	spoil   func(file, content string) string
	failing error // of WriteVolume
	offline bool  // it cannot pull a version by its content
}

func newFar(good, id string) *farDriver {
	return &farDriver{fakeDriver: newFakeDriver(good), machine: runtime.Machine{ID: id, Platform: "linux/amd64"}, volumes: map[string]map[string]string{}}
}

func (f *farDriver) Machine(context.Context) (runtime.Machine, error) { return f.machine, nil }
func (f *farDriver) StoredVolumes(_ context.Context, app string) (out []string, _ error) {
	f.vmu.Lock()
	defer f.vmu.Unlock()
	for k := range f.volumes {
		if name, ok := strings.CutPrefix(k, app+"/"); ok {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}
func (f *farDriver) Pull(ctx context.Context, image string, log io.Writer) (string, error) {
	if !strings.HasSuffix(image, "@pinned") {
		return f.fakeDriver.Pull(ctx, image, log)
	}
	if f.offline {
		return "", errors.New("no way to the internet")
	}
	f.with(func() { f.note("pull"); f.artifacts[image] = true })
	return image, nil
}
func (f *farDriver) HasImage(_ context.Context, a string) (has bool, err error) {
	f.with(func() {
		if has = f.artifacts[a]; f.down {
			err = errDown
		}
	})
	return has, err
}
func (f *farDriver) SaveImage(_ context.Context, a string) (io.ReadCloser, error) {
	f.with(func() { f.note("save %s", a) })
	return io.NopCloser(strings.NewReader("image " + a)), nil
}
func (f *farDriver) LoadImage(_ context.Context, a string, r io.Reader) error {
	raw, err := io.ReadAll(r)
	if err != nil || string(raw) != "image "+a {
		return errors.New("not the image")
	}
	f.with(func() { f.note("load %s", a); f.artifacts[a] = true })
	return nil
}
func (f *farDriver) ReadVolume(_ context.Context, app, name string) (io.ReadCloser, error) {
	f.vmu.Lock()
	defer f.vmu.Unlock()
	files, ok := f.volumes[app+"/"+name]
	if !ok {
		return nil, core.ErrNotFound
	}
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, n := range slices.Sorted(maps.Keys(files)) {
		_ = w.WriteHeader(&tar.Header{Name: "./" + n, Mode: 0o600, Uid: 70, Size: int64(len(files[n])), Typeflag: tar.TypeReg})
		_, _ = io.WriteString(w, files[n])
	}
	_ = w.Close()
	return io.NopCloser(&buf), nil
}
func (f *farDriver) WriteVolume(_ context.Context, app, name string, r io.Reader) error {
	f.vmu.Lock()
	defer f.vmu.Unlock()
	files := map[string]string{}
	f.volumes[app+"/"+name] = files
	if f.failing != nil {
		return f.failing
	}
	for in := tar.NewReader(r); ; {
		h, err := in.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		raw, err := io.ReadAll(in)
		if err != nil {
			return err
		}
		files[strings.TrimPrefix(h.Name, "./")] = string(raw)
		if f.spoil != nil {
			files[strings.TrimPrefix(h.Name, "./")] = f.spoil(h.Name, string(raw))
		}
	}
}
func (f *farDriver) RemoveVolume(ctx context.Context, app, name string) error {
	f.vmu.Lock()
	delete(f.volumes, app+"/"+name)
	f.vmu.Unlock()
	return f.fakeDriver.RemoveVolume(ctx, app, name)
}

// fakeFronts is one server, srv_far, which receives its visitors itself.
type fakeFronts struct {
	mu     sync.Mutex
	routes map[string][]core.Route
}

func (f *fakeFronts) Direct(id string) bool     { return id == "srv_far" }
func (f *fakeFronts) Addresses(string) []string { return []string{"203.0.113.99"} }
func (f *fakeFronts) Name(id string) string     { return map[string]string{"srv_far": "Far"}[id] }
func (f *fakeFronts) Apply(m map[string][]core.Route) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes = m
}
func (f *fakeFronts) of(id string) []core.Route {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.routes[id]
}

// twoMachines is a bench with a server beside the panel's machine.
func twoMachines(t *testing.T) (b *bench, here, there *farDriver, fronts *fakeFronts) {
	t.Helper()
	b = newBench(t)
	here, there, fronts = newFar(b.good, "here"), newFar(b.good, "there"), &fakeFronts{}
	b.drv = here.fakeDriver
	b.o.Drivers.Set(core.DriverDocker, here)
	b.o.Drivers.Set(core.Place(core.DriverDocker, "srv_far"), there)
	b.o.Fronts = fronts
	_, err := b.st.DB.Exec(`INSERT INTO servers (id, name, host, port, username, host_key, created_at) VALUES ('srv_far', 'Far', '203.0.113.99', 22, 'root', 'k', 1)`)
	b.must(err)
	return b, here, there, fronts
}

func (b *bench) move(appID, server string) core.Deployment {
	b.t.Helper()
	d, err := b.Move(context.Background(), appID, server, "user_1")
	b.must(err)
	return b.wait(d.ID)
}

func TestMoveWithData(t *testing.T) {
	b, here, there, fronts := twoMachines(t)
	ctx := context.Background()
	app := b.addApp(nil, nil, []core.Volume{{Name: "data", Path: "/data"}})
	here.volumes[app.ID+"/data"] = map[string]string{"a.db": "all the posts", "sub/b": ""}
	here.volumes[app.ID+"/image-cache"] = map[string]string{"c": "asked for by the image"}
	there.with(func() { // long enough to be cut to what a container answers to
		there.behave = func(_ core.InstanceSpec, i *core.Instance) error {
			i.ID, i.Addr = "0123456789abcdef", b.good
			return nil
		}
	})
	_, err := b.st.DB.Exec(`INSERT INTO domains (id, app_id, host, https, created_at) VALUES ('dom_1', ?, 'blog.example.com', ?, 1)`, app.ID, true)
	b.must(err)
	first := b.live(app.ID)

	d := b.move(app.ID, "srv_far")
	if d.Status != core.DeployLive || d.ServerID != "srv_far" || d.Trigger != core.TriggerMove {
		t.Fatalf("%+v", d)
	}
	for _, v := range []string{"/data", "/image-cache"} {
		if !maps.Equal(here.volumes[app.ID+v], there.volumes[app.ID+v]) {
			t.Errorf("%s: %v", v, there.volumes[app.ID+v])
		}
	}
	a, err := b.st.App(ctx, app.ID)
	b.must(err)
	if a.ServerID != "srv_far" || a.CurrentID != d.ID || len(here.ids()) != 0 || !strings.Contains(here.history(), "stop") {
		t.Errorf("%+v, here %v: %s", a, here.ids(), here.history())
	}
	// Its visitors go to the server, and to the container by its name there.
	r := fronts.of("srv_far")
	if len(r) != 1 || r[0].Inside != "0123456789ab:80" || len(r[0].Hosts) != 1 || r[0].Hosts[0].Host != "blog.example.com" || slices.Contains(b.router.hosts(app.ID), "blog.example.com:true") {
		t.Errorf("%+v, here %v", r, b.router.hosts(app.ID))
	}
	left, err := b.leftBehind(ctx, app.ID)
	b.must(err)
	if len(left) != 1 || left[0].ServerID != "" {
		t.Errorf("left: %+v", left)
	}
	if _, err := b.Rollback(ctx, app.ID, first.ID, "user_1"); err == nil {
		t.Error("a version from the other machine can be rolled back to")
	}
	if _, err := b.Move(ctx, app.ID, "srv_far", ""); !errors.Is(err, errAlreadyThere) {
		t.Error(err)
	}

	// And back, over the data that stayed there.
	there.volumes[app.ID+"/data"]["a.db"] = "one more post"
	if d = b.move(app.ID, ""); d.Status != core.DeployLive || here.volumes[app.ID+"/data"]["a.db"] != "one more post" {
		t.Errorf("%+v %v", d, here.volumes)
	}
	if left, _ = b.leftBehind(ctx, app.ID); len(left) != 1 || left[0].ServerID != "srv_far" {
		t.Errorf("left: %+v", left)
	}
}

func TestMoveThatFails(t *testing.T) {
	for name, c := range map[string]struct {
		breaks func(b *bench, here, there *farDriver)
		code   string
		keeps  bool // what lay on the new machine before is still there
	}{
		"a copy that differs": {func(_ *bench, _, there *farDriver) {
			there.spoil = func(_, s string) string { return strings.ToUpper(s) }
		}, "copy_differs", false},
		"a full disk": {func(_ *bench, _, there *farDriver) { there.failing = errors.New("no space left on device") }, "copy_failed", false},
		"an app that does not start there": {func(b *bench, _, there *farDriver) {
			there.with(func() {
				there.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = b.bad; return nil }
			})
		}, "", false},
		"the same machine": {func(_ *bench, here, there *farDriver) { there.machine = here.machine }, "same_machine", true},
		"an app that cannot be stopped": {func(_ *bench, here, _ *farDriver) {
			here.with(func() {
				here.trouble = func(_ context.Context, op, _ string) error {
					if op == "stop" {
						return errDown
					}
					return nil
				}
			})
		}, "stop_failed", true},
	} {
		t.Run(name, func(t *testing.T) {
			b, here, there, _ := twoMachines(t)
			app := b.addApp(nil, nil, []core.Volume{{Name: "data", Path: "/data"}})
			mine, old := map[string]string{"a.db": "all the posts"}, map[string]string{"a.db": "from long ago"}
			here.volumes[app.ID+"/data"], there.volumes[app.ID+"/data"] = mine, old
			b.live(app.ID)
			c.breaks(b, here, there)
			d := b.move(app.ID, "srv_far")
			if d.Status != core.DeployFailed || (c.code != "" && d.Error.EN == "") {
				t.Fatalf("%+v", d)
			}
			a, err := b.st.App(context.Background(), app.ID)
			b.must(err)
			if a.ServerID != "" || here.volumes[app.ID+"/data"]["a.db"] != "all the posts" || b.router.target(app.ID) == "" {
				t.Errorf("the app is not where it was: %+v, %v, target %q", a, here.volumes, b.router.target(app.ID))
			}
			if state, _ := b.state(app.ID); state != "running" {
				t.Errorf("it is %s", state)
			}
			if _, kept := there.volumes[app.ID+"/data"]; kept != c.keeps || len(there.ids()) != 0 {
				t.Errorf("on the new machine: %v, %v", there.volumes, there.ids())
			}
		})
	}
}

func TestMoveBuiltApp(t *testing.T) {
	b, here, there, _ := twoMachines(t)
	app := b.addGitApp("one")
	first := b.live(app.ID)
	if d := b.move(app.ID, "srv_far"); d.Status != core.DeployLive || d.Artifact != first.Artifact || !strings.Contains(there.history(), "load "+first.Artifact) || strings.Contains(there.history(), "build") {
		t.Fatalf("%+v: %s", d, there.history())
	}
	if strings.Contains(here.history(), "volume") {
		t.Error("an app without data had its storage touched")
	}
	// Another processor needs another program.
	here.machine.Platform = "linux/arm64"
	if d := b.move(app.ID, ""); d.Status != core.DeployLive || strings.Count(here.history(), "build") != 2 {
		t.Fatalf("%+v: %s", d, here.history())
	}
	if err := b.checkPlace(core.DriverProcess, "srv_far"); !errors.Is(err, errOnlyContainers) {
		t.Error(err)
	}
	if err := b.checkPlace(core.DriverDocker, "srv_gone"); !errors.Is(err, errNoServer) {
		t.Error(err)
	}
}
