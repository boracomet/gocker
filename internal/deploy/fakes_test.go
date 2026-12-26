package deploy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/events"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

// fakeDriver keeps instances in memory and writes down what it was asked to do.
type fakeDriver struct {
	mu        sync.Mutex
	loose     bool // it does not keep apps apart, like Docker Desktop
	full      bool // it has no address for one more network
	tidied    int  // how often networks were tidied
	inst      map[string]*core.Instance
	specs     map[string]core.InstanceSpec
	calls     []string
	n         int
	lists     int
	down      bool
	behave    func(s core.InstanceSpec, i *core.Instance) error // how a new instance turns out
	onExist   func(i *core.Instance) error                      // the same for one that is started again
	build     func(ctx context.Context, r core.BuildRequest, log io.Writer) (string, error)
	artifacts map[string]bool
	content   string // the digest that a download brings, "" for the usual one
	renamed   string // one more digest that the next download brings for the same content
	digests   []string
	logs      string
	wrote     map[string]string                              // what single instances wrote, with the time of every line
	read      string                                         // the instance whose output was asked for last
	asked     core.LogOptions                                // for the last log
	whole     map[string]bool                                // instances whose log was read from the beginning
	graces    map[string]time.Duration                       // how long each stopped instance was given
	trouble   func(ctx context.Context, op, id string) error // what goes wrong before a request is carried out
	first     func(ctx context.Context, s core.InstanceSpec, cmd string, out io.Writer) (int, error)
}

// hang is an engine that takes a request and never answers.
func hang(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

func (f *fakeDriver) before(ctx context.Context, op, id string) error {
	f.mu.Lock()
	t := f.trouble
	f.mu.Unlock()
	if t == nil {
		return nil
	}
	return t(ctx, op, id)
}

func newFakeDriver(good string) *fakeDriver {
	return &fakeDriver{
		inst: map[string]*core.Instance{}, specs: map[string]core.InstanceSpec{}, artifacts: map[string]bool{}, graces: map[string]time.Duration{},
		behave: func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = good; return nil },
	}
}

var errDown = errors.New("cannot connect to the engine")

func (f *fakeDriver) note(format string, a ...any) {
	f.calls = append(f.calls, fmt.Sprintf(format, a...))
}

