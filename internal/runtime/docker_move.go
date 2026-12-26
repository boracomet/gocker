package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// Machine describes the computer an engine runs on.
type Machine struct {
	ID       string // of the engine; two addresses can lead to the same one
	Platform string // e.g. "linux/amd64"
	Name     string
	Cores    int
	Memory   uint64
}

// Machine asks the engine about its computer.
func (d *Docker) Machine(ctx context.Context) (Machine, error) {
	e, _, err := d.connect(ctx)
	if err != nil {
		return Machine{}, err
	}
	var info struct {
		ID, OSType, Architecture, Name string
		NCPU                           int
		MemTotal                       uint64
	}
	if err := e.call(ctx, http.MethodGet, "/info", nil, nil, &info); err != nil {
		return Machine{}, d.engineError(err)
	}
	arch := map[string]string{"x86_64": "amd64", "aarch64": "arm64"}[info.Architecture]
	if arch == "" {
		arch = info.Architecture
	}
	return Machine{ID: info.ID, Platform: info.OSType + "/" + arch, Name: info.Name, Cores: info.NCPU, Memory: info.MemTotal}, nil
}

// StoredVolumes names all storage of an app on this engine, also what images asked for by themselves.
func (d *Docker) StoredVolumes(ctx context.Context, appID string) ([]string, error) {
	if !idPattern.MatchString(appID) {
		return nil, core.ErrNotFound
	}
	e, panel, err := d.connect(ctx)
	if err != nil {
		return nil, err
	}
	var found struct {
		Volumes []struct {
			Name   string
			Labels labels
		}
	}
	if err := e.call(ctx, http.MethodGet, "/volumes", withLabels(panelLabels(panel, labels{labelApp: appID})), nil, &found); err != nil {
		return nil, d.engineError(err)
	}
	var out []string
	for _, v := range found.Volumes {
		if name := v.Labels[labelVolume]; v.Labels.ours(panel) && v.Labels[labelApp] == appID && v.Name == volumeName(appID, name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// Stored is one storage of an app on an engine.
type Stored struct {
	Name string
	Size int64 // bytes, -1 = the engine does not say
}

// StoredOf lists the storage of every app that known does not know, by app.
func (d *Docker) StoredOf(ctx context.Context, known func(appID string) bool) (map[string][]Stored, error) {
	e, panel, err := d.connect(ctx)
	if err != nil {
		return nil, err
	}
	type volume struct {
		Name      string
		Labels    labels
		UsageData *struct{ Size int64 }
	}
	var found, sized struct{ Volumes []volume }
	if err := e.call(ctx, http.MethodGet, "/volumes", withLabels(panelLabels(panel, nil)), nil, &found); err != nil {
		return nil, d.engineError(err)
	}
	mine := slices.DeleteFunc(found.Volumes, func(v volume) bool {
		app := v.Labels[labelApp]
		return !v.Labels.ours(panel) || !idPattern.MatchString(app) || v.Name != volumeName(app, v.Labels[labelVolume]) || known(app)
	})
	sizes := map[string]int64{}
	if len(mine) > 0 { // the engine counts every file for this
		if err := e.callWithin(ctx, 30*time.Second, http.MethodGet, "/system/df", url.Values{"type": {"volume"}}, nil, &sized); err != nil {
			slog.Debug("docker: sizes of storage not known", "err", err)
		}
	}
	for _, v := range sized.Volumes {
		if v.UsageData != nil {
			sizes[v.Name] = v.UsageData.Size
		}
	}
	out := map[string][]Stored{}
	for _, v := range mine {
		size, ok := sizes[v.Name]
		if !ok {
			size = -1
		}
		out[v.Labels[labelApp]] = append(out[v.Labels[labelApp]], Stored{v.Labels[labelVolume], size})
	}
	for _, list := range out {
		slices.SortFunc(list, func(a, b Stored) int { return strings.Compare(a.Name, b.Name) })
	}
	return out, nil
}

// HasImage tells whether an image is on this engine.
func (d *Docker) HasImage(ctx context.Context, artifact string) (bool, error) {
	if !imagePattern.MatchString(artifact) {
		return false, errArtifactMissing
	}
	e, _, err := d.connect(ctx)
	if err != nil {
		return false, err
	}
	if _, err = e.image(ctx, artifact); hasStatus(err, http.StatusNotFound) {
		return false, nil
	}
	return err == nil, d.engineError(err)
}

// SaveImage streams an image, so that another engine can load exactly the same one.
func (d *Docker) SaveImage(ctx context.Context, artifact string) (io.ReadCloser, error) {
	if !imagePattern.MatchString(artifact) {
		return nil, errArtifactMissing
	}
	e, _, err := d.connect(ctx)
	if err != nil {
		return nil, err
	}
	res, err := e.do(ctx, http.MethodGet, "/images/"+artifact+"/get", nil, nil, "")
	if hasStatus(err, http.StatusNotFound) {
		return nil, errArtifactMissing.With(err)
	}
	if err != nil {
		return nil, d.engineError(err)
	}
	return res.Body, nil
}

// LoadImage takes in what SaveImage gave, and checks that artifact exists afterwards.
func (d *Docker) LoadImage(ctx context.Context, artifact string, r io.Reader) error {
	e, _, err := d.connect(ctx)
	if err != nil {
		return err
	}
	res, err := e.do(ctx, http.MethodPost, "/images/load", url.Values{"quiet": {"1"}}, r, "application/x-tar")
	if err != nil {
		return d.engineError(err)
	}
	defer res.Body.Close()
	for in := json.NewDecoder(res.Body); ; { // errors come inside the answer
		var m message
		if err := in.Decode(&m); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return fmt.Errorf("the engine did not take the image: %w", err)
		}
		if why := m.failure(); why != "" {
			return fmt.Errorf("the engine did not take the image: %s", why)
		}
	}
	_, err = e.image(ctx, artifact)
	return d.engineError(err)
}

// The front of a server: a container with Caddy that receives visitors on ports 80 and 443, gets certificates and
// hands requests to the apps over the container network. It goes on working while the panel is away.
const (
	frontImage  = "docker.io/library/caddy:2-alpine"
	frontConfig = FrontKeep + "/gocker.json"
	// FrontLog is where the front writes who came, when it is told to. It lies in memory and is emptied every few seconds
	// by the program FrontBroom, which the panel puts there. A new start of the container starts that one again.
	FrontLog   = "/dev/shm/gocker-visits"
	FrontKeep  = "/config"
	FrontBroom = FrontKeep + "/gocker-broom"
	// The configuration it was last given is kept; the first time there is none.
	frontStart = `if [ -f ` + FrontBroom + ` ]; then sh ` + FrontBroom + ` </dev/null >/dev/null 2>&1 & fi; exec caddy run --resume`
	// The length comes along because the end of the input does not reach the command everywhere.
	// The file is there as a whole or not at all: the broom looks into it, and the connection may end in the middle.
	frontTake = `umask 077; new=` + frontConfig + `.$$
head -c "$1" > "$new" && [ "$(wc -c < "$new")" -eq "$1" ] && mv -f "$new" ` + frontConfig + ` || { rm -f "$new"; exit 75; }
n=0; until wget -q -O /dev/null http://127.0.0.1:2019/config/; do [ $n -lt 40 ] || exit 75; n=$((n+1)); sleep 0.25; done # it may have started just now
exec caddy reload --config ` + frontConfig
)

// ErrFrontRefused is in the error when the front has read its configuration and does not want it. Every other error may
// be gone the next time, for example when the connection was cut.
var ErrFrontRefused = errors.New("the front refused its configuration")

var (
	errFrontPorts = core.Conflict("ports_taken", core.T(
		"Port 80 or 443 on this server is used by another program, so it cannot receive visitors. Stop that program, or let visitors come through the panel's machine.",
		"Bu sunucunun 80 ya da 443 numaralı portunu başka bir program kullanıyor, bu yüzden ziyaretçi alamıyor. O programı kapatın ya da ziyaretçiler panelin makinesinden geçsin."))
	errFront = core.Unavailable("front_failed", core.T(
		"The part that receives visitors could not be started on this server.",
		"Ziyaretçileri karşılayan bölüm bu sunucuda başlatılamadı."))
)

func frontName(panel string) string { return "gocker-front-" + panel }

// Front makes sure the front runs and gives it config, a Caddy configuration in JSON.
func (d *Docker) Front(ctx context.Context, config []byte) error {
	e, panel, err := d.connect(ctx)
	if err != nil {
		return err
	}
	release, err := d.holdFront(ctx)
	if err != nil {
		return err
	}
	defer release()
	name := frontName(panel)
	if err := settleFront(ctx, e, panel); err != nil {
		return d.engineError(err)
	}
	c, err := e.inspect(ctx, name)
	switch {
	case hasStatus(err, http.StatusNotFound):
		if c, err = d.startFront(ctx, e, panel, name); err != nil {
			return err
		}
	case err != nil:
		return d.engineError(err)
	case !c.Config.Labels.ours(panel) || c.Config.Labels[labelFront] == "":
		return errFront.With(errors.New("a container of that name does not belong to this panel"))
	case !c.State.Running:
		if err := e.call(ctx, http.MethodPost, "/containers/"+c.ID+"/start", nil, nil, nil); err != nil {
			return frontError(err)
		}
	}
	if err := letFrontEverywhere(ctx, e, panel, c); err != nil {
		return d.engineError(err)
	}
	var said strings.Builder
	code, err := d.Exec(ctx, c.ID, core.ExecSpec{Cmd: []string{"sh", "-c", frontTake, "sh", strconv.Itoa(len(config))}, Stdin: bytes.NewReader(config), Stdout: &said, Stderr: &said})
	switch {
	case err != nil:
	case code == 1: // from Caddy; frontTake itself ends with another one
		err = fmt.Errorf("%w: %s", ErrFrontRefused, tail(said.String(), 500))
	case code != 0:
		err = fmt.Errorf("the configuration did not arrive (%d): %s", code, tail(said.String(), 500))
	}
	if err != nil {
		return errFront.With(err)
	}
	return nil
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	return s[max(0, len(s)-n):]
}

func (d *Docker) startFront(ctx context.Context, e *engine, panel, name string) (container, error) {
	if err := d.ensureNetwork(ctx, e, panel, networkFor(panel)); err != nil {
		return container{}, d.engineError(err)
	}
	r := createRequest{
		Image: frontImage, Entrypoint: []string{"sh", "-c"}, Cmd: []string{frontStart},
		Labels:       panelLabels(panel, labels{labelFront: "true"}),
		ExposedPorts: map[string]struct{}{"80/tcp": {}, "443/tcp": {}, "443/udp": {}},
		HostConfig: hostConfig{
			NetworkMode: networkFor(panel), PidsLimit: 256, CapDrop: []string{"ALL"}, CapAdd: []string{"NET_BIND_SERVICE", "DAC_OVERRIDE"},
			SecurityOpt: []string{"no-new-privileges"}, RestartPolicy: &struct{ Name string }{"unless-stopped"},
			LogConfig:    &logConfig{Type: "json-file", Config: map[string]string{"max-size": "10m"}},
			PortBindings: map[string][]portBinding{"80/tcp": {{HostPort: "80"}}, "443/tcp": {{HostPort: "443"}}, "443/udp": {{HostPort: "443"}}},
		},
	}
	for folder, volume := range map[string]string{"/data": name + "-data", "/config": name + "-config"} {
		m := mount{Type: "volume", Source: volume, Target: folder, VolumeOptions: &volumeOptions{panelLabels(panel, labels{labelFront: "true"})}}
		r.HostConfig.Mounts = append(r.HostConfig.Mounts, m)
	}
	id, err := e.create(ctx, name, r)
	if hasStatus(err, http.StatusNotFound) {
		if err := d.pullImage(ctx, e, frontImage, nil); err != nil {
			return container{}, err
		}
		id, err = e.create(ctx, name, r)
	}
	if err != nil {
		return container{}, frontError(err)
	}
	if err := e.call(ctx, http.MethodPost, "/containers/"+id+"/start", nil, nil, nil); err != nil {
		_ = e.remove(context.WithoutCancel(ctx), id) // its two volumes stay: certificates are precious
		return container{}, frontError(err)
	}
	c, err := e.inspect(ctx, id)
	return c, d.engineError(err)
}

func frontError(err error) error {
	var a *apiError
	if errors.As(err, &a) {
		m := strings.ToLower(a.Message)
		for _, sign := range []string{"already allocated", "address already in use", "ports are not available", "failed to bind", "bind for"} {
			if strings.Contains(m, sign) {
				return errFrontPorts.With(err)
			}
		}
	}
	return errFront.With(err)
}

// RemoveFront takes the front away; its certificates stay for the next one.
func (d *Docker) RemoveFront(ctx context.Context) error {
	e, panel, err := d.connect(ctx)
	if err != nil {
		return err
	}
	release, err := d.holdFront(ctx)
	if err != nil {
		return err
	}
	defer release()
	if err := settleFront(ctx, e, panel); err != nil {
		return d.engineError(err)
	}
	c, err := e.inspect(ctx, frontName(panel))
	if hasStatus(err, http.StatusNotFound) {
		return nil
	}
	if err != nil {
		return d.engineError(err)
	}
	if !c.Config.Labels.ours(panel) || c.Config.Labels[labelFront] == "" {
		return nil
	}
	return d.engineError(e.remove(ctx, c.ID))
}

// PruneBuilds deletes what builds left behind for later ones and returns how many bytes that freed. No image that is
// in use and no storage of an app is touched; the next build of every app takes longer once.
func (d *Docker) PruneBuilds(ctx context.Context) (uint64, error) {
	e, _, err := d.connect(ctx)
	if err != nil {
		return 0, err
	}
	var out struct{ SpaceReclaimed uint64 }
	err = e.callWithin(ctx, slowTime, http.MethodPost, "/build/prune", url.Values{"all": {"1"}}, nil, &out)
	if e.podman && err != nil { // it keeps no such store
		return 0, nil
	}
	return out.SpaceReclaimed, d.engineError(err)
}
