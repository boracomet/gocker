package runtime

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// oneApp is a store that knows apps by heart.
type oneApp struct {
	mu      sync.Mutex
	apps    map[string]core.App
	domains []core.Domain
}

func (o *oneApp) App(_ context.Context, id string) (core.App, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	a, ok := o.apps[id]
	if !ok {
		return a, core.ErrNotFound
	}
	return a, nil
}

func (o *oneApp) Domains(_ context.Context, id string) (out []core.Domain, _ error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, d := range o.domains {
		if d.AppID == id {
			out = append(out, d)
		}
	}
	return out, nil
}

func (o *oneApp) Openings(context.Context, string) ([]core.AppPort, error) { return nil, nil }
func (o *oneApp) Paths(context.Context, string) ([]core.Domain, error)     { return nil, nil }

func (o *oneApp) put(a core.App) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.apps[a.ID] = a
}

const shopFile = `
services:
  web:
    build:
      context: ./web
      args: {FLAVOUR: "${FLAVOUR}"}
    container_name: fixed-name
    ports: ["80:80"]
    environment:
      TRICKY: "${TRICKY}"
      PLAIN: "a$$b"
    volumes:
      - ./conf/page.html:/usr/share/nginx/html/page.html:ro
      - ./data:/data
      - store:/store
    depends_on:
      db: {condition: service_healthy}
      job: {condition: service_completed_successfully}
  db:
    image: busybox:1.37
    command: ["sh", "-c", "echo db is up; mkdir -p /www; echo from-db > /www/index.html; exec httpd -f -p 8000 -h /www"]
    healthcheck: {test: ["CMD", "wget", "-qO-", "http://127.0.0.1:8000/"], interval: 1s, retries: 30}
    expose: ["8000"]
    volumes: ["store:/store"]
  job:
    image: busybox:1.37
    command: ["sh", "-c", "cat /run/secrets/token > /store/token"]
    volumes: ["store:/store"]
    secrets: [token]
secrets:
  token: {environment: TOKEN}
volumes:
  store:
`