func (f *fakeDriver) Name() string { return "docker" }
func (f *fakeDriver) Status(context.Context) core.DriverStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return core.DriverStatus{Problem: core.T("Docker is not running.", "Docker çalışmıyor."), Fix: core.T("Start Docker.", "Docker'ı başlatın.")}
	}
	return core.DriverStatus{Available: true}
}
func (f *fakeDriver) Build(ctx context.Context, r core.BuildRequest, log io.Writer) (string, error) {
	f.mu.Lock()
	b := f.build
	f.note("build")
	f.mu.Unlock()
	a := fmt.Sprintf("img:%s-%d", r.App.ID, r.Number)
	if b != nil {
		var err error
		if a, err = b(ctx, r, log); err != nil {
			return "", err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.artifacts[a] = true
	return a, nil
}
func (f *fakeDriver) Pull(_ context.Context, image string, _ io.Writer) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("pull")
	image += "@" + cmp.Or(f.content, "pinned")
	if f.renamed != "" {
		f.digests = append(f.digests, f.renamed)
	}
	f.artifacts[image] = true
	return image, nil
}
func (f *fakeDriver) Digests(_ context.Context, artifact string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, digest, ok := strings.Cut(artifact, "@")
	if !ok {
		return nil, nil
	}
	return append([]string{digest, "another"}, f.digests...), nil // Podman knows two for one image
}
func (f *fakeDriver) Start(_ context.Context, s core.InstanceSpec) (core.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	i := &core.Instance{ID: fmt.Sprintf("i%d", f.n), AppID: s.App.ID, DeploymentID: s.DeploymentID, Running: true, Rooms: []string{core.RoomOf(s.App.Room, s.Apart)}}
	f.note("start %s", i.ID)
	if err := f.behave(s, i); err != nil {
		return core.Instance{}, err
	}
	f.inst[i.ID], f.specs[i.ID] = i, s
	return *i, nil
}
func (f *fakeDriver) Prepare(ctx context.Context, s core.InstanceSpec, cmd string, out io.Writer) (int, error) {
	f.mu.Lock()
	f.note("first %s", cmd)
	do := f.first
	f.mu.Unlock()
	if do == nil {
		return 0, nil
	}
	return do(ctx, s, cmd, out)
}
func (f *fakeDriver) Stop(ctx context.Context, id string, grace time.Duration) error {
	if err := f.before(ctx, "stop", id); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.inst[id]
	if f.down || i == nil {
		return errors.New("stop: no such instance")
	}
	f.note("stop %s", id)
	i.Running, f.graces[id] = false, grace
	return nil
}
func (f *fakeDriver) StartExisting(ctx context.Context, id string) (core.Instance, error) {
	if err := f.before(ctx, "again", id); err != nil {
		return core.Instance{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.inst[id]
	if f.down || i == nil {
		return core.Instance{}, errors.New("start: no such instance")
	}
	f.note("again %s", id)
	i.Running = true
	if f.onExist != nil {
		if err := f.onExist(i); err != nil {
			return core.Instance{}, err
		}
	}
	return *i, nil
}
func (f *fakeDriver) Remove(ctx context.Context, id string) error {
	if err := f.before(ctx, "remove", id); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return errDown
	}
	f.note("remove %s", id)
	delete(f.inst, id)
	return nil
}
func (f *fakeDriver) List(ctx context.Context) ([]core.Instance, error) {
	if err := f.before(ctx, "list", ""); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	if f.down {
		return nil, errDown
	}
	var out []core.Instance
	for _, id := range slices.Sorted(maps.Keys(f.inst)) { // always in the same order
		out = append(out, *f.inst[id])
	}
	return out, nil
}
func (f *fakeDriver) Logs(ctx context.Context, id string, o core.LogOptions) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked, f.read = o, id
	if o.Tail == fromStart {
		if f.whole == nil {
			f.whole = map[string]bool{}
		}
		f.whole[id] = true
	}
	if f.inst[id] == nil {
		return nil, core.ErrNotFound
	}
	if o.Stamped {
		return io.NopCloser(strings.NewReader(f.wrote[id])), nil
	}
	return io.NopCloser(strings.NewReader(f.logs)), nil
}
func (f *fakeDriver) Stats(context.Context, string) (core.InstanceStats, error) {
	return core.InstanceStats{}, nil
}
func (f *fakeDriver) RemoveArtifact(ctx context.Context, a string) error {
	if err := f.before(ctx, "drop", a); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("drop %s", a)
	delete(f.artifacts, a)
	return nil
}
func (f *fakeDriver) ReadVolume(context.Context, string, string) (io.ReadCloser, error) {
	return nil, errors.New("not used")
}
func (f *fakeDriver) WriteVolume(context.Context, string, string, io.Reader) error {
	return errors.New("not used")
}
func (f *fakeDriver) RemoveVolume(_ context.Context, _, v string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("volume %s", v)
	return nil
}

func (f *fakeDriver) with(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *fakeDriver) history() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, ", ")
}

func (f *fakeDriver) ids() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for id := range f.inst {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// fakeSource has code with nothing in it but, when set, the file gocker.yaml.
type fakeSource struct {
	mu    sync.Mutex
	file  string
	files map[string]string // more of them, by path
	says  core.Commit       // what the next commit is, "" for the usual words
}

// put changes one file in the repository and names the commit that did it.
func (f *fakeSource) put(name, text string, c core.Commit) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.files == nil {
		f.files = map[string]string{}
	}
	f.files[name], f.says = text, c
}

func (f *fakeSource) set(file string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.file = file
}

func (f *fakeSource) NewestTag(context.Context, core.App) (tag, sha string, err error) {
	return "v1.10.0", "77777777aa", nil
}

func (f *fakeSource) Checkout(_ context.Context, _, branch, sha, dir string, log io.Writer) (core.Commit, error) {
	if branch == "gone" {
		return core.Commit{}, errors.New("secret internal reason")
	}
	if sha == "" {
		sha = "abcdef1234"
	}
	_, _ = io.WriteString(log, "checked out "+sha+"\n")
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := os.Mkdir(dir, 0o700); err != nil {
		return core.Commit{}, err
	}
	if f.file != "" {
		if err := os.WriteFile(filepath.Join(dir, "gocker.yaml"), []byte(f.file), 0o600); err != nil {
			return core.Commit{}, err
		}
	}
	for name, text := range f.files {
		at := filepath.Join(dir, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(at), 0o700), os.WriteFile(at, []byte(text), 0o600)); err != nil {
			return core.Commit{}, err
		}
	}
	return core.Commit{SHA: sha, Message: cmp.Or(f.says.Message, "fix the header"), Author: "Ada", Parent: f.says.Parent}, nil
}

// fakeCode keeps code that user_dev sent: by upload, then by app.
type fakeCode struct {
	mu   sync.Mutex
	sent map[string]string
	apps map[string]string
}

var errNoCode = core.Conflict("upload_gone", core.T("gone", "yok"))

