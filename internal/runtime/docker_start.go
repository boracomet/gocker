package runtime

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

type (
	portBinding struct {
		HostIp   string
		HostPort string
	}
	mount struct {
		Type          string
		Source        string
		Target        string
		ReadOnly      bool
		VolumeOptions *volumeOptions `json:",omitempty"` // engines refuse it next to a folder
		BindOptions   *bindOptions   `json:",omitempty"`
	}
	bindOptions   struct{ Propagation string }
	volumeOptions struct{ Labels labels }
	logConfig     struct {
		Type   string
		Config map[string]string
	}
	hostConfig struct {
		NetworkMode   string
		PortBindings  map[string][]portBinding `json:",omitempty"`
		Mounts        []mount                  `json:",omitempty"`
		Memory        int64                    `json:",omitempty"`
		MemorySwap    int64                    `json:",omitempty"`
		NanoCpus      int64                    `json:",omitempty"`
		PidsLimit     int64
		CapDrop       []string
		CapAdd        []string `json:",omitempty"`
		SecurityOpt   []string
		RestartPolicy *struct{ Name string } `json:",omitempty"`
		LogConfig     *logConfig             `json:",omitempty"`
		Init          *bool                  `json:",omitempty"`
		UsernsMode    string                 `json:",omitempty"`
	}
	endpoint      struct{ Aliases []string }
	createRequest struct {
		Image            string
		Entrypoint       []string `json:",omitempty"`
		Cmd              []string `json:",omitempty"`
		Env              []string `json:",omitempty"`
		User             string   `json:",omitempty"`
		WorkingDir       string   `json:",omitempty"`
		Labels           labels
		ExposedPorts     map[string]struct{} `json:",omitempty"`
		HostConfig       hostConfig
		NetworkingConfig *struct{ EndpointsConfig map[string]endpoint } `json:",omitempty"`
	}
)

// droppedCaps are rights that web apps and databases do not use: making devices, raw network packets
// (which could fake another app's address), writing audit records and handing out rights through files.
// The rest of Docker's default set stays, because images like postgres and nginx start as root and then step down.
var droppedCaps = []string{"MKNOD", "NET_RAW", "AUDIT_WRITE", "SETFCAP"}

func (d *Docker) createRequest(e *engine, panel string, s core.InstanceSpec, img image, cores int, folders []string) createRequest {
	r := createRequest{
		Image:  s.Artifact,
		Labels: panelLabels(panel, labels{labelApp: s.App.ID, labelDeployment: s.DeploymentID}),
		HostConfig: hostConfig{
			NetworkMode: networkOf(panel, s),
			PidsLimit:   512,
			CapDrop:     droppedCaps,
			SecurityOpt: []string{"no-new-privileges"},
			LogConfig:   &logConfig{Type: "json-file", Config: map[string]string{"max-size": "10m", "max-file": "3"}},
			Init:        new(true),
		},
	}
	r.HostConfig.RestartPolicy = &struct{ Name string }{"unless-stopped"}
	r.NetworkingConfig = &struct{ EndpointsConfig map[string]endpoint }{map[string]endpoint{networkOf(panel, s): {Aliases: []string{s.App.Slug}}}}
	if e.podman { // it knows no file count
		r.HostConfig.LogConfig.Config = map[string]string{"max-size": "10m"}
	}
	if s.App.RunCmd != "" && !img.adopted(panel) { // that one has the right command already
		// Instead of the image's entrypoint: that one could take the command as its own arguments.
		r.Entrypoint, r.Cmd = []string{"sh", "-c"}, []string{s.App.RunCmd}
	}
	if m := int64(s.App.MemoryMB) << 20; m > 0 {
		r.HostConfig.Memory, r.HostConfig.MemorySwap = m, m // equal values mean: no swap
	}
	if c := s.App.CPUMilli; c > 0 {
		if cores > 0 { // the engine refuses more than the machine has
			c = min(c, cores*1000)
		}
		r.HostConfig.NanoCpus = int64(c) * 1e6
	}
	for _, v := range s.Env {
		if s.App.Port == 0 || v.Key != "PORT" {
			r.Env = append(r.Env, v.Key+"="+v.Value)
		}
	}
	if p := s.App.Port; p > 0 {
		r.Env = append(r.Env, "PORT="+strconv.Itoa(p)) // must be the port we publish
		key := strconv.Itoa(p) + "/tcp"
		r.ExposedPorts = map[string]struct{}{key: {}}
		r.HostConfig.PortBindings = map[string][]portBinding{key: {{HostIp: "127.0.0.1"}}} // no port = a free one
	}
	var more []string
	for _, key := range s.Open {
		if _, there := r.ExposedPorts[key]; there {
			continue
		}
		if more = append(more, key); r.ExposedPorts == nil {
			r.ExposedPorts, r.HostConfig.PortBindings = map[string]struct{}{}, map[string][]portBinding{}
		}
		r.ExposedPorts[key], r.HostConfig.PortBindings[key] = struct{}{}, []portBinding{{HostIp: "127.0.0.1"}}
	}
	if len(more) > 0 {
		r.Labels[labelPorts] = strings.Join(more, ",")
	}
	volumes := slices.Clone(s.Volumes)
	for _, f := range folders {
		volumes = append(volumes, core.Volume{Name: autoVolume(f), Path: f})
	}
	for _, v := range volumes {
		m := mount{Type: "volume", Source: volumeName(s.App.ID, v.Name), Target: v.Path, VolumeOptions: &volumeOptions{volumeLabels(panel, s.App.ID, v.Name)}}
		r.HostConfig.Mounts = append(r.HostConfig.Mounts, m)
	}
	for _, f := range s.Folders { // unlike the short form of Docker, a mount fails when the folder is not there
		r.HostConfig.Mounts = append(r.HostConfig.Mounts, mount{Type: "bind", Source: f.Real, Target: f.Path, ReadOnly: f.ReadOnly, BindOptions: &bindOptions{"rprivate"}})
	}
	if len(s.Folders) > 0 {
		r.Labels[labelFolders] = folderLabel(s.Folders)
		r.HostConfig.RestartPolicy = nil // the panel starts it again, and looks at the folders before
	}
	return r
}

