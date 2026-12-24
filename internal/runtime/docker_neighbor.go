package runtime

import (
	"archive/tar"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// Neighbors are containers on the same engine that another program made. We read them, stop them and start them again,
// but never change or delete what they hold: until the person is content, the way back has to work.

const (
	labelSwarmService = "com.docker.swarm.service.name"
	labelSwarmID      = "com.docker.swarm.service.id"

	neighborGrace = 30       // seconds to end by itself, at least
	neighborWaits = 10 * 60  // the same for one that wants to be waited for without end
	maxAsked      = 4 << 20  // of what a command in a neighbour prints
	maxTheirFile  = 16 << 20 // of a file that is read out of a neighbour
	maxSaid       = 4 << 10  // of what is kept from the end of an output
)

// neighborRef allows the ID and the name of a container, a service or a volume.
var neighborRef = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)

var errFileTooLarge = core.Conflict("file_too_large", core.T("This file is too large to be read.", "Bu dosya okunamayacak kadar büyük."))

func errNeighborStays(name string) *core.Error {
	return core.Conflict("neighbor_stays", core.Tf("“%s” could not be stopped.", "“%s” durdurulamadı.", name))
}

func errNeighborSleeps(name string) *core.Error {
	return core.Conflict("neighbor_sleeps", core.Tf("“%s” could not be started again.", "“%s” yeniden başlatılamadı.", name))
}

type restartPolicy struct {
	Name              string
	MaximumRetryCount int `json:",omitempty"`
}

func (p restartPolicy) String() string {
	if p.MaximumRetryCount > 0 {
		return p.Name + ":" + strconv.Itoa(p.MaximumRetryCount)
	}
	return cmp.Or(p.Name, "no")
}

func readRestart(s string) (restartPolicy, error) {
	name, count, limited := strings.Cut(s, ":")
	p := restartPolicy{Name: cmp.Or(name, "no")}
	if !slices.Contains([]string{"no", "always", "unless-stopped", "on-failure"}, p.Name) || limited && p.Name != "on-failure" {
		return p, fmt.Errorf("%q is no restart policy", s)
	}
	var err error
	if limited {
		p.MaximumRetryCount, err = strconv.Atoi(count)
	}
	return p, err
}

// neighbor is the part of an inspect answer that tells how a container of somebody else runs.
type neighbor struct {
	ID     string `json:"Id"`
	Name   string
	Image  string // its ID
	State  struct{ Running, Restarting bool }
	Config struct {
		Image, User, WorkingDir string
		Entrypoint, Cmd, Env    []string
		Labels                  labels
		ExposedPorts            map[string]struct{}
		StopTimeout             *int // seconds, -1 = without end
	}
	HostConfig struct {
		AutoRemove    bool
		RestartPolicy restartPolicy
	}
	NetworkSettings struct {
		Ports    map[string][]portBinding
		Networks map[string]struct{ IPAddress, GlobalIPv6Address string }
	}
	Mounts []struct {
		Type, Name, Source, Destination string
		RW                              bool
	}
}

func (n neighbor) name() string { return strings.TrimPrefix(n.Name, "/") }

// theirImage is what an image gives to its containers.
type theirImage struct {
	RepoDigests []string
	Config      struct {
		User, WorkingDir     string
		Entrypoint, Cmd, Env []string
		Labels               labels
	}
}

// startsLike tells whether a container was started as its image says, without a command, user or folder of its own.
func (n neighbor) startsLike(i theirImage) bool {
	return slices.Equal(n.Config.Entrypoint, i.Config.Entrypoint) && slices.Equal(n.Config.Cmd, i.Config.Cmd) &&
		n.Config.User == i.Config.User && n.Config.WorkingDir == i.Config.WorkingDir
}

