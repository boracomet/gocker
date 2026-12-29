package tunnel

import (
	"cmp"
	"context"
	"net"
	"net/netip"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

var (
	cgnat = netip.MustParsePrefix("100.64.0.0/10") // used by Tailscale and by providers, never public

	// Ranges that look global to net/netip but do not lead to this machine from the internet.
	notPublic = []netip.Prefix{
		cgnat,
		netip.MustParsePrefix("192.0.0.0/24"),  // IPv4 over IPv6-only networks
		netip.MustParsePrefix("198.18.0.0/15"), // benchmarks, also used by VPN apps
		netip.MustParsePrefix("240.0.0.0/4"),   // reserved
	}
)

// PanelURL is the address people should open. Links in mails start with it.
func (s *Service) PanelURL() string {
	p := s.policy.Load()
	if name, _ := s.PrivateName(); name != "" && s.o.SecureURL != nil {
		if u := s.o.SecureURL(name); u != "" {
			return u
		}
	}
	switch {
	case p.mode == modePublic && p.panelHost != "":
		return "https://" + p.panelHost
	case p.tunnelOpen():
		return s.urlAt(serverAddr(p.network).String())
	case !p.private():
		return s.localURL()
	case p.ownHost != "":
		return s.urlAt(p.ownHost)
	}
	// Tailscale or a home network without a name of its own.
	if own := s.ownListed(p); len(own) > 0 {
		return s.urlAt(own[0].String())
	}
	if p.panelHost != "" {
		return s.urlAt(p.panelHost)
	}
	return s.localURL()
}

// PasskeyOrigins are the browser addresses the owner configured for the panel.
// A proxy that terminates HTTPS uses the configured external port; Cloudflare uses the standard one.
func (s *Service) PasskeyOrigins(httpsPort string) []string {
	p := s.policy.Load()
	httpPort := ""
	if s.listenPort != "80" {
		httpPort = ":" + s.listenPort
	}
	origins := []string{"http://localhost" + httpPort, "http://" + ownName + httpPort}
	port := ""
	if httpsPort != "" && httpsPort != "443" {
		port = ":" + httpsPort
	}
	for _, name := range p.names {
		if p.mode == modePublic && p.via == core.ViaTunnel && name == p.panelHost {
			origins = append(origins, "https://"+name)
		} else if _, err := netip.ParseAddr(name); err != nil {
			origins = append(origins, "https://"+name+port)
		}
	}
	return origins
}

// PrivateName is the name the owner gave the panel for private access, and the private address it should lead to.
// Both are "" when the panel has none, or when it is open to the internet.
func (s *Service) PrivateName() (name, address string) {
	p := s.policy.Load()
	if p.mode != modeTunnel {
		return "", ""
	}
	if name = cmp.Or(p.ownHost, p.panelHost); !strings.Contains(name, ".") {
		return "", ""
	}
	if p.tunnelOpen() {
		return name, serverAddr(p.network).String()
	}
	if own := s.ownListed(p); len(own) > 0 {
		return name, own[0].String()
	}
	return name, ""
}

// RecordIPs lists the addresses a DNS record may name: one of each kind, and only when they last. A machine at home
// often has a public IPv6 address, but that one changes every few days and the router blocks it.
func (s *Service) RecordIPs(ctx context.Context) (out []string) {
	ips := s.PublicIPs(ctx) // IPv4 first
	// A private address alone says nothing: Docker gives every server one.
	if len(ips) > 0 && strings.Contains(ips[0], ":") && s.behindRouter() {
		return nil
	}
	var four, six bool
	for _, ip := range ips {
		seen := &four
		if strings.Contains(ip, ":") {
			seen = &six
		}
		if !*seen {
			*seen, out = true, append(out, ip)
		}
	}
	return out
}

func (s *Service) urlAt(host string) string { return "http://" + net.JoinHostPort(host, s.listenPort) }

// localAddr is where the panel answers on this machine itself.
func (s *Service) localAddr() string {
	if s.base.IsLoopback() {
		return net.JoinHostPort(s.base.String(), s.listenPort)
	}
	return net.JoinHostPort("127.0.0.1", s.listenPort)
}

func (s *Service) localURL() string { return s.urlAt(ownName) }

// ExtraListen lists the private addresses the panel should answer on besides its own: the tunnel's and those
// of this machine in the networks of the allow list (Tailscale, a home network). Without the second kind an
// allowed network could never reach a panel that listens on 127.0.0.1.
func (s *Service) ExtraListen() []string {
	if s.base.IsUnspecified() {
		return nil // it already listens everywhere
	}
	p := s.policy.Load()
	addrs := s.ownListed(p)
	if p.tunnelOpen() {
		addrs = append(addrs, serverAddr(p.network))
	}
	if s.base.IsValid() && !s.base.IsLoopback() {
		addrs = append(addrs, netip.AddrFrom4([4]byte{127, 0, 0, 1})) // for this machine itself and for SSH
	}
	var out []string
	for _, a := range addrs {
		if at := net.JoinHostPort(a.String(), s.listenPort); a != s.base && !slices.Contains(out, at) {
			out = append(out, at)
		}
	}
	return out
}

// ownListed returns this machine's private addresses in a network that has somebody from the allow list in it.
// The list may name a single device; the panel must then still answer in the network of that device. The addresses of
// the doors are not the panel's, however wide the list is.
func (s *Service) ownListed(p *policy) []netip.Addr {
	if !p.private() || len(p.allow) == 0 {
		return nil
	}
	return s.ownAddrs(func(a netip.Prefix) bool {
		return isPrivate(a.Addr()) && !inBlocks(p.network, a.Addr()) && slices.ContainsFunc(p.allow, networkOf(a).Overlaps)
	})
}

func isPrivate(ip netip.Addr) bool { return ip.IsPrivate() || cgnat.Contains(ip) }

// networkOf is the network an address of an interface is in. Tailscale gives every device a network of one
// address, although all of them reach each other.
func networkOf(a netip.Prefix) netip.Prefix {
	if cgnat.Contains(a.Addr()) {
		return cgnat
	}
	return a.Masked()
}

// reaches reports whether somebody at ip, whose connection came in on this machine's address at, can still
// open the panel under next. Being allowed is not enough: the panel must also listen where they can get to.
func (s *Service) reaches(next *policy, ip, at netip.Addr) bool {
	now := s.policy.Load()
	switch {
	case ip.IsLoopback() || s.isSelf(ip):
		return true
	case next.mode == modePublic && now.mode == modePublic && next.panelHost == now.panelHost && next.via == now.via:
		return true // the public address stays as it is
	case !next.allowedPlain(ip):
		// Under a new public name nobody can tell yet whether it leads here and gets a certificate.
		return false
	case !s.base.IsValid() || s.base.IsUnspecified() || next.tunnelOpen() && next.inTunnel(ip):
		return true
	}
	return slices.ContainsFunc(append(s.ownListed(next), s.base), func(a netip.Addr) bool { return a == at || s.neighbours(a, ip) })
}

// neighbours reports whether ip is in the network in which this machine has the address own.
func (s *Service) neighbours(own, ip netip.Addr) bool {
	return len(s.ownAddrs(func(a netip.Prefix) bool { return a.Addr() == own && networkOf(a).Contains(ip) })) > 0
}

// PublicIPs lists the addresses of this machine's interfaces that the internet can reach.
// It asks no outside service, so a machine behind a router has none.
func (s *Service) PublicIPs(context.Context) []string {
	out := []string{}
	for _, ip := range s.ownAddrs(func(a netip.Prefix) bool { return isPublic(a.Addr()) }) {
		out = append(out, ip.String())
	}
	return out
}

func isPublic(ip netip.Addr) bool {
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !slices.ContainsFunc(notPublic, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// suggestEndpoint is the address devices can probably reach this machine at, or "". A machine behind a home
// router often has a public IPv6 address too, but that one changes after a day or two and the router blocks it.
func (s *Service) suggestEndpoint(ctx context.Context) string {
	ips := s.PublicIPs(ctx) // IPv4 first
	if len(ips) == 0 {
		return ""
	}
	if ip, err := netip.ParseAddr(ips[0]); err != nil || ip.Is6() && s.behindRouter() {
		return ""
	}
	return ips[0]
}

func (s *Service) behindRouter() bool {
	return len(s.ownAddrs(func(a netip.Prefix) bool { return a.Addr().Is4() && isPrivate(a.Addr()) })) > 0
}

// ownAddrs returns the addresses of active interfaces that keep accepts, IPv4 first. When the system
// does not tell, there are none; callers ask again later.
func (s *Service) ownAddrs(keep func(netip.Prefix) bool) []netip.Addr {
	ifs, err := s.interfaces()
	if err != nil {
		return nil
	}
	var out []netip.Addr
	for _, i := range ifs {
		for _, a := range i.addrs {
			if i.up && keep(a) {
				out = append(out, a.Addr())
			}
		}
	}
	slices.SortFunc(out, netip.Addr.Compare)
	return slices.Compact(out)
}

// iface is the part of a network interface Gocker looks at.
type iface struct {
	up    bool
	addrs []netip.Prefix // address and size of its network
}

func systemInterfaces() ([]iface, error) {
	all, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]iface, 0, len(all))
	for _, i := range all {
		addrs, err := i.Addrs()
		if err != nil {
			continue // it disappeared while we looked
		}
		f := iface{up: i.Flags&net.FlagUp != 0}
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if ip, ok := netip.AddrFromSlice(n.IP); ok {
				ones, _ := n.Mask.Size()
				f.addrs = append(f.addrs, netip.PrefixFrom(ip.Unmap(), ones))
			}
		}
		out = append(out, f)
	}
	return out, nil
}
