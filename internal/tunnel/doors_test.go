package tunnel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/auth"
	"github.com/boracomet/gocker/internal/core"
)

// farAway are servers that answer everything by saying who they are, and then repeat what they hear.
type farAway struct {
	mu    sync.Mutex
	ids   []string
	calls atomic.Int32
	away  error
	guest bool // the panel is no administrator there
	run   func(ctx context.Context, id, script string, out io.Writer) error
}

func (f *farAway) IDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.ids)
}

func (f *farAway) set(ids ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ids = ids
}

func (f *farAway) Name(id string) string                    { return "name of " + id }
func (f *farAway) Machine(string) (core.MachineState, bool) { return core.MachineState{}, true }

func (f *farAway) Reach(_ context.Context, id, addr string) (net.Conn, error) {
	f.calls.Add(1)
	if f.away != nil {
		return nil, f.away
	}
	return talker(id + " " + addr)
}

func (f *farAway) SSH(_ context.Context, id string) (net.Conn, error) {
	f.calls.Add(1)
	return talker(id + " ssh")
}

func (f *farAway) Host(string) (string, int) { return "203.0.113.7", 2222 }

func (f *farAway) User(string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.guest {
		return "ops"
	}
	return "root"
}

func (f *farAway) Account(string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return "Linux", !f.guest
}

func (f *farAway) Script(ctx context.Context, id, script string, out io.Writer) error {
	f.mu.Lock()
	run := f.run
	f.mu.Unlock()
	if run == nil {
		return errors.New("no shell")
	}
	return run(ctx, id, script, out)
}

func talker(greeting string) (net.Conn, error) {
	near, far, err := tcpPair()
	if err != nil {
		return nil, err
	}
	go chat(far, greeting)
	return near, nil
}

// chat greets, repeats, and says goodbye when the other side has said everything.
func chat(c net.Conn, greeting string) {
	defer c.Close()
	_, _ = io.WriteString(c, greeting+"\n")
	_, _ = io.Copy(c, c)
	_, _ = io.WriteString(c, "bye")
}

func tcpPair() (a, b net.Conn, err error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	defer l.Close()
	if a, err = net.Dial("tcp", l.Addr().String()); err != nil {
		return nil, nil, err
	}
	b, err = l.Accept()
	return a, b, err
}

// hall is the network inside the tunnel. Visitors come from any address they like.
type hall struct {
	t    *testing.T
	busy error

	mu   sync.Mutex
	open map[string]*hallDoor
	held map[string]bool // by another program
}

type hallDoor struct {
	h    *hall
	addr string
	in   chan net.Conn
	done chan struct{}
	once sync.Once
}

type visitor struct {
	*net.TCPConn
	from net.Addr
}

func (v visitor) RemoteAddr() net.Addr { return v.from }

func newHall(t *testing.T) *hall {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, busy := net.Listen("tcp", l.Addr().String())
	if !portBusy(busy) {
		t.Fatal(busy)
	}
	return &hall{t: t, busy: busy, open: map[string]*hallDoor{}, held: map[string]bool{}}
}

func (h *hall) listen(addr string) (net.Listener, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held[addr] || h.open[addr] != nil {
		return nil, h.busy
	}
	d := &hallDoor{h: h, addr: addr, in: make(chan net.Conn), done: make(chan struct{})}
	h.open[addr] = d
	return d, nil
}

func (d *hallDoor) Addr() net.Addr { return net.TCPAddrFromAddrPort(netip.MustParseAddrPort(d.addr)) }

func (d *hallDoor) Accept() (net.Conn, error) {
	select {
	case c := <-d.in:
		return c, nil
	case <-d.done:
		return nil, net.ErrClosed
	}
}

func (d *hallDoor) Close() error {
	d.once.Do(func() {
		d.h.mu.Lock()
		delete(d.h.open, d.addr)
		d.h.mu.Unlock()
		close(d.done)
	})
	return nil
}

func (h *hall) hold(addr string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.held[addr] = true
}

func (h *hall) isOpen(addr string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.open[addr] != nil
}

// knock connects from an address to an address; where nobody listens the connection is closed. Reading never waits for ever.
func (h *hall) knock(from, addr string) *net.TCPConn {
	h.t.Helper()
	h.mu.Lock()
	d := h.open[addr]
	h.mu.Unlock()
	mine, theirs, err := tcpPair()
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = mine.Close() })
	_ = mine.SetDeadline(time.Now().Add(time.Minute))
	if d == nil {
		_ = theirs.Close()
		return mine.(*net.TCPConn)
	}
	select {
	case d.in <- visitor{theirs.(*net.TCPConn), net.TCPAddrFromAddrPort(netip.AddrPortFrom(netip.MustParseAddr(from), 40000))}:
	case <-d.done:
		_ = theirs.Close()
	}
	return mine.(*net.TCPConn)
}

