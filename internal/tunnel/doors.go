package tunnel

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/runtime"
)

// A door is a port at the address a machine has inside the tunnel. Gocker listens there itself and carries every
// connection on: through the SSH connection it already has to that server, or to an app wherever it runs. Nothing is
// routed, and the servers need no change.

const (
	doorsKey   = "tunnel.servers"
	doorsEvery = 15 * time.Second
	doorsSoon  = 2 * time.Second // while a program that is ending may still hold a port
	doorTime   = 20 * time.Second

	perDevice = 48 // connections; a database program opens several
	atAll     = 200
	maxDoors  = 100
	noteEvery = 10 * time.Minute // one line in the activity list for all connections of a device through a door

	doorSSH  = "ssh"
	doorPlug = "port"
	doorApp  = "app"
)

// Machines is what the doors need to know of the panel's servers.
type Machines interface {
	IDs() []string // in the order in which they were added
	Name(id string) string
	User(id string) string
	Machine(id string) (core.MachineState, bool)
	Reach(ctx context.Context, id, addr string) (net.Conn, error) // a connection that begins there
	SSH(ctx context.Context, id string) (net.Conn, error)         // one to its SSH server

	Host(id string) (addr string, ssh int) // where devices on the internet find it, and the port of its SSH server
	Account(id string) (system string, root bool)
	Script(ctx context.Context, id, script string, out io.Writer) error
}

type doorsSettings struct {
	On   bool `json:"on"`
	Used bool `json:"used"` // somebody came through once, so no firewall is in the way
}

// inside is an immutable snapshot of who may use the doors.
type inside struct {
	doorsSettings
	ever    bool // the doors were switched on at some time
	network netip.Prefix
	block   netip.Prefix // not valid when there is no room for doors
	devices map[netip.Addr]device
}

type device struct {
	id, name, knows string
	servers         bool
}

// savedDoors reads the snapshot. A damaged row leaves the doors shut.
func (s *Service) savedDoors(ctx context.Context, t tunnelSettings, enabled bool) (in *inside, damage, err error) {
	in = &inside{devices: map[netip.Addr]device{}}
	if !enabled {
		return in, nil, nil
	}
	if in.network, err = netip.ParsePrefix(t.Network); err != nil {
		return nil, nil, err
	}
	if in.ever, err = s.o.Store.Setting(ctx, doorsKey, &in.doorsSettings); err != nil && !in.ever {
		return nil, nil, err
	} else if err != nil {
		in.doorsSettings, damage = doorsSettings{}, err
	}
	peers, err := s.peers(ctx)
	if err != nil {
		return nil, nil, err
	}
	var addrs []netip.Addr
	for _, p := range peers {
		if ip, err := netip.ParseAddr(p.Address); err == nil {
			addrs = append(addrs, ip)
			in.devices[ip] = device{p.ID, p.Name, p.knows, p.Servers}
		}
	}
	var room bool
	in.block, room = roomForDoors(in.network, addrs)
	in.On = in.On && room
	return in, damage, nil
}

// Doors is the block of addresses at which the doors are, "" while nobody uses them.
func (s *Service) Doors() string {
	if in := s.inside.Load(); in.On {
		return in.block.String()
	}
	return ""
}

// lacksDoors reports whether the doors are switched on, but the tunnel that runs was started without their addresses.
func (s *Service) lacksDoors() bool {
	in := s.inside.Load()
	return in.On && s.up(serverAddr(in.network)) && !s.up(placeAddr(in.block, 1))
}

func (s *Service) doorsOpen() bool { return s.inside.Load().On && s.policy.Load().tunnelOpen() }

// mayPass knows a device by its address: WireGuard drops whatever comes from an address that does not belong to the key.
func (s *Service) mayPass(from netip.Addr) (device, bool) {
	if !s.doorsOpen() {
		return device{}, false
	}
	d, ok := s.inside.Load().devices[from]
	return d, ok && d.servers
}

type door struct {
	id       string
	place    int // of the address at which people see it
	port     int
	serverID string // where it leads, "" = this machine
	kind     string
	appID    string
	name     string
	host     string
	target   int
	web      bool
}

