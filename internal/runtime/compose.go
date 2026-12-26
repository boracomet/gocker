package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// ComposeOptions configures NewCompose.
type ComposeOptions struct {
	Docker *Docker // the engine it works with
	Dir    string  // keeps the versions of every project
	Store  interface {
		App(ctx context.Context, id string) (core.App, error)
		Domains(ctx context.Context, appID string) ([]core.Domain, error)
		Paths(ctx context.Context, appID string) ([]core.Domain, error)
		Openings(ctx context.Context, appID string) ([]core.AppPort, error)
	}
}

// Compose runs projects of several containers as one app each. An app has exactly one instance, whose ID is that of
// the app: a new version replaces only the containers that changed.
type Compose struct {
	*dockerPart
	o       ComposeOptions
	logLook time.Duration // between two looks for containers that are new
	stale   sync.Map      // IDs of apps whose files have to be laid out again
}

// dockerPart is what a compose app shares with every other app in containers.
type dockerPart struct{ d *Docker }

func (p dockerPart) Machine(ctx context.Context) (Machine, error) { return p.d.Machine(ctx) }
func (p dockerPart) SaveImage(ctx context.Context, image string) (io.ReadCloser, error) {
	return p.d.SaveImage(ctx, image)
}
func (p dockerPart) LoadImage(ctx context.Context, image string, r io.Reader) error {
	return p.d.LoadImage(ctx, image, r)
}
func (p dockerPart) RemoveData(ctx context.Context, appID string) error {
	return p.d.RemoveData(ctx, appID)
}

var (
	_ core.Driver = (*Compose)(nil)
	_ core.Execer = (*Compose)(nil)
	_ core.Imager = (*Compose)(nil)

	_ core.Grouper = (*Compose)(nil)
	_ core.Filer   = (*Compose)(nil)
)

// NewCompose returns the driver for compose projects on the engine of o.Docker.
func NewCompose(o ComposeOptions) *Compose {
	return &Compose{dockerPart: &dockerPart{o.Docker}, o: o, logLook: 3 * time.Second}
}

var (
	errWorkshop = core.Unavailable("compose_failed", core.T(
		"Docker Compose could not be started on this machine. Check that Docker works there and has enough free disk space.",
		"Docker Compose bu makinede başlatılamadı. Orada Docker'ın çalıştığını ve yeterli boş disk alanı olduğunu kontrol edin."))
	errComposeFile = &core.Error{Status: 409, Code: "compose_refused", Message: core.T(
		"Docker Compose does not accept this file. The last lines of the log say what is wrong with it.",
		"Docker Compose bu dosyayı kabul etmiyor. Neyin yanlış olduğunu günlüğün son satırları söyler.")}
	errComposePodman = core.Unavailable("needs_docker", core.T(
		"Compose projects need Docker. This machine uses Podman.", "Compose projeleri Docker gerektirir. Bu makinede Podman kullanılıyor."))
	errComposeUp = &core.Error{Status: 409, Code: "start_failed", Message: core.T(
		"Not all parts of the project could be started. The last lines of the log say which one and why.",
		"Projenin tüm parçaları başlatılamadı. Hangisi olduğunu ve nedenini günlüğün son satırları söyler.")}
	errComposeLink = core.Conflict("compose_link", core.T(
		"A file or folder that this project gives to a container is a link. That is only allowed for trusted projects.",
		"Projenin bir konteynere verdiği dosya ya da klasör bir bağlantı. Buna yalnızca güvenilen projelerde izin verilir."))
)

func reachError(what []core.Text) error {
	return core.Conflict("compose_reaches_out", core.Join("\n", append([]core.Text{core.T(
		"This project wants to use the machine itself, so it was not started. Somebody who may run programs on the machine can allow it in the app's settings.",
		"Bu proje makinenin kendisini kullanmak istiyor, bu yüzden başlatılmadı. Makinede program çalıştırma yetkisi olan biri buna uygulamanın ayarlarından izin verebilir.")}, what...)...))
}

// project is where an app lives on its machine.
type project struct {
	app     core.App
	name    string // for compose
	dir     string // holds all files, as the engine sees it
	root    string // the folder of the compose file
	file    string // the compose file, as the workshop sees it
	kept    bool   // existed before
	env     map[string]string
	envArgs []string
}

// projectName never changes, because the slug of an app does not.
func projectName(app core.App) string {
	if app.Compose.Project != "" {
		return app.Compose.Project
	}
	return "gocker-" + app.Slug + "-" + strings.ToLower(app.ID[max(0, len(app.ID)-6):])
}

func (c *Compose) Name() string { return core.DriverCompose }

func (c *Compose) Status(ctx context.Context) core.DriverStatus {
	st := c.d.Status(ctx)
	st.Name = core.DriverCompose
	if st.Available && st.Engine == "Podman" {
		st.Available, st.Problem = false, errComposePodman.Message
	}
	return st
}