// says reads the greeting, "" when the door was shut.
func says(c net.Conn) string {
	var line []byte
	one := make([]byte, 1)
	for {
		if _, err := c.Read(one); err != nil {
			return ""
		}
		if one[0] == '\n' {
			return string(line)
		}
		line = append(line, one[0])
	}
}

// ended reports whether a connection was cut, and not only silent.
func ended(c net.Conn) bool {
	_, err := io.Copy(io.Discard, c)
	var slow net.Error
	return !errors.As(err, &slow) || !slow.Timeout()
}

type doorsWorld struct {
	*panel
	h     *hall
	far   *farAway
	phone peer
	other peer // may not use the doors
	stop  func()
}

// tunnelUp are the addresses of a tunnel that knows the doors.
func tunnelUp(network string) func() ([]iface, error) {
	n := netip.MustParsePrefix(network)
	block, _ := doorsBlock(n)
	i := iface{up: true, addrs: []netip.Prefix{netip.PrefixFrom(serverAddr(n), n.Bits())}}
	for _, a := range blockAddrs(block) {
		i.addrs = append(i.addrs, netip.PrefixFrom(a, 32))
	}
	return func() ([]iface, error) { return []iface{i}, nil }
}

func newDoors(t *testing.T, addr string) *doorsWorld {
	t.Helper()
	w := &doorsWorld{panel: newPanel(t, addr), h: newHall(t), far: &farAway{ids: []string{"srv_a", "srv_b"}}}
	w.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8", "network": "10.77.5.0/24"}, nil)
	w.ok("PUT", "/access", accessSettings{Mode: modeTunnel}, nil)
	var a, b peerAnswer
	w.ok("POST", "/tunnel/peers", obj{"name": "phone", "os": "ios", "servers": true}, &a)
	w.ok("POST", "/tunnel/peers", obj{"name": "guest", "os": "ios"}, &b)
	w.phone, w.other = a.Item, b.Item
	if !w.phone.Servers || w.other.Servers {
		t.Fatal("the right was not taken over")
	}
	w.begin()
	w.ok("PUT", "/tunnel/servers", obj{"on": true}, nil)
	return w
}