// Start creates and starts a container. If anything fails, nothing is left behind.
func (d *Docker) Start(ctx context.Context, s core.InstanceSpec) (core.Instance, error) {
	m, err := d.assemble(ctx, s, nil)
	if err != nil {
		return core.Instance{}, err
	}
	var stopped []string // other versions of the app
	fail := func(err error) (core.Instance, error) {
		m.undo(stopped)
		return core.Instance{}, d.startError(err)
	}
	if stopped, err = d.stopWriters(ctx, m.e, m.panel, s.App.ID, m.id, m.folders); err != nil {
		return fail(err)
	}
	if err := m.e.call(ctx, http.MethodPost, "/containers/"+m.id+"/start", nil, nil, nil); err != nil {
		return fail(err)
	}
	c, err := m.e.inspect(context.WithoutCancel(ctx), m.id)
	if err != nil {
		return fail(err)
	}
	return d.here(c.instance()), nil
}

// longest is for requests whose real limit is the context.
const longest = 24 * time.Hour

// Prepare runs a command in a container that is like those of the app, except that nobody can reach it.
func (d *Docker) Prepare(ctx context.Context, s core.InstanceSpec, cmd string, out io.Writer) (int, error) {
	m, err := d.assemble(ctx, s, func(panel string, r *createRequest) {
		r.Entrypoint, r.Cmd = []string{"sh", "-c"}, []string{cmd}
		r.Labels = panelLabels(panel, labels{labelHelper: "before"})
		r.ExposedPorts, r.HostConfig.PortBindings, r.HostConfig.RestartPolicy, r.NetworkingConfig = nil, nil, nil, nil
	})
	if err != nil {
		return 0, err
	}
	d.mu.Lock()
	d.helpers[m.id] = true // so that nobody takes it for one that was left behind
	d.mu.Unlock()
	defer d.dropHelper(ctx, m.e, m.id)
	if err := m.e.call(ctx, http.MethodPost, "/containers/"+m.id+"/start", nil, nil, nil); err != nil {
		m.undo(nil) // the storage too, when it is new
		if err = d.startError(err); errors.Is(err, errCommandMissing) {
			return 0, errNoShell.With(err)
		}
		return 0, err
	}
	said, err := d.openLogs(ctx, m.e, container{ID: m.id}, false, false, url.Values{"follow": {"1"}, "tail": {"all"}})
	if err == nil {
		_, err = io.Copy(out, said) // until the command ends
		said.Close()
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn("docker: the output of a command was not read to its end", "app", s.App.ID, "err", err)
	}
	var end struct{ StatusCode int }
	err = m.e.callWithin(ctx, longest, http.MethodPost, "/containers/"+m.id+"/wait", nil, nil, &end)
	if ctx.Err() != nil { // a moment to finish what it is writing
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
		defer cancel()
		_ = m.e.callWithin(bg, stopTimeout, http.MethodPost, "/containers/"+m.id+"/stop", url.Values{"t": {"5"}}, nil, nil)
		return 0, ctx.Err()
	}
	return end.StatusCode, d.engineError(err)
}