// Neighbors lists the containers on this engine that this panel did not make, running or not.
func (d *Docker) Neighbors(ctx context.Context) ([]core.Neighbor, error) {
	e, panel, err := d.connect(ctx)
	if err != nil {
		return nil, err
	}
	var found []struct {
		Id      string
		Names   []string
		Created int64
		Labels  labels
	}
	if err := e.call(ctx, http.MethodGet, "/containers/json", url.Values{"all": {"1"}}, nil, &found); err != nil {
		return nil, d.engineError(err)
	}
	var ids []string
	for _, f := range found {
		if f.Labels.ours(panel) || !containerID.MatchString(f.Id) {
			continue
		}
		if slices.ContainsFunc(f.Names, func(n string) bool { return strings.HasPrefix(n, "/"+adoptName(panel)) }) {
			// Left behind when the panel ended in the middle of Adopt. The minute is for one that is only just being created.
			if !d.helping(f.Id) && time.Since(time.Unix(f.Created, 0)) > time.Minute {
				if err := e.removeWhole(ctx, f.Id); err != nil {
					slog.Warn("docker: could not remove a container that an image was made from", "err", err)
				}
			}
			continue
		}
		ids = append(ids, f.Id)
	}
	got, errs := make([]neighbor, len(ids)), make([]error, len(ids))
	each(len(ids), func(i int) {
		errs[i] = e.call(ctx, http.MethodGet, "/containers/"+ids[i]+"/json", nil, nil, &got[i])
	})
	there, wanted := []neighbor{}, map[string]bool{}
	for i, n := range got {
		if hasStatus(errs[i], http.StatusNotFound) { // gone since the list was made
			continue
		}
		if errs[i] != nil {
			return nil, d.engineError(errs[i])
		}
		there, wanted[n.Image] = append(there, n), true
	}
	images, err := d.theirImages(ctx, e, slices.Sorted(maps.Keys(wanted)))
	if err != nil {
		return nil, err
	}
	out := make([]core.Neighbor, 0, len(there))
	for _, n := range there {
		out = append(out, n.describe(images[n.Image]))
	}
	slices.SortFunc(out, func(a, b core.Neighbor) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.ID, b.ID))
	})
	return out, nil
}

// MountsOfAll lists every container on the machine, ours included, with nothing but its names and its mounts.
func (d *Docker) MountsOfAll(ctx context.Context) ([]core.Neighbor, error) {
	e, panel, err := d.connect(ctx)
	if err != nil {
		return nil, err
	}
	var found []struct {
		Id     string
		Names  []string
		Labels labels
		Mounts []struct{ Type, Name, Source, Destination string }
	}
	if err := e.call(ctx, http.MethodGet, "/containers/json", url.Values{"all": {"1"}}, nil, &found); err != nil {
		return nil, d.engineError(err)
	}
	out := make([]core.Neighbor, 0, len(found))
	for _, f := range found {
		n := core.Neighbor{ID: f.Id, Labels: f.Labels, Service: f.Labels[labelSwarmService]}
		if len(f.Names) > 0 {
			n.Name = strings.TrimPrefix(f.Names[0], "/")
		}
		if f.Labels.ours(panel) {
			n.AppID = f.Labels[labelApp]
		}
		for _, m := range f.Mounts {
			n.Mounts = append(n.Mounts, core.NeighborMount{Kind: m.Type, Name: m.Name, Source: m.Source, Path: m.Destination})
		}
		out = append(out, n)
	}
	return out, nil
}

// theirImages looks up images by ID. One that somebody deleted under its container tells nothing.
func (d *Docker) theirImages(ctx context.Context, e *engine, ids []string) (map[string]theirImage, error) {
	got, errs := make([]theirImage, len(ids)), make([]error, len(ids))
	each(len(ids), func(i int) {
		errs[i] = e.call(ctx, http.MethodGet, "/images/"+ids[i]+"/json", nil, nil, &got[i])
	})
	out := make(map[string]theirImage, len(ids))
	for i, id := range ids {
		if errs[i] != nil && !hasStatus(errs[i], http.StatusNotFound) {
			return nil, d.engineError(errs[i])
		}
		out[id] = got[i]
	}
	return out, nil
}

func (n neighbor) describe(img theirImage) core.Neighbor {
	out := core.Neighbor{
		ID: n.ID, Name: n.name(), Image: n.Config.Image, ImageID: n.Image, Labels: n.Config.Labels, Service: n.Config.Labels[labelSwarmService],
		Running: n.State.Running || n.State.Restarting, Restart: n.HostConfig.RestartPolicy.String(),
		Env: envMap(n.Config.Env), OwnEnv: map[string]string{}, Networks: map[string]string{},
	}
	if out.Labels == nil {
		out.Labels = labels{}
	}
	if out.Service != "" {
		out.Image = askedFor(out.Image)
	}
	given := envMap(img.Config.Env)
	for k, v := range out.Env {
		if was, ok := given[k]; !ok || was != v {
			out.OwnEnv[k] = v
		}
	}
	switch {
	case !slices.Equal(n.Config.Entrypoint, img.Config.Entrypoint):
		out.Command = slices.Concat(n.Config.Entrypoint, n.Config.Cmd)
	case !slices.Equal(n.Config.Cmd, img.Config.Cmd):
		out.Command = n.Config.Cmd
	}
	for _, m := range n.Mounts {
		if m.Type == core.MountVolume || m.Type == core.MountBind { // the others hold nothing that lasts
			out.Mounts = append(out.Mounts, core.NeighborMount{Kind: m.Type, Name: m.Name, Source: m.Source, Path: m.Destination, ReadOnly: !m.RW})
		}
	}
	for name, at := range n.NetworkSettings.Networks {
		out.Networks[name] = cmp.Or(at.IPAddress, at.GlobalIPv6Address)
	}
	for key, all := range n.NetworkSettings.Ports {
		port, protocol, _ := strings.Cut(key, "/")
		inside, _ := strconv.Atoi(port)
		for _, b := range all {
			if outside, _ := strconv.Atoi(b.HostPort); outside > 0 {
				out.Ports = append(out.Ports, core.NeighborPort{HostIP: b.HostIp, HostPort: outside, Port: inside, Protocol: protocol})
			}
		}
	}
	for key := range n.Config.ExposedPorts {
		port, protocol, _ := strings.Cut(key, "/")
		inside, _ := strconv.Atoi(port)
		if inside > 0 && !slices.ContainsFunc(out.Ports, func(p core.NeighborPort) bool { return p.Port == inside && p.Protocol == protocol }) {
			out.Ports = append(out.Ports, core.NeighborPort{Port: inside, Protocol: protocol})
		}
	}
	slices.SortFunc(out.Mounts, func(a, b core.NeighborMount) int { return strings.Compare(a.Path, b.Path) })
	slices.SortFunc(out.Ports, func(a, b core.NeighborPort) int {
		return cmp.Or(a.HostPort-b.HostPort, a.Port-b.Port, strings.Compare(a.Protocol, b.Protocol), strings.Compare(a.HostIP, b.HostIP))
	})
	return out
}