// begin runs the doors, as after a restart of the program when called again.
func (w *doorsWorld) begin() {
	w.s.interfaces, w.s.listen, w.s.Machines = tunnelUp("10.77.5.0/24"), w.h.listen, w.far
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.s.Run(ctx); close(done) }()
	w.stop = func() { cancel(); <-done }
	w.t.Cleanup(w.stop)
	for {
		w.s.lobby.mu.Lock()
		ready := w.s.lobby.run != nil
		w.s.lobby.mu.Unlock()
		if ready {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func (w *doorsWorld) view() (a doorsAnswer) {
	w.t.Helper()
	w.ok("GET", "/tunnel/servers", nil, &a)
	return a
}

func (w *doorsWorld) doorsOf(id string) []doorView {
	w.t.Helper()
	for _, m := range w.view().Items {
		if m.ID == id {
			return m.Doors
		}
	}
	return nil
}

func (w *doorsWorld) make(in obj) (doorView, core.Text) {
	w.t.Helper()
	var a struct {
		Item doorView
		Note core.Text
	}
	w.ok("POST", "/tunnel/doors", in, &a)
	return a.Item, a.Note
}

func (d doorView) at() string { return net.JoinHostPort(d.Address, strconv.Itoa(d.Port)) }

func TestBlocks(t *testing.T) {
	for _, network := range []string{"10.77.0.0/16", "10.77.5.0/24", "192.168.4.128/25"} {
		n := netip.MustParsePrefix(network)
		doors, ok1 := doorsBlock(n)
		own, ok2 := ownBlock(n)
		if !ok1 || !ok2 || doors.Bits() != 27 || own.Bits() != 27 || doors != doors.Masked() || own != own.Masked() || doors.Overlaps(own) ||
			!n.Contains(doors.Addr()) || !n.Contains(own.Addr()) || inBlocks(n, serverAddr(n)) {
			t.Errorf("%s: %v %v", network, doors, own)
		}
		all := blockAddrs(doors)
		if last := all[len(all)-1]; len(all) != maxPlaces || !n.Contains(last.Next()) || n.Contains(last.Next().Next()) || all[0] != doors.Addr().Next() {
			t.Errorf("%s: %v", network, all)
		}
		used := map[netip.Addr]bool{}
		for range 200 {
			a, ok := freeAddress(n, used, netip.Addr{}, true)
			if !ok {
				break
			}
			if used[a] = true; inBlocks(n, a) {
				t.Fatalf("%s: a device got %s", network, a)
			}
		}
		if want := map[int]int{16: 200, 24: 190, 25: 62}[n.Bits()]; len(used) != want {
			t.Errorf("%s: room for %d devices, want %d", network, len(used), want)
		}
	}
	if doors, _ := doorsBlock(netip.MustParsePrefix("10.77.5.0/24")); doors.String() != "10.77.5.224/27" || placeAddr(doors, 2).String() != "10.77.5.226" {
		t.Error(doors)
	}
	for _, network := range []string{"10.77.5.0/26", "10.77.5.0/27", "10.77.5.0/28", "10.77.5.0/29"} {
		n := netip.MustParsePrefix(network)
		if _, ok := doorsBlock(n); ok || inBlocks(n, n.Addr().Next()) {
			t.Errorf("%s has blocks", network)
		}
	}
	if a := placeAddr(netip.Prefix{}, 1); a.IsValid() { // the tunnel was set up anew a moment ago
		t.Error(a)
	}
	if _, ok := roomForDoors(netip.MustParsePrefix("10.77.5.0/24"), []netip.Addr{netip.MustParseAddr("10.77.5.200")}); ok {
		t.Error("a device from before sits in a block")
	}
}

// The running tunnel still knows the key of a removed device, so nobody may get its address soon.
func TestAddressesInTurn(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	p.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8", "network": "10.77.0.0/24"}, nil)
	add := func(name string) peer {
		var a peerAnswer
		p.ok("POST", "/tunnel/peers", obj{"name": name, "os": "ios"}, &a)
		return a.Item
	}
	first := add("a")
	add("b")
	p.ok("DELETE", "/tunnel/peers/"+first.ID, nil, nil)
	if next := add("c"); first.Address != "10.77.0.2" || next.Address != "10.77.0.4" {
		t.Errorf("%s, then %s", first.Address, next.Address)
	}
	p.open(p.s.o)
	if next := add("d"); next.Address != "10.77.0.5" {
		t.Errorf("after a restart: %s", next.Address)
	}
}

// Before, nobody wrote down which address was given out last, and the first thing people do may be to replace a lost phone.
func TestLostPhoneFromBefore(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	p.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8", "network": "10.77.0.0/24"}, nil)
	var lost, next peerAnswer
	p.ok("POST", "/tunnel/peers", obj{"name": "laptop", "os": "macos"}, nil)
	p.ok("POST", "/tunnel/peers", obj{"name": "phone", "os": "ios"}, &lost)
	if _, err := p.s.o.Store.DB.Exec(`DELETE FROM settings WHERE key = ?`, lastAddressKey); err != nil {
		t.Fatal(err)
	}
	p.open(p.s.o)
	p.ok("DELETE", "/tunnel/peers/"+lost.Item.ID, nil, nil)
	if p.ok("POST", "/tunnel/peers", obj{"name": "phone", "os": "ios", "servers": true}, &next); next.Item.Address != "10.77.0.4" {
		t.Errorf("the lost phone had %s, the new one gets %s", lost.Item.Address, next.Item.Address)
	}
}

// A company whose devices fill the last addresses already goes on as before: there is no room for doors, so nothing is kept free.
func TestFullTunnelFromBefore(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	p.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8", "network": "10.77.0.0/24"}, nil)
	for n := 2; n <= 200; n++ {
		if _, err := p.s.o.Store.DB.Exec(`INSERT INTO tunnel_peers (id, name, public_key, preshared_enc, address, created_by, created_at) VALUES (?, ?, ?, '', ?, 'u', 1)`,
			fmt.Sprint("peer_", n), fmt.Sprint("d", n), fmt.Sprint("k", n), fmt.Sprint("10.77.0.", n)); err != nil {
			t.Fatal(err)
		}
	}
	p.open(p.s.o)
	var a peerAnswer
	if p.ok("POST", "/tunnel/peers", obj{"name": "one-more", "os": "ios"}, &a); a.Item.Address != "10.77.0.201" || field(t, a.Config, "AllowedIPs") != "10.77.0.1/32" {
		t.Errorf("%s\n%s", a.Item.Address, a.Config)
	}
}

// A tunnel from before the doors has to be restarted once, and no other one ever.
func TestOldInterface(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	p.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8", "network": "10.77.0.0/24", "port": 51820}, nil)
	p.taken[51820] = true // the tunnel runs
	p.ok("POST", "/tunnel/peers", obj{"name": "phone", "os": "ios"}, nil)
	p.ok("PUT", "/access", accessSettings{Mode: modeTunnel}, nil)
	setup := func() (string, tunnelView) {
		var c serverView
		var v tunnelView
		p.ok("GET", "/tunnel/server-config", nil, &c)
		p.ok("GET", "/tunnel", nil, &v)
		checkSteps(t, "setup", c.Steps)
		return flat(t, c.Steps), v
	}
	const firewall, restart, refresh = "ufw allow in on gocker to 10.77.0.224/27 port 20001:65535 proto tcp", "systemctl restart wg-quick@gocker", "wg syncconf"
	p.s.interfaces = ifs("127.0.0.1/8", "10.77.0.1/24")
	if text, _ := setup(); !strings.Contains(text, refresh) || strings.Contains(text, restart) || strings.Contains(text, "20001") {
		t.Errorf("switched off: %s", text)
	}
	var a doorsAnswer
	p.ok("PUT", "/tunnel/servers", obj{"on": true, "devices": []string{}}, &a)
	if a.Ready || !strings.Contains(a.Problem.EN, "addresses of your servers") || len(a.Steps) != 1 || !strings.HasSuffix(a.Steps[0].Link, "/#/access/devices") {
		t.Errorf("%+v", a)
	}
	text, v := setup()
	if !strings.Contains(text, "cat > /etc/wireguard/gocker.conf") || !strings.Contains(text, firewall) || !strings.Contains(text, restart) || strings.Contains(text, refresh) || strings.Contains(text, "apt install") {
		t.Errorf("without the addresses: %s", text)
	}
	if !strings.Contains(v.Status.Message.EN, "addresses of your servers") || len(v.Steps) != 1 {
		t.Errorf("%+v", v)
	}
	p.s.interfaces = ifs("127.0.0.1/8", "10.77.0.1/24", "10.77.0.225/32")
	if text, v := setup(); !strings.Contains(text, refresh) || strings.Contains(text, restart) || len(v.Steps) != 0 {
		t.Errorf("with the addresses: %s", text)
	}
	if p.ok("GET", "/tunnel/servers", nil, &a); !a.Ready || !a.Problem.IsZero() || !strings.Contains(flat(t, a.Steps), firewall) {
		t.Errorf("%+v", a)
	}
	p.ok("PUT", "/tunnel/servers", obj{"on": false}, nil)
	p.s.interfaces = ifs("127.0.0.1/8", "10.77.0.1/24")
	if text, _ := setup(); !strings.Contains(text, refresh) || strings.Contains(text, restart) || !strings.Contains(text, strings.Replace(firewall, "allow", "delete allow", 1)) {
		t.Errorf("switched off again: %s", text)
	}
}

// This is the promise: whoever adds a server later touches neither the tunnel nor a device.
func TestServerAddedLater(t *testing.T) {
	w := newDoors(t, "127.0.0.1:7878")
	file := func() string {
		var c serverView
		w.ok("GET", "/tunnel/server-config", nil, &c)
		return c.Config
	}
	before, allowed := file(), w.view().Allowed
	w.far.set("srv_a", "srv_b", "srv_new")
	doors := w.doorsOf("srv_new")
	if len(doors) != 1 || doors[0].at() != "10.77.5.228:20022" || doors[0].State != stateOpen || doors[0].Kind != doorSSH {
		t.Fatalf("%+v", doors)
	}
	if file() != before || w.view().Allowed != allowed || allowed != "10.77.5.1/32, 10.77.5.224/27" {
		t.Error("the settings changed")
	}
	if got := says(w.h.knock(w.phone.Address, doors[0].at())); got != "srv_new ssh" {
		t.Errorf("%q", got)
	}

	// The address of a server that is gone rests, too.
	w.far.set("srv_a", "srv_new", "srv_c")
	if got := w.doorsOf("srv_c"); len(got) != 1 || got[0].Address != "10.77.5.229" || w.h.isOpen("10.77.5.227:20022") {
		t.Errorf("%+v", got)
	}
	many := []string{"srv_a", "srv_new", "srv_c"}
	for i := range 40 {
		many = append(many, fmt.Sprintf("srv_%02d", i))
	}
	w.far.set(many...)
	seen := map[string]bool{}
	for _, m := range w.view().Items {
		if m.Address != "" && seen[m.Address] {
			t.Errorf("%s twice", m.Address)
		}
		seen[m.Address] = true
	}
	if len(seen) != maxPlaces+1 { // and "" for those that found none
		t.Errorf("%d addresses", len(seen))
	}
	w.refused(409, "too_many_servers", "", "POST", "/tunnel/doors", obj{"serverId": "srv_39", "kind": "port", "target": 80})
}

func TestDoor(t *testing.T) {
	w := newDoors(t, "127.0.0.1:7878")
	d, note := w.make(obj{"serverId": "srv_a", "kind": "port", "target": 5432, "name": " PostgreSQL "})
	if d.at() != "10.77.5.226:25432" || d.State != stateOpen || d.Name != "PostgreSQL" || d.Host != "127.0.0.1" || !note.IsZero() || d.LastAt != 0 {
		t.Fatalf("%+v %v", d, note)
	}
	c := w.h.knock(w.phone.Address, d.at())
	if got := says(c); got != "srv_a 127.0.0.1:5432" {
		t.Errorf("%q", got)
	}
	_, _ = io.WriteString(c, "hello ")
	_ = c.CloseWrite()
	if rest, _ := io.ReadAll(c); string(rest) != "hello bye" {
		t.Errorf("%q", rest)
	}
	if got := w.doorsOf("srv_a"); len(got) != 2 || got[1].LastAt == 0 || got[1].LastDevice != "phone" {
		t.Errorf("%+v", got)
	}
	says(w.h.knock(w.phone.Address, d.at()))
	if log := w.audit(); strings.Count(log, "tunnel.door.use") != 1 || !strings.Contains(log, "tunnel.door.open") || !strings.Contains(log, "tunnel.servers") {
		t.Errorf("activity:\n%s", log)
	}
	if text := flat(t, w.view().Steps); strings.Contains(text, "ufw") {
		t.Error("somebody came through, so no firewall is in the way")
	}
	if d, _ := w.make(obj{"serverId": "srv_b", "kind": "port", "host": "192.168.1.50", "target": 80, "web": true}); says(w.h.knock(w.phone.Address, d.at())) != "srv_b 192.168.1.50:80" || !d.Web || d.Port != 20080 {
		t.Errorf("%+v", d)
	}

	// This machine and its apps.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go chat(c, "here")
		}
	}()
	port := l.Addr().(*net.TCPAddr).Port
	here, _ := w.make(obj{"serverId": "", "kind": "port", "target": port})
	if got := says(w.h.knock(w.phone.Address, here.at())); got != "here" || here.Address != "10.77.5.225" {
		t.Errorf("%q at %s", got, here.at())
	}
	app := core.App{ID: "app_1", Slug: "shop", Name: "Shop", Source: core.SourceImage, Driver: core.DriverDocker, ServerID: "srv_b", Port: 8080, Copies: 1, Desired: core.StateRunning, CreatedBy: "u", CreatedAt: 1, UpdatedAt: 1}
	if err := w.s.o.Store.CreateApp(t.Context(), app, nil, nil); err != nil {
		t.Fatal(err)
	}
	where := atomic.Pointer[string]{}
	w.s.Where = func(id string) string {
		if at := where.Load(); at != nil && id == "app_1" {
			return *at
		}
		return ""
	}
	d, note = w.make(obj{"serverId": "srv_b", "kind": "app", "appId": "app_1", "web": true})
	if d.at() != "10.77.5.225:28080" || d.Name != "Shop" || !strings.Contains(note.EN, "not running") {
		t.Errorf("%+v %q", d, note.EN)
	}
	at := l.Addr().String() // the app starts, or moves to another machine
	where.Store(&at)
	if got := says(w.h.knock(w.phone.Address, d.at())); got != "here" {
		t.Errorf("%q", got)
	}
	if a := w.view(); len(a.Apps) != 1 || a.Apps[0] != (doorApps{"app_1", "Shop", 8080}) {
		t.Errorf("%+v", a.Apps)
	}
	if err := w.s.o.Store.DeleteApp(t.Context(), "app_1"); err != nil {
		t.Fatal(err)
	}
	if w.view(); w.h.isOpen(d.at()) {
		t.Error("the door of a deleted app is open")
	}
}

