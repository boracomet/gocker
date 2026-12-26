// Package tunnel decides who may open the panel and helps to set up private access
// to it: a WireGuard split tunnel, an SSH port forward or Tailscale.
package tunnel

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// Options configures New.
type Options struct {
	Store     *store.Store
	Audit     core.Auditor
	PanelAddr string          // where the panel listens, host:port
	DataDir   string          // not used: everything lives in the database, nothing secret is written to a file
	Confirm   gin.HandlerFunc // the *confirm* rule; without it nothing that needs it can be done
	Person    gin.HandlerFunc // the same without keys, for the doors to other machines

	SecureURL  func(host string) string // the https address of a private name once it works, else ""; may be nil
	StatusHost func() string            // the name of the public status page, "" when there is none; may be nil
}

// Service is the panel's network policy and the private access wizard.
type Service struct {
	o          Options
	base       netip.Addr // where PanelAddr listens; not valid when it is a name we do not know
	listenPort string
	host       string // the system this machine runs, see hostSystem

	policy  atomic.Pointer[policy] // read on every request, replaced after a change
	changed chan struct{}
	mu      sync.Mutex // one change of access or tunnel at a time

	listenMu  sync.Mutex
	listenErr map[string]error // addresses of ExtraListen that could not be opened

	inside    atomic.Pointer[inside] // who may use the doors, replaced together with policy
	doorsWake chan struct{}
	lobby     lobby

	caresMu sync.Mutex
	cares   map[string]*ownCare // by server, for tunnels of their own

	// Machines are the servers of the panel. Where tells at which address of this machine an app answers, "" when it
	// does not, and HereSSH the port of the SSH server of this machine, 0 when there is none. Set them before Run.
	Machines Machines
	Where    func(appID string) string
	Awake    core.Awake // wakes an app that sleeps, for as long as somebody uses it
	HereSSH  func(ctx context.Context) int

	// Tests replace these.
	listen     func(addr string) (net.Listener, error)
	interfaces func() ([]iface, error)
	udpTaken   func(port int) bool
	live       func(ctx context.Context, publicKey string) (handshakes map[string]int64, ok bool)
}

var (
	_ core.NetPolicy = (*Service)(nil)
	_ httpx.Module   = (*Service)(nil)
)

// New loads the saved access rules.
func New(o Options) (*Service, error) {
	host, port, err := net.SplitHostPort(o.PanelAddr)
	if err == nil {
		_, err = strconv.ParseUint(port, 10, 16) // the port becomes part of commands
	}
	if err != nil {
		return nil, fmt.Errorf("panel address %q: %w", o.PanelAddr, err)
	}
	refuse := func(c *gin.Context) { httpx.Fail(c, errConfirmMissing) }
	if o.Confirm == nil {
		o.Confirm = refuse
	}
	if o.Person == nil {
		o.Person = refuse
	}
	s := &Service{
		o: o, base: listenBase(host), listenPort: port, host: hostSystem(), changed: make(chan struct{}, 1), listenErr: map[string]error{}, cares: map[string]*ownCare{},
		doorsWake: make(chan struct{}, 1), listen: func(addr string) (net.Listener, error) { return net.Listen("tcp", addr) },
		interfaces: systemInterfaces, udpTaken: func(port int) bool { return udpTaken(":" + strconv.Itoa(port)) }, live: liveHandshakes,
	}
	err = s.load(context.Background())
	if err == nil {
		err = s.markLast(context.Background())
	}
	if err != nil {
		return nil, fmt.Errorf("private access settings: %w", err)
	}
	return s, nil
}

// listenBase reads the host half of the panel's address.
func listenBase(host string) netip.Addr {
	switch host {
	case "":
		return netip.IPv6Unspecified()
	case "localhost":
		return netip.AddrFrom4([4]byte{127, 0, 0, 1})
	}
	ip, _ := netip.ParseAddr(host)
	return ip.Unmap()
}

// Routes implements httpx.Module.
func (s *Service) Routes(_, api *gin.RouterGroup) {
	g := api.Group("", httpx.Need(core.CapNetwork))
	g.GET("/access", s.getAccess)
	g.PUT("/access", s.o.Confirm, s.putAccess)
	g.GET("/tunnel", s.getTunnel)
	g.POST("/tunnel", s.o.Confirm, s.setupTunnel)
	g.GET("/tunnel/server-config", s.o.Confirm, s.serverConfig)
	g.POST("/tunnel/peers", s.o.Confirm, s.addPeer)
	g.DELETE("/tunnel/peers/:id", s.removePeer)
	g.GET("/tunnel/guide", s.getGuide)

	all := api.Group("", httpx.Need(core.CapAll))
	all.GET("/tunnel/servers", s.getServers)
	all.PUT("/tunnel/servers", s.o.Person, s.putServers)
	all.POST("/tunnel/doors", s.o.Person, s.openDoor)
	all.DELETE("/tunnel/doors/:id", s.closeDoor)
	all.PATCH("/tunnel/peers/:id", s.o.Person, s.changePeer)
	all.POST("/tunnel/peers/:id/renew", s.o.Person, s.renewPeer)
	all.POST("/tunnel/servers/:id/own", s.o.Person, s.startOwn)
	all.DELETE("/tunnel/servers/:id/own", s.o.Person, s.endOwn)
}

// Changed tells the program to look at ExtraListen again.
func (s *Service) Changed() <-chan struct{} { return s.changed }

// load replaces the policy snapshot with what the database holds. A damaged row closes what it was about and
// does not stop the program: the apps go on, and the owner can still repair it on this machine.
func (s *Service) load(ctx context.Context) error {
	a, accessDamage, err := s.access(ctx)
	if err != nil {
		return err
	}
	t, enabled, tunnelDamage, err := s.savedTunnel(ctx)
	if err != nil {
		return err
	}
	in, doorsDamage, err := s.savedDoors(ctx, t, enabled)
	if err != nil {
		return err
	}
	for key, damage := range map[string]error{accessKey: accessDamage, tunnelKey: tunnelDamage, doorsKey: doorsDamage} {
		if damage != nil {
			slog.Error("saved settings are damaged; what they allowed is closed until they are saved again", "key", key, "err", damage)
		}
	}
	var network netip.Prefix
	if enabled {
		if network, err = netip.ParsePrefix(t.Network); err != nil {
			return err
		}
	}
	p, err := newPolicy(a, network)
	if err != nil {
		return err
	}
	p.accessDamaged, p.tunnelDamaged = accessDamage != nil, tunnelDamage != nil
	s.policy.Store(p)
	s.inside.Store(in)
	s.cutStrangers()
	return nil
}

// reload is load after a change: it also wakes whoever waits on Changed, and the doors.
func (s *Service) reload(ctx context.Context) error {
	if err := s.load(ctx); err != nil {
		return err
	}
	for _, wake := range []chan struct{}{s.changed, s.doorsWake} {
		select {
		case wake <- struct{}{}:
		default: // a signal is already waiting
		}
	}
	return nil
}