// Sandbox starts a container like those of the app that has no network and none of the app's storage. What the image
// itself wants to keep goes into volumes without a name, which are deleted with the container.
func (d *Docker) Sandbox(ctx context.Context, s core.InstanceSpec) (string, func(), error) {
	s.Volumes, s.Folders = nil, nil
	if err := checkSpec(s); err != nil {
		return "", nil, err
	}
	if !imagePattern.MatchString(s.Artifact) {
		return "", nil, errArtifactMissing
	}
	e, panel, err := d.connect(ctx)
	if err != nil {
		return "", nil, err
	}
	img, err := d.artifact(ctx, e, panel, s)
	if err != nil {
		return "", nil, err
	}
	r := d.createRequest(e, panel, s, img, e.cores(ctx, s.App), nil)
	r.Labels = panelLabels(panel, labels{labelHelper: helperSandbox})
	r.HostConfig.NetworkMode = "none"
	r.ExposedPorts, r.HostConfig.PortBindings, r.HostConfig.RestartPolicy, r.NetworkingConfig = nil, nil, nil, nil
	id, err := e.create(ctx, "gocker-"+s.App.Slug+"-"+core.NewSecret(5), r)
	if err != nil {
		return "", nil, d.startError(err)
	}
	d.mu.Lock()
	d.helpers[id] = true // so that nobody takes it for one that was left behind
	d.mu.Unlock()
	drop := sync.OnceFunc(func() {
		d.mu.Lock()
		delete(d.helpers, id)
		d.mu.Unlock()
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
		defer cancel()
		if err := e.removeWhole(bg, id); err != nil {
			slog.Warn("docker: could not remove a container that was started for a trial", "err", err)
		}
	})
	err = e.putConfigs(ctx, id, img.Config.WorkingDir, s.Files)
	if err == nil {
		err = e.call(ctx, http.MethodPost, "/containers/"+id+"/start", nil, nil, nil)
	}
	if err != nil {
		drop()
		return "", nil, d.startError(err)
	}
	return id, drop, nil
}

// cores tells how many the machine has when an app may only use some: the engine refuses more than there are.
func (e *engine) cores(ctx context.Context, app core.App) int {
	if app.CPUMilli == 0 {
		return 0
	}
	var info struct{ NCPU int }
	if err := e.call(ctx, http.MethodGet, "/info", nil, nil, &info); err != nil {
		return 0
	}
	return info.NCPU
}

// assembled is a container that was created with everything it needs and does not run yet.
type assembled struct {
	e       *engine
	panel   string
	id      string
	folders []string               // in which the image itself keeps data
	undo    func(stopped []string) // removes what was created and starts the containers in stopped again
}

