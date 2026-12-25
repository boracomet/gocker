package runtime

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/build"
	"github.com/boracomet/gocker/internal/core"
)

// Process runs apps directly on the machine, without containers. It works on every system, but apps
// are not kept apart from each other: only people trusted with the machine may use it.
//
// Folders below dir:
//
//	releases/<app>/<number>       one built version, with <number>.json beside it
//	volumes/<app>/<name>          storage that survives deployments
//	instances/<instance>.json     tells the next run of the panel what to clean up; the output lies beside it in
//	                              <instance>.<app>.<deployment>.log
type Process struct {
	dir string
	exe string // this program, which also serves folders of web pages

	minDelay, maxDelay time.Duration // before a crashed app is started again
	leftoverGrace      time.Duration
	sampleGap          time.Duration
	logSize            int64

	hold     chan struct{} // closed when no app may be started again
	holdOnce sync.Once

	mu      sync.Mutex
	items   map[string]*instance
	earlier []string // output of the run before this one
	closed  bool
}

var _ core.Driver = (*Process)(nil)

// NewProcess prepares the folders and ends apps that an earlier run of the panel left running.
func NewProcess(dir string) (*Process, error) {
	p := &Process{minDelay: time.Second, maxDelay: time.Minute, leftoverGrace: 3 * time.Second, sampleGap: 300 * time.Millisecond, logSize: maxLogFile, hold: make(chan struct{}), items: map[string]*instance{}}
	var err error
	if p.dir, err = filepath.Abs(dir); err != nil {
		return nil, err
	}
	if p.exe, err = os.Executable(); err != nil {
		return nil, err
	}
	for _, d := range []string{"releases", "volumes", "instances"} {
		if err := os.MkdirAll(filepath.Join(p.dir, d), 0o700); err != nil {
			return nil, err
		}
	}
	if err := p.endLeftovers(); err != nil {
		return nil, err
	}
	return p, p.sweepReleases()
}

// Name returns core.DriverProcess.
func (p *Process) Name() string { return core.DriverProcess }

// Status always answers "available": there is nothing to install.
func (p *Process) Status(context.Context) core.DriverStatus {
	return core.DriverStatus{Name: core.DriverProcess, Available: true, Engine: "This machine", Version: goruntime.GOOS + "/" + goruntime.GOARCH}
}

// Pull is not possible: images need containers.
func (p *Process) Pull(context.Context, string, io.Writer) (string, error) {
	return "", errNeedsContainers
}

// HoldRestarts keeps apps that end from being started again. Call it as soon as the panel is asked to stop: when
// the machine goes down, the system often stops the apps at the same moment, and that is no crash.
func (p *Process) HoldRestarts() {
	p.holdOnce.Do(func() { close(p.hold) })
}

func (p *Process) held() bool {
	select {
	case <-p.hold:
		return true
	default:
		return false
	}
}

// Close stops every app. Call it when the panel ends; the next start of the panel deploys them again.
func (p *Process) Close() {
	p.HoldRestarts()
	p.mu.Lock()
	p.closed = true
	all := make([]*instance, 0, len(p.items))
	for _, in := range p.items {
		all = append(all, in)
	}
	p.mu.Unlock()
	var wg sync.WaitGroup
	for _, in := range all {
		wg.Go(func() { in.halt(10 * time.Second); in.log.close() })
	}
	wg.Wait()
}

// release returns the folder of an artifact like "app_x/12". Nothing else is accepted.
func (p *Process) release(artifact string) (dir, note string, err error) {
	app, number, _ := strings.Cut(artifact, "/")
	n, nErr := strconv.Atoi(number)
	if !idPattern.MatchString(app) || nErr != nil || n < 1 || strconv.Itoa(n) != number {
		return "", "", errArtifactMissing
	}
	dir = filepath.Join(p.dir, "releases", app, number)
	return dir, dir + ".json", nil
}