func (c *Compose) connect(ctx context.Context) (*engine, string, error) {
	e, panel, err := c.d.connect(ctx)
	if err == nil && e.podman {
		err = errComposePodman
	}
	return e, panel, err
}

// place finds out where the files of an app lie, and makes the place when it is new.
func (c *Compose) place(ctx context.Context, e *engine, panel string, app core.App, file string, env map[string]string) (*project, error) {
	p := &project{app: app, name: projectName(app), env: env}
	if app.Compose.Project != "" {
		p.kept, p.dir, p.root, p.file = true, app.Compose.Folder, app.Compose.Folder, workDir+"/compose.yaml"
		return p, nil
	}
	if _, err := e.ensureVolume(ctx, panel, app.ID, compose.FilesStore); err != nil {
		return nil, c.d.engineError(err)
	}
	dir, err := c.filesDir(ctx, e, app.ID)
	if err != nil {
		return nil, c.d.engineError(err)
	}
	p.dir, p.file, p.root = dir, path.Join(dir, file), path.Dir(path.Join(dir, file))
	return p, nil
}

// filesDir is where the files of a project lie on the machine of the engine. Compose turns ./data into a full path,
// and the engine has to find the same there.
func (c *Compose) filesDir(ctx context.Context, e *engine, appID string) (string, error) {
	var v struct{ Mountpoint string }
	if err := e.call(ctx, http.MethodGet, "/volumes/"+volumeName(appID, compose.FilesStore), nil, nil, &v); err != nil {
		return "", err
	}
	if !path.IsAbs(v.Mountpoint) || path.Clean(v.Mountpoint) == "/" {
		return "", errWorkshop.With(fmt.Errorf("the storage lies at %q", v.Mountpoint))
	}
	return path.Clean(v.Mountpoint), nil
}

// fill brings the files of a version into the workshop.
func (w *workshop) fill(ctx context.Context, p *project, tree string, c contents, log io.Writer) error {
	if p.kept {
		raw, err := readPacked(tree, "compose.yaml")
		if err != nil {
			return err
		}
		if err := w.put(ctx, "", note{"compose.yaml", raw}, note{"env", envFile(p.env)}); err != nil {
			return err
		}
		if w.run(ctx, "test", nil, nil, nil, "test", "-f", path.Join(p.root, ".env")) == nil {
			p.envArgs = append(p.envArgs, "--env-file", path.Join(p.root, ".env"))
		}
		p.envArgs = append(p.envArgs, "--env-file", workDir+"/env")
		return nil
	}
	lines := func(l []string) []byte { return []byte(strings.Join(l, "\n") + "\n") }
	if err := w.put(ctx, tree, note{"dirs", lines(append([]string{}, c.dirs...))}, note{"files", lines(c.files)}, note{"env", envFile(p.env)}); err != nil {
		return err
	}
	own := "no"
	if rel, ok := compose.Within(p.dir, path.Join(p.root, ".env")); ok && slices.Contains(c.files, rel) {
		own = "yes"
	}
	if err := w.run(ctx, "unpacking", nil, log, log, "sh", "-c", unpackScript, "sh", p.dir, p.root, own); err != nil {
		return errWorkshop.With(err)
	}
	return nil
}

// checked stops a project that reaches out, unless it is trusted.
func checked(p *project, f *compose.File, held ...string) error {
	if p.app.Compose.Trusted {
		return nil
	}
	if found := f.Reaches(p.dir, held...); len(found) > 0 {
		return reachError(found)
	}
	return nil
}

