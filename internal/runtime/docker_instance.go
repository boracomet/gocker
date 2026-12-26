package runtime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

const (
	labelManaged    = "dev.gocker.managed"
	labelPanel      = "dev.gocker.panel"
	labelApp        = "dev.gocker.app"
	labelDeployment = "dev.gocker.deployment"
	labelVolume     = "dev.gocker.volume"
	labelHelper     = "dev.gocker.helper"  // short-lived containers that read or write a volume, and the like
	labelFront      = "dev.gocker.front"   // receives the visitors of a server
	labelService    = "dev.gocker.service" // of a compose app: which part of it this is
	labelFiles      = "dev.gocker.files"   // and what the files looked like that it sees
	labelFolders    = "dev.gocker.folders" // of the machine: what they were when the container was made
	labelPorts      = "dev.gocker.ports"   // those that are published besides the one the app answers at, such as 22/tcp

	helperSandbox = "sandbox" // a copy of an app for a trial: it has storage without a name

	stopTimeout = 30 * time.Second // on top of the grace time, for the engine's own work
)

var containerID = lazyre.New(`^[a-f0-9]{12,64}$`)

type labels map[string]string

func panelLabels(panel string, more labels) labels {
	l := labels{labelManaged: "true", labelPanel: panel}
	maps.Copy(l, more)
	return l
}

// networkFor names the network over which a panel's apps reach each other. Two panels on one engine must not share
// one: an app name would lead to the other panel's app.
func networkFor(panel string) string {
	if panel == sharedPanel {
		return "gocker"
	}
	return "gocker-" + panel
}

// networkOf names the network for one app: the usual one, or that of the apps which must not reach the others.
func networkOf(panel string, s core.InstanceSpec) string {
	return networkIn(panel, core.RoomOf(s.App.Room, s.Apart))
}

func apartFrom(panel string) string { return networkIn(panel, core.RoomOf("", true)) }

func (l labels) ours(panel string) bool { return l[labelManaged] == "true" && l[labelPanel] == panel }

// container is the part of an inspect answer we use.
type container struct {
	ID           string `json:"Id"`
	Created      time.Time
	Image        string // its id
	RestartCount int
	State        struct {
		Running, Restarting bool
		ExitCode            int
		StartedAt           time.Time
	}
	Config struct {
		Labels      labels
		Image       string
		Tty         bool
		User        string
		StopTimeout *int // seconds
	}
	HostConfig struct {
		Memory      uint64
		NetworkMode string
	}
	NetworkSettings struct {
		Ports    map[string][]struct{ HostIp, HostPort string }
		Networks map[string]struct{ Aliases []string }
	}
	Mounts []struct {
		Type, Name, Source, Destination string
		RW                              bool
	}
}

func (c container) instance() core.Instance {
	in := core.Instance{
		ID: c.ID, AppID: c.Config.Labels[labelApp], DeploymentID: c.Config.Labels[labelDeployment],
		Running: c.State.Running && !c.State.Restarting, ExitCode: c.State.ExitCode, Restarts: c.RestartCount,
	}
	if c.State.StartedAt.Year() > 1 { // the engine writes year 1 for "never"
		in.StartedAt = c.State.StartedAt.UnixMilli()
	}
	more := strings.Split(c.Config.Labels[labelPorts], ",")
	for key, bindings := range c.NetworkSettings.Ports {
		for _, b := range bindings { // we publish on 127.0.0.1 only
			if b.HostPort == "" || b.HostPort == "0" {
				continue
			}
			addr := net.JoinHostPort("127.0.0.1", b.HostPort)
			if !slices.Contains(more, key) {
				in.Addr = addr
				continue
			}
			if in.Ports == nil {
				in.Ports = map[string]string{}
			}
			in.Ports[key] = addr
		}
	}
	return in
}

func (e *engine) inspect(ctx context.Context, id string) (container, error) {
	var c container
	err := e.call(ctx, http.MethodGet, "/containers/"+id+"/json", nil, nil, &c)
	return c, err
}

// owned returns a container only when this panel started it. Anything else on the machine is "not found".
func (d *Docker) owned(ctx context.Context, id string) (*engine, container, error) {
	if !containerID.MatchString(id) {
		return nil, container{}, core.ErrNotFound
	}
	e, panel, err := d.connect(ctx)
	if err != nil {
		return nil, container{}, err
	}
	c, err := e.inspect(ctx, id)
	if hasStatus(err, http.StatusNotFound) {
		return nil, container{}, core.ErrNotFound
	}
	if err != nil {
		return nil, container{}, d.engineError(err)
	}
	if !c.Config.Labels.ours(panel) {
		return nil, container{}, core.ErrNotFound.With(errors.New("the container does not belong to this panel"))
	}
	return e, c, nil
}

