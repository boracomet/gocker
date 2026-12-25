package tunnel

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

type doorView struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	Name       string    `json:"name"`
	AppID      string    `json:"appId"`
	Host       string    `json:"host"`
	Target     int       `json:"target"`
	Address    string    `json:"address"`
	Port       int       `json:"port"`
	Web        bool      `json:"web"`
	State      string    `json:"state"`
	Problem    core.Text `json:"problem"`
	LastAt     int64     `json:"lastAt"` // since Gocker started, 0 = not yet
	LastDevice string    `json:"lastDevice"`
}

type machineView struct {
	ID      string     `json:"id"` // "" = this machine
	Name    string     `json:"name"`
	Address string     `json:"address"` // "" when there is no place left
	User    string     `json:"user"`
	Online  bool       `json:"online"`
	Doors   []doorView `json:"doors"`
	Own     *ownView   `json:"own"` // null for this machine
}

type doorApps struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Port int    `json:"port"`
}

type doorDevice struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Servers bool   `json:"servers"`
	Old     bool   `json:"old"`   // may use the doors, but its file does not lead there
	Renew   bool   `json:"renew"` // needs a new code for a server with a tunnel of its own
}

type doorsAnswer struct {
	On      bool          `json:"on"`
	Ready   bool          `json:"ready"`
	Problem core.Text     `json:"problem"`
	Network string        `json:"network"`
	Allowed string        `json:"allowed"`
	Steps   []Step        `json:"steps"`
	Items   []machineView `json:"items"`
	Apps    []doorApps    `json:"apps"`
	Devices []doorDevice  `json:"devices"`
}

func (s *Service) getServers(c *gin.Context) {
	ctx := c.Request.Context()
	err := s.look(ctx) // a server that was added a moment ago is there at once
	if err == nil {
		err = s.lookAtOwns(ctx)
	}
	var a doorsAnswer
	if err == nil {
		a, err = s.doorsAnswer(ctx, pageLink(c, devicesPage))
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, a)
}

func (s *Service) doorsAnswer(ctx context.Context, link string) (a doorsAnswer, err error) {
	in := s.inside.Load()
	a = doorsAnswer{On: in.On, Steps: []Step{}, Items: []machineView{}, Apps: []doorApps{}, Devices: []doorDevice{}}
	t, enabled, err := s.tunnelConfig(ctx)
	switch {
	case err != nil:
		return a, err
	case !enabled:
		a.Problem = errNotSetUp.Message
		return a, nil
	case !in.block.IsValid():
		a.Network, a.Problem = t.Network, errTooSmall.Message
		return a, nil
	}
	a.Network, a.Allowed = t.Network, allowedIPs(in.network, in.block)
	own, owns, err := s.ownViews(ctx, in.network)
	if err != nil {
		return a, err
	}
	peers, err := s.peers(ctx)
	if err != nil {
		return a, err
	}
	var old []string
	for _, p := range peers {
		d := doorDevice{p.ID, p.Name, p.Servers, p.Servers && p.knows == "", needsCode(p, owns)}
		if a.Devices = append(a.Devices, d); d.Old {
			old = append(old, p.Name)
		}
	}
	apps, err := s.o.Store.Apps(ctx)
	if err != nil {
		return a, err
	}
	for _, app := range apps {
		if app.Port > 0 {
			a.Apps = append(a.Apps, doorApps{app.ID, app.Name, app.Port})
		}
	}
	if a.Items, err = s.machineViews(ctx, in.block, own); err != nil || !in.On {
		return a, err
	}
	up, lacks := s.up(t.server()), s.lacksDoors()
	if a.Ready = up && !lacks && s.doorsOpen(); !a.Ready {
		a.Problem = s.status(t, false).Message
	}
	if lacks {
		a.Steps = append(a.Steps, giveAddressesStep(link)) // the lines for the firewall are there, too
	} else if up && !in.Used {
		a.Steps = append(a.Steps, doorsFirewallStep(s.host, in)...)
	}
	if s.Mode() == modeLocal {
		a.Steps = append(a.Steps, openPanelStep)
	}
	if len(old) > 0 {
		a.Steps = append(a.Steps, widenStep(old, a.Allowed))
	}
	return a, nil
}

func (s *Service) machineViews(ctx context.Context, block netip.Prefix, own map[string]*ownView) ([]machineView, error) {
	places, err := s.places(ctx)
	if err != nil {
		return nil, err
	}
	all, err := s.doors(ctx)
	if err != nil {
		return nil, err
	}
	out := []machineView{}
	for _, id := range s.machineIDs() {
		m := machineView{ID: id, Online: id == "", Doors: []doorView{}, Own: own[id]}
		if id != "" {
			m.Name, m.User = s.Machines.Name(id), s.Machines.User(id)
			_, m.Online = s.Machines.Machine(id)
		}
		if n := places[id]; n > 0 {
			m.Address = placeAddr(block, n).String()
		}
		for _, d := range all {
			if d.serverID == id {
				m.Doors = append(m.Doors, s.view(d, block))
			}
		}
		out = append(out, m)
	}
	return out, nil
}