func envMap(list []string) map[string]string {
	out := make(map[string]string, len(list))
	for _, s := range list {
		k, v, _ := strings.Cut(s, "=")
		out[k] = v
	}
	return out
}

// askedFor takes away the digest that Swarm puts behind the name and version somebody asked for.
func askedFor(image string) string {
	name, _, pinned := strings.Cut(image, "@")
	if short, _ := splitImage(name); pinned && short != name {
		return name
	}
	return image
}

// neighbor returns a container that is not ours, by its ID or name. For our own there are other ways.
func (d *Docker) neighbor(ctx context.Context, id string) (*engine, neighbor, error) {
	var n neighbor
	if !neighborRef.MatchString(id) {
		return nil, n, core.ErrNotFound
	}
	e, panel, err := d.connect(ctx)
	if err != nil {
		return nil, n, err
	}
	err = e.call(ctx, http.MethodGet, "/containers/"+id+"/json", nil, nil, &n)
	switch {
	case hasStatus(err, http.StatusNotFound):
		return nil, n, core.ErrNotFound.With(err)
	case err != nil:
		return nil, n, d.engineError(err)
	case n.Config.Labels.ours(panel):
		return nil, n, core.ErrNotFound.With(errors.New("the container belongs to this panel"))
	}
	return e, n, nil
}

// lastBytes keeps the end of an output.
type lastBytes struct{ buf []byte }

func (l *lastBytes) Write(p []byte) (int, error) {
	l.buf = append(l.buf, p...)
	if over := len(l.buf) - maxSaid; over > 0 {
		l.buf = append(l.buf[:0], l.buf[over:]...)
	}
	return len(p), nil
}

// AskNeighbor runs a command in a neighbour and returns what it prints. Hand secrets over on stdin: other users of the
// machine can read the arguments of a command.
func (d *Docker) AskNeighbor(ctx context.Context, id string, stdin io.Reader, cmd ...string) (string, error) {
	e, n, err := d.neighbor(ctx, id)
	if err != nil {
		return "", err
	}
	asleep := core.Conflict("not_running", core.Tf("“%s” is not running. Start it and try again.", "“%s” çalışmıyor. Başlatıp yeniden deneyin.", n.name()))
	failed := core.Conflict("neighbor_failed", core.Tf("A command in “%s” did not work.", "“%s” içindeki bir komut çalışmadı.", n.name()))
	if !n.State.Running || n.State.Restarting {
		return "", asleep
	}
	mark := core.NewID("exec")
	var made struct{ ID string }
	r := execRequest{AttachStdin: stdin != nil, AttachStdout: true, AttachStderr: true, Cmd: cmd, Env: []string{execMark + "=" + mark}}
	if err := e.call(ctx, http.MethodPost, "/containers/"+n.ID+"/exec", nil, r, &made); err != nil {
		if hasStatus(err, http.StatusConflict) {
			return "", asleep.With(err)
		}
		return "", d.orElse(err, failed)
	}
	if !containerID.MatchString(made.ID) {
		return "", failed.With(fmt.Errorf("the engine calls the command %q", made.ID))
	}
	running, cancel := context.WithCancel(ctx)
	defer cancel()
	out, said := &firstBytes{limit: maxAsked, full: cancel}, &lastBytes{}
	err = d.attach(running, e, made.ID, core.ExecSpec{Stdin: stdin, Stdout: out, Stderr: said})
	if err != nil || running.Err() != nil {
		d.endExec(context.WithoutCancel(ctx), e, n.ID, mark)
	}
	switch {
	case ctx.Err() != nil:
		return "", context.Cause(ctx)
	case out.over:
		return "", failed.With(errors.New("it prints too much"))
	case err != nil:
		return "", d.orElse(err, failed)
	}
	code, err := execCode(ctx, e, made.ID)
	if err != nil {
		return "", d.orElse(err, failed)
	}
	if code != 0 {
		return "", failed.With(fmt.Errorf("it ended with %d: %s", code, tail(string(said.buf), 500)))
	}
	return out.buf.String(), nil
}