// TestRealCompose runs a project of several containers through its whole life on a real engine.
func TestRealCompose(t *testing.T) {
	if os.Getenv("GOCKER_DOCKER_TEST") != "1" {
		t.Skip("set GOCKER_DOCKER_TEST=1 to use the real engine of this machine")
	}
	d := NewDocker(DockerOptions{Dir: t.TempDir()})
	st := &oneApp{apps: map[string]core.App{}}
	c := NewCompose(ComposeOptions{Docker: d, Dir: t.TempDir(), Store: st})
	c.logLook = 200 * time.Millisecond
	if s := c.Status(bg); !s.Available {
		t.Fatalf("no engine: %+v", s)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	id := core.NewID("app")
	app := core.App{ID: id, Slug: "shop-" + strings.ToLower(id[4:12]), Driver: core.DriverCompose, Port: 80, Web: true, Compose: core.Compose{Service: "web"}}
	st.put(app)
	e, panel, err := d.connect(bg)
	must(err)
	var made []string
	t.Cleanup(func() {
		_ = c.Remove(bg, id)
		for _, a := range made {
			_ = c.RemoveArtifact(bg, a)
		}
		names, _ := c.StoredVolumes(bg, id)
		for _, n := range names {
			_ = c.RemoveVolume(bg, id, n)
		}
		_ = e.call(bg, "DELETE", "/networks/"+networkFor(panel), nil, nil, nil)
	})
	const tricky = `it's "quoted" $HOME ${X} #no \n back\`
	env := map[string]string{"TRICKY": tricky, "FLAVOUR": "vanilla", "TOKEN": "s3cret $1"}
	var vars []core.EnvVar
	for k, v := range env {
		vars = append(vars, core.EnvVar{Key: k, Value: v})
	}
	files := map[string]string{
		"compose.yaml": shopFile, "conf/page.html": "page one", "conf/old.txt": "x",
		"web/Dockerfile": "FROM nginx:1.29-alpine\nARG FLAVOUR\nRUN echo flavour-$FLAVOUR > /usr/share/nginx/html/index.html\n",
	}
	n := 0
	build := func(files map[string]string) (string, error) {
		n++
		var log bytes.Buffer
		a, err := c.Build(bg, core.BuildRequest{App: app, DeploymentID: "dep_" + strconv.Itoa(n), Number: n, Dir: writeFiles(t, t.TempDir(), files), Env: env}, &log)
		if err != nil {
			t.Logf("build %d: %v\n%s", n, err, log.String())
		} else {
			made = append(made, a)
		}
		return a, err
	}
	up := func(artifact string) core.Instance {
		t.Helper()
		var log bytes.Buffer
		in, err := c.StartLogged(bg, core.InstanceSpec{App: app, DeploymentID: "dep_x", Artifact: artifact, Env: vars}, &log)
		if err != nil {
			t.Fatalf("%v\n%s", err, log.String())
		}
		eventually(t, "the project runs", func() bool {
			all, err := c.List(bg)
			must(err)
			i := slices.IndexFunc(all, func(x core.Instance) bool { return x.ID == id })
			if i >= 0 {
				in = all[i]
			}
			return i >= 0 && in.Running
		})
		return in
	}
	page := func(in core.Instance, path, want string) {
		t.Helper()
		eventually(t, path+" shows "+want, func() bool { _, body := get(t, "http://"+in.Addr+path); return strings.Contains(body, want) })
	}
	containers := func() map[string]string {
		t.Helper()
		all, err := c.parts(bg, e, panel, id)
		must(err)
		out := map[string]string{}
		for _, x := range all {
			out[x.service()] = x.ID
		}
		return out
	}
	inside := func(service string, cmd ...string) string {
		t.Helper()
		var out bytes.Buffer
		code, err := c.Exec(bg, id+"/"+service, core.ExecSpec{Cmd: cmd, Stdout: &out, Stderr: &out})
		must(err)
		if code != 0 {
			t.Fatalf("%v ended with %d: %s", cmd, code, out.String())
		}
		return out.String()
	}

	first, err := build(files)
	must(err)
	in := up(first)
	if in.ID != id || in.AppID != id || in.Ports["web:80"] != in.Addr || !strings.HasPrefix(in.Addr, "127.0.0.1:") {
		t.Errorf("instance %+v", in)
	}
	page(in, "/", "flavour-vanilla")
	page(in, "/page.html", "page one")
	if got := inside("web", "printenv", "TRICKY", "PLAIN"); got != tricky+"\na$b\n" {
		t.Errorf("variables arrive as %q", got)
	}
	if got := inside("web", "cat", "/store/token"); got != "s3cret $1" {
		t.Errorf("the secret arrived as %q", got)
	}
	inside("web", "sh", "-c", "echo mine > /data/kept; echo mine > /store/kept")
	for service, want := range map[string]string{"": "/usr/share/nginx/html/index.html=flavour-vanilla\n", "db": "/www/index.html=from-db\n"} {
		part, err := c.Part(bg, id, service)
		must(err)
		if !slices.Equal(part.Kept, []string{"/store"}) {
			t.Errorf("%q keeps %q", service, part.Kept)
		}
		list, _, err := c.Files(bg, part.ID, "/store")
		must(err)
		if !slices.ContainsFunc(list, func(f core.File) bool { return f.Name == "kept" && f.Kind == core.FileFile && f.Size == 5 }) {
			t.Errorf("%q shows %+v", service, list)
		}
		name, content, _ := strings.Cut(want, "=")
		_, r, err := c.ReadFile(bg, part.ID, name)
		must(err)
		if got, err := io.ReadAll(r); err != nil || string(got) != content {
			t.Errorf("%s of %q: %q, %v", name, service, got, err)
		}
		r.Close()
	}
	if _, err := c.Part(bg, id, "nobody"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("a service that is not there: %v", err)
	}
	if got := inside("web", "wget", "-qO-", "http://db:8000/"); !strings.Contains(got, "from-db") {
		t.Errorf("one service reads %q from the other", got)
	}
	parts, err := c.Parts(bg, id)
	must(err)
	states := map[string]string{}
	for _, p := range parts {
		states[p.Service] = p.State
	}
	if states["web"] != "running" || states["db"] != "running" || states["job"] != "done" {
		t.Errorf("states %v", states)
	}
	for service, cid := range containers() {
		x, err := e.inspect(bg, cid)
		must(err)
		for port, bound := range x.NetworkSettings.Ports {
			for _, b := range bound {
				if b.HostIp != "127.0.0.1" {
					t.Errorf("%s: port %s is open on %q", service, port, b.HostIp)
				}
			}
		}
	}
	if all, err := d.List(bg); err != nil || slices.ContainsFunc(all, func(x core.Instance) bool { return x.AppID == id }) {
		t.Errorf("the other driver takes the containers for its own: %v %v", all, err)
	}
	s, err := c.Stats(bg, id)
	must(err)
	if s.MemoryBytes == 0 {
		t.Errorf("stats %+v", s)
	}
	logs, err := c.Logs(bg, id, core.LogOptions{Tail: 100})
	must(err)
	text, _ := io.ReadAll(logs)
	logs.Close()
	if !strings.Contains(string(text), "db  | db is up") || !strings.Contains(string(text), "web | ") {
		t.Errorf("log:\n%s", text)
	}
	follow, err := c.Logs(bg, id+"/web", core.LogOptions{Tail: 1, Follow: true})
	must(err)
	defer follow.Close()

	// A new version: one file differs, so only the service that sees it is replaced. Data stays.
	before := containers()
	files["conf/page.html"], files["conf/new.txt"] = "page two", "y"
	delete(files, "conf/old.txt")
	second, err := build(files)
	must(err)
	in = up(second)
	page(in, "/page.html", "page two")
	after := containers()
	if after["db"] != before["db"] || after["web"] == before["web"] {
		t.Errorf("before %v, after %v", before, after)
	}
	if got := inside("web", "cat", "/data/kept", "/store/kept"); got != "mine\nmine\n" {
		t.Errorf("data after an update: %q", got)
	}
	found := make(chan bool, 1)
	go func() {
		var got strings.Builder
		buf := make([]byte, 4096)
		for {
			n, err := follow.Read(buf)
			got.Write(buf[:n])
			if strings.Contains(got.String(), "after-the-update") {
				found <- true
				return
			}
			if err != nil {
				found <- false
				return
			}
		}
	}()
	inside("web", "sh", "-c", "echo after-the-update > /proc/1/fd/1")
	select {
	case ok := <-found:
		if !ok {
			t.Error("the open log ended")
		}
	case <-time.After(20 * time.Second):
		t.Error("the open log does not show the new container")
	}
	r, err := c.ReadVolume(bg, id, "compose-files")
	must(err)
	if got := listTar(t, r); !slices.Contains(got, "data/kept=mine\n") || slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "conf/old.txt") }) || !slices.Contains(got, "conf/new.txt=y") {
		t.Errorf("the project's folder holds %q", got)
	}
	r.Close()

	// Unchanged means untouched.
	before = after
	in = up(second)
	if after = containers(); after["web"] != before["web"] || after["db"] != before["db"] {
		t.Errorf("the same version replaced containers: %v, %v", before, after)
	}
	// Back to the first one.
	in = up(first)
	page(in, "/page.html", "page one")

	// A name for another service needs its port.
	st.mu.Lock()
	st.domains = []core.Domain{{AppID: id, Service: "db", Port: 8000}}
	st.mu.Unlock()
	in = up(first)
	if addr := in.Ports["db:8000"]; addr == "" {
		t.Errorf("no address for the other service: %+v", in)
	} else if _, body := get(t, "http://"+addr+"/"); !strings.Contains(body, "from-db") {
		t.Errorf("the other service says %q", body)
	}
	var out bytes.Buffer
	probe, err := exec.Command("docker", "run", "--rm", "--network", networkFor(panel), "busybox:1.37", "wget", "-qO-", "http://"+core.InsideName(id, "db")+":8000/").CombinedOutput()
	if err != nil || !strings.Contains(string(probe), "from-db") {
		t.Errorf("from another app: %v %s", err, probe)
	}

	// Its project is kept apart and shared again, while it runs.
	begun := in.StartedAt
	for _, room := range []string{"prj_test", ""} {
		moved := app
		moved.Room = room
		must(c.Rehouse(bg, core.InstanceSpec{App: moved}))
		now, err := c.List(bg)
		must(err)
		if len(now) != 1 || !slices.Equal(now[0].Rooms, []string{room}) || now[0].StartedAt != begun {
			t.Fatalf("in the room %q: %+v, begun %d", room, now, begun)
		}
		in = now[0]
		page(in, "/page.html", "page one")
		for _, from := range []string{"prj_test", ""} {
			probe, _ := exec.Command("docker", "run", "--rm", "--network", networkIn(panel, from), "busybox:1.37", "wget", "-T", "3", "-qO-", "http://"+core.InsideName(id, "db")+":8000/").CombinedOutput()
			if got := strings.Contains(string(probe), "from-db"); got != (from == room) {
				t.Errorf("in the room %q, reached from %q: %v %s", room, from, got, probe)
			}
		}
	}
	d.asked = map[string]time.Time{}
	must(d.TidyRooms(bg))
	if left, err := e.roomsOf(bg, panel); err != nil || len(left) != 0 {
		t.Errorf("networks left: %v %v", left, err)
	}

	must(c.Stop(bg, id, time.Second))
	all, err := c.List(bg)
	must(err)
	if len(all) != 1 || all[0].Running {
		t.Errorf("after stopping: %+v", all)
	}
	in, err = c.StartExisting(bg, id)
	must(err)
	page(in, "/page.html", "page one")

	// What reaches out stops before anything is touched.
	for what, raw := range map[string]string{
		"socket":     "services: {web: {image: busybox, volumes: ['/var/run/docker.sock:/s']}}",
		"privileged": "services: {web: {image: busybox, privileged: true}}",
		"root":       "services: {web: {image: busybox, volumes: ['/:/host']}}",
		"parent":     "services: {web: {image: busybox, volumes: ['../..:/host']}}",
		"host":       "services: {web: {image: busybox, network_mode: host}}",
		"volume":     "services: {web: {image: busybox, volumes: ['root:/x']}}\nvolumes: {root: {driver_opts: {type: none, o: bind, device: /}}}",
		"env file":   "services: {web: {image: busybox, env_file: ['" + writeFiles(t, t.TempDir(), map[string]string{"secret.env": "A=1\n"}) + "/secret.env']}}", // it exists, but only on the machine
		"include":    "include: [/etc/passwd]\nservices: {web: {image: busybox}}",
	} {
		_, err := build(map[string]string{"compose.yaml": raw})
		var known *core.Error
		if !errors.As(err, &known) || (known.Code != "compose_reaches_out" && known.Code != "compose_refused") {
			t.Errorf("%s: %v", what, err)
		}
	}
	_, err = build(map[string]string{"compose.yaml": "services: {other: {image: busybox}}"})
	wantCode(t, err, "no_service")
	_, err = build(map[string]string{"compose.yaml": "services: {web: {image: 'gocker/other:1'}}"})
	wantCode(t, err, "image_reserved")
	// The container puts a link where a folder belongs.
	inside("web", "sh", "-c", "rm -rf /data/sub; ln -s /etc /data/sub")
	linked, err := build(map[string]string{"compose.yaml": "services: {web: {image: 'nginx:1.29-alpine', volumes: ['./data/sub:/x:ro']}}"})
	must(err)
	_, err = c.StartLogged(bg, core.InstanceSpec{App: app, DeploymentID: "dep_x", Artifact: linked, Env: vars}, &out)
	var known *core.Error
	if !errors.As(err, &known) || (known.Code != "compose_link" && known.Code != "compose_reaches_out") {
		t.Errorf("a link out of the project: %v\n%s", err, out.String())
	}
	page(in, "/page.html", "page")

	must(c.Remove(bg, id))
	if left := containers(); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	if nets, _ := exec.Command("docker", "network", "ls", "-q", "--filter", "label="+labelProject+"="+projectName(app)).Output(); len(nets) != 0 {
		t.Errorf("networks left behind: %s", nets)
	}
	must(c.RemoveArtifact(bg, second))
	if _, err := os.Stat(filepath.Join(c.o.Dir, id, "dep_2.tar.gz")); !os.IsNotExist(err) {
		t.Errorf("the stored version is still there: %v", err)
	}
}

// TestRealAdopt takes over a project that somebody started by hand.
func TestRealAdopt(t *testing.T) {
	if os.Getenv("GOCKER_DOCKER_TEST") != "1" {
		t.Skip("set GOCKER_DOCKER_TEST=1 to use the real engine of this machine")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	name := "old-" + strings.ToLower(core.NewSecret(6))
	writeFiles(t, dir, map[string]string{
		"docker-compose.yml": "services:\n  web:\n    image: nginx:1.29-alpine\n    container_name: " + name + "-box\n    ports: ['127.0.0.1:0:80']\n    env_file: [.env]\n    environment: {SAYS: \"${WORD}\"}\n    volumes: ['./page:/usr/share/nginx/html:ro', 'keep:/keep']\nvolumes: {keep: {}}\n",
		".env":               "WORD=hello\nOTHER=file\n", "page/index.html": "old project",
	})
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("docker", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("docker %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("compose", "-p", name, "up", "-d")
	t.Cleanup(func() { run("compose", "-p", name, "down", "-v") })
	run("exec", name+"-box", "sh", "-c", "echo data > /keep/file")

	d := NewDocker(DockerOptions{Dir: t.TempDir()})
	e, panel, err := d.connect(bg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // after the project is gone
		if err := e.call(bg, "DELETE", "/networks/"+networkFor(panel), nil, nil, nil); err != nil && !hasStatus(err, 404) {
			t.Errorf("the network stays: %v", err)
		}
	})
	t.Cleanup(func() { run("compose", "-p", name, "down", "-v") })
	st := &oneApp{apps: map[string]core.App{}}
	c := NewCompose(ComposeOptions{Docker: d, Dir: t.TempDir(), Store: st})
	list, err := c.Found(bg)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list, func(p FoundProject) bool { return p.Project == name })
	if i < 0 || list[i].Service != "web" || list[i].Port != 80 || list[i].Folder != dir {
		t.Fatalf("found %+v", list)
	}
	folder, text, err := c.Adopt(bg, name)
	if err != nil || folder != dir || !strings.Contains(text, "${WORD}") {
		t.Fatalf("%q %q %v", folder, text, err)
	}
	id := core.NewID("app")
	app := core.App{ID: id, Slug: "old-" + strings.ToLower(id[4:12]), Driver: core.DriverCompose, Port: 80, Web: true,
		Compose: core.Compose{Service: "web", Trusted: true, Project: name, Folder: folder}}
	st.put(app)
	var log bytes.Buffer
	env := map[string]string{"OTHER": "panel"}
	artifact, err := c.Build(bg, core.BuildRequest{App: app, DeploymentID: "dep_1", Number: 1, Dir: writeFiles(t, t.TempDir(), map[string]string{"compose.yaml": text}), Env: env}, &log)
	if err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	in, err := c.StartLogged(bg, core.InstanceSpec{App: app, DeploymentID: "dep_1", Artifact: artifact, Env: []core.EnvVar{{Key: "OTHER", Value: "panel"}}}, &log)
	if err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	t.Logf("it is at %q, the engine says %q", in.Addr, run("port", name+"-box"))
	eventually(t, "it answers", func() bool { _, body := get(t, "http://"+in.Addr); return strings.Contains(body, "old project") })
	if got := run("exec", name+"-box", "sh", "-c", "echo $SAYS $OTHER; cat /keep/file"); got != "hello panel\ndata\n" {
		t.Errorf("inside: %q", got)
	}
	if names, err := c.StoredVolumes(bg, id); err != nil || !slices.Equal(names, []string{"keep"}) {
		t.Errorf("storage: %v %v", names, err)
	}
	r, err := c.ReadVolume(bg, id, "keep")
	if err != nil {
		t.Fatal(err)
	}
	if got := listTar(t, r); !slices.Contains(got, "file=data\n") {
		t.Errorf("storage holds %q", got)
	}
	r.Close()
	if raw, _ := os.ReadFile(filepath.Join(dir, ".env")); string(raw) != "WORD=hello\nOTHER=file\n" {
		t.Errorf("its own file was changed: %q", raw)
	}
	if again, _ := c.Found(bg); slices.ContainsFunc(again, func(p FoundProject) bool { return p.Project == name }) {
		t.Error("it is offered a second time")
	}
	// Forgetting it leaves everything as it is.
	if err := c.Remove(bg, id); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveArtifact(bg, artifact); err != nil {
		t.Fatal(err)
	}
	at := strings.TrimSpace(run("port", name+"-box", "80")) // another one than before, because the file asks for any
	if code, _ := get(t, "http://"+at); code != http.StatusOK {
		t.Errorf("after forgetting it answers with %d at %q", code, at)
	}
}
