package proxy

import (
	"net"
	"net/http"
	"net/netip"
	"sync"

	"github.com/shirou/gopsutil/v4/mem"
)

// crowd counts what visitors hold at the moment, all together and each address by itself. Without a limit
// one visitor could fill the memory of the process that is also the panel and the deploy engine.
type crowd struct {
	all, each int
	mu        sync.Mutex
	n         int
	by        map[netip.Addr]int
}

func newCrowd(all int) *crowd { return &crowd{all: all, each: all / 4, by: map[netip.Addr]int{}} }

// enter reports whether there is room for one more. The zero Addr only counts for the whole.
func (c *crowd) enter(from netip.Addr) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n >= c.all || (from.IsValid() && c.by[from] >= c.each) {
		return false
	}
	c.n++
	if from.IsValid() {
		c.by[from]++
	}
	return true
}

func (c *crowd) leave(from netip.Addr) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n--
	if !from.IsValid() {
		return
	}
	if c.by[from]--; c.by[from] == 0 {
		delete(c.by, from)
	}
}

// home is what counts as one visitor. Everybody with IPv6 has a whole /64 of addresses. Programs on this
// machine and a web server in front speak for many people, so they have no limit of their own.
func (p *Proxy) home(a netip.Addr) netip.Addr {
	if !a.IsValid() || a.IsLoopback() || p.inFront(a) {
		return netip.Addr{}
	}
	if a.Is6() {
		return netip.PrefixFrom(a.WithZone(""), 64).Masked().Addr()
	}
	return a
}

// requestLimit is how many requests may run at once. One that hangs costs about 150 KB and an open
// connection 35 KB; with two connections per request all of them together stay below half of the memory.
var requestLimit = sync.OnceValue(func() int {
	total := uint64(1 << 30)
	if m, err := mem.VirtualMemory(); err == nil && m.Total > 0 {
		total = m.Total
	}
	return int(min(max(total/(512<<10), 256), 16<<10))
})

// connections closes a new connection when there are too many. The server calls it for every change.
type connections struct {
	*crowd
	home func(netip.Addr) netip.Addr
	mu   sync.Mutex
	open map[net.Conn]netip.Addr
}

func (c *connections) changed(conn net.Conn, state http.ConnState) {
	switch state {
	case http.StateNew:
		peer, _ := netip.ParseAddrPort(conn.RemoteAddr().String())
		from := c.home(peer.Addr().Unmap())
		if !c.enter(from) {
			_ = conn.Close()
			return
		}
		c.mu.Lock()
		c.open[conn] = from
		c.mu.Unlock()
	case http.StateClosed, http.StateHijacked: // a WebSocket goes on as a running request
		c.mu.Lock()
		from, counted := c.open[conn]
		delete(c.open, conn)
		c.mu.Unlock()
		if counted {
			c.leave(from)
		}
	}
}
