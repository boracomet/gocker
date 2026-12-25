package tunnel

import (
	"context"
	"crypto/rand"
	"errors"
	"net/netip"
	"slices"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

const (
	tunnelKey     = "tunnel"
	privateKeyKey = "tunnel.private_key" // sealed; the server's own key
)

type tunnelSettings struct {
	Endpoint  string `json:"endpoint"`
	Port      int    `json:"port"`
	Network   string `json:"network"`
	PublicKey string `json:"publicKey"`
}

// server is the machine's own address in the tunnel; not valid while the tunnel is not set up.
func (t tunnelSettings) server() netip.Addr {
	p, err := netip.ParsePrefix(t.Network)
	if err != nil {
		return netip.Addr{}
	}
	return serverAddr(p)
}

// savedTunnel returns the saved tunnel, or the defaults and false while it is not set up. A damaged row counts
// as not set up; the devices and the server's key are stored elsewhere and stay.
func (s *Service) savedTunnel(ctx context.Context) (t tunnelSettings, enabled bool, damage, err error) {
	empty := tunnelSettings{Port: defaultPort}
	found, err := s.o.Store.Setting(ctx, tunnelKey, &t)
	if !found {
		return empty, false, nil, err
	}
	if damage = err; damage == nil {
		t, damage = t.clean()
	}
	if damage != nil {
		return empty, false, damage, nil
	}
	return t, true, nil, nil
}

func (s *Service) tunnelConfig(ctx context.Context) (tunnelSettings, bool, error) {
	t, enabled, _, err := s.savedTunnel(ctx)
	return t, enabled, err
}

// clean checks a saved tunnel again: a restored or edited database must not add lines to a config or a command.
func (t tunnelSettings) clean() (tunnelSettings, error) {
	endpoint, ok := parseEndpoint(t.Endpoint)
	if !ok {
		return t, errEndpoint
	}
	if t.Port < 1 || t.Port > 65535 {
		return t, errPort
	}
	network, ok := parseNetwork(t.Network)
	if !ok {
		return t, errNetwork
	}
	if !validKey(t.PublicKey) {
		return t, errors.New("the public key is not a key")
	}
	t.Endpoint, t.Network = endpoint, network.String()
	return t, nil
}

type tunnelAnswer struct {
	Enabled       bool   `json:"enabled"`
	ServerAddress string `json:"serverAddress"`
	tunnelSettings
	Status tunnelStatus `json:"status"`
	Peers  []peer       `json:"peers"`
	Steps  []Step       `json:"steps"`
	Doors  bool         `json:"servers"` // devices may reach the servers, too
}

func (s *Service) getTunnel(c *gin.Context) { s.answerTunnel(c) }

// answerTunnel shows the tunnel; first are steps that come before those that are still missing.
func (s *Service) answerTunnel(c *gin.Context, first ...Step) {
	ctx := c.Request.Context()
	t, enabled, err := s.tunnelConfig(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	peers, err := s.peers(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	a := tunnelAnswer{Enabled: enabled, tunnelSettings: t, Peers: peers, Doors: s.inside.Load().On || s.hasOwn(ctx)}
	if !enabled {
		a.Endpoint, a.Port, a.Network = s.suggestEndpoint(ctx), s.freePort(), s.suggestNetwork(peers) // for the form
		a.Status = s.status(tunnelSettings{}, false)
		a.Steps = append(first, prepareStep)
		httpx.OK(c, a)
		return
	}
	a.ServerAddress = t.server().String()
	outdated := s.compare(ctx, t, peers)
	a.Status = s.status(t, outdated)
	a.Steps = append(first, s.nextSteps(t, a.Status.Running, outdated, len(peers), pageLink(c, devicesPage))...)
	httpx.OK(c, a)
}

// compare fills in when each device was last connected and reports whether the running tunnel has other
// devices or another port than the panel. Without the right to ask the tunnel, only the port can be told.
func (s *Service) compare(ctx context.Context, t tunnelSettings, peers []peer) (outdated bool) {
	if !s.up(t.server()) {
		return false
	}
	outdated = s.oldPort(t) || s.lacksDoors()
	seen, ok := s.live(ctx, t.PublicKey)
	if !ok {
		return outdated
	}
	for i := range peers {
		at, known := seen[peers[i].publicKey]
		peers[i].LastHandshake = at
		outdated = outdated || !known
	}
	return outdated || len(seen) != len(peers)
}

// Port is the UDP port of the private network, 0 while there is none.
func (s *Service) Port() int {
	t, enabled, damage, err := s.savedTunnel(context.Background())
	if err != nil || damage != nil || !enabled {
		return 0
	}
	return t.Port
}

// oldPort reports whether a running tunnel still listens on another port than the saved one: then nobody has
// the saved one. For the low ports the answer is not known, because trying them can fail for lack of rights.
func (s *Service) oldPort(t tunnelSettings) bool { return t.Port >= 1024 && !s.udpTaken(t.Port) }

type setupRequest struct {
	Endpoint string `json:"endpoint"`
	Port     int    `json:"port"`
	Network  string `json:"network"`
}

func (s *Service) setupTunnel(c *gin.Context) {
	var in setupRequest
	if !httpx.Bind(c, &in) {
		return
	}
	devices, err := s.setup(c, in)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.answerTunnel(c, devices...)
}

// setup saves the server side. It returns what is to be done on devices that still have the old address.
func (s *Service) setup(c *gin.Context, in setupRequest) (devices []Step, err error) {
	ctx, user := c.Request.Context(), httpx.User(c)
	endpoint, ok := parseEndpoint(in.Endpoint)
	if !ok {
		return nil, orSpelling(in.Endpoint, errEndpoint)
	}
	if in.Port < 0 || in.Port > 65535 {
		return nil, errPort
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	old, enabled, err := s.tunnelConfig(ctx)
	if err != nil {
		return nil, err
	}
	peers, err := s.peers(ctx)
	if err != nil {
		return nil, err
	}
	network, err := s.chooseNetwork(in.Network, old, enabled, peers)
	if err != nil {
		return nil, err
	}
	if _, ok := ownBlock(network); !ok && s.hasOwn(ctx) {
		return nil, errTooSmall // nobody could end those tunnels any more
	}
	if ip, err := netip.ParseAddr(endpoint); err == nil && network.Contains(ip) {
		return nil, errEndpoint // devices would look for the entrance of the tunnel inside it
	}
	next := tunnelSettings{Endpoint: endpoint, Port: in.Port, Network: network.String()}
	// Links in mails point into the network, and devices trust whatever answers at the endpoint.
	if (!enabled || next.Endpoint != old.Endpoint || next.Network != old.Network) && !user.Can(core.CapAll) {
		return nil, errOwnersTunnel
	}
	switch {
	case next.Port == 0 && enabled:
		next.Port = old.Port
	case next.Port == 0:
		next.Port = s.freePort()
	case (enabled && next.Port != old.Port || !enabled && !s.up(next.server())) && s.udpTaken(next.Port):
		return nil, errPortUsed
	}

	// The key stays for as long as there is one, so devices keep working.
	private, err := s.o.Store.SecretSetting(ctx, privateKeyKey)
	if err != nil {
		return nil, err
	}
	if private == "" {
		if private, _, err = newKey(); err != nil {
			return nil, err
		}
		if err := s.o.Store.SetSecretSetting(ctx, privateKeyKey, private); err != nil {
			return nil, err
		}
	}
	if next.PublicKey, err = publicKey(private); err != nil {
		return nil, err
	}
	if err := s.o.Store.SetSetting(ctx, tunnelKey, next); err != nil {
		return nil, err
	}
	ctx = context.WithoutCancel(ctx) // saved: the running policy must follow
	s.o.Audit.Record(ctx, user, "tunnel.setup", "settings", tunnelKey, map[string]any{"endpoint": next.Endpoint, "port": next.Port, "network": next.Network})
	if len(peers) > 0 && (next.Endpoint != old.Endpoint || next.Port != old.Port) {
		devices = append(devices, newEndpointStep(next))
	}
	return devices, s.reload(ctx)
}

// chooseNetwork checks the range a person asked for. Without one the present range stays, and a new
// tunnel takes the first default this machine does not use yet: beginners should not have to choose.
func (s *Service) chooseNetwork(want string, old tunnelSettings, enabled bool, peers []peer) (netip.Prefix, error) {
	if want == "" && enabled {
		want = old.Network
	}
	ifs, err := s.interfaces()
	if err != nil {
		return netip.Prefix{}, err
	}
	kept, keep := networkOfPeers(peers)
	if want == "" && keep {
		return kept, nil // the settings were damaged; the devices still have their addresses
	}
	if want == "" {
		for second := 77; second < 100; second++ {
			if p := netip.PrefixFrom(netip.AddrFrom4([4]byte{10, byte(second), 0, 0}), 24); !overlaps(ifs, p, netip.Addr{}) {
				return p, nil
			}
		}
		return netip.Prefix{}, errNetworkOverlap
	}
	network, ok := parseNetwork(want)
	switch {
	case !ok:
		return network, errNetwork
	case enabled && network.String() == old.Network, !enabled && keep && network == kept:
		return network, nil
	case len(peers) > 0:
		return network, errNetworkPeers
	case overlaps(ifs, network, old.server()):
		return network, errNetworkOverlap
	}
	return network, nil
}

// networkOfPeers is the range the devices were given their addresses from, as far as it can be told.
func networkOfPeers(peers []peer) (netip.Prefix, bool) {
	for _, bits := range []int{24, 16} {
		var network netip.Prefix
		same := !slices.ContainsFunc(peers, func(p peer) bool {
			ip, err := netip.ParseAddr(p.Address)
			if err == nil && !network.IsValid() {
				network = netip.PrefixFrom(ip, bits).Masked()
			}
			return err != nil || !network.Contains(ip)
		})
		if same && network.IsValid() {
			return network, true
		}
	}
	return netip.Prefix{}, false
}

// suggestNetwork is a range for the form. It differs from server to server: somebody with two of them needs
// two addresses, or one browser would mix up the two panels and one device could not use both tunnels.
func (s *Service) suggestNetwork(peers []peer) string {
	if kept, ok := networkOfPeers(peers); ok {
		return kept.String()
	}
	ifs, _ := s.interfaces()
	for range 20 {
		b := make([]byte, 2)
		_, _ = rand.Read(b)
		// 10.64 to 10.87: Podman takes its networks from 10.88 on, Kubernetes from 10.96 on.
		if p := netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 64 + b[0]%24, b[1], 0}), 24); !overlaps(ifs, p, netip.Addr{}) {
			return p.String()
		}
	}
	return defaultNetwork
}

// overlaps reports whether an interface already uses part of the network. The one with the address own
// is the tunnel itself and does not count.
func overlaps(ifs []iface, network netip.Prefix, own netip.Addr) bool {
	return slices.ContainsFunc(ifs, func(i iface) bool {
		return !i.has(own) && slices.ContainsFunc(i.addrs, func(a netip.Prefix) bool { return a.Masked().Overlaps(network) })
	})
}

func (s *Service) serverConfig(c *gin.Context) {
	ctx := c.Request.Context()
	target, ok := s.serverOS(c.Query("os"))
	if !ok {
		httpx.Fail(c, errOS)
		return
	}
	t, enabled, err := s.tunnelConfig(ctx)
	if err == nil && !enabled {
		err = errNotSetUp
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	config, err := s.renderServer(ctx, t)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "tunnel.server_config", "settings", tunnelKey, map[string]any{"os": target}) // it shows a private key
	var steps []Step
	if target == s.host && s.up(t.server()) {
		steps = s.endOwnHere(target)
		// It runs already: installing and starting it again would leave the old devices in it.
		if s.oldPort(t) {
			steps = append(steps, s.firewallStep(target, t))
		}
		steps = append(steps, s.refreshSteps(target, t)...)
	} else {
		steps = s.serverSteps(target, t, settingsHere(target))
	}
	if s.Mode() == modeLocal {
		steps = append(steps, openPanelStep)
	}
	httpx.OK(c, gin.H{"config": config, "path": configPath(target), "steps": append(steps, s.undoServerStep(target, t))})
}
