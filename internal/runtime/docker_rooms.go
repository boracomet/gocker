package runtime

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// A room is a network of its own for some apps of a panel: one for the previews, and for every project that is kept
// apart one for its apps and one for their previews. The room "" is the network that all other apps share.

const roomRest = 15 * time.Minute // a network that was asked for is not removed so soon: a container may be on its way

var (
	errNoAddresses = core.Unavailable("no_network_left", core.T(
		"Docker has no range of addresses left on this machine for one more network. What runs stays as it is. Remove networks that nobody uses with docker network prune, or give Docker more ranges under default-address-pools in its settings, then try again.",
		"Bu makinede Docker'ın yeni bir ağ için boş adres aralığı kalmadı. Çalışanlar olduğu gibi kalıyor. Kimsenin kullanmadığı ağları docker network prune ile kaldırın ya da Docker ayarlarında default-address-pools altına yeni aralıklar ekleyin, sonra yeniden deneyin."))
	errOldPodmanRoom = core.Unavailable("podman_too_old", core.T(
		"This Podman cannot keep a project apart from the other apps. What runs stays as it is. Update Podman, then try again.",
		"Bu Podman sürümü bir projeyi diğer uygulamalardan ayrı tutamıyor. Çalışanlar olduğu gibi kalıyor. Podman'ı güncelleyip yeniden deneyin."))
)

func networkIn(panel, room string) string {
	if room == "" {
		return networkFor(panel)
	}
	return networkFor(panel) + "-" + room
}

// roomIn tells which room a network of this panel is. ok is false for any other network.
func roomIn(panel, network string) (room string, ok bool) {
	if network == networkFor(panel) {
		return "", true
	}
	room, ok = strings.CutPrefix(network, networkFor(panel)+"-")
	return room, ok && core.IsRoom(room)
}

// rooms lists those a container is in, nil when nobody knows.
func (c container) rooms(panel string) []string {
	var out []string
	for name := range c.NetworkSettings.Networks {
		if room, ours := roomIn(panel, name); ours {
			out = append(out, room)
		}
	}
	slices.Sort(out)
	return out
}

// noAddresses tells whether the engine refused a network because all its ranges are in use.
func noAddresses(err error) bool {
	var a *apiError
	if !errors.As(err, &a) {
		return false
	}
	m := strings.ToLower(a.Message)
	return strings.Contains(m, "address pool") || strings.Contains(m, "subnet pool") || strings.Contains(m, "free subnet")
}

// MakeRoom makes sure that the network of a room is there, before anything is moved into it.
func (d *Docker) MakeRoom(ctx context.Context, room string) error {
	e, panel, err := d.connect(ctx)
	if err != nil {
		return err
	}
	return d.engineError(d.roomReady(ctx, e, panel, room))
}

func (d *Docker) roomReady(ctx context.Context, e *engine, panel, room string) error {
	if err := d.ensureNetwork(ctx, e, panel, networkIn(panel, room)); err != nil || room == "" {
		return err
	}
	front, err := e.inspect(ctx, frontName(panel))
	if hasStatus(err, http.StatusNotFound) { // visitors come through the panel's machine
		return nil
	}
	if err != nil {
		return err
	}
	return letFrontIn(ctx, e, panel, front, networkIn(panel, room))
}

// letFrontIn connects the front of a server with the network of a room.
func letFrontIn(ctx context.Context, e *engine, panel string, front container, name string) error {
	if _, there := front.NetworkSettings.Networks[name]; there || !front.Config.Labels.ours(panel) || front.Config.Labels[labelFront] == "" {
		return nil
	}
	err := e.connectTo(ctx, name, front.ID, nil)
	if hasStatus(err, http.StatusNotFound) { // no such app here so far
		return nil
	}
	return err
}

// letFrontEverywhere does that for all rooms there are.
func letFrontEverywhere(ctx context.Context, e *engine, panel string, front container) error {
	names, err := e.roomsOf(ctx, panel)
	for _, name := range names {
		err = errors.Join(err, letFrontIn(ctx, e, panel, front, name))
	}
	return err
}

