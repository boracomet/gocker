package proxy

import (
	"cmp"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/listen"
)

// Programs that do not speak HTTP, such as game servers, databases and Git over SSH, are reached through a port of their
// own. A gate opens that port and passes on what arrives, to wherever the app answers at the moment. It looks at nothing
// that goes through, but whoever is shut out or not named in the opening does not get in.

const (
	quietTalk = 2 * time.Minute // UDP has no goodbye: after this long without a word it is over
	lookAgain = time.Minute     // so often those who are in are asked about, while somebody is
	largest   = 16 << 10        // bytes of one UDP message; what is longer gets lost, as it may on any way
)

type gates struct {
	mu     sync.Mutex
	open   map[string]*gate // by ID of the opening
	guests *crowd           // made for the first gate
	closed bool
}

type gate struct {
	p      *Proxy
	guests *crowd

	mu       sync.Mutex
	o        core.Opening
	tcp      net.Listener
	udp      *net.UDPConn
	trouble  core.Text
	retry    *time.Timer
	again    *time.Timer // nil while nobody is in
	shut     bool
	visitors map[net.Conn]netip.Addr
	talks    map[netip.AddrPort]*talk
}

// talk is what one visitor and an app say to each other over UDP.
type talk struct {
	app    *net.UDPConn
	target string
	last   atomic.Int64 // unix nanoseconds
}

// Open implements core.Gates.
func (p *Proxy) Open(all []core.Opening) {
	g := &p.gates
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return
	}
	for id, old := range g.open {
		if !slices.ContainsFunc(all, func(o core.Opening) bool { return o.ID == id && o.Port == old.o.Port && o.Proto == old.o.Proto }) {
			old.close()
			delete(g.open, id)
		}
	}
	for _, o := range all {
		if have := g.open[o.ID]; have != nil {
			have.change(o)
			continue
		}
		if g.open == nil {
			g.open, g.guests = map[string]*gate{}, newCrowd(requestLimit())
		}
		one := &gate{p: p, guests: g.guests, o: o, visitors: map[net.Conn]netip.Addr{}, talks: map[netip.AddrPort]*talk{}}
		g.open[o.ID] = one
		one.start()
	}
}

// Trouble implements core.Gates.
func (p *Proxy) Trouble(id string) core.Text {
	p.gates.mu.Lock()
	g := p.gates.open[id]
	p.gates.mu.Unlock()
	if g == nil {
		return core.Text{}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.trouble
}

func (g *gates) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
	for _, one := range g.open {
		one.close()
	}
}

// start opens the port. When that does not work it is tried again later.
func (g *gate) start() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.shut {
		return
	}
	addr := ":" + strconv.Itoa(g.o.Port)
	var err error
	if g.o.Proto == core.UDP {
		var c net.PacketConn
		if c, err = net.ListenPacket("udp", addr); err == nil {
			g.udp = c.(*net.UDPConn)
			go g.hear(g.udp)
		}
	} else if g.tcp, err = listen.TCP(addr); err == nil {
		go g.accept(g.tcp)
	}
	if err == nil {
		g.trouble = core.Text{}
		slog.Info("a port is open for an app", "port", g.o.Port, "proto", g.o.Proto, "app", g.o.AppName)
		return
	}
	if g.trouble.IsZero() { // once, not at every try
		slog.Warn("a port for an app cannot be opened", "port", g.o.Port, "proto", g.o.Proto, "err", err)
	}
	g.trouble = whyShut(err, g.o.Port)
	g.retry = time.AfterFunc(g.p.retry, g.start)
}