// Build copies the source into a release folder and runs the build command there.
func (p *Process) Build(ctx context.Context, r core.BuildRequest, log io.Writer) (artifact string, err error) {
	if !idPattern.MatchString(r.App.ID) || r.Number < 1 {
		return "", errBuildFailed.With(errInvalidSpec)
	}
	src, plan, err := build.Find(r.Dir, r.App)
	if err != nil {
		return "", err
	}
	host := plan.OnHost(goruntime.GOOS)
	cmd, _, static, err := host.Commands(r.App)
	if err != nil {
		return "", err
	}
	if plan.Label != "" {
		fmt.Fprintln(log, "Detected "+plan.Label+".")
	}
	artifact = r.App.ID + "/" + strconv.Itoa(r.Number)
	dst, note, err := p.release(artifact)
	if err != nil {
		return "", err
	}
	if err := errors.Join(removeTree(dst), os.MkdirAll(dst, 0o700)); err != nil {
		return "", err
	}
	defer func() {
		if err == nil {
			return
		}
		if err := removeTree(dst); err != nil {
			slog.Warn("process: could not remove a failed build", "err", err)
		}
		_ = os.Remove(filepath.Dir(dst)) // succeeds only when it was the app's first build
	}()
	if err := copyTree(ctx, dst, src); err != nil {
		return "", err
	}
	if cmd != "" {
		env := hostEnv()
		for k, v := range r.Env {
			if envPattern.MatchString(k) {
				env[k] = v
			}
		}
		fmt.Fprintln(log, "$ "+cmd)
		c := shellCommand(cmd)
		c.Dir, c.Env = dst, envList(env)
		if err := p.runBuild(ctx, c, log); err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", errBuildFailed.With(err)
		}
	}
	if static != "" {
		if _, err := build.SourceDir(dst, static); err != nil {
			return "", errStaticMissing.With(err)
		}
	}
	return artifact, writeJSON(note, host)
}

// runBuild leaves a note while the command runs, so that the next run of the panel can end it if this one dies.
func (p *Process) runBuild(ctx context.Context, cmd *exec.Cmd, log io.Writer) error {
	_, err := p.runNoted(ctx, cmd, log)
	return err
}

// runNoted returns the exit code too. err also tells about a command that ended with an error.
func (p *Process) runNoted(ctx context.Context, cmd *exec.Cmd, log io.Writer) (code int, err error) {
	c, err := startChild(cmd, log, func() string { return cmd.Dir })
	if err != nil {
		return 0, err
	}
	note := filepath.Join(p.dir, "instances", core.NewID("bld")+".json")
	writeNote(note, c.leader, cmd.Dir)
	defer removeNote(note)
	if err := c.wait(ctx); err != nil {
		return c.code, err
	}
	return 0, nil
}

// copyTree copies a source folder without its Git history. Links are copied as links; those that point
// outside the folder are left out.
func copyTree(ctx context.Context, dst, src string) error {
	from, err := os.OpenRoot(src)
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer to.Close()
	ctx, cancel := context.WithCancel(ctx)
	in := newTarPipe(cancel, func(w *tar.Writer) error {
		return writeTree(ctx, w, from, func(rel string, _ bool) (bool, bool) { return isGit(rel), false })
	})
	defer in.Close()
	return extractTree(ctx, to, in)
}

// RemoveArtifact deletes a release that no instance uses.
func (p *Process) RemoveArtifact(_ context.Context, artifact string) error {
	dir, note, err := p.release(artifact)
	if err != nil {
		return core.ErrNotFound
	}
	if p.uses(func(in *instance) bool { return in.artifact == artifact }) {
		return errArtifactInUse
	}
	if err := errors.Join(removeTree(dir), os.RemoveAll(note)); err != nil {
		return err
	}
	_ = os.Remove(filepath.Dir(dir)) // succeeds only when it was the app's last release
	return nil
}

func (p *Process) uses(is func(*instance) bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, in := range p.items {
		if is(in) {
			return true
		}
	}
	return false
}

// Start runs a release. The first start is done before it returns, so a missing shell or folder is reported at once.
func (p *Process) Start(_ context.Context, s core.InstanceSpec) (core.Instance, error) {
	if err := checkSpec(s); err != nil {
		return core.Instance{}, err
	}
	dir, host, err := p.built(s.Artifact)
	if err != nil {
		return core.Instance{}, err
	}
	_, run, static, err := host.Commands(s.App)
	if err != nil {
		return core.Instance{}, err
	}
	env, volumes, err := p.surroundings(s)
	if err != nil {
		return core.Instance{}, err
	}
	if err := putConfigs(dir, host.Dir, s.Files); err != nil {
		return core.Instance{}, asStart(err)
	}
	in := &instance{
		p: p, id: core.NewID("prc"), app: s.App.ID, deployment: s.DeploymentID, artifact: s.Artifact,
		dir: dir, run: run, static: static, env: env, volumes: volumes, wantsPort: s.App.Port != 0,
	}
	in.log, err = newLogFile(in.file("."+in.app+"."+in.deployment+".log"), p.logSize)
	if err != nil {
		return core.Instance{}, errStartFailed.With(err)
	}
	if err := in.begin(); err != nil {
		in.log.remove()
		return core.Instance{}, errStartFailed.With(err)
	}
	p.mu.Lock()
	closed := p.closed
	if !closed {
		p.items[in.id] = in
	}
	p.mu.Unlock()
	if closed { // the panel is ending
		in.halt(0)
		in.log.remove()
		return core.Instance{}, errStartFailed.With(errors.New("the driver is closed"))
	}
	return in.view(), nil
}