// A server that does not answer leaves its door open, and the page says why nobody gets through.
func TestDoorThatLeadsNowhere(t *testing.T) {
	w := newDoors(t, "127.0.0.1:7878")
	w.far.away = core.Unavailable("server_away", core.T("It is away.", "Orada değil."))
	d, note := w.make(obj{"serverId": "srv_a", "kind": "port", "target": 6379})
	if !strings.Contains(note.EN, "leads nowhere at the moment. It is away.") || d.State != stateOpen {
		t.Errorf("%q %+v", note.EN, d)
	}
	if c := w.h.knock(w.phone.Address, d.at()); says(c) != "" {
		t.Error("somebody answered")
	}
	for _, x := range w.doorsOf("srv_a") {
		if x.ID == d.ID && (x.Problem.EN != "It is away." || x.LastAt != 0) {
			t.Errorf("%+v", x)
		}
	}
}

func TestStranger(t *testing.T) {
	w := newDoors(t, "127.0.0.1:7878")
	for _, from := range []string{"10.77.5.99", w.other.Address, "127.0.0.1", "172.17.0.2", "10.77.5.226", "10.77.5.1", "::1", "fe80::1"} {
		if got := says(w.h.knock(from, "10.77.5.226:20022")); got != "" {
			t.Errorf("%s got in: %q", from, got)
		}
	}
	if n := w.far.calls.Load(); n != 0 {
		t.Errorf("%d connections to a server for strangers", n)
	}
	if got := says(w.h.knock("::ffff:"+w.phone.Address, "10.77.5.226:20022")); got != "srv_a ssh" {
		t.Errorf("the phone: %q", got)
	}
}