func whyShut(err error, port int) core.Text {
	switch problemOf(err) {
	case portBusy:
		return core.Tf("Port %d is already used by another program on this machine. Stop that program, or choose another port.",
			"%d numaralı port bu makinede başka bir program tarafından kullanılıyor. O programı durdurun ya da başka bir port seçin.", port)
	case portNeedsRights:
		return core.Tf("Port %d may only be opened with administrator rights. Choose one above 1023, or run Gocker as a system service.",
			"%d numaralı port yalnızca yönetici haklarıyla açılabilir. 1023'ten büyük bir port seçin ya da Gocker'ı sistem hizmeti olarak çalıştırın.", port)
	case portReserved:
		return core.Tf("Windows does not let us use port %d: it is reserved, or another program holds it. Choose another one.",
			"Windows %d numaralı portu kullanmamıza izin vermiyor: port ayrılmış ya da başka bir program tarafından tutuluyor. Başka bir port seçin.", port)
	}
	return core.Tf("Port %d could not be opened. The details are in Gocker's log. We try again every 30 seconds.",
		"%d numaralı port açılamadı. Ayrıntılar Gocker günlüğünde. 30 saniyede bir yeniden denenir.", port)
}

// CanOpen tells whether a port is free right now, and if not, why.
func (p *Proxy) CanOpen(port int, proto string) core.Text {
	addr := ":" + strconv.Itoa(port)
	var c io.Closer
	var err error
	if proto == core.UDP {
		c, err = net.ListenPacket("udp", addr)
	} else {
		c, err = net.Listen("tcp", addr)
	}
	if err != nil {
		return whyShut(err, port)
	}
	_ = c.Close()
	return core.Text{}
}

func (g *gate) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.shut = true
	if g.retry != nil {
		g.retry.Stop()
	}
	if g.again != nil {
		g.again.Stop()
	}
	if g.tcp != nil {
		_ = g.tcp.Close()
	}
	if g.udp != nil {
		_ = g.udp.Close()
	}
	for c := range g.visitors {
		_ = c.Close()
	}
	for _, t := range g.talks {
		_ = t.app.Close()
	}
}

// change takes over new addresses of the app, and ends what may not go on.
func (g *gate) change(o core.Opening) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.o = o
	for c, from := range g.visitors {
		if !g.named(from) {
			_ = c.Close()
		}
	}
	for from, t := range g.talks {
		if !g.named(from.Addr()) || !slices.Contains(o.Targets, t.target) {
			_ = t.app.Close()
		}
	}
}

// named tells whether the opening is for this address. The lock is held.
func (g *gate) named(a netip.Addr) bool {
	return !core.Within(g.o.Blocked, a) && (len(g.o.From) == 0 || core.Within(g.o.From, a))
}

// welcome asks the firewall about somebody.
func (g *gate) welcome(a netip.Addr, appID string) bool {
	s := g.p.o.Shield
	return s == nil || s.Knock(Caller{Addr: a.WithZone(""), Home: g.p.home(a), AppID: appID})
}

// watch asks about everybody who is in from time to time: a connection may last for days, and somebody shut out
// meanwhile has to go. The lock is held.
func (g *gate) watch() {
	if g.again == nil && !g.shut && g.p.o.Shield != nil {
		g.again = time.AfterFunc(lookAgain, g.lookAround)
	}
}

func (g *gate) lookAround() {
	g.mu.Lock()
	appID, in := g.o.AppID, make(map[net.Conn]netip.Addr, len(g.visitors)+len(g.talks))
	maps.Copy(in, g.visitors)
	for from, t := range g.talks {
		in[t.app] = from.Addr()
	}
	g.mu.Unlock()
	for c, from := range in {
		if !g.welcome(from, appID) {
			_ = c.Close()
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.again = nil; len(in) > 0 {
		g.watch()
	}
}

// admits looks at somebody who arrives. The places where the app answers are none when he does not get in, else
// g.guests.leave has to be called when he is gone.
func (g *gate) admits(a netip.Addr) (home netip.Addr, targets []string) {
	g.mu.Lock()
	o, ok := g.o, g.named(a) && !g.shut
	g.mu.Unlock()
	if !ok || len(o.Targets) == 0 {
		return home, nil
	}
	home = g.p.home(a)
	if !g.welcome(a, o.AppID) || !g.guests.enter(home) {
		return home, nil
	}
	return home, order(o.Targets, home.String())
}

func (g *gate) isShut() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.shut
}

func (g *gate) accept(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			if g.isShut() || errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(100 * time.Millisecond) // too many open files, for example
			continue
		}
		go g.lead(c.(*net.TCPConn))
	}
}