func (f *fakeCode) Waiting(_ context.Context, id, user string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sent[id] != user {
		return errNoCode
	}
	return nil
}
func (f *fakeCode) Give(_ context.Context, id, user, app string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sent[id] != user || id == "code_late" {
		return errNoCode
	}
	delete(f.sent, id)
	f.apps[app] = id
	return nil
}
func (f *fakeCode) Copy(_ context.Context, from, to, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.apps[from] == "" {
		return core.Conflict("code_missing", core.T("missing", "eksik"))
	}
	f.apps[to] = f.apps[from]
	return nil
}
func (f *fakeCode) Unpack(_ context.Context, app, dir string, log io.Writer) (core.Commit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.apps[app] == "" {
		return core.Commit{}, core.Conflict("code_missing", core.T("missing", "eksik"))
	}
	_, _ = io.WriteString(log, "unpacked "+f.apps[app]+"\n")
	return core.Commit{Message: f.apps[app]}, os.Mkdir(dir, 0o700)
}
func (f *fakeCode) TidyUploads(context.Context) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent["tidy"] = "asked"
}

type fakeRouter struct {
	mu     sync.Mutex
	routes []core.Route
	past   []string // every target app "one" had
}

func (r *fakeRouter) Apply(routes []core.Route) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.routes = routes
	for _, x := range routes {
		if n := len(r.past); n == 0 || r.past[n-1] != x.Target {
			r.past = append(r.past, x.Target)
		}
	}
}
func (r *fakeRouter) LocalURL(slug string) string { return "http://" + slug + ".localhost:8080" }
func (r *fakeRouter) all() []core.Route {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.routes)
}
func (r *fakeRouter) target(appID string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, x := range r.routes {
		if x.AppID == appID {
			return x.Target
		}
	}
	return "no route"
}
func (r *fakeRouter) hosts(appID string) (out []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, x := range r.routes {
		if x.AppID == appID {
			for _, h := range x.Hosts {
				out = append(out, fmt.Sprintf("%s:%v", h.Host, h.HTTPS))
			}
		}
	}
	return out
}

type fakeNotifier struct {
	mu   sync.Mutex
	list []core.Event
}

func (n *fakeNotifier) Notify(_ context.Context, e core.Event) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.list = append(n.list, e)
}
func (n *fakeNotifier) kinds() (out []string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, e := range n.list {
		out = append(out, e.Kind)
	}
	return out
}

type fakeProxy struct{ noTLS bool }

func (fakeProxy) Retry(string)                                 {}
func (fakeProxy) Yield(bool)                                   {}
func (fakeProxy) Listening() bool                              { return true }
func (fakeProxy) TakeCerts(all map[string][]byte) (int, error) { return len(all), nil }

func (f fakeProxy) Status() ProxyStatus {
	if f.noTLS {
		return ProxyStatus{HTTP: ":80", HTTPS: ":443", HTTPSProblem: core.T("the port is taken", "port dolu")}
	}
	return ProxyStatus{HTTP: ":80", HTTPS: ":443", Certificates: []Certificate{{Host: "a.example.com", Error: core.T("late", "geç")}}}
}

// bench is a service with fakes around it.
type bench struct {
	git fakeSource
	*Service
	t      *testing.T
	drv    *fakeDriver
	router *fakeRouter
	notes  *fakeNotifier
	code   *fakeCode
	good   string // address of a page that works
	bad    string // address of a page that answers 500
}

func page(t *testing.T, status int) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

func testStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	box, err := secret.Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, filepath.Join(dir, "t.db")), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, dir
}

func newBench(t *testing.T) *bench {
	t.Helper()
	st, dir := testStore(t)
	good := page(t, 200)
	b := &bench{t: t, drv: newFakeDriver(good), router: &fakeRouter{}, notes: &fakeNotifier{}, code: &fakeCode{sent: map[string]string{}, apps: map[string]string{}}, good: good, bad: page(t, 500)}
	b.Service = b.open(st, dir)
	b.recover(context.Background())
	close(b.ready)
	b.reconcile(context.Background())
	return b
}

// open builds a service like cmd/gocker does, with short waiting times. Its background work ends with the test.
func (b *bench) open(st *store.Store, dir string) *Service {
	s := New(Options{
		Store: st, Drivers: core.NewDrivers(map[string]core.Driver{core.DriverDocker: b.drv, core.DriverProcess: b.drv}), Source: &b.git, Code: b.code, Router: b.router,
		Proxy: fakeProxy{}, Bus: events.New(), Notify: b.notes, Audit: st, DataDir: dir,
		PublicIPs: func(context.Context) []string { return []string{"203.0.113.7"} },
	})
	s.tm = timing{health: 400 * time.Millisecond, healthTick: 5 * time.Millisecond, settle: 10 * time.Millisecond,
		drain: 5 * time.Millisecond, watch: time.Hour, steady: time.Minute, build: 5 * time.Second, before: 5 * time.Second,
		ask: 5 * time.Second, launch: 5 * time.Second, remove: 5 * time.Second, prune: 5 * time.Second, logLook: time.Hour, tidy: 5 * time.Millisecond}
	b.t.Cleanup(func() { s.shutdown(); s.wg.Wait() })
	return s
}