func (s *Service) view(d door, block netip.Prefix) doorView {
	v := doorView{ID: d.id, Kind: d.kind, Name: d.name, AppID: d.appID, Host: d.host, Target: d.target, Address: placeAddr(block, d.place).String(), Port: d.port, Web: d.web,
		State: stateWaiting, Problem: textWaiting}
	s.lobby.mu.Lock()
	defer s.lobby.mu.Unlock()
	if o := s.lobby.open[d.id]; o != nil {
		v.State, v.Problem, v.LastAt, v.LastDevice = o.state, o.problem, o.lastAt, o.lastDevice
	}
	return v
}

func (s *Service) putServers(c *gin.Context) {
	var in struct {
		On      bool      `json:"on"`
		Devices *[]string `json:"devices"` // nil = as before
	}
	if !httpx.Bind(c, &in) {
		return
	}
	if err := s.saveServers(c, in.On, in.Devices); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.getServers(c)
}

func (s *Service) saveServers(c *gin.Context, on bool, devices *[]string) error {
	ctx, user := c.Request.Context(), httpx.User(c)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.canHaveDoors(ctx); on && err != nil {
		return err
	}
	peers, err := s.peers(ctx)
	if err != nil {
		return err
	}
	names := []string{}
	for i, p := range peers {
		if devices != nil {
			peers[i].Servers = slices.Contains(*devices, p.ID)
		}
		if peers[i].Servers {
			names = append(names, p.Name)
		}
	}
	if devices != nil && slices.ContainsFunc(*devices, func(id string) bool { return !slices.ContainsFunc(peers, func(p peer) bool { return p.ID == id }) }) {
		return core.ErrNotFound
	}
	ctx = context.WithoutCancel(ctx) // from here on the doors must follow what is stored
	err = s.o.Store.Tx(ctx, func(tx *sql.Tx) error {
		for _, p := range peers {
			if _, err := tx.ExecContext(ctx, `UPDATE tunnel_peers SET servers = ? WHERE id = ?`, p.Servers, p.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		saved := s.inside.Load().doorsSettings
		saved.On = on
		err = s.o.Store.SetSetting(ctx, doorsKey, saved)
	}
	if failed := s.reload(ctx); err == nil {
		err = failed
	}
	if err == nil {
		s.o.Audit.Record(ctx, user, "tunnel.servers", "settings", doorsKey, map[string]any{"on": on, "devices": names})
	}
	return err
}

func (s *Service) canHaveDoors(ctx context.Context) error {
	_, enabled, err := s.tunnelConfig(ctx)
	switch {
	case err != nil:
		return err
	case !enabled:
		return errNotSetUp
	case !s.inside.Load().block.IsValid():
		return errTooSmall
	}
	return nil
}

type doorRequest struct {
	ServerID string `json:"serverId"`
	Kind     string `json:"kind"`
	AppID    string `json:"appId"`
	Host     string `json:"host"`
	Target   int    `json:"target"`
	Name     string `json:"name"`
	Web      bool   `json:"web"`
}

// door checks what a person asked for.
func (s *Service) door(ctx context.Context, in doorRequest) (door, error) {
	d := door{serverID: in.ServerID, kind: in.Kind, name: strings.TrimSpace(in.Name), web: in.Web}
	if utf8.RuneCountInString(d.name) > 60 || strings.ContainsFunc(d.name, unicode.IsControl) {
		return d, errDoorName
	}
	if !slices.Contains(s.machineIDs(), in.ServerID) {
		return d, errNoServer
	}
	switch in.Kind {
	case doorSSH:
		d.name, d.web = cmp.Or(d.name, "SSH"), false
	case doorApp:
		app, err := s.o.Store.App(ctx, in.AppID)
		if err != nil {
			return d, err
		}
		if app.Port == 0 {
			return d, errNoPort
		}
		// The connection goes to the app from here, wherever it runs, so the door belongs to this machine.
		d.serverID, d.appID, d.target, d.name = "", app.ID, app.Port, cmp.Or(d.name, app.Name)
	case doorPlug:
		var ok bool
		if d.host, ok = parseDoorHost(cmp.Or(strings.TrimSpace(in.Host), "127.0.0.1")); !ok {
			return d, errDoorHost
		}
		if d.target = in.Target; d.target < 1 || d.target > maxPort {
			return d, errTarget
		}
		d.name = cmp.Or(d.name, "Port "+strconv.Itoa(d.target))
	default:
		return d, errDoorKind
	}
	return d, nil
}

func parseDoorHost(h string) (string, bool) {
	h = cleanHost(h)
	if ip, err := netip.ParseAddr(strings.Trim(h, "[]")); err == nil {
		return ip.String(), ip.Zone() == "" && !ip.IsUnspecified() && !ip.IsMulticast()
	}
	return h, h == "localhost" || hostLabel.MatchString(h) && hasLetter.MatchString(h) || domainName(h)
}

func (s *Service) openDoor(c *gin.Context) {
	var in doorRequest
	if !httpx.Bind(c, &in) {
		return
	}
	item, note, err := s.makeDoor(c, in)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": item, "note": note})
}

func (s *Service) makeDoor(c *gin.Context, in doorRequest) (view doorView, note core.Text, err error) {
	ctx, user := c.Request.Context(), httpx.User(c)
	if err := s.canHaveDoors(ctx); err != nil {
		return view, note, err
	}
	d, err := s.door(ctx, in)
	if err != nil {
		return view, note, err
	}
	conn, err := s.dial(ctx, d)
	switch {
	case err == nil:
		_ = conn.Close()
	case errors.Is(err, errDoorToPanel) || ctx.Err() != nil:
		return view, note, err
	default:
		note = core.Join(" ", core.T("The door is open, but it leads nowhere at the moment.", "Kapı açık, ama şu anda bir yere çıkmıyor."), whyNot(err))
	}

	if err := s.storeDoor(ctx, &d, user.UserID); err != nil {
		return view, note, err
	}
	s.o.Audit.Record(ctx, user, "tunnel.door.open", "tunnel_door", d.id, map[string]any{"name": d.name, "server": d.serverID, "app": d.appID, "host": d.host, "target": d.target, "port": d.port})
	if err := s.look(context.WithoutCancel(ctx)); err != nil {
		return view, note, err
	}
	return s.view(d, s.inside.Load().block), note, nil
}

func (s *Service) storeDoor(ctx context.Context, d *door, by string) error {
	s.lobby.look.Lock()
	defer s.lobby.look.Unlock()
	if err := s.reconcile(ctx); err != nil {
		return err
	}
	return s.o.Store.Tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tunnel_doors`).Scan(&n); err != nil {
			return err
		}
		if n >= maxDoors {
			return errTooManyDoors
		}
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(place), 0) FROM tunnel_places WHERE server_id = ?`, d.serverID).Scan(&d.place); err != nil {
			return err
		}
		if d.place == 0 {
			return errTooManyServers
		}
		numbers, err := doorNumbers(ctx, tx)
		if err != nil {
			return err
		}
		return s.addDoor(ctx, tx, d, numbers[d.place], by)
	})
}