// assemble creates a container for s. change may alter what is asked of the engine. If anything fails, nothing is left.
func (d *Docker) assemble(ctx context.Context, s core.InstanceSpec, change func(panel string, r *createRequest)) (m assembled, err error) {
	if err := checkSpec(s); err != nil {
		return m, err
	}
	if !imagePattern.MatchString(s.Artifact) {
		return m, errArtifactMissing
	}
	e, panel, err := d.connect(ctx)
	if err != nil {
		return m, err
	}
	if err := d.checkFolders(ctx, e, s.Folders); err != nil {
		return m, err
	}
	img, err := d.artifact(ctx, e, panel, s)
	if err != nil {
		return m, err
	}
	taken := slices.Clone(s.Volumes)
	for _, f := range s.Folders {
		taken = append(taken, core.Volume{Path: f.Path})
	}
	folders := img.dataFolders(taken)
	if err := d.networkReady(ctx, e, panel, s); err != nil {
		return m, d.engineError(err)
	}
	cores := e.cores(ctx, s.App)

	// From here on things are created. Cleaning up must work even when the person has cancelled.
	var fresh, empty []core.Volume // created a moment ago; those without content still belong to root
	id := ""
	undo := func(stopped []string) {
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
		defer cancel()
		if id != "" {
			_ = e.remove(bg, id)
		}
		for _, v := range fresh {
			_ = e.call(bg, http.MethodDelete, "/volumes/"+volumeName(s.App.ID, v.Name), nil, nil, nil)
		}
		for _, other := range stopped {
			if err := e.call(bg, http.MethodPost, "/containers/"+other+"/start", nil, nil, nil); err != nil {
				slog.Warn("docker: could not start the earlier version again", "app", s.App.ID, "err", err)
			}
		}
	}
	defer func() {
		if err != nil {
			undo(nil)
		}
	}()
	for _, v := range s.Volumes {
		created, err := e.ensureVolume(ctx, panel, s.App.ID, v.Name)
		if err != nil {
			return m, d.engineError(err)
		}
		if !created {
			continue
		}
		fresh = append(fresh, v)
		filled, err := d.takeOver(ctx, e, panel, s.App.ID, v)
		if err != nil {
			return m, d.startError(err)
		}
		if !filled {
			empty = append(empty, v)
		}
	}
	for _, f := range folders {
		v := core.Volume{Name: autoVolume(f), Path: f}
		created, err := e.ensureVolume(ctx, panel, s.App.ID, v.Name)
		if err != nil {
			return m, d.engineError(err)
		}
		if created { // the engine fills it from the image, with the right owner
			fresh = append(fresh, v)
		}
	}
	r := d.createRequest(e, panel, s, img, cores, folders)
	if change != nil {
		change(panel, &r)
	}
	id, err = e.create(ctx, "gocker-"+s.App.Slug+"-"+core.NewSecret(5), r)
	if err != nil {
		return m, d.startError(err)
	}
	if err := e.giveVolumes(ctx, id, empty); err != nil {
		return m, d.startError(err)
	}
	if err := e.putConfigs(ctx, id, img.Config.WorkingDir, s.Files); err != nil {
		return m, d.startError(err)
	}
	return assembled{e: e, panel: panel, id: id, folders: folders, undo: undo}, nil
}

// artifact returns the image of an instance. A downloaded one that somebody cleaned up is downloaded again; one
// built here has to be this app's own.
func (d *Docker) artifact(ctx context.Context, e *engine, panel string, s core.InstanceSpec) (image, error) {
	name, _ := splitImage(s.Artifact)
	built := reservedName(name)
	i, err := e.image(ctx, s.Artifact)
	if hasStatus(err, http.StatusNotFound) && !built {
		if err := d.pullImage(ctx, e, s.Artifact, nil); err != nil {
			return i, err
		}
		i, err = e.image(ctx, s.Artifact)
	}
	switch {
	case hasStatus(err, http.StatusNotFound):
		return i, errArtifactMissing.With(err)
	case err != nil:
		return i, d.engineError(err)
	case built && (i.Config.Labels[labelImagePanel] != panel || i.Config.Labels[labelImageApp] != cmp.Or(s.MadeFor, s.App.ID)):
		return i, errArtifactMissing.With(errors.New("the image was built for another app"))
	}
	return i, nil
}

func (e *engine) create(ctx context.Context, name string, r createRequest) (string, error) {
	var out struct {
		Id       string
		Warnings []string
	}
	q := url.Values{"name": {name}}
	err := e.call(ctx, http.MethodPost, "/containers/create", q, r, &out)
	var a *apiError
	if e.podman && errors.As(err, &a) && strings.Contains(a.Message, "container-init") {
		r.HostConfig.Init = nil // Podman without its small init program
		err = e.call(ctx, http.MethodPost, "/containers/create", q, r, &out)
	}
	if err == nil && !containerID.MatchString(out.Id) {
		err = errors.New("the engine returned no container ID")
	}
	for _, w := range out.Warnings { // for example that this machine cannot limit memory
		slog.Warn("docker: the engine did not take over every setting", "container", name, "warning", w)
	}
	return out.Id, err
}