// engineError makes a failed request presentable when the engine itself is the problem.
func (d *Docker) engineError(err error) error {
	var dial *dialError
	var told *core.Error
	if errors.As(err, &dial) && errors.As(dial.err, &told) { // the way to another machine is broken
		return told
	}
	if errors.As(err, &dial) || errors.Is(err, errSilent) {
		return core.Unavailable(codeUnavailable, core.T(
			"Docker does not answer. Check that it is running and try again.",
			"Docker yanıt vermiyor. Çalıştığını kontrol edip tekrar deneyin.")).With(err)
	}
	return err
}

// Stop ends a container and keeps it.
func (d *Docker) Stop(ctx context.Context, id string, grace time.Duration) error {
	e, _, err := d.owned(ctx, id)
	if err != nil {
		return err
	}
	grace = max(grace, 0)
	seconds := int((grace + time.Second - 1) / time.Second)
	err = e.callWithin(context.WithoutCancel(ctx), grace+stopTimeout, http.MethodPost, "/containers/"+id+"/stop", url.Values{"t": {strconv.Itoa(seconds)}}, nil, nil)
	return d.engineError(err)
}

// StartExisting runs a stopped container again. It usually gets another port.
func (d *Docker) StartExisting(ctx context.Context, id string) (core.Instance, error) {
	e, had, err := d.owned(ctx, id)
	if err == nil {
		err = d.checkLabelled(ctx, e, had)
	}
	if err != nil {
		return core.Instance{}, err
	}
	if err := e.call(ctx, http.MethodPost, "/containers/"+id+"/start", nil, nil, nil); err != nil {
		return core.Instance{}, d.startError(err)
	}
	c, err := e.inspect(ctx, id)
	if err != nil {
		return core.Instance{}, d.engineError(err)
	}
	return d.here(c.instance()), nil
}

// here makes the address of an instance usable on this machine.
func (d *Docker) here(in core.Instance) core.Instance {
	if d.opts.Forward != nil && in.Addr != "" {
		in.Addr = d.opts.Forward(in.Addr)
	}
	if d.opts.Forward != nil {
		for key, addr := range in.Ports {
			if strings.HasSuffix(key, "/tcp") {
				in.Ports[key] = d.opts.Forward(addr)
			} else {
				delete(in.Ports, key) // only TCP goes through the connection to a server
			}
		}
	}
	return in
}

// remove deletes a container. Volumes always stay, also nameless ones: nobody was asked about that data.
func (e *engine) remove(ctx context.Context, id string) error {
	return e.removeWith(ctx, id, url.Values{"force": {"1"}})
}

// removeWhole also deletes the volumes without a name that belong to the container.
func (e *engine) removeWhole(ctx context.Context, id string) error {
	return e.removeWith(ctx, id, url.Values{"force": {"1"}, "v": {"1"}})
}

func (e *engine) removeWith(ctx context.Context, id string, how url.Values) error {
	err := e.call(ctx, http.MethodDelete, "/containers/"+id, how, nil, nil)
	if hasStatus(err, http.StatusNotFound) || hasStatus(err, http.StatusConflict) { // gone, or being removed already
		return nil
	}
	return err
}