func (s *Service) doors(ctx context.Context) ([]door, error) {
	rows, err := s.o.Store.DB.QueryContext(ctx, `SELECT id, place, port, server_id, kind, COALESCE(app_id, ''), name, host, target, web FROM tunnel_doors ORDER BY created_at, port`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []door
	for rows.Next() {
		var d door
		if err := rows.Scan(&d.id, &d.place, &d.port, &d.serverID, &d.kind, &d.appID, &d.name, &d.host, &d.target, &d.web); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Service) places(ctx context.Context) (map[string]int, error) {
	rows, err := s.o.Store.DB.QueryContext(ctx, `SELECT server_id, place FROM tunnel_places`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var place int
		if err := rows.Scan(&id, &place); err != nil {
			return nil, err
		}
		out[id] = place
	}
	return out, rows.Err()
}

func (s *Service) machineIDs() []string {
	if s.Machines == nil {
		return []string{""}
	}
	return append([]string{""}, s.Machines.IDs()...)
}

// reconcile gives every new machine an address and its SSH door, both at once: an SSH door that somebody closed later
// stays closed. What belongs to servers that are gone goes too. lobby.look is held.
func (s *Service) reconcile(ctx context.Context) error {
	places, err := s.places(ctx)
	if err != nil {
		return err
	}
	ids := s.machineIDs()
	fresh := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return places[id] > 0 })
	var gone []string
	for id := range places {
		if !slices.Contains(ids, id) {
			gone = append(gone, id)
			delete(places, id)
		}
	}
	if len(gone) == 0 && (len(fresh) == 0 || len(places) >= maxPlaces) {
		return nil
	}
	sshHere := slices.Contains(fresh, "") && s.answersSSH(ctx)
	return s.o.Store.Tx(ctx, func(tx *sql.Tx) error {
		for _, id := range gone {
			if _, err := tx.ExecContext(ctx, `DELETE FROM tunnel_doors WHERE server_id = ? AND kind <> 'app'`, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM tunnel_places WHERE server_id = ?`, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM tunnel_own WHERE server_id = ?`, id); err != nil {
				return err
			}
		}
		numbers, err := doorNumbers(ctx, tx)
		if err != nil {
			return err
		}
		for _, id := range fresh {
			place := nextPlace(places, numbers)
			if place == 0 {
				break
			}
			places[id] = place
			if _, err := tx.ExecContext(ctx, `INSERT INTO tunnel_places (server_id, place) VALUES (?,?)`, id, place); err != nil {
				return err
			}
			if id == "" && !sshHere {
				continue
			}
			if err := s.addDoor(ctx, tx, &door{place: place, serverID: id, kind: doorSSH, name: "SSH"}, numbers[place], ""); err != nil {
				return err
			}
		}
		return nil
	})
}

