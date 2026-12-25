package tunnel

import (
	"net/netip"
	"slices"
	"strings"
)

// Access modes.
const (
	modeLocal  = "local"  // only this machine
	modeTunnel = "tunnel" // this machine, the WireGuard network and the allow list
	modePublic = "public" // everyone; sign-in and 2FA guard the panel
)

// policy is an immutable snapshot of the access rules.
type policy struct {
	mode      string
	allow     []netip.Prefix
	network   netip.Prefix // the WireGuard network, invalid while the tunnel is not set up
	hosts     map[string]bool
	names     []string // the same names in the order they were written, panelHost last
	ownHost   string   // the first name the owner gave the panel for private access, or ""
	panelHost string

	// A saved row that cannot be read. What it said is unknown, so nothing it might have opened is open.
	accessDamaged, tunnelDamaged bool
}

// ownName is the panel's address on its own machine. Apps on 127.0.0.1 do not receive its cookie there.
const ownName = "gocker.localhost"

func newPolicy(a accessSettings, network netip.Prefix) (*policy, error) {
	p := &policy{mode: a.Mode, network: network, panelHost: a.PanelHost, hosts: map[string]bool{}}
	for _, c := range a.Allow {
		pre, err := netip.ParsePrefix(c)
		if err != nil {
			return nil, err
		}
		p.allow = append(p.allow, pre)
	}
	p.names = append(p.names, a.Hosts...)
	if len(a.Hosts) > 0 {
		p.ownHost = a.Hosts[0]
	}
	if a.PanelHost != "" && !slices.Contains(p.names, a.PanelHost) {
		p.names = append(p.names, a.PanelHost)
	}
	for _, h := range p.names {
		p.hosts[h] = true
	}
	return p, nil
}

func (p *policy) allowed(ip netip.Addr) bool {
	return ip.IsValid() && p.mode == modePublic || p.allowedPlain(ip)
}

// allowedPlain is the rule for connections without encryption. The public mode does not widen it: a password
// sent over plain http could be read on its way through the internet.
func (p *policy) allowedPlain(ip netip.Addr) bool {
	ip = ip.Unmap().WithZone("") // a prefix never contains an address with a zone
	return ip.IsLoopback() || p.private() && (p.inTunnel(ip) || p.listed(ip))
}

// private reports whether the owner lets the tunnel and the listed networks in.
func (p *policy) private() bool { return p.mode == modeTunnel || p.mode == modePublic }

func (p *policy) inTunnel(ip netip.Addr) bool { return p.network.IsValid() && p.network.Contains(ip) }

func (p *policy) listed(ip netip.Addr) bool {
	return slices.ContainsFunc(p.allow, func(a netip.Prefix) bool { return a.Contains(ip) })
}

// tunnelOpen reports whether devices in the tunnel may use the panel: it is set up and the owner
// did not limit the panel to this machine.
func (p *policy) tunnelOpen() bool { return p.network.IsValid() && p.private() }

// hostAllowed accepts IP addresses (a rebinding attack needs a name) and the names the owner chose.
// Other names under .localhost are refused on purpose: apps live there. So are the addresses of the doors: a browser
// sends the panel's cookie to every port of an address, and other machines answer there.
func (p *policy) hostAllowed(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
	ip, err := netip.ParseAddr(host)
	if err == nil && inBlocks(p.network, ip.Unmap()) {
		return false
	}
	if host == "localhost" || host == ownName || p.hosts[host] {
		return true
	}
	return err == nil
}

// Allowed implements core.NetPolicy.
func (s *Service) Allowed(ip netip.Addr) bool { return s.isSelf(ip) || s.policy.Load().allowed(ip) }

// AllowedPlain is Allowed for a request that came without TLS.
func (s *Service) AllowedPlain(ip netip.Addr) bool {
	return s.isSelf(ip) || s.policy.Load().allowedPlain(ip)
}

// isSelf recognises this machine when the panel listens on one of its network addresses: a connection to an
// address of one's own also comes from that address.
func (s *Service) isSelf(ip netip.Addr) bool {
	return s.base.IsValid() && !s.base.IsUnspecified() && ip.Unmap() == s.base
}

// HostAllowed implements core.NetPolicy.
func (s *Service) HostAllowed(host string) bool { return s.policy.Load().hostAllowed(host) }

// Mode is "local", "tunnel" or "public".
func (s *Service) Mode() string { return s.policy.Load().mode }

// PanelHost is the panel's own domain name, or "".
func (s *Service) PanelHost() string { return s.policy.Load().panelHost }

// PanelNames lists every name the owner chose for the panel. No app may take one of them.
func (s *Service) PanelNames() []string { return slices.Clone(s.policy.Load().names) }