// asStart keeps an error that says what is wrong and wraps every other one.
func asStart(err error) error {
	var known *core.Error
	if errors.As(err, &known) {
		return err
	}
	return errStartFailed.With(err)
}

// built returns the folder of a release and how it runs on this machine.
func (p *Process) built(artifact string) (dir string, host build.Host, err error) {
	dir, note, err := p.release(artifact)
	if err != nil {
		return "", host, err
	}
	raw, err := os.ReadFile(note)
	if err == nil {
		err = json.Unmarshal(raw, &host)
	}
	if err != nil {
		return "", host, errArtifactMissing.With(err)
	}
	return dir, host, nil
}

// surroundings returns the variables of an app and the folders in which it keeps data.
func (p *Process) surroundings(s core.InstanceSpec) (env map[string]string, volumes []string, err error) {
	env = hostEnv()
	for _, v := range s.Env {
		env[v.Key] = v.Value
	}
	for _, v := range s.Volumes {
		vol, err := p.volumeDir(s.App.ID, v.Name)
		if err != nil {
			return nil, nil, err
		}
		volumes = append(volumes, vol)
		env[volumeVar(v.Name)] = vol
	}
	return env, volumes, nil
}

var _ core.Preparer = (*Process)(nil)

// Prepare runs a command in the folder of a release.
func (p *Process) Prepare(ctx context.Context, s core.InstanceSpec, line string, out io.Writer) (int, error) {
	if err := errors.Join(checkSpec(s), build.CheckCommand("beforeCmd", line)); err != nil {
		return 0, err
	}
	dir, host, err := p.built(s.Artifact)
	if err != nil {
		return 0, err
	}
	env, volumes, err := p.surroundings(s)
	if err != nil {
		return 0, err
	}
	for _, v := range volumes {
		if err := os.MkdirAll(v, 0o700); err != nil {
			return 0, err
		}
	}
	if err := putConfigs(dir, host.Dir, s.Files); err != nil {
		return 0, asStart(err)
	}
	cmd := shellCommand(host.Enter + line)
	cmd.Dir, cmd.Env = dir, envList(env)
	code, err := p.runNoted(ctx, cmd, out)
	if code != 0 && ctx.Err() == nil {
		return code, nil
	}
	return code, err
}