// lead joins a visitor with the app.
func (g *gate) lead(c *net.TCPConn) {
	defer c.Close()
	from := c.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap()
	home, targets := g.admits(from)
	if targets == nil {
		return
	}
	defer g.guests.leave(home)
	g.mu.Lock()
	if g.shut || !g.named(from) {
		g.mu.Unlock()
		return
	}
	g.visitors[c] = from
	g.watch()
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.visitors, c)
		g.mu.Unlock()
	}()
	for _, target := range targets {
		app, err := net.DialTimeout("tcp", target, 5*time.Second)
		if err != nil {
			slog.Debug("app did not answer at its port", "target", target, "err", err)
			continue
		}
		join(c, app.(*net.TCPConn))
		return
	}
}

// join passes on what each side says until both have finished. One may be done long before the other.
func join(a, b *net.TCPConn) {
	defer b.Close()
	pass := func(to, from *net.TCPConn) {
		_, err := io.Copy(to, from)
		if err != nil { // one of them is gone, not only finished
			_, _ = a.Close(), b.Close()
			return
		}
		_ = to.CloseWrite()
	}
	done := make(chan struct{})
	go func() {
		pass(a, b)
		close(done)
	}()
	pass(b, a)
	<-done
}

// hear receives everything that arrives over UDP.
func (g *gate) hear(c *net.UDPConn) {
	b := make([]byte, 64<<10)
	for {
		n, from, err := c.ReadFromUDPAddrPort(b)
		if err != nil {
			if g.isShut() || errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(10 * time.Millisecond) // Windows also tells here that somebody is gone
			continue
		}
		from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
		if t := g.talk(c, from); t != nil {
			t.last.Store(time.Now().UnixNano())
			_, _ = t.app.Write(b[:n])
		}
	}
}

// talk finds what a visitor has begun, or begins it. Only hear calls it.
func (g *gate) talk(c *net.UDPConn, from netip.AddrPort) *talk {
	g.mu.Lock()
	t := g.talks[from]
	g.mu.Unlock()
	if t != nil {
		return t
	}
	home, targets := g.admits(from.Addr())
	if targets == nil {
		return nil
	}
	addr, err := net.ResolveUDPAddr("udp", targets[0])
	if err == nil {
		t = &talk{target: targets[0]}
		t.app, err = net.DialUDP("udp", nil, addr)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err != nil || g.shut {
		if err == nil {
			_ = t.app.Close()
		}
		g.guests.leave(home)
		return nil
	}
	t.last.Store(time.Now().UnixNano())
	g.talks[from] = t
	g.watch()
	go func() {
		g.answers(c, from, t)
		_ = t.app.Close()
		g.mu.Lock()
		delete(g.talks, from)
		g.mu.Unlock()
		g.guests.leave(home)
	}()
	return t
}

// answers brings a visitor what the app says, until both have been quiet for long.
func (g *gate) answers(c *net.UDPConn, to netip.AddrPort, t *talk) {
	b := make([]byte, largest+1)
	quiet := cmp.Or(g.p.quiet, quietTalk)
	for {
		_ = t.app.SetReadDeadline(time.Unix(0, t.last.Load()).Add(quiet))
		n, err := t.app.Read(b)
		var slow net.Error
		if errors.As(err, &slow) && slow.Timeout() {
			if time.Since(time.Unix(0, t.last.Load())) >= quiet {
				return
			}
			continue
		}
		if err != nil {
			return
		}
		t.last.Store(time.Now().UnixNano())
		if n <= largest {
			_, _ = c.WriteToUDPAddrPort(b[:n], to)
		}
	}
}

var _ core.Gates = (*Proxy)(nil)