func TestCrowd(t *testing.T) {
	w := newDoors(t, "127.0.0.1:7878")
	for range perDevice {
		if says(w.h.knock(w.phone.Address, "10.77.5.226:20022")) == "" {
			t.Fatal("too early")
		}
	}
	if says(w.h.knock(w.phone.Address, "10.77.5.227:20022")) != "" {
		t.Error("one device can take all connections")
	}
	if d := w.doorsOf("srv_b"); !strings.Contains(d[0].Problem.EN, "Too many") {
		t.Errorf("%+v", d)
	}
}

func TestCut(t *testing.T) {
	for name, change := range map[string]func(w *doorsWorld, d doorView){
		"device removed": func(w *doorsWorld, _ doorView) { w.ok("DELETE", "/tunnel/peers/"+w.phone.ID, nil, nil) },
		"right taken": func(w *doorsWorld, _ doorView) {
			w.ok("PATCH", "/tunnel/peers/"+w.phone.ID, obj{"servers": false}, nil)
		},
		"not in the list": func(w *doorsWorld, _ doorView) {
			w.ok("PUT", "/tunnel/servers", obj{"on": true, "devices": []string{w.other.ID}}, nil)
		},
		"switched off":      func(w *doorsWorld, _ doorView) { w.ok("PUT", "/tunnel/servers", obj{"on": false}, nil) },
		"door closed":       func(w *doorsWorld, d doorView) { w.ok("DELETE", "/tunnel/doors/"+d.ID, nil, nil) },
		"server gone":       func(w *doorsWorld, _ doorView) { w.far.set("srv_b"); w.view() },
		"only this machine": func(w *doorsWorld, _ doorView) { w.ok("PUT", "/access", accessSettings{Mode: modeLocal}, nil) },
		"end of Gocker":     func(w *doorsWorld, _ doorView) { w.stop() },
	} {
		t.Run(name, func(t *testing.T) {
			w := newDoors(t, "127.0.0.1:7878")
			d, _ := w.make(obj{"serverId": "srv_a", "kind": "port", "target": 5432})
			c := w.h.knock(w.phone.Address, d.at())
			if says(c) == "" {
				t.Fatal("not even in")
			}
			change(w, d)
			if !ended(c) {
				t.Error("the connection goes on")
			}
			if says(w.h.knock(w.phone.Address, d.at())) != "" {
				t.Error("it gets in again")
			}
		})
	}
}