// serve lists the ports that this machine has to reach, by service.
func (c *Compose) serve(ctx context.Context, app core.App) (map[string][]int, error) {
	out := map[string][]int{}
	if app.Compose.Service != "" && app.Port > 0 {
		out[app.Compose.Service] = []int{app.Port}
	}
	domains, err := c.o.Store.Domains(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	open, err := c.o.Store.Openings(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	for _, o := range open {
		domains = append(domains, core.Domain{AppID: app.ID, Service: o.Service, Port: o.Inside})
	}
	paths, err := c.o.Store.Paths(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	for _, d := range append(domains, paths...) {
		if d.AppID != app.ID {
			continue
		}
		if d.Service != "" && d.Port > 0 && !slices.Contains(out[d.Service], d.Port) {
			out[d.Service] = append(out[d.Service], d.Port)
		}
	}
	return out, nil
}

// known leaves out services the file does not have. The one that answers the visitors has to be there.
func known(app core.App, f *compose.File, serve map[string][]int) error {
	all := f.Services()
	for name := range serve {
		if slices.Contains(all, name) {
			continue
		}
		if name == app.Compose.Service {
			return core.Bad("composeService", "no_service", core.Tf(
				"The compose file has no service “%s” any more. Choose in the app's settings which one answers the visitors.",
				"Compose dosyasında artık “%s” servisi yok. Ziyaretçilere hangisinin yanıt vereceğini uygulamanın ayarlarından seçin.", name))
		}
		delete(serve, name)
	}
	return nil
}

var notInTag = lazyre.New(`[^a-z0-9]+`)

// Build stores a version of a project, prepares the images it builds itself and downloads the others.
func (c *Compose) Build(ctx context.Context, r core.BuildRequest, log io.Writer) (string, error) {
	artifact := composeArtifact(r.App.ID, r.DeploymentID)
	base, err := c.stored(artifact)
	if err != nil || !slugPattern.MatchString(r.App.Slug) || r.Number < 1 {
		return "", errBuildFailed.With(errInvalidSpec)
	}
	var images packed
	if err = pack(ctx, r.Dir, base+".tar.gz", log); err == nil {
		images, err = c.build(ctx, r, base, log)
	}
	if err == nil {
		err = writeJSON(base+".json", images)
	}
	if err != nil {
		if left := c.discard(context.WithoutCancel(ctx), base, images); left != nil {
			slog.Warn("compose: parts of a failed version stay, trying again at the next start", "version", artifact, "err", left)
		}
		return "", err
	}
	return artifact, nil
}

// Versions lists what is stored here, for the apps of every machine, also versions that were never finished.
func (c *Compose) Versions() []string {
	files, _ := filepath.Glob(filepath.Join(c.o.Dir, "*", "*"))
	var out []string
	for _, file := range files {
		id := filepath.Base(file)
		for _, end := range []string{".tmp", ".json", ".tar.gz"} {
			id = strings.TrimSuffix(id, end)
		}
		if a := composeArtifact(filepath.Base(filepath.Dir(file)), id); artifactPattern.MatchString(a) && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// Discard removes a version whose making was cut off, with the images that were built for it so far.
func (c *Compose) Discard(ctx context.Context, artifact string) error {
	base, err := c.stored(artifact)
	if err != nil {
		return err
	}
	var v packed
	if raw, err := os.ReadFile(base + ".json"); err == nil {
		_ = json.Unmarshal(raw, &v)
	}
	return c.discard(ctx, base, v)
}

// discard keeps the list of the images when one of them could not be removed.
func (c *Compose) discard(ctx context.Context, base string, v packed) error {
	_ = os.Remove(base + ".tar.gz")
	_ = os.Remove(base + ".json.tmp")
	var failed []error
	for _, name := range v.Built { // some may never have been made
		if err := c.d.RemoveArtifact(ctx, v.Images[name]); err != nil && !errors.Is(err, core.ErrNotFound) && !errors.Is(err, errArtifactInUse) {
			failed = append(failed, err)
		}
	}
	if err := errors.Join(failed...); err != nil {
		return err
	}
	if err := os.Remove(base + ".json"); err != nil && !os.IsNotExist(err) {
		return err
	}
	_ = os.Remove(filepath.Dir(base)) // only when it was the last one
	return nil
}

func (c *Compose) build(ctx context.Context, r core.BuildRequest, base string, log io.Writer) (packed, error) {
	v := packed{Images: map[string]string{}, Built: []string{}}
	have, err := look(base + ".tar.gz")
	if err != nil {
		return v, err
	}
	if r.App.Compose.Project != "" {
		v.File = "compose.yaml"
	} else if v.File, err = have.findFile(r.App.RootDir, r.App.Compose.File); err != nil {
		return v, err
	}
	e, panel, err := c.connect(ctx)
	if err != nil {
		return v, err
	}
	p, err := c.place(ctx, e, panel, r.App, v.File, r.Env)
	if err != nil {
		return v, err
	}
	var mounts []mount // the files of a running version are not touched yet
	if p.kept {
		mounts = append(mounts, mount{Type: "bind", Source: p.dir, Target: p.dir, ReadOnly: true})
	}
	w, err := c.d.openWorkshop(ctx, e, panel, log, mounts...)
	if err != nil {
		return v, err
	}
	defer w.close(ctx)
	if err := w.fill(ctx, p, base+".tar.gz", have, log); err != nil {
		return v, err
	}
	f, err := w.config(ctx, p, log)
	if err != nil {
		return v, err
	}
	if err := checked(p, f); err != nil {
		return v, err
	}
	serve, err := c.serve(ctx, r.App)
	if err != nil {
		return v, err
	}
	if err := known(r.App, f, serve); err != nil {
		return v, err
	}
	var builds []string // the services that compose has to build now
	for _, name := range f.Services() {
		tag := strings.Trim(notInTag.ReplaceAllString(strings.ToLower(name), "-"), "-")
		own := r.App.Slug + strings.TrimSuffix("-"+tag, "-")
		if id := r.Adopt[name]; id != "" {
			fmt.Fprintf(log, "%s: using the image that runs on this machine already\n", name)
			if v.Images[name], err = c.d.adopt(ctx, r.App, id, r.DeploymentID, own, func(neighbor, theirImage) bool { return !f.Built(name) }); err != nil {
				return v, err
			}
			if strings.HasPrefix(v.Images[name], imagePrefix) { // no registry has it
				v.Built = append(v.Built, name)
			}
			continue
		}
		if f.Built(name) {
			v.Images[name] = imagePrefix + own + ":" + strconv.Itoa(r.Number) + "-" + core.NewSecret(10)
			v.Built, builds = append(v.Built, name), append(builds, name)
			continue
		}
		fmt.Fprintf(log, "%s: downloading %s\n", name, f.Image(name))
		if v.Images[name], _, err = c.d.pull(ctx, f.Image(name), log); err != nil {
			return v, err
		}
	}
	if len(builds) == 0 {
		return v, nil
	}
	if err := writeJSON(base+".json", v); err != nil { // so that the images are found again when Gocker is ended meanwhile
		return v, err
	}
	if err := f.Wire(compose.Setup{Literal: true, Kept: true, Images: v.Images, Service: labelService,
		BuildLabels: labels{labelImagePanel: panel, labelImageApp: r.App.ID, labelImageDeployment: r.DeploymentID}}); err != nil {
		return v, err
	}
	raw, err := f.JSON()
	if err != nil {
		return v, err
	}
	if err := w.put(ctx, "", note{"final.json", raw}); err != nil {
		return v, err
	}
	if err := w.signIn(ctx); err != nil {
		return v, err
	}
	env := []string{"DOCKER_CONFIG=" + workDir, "BUILDX_NO_DEFAULT_ATTESTATIONS=1", "BUILDKIT_PROGRESS=plain"}
	said := &limitWatch{Writer: log}
	err = w.run(ctx, "compose build", append(env, late(f, r.Env)...), said, said,
		composeCommand(p, append([]string{"-f", workDir + "/final.json", "--env-file", "/dev/null", "build"}, builds...)...)...)
	if code := (*exitError)(nil); errors.As(err, &code) {
		if said.limited(err) {
			return v, errPullLimit.With(err)
		}
		return v, errBuildFailed.With(err)
	}
	return v, err
}

// late are the variables compose looks up only when it starts containers, except names that would steer it.
func late(f *compose.File, env map[string]string) []string {
	var out []string
	for _, k := range f.Needs() {
		if v, ok := env[k]; ok && envPattern.MatchString(k) && !steersHost(k) {
			out = append(out, k+"="+v)
		}
	}
	return out
}

// Pull is not needed: a project always comes with a compose file.
func (c *Compose) Pull(context.Context, string, io.Writer) (string, error) {
	return "", errArtifactMissing
}

// Start brings the project up as the version says. Containers that stay the same are not touched.
func (c *Compose) Start(ctx context.Context, s core.InstanceSpec) (core.Instance, error) {
	return c.StartLogged(ctx, s, io.Discard)
}

// StartLogged is Start with everything that compose says about it.
func (c *Compose) StartLogged(ctx context.Context, s core.InstanceSpec, log io.Writer) (core.Instance, error) {
	if err := checkSpec(core.InstanceSpec{App: s.App, DeploymentID: s.DeploymentID, Env: s.Env}); err != nil {
		return core.Instance{}, err
	}
	base, v, err := c.load(s.Artifact)
	if err != nil {
		return core.Instance{}, err
	}
	have, err := look(base + ".tar.gz")
	if err != nil {
		return core.Instance{}, err
	}
	e, panel, err := c.connect(ctx)
	if err != nil {
		return core.Instance{}, err
	}
	env := map[string]string{}
	for _, x := range s.Env {
		env[x.Key] = x.Value
	}
	p, err := c.place(ctx, e, panel, s.App, v.File, env)
	if err != nil {
		return core.Instance{}, err
	}
	files := mount{Type: "bind", Source: p.dir, Target: p.dir, ReadOnly: true}
	if !p.kept {
		files = mount{Type: "volume", Source: volumeName(s.App.ID, compose.FilesStore), Target: p.dir}
	}
	now, err := c.parts(ctx, e, panel, s.App.ID)
	if err != nil {
		return core.Instance{}, err
	}
	w, err := c.d.openWorkshop(ctx, e, panel, log, files)
	if err != nil {
		return core.Instance{}, err
	}
	defer w.close(ctx)
	if err := w.fill(ctx, p, base+".tar.gz", have, log); err != nil {
		return core.Instance{}, err
	}
	f, err := w.config(ctx, p, log)
	if err != nil {
		return core.Instance{}, err
	}
	if err := checked(p, f, held(now)...); err != nil {
		return core.Instance{}, err
	}
	if !s.App.Compose.Trusted {
		cmd := []string{"sh", "-c", linkScript, "sh", p.dir}
		for _, b := range f.Binds() {
			cmd = append(cmd, b.Source)
		}
		if err := w.run(ctx, "links", nil, log, log, cmd...); err != nil {
			return core.Instance{}, errComposeLink.With(err)
		}
	}
	serve, err := c.serve(ctx, s.App)
	if err != nil {
		return core.Instance{}, err
	}
	if err := known(s.App, f, serve); err != nil {
		return core.Instance{}, err
	}
	for _, name := range f.Services() {
		if v.Images[name] == "" {
			return core.Instance{}, errArtifactMissing.With(fmt.Errorf("no image for %s", name))
		}
		if _, err := c.d.artifact(ctx, e, panel, core.InstanceSpec{App: s.App, Artifact: v.Images[name]}); err != nil {
			return core.Instance{}, err
		}
	}
	if err := c.d.networkReady(ctx, e, panel, s); err != nil {
		return core.Instance{}, c.d.engineError(err)
	}
	if !p.kept {
		for _, st := range f.Stores() {
			if _, err := e.ensureVolume(ctx, panel, s.App.ID, st.Name); err != nil {
				return core.Instance{}, c.d.engineError(err)
			}
		}
	}
	err = f.Wire(compose.Setup{
		Literal: s.App.Compose.Trusted, Kept: p.kept, Images: v.Images, Serve: serve,
		Labels: panelLabels(panel, labels{labelApp: s.App.ID}), Service: labelService, FileKey: labelFiles, Files: have.filesLabel(f, p.dir),
		Store: func(name string) string { return volumeName(s.App.ID, name) },
	})
	if err != nil {
		return core.Instance{}, err
	}
	f.Finished()
	raw, err := f.JSON()
	if err != nil {
		return core.Instance{}, err
	}
	if err := w.put(ctx, "", note{"final.json", raw}); err != nil {
		return core.Instance{}, err
	}
	err = w.run(ctx, "compose up", late(f, env), log, log,
		composeCommand(p, "-f", workDir+"/final.json", "--env-file", "/dev/null", "up", "-d", "--no-build", "--pull", "never")...)
	if code := (*exitError)(nil); errors.As(err, &code) {
		return core.Instance{}, errComposeUp.With(err)
	}
	if err != nil {
		return core.Instance{}, c.d.engineError(err)
	}
	if now, err = c.parts(ctx, e, panel, s.App.ID); err != nil {
		return core.Instance{}, err
	}
	now = c.dropGone(ctx, e, now, f.Services())
	if err := c.join(ctx, e, panel, s, now, serve); err != nil {
		return core.Instance{}, c.d.engineError(err)
	}
	// Once more: a container that joins another network can get another port on this machine.
	if now, err = c.parts(ctx, e, panel, s.App.ID); err != nil {
		return core.Instance{}, err
	}
	for _, x := range now {
		for _, m := range x.Mounts {
			if m.Type == "volume" && namelessVolume.MatchString(m.Name) {
				fmt.Fprintf(log, "%s keeps data at %s in storage without a name. Give it a name in the compose file, so that backups and moves take it along.\n", x.service(), m.Destination)
			}
		}
	}
	c.stale.Delete(s.App.ID)
	in := c.instance(s.App, now, serve)
	in.DeploymentID = s.DeploymentID
	return in, nil
}

var namelessVolume = lazyre.New(`^[a-f0-9]{64}$`)

// dropGone removes containers of services that the file does not have any more.
func (c *Compose) dropGone(ctx context.Context, e *engine, all []composePart, services []string) []composePart {
	return slices.DeleteFunc(all, func(x composePart) bool {
		if slices.Contains(services, x.service()) {
			return false
		}
		if err := e.callWithin(ctx, stopTimeout+10*time.Second, http.MethodPost, "/containers/"+x.ID+"/stop", url.Values{"t": {"10"}}, nil, nil); err != nil {
			slog.Warn("compose: a part that is not needed any more did not stop", "err", err)
		}
		if err := e.remove(ctx, x.ID); err != nil {
			slog.Warn("compose: a part that is not needed any more was not removed", "err", err)
		}
		return true
	})
}

// KeepsApart is like that of Docker. With Podman the networks that a compose file makes for itself stay open.
func (c *Compose) KeepsApart(ctx context.Context) (bool, error) {
	e, _, err := c.d.connect(ctx)
	if err != nil || e.podman {
		return false, err
	}
	return c.d.KeepsApart(ctx)
}

// join connects the parts that others have to reach with the network all apps share. Compose must not do it: it would
// give them their short names there too, and "web" of one project would answer for "web" of another.
func (c *Compose) join(ctx context.Context, e *engine, panel string, s core.InstanceSpec, all []composePart, serve map[string][]int) error {
	app, network, other := s.App, networkOf(panel, s), networkFor(panel)
	if !s.Apart {
		other = apartFrom(panel)
	}
	names := map[string][]string{} // by container
	for _, x := range all {
		if _, wanted := serve[x.service()]; !wanted {
			continue
		}
		at, ok := x.carrier(all)
		if !ok {
			continue
		}
		names[at.ID] = append(names[at.ID], core.InsideName(app.ID, x.service()))
		if x.service() == app.Compose.Service {
			names[at.ID] = append(names[at.ID], app.Slug)
		}
	}
	for _, x := range all {
		if _, there := x.NetworkSettings.Networks[other]; there {
			if err := e.call(ctx, http.MethodPost, "/networks/"+other+"/disconnect", nil, map[string]any{"Container": x.ID, "Force": true}, nil); err != nil {
				return err
			}
		}
		at, there := x.NetworkSettings.Networks[network]
		want := names[x.ID]
		if len(want) == 0 && !there || there && len(want) > 0 && !slices.ContainsFunc(want, func(n string) bool { return !slices.Contains(at.Aliases, n) }) {
			continue
		}
		if there {
			if err := e.call(ctx, http.MethodPost, "/networks/"+network+"/disconnect", nil, map[string]any{"Container": x.ID, "Force": true}, nil); err != nil {
				return err
			}
		}
		if len(want) == 0 { // nobody needs it there any more
			continue
		}
		if err := e.call(ctx, http.MethodPost, "/networks/"+network+"/connect", nil, map[string]any{"Container": x.ID, "EndpointConfig": endpoint{Aliases: want}}, nil); err != nil {
			return err
		}
	}
	return nil
}

// StartExisting starts all containers of a project again, in the order the project needs.
func (c *Compose) StartExisting(ctx context.Context, id string) (core.Instance, error) {
	app, _, all, err := c.find(ctx, id)
	if err != nil {
		return core.Instance{}, err
	}
	e, panel, err := c.connect(ctx)
	if err != nil {
		return core.Instance{}, err
	}
	if _, stale := c.stale.Load(app.ID); stale || len(all) == 0 { // then Start does it
		return core.Instance{}, core.ErrNotFound
	}
	w, err := c.d.openWorkshop(ctx, e, panel, io.Discard)
	if err != nil {
		return core.Instance{}, err
	}
	defer w.close(ctx)
	var said limited
	// What the project looks like is written on its containers.
	if err := w.run(ctx, "compose start", nil, &said, &said, cliBinary, "compose", "--ansi", "never", "--progress", "plain", "-p", projectName(app), "start"); err != nil {
		return core.Instance{}, errComposeUp.With(fmt.Errorf("%w: %s", err, tail(said.String(), 500)))
	}
	if all, err = c.parts(ctx, e, panel, app.ID); err != nil {
		return core.Instance{}, err
	}
	serve, err := c.serve(ctx, app)
	if err != nil {
		return core.Instance{}, err
	}
	return c.instance(app, all, serve), nil
}

// Stop ends all containers, those first that need the others.
func (c *Compose) Stop(ctx context.Context, id string, grace time.Duration) error {
	_, _, all, err := c.find(ctx, id)
	if err != nil {
		return err
	}
	e, _, err := c.connect(ctx)
	if err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	var failed []error
	for len(all) > 0 {
		needed := map[string]bool{}
		for _, x := range all {
			for _, n := range x.needs() {
				needed[n] = needed[n] || n != x.service()
			}
		}
		now := slices.DeleteFunc(slices.Clone(all), func(x composePart) bool { return needed[x.service()] })
		if len(now) == 0 { // they need each other
			now = all
		}
		errs := make([]error, len(now))
		var wg sync.WaitGroup
		for i, x := range now {
			wg.Go(func() {
				limit := max(grace, 0)
				if x.Config.StopTimeout != nil {
					limit = max(limit, time.Duration(*x.Config.StopTimeout)*time.Second)
				}
				errs[i] = e.callWithin(ctx, limit+stopTimeout, http.MethodPost, "/containers/"+x.ID+"/stop", url.Values{"t": {strconv.Itoa(int((limit + time.Second - 1) / time.Second))}}, nil, nil)
			})
		}
		wg.Wait()
		failed = append(failed, errs...)
		all = slices.DeleteFunc(all, func(x composePart) bool {
			return slices.ContainsFunc(now, func(y composePart) bool { return y.ID == x.ID })
		})
	}
	return c.d.engineError(errors.Join(failed...))
}

// Remove deletes the containers and networks of a project; its storage stays. A project that existed before the panel
// is never removed.
func (c *Compose) Remove(ctx context.Context, id string) error {
	app, _, all, err := c.find(ctx, id)
	if errors.Is(err, core.ErrNotFound) || app.Compose.Project != "" {
		return nil
	}
	if err != nil {
		return err
	}
	e, _, err := c.connect(ctx)
	if err != nil {
		return err
	}
	return c.removeParts(ctx, e, id, projectName(app), all)
}

// EndGone removes what is left of an app that is no longer in the panel, and its storage with data.
func (c *Compose) EndGone(ctx context.Context, appID string, data bool) error {
	if !idPattern.MatchString(appID) {
		return core.ErrNotFound
	}
	e, panel, err := c.connect(ctx)
	if err != nil {
		return err
	}
	all, err := c.parts(ctx, e, panel, appID)
	if err != nil {
		return err
	}
	if len(all) > 0 {
		if err := c.removeParts(ctx, e, appID, all[0].Config.Labels[labelProject], all); err != nil {
			return err
		}
	}
	if !data {
		return nil
	}
	names, err := c.d.StoredVolumes(ctx, appID)
	for _, n := range names {
		err = errors.Join(err, c.d.RemoveVolume(ctx, appID, n))
	}
	return err
}

func (c *Compose) removeParts(ctx context.Context, e *engine, appID, project string, all []composePart) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*stopTimeout)
	defer cancel()
	for _, x := range all {
		c.d.dropStats(x.ID)
		if err := e.remove(ctx, x.ID); err != nil {
			return c.d.engineError(err)
		}
	}
	var nets []struct {
		Id     string
		Labels labels
	}
	if err := e.call(ctx, http.MethodGet, "/networks", withLabels(labels{labelProject: project}), nil, &nets); err != nil {
		return c.d.engineError(err)
	}
	for _, n := range nets {
		if project == "" || n.Labels[labelProject] != project {
			continue
		}
		if err := e.call(ctx, http.MethodDelete, "/networks/"+n.Id, nil, nil, nil); err != nil && !hasStatus(err, http.StatusNotFound) {
			slog.Warn("compose: a network was not removed", "app", appID, "err", err)
		}
	}
	return nil
}

// RemoveArtifact forgets a version and deletes its images as far as nothing uses them.
func (c *Compose) RemoveArtifact(ctx context.Context, artifact string) error {
	base, v, err := c.load(artifact)
	if err != nil {
		return nil // it is gone
	}
	id := artifactPattern.FindStringSubmatch(artifact)[1]
	app, err := c.o.Store.App(ctx, id)
	if err != nil {
		return err
	}
	var failed []error
	for name, image := range v.Images {
		err := c.d.RemoveArtifact(ctx, image)
		// Others may use a downloaded image, and a project that existed before goes on when we forget it.
		if errors.Is(err, core.ErrNotFound) || (errors.Is(err, errArtifactInUse) && (!slices.Contains(v.Built, name) || app.Compose.Project != "")) {
			continue
		}
		failed = append(failed, err)
	}
	if err := errors.Join(failed...); err != nil {
		return err
	}
	for _, end := range []string{".json", ".tar.gz"} {
		if err := os.Remove(base + end); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	_ = os.Remove(filepath.Dir(base)) // only when it was the last one
	return nil
}

// KeepsData: two copies of a project never run at the same time.
func (c *Compose) KeepsData(context.Context, string, []core.Volume) (bool, error) { return true, nil }

// Bring makes a version available that runs on another machine now. It returns the version for deploymentID.
func (c *Compose) Bring(ctx context.Context, from *Compose, app core.App, artifact, deploymentID string, log io.Writer) (string, error) {
	base, v, err := c.load(artifact)
	if err != nil {
		return "", err
	}
	next := composeArtifact(app.ID, deploymentID)
	to, err := c.stored(next)
	if err != nil {
		return "", err
	}
	for _, name := range slices.Sorted(maps.Keys(v.Images)) {
		image := v.Images[name]
		if !slices.Contains(v.Built, name) {
			fmt.Fprintf(log, "%s: downloading %s\n", name, image)
			if _, _, err := c.d.pull(ctx, image, log); err == nil {
				continue
			} else if ctx.Err() != nil {
				return "", err
			}
		}
		fmt.Fprintf(log, "%s: copying the image\n", name)
		if err := copyImageOver(ctx, from.d, c.d, image); err != nil {
			return "", err
		}
	}
	if err := errors.Join(copyVersion(base+".tar.gz", to+".tar.gz"), writeJSON(to+".json", v)); err != nil {
		_ = os.Remove(to + ".tar.gz")
		_ = os.Remove(to + ".json")
		return "", err
	}
	return next, nil
}

// Unpack lays the files of a version into dir, so that it can be built again.
func (c *Compose) Unpack(ctx context.Context, artifact, dir string) error {
	base, _, err := c.load(artifact)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	f, zip, err := openPacked(base + ".tar.gz")
	if err != nil {
		return err
	}
	defer f.Close()
	return extractTree(ctx, root, zip)
}

func copyImageOver(ctx context.Context, from, to *Docker, image string) error {
	in, err := from.SaveImage(ctx, image)
	if err != nil {
		return err
	}
	defer in.Close()
	return to.LoadImage(ctx, image, in)
}

// ID of an instance, or of one service of it: "app_x/web".
func splitID(id string) (app, service string) {
	app, service, _ = strings.Cut(id, "/")
	return app, service
}

// Exec runs a command in one service, or in the one that answers the visitors.
func (c *Compose) Exec(ctx context.Context, id string, s core.ExecSpec) (int, error) {
	x, err := c.one(ctx, id)
	if err != nil {
		return 0, err
	}
	return c.d.Exec(ctx, x.ID, s)
}

// Part implements core.Grouper.
func (c *Compose) Part(ctx context.Context, id, service string) (core.Part, error) {
	if service != "" {
		id += "/" + service
	}
	x, err := c.one(ctx, id)
	p := core.Part{ID: x.ID, Kept: []string{}}
	for _, m := range x.Mounts {
		if m.Type == "volume" && !namelessVolume.MatchString(m.Name) { // files that come with the code are mounted too
			p.Kept = append(p.Kept, m.Destination)
		}
	}
	return p, err
}

// Files implements core.Filer, with the container that Part found.
func (c *Compose) Files(ctx context.Context, container, dir string) ([]core.File, bool, error) {
	return c.d.Files(ctx, container, dir)
}

// PutFile implements core.FileWriter, as MakeFolder and DeleteFile do.
func (c *Compose) PutFile(ctx context.Context, container, dir, name string, size int64, replace bool, from io.Reader) (bool, error) {
	return c.d.PutFile(ctx, container, dir, name, size, replace, from)
}

func (c *Compose) MakeFolder(ctx context.Context, container, dir, name string) (bool, error) {
	return c.d.MakeFolder(ctx, container, dir, name)
}

func (c *Compose) DeleteFile(ctx context.Context, container, path string) error {
	return c.d.DeleteFile(ctx, container, path)
}

func (c *Compose) one(ctx context.Context, id string) (composePart, error) {
	app, service, all, err := c.find(ctx, id)
	if err != nil {
		return composePart{}, err
	}
	if service == "" {
		service = app.Compose.Service
	}
	for _, up := range []bool{true, false} {
		for _, x := range all {
			if (service == "" || x.service() == service) && x.State.Running == up {
				return x, nil
			}
		}
	}
	return composePart{}, core.ErrNotFound
}

// Stats adds up what all containers of the project use.
func (c *Compose) Stats(ctx context.Context, id string) (core.InstanceStats, error) {
	var sum core.InstanceStats
	_, service, all, err := c.find(ctx, id)
	if err != nil {
		return sum, err
	}
	all = slices.DeleteFunc(all, func(x composePart) bool { return !x.State.Running || (service != "" && x.service() != service) })
	got, errs := make([]core.InstanceStats, len(all)), make([]error, len(all))
	var wg sync.WaitGroup
	for i, x := range all {
		wg.Go(func() { got[i], errs[i] = c.d.Stats(ctx, x.ID) })
	}
	wg.Wait()
	limited := len(all) > 0
	for i, s := range got {
		if errs[i] != nil && !errors.Is(errs[i], core.ErrNotFound) {
			return sum, errs[i]
		}
		sum.CPUPercent += s.CPUPercent
		sum.MemoryBytes += s.MemoryBytes
		sum.MemoryLimit += s.MemoryLimit
		sum.NetRxBytes += s.NetRxBytes
		sum.NetTxBytes += s.NetTxBytes
		limited = limited && s.MemoryLimit > 0
	}
	if !limited { // a sum over some of them would be misleading
		sum.MemoryLimit = 0
	}
	return sum, nil
}

func (c *Compose) realVolume(ctx context.Context, appID, name string) (e *engine, panel, full string, err error) {
	app, err := c.o.Store.App(ctx, appID)
	if err != nil {
		return nil, "", "", err
	}
	e, panel, err = c.connect(ctx)
	if err != nil || app.Compose.Project == "" {
		return e, panel, "", err
	}
	found, err := projectVolumes(ctx, e, app.Compose.Project)
	if err != nil {
		return nil, "", "", c.d.engineError(err)
	}
	if full, ok := found[name]; ok {
		return e, panel, full, nil
	}
	return nil, "", "", core.ErrNotFound
}

func (c *Compose) ReadVolume(ctx context.Context, appID, name string) (io.ReadCloser, error) {
	e, panel, full, err := c.realVolume(ctx, appID, name)
	if err != nil {
		return nil, err
	}
	if full == "" {
		return c.d.ReadVolume(ctx, appID, name)
	}
	return c.d.readFrom(ctx, e, panel, full)
}

func (c *Compose) WriteVolume(ctx context.Context, appID, name string, r io.Reader) error {
	e, panel, full, err := c.realVolume(ctx, appID, name)
	if err != nil {
		return err
	}
	if full == "" {
		if name == compose.FilesStore { // the files of another version may be among them now
			c.stale.Store(appID, true)
		}
		return c.d.WriteVolume(ctx, appID, name, r)
	}
	return c.d.writeTo(ctx, e, panel, full, r)
}

// RemoveVolume never deletes what belongs to a project that existed before.
func (c *Compose) RemoveVolume(ctx context.Context, appID, name string) error {
	return c.d.RemoveVolume(ctx, appID, name) // its names differ from those of such projects
}