// Remove deletes a container; the app's storage stays.
func (d *Docker) Remove(ctx context.Context, id string) error {
	e, c, err := d.owned(ctx, id)
	if err == core.ErrNotFound { // the plain value: it does not exist. One that is not ours carries a cause.
		return nil
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	d.dropStats(c.ID)
	return d.engineError(e.remove(ctx, c.ID))
}

// LimitsMemory reports whether the engine can hold an app to its memory limit. Some Linux systems, for example
// on a Raspberry Pi, start without that ability, and then the limit is silently ignored.
func (d *Docker) LimitsMemory(ctx context.Context) (bool, error) {
	e, _, err := d.connect(ctx)
	if err != nil {
		return false, err
	}
	var info struct{ MemoryLimit bool }
	err = e.call(ctx, http.MethodGet, "/info", nil, nil, &info)
	return info.MemoryLimit, d.engineError(err)
}

// listed is what the list of all containers tells about one.
type listed struct {
	Id         string
	Created    int64
	State      string // running, paused, restarting, exited, …
	Status     string // "Exited (1) 3 minutes ago"
	Labels     labels
	HostConfig struct{ NetworkMode string }
	Ports      []struct {
		IP, Type                string
		PrivatePort, PublicPort int
	}
}

// container is enough to leave an app alone whose container cannot be looked at more closely. How often it was
// restarted is not known then, which is -1.
func (l listed) container() container {
	c := container{ID: l.Id, Created: time.Unix(l.Created, 0), RestartCount: -1}
	c.Config.Labels, c.HostConfig.NetworkMode = l.Labels, l.HostConfig.NetworkMode
	c.State.Restarting = l.State == "restarting"
	c.State.Running = c.State.Restarting || l.State == "running" || l.State == "paused"
	if !c.State.Running {
		if _, err := fmt.Sscanf(l.Status, "Exited (%d)", &c.State.ExitCode); err != nil {
			c.State.ExitCode = -1
		}
	}
	c.NetworkSettings.Ports = map[string][]struct{ HostIp, HostPort string }{}
	for _, p := range l.Ports {
		if p.PublicPort > 0 {
			inside := strconv.Itoa(p.PrivatePort) + "/" + p.Type
			c.NetworkSettings.Ports[inside] = append(c.NetworkSettings.Ports[inside], struct{ HostIp, HostPort string }{p.IP, strconv.Itoa(p.PublicPort)})
		}
	}
	return c
}

// look asks for many containers at once and leaves out those that are gone. One that hangs or is damaged must not
// hide all the others, unless every detail counts because something is about to be changed.
func (e *engine) look(ctx context.Context, list []listed, exact bool) ([]container, error) {
	got, errs := make([]container, len(list)), make([]error, len(list))
	limit := e.quick
	if !exact {
		limit = min(limit, oneLook)
	}
	each(len(list), func(i int) {
		errs[i] = e.callWithin(ctx, limit, http.MethodGet, "/containers/"+list[i].Id+"/json", nil, nil, &got[i])
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := got[:0]
	for i, c := range got {
		id, err := list[i].Id, errs[i]
		if err == nil || hasStatus(err, http.StatusNotFound) {
			e.mute.Delete(id)
		}
		switch {
		case hasStatus(err, http.StatusNotFound):
			continue
		case err != nil && exact:
			return nil, err
		case err != nil:
			if _, told := e.mute.LoadOrStore(id, true); !told {
				slog.Warn("docker: a container does not tell its state, going by the list", "container", id, "err", err)
			}
			c = list[i].container()
		}
		out = append(out, c)
	}
	return out, nil
}

// List returns this panel's containers.
func (d *Docker) List(ctx context.Context) ([]core.Instance, error) {
	e, panel, err := d.connect(ctx)
	if err != nil {
		return nil, err
	}
	var found []listed
	q := url.Values{"all": {"1"}, "filters": {`{"label":["` + labelManaged + `=true","` + labelPanel + `=` + panel + `"]}`}}
	if err := e.call(ctx, http.MethodGet, "/containers/json", q, nil, &found); err != nil {
		return nil, d.engineError(err)
	}
	ours := make([]listed, 0, len(found))
	there := make(map[string]bool, len(found))
	for _, f := range found {
		there[f.Id] = true
		if !f.Labels.ours(panel) || !containerID.MatchString(f.Id) {
			continue
		}
		if f.Labels[labelFront] != "" || f.Labels[labelService] != "" || f.Labels[labelBridge] != "" {
			continue
		}
		if f.Labels[labelHelper] != "" {
			// Left behind when the panel ended in the middle of a backup. One that is only just being created is not
			// in our list yet, hence the minute.
			if !d.helping(f.Id) && time.Since(time.Unix(f.Created, 0)) > time.Minute {
				remove := e.remove
				if f.Labels[labelHelper] == helperSandbox {
					remove = e.removeWhole
				}
				if err := remove(ctx, f.Id); err != nil {
					slog.Warn("docker: could not remove an old helper container", "err", err)
				}
			}
			continue
		}
		ours = append(ours, f)
	}
	got, err := e.look(ctx, ours, false)
	if err != nil {
		return nil, d.engineError(err)
	}
	out := make([]core.Instance, 0, len(got))
	for _, c := range got {
		in := d.here(c.instance())
		in.Rooms = c.rooms(panel)
		out = append(out, in)
	}
	d.keepStats(there)
	slices.SortFunc(out, func(a, b core.Instance) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}