// startError picks the sentence that fits what the engine said.
func (d *Docker) startError(err error) error {
	var known *core.Error
	if errors.As(err, &known) {
		return err
	}
	var a *apiError
	if !errors.As(err, &a) {
		return d.engineError(err)
	}
	m := strings.ToLower(a.Message)
	switch {
	case a.Status == http.StatusNotFound && strings.Contains(m, "image"):
		return errArtifactMissing.With(err)
	case strings.Contains(m, "bind source path") || strings.Contains(m, "mounts denied") || strings.Contains(m, "is not shared from the host"):
		return errFolderHidden.With(err)
	case strings.Contains(m, "executable file not found") || strings.Contains(m, "no such file or directory"):
		return errCommandMissing.With(err)
	}
	return errStartFailed.With(err)
}

// networkReady makes sure the network of an app is there, and that visitors find the app in it.
func (d *Docker) networkReady(ctx context.Context, e *engine, panel string, s core.InstanceSpec) error {
	if err := d.ensureNetwork(ctx, e, panel, networkOf(panel, s)); err != nil || !s.Apart {
		return err
	}
	front, err := e.inspect(ctx, frontName(panel))
	if hasStatus(err, http.StatusNotFound) { // visitors come through the panel's machine
		return nil
	}
	if err != nil {
		return err
	}
	return letFrontIn(ctx, e, panel, front)
}

// letFrontIn connects the front of a server with the network of the apps that are kept apart.
func letFrontIn(ctx context.Context, e *engine, panel string, front container) error {
	name := apartFrom(panel)
	if _, there := front.NetworkSettings.Networks[name]; there || !front.Config.Labels.ours(panel) || front.Config.Labels[labelFront] == "" {
		return nil
	}
	err := e.call(ctx, http.MethodPost, "/networks/"+name+"/connect", nil, map[string]any{"Container": front.ID}, nil)
	if hasStatus(err, http.StatusNotFound) { // no such app here so far
		return nil
	}
	return err
}

func (d *Docker) ensureNetwork(ctx context.Context, e *engine, panel, networkName string) error {
	select {
	case d.netLock <- struct{}{}:
		defer func() { <-d.netLock }()
	case <-ctx.Done():
		return ctx.Err()
	}
	err := e.call(ctx, http.MethodGet, "/networks/"+networkName, nil, nil, nil)
	if !hasStatus(err, http.StatusNotFound) {
		return err
	}
	want := map[string]any{"Name": networkName, "Driver": "bridge", "CheckDuplicate": true, "Labels": panelLabels(panel, nil)}
	apart := e.podman && networkName == apartFrom(panel)
	if apart { // before version 6 it lets every network reach the others by their addresses
		want["Options"] = map[string]string{"isolate": "strict"}
	}
	err = e.call(ctx, http.MethodPost, "/networks/create", nil, want, nil)
	if hasStatus(err, http.StatusConflict) { // another panel was faster
		return nil
	}
	if known := (*apiError)(nil); apart && errors.As(err, &known) {
		return errOldPodman.With(err)
	}
	return err
}

var errOldPodman = core.Unavailable("podman_too_old", core.T(
	"This Podman cannot keep a preview away from the other apps, so the preview was not started. Update Podman, then publish it again.",
	"Bu Podman sürümü bir önizlemeyi diğer uygulamalardan ayrı tutamıyor, bu yüzden önizleme başlatılmadı. Podman'ı güncelleyip yeniden yayınlayın."))

// KeepsApart tells whether an app that is started with InstanceSpec.Apart is really kept away from the others. That is
// not so on a Mac or Windows, where a container reaches whatever listens on the computer itself, and with Docker
// Desktop, which also lets it into other networks.
func (d *Docker) KeepsApart(ctx context.Context) (bool, error) {
	if d.opts.Dial == nil && !ownKernel(goruntime.GOOS) {
		return false, nil // known also while the engine is off
	}
	e, _, err := d.connect(ctx)
	if err != nil {
		return false, err
	}
	return !e.desktop, nil
}

// ownKernel tells whether containers run directly on this system, and not in a small virtual machine.
func ownKernel(goos string) bool { return goos == "linux" || goos == "freebsd" }
