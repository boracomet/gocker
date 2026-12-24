package backup

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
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

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

// world is a panel with one Docker and one deployer that only exist in memory. The volumes of an app are
// maps from file name to content.
type world struct {
	t    *testing.T
	dir  string
	st   *store.Store
	s    *Service
	drv  *fakeDriver
	dep  *fakeDeployer
	note *fakeNotifier
	srv  *httptest.Server

	people map[string]*core.Principal
	stop   context.CancelFunc
}

var quick = timings{again: time.Millisecond, stopLimit: 20 * time.Millisecond, startLimit: 5 * time.Second, startTries: 3, bootLimit: 20 * time.Millisecond, stall: 10 * time.Second, silence: 5 * time.Second, retry: time.Millisecond, leave: time.Millisecond, look: time.Millisecond, wake: 50 * time.Millisecond}

func openStore(t *testing.T, dir, passphrase string) *store.Store {
	t.Helper()
	box, err := secret.Open(dir, passphrase)
	must(t, err)
	st, err := store.Open(storetest.Source(t, filepath.Join(dir, dbName)), box)
	must(t, err)
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func newWorld(t *testing.T) *world {
	gin.SetMode(gin.ReleaseMode)
	w := &world{t: t, dir: t.TempDir(), note: &fakeNotifier{}}
	w.st = openStore(t, w.dir, "")
	w.drv = &fakeDriver{vols: map[string]map[string]string{}}
	w.dep = &fakeDeployer{st: w.st, drv: w.drv}
	w.drv.dep = w.dep
	w.people = map[string]*core.Principal{
		"owner":  {UserID: "user_owner", RoleID: core.RoleOwner, Caps: []core.Cap{core.CapAll}, Locale: "tr"},
		"keeper": {UserID: "user_keeper", Caps: []core.Cap{core.CapBackups}, Grants: []core.Grant{{Kind: core.GrantApp, TargetID: "app_a", Level: core.LevelManage}}},
		"dev":    {UserID: "user_dev", Caps: []core.Cap{core.CapAppsCreate}, Grants: []core.Grant{{Kind: core.GrantApp, TargetID: "*", Level: core.LevelManage}}},
	}
	w.boot()
	t.Cleanup(func() { w.shutdown() })
	return w
}

// boot starts the module anew, as after a restart of Gocker. Run is not called.
func (w *world) boot() {
	w.shutdown()
	w.s = New(Options{
		Store: w.st, Drivers: core.NewDrivers(map[string]core.Driver{core.DriverDocker: w.drv}), Deployer: w.dep, DataDir: w.dir, Notify: w.note, Audit: w.st,
		Confirm: func(c *gin.Context) {
			if c.GetHeader("X-Confirmed") == "" {
				httpx.Fail(c, errConfirm)
			}
		},
	})
	w.s.tm = quick
	w.s.free = func(string) (uint64, error) { return 1 << 40, nil }
	r := gin.New()
	api := r.Group("/api/v1", func(c *gin.Context) { httpx.SetUser(c, w.people[c.GetHeader("X-User")]) })
	w.s.Routes(r.Group("/api/v1"), api)
	w.srv = httptest.NewServer(r)
}

func (w *world) shutdown() {
	if w.s != nil {
		w.srv.Close()
		w.s.close()
		w.s.wg.Wait()
	}
}

// app adds an app with one version that is live.
func (w *world) app(id, desired string, vols map[string]map[string]string) core.App {
	w.t.Helper()
	a := core.App{ID: id, Slug: strings.ReplaceAll(id, "_", "-"), Name: "Name of " + id, Source: core.SourceImage, Driver: core.DriverDocker, Desired: desired, CurrentID: "dep_" + id, CreatedBy: "user_maker", CreatedAt: core.Now()}
	var list []core.Volume
	for _, name := range slices.Sorted(maps.Keys(vols)) {
		list = append(list, core.Volume{Name: name, Path: "/" + name})
		w.drv.vols[id+"/"+name] = vols[name]
	}
	must(w.t, w.st.CreateApp(w.t.Context(), a, nil, list))
	must(w.t, w.st.CreateDeployment(w.t.Context(), &core.Deployment{ID: a.CurrentID, AppID: id, Status: core.DeployLive, CreatedAt: 1}))
	return a
}

func (w *world) call(who, method, path, body string, confirmed bool) (int, string, []byte, http.Header) {
	w.t.Helper()
	req, err := http.NewRequest(method, w.srv.URL+"/api/v1"+path, strings.NewReader(body))
	must(w.t, err)
	req.Header.Set("X-User", who)
	if confirmed {
		req.Header.Set("X-Confirmed", "1")
	}
	res, err := http.DefaultClient.Do(req)
	must(w.t, err)
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	must(w.t, err)
	var e struct {
		Error struct{ Code string }
	}
	_ = json.Unmarshal(raw, &e)
	return res.StatusCode, e.Error.Code, raw, res.Header
}

// ok calls as the owner with a fresh confirmation and expects success.
func (w *world) ok(method, path, body string, out any) {
	w.t.Helper()
	status, _, raw, _ := w.call("owner", method, path, body, true)
	if status != http.StatusOK {
		w.t.Fatalf("%s %s: %d %s", method, path, status, raw)
	}
	if out != nil {
		must(w.t, json.Unmarshal(raw, out))
	}
}

type listing struct {
	Items    []view `json:"items"`
	Apps     []appName
	Schedule schedule `json:"schedule"`
	Folder   string   `json:"folder"`
}

// idle waits until no job runs and returns the list.
func (w *world) idle() listing {
	w.t.Helper()
	must(w.t, w.s.take(w.t.Context()))
	w.s.give()
	var l listing
	w.ok("GET", "/backups", "", &l)
	return l
}

// make backs an app up and returns the finished entry.
func (w *world) make(body string) view {
	w.t.Helper()
	var a struct{ Item view }
	w.ok("POST", "/backups", body, &a)
	return w.item(a.Item.ID)
}

func (w *world) item(id string) view {
	w.t.Helper()
	for _, v := range w.idle().Items {
		if v.ID == id {
			return v
		}
	}
	w.t.Fatal("the backup is not in the list")
	return view{}
}

// notes returns the keys of what jobs still remember.
func (w *world) notes() []string {
	w.t.Helper()
	rows, err := w.st.DB.Query(`SELECT key FROM settings WHERE key LIKE 'backup.%.%' ORDER BY key`)
	must(w.t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var key string
		must(w.t, rows.Scan(&key))
		out = append(out, strings.TrimPrefix(key, "backup."))
	}
	must(w.t, rows.Err())
	return out
}

// presses is a person who starts, stops or restarts an app on its page.
func (w *world) presses(what, id string) {
	w.t.Helper()
	do := w.dep.Start
	if what == "stop" {
		do = w.dep.Stop
	}
	must(w.t, do(w.t.Context(), id))
	w.st.Record(w.t.Context(), w.people["owner"], "app."+what, "app", id, nil)
}

func (w *world) desired(id string) string {
	w.t.Helper()
	a, err := w.st.App(w.t.Context(), id)
	must(w.t, err)
	return a.Desired
}

// folder lists what lies in the backups folder.
func (w *world) files() []string {
	w.t.Helper()
	entries, err := os.ReadDir(filepath.Join(w.dir, "backups"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		w.t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type fakeNotifier struct {
	mu   sync.Mutex
	sent []core.Event
}

func (n *fakeNotifier) Notify(_ context.Context, e core.Event) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sent = append(n.sent, e)
}

func (n *fakeNotifier) take() []core.Event {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := n.sent
	n.sent = nil
	return out
}

// fakeDeployer keeps the state in the store like the real one, and writes down what it did.
type fakeDeployer struct {
	core.Deployer // Rollback and Restart are never used here

	st       *store.Store
	drv      *fakeDriver
	mu       sync.Mutex
	calls    []string
	stopErr  []error // the next answers; when they are used up it works
	startErr []error
	spare    core.InstanceSpec // the live version of any app
}

func (d *fakeDeployer) next(list *[]error) error {
	if len(*list) == 0 {
		return nil
	}
	err := (*list)[0]
	*list = (*list)[1:]
	return err
}

func (d *fakeDeployer) Stop(ctx context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.next(&d.stopErr); err != nil {
		return err
	}
	d.calls = append(d.calls, "stop")
	return d.st.SetAppDesired(ctx, id, core.StateStopped)
}

func (d *fakeDeployer) Start(ctx context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.next(&d.startErr); err != nil {
		return err
	}
	d.calls = append(d.calls, "start")
	return d.st.SetAppDesired(ctx, id, core.StateRunning)
}

func (d *fakeDeployer) Deploy(_ context.Context, r core.DeployRequest) (*core.Deployment, error) {
	d.log("deploy:" + r.Trigger + ":" + r.CommitSHA)
	return &core.Deployment{}, nil
}

func (d *fakeDeployer) log(what string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, what)
}

func (d *fakeDeployer) did() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := strings.Join(d.calls, " ")
	d.calls = nil
	return out
}

type fakeDriver struct {
	core.Driver // only the volume methods are used here

	dep      *fakeDeployer
	mu       sync.Mutex
	vols     map[string]map[string]string
	live     string                                                          // the version of app_a that runs, "" for the one it began with
	gone     bool                                                            // Docker does not answer
	onRead   func(ctx context.Context, volume string) (io.ReadCloser, error) // replaces the normal answer
	onWrite  func(ctx context.Context, volume string) error                  // called before anything is written
	writeErr []error                                                         // one answer per call; nil works
	exec     func(s core.ExecSpec) int                                       // a database that can be asked
}

func (d *fakeDriver) List(ctx context.Context) ([]core.Instance, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return []core.Instance{{ID: "c1", AppID: "app_a", DeploymentID: cmp.Or(d.live, "dep_app_a"), Running: true}}, nil
}

func (d *fakeDriver) Exec(_ context.Context, id string, s core.ExecSpec) (int, error) {
	d.dep.log("exec")
	if id != "c1" || d.exec == nil {
		return 127, nil
	}
	return d.exec(s), nil
}

func (d *fakeDriver) content(app, volume string) map[string]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return maps.Clone(d.vols[app+"/"+volume])
}