// answersSSH looks once whether this machine has an SSH server at all.
func (s *Service) answersSSH(ctx context.Context) bool {
	conn, err := s.dial(ctx, door{kind: doorSSH})
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// nextPlace goes on behind the last place, and only then takes one that became free: people may still remember it.
func nextPlace(places map[string]int, numbers map[int]map[int]bool) int {
	used, highest := map[int]bool{}, 0
	for _, p := range places {
		used[p], highest = true, max(highest, p)
	}
	for p := range numbers { // a door that outlived the server at whose address it is
		highest = max(highest, p)
	}
	if highest < maxPlaces {
		return highest + 1
	}
	for _, shared := range []bool{false, true} {
		for p := 1; p <= maxPlaces; p++ {
			if !used[p] && (shared || len(numbers[p]) == 0) {
				return p
			}
		}
	}
	return 0
}

// doorNumbers are the ports in use at every place.
func doorNumbers(ctx context.Context, tx *sql.Tx) (map[int]map[int]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT place, port FROM tunnel_doors`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]map[int]bool{}
	for rows.Next() {
		var place, port int
		if err := rows.Scan(&place, &port); err != nil {
			return nil, err
		}
		if out[place] == nil {
			out[place] = map[int]bool{}
		}
		out[place][port] = true
	}
	return out, rows.Err()
}

// addDoor chooses the number of a door and stores it. From then on the number never changes.
func (s *Service) addDoor(ctx context.Context, tx *sql.Tx, d *door, taken map[int]bool, by string) error {
	target := d.target
	if d.kind == doorSSH {
		target = 22 // whatever port it has there
	}
	if d.port = s.freeDoor(d.place, doorPort(target), taken); d.port == 0 {
		return errTooManyDoors
	}
	d.id = core.NewID("door")
	_, err := tx.ExecContext(ctx, `INSERT INTO tunnel_doors (id, place, port, server_id, kind, app_id, name, host, target, web, created_by, created_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		d.id, d.place, d.port, d.serverID, d.kind, sql.NullString{String: d.appID, Valid: d.appID != ""}, d.name, d.host, d.target, d.web, by, core.Now())
	return err
}

// freeDoor is the wanted number, or the next one that no door and no other program has.
func (s *Service) freeDoor(place, want int, taken map[int]bool) int {
	at := placeAddr(s.inside.Load().block, place).String()
	for range maxPort - doorsFrom + 1 {
		if !taken[want] {
			l, err := s.listen(net.JoinHostPort(at, strconv.Itoa(want)))
			if err == nil {
				_ = l.Close()
			}
			if err == nil || !portBusy(err) { // while the tunnel is off nobody can tell
				return want
			}
		}
		if want++; want > maxPort {
			want = doorsFrom
		}
	}
	return 0
}

// lobby holds the doors that are open and whoever is inside.
type lobby struct {
	look sync.Mutex // one look at the doors at a time

	mu    sync.Mutex // guards the rest, only ever for a moment
	run   context.Context
	open  map[string]*opening // by door
	in    map[*passage]bool
	noted map[string]time.Time // by device and door
	wg    sync.WaitGroup
}

const (
	stateOpen    = "open"
	stateWaiting = "waiting"
	stateBusy    = "busy"
)

type opening struct {
	door
	addr string
	l    net.Listener // nil while it is shut
	ctx  context.Context
	stop context.CancelFunc

	state      string
	problem    core.Text
	lastAt     int64
	lastDevice string
}

type passage struct {
	device string
	from   netip.Addr
	end    context.CancelFunc
}

var textWaiting = core.T("The tunnel is off or does not know this address yet.", "Tünel kapalı ya da bu adresi henüz bilmiyor.")

func textBusy(port int) core.Text {
	return core.Tf("Another program on this machine already uses port %[1]s, so this door cannot open. Do not sign in at that address. Close the door and open it again to get another number.",
		"Bu makinedeki başka bir program %[1]s portunu zaten kullanıyor, bu yüzden kapı açılamıyor. O adreste giriş yapmayın. Başka bir numara almak için kapıyı kapatıp yeniden açın.", strconv.Itoa(port))
}

// Run keeps the doors open until ctx ends, and the servers with a tunnel of their own up to date. While there is nothing
// to do it only waits for a change.
func (s *Service) Run(ctx context.Context) {
	s.lobby.mu.Lock()
	s.lobby.run = ctx
	s.lobby.mu.Unlock()
	defer func() {
		s.settle(nil)
		s.lobby.wg.Wait()
	}()
	for soon := 5; ; {
		if err := s.look(ctx); err != nil && ctx.Err() == nil {
			slog.Error("the doors of the tunnel were not looked at", "err", err)
		}
		wait := s.tendOwns(ctx) // 0 = until something changes
		if s.inside.Load().On {
			if wait = doorsEvery; soon > 0 && s.anyBusy() {
				soon, wait = soon-1, doorsSoon
			}
		}
		var again <-chan time.Time
		if wait > 0 {
			again = time.After(wait)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.doorsWake:
		case <-again:
		}
	}
}

// look brings the doors in line with the servers, the settings and the addresses this machine has.
func (s *Service) look(ctx context.Context) error {
	s.lobby.look.Lock()
	defer s.lobby.look.Unlock()
	if !s.inside.Load().On {
		s.settle(nil)
		return nil
	}
	if err := s.reconcile(ctx); err != nil {
		return err
	}
	all, err := s.doors(ctx)
	if err != nil {
		return err
	}
	s.settle(all)
	return nil
}

// settle opens and shuts doors. Those that are not in the list are shut, and whoever is in them is sent out.
func (s *Service) settle(all []door) {
	block, ifs, err := s.inside.Load().block, []iface(nil), error(nil)
	if len(all) > 0 {
		ifs, err = s.interfaces()
	}
	b := &s.lobby
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.run == nil || b.run.Err() != nil || !s.doorsOpen() {
		all = nil
	}
	for id, o := range b.open {
		if !slices.ContainsFunc(all, func(d door) bool { return d.id == id }) {
			o.shut()
			delete(b.open, id)
		}
	}
	if err != nil {
		return // the system does not tell its addresses at the moment: leave everything as it is
	}
	if b.open == nil {
		b.open = map[string]*opening{}
	}
	for _, d := range all {
		o := b.open[d.id]
		if o == nil {
			o = &opening{door: d}
			b.open[d.id] = o
		}
		at := placeAddr(block, d.place)
		o.addr = net.JoinHostPort(at.String(), strconv.Itoa(d.port))
		if !slices.ContainsFunc(ifs, func(i iface) bool { return i.up && i.has(at) }) {
			o.shut()
			o.state, o.problem = stateWaiting, textWaiting
			continue
		}
		if o.l == nil {
			s.openUp(o)
		}
	}
}

// openUp begins to listen. lobby.mu is held.
func (s *Service) openUp(o *opening) {
	l, err := s.listen(o.addr)
	switch {
	case err == nil:
		o.l, o.state, o.problem = l, stateOpen, core.Text{}
		o.ctx, o.stop = context.WithCancel(s.lobby.run)
		ctx := o.ctx
		s.lobby.wg.Go(func() { s.greet(ctx, o, l) })
	case addrMissing(err):
		o.state, o.problem = stateWaiting, textWaiting
	case portBusy(err):
		o.state, o.problem = stateBusy, textBusy(o.port)
	default:
		slog.Error("a door of the tunnel does not open", "addr", o.addr, "err", err)
		o.state, o.problem = stateBusy, core.Tf("This machine does not let Gocker open port %[1]s.", "Bu makine Gocker'ın %[1]s portunu açmasına izin vermiyor.", strconv.Itoa(o.port))
	}
}

func (o *opening) shut() {
	if o.l != nil {
		_ = o.l.Close()
		o.stop()
		o.l = nil
	}
}

func (s *Service) anyBusy() bool {
	s.lobby.mu.Lock()
	defer s.lobby.mu.Unlock()
	for _, o := range s.lobby.open {
		if o.state == stateBusy {
			return true
		}
	}
	return false
}

func (s *Service) greet(ctx context.Context, o *opening, l net.Listener) {
	for {
		near, err := l.Accept()
		switch {
		case err == nil:
			s.lobby.wg.Go(func() { s.welcome(ctx, o, near) })
		case ctx.Err() != nil || errors.Is(err, net.ErrClosed):
			return
		default: // for example too many open files
			select {
			case <-ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
}

// welcome looks at who is there before anything is dialled.
func (s *Service) welcome(ctx context.Context, o *opening, near net.Conn) {
	defer near.Close()
	ctx, end := context.WithCancel(ctx)
	defer end()
	p, d := s.enter(o, near.RemoteAddr(), end)
	if p == nil {
		return
	}
	defer s.leave(p)
	done, err := func() {}, error(nil)
	if o.door.kind == doorApp {
		done, err = s.Awake.Keep(ctx, o.door.appID)
	}
	var far net.Conn
	if err == nil {
		defer done()
		far, err = s.dial(ctx, o.door)
	}
	if err != nil {
		if ctx.Err() == nil {
			s.lobby.mu.Lock()
			o.problem = whyNot(err)
			s.lobby.mu.Unlock()
		}
		return
	}
	s.passed(ctx, o, d)
	runtime.Join(ctx, near, far)
}

// enter lets a device in when it may and there is room. A change of its rights that comes a moment later finds it in
// the list and ends it.
func (s *Service) enter(o *opening, at net.Addr, end context.CancelFunc) (*passage, device) {
	peer, err := netip.ParseAddrPort(at.String())
	if err != nil {
		return nil, device{}
	}
	from := peer.Addr().Unmap()
	b := &s.lobby
	b.mu.Lock()
	defer b.mu.Unlock()
	d, ok := s.mayPass(from)
	if !ok {
		return nil, d
	}
	n := 0
	for p := range b.in {
		if p.device == d.id {
			n++
		}
	}
	if n >= perDevice || len(b.in) >= atAll {
		o.problem = errTooMany.Message
		return nil, d
	}
	p := &passage{d.id, from, end}
	if b.in == nil {
		b.in = map[*passage]bool{}
	}
	b.in[p] = true
	return p, d
}

func (s *Service) leave(p *passage) {
	s.lobby.mu.Lock()
	defer s.lobby.mu.Unlock()
	delete(s.lobby.in, p)
}

// cutStrangers ends the connections of devices that were removed or lost the right.
func (s *Service) cutStrangers() {
	s.lobby.mu.Lock()
	defer s.lobby.mu.Unlock()
	for p := range s.lobby.in {
		if d, ok := s.mayPass(p.from); !ok || d.id != p.device {
			p.end()
		}
	}
}

// passed remembers that a device came through.
func (s *Service) passed(ctx context.Context, o *opening, d device) {
	b, now, key := &s.lobby, time.Now(), d.id+" "+o.id
	b.mu.Lock()
	o.problem, o.lastAt, o.lastDevice = core.Text{}, now.UnixMilli(), d.name
	for k, at := range b.noted {
		if now.Sub(at) > noteEvery {
			delete(b.noted, k)
		}
	}
	_, known := b.noted[key]
	if !known {
		if b.noted == nil {
			b.noted = map[string]time.Time{}
		}
		b.noted[key] = now
	}
	addr := o.addr
	b.mu.Unlock()
	if known {
		return
	}
	ctx = context.WithoutCancel(ctx)
	s.o.Audit.Record(ctx, nil, "tunnel.door.use", "tunnel_door", o.id, map[string]any{"name": o.name, "device": d.name, "address": addr})
	if in := s.inside.Load(); d.knows == "" || !in.Used {
		if err := s.learnUse(ctx, d); err != nil {
			slog.Error("the first use of a door was not written down", "err", err)
		}
	}
}

// learnUse ends two hints: this device knows the way to the servers, and no firewall is in between.
func (s *Service) learnUse(ctx context.Context, d device) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.o.Store.DB.ExecContext(ctx, `UPDATE tunnel_peers SET knows = ? WHERE id = ? AND knows = ''`, knowsDoors, d.id); err != nil {
		return err
	}
	if in := s.inside.Load(); in.On && !in.Used {
		if err := s.o.Store.SetSetting(ctx, doorsKey, doorsSettings{On: true, Used: true}); err != nil {
			return err
		}
	}
	return s.load(ctx)
}

// dial opens a connection to where a door leads.
func (s *Service) dial(ctx context.Context, d door) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, doorTime)
	defer cancel()
	at := net.JoinHostPort(d.host, strconv.Itoa(d.target))
	switch {
	case d.kind == doorApp:
		at = ""
		if s.Where != nil {
			at = s.Where(d.appID)
		}
		if at == "" {
			return nil, errNotRunning
		}
	case d.serverID != "" && s.Machines == nil:
		return nil, errNoServer
	case d.serverID != "" && d.kind == doorSSH:
		return s.Machines.SSH(ctx, d.serverID)
	case d.serverID != "":
		return s.Machines.Reach(ctx, d.serverID, at)
	case d.kind == doorSSH:
		port := 0
		if s.HereSSH != nil {
			port = s.HereSSH(ctx)
		}
		if port == 0 {
			return nil, errNoSSH
		}
		at = net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", at)
	if err != nil && d.kind == doorApp {
		return nil, core.Unavailable("app_silent", core.T("The app does not answer at its port at the moment.", "Uygulama şu anda kendi portunda yanıt vermiyor.")).With(err)
	}
	if err != nil {
		return nil, core.Unavailable("port_silent", core.Tf("Nothing answers at %[1]s on this machine.", "Bu makinede %[1]s adresinde yanıt veren bir şey yok.", at)).With(err)
	}
	if s.isPanel(conn.RemoteAddr()) {
		_ = conn.Close()
		return nil, errDoorToPanel
	}
	return conn, nil
}

// isPanel recognises the panel's own port at any address of this machine. The panel trusts connections that come from
// here, and a door would make every device look like that.
func (s *Service) isPanel(at net.Addr) bool {
	a, err := netip.ParseAddrPort(at.String())
	if err != nil || strconv.Itoa(int(a.Port())) != s.listenPort {
		return false
	}
	ip := a.Addr().Unmap().WithZone("")
	return ip.IsLoopback() || ip.IsUnspecified() || ip == s.base || len(s.ownAddrs(func(p netip.Prefix) bool { return p.Addr() == ip })) > 0
}

// whyNot is the sentence for people.
func whyNot(err error) core.Text {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Message
	}
	return core.T("The connection could not be made. Try again in a moment.", "Bağlantı kurulamadı. Biraz sonra yeniden deneyin.")
}
