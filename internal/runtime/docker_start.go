package runtime

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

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
	}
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

func (d *Docker) createRequest(e *engine, panel string, s core.InstanceSpec, cores int, folders []string) createRequest {
	r := createRequest{
		Image:  s.Artifact,
		Labels: panelLabels(panel, labels{labelApp: s.App.ID, labelDeployment: s.DeploymentID}),
		HostConfig: hostConfig{
			NetworkMode: networkFor(panel),
			PidsLimit:   512,
			CapDrop:     droppedCaps,
			SecurityOpt: []string{"no-new-privileges"},
			LogConfig:   &logConfig{Type: "json-file", Config: map[string]string{"max-size": "10m", "max-file": "3"}},
			Init:        new(true),
		},
	}
	r.HostConfig.RestartPolicy = &struct{ Name string }{"unless-stopped"}
	r.NetworkingConfig = &struct{ EndpointsConfig map[string]endpoint }{map[string]endpoint{networkFor(panel): {Aliases: []string{s.App.Slug}}}}
	if e.podman { // it knows no file count
		r.HostConfig.LogConfig.Config = map[string]string{"max-size": "10m"}
	}
	if s.App.RunCmd != "" {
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
	volumes := slices.Clone(s.Volumes)
	for _, f := range folders {
		volumes = append(volumes, core.Volume{Name: autoVolume(f), Path: f})
	}
	for _, v := range volumes {
		m := mount{Type: "volume", Source: volumeName(s.App.ID, v.Name), Target: v.Path, VolumeOptions: &volumeOptions{volumeLabels(panel, s.App.ID, v.Name)}}
		r.HostConfig.Mounts = append(r.HostConfig.Mounts, m)
	}
	return r
}

// Start creates and starts a container. If anything fails, nothing is left behind.
func (d *Docker) Start(ctx context.Context, s core.InstanceSpec) (core.Instance, error) {
	if err := checkSpec(s); err != nil {
		return core.Instance{}, err
	}
	if !imagePattern.MatchString(s.Artifact) {
		return core.Instance{}, errArtifactMissing
	}
	e, panel, err := d.connect(ctx)
	if err != nil {
		return core.Instance{}, err
	}
	img, err := d.artifact(ctx, e, panel, s)
	if err != nil {
		return core.Instance{}, err
	}
	folders := img.dataFolders(s.Volumes)
	if err := d.ensureNetwork(ctx, e, panel); err != nil {
		return core.Instance{}, d.engineError(err)
	}
	cores := 0
	if s.App.CPUMilli > 0 {
		var info struct{ NCPU int }
		if err := e.call(ctx, http.MethodGet, "/info", nil, nil, &info); err == nil {
			cores = info.NCPU
		}
	}

	// From here on things are created. Cleaning up must work even when the person has cancelled.
	bg := context.WithoutCancel(ctx)
	var fresh, empty []core.Volume // created a moment ago; those without content still belong to root
	var stopped []string           // other versions of the app
	id := ""
	ok := false
	defer func() {
		if ok {
			return
		}
		bg, cancel := context.WithTimeout(bg, stopTimeout)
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
	}()
	for _, v := range s.Volumes {
		created, err := e.ensureVolume(ctx, panel, s.App.ID, v.Name)
		if err != nil {
			return core.Instance{}, d.engineError(err)
		}
		if !created {
			continue
		}
		fresh = append(fresh, v)
		filled, err := d.takeOver(ctx, e, panel, s.App.ID, v)
		if err != nil {
			return core.Instance{}, d.startError(err)
		}
		if !filled {
			empty = append(empty, v)
		}
	}
	for _, f := range folders {
		v := core.Volume{Name: autoVolume(f), Path: f}
		created, err := e.ensureVolume(ctx, panel, s.App.ID, v.Name)
		if err != nil {
			return core.Instance{}, d.engineError(err)
		}
		if created { // the engine fills it from the image, with the right owner
			fresh = append(fresh, v)
		}
	}
	id, err = e.create(ctx, "gocker-"+s.App.Slug+"-"+core.NewSecret(5), d.createRequest(e, panel, s, cores, folders))
	if err != nil {
		return core.Instance{}, d.startError(err)
	}
	if err := e.giveVolumes(ctx, id, empty); err != nil {
		return core.Instance{}, d.startError(err)
	}
	if stopped, err = d.stopWriters(ctx, e, panel, s.App.ID, id, folders); err != nil {
		return core.Instance{}, d.startError(err)
	}
	if err := e.call(ctx, http.MethodPost, "/containers/"+id+"/start", nil, nil, nil); err != nil {
		return core.Instance{}, d.startError(err)
	}
	c, err := e.inspect(bg, id)
	if err != nil {
		return core.Instance{}, d.startError(err)
	}
	ok = true
	return d.here(c.instance()), nil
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
	case built && (i.Config.Labels[labelImagePanel] != panel || i.Config.Labels[labelImageApp] != s.App.ID):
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
	case strings.Contains(m, "executable file not found") || strings.Contains(m, "no such file or directory"):
		return errCommandMissing.With(err)
	}
	return errStartFailed.With(err)
}

func (d *Docker) ensureNetwork(ctx context.Context, e *engine, panel string) error {
	select {
	case d.netLock <- struct{}{}:
		defer func() { <-d.netLock }()
	case <-ctx.Done():
		return ctx.Err()
	}
	networkName := networkFor(panel)
	err := e.call(ctx, http.MethodGet, "/networks/"+networkName, nil, nil, nil)
	if !hasStatus(err, http.StatusNotFound) {
		return err
	}
	err = e.call(ctx, http.MethodPost, "/networks/create", nil, map[string]any{
		"Name": networkName, "Driver": "bridge", "CheckDuplicate": true, "Labels": panelLabels(panel, nil),
	}, nil)
	if hasStatus(err, http.StatusConflict) { // another panel was faster
		return nil
	}
	return err
}