func TestDoorPort(t *testing.T) {
	// The ports that browsers refuse to open, https://fetch.spec.whatwg.org/#port-blocking, end below the first door.
	const lastBlocked = 10080
	for target, want := range map[int]int{22: 20022, 80: 20080, 5432: 25432, 45535: 65535, 45536: 45536, 60000: 60000, 1: 20001, 65535: 65535} {
		if got := doorPort(target); got != want || got < doorsFrom || got <= lastBlocked {
			t.Errorf("%d: %d, want %d", target, got, want)
		}
	}
	w := newDoors(t, "127.0.0.1:7878")
	w.h.hold("10.77.5.226:25432")
	first, _ := w.make(obj{"serverId": "srv_a", "kind": "port", "target": 5432})
	second, _ := w.make(obj{"serverId": "srv_a", "kind": "port", "target": 5432, "host": "192.168.1.9"})
	last, _ := w.make(obj{"serverId": "srv_a", "kind": "port", "target": 65535})
	around, _ := w.make(obj{"serverId": "srv_a", "kind": "port", "target": 65535})
	if first.Port != 25433 || second.Port != 25434 || last.Port != 65535 || around.Port != 20001 {
		t.Errorf("%d %d %d %d", first.Port, second.Port, last.Port, around.Port)
	}

	// After a restart the numbers are the same, although another program took one of them.
	w.stop()
	w.h.hold(first.at())
	w.open(w.s.o)
	w.begin()
	got := map[string]doorView{}
	for _, d := range w.doorsOf("srv_a") {
		got[d.ID] = d
	}
	if d := got[first.ID]; d.Port != 25433 || d.State != stateBusy || !strings.Contains(d.Problem.EN, "25433") {
		t.Errorf("%+v", d)
	}
	if d := got[second.ID]; d.Port != 25434 || d.State != stateOpen {
		t.Errorf("%+v", d)
	}
}