// orElse says that the engine is the problem when it is, and otherwise what.
func (d *Docker) orElse(err error, what *core.Error) error {
	if known := d.engineError(err); known != err {
		return known
	}
	return what.With(err)
}

// ReadNeighborFile returns a file of a neighbour, which does not have to run.
func (d *Docker) ReadNeighborFile(ctx context.Context, id, name string) ([]byte, error) {
	e, n, err := d.neighbor(ctx, id)
	if err != nil {
		return nil, err
	}
	fail := func(err error) ([]byte, error) {
		if hasStatus(err, http.StatusNotFound) {
			return nil, errNoFile.With(err)
		}
		return nil, d.engineError(err)
	}
	st, err := e.stat(ctx, n.ID, name)
	if err == nil && st.Mode&os.ModeSymlink != 0 && path.IsAbs(st.LinkTarget) { // the engine has followed it, inside the container
		name = st.LinkTarget
		st, err = e.stat(ctx, n.ID, name)
	}
	switch {
	case err != nil:
		return fail(err)
	case !st.Mode.IsRegular():
		return nil, errNoFile
	case st.Size > maxTheirFile:
		return nil, errFileTooLarge
	}
	ctx, cancel := context.WithTimeout(ctx, e.slow)
	defer cancel()
	res, err := e.do(ctx, http.MethodGet, "/containers/"+n.ID+"/archive", url.Values{"path": {name}}, nil, "")
	if err != nil {
		return fail(err)
	}
	defer res.Body.Close()
	in := tar.NewReader(res.Body)
	h, err := in.Next()
	switch {
	case err != nil:
		return nil, err
	case h.Typeflag != tar.TypeReg:
		return nil, errNoFile
	case h.Size > maxTheirFile: // it has grown
		return nil, errFileTooLarge
	}
	return io.ReadAll(in)
}

func (e *engine) setRestart(ctx context.Context, id string, p restartPolicy) error {
	return e.call(ctx, http.MethodPost, "/containers/"+id+"/update", nil, map[string]any{"RestartPolicy": p}, nil)
}

// RestNeighbor stops a neighbour so that nothing starts it again, not even a restart of the machine.
func (d *Docker) RestNeighbor(ctx context.Context, id string) error {
	e, n, err := d.neighbor(ctx, id)
	if err != nil {
		return err
	}
	if n.HostConfig.AutoRemove {
		return core.Conflict("neighbor_vanishes", core.Tf(
			"Docker deletes “%s” as soon as it stops, so it was left running.",
			"“%s” durduğu anda Docker onu siler, bu yüzden çalışır durumda bırakıldı.", n.name()))
	}
	ctx = context.WithoutCancel(ctx) // half of it would be worse than either
	if err := e.setRestart(ctx, n.ID, restartPolicy{Name: "no"}); err != nil {
		return d.orElse(err, errNeighborStays(n.name()))
	}
	grace := neighborGrace
	if t := n.Config.StopTimeout; t != nil && *t < 0 {
		grace = neighborWaits
	} else if t != nil {
		grace = max(grace, *t)
	}
	limit := time.Duration(grace)*time.Second + stopTimeout
	if err := e.callWithin(ctx, limit, http.MethodPost, "/containers/"+n.ID+"/stop", url.Values{"t": {strconv.Itoa(grace)}}, nil, nil); err != nil {
		return d.orElse(err, errNeighborStays(n.name()))
	}
	return nil
}

// WakeNeighbor undoes RestNeighbor. restart and run are what Neighbor.Restart and Neighbor.Running said before.
func (d *Docker) WakeNeighbor(ctx context.Context, id, restart string, run bool) error {
	policy, err := readRestart(restart)
	if err != nil {
		return err
	}
	e, n, err := d.neighbor(ctx, id)
	if err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	kept := e.setRestart(ctx, n.ID, policy) // that it runs again matters more
	if run {
		err = e.call(ctx, http.MethodPost, "/containers/"+n.ID+"/start", nil, nil, nil)
	}
	if err = errors.Join(err, kept); err != nil {
		return d.orElse(err, errNeighborSleeps(n.name()))
	}
	return nil
}