// reconcile waits for the repairs too; they run in the background.
func (b *bench) reconcile(ctx context.Context) {
	b.t.Helper()
	b.Service.reconcile(ctx)
	b.until("the repairs", func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		for _, l := range b.lanes {
			if l.fixing {
				return false
			}
		}
		return true
	})
}

func (b *bench) must(err error) {
	b.t.Helper()
	if err != nil {
		b.t.Fatal(err)
	}
}

// addApp saves a web app that comes from an image.
func (b *bench) addApp(change func(a *core.App), env []core.EnvVar, vols []core.Volume) core.App {
	b.t.Helper()
	a := core.App{ID: core.NewID("app"), Name: "Blog", Source: core.SourceImage, Driver: core.DriverDocker, Image: "nginx:1", Port: 80, Web: true,
		Desired: core.StateRunning, CreatedBy: "user_maker", CreatedAt: core.Now(), UpdatedAt: core.Now()}
	a.Slug = strings.ReplaceAll(a.ID, "_", "-")
	if change != nil {
		change(&a)
	}
	b.must(b.st.CreateApp(context.Background(), a, env, vols))
	return a
}

func (b *bench) addRepo(id string) {
	b.t.Helper()
	_, err := b.st.DB.Exec(`INSERT INTO repos (id, provider, full_name, clone_url, default_branch, created_at) VALUES (?, 'git', ?, ?, 'main', 1)`, id, "ada/"+id, "https://example.com/"+id)
	b.must(err)
}

func (b *bench) addGitApp(id string) core.App {
	b.addRepo("repo_" + id)
	return b.addApp(func(a *core.App) {
		a.Source, a.Image, a.RepoID, a.Branch, a.BuildMethod = core.SourceGit, "", "repo_"+id, "main", core.BuildAuto
	}, nil, nil)
}

func (b *bench) deploy(appID string) *core.Deployment {
	b.t.Helper()
	d, err := b.Deploy(context.Background(), core.DeployRequest{AppID: appID, Trigger: core.TriggerManual, UserID: "user_1"})
	b.must(err)
	return d
}

// wait returns a deployment when it is over and everybody was told.
func (b *bench) wait(id string) core.Deployment {
	b.t.Helper()
	var d core.Deployment
	b.until("the end of "+id, func() bool {
		var err error
		d, err = b.st.Deployment(context.Background(), id)
		b.must(err)
		return isOver(d.Status) && b.told(d)
	})
	return d
}

// told reports whether the lane has moved on from a deployment.
func (b *bench) told(d core.Deployment) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	l := b.lanes[d.AppID]
	return l == nil || !l.working || (l.running != nil && l.running.id != d.ID)
}

func (b *bench) until(what string, ok func() bool) {
	b.t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			b.t.Fatalf("waited too long for %s; driver did: %s", what, b.drv.history())
		}
	}
}

func (b *bench) live(appID string) core.Deployment {
	b.t.Helper()
	d := b.wait(b.deploy(appID).ID)
	if d.Status != core.DeployLive {
		b.t.Fatalf("deployment is %s: %s", d.Status, d.Error.EN)
	}
	return d
}

func (b *bench) state(appID string) (string, core.Text) {
	b.t.Helper()
	ctx := context.Background()
	a, err := b.st.App(ctx, appID)
	b.must(err)
	l, err := b.latest(ctx, appID)
	b.must(err)
	return b.condition(a, l)
}

func (d *fakeDriver) KeepsApart(context.Context) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.loose, nil
}

var errFull = core.Unavailable("no_network_left", core.T("No addresses.", "Adres yok."))

func (d *fakeDriver) MakeRoom(_ context.Context, room string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.full {
		return errFull
	}
	if d.down {
		return errDown
	}
	d.note("room %s", room)
	return nil
}

func (d *fakeDriver) Rehouse(ctx context.Context, s core.InstanceSpec) error {
	if err := d.before(ctx, "rehouse", s.App.ID); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.full {
		return errFull
	}
	d.note("rehouse %s to %q", s.App.ID, core.RoomOf(s.App.Room, s.Apart))
	for _, i := range d.inst {
		if i.AppID == s.App.ID {
			i.Rooms = []string{core.RoomOf(s.App.Room, s.Apart)}
		}
	}
	return nil
}

func (d *fakeDriver) TidyRooms(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tidied++
	return nil
}