func (d *fakeDriver) set(app, volume string, files map[string]string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.vols[app+"/"+volume] = files
}

func (d *fakeDriver) ReadVolume(ctx context.Context, app, volume string) (io.ReadCloser, error) {
	d.dep.log("read:" + volume)
	d.mu.Lock()
	hook := d.onRead
	files, there := d.vols[app+"/"+volume]
	d.mu.Unlock()
	if hook != nil {
		return hook(ctx, volume)
	}
	if !there {
		return nil, core.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(tarOf(files))), nil
}

func (d *fakeDriver) WriteVolume(ctx context.Context, app, volume string, r io.Reader) error {
	d.dep.log("write:" + volume)
	d.mu.Lock()
	hook := d.onWrite
	d.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, volume); err != nil {
			return err
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.writeErr) > 0 {
		err := d.writeErr[0]
		if d.writeErr = d.writeErr[1:]; err != nil {
			return err
		}
	}
	files := map[string]string{}
	for tr := tar.NewReader(r); ; {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		raw, err := io.ReadAll(tr)
		if err != nil {
			return err
		}
		files[h.Name] = string(raw)
	}
	d.vols[app+"/"+volume] = files
	return nil
}

func tarOf(files map[string]string) []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o600, Size: int64(len(files[name]))})
		_, _ = fmt.Fprint(tw, files[name])
	}
	_ = tw.Close()
	return b.Bytes()
}

func (d *fakeDriver) Status(context.Context) core.DriverStatus {
	return core.DriverStatus{Available: !d.gone, Problem: core.T("Docker is not running.", "Docker çalışmıyor.")}
}