// volumeVar is how an app finds a volume, because nothing can be mounted: GOCKER_VOLUME_DATA for "data".
func volumeVar(name string) string {
	return "GOCKER_VOLUME_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}

func (p *Process) find(id string) (*instance, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if in := p.items[id]; in != nil {
		return in, nil
	}
	return nil, core.ErrNotFound
}

// Stop ends an instance and keeps it.
func (p *Process) Stop(_ context.Context, id string, grace time.Duration) error {
	in, err := p.find(id)
	if err != nil {
		return err
	}
	in.halt(max(grace, 0))
	return nil
}

// StartExisting runs a stopped instance again. Instances do not outlive the panel: after a restart of the panel
// the answer is core.ErrNotFound, and the release has to be started anew.
func (p *Process) StartExisting(_ context.Context, id string) (core.Instance, error) {
	in, err := p.find(id)
	if err != nil {
		return core.Instance{}, err
	}
	if err := in.begin(); err != nil {
		return core.Instance{}, errStartFailed.With(err)
	}
	return in.view(), nil
}

// Remove ends an instance at once and deletes its output.
func (p *Process) Remove(_ context.Context, id string) error {
	p.mu.Lock()
	in := p.items[id]
	delete(p.items, id)
	p.mu.Unlock()
	if in == nil {
		return nil
	}
	in.retire()
	return nil
}

// List returns every instance of this panel.
func (p *Process) List(context.Context) ([]core.Instance, error) {
	p.mu.Lock()
	all := make([]*instance, 0, len(p.items))
	for _, in := range p.items {
		all = append(all, in)
	}
	p.mu.Unlock()
	out := make([]core.Instance, len(all))
	for i, in := range all {
		out[i] = in.view()
	}
	slices.SortFunc(out, func(a, b core.Instance) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// Logs streams an instance's output.
func (p *Process) Logs(ctx context.Context, id string, o core.LogOptions) (io.ReadCloser, error) {
	in, err := p.find(id)
	if err != nil {
		return nil, err
	}
	cut := len(stampForm)
	if o.Stamped {
		cut = 0
	}
	return in.log.reader(ctx, tailOf(o), o.Follow, cut)
}

// EarlierLogs hands on what instances of an earlier run of the panel wrote, and deletes it. The lines are stamped.
// What it does not come to before ctx ends waits for the next start.
func (p *Process) EarlierLogs(ctx context.Context, take func(id, appID, deploymentID string, log io.Reader)) {
	p.mu.Lock()
	all := p.earlier
	p.earlier = nil
	p.mu.Unlock()
	for _, name := range all {
		if ctx.Err() != nil {
			return
		}
		var parts []io.Reader
		var files []*os.File
		for _, one := range []string{name + ".1", name} {
			if f, err := os.Open(one); err == nil {
				files, parts = append(files, f), append(parts, f)
			}
		}
		of := strings.Split(filepath.Base(name), ".")
		take(of[0], of[1], of[2], io.MultiReader(parts...))
		for _, f := range files {
			f.Close()
			if err := os.Remove(f.Name()); err != nil {
				slog.Warn("process: could not remove an old file", "file", filepath.Base(f.Name()), "err", err)
			}
		}
	}
}

func (p *Process) volumeDir(appID, name string) (string, error) {
	if !idPattern.MatchString(appID) || !volumePattern.MatchString(name) {
		return "", core.ErrNotFound
	}
	return filepath.Join(p.dir, "volumes", appID, name), nil
}

// ReadVolume streams a volume as a tar archive.
func (p *Process) ReadVolume(ctx context.Context, appID, name string) (io.ReadCloser, error) {
	dir, err := p.volumeDir(appID, name)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, core.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	return newTarPipe(cancel, func(w *tar.Writer) error {
		defer root.Close()
		return writeTree(ctx, w, root, nil)
	}), nil
}

// WriteVolume replaces a volume. The archive is unpacked beside it first, so a broken one changes nothing.
func (p *Process) WriteVolume(ctx context.Context, appID, name string, r io.Reader) error {
	dir, err := p.volumeDir(appID, name)
	if err != nil {
		return err
	}
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return errVolumeFailed.With(err)
	}
	// The dots keep these names apart from every valid volume name.
	fresh, old := filepath.Join(parent, "."+name+".new"), filepath.Join(parent, "."+name+".old")
	if err := errors.Join(removeTree(fresh), removeTree(old), os.Mkdir(fresh, 0o700)); err != nil {
		return errVolumeFailed.With(err)
	}
	defer removeTree(fresh)
	root, err := os.OpenRoot(fresh)
	if err != nil {
		return errVolumeFailed.With(err)
	}
	err = extractVolume(ctx, root, r)
	root.Close()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case diskFull(err):
		return errVolumeFailed.With(err)
	case err != nil:
		return errBadArchive.With(err)
	}
	moved := os.Rename(dir, old)
	if moved != nil && !errors.Is(moved, fs.ErrNotExist) {
		return errVolumeFailed.With(moved)
	}
	if err := os.Rename(fresh, dir); err != nil {
		if moved == nil {
			err = errors.Join(err, os.Rename(old, dir))
		}
		return errVolumeFailed.With(err)
	}
	return removeTree(old)
}

// RemoveVolume deletes a volume that no running instance uses.
func (p *Process) RemoveVolume(_ context.Context, appID, name string) error {
	dir, err := p.volumeDir(appID, name)
	if err != nil {
		return err
	}
	if p.uses(func(in *instance) bool { return slices.Contains(in.volumes, dir) && in.view().Running }) {
		return errVolumeInUse
	}
	if err := removeTree(dir); err != nil {
		return err
	}
	_ = os.Remove(filepath.Dir(dir)) // succeeds only when it was the app's last volume
	return nil
}