// Without its addresses the tunnel has no doors, and they open when it is back.
func TestTunnelGoesAndComes(t *testing.T) {
	w := newDoors(t, "127.0.0.1:7878")
	w.stop()
	w.s.interfaces = ifs("127.0.0.1/8")
	w.s.lobby.mu.Lock()
	w.s.lobby.run = t.Context()
	w.s.lobby.mu.Unlock()
	if d := w.doorsOf("srv_a"); d[0].State != stateWaiting || d[0].Problem.IsZero() || w.view().Ready || w.h.isOpen(d[0].at()) {
		t.Errorf("%+v", d)
	}
	w.s.interfaces = tunnelUp("10.77.5.0/24")
	if d := w.doorsOf("srv_a"); d[0].State != stateOpen || !w.view().Ready || says(w.h.knock(w.phone.Address, d[0].at())) == "" {
		t.Errorf("%+v", d)
	}
	w.s.settle(nil)
	w.s.lobby.wg.Wait()
}

func TestClosedStaysClosed(t *testing.T) {
	w := newDoors(t, "127.0.0.1:7878")
	d := w.doorsOf("srv_a")
	w.ok("DELETE", "/tunnel/doors/"+d[0].ID, nil, nil)
	w.refused(404, "not_found", "", "DELETE", "/tunnel/doors/"+d[0].ID, nil)
	if got := w.doorsOf("srv_a"); len(got) != 0 {
		t.Errorf("it came back: %+v", got)
	}
	w.ok("PUT", "/tunnel/servers", obj{"on": false}, nil)
	w.ok("PUT", "/tunnel/servers", obj{"on": true}, nil)
	if got := w.doorsOf("srv_a"); len(got) != 0 {
		t.Errorf("it came back with the switch: %+v", got)
	}
	if again, _ := w.make(obj{"serverId": "srv_a", "kind": "ssh"}); again.at() != d[0].at() || again.Name != "SSH" {
		t.Errorf("%+v", again)
	}
}

func TestDoorRights(t *testing.T) {
	// The panel itself answers at this port.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	w := newDoors(t, l.Addr().String())
	port := l.Addr().(*net.TCPAddr).Port
	for _, host := range []string{"127.0.0.1", "localhost"} {
		w.refused(400, "door_to_panel", "target", "POST", "/tunnel/doors", obj{"kind": "port", "host": host, "target": port})
	}
	for _, c := range []struct {
		status      int
		code, field string
		in          obj
	}{
		{400, "bad_target", "target", obj{"kind": "port", "target": 0}},
		{400, "bad_target", "target", obj{"kind": "port", "target": 65536}},
		{400, "bad_host", "host", obj{"kind": "port", "target": 80, "host": "a b"}},
		{400, "bad_host", "host", obj{"kind": "port", "target": 80, "host": "10.0.0.1:80"}},
		{400, "bad_host", "host", obj{"kind": "port", "target": 80, "host": "0.0.0.0"}},
		{400, "bad_kind", "kind", obj{"kind": "udp", "target": 80}},
		{400, "bad_name", "name", obj{"kind": "port", "target": 80, "name": strings.Repeat("ş", 61)}},
		{400, "bad_name", "name", obj{"kind": "port", "target": 80, "name": "a\nb"}},
		{400, "no_server", "serverId", obj{"kind": "port", "target": 80, "serverId": "srv_x"}},
		{404, "not_found", "", obj{"kind": "app", "appId": "app_x"}},
	} {
		w.refused(c.status, c.code, c.field, "POST", "/tunnel/doors", c.in)
	}
	w.refused(404, "not_found", "", "PUT", "/tunnel/servers", obj{"on": true, "devices": []string{"peer_x"}})
	w.refused(404, "not_found", "", "PATCH", "/tunnel/peers/peer_x", obj{"servers": true})

	owner := w.user
	w.user = &core.Principal{UserID: "user_1", Caps: []core.Cap{core.CapNetwork}}
	routes := [][2]string{{"GET", "/tunnel/servers"}, {"PUT", "/tunnel/servers"}, {"POST", "/tunnel/doors"}, {"DELETE", "/tunnel/doors/x"}, {"PATCH", "/tunnel/peers/" + w.phone.ID}}
	for _, r := range routes {
		w.refused(403, "forbidden", "", r[0], r[1], obj{})
	}
	w.refused(403, "forbidden", "", "POST", "/tunnel/peers", obj{"name": "x", "os": "ios", "servers": true})
	w.ok("POST", "/tunnel/peers", obj{"name": "x", "os": "ios"}, nil)

	// A key opens nothing, also one with all rights.
	key := *owner
	key.TokenID, key.Full = "tok_1", true
	w.user = &key
	w.s.o.Person = auth.RequirePerson()
	w.stop()
	w.open(w.s.o)
	for _, r := range routes[1:3] {
		if code, body := w.call(r[0], r[1], obj{"on": true, "kind": "ssh", "serverId": ""}); code != 403 {
			t.Errorf("%v with a key: %d %s", r, code, body)
		}
	}
	if code, _ := w.call("PATCH", "/tunnel/peers/"+w.other.ID, obj{"servers": true}); code != 403 {
		t.Error("a key gave a device the right")
	}
	w.refused(403, "forbidden", "", "POST", "/tunnel/peers", obj{"name": "y", "os": "ios", "servers": true})
}