// roomsOf lists the networks of all rooms except the shared one.
func (e *engine) roomsOf(ctx context.Context, panel string) ([]string, error) {
	var nets []struct {
		Name   string
		Labels labels
	}
	if err := e.call(ctx, http.MethodGet, "/networks", withLabels(panelLabels(panel, nil)), nil, &nets); err != nil {
		return nil, err
	}
	var out []string
	for _, n := range nets {
		if room, ours := roomIn(panel, n.Name); ours && room != "" && n.Labels.ours(panel) {
			out = append(out, n.Name)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (e *engine) connectTo(ctx context.Context, network, id string, aliases []string) error {
	in := map[string]any{"Container": id}
	if len(aliases) > 0 {
		in["EndpointConfig"] = endpoint{Aliases: aliases}
	}
	err := e.call(ctx, http.MethodPost, "/networks/"+network+"/connect", nil, in, nil)
	var a *apiError
	if errors.As(err, &a) && strings.Contains(a.Message, "already") { // somebody else did it in this very moment
		return nil
	}
	return err
}

func (e *engine) disconnectFrom(ctx context.Context, network, id string) error {
	err := e.call(ctx, http.MethodPost, "/networks/"+network+"/disconnect", nil, map[string]any{"Container": id, "Force": true}, nil)
	if hasStatus(err, http.StatusNotFound) { // one of the two is gone
		return nil
	}
	return err
}

// Rehouse brings the containers of an app, also stopped ones, into the room in which it belongs. They go on running;
// their addresses on this machine may change.
func (d *Docker) Rehouse(ctx context.Context, s core.InstanceSpec) error {
	e, panel, err := d.connect(ctx)
	if err != nil {
		return err
	}
	if err := d.networkReady(ctx, e, panel, s); err != nil {
		return d.engineError(err)
	}
	var found []listed
	q := withLabels(panelLabels(panel, labels{labelApp: s.App.ID}))
	q.Set("all", "1")
	if err := e.call(ctx, http.MethodGet, "/containers/json", q, nil, &found); err != nil {
		return d.engineError(err)
	}
	var errs []error
	for _, f := range found {
		if !f.Labels.ours(panel) || f.Labels[labelApp] != s.App.ID || f.Labels[labelHelper] != "" || f.Labels[labelService] != "" || !containerID.MatchString(f.Id) {
			continue
		}
		if err := e.rehouse(ctx, panel, f.Id, networkOf(panel, s), s.App.Slug); err != nil && !hasStatus(err, http.StatusNotFound) {
			errs = append(errs, err)
		}
	}
	return d.engineError(errors.Join(errs...))
}

// rehouse connects before it disconnects: if it is cut off in the middle, the app is reached as before and the next
// look finds it in two rooms.
func (e *engine) rehouse(ctx context.Context, panel, id, to, slug string) error {
	before, err := e.inspect(ctx, id)
	if err != nil {
		return err
	}
	if len(before.rooms(panel)) == 0 { // it does not live in one of our networks
		return nil
	}
	if _, there := before.NetworkSettings.Networks[to]; !there {
		if err := e.connectTo(ctx, to, id, []string{slug}); err != nil {
			return err
		}
	}
	left := false
	for _, name := range slices.Sorted(maps.Keys(before.NetworkSettings.Networks)) {
		if _, ours := roomIn(panel, name); !ours || name == to {
			continue
		}
		if err := e.disconnectFrom(ctx, name, id); err != nil {
			return err
		}
		left = true
	}
	if !left || !before.State.Running || before.instance().Addr == "" {
		return nil
	}
	now, err := e.inspect(ctx, id)
	if err != nil || !now.State.Running || now.instance().Addr != "" {
		return err
	}
	slog.Warn("docker: a container lost its port when it changed its network, starting it again", "container", id)
	return e.callWithin(ctx, 2*stopTimeout, http.MethodPost, "/containers/"+id+"/restart", map[string][]string{"t": {"10"}}, nil, nil)
}

// TidyRooms removes the networks of rooms in which nothing lives any more.
func (d *Docker) TidyRooms(ctx context.Context) error {
	e, panel, err := d.connect(ctx)
	if err != nil {
		return err
	}
	names, err := e.roomsOf(ctx, panel)
	if err != nil {
		return d.engineError(err)
	}
	var errs []error
	for _, name := range names {
		errs = append(errs, d.tidyRoom(ctx, e, panel, name))
	}
	return d.engineError(errors.Join(errs...))
}

func (d *Docker) tidyRoom(ctx context.Context, e *engine, panel, name string) error {
	select {
	case d.netLock <- struct{}{}: // nobody asks for it meanwhile
		defer func() { <-d.netLock }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if time.Since(d.asked[name]) < roomRest {
		return nil
	}
	var all []struct {
		Id              string
		Labels          labels
		HostConfig      struct{ NetworkMode string }
		NetworkSettings struct{ Networks map[string]struct{} }
	}
	q := withLabels(panelLabels(panel, nil))
	q.Set("all", "1")
	if err := e.call(ctx, http.MethodGet, "/containers/json", q, nil, &all); err != nil {
		return err
	}
	front := ""
	for _, c := range all {
		_, in := c.NetworkSettings.Networks[name]
		switch {
		case !in && (len(c.NetworkSettings.Networks) > 0 || c.HostConfig.NetworkMode != name):
		case c.Labels[labelFront] != "":
			front = c.Id
		default:
			return nil
		}
	}
	if front != "" {
		if err := e.disconnectFrom(ctx, name, front); err != nil {
			return err
		}
	}
	err := e.call(ctx, http.MethodDelete, "/networks/"+name, nil, nil, nil)
	if hasStatus(err, http.StatusForbidden) || hasStatus(err, http.StatusConflict) { // a container that is not ours uses it
		return nil
	}
	if hasStatus(err, http.StatusNotFound) {
		err = nil
	}
	if err == nil {
		delete(d.asked, name)
	}
	return err
}

// Rehouse is like that of Docker, for those parts of the app that others have to reach.
func (c *Compose) Rehouse(ctx context.Context, s core.InstanceSpec) error {
	e, panel, err := c.connect(ctx)
	if err != nil {
		return err
	}
	if err := c.d.networkReady(ctx, e, panel, s); err != nil {
		return c.d.engineError(err)
	}
	all, err := c.parts(ctx, e, panel, s.App.ID)
	if err != nil {
		return err
	}
	serve, err := c.serve(ctx, s.App)
	if err != nil {
		return err
	}
	return c.d.engineError(c.join(ctx, e, panel, s, all, serve))
}