func (s *Service) closeDoor(c *gin.Context) {
	ctx, id := c.Request.Context(), c.Param("id")
	var name string
	if err := s.o.Store.DB.QueryRowContext(ctx, `DELETE FROM tunnel_doors WHERE id = ? RETURNING name`, id).Scan(&name); err != nil {
		httpx.Fail(c, store.NotFound(err))
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "tunnel.door.close", "tunnel_door", id, map[string]any{"name": name})
	if err := s.look(context.WithoutCancel(ctx)); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, nil)
}

// changePeer gives a device the right to use the doors, or takes it away.
func (s *Service) changePeer(c *gin.Context) {
	var in struct {
		Servers bool `json:"servers"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	item, steps, err := s.setPeerServers(c, c.Param("id"), in.Servers)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": item, "steps": steps})
}

func (s *Service) setPeerServers(c *gin.Context, id string, may bool) (item peer, steps []Step, err error) {
	ctx := context.WithoutCancel(c.Request.Context()) // the doors must follow what is stored
	s.mu.Lock()
	defer s.mu.Unlock()
	peers, err := s.peers(ctx)
	if err != nil {
		return item, nil, err
	}
	i := slices.IndexFunc(peers, func(p peer) bool { return p.ID == id })
	if i < 0 {
		return item, nil, core.ErrNotFound
	}
	item, steps = peers[i], []Step{}
	item.Servers = may
	if _, err := s.o.Store.DB.ExecContext(ctx, `UPDATE tunnel_peers SET servers = ? WHERE id = ?`, may, id); err != nil {
		return item, nil, err
	}
	s.o.Audit.Record(ctx, httpx.User(c), "tunnel.peer.servers", "tunnel_peer", id, map[string]any{"name": item.Name, "servers": may})
	if err := s.reload(ctx); err != nil {
		return item, nil, err
	}
	if in := s.inside.Load(); may && item.knows == "" && in.block.IsValid() {
		steps = append(steps, widenStep([]string{item.Name}, allowedIPs(in.network, in.block)))
	}
	owns, err := s.owns(ctx, s.inside.Load().network)
	if err != nil {
		return item, nil, err
	}
	if needsCode(item, owns) {
		steps = append(steps, newCodeStep(item.Name))
	}
	steps = append(steps, s.tellOwnSteps(ctx, true)...)
	return item, steps, nil
}