// Devices from before keep their file, so somebody has to change a line there. The hint ends when it was done.
func TestOldDevice(t *testing.T) {
	w := newDoors(t, "127.0.0.1:7878")
	if _, err := w.s.o.Store.DB.Exec(`UPDATE tunnel_peers SET knows = '' WHERE id = ?`, w.other.ID); err != nil {
		t.Fatal(err)
	}
	var a struct {
		Item  peer
		Steps []Step
	}
	w.ok("PATCH", "/tunnel/peers/"+w.other.ID, obj{"servers": true}, &a)
	if !a.Item.Servers || len(a.Steps) != 1 || !strings.Contains(a.Steps[0].Body.EN, "guest") || !strings.Contains(a.Steps[0].Body.EN, "10.77.5.1/32, 10.77.5.224/27") {
		t.Errorf("%+v", a)
	}
	old := func() (names []string) {
		for _, d := range w.view().Devices {
			if d.Old {
				names = append(names, d.Name)
			}
		}
		return names
	}
	if got := old(); !slices.Equal(got, []string{"guest"}) || !strings.Contains(flat(t, w.view().Steps), "Allowed IPs to: 10.77.5.1/32") {
		t.Errorf("%v", got)
	}
	if says(w.h.knock(w.other.Address, "10.77.5.226:20022")) == "" {
		t.Error("it may, but does not get in")
	}
	if got := old(); len(got) != 0 {
		t.Errorf("still old: %v", got)
	}
}

func TestNoRoomForDoors(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	p.refused(409, "tunnel_not_set_up", "", "PUT", "/tunnel/servers", obj{"on": true})
	var a doorsAnswer
	if p.ok("GET", "/tunnel/servers", nil, &a); a.On || a.Problem.IsZero() {
		t.Errorf("%+v", a)
	}
	p.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8", "network": "10.77.0.0/26"}, nil)
	p.refused(409, "tunnel_too_small", "", "PUT", "/tunnel/servers", obj{"on": true})
	p.refused(409, "tunnel_too_small", "", "POST", "/tunnel/doors", obj{"kind": "port", "target": 80})
	var d peerAnswer
	p.ok("POST", "/tunnel/peers", obj{"name": "phone", "os": "ios"}, &d)
	var c serverView
	p.ok("GET", "/tunnel/server-config", nil, &c)
	if field(t, d.Config, "AllowedIPs") != "10.77.0.1/32" || !strings.Contains(c.Config, "Address = 10.77.0.1/26\n") {
		t.Errorf("%s\n%s", d.Config, c.Config)
	}
}

// A damaged row leaves the doors shut, and the panel goes on.
func TestDamagedDoors(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	p.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8"}, nil)
	p.ok("PUT", "/tunnel/servers", obj{"on": true}, nil)
	if p.s.Doors() == "" {
		t.Fatal("not on")
	}
	if _, err := p.s.o.Store.DB.Exec(`UPDATE settings SET value = '{"on":' WHERE key = ?`, doorsKey); err != nil {
		t.Fatal(err)
	}
	p.open(p.s.o)
	if p.s.Doors() != "" || p.s.doorsOpen() {
		t.Error("doors are open")
	}
}
