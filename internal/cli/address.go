package cli

import (
	"context"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

const panelPort = "7878"

// tunnelNet is the range private networks such as Tailscale and Gocker's own tunnel use (RFC 6598).
var tunnelNet = netip.MustParsePrefix("100.64.0.0/10")

var errAddress = problem("bad_address",
	"This is not a panel address we can use. It looks like https://panel.example.com or http://127.0.0.1:7878.",
	"Bu, kullanabileceğimiz bir panel adresi değil. Adres şuna benzer: https://panel.example.com ya da http://127.0.0.1:7878.")

// parseAddress turns what somebody typed, or copied from the browser, into scheme://host[:port].
func parseAddress(s string) (string, error) {
	s = strings.TrimSpace(s)
	guessed := !strings.Contains(s, "://")
	if guessed {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", errAddress // the cause would repeat what was typed
	}
	if u.Scheme != "https" && u.Scheme != "http" || u.Hostname() == "" || u.User != nil || strings.ContainsFunc(u.Host, unsafeRune) {
		return "", errAddress
	}
	host := strings.ToLower(u.Host)
	if ip, err := netip.ParseAddr(u.Hostname()); guessed && (err == nil && isPrivate(ip) || isLocalName(u.Hostname())) {
		u.Scheme = "http" // certificates are for public names
		if u.Port() == "" {
			host = net.JoinHostPort(strings.ToLower(u.Hostname()), panelPort)
		}
	}
	return u.Scheme + "://" + host, nil
}

func isLocalName(host string) bool {
	host = strings.ToLower(host)
	return host == "localhost" || strings.HasSuffix(host, ".localhost")
}

// isPrivate reports addresses whose traffic can stay on this machine, in the own network or inside a tunnel.
// Whether it does shows only once we are connected: see staysPrivate.
func isPrivate(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate() || tunnelNet.Contains(ip)
}

func errOpenRoad(host string) *core.Error {
	return problem("plain_http",
		"We did not connect to %s: over http:// anybody on the way could read your key. Use its https:// address. If it has none, open a tunnel in another window and keep it open:\n\n  ssh -o ExitOnForwardFailure=yes -L 7878:127.0.0.1:7878 YOUR-USER@YOUR-SERVER\n\nThen: gocker login http://127.0.0.1:7878",
		"%s adresine bağlanmadık: http:// ile yoldaki herkes anahtarınızı okuyabilir. https:// adresini kullanın. Yoksa başka bir pencerede bir tünel açıp açık bırakın:\n\n  ssh -o ExitOnForwardFailure=yes -L 7878:127.0.0.1:7878 KULLANICINIZ@SUNUCUNUZ\n\nSonra: gocker login http://127.0.0.1:7878",
		word(host))
}

// privateAddrs looks a name up and refuses it unless every address is private.
func (s *session) privateAddrs(ctx context.Context, host string) ([]netip.Addr, error) {
	if isLocalName(host) {
		// Never asked for in a network, where anybody could answer (RFC 6761, section 6.3). And only the address the
		// panel listens on: somebody else on this machine could sit on ::1.
		return []netip.Addr{netip.AddrFrom4([4]byte{127, 0, 0, 1})}, nil
	}
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip}
	} else if ips, err = s.lookup(ctx, host); err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, &net.DNSError{Err: "no addresses", Name: host, IsNotFound: true}
	}
	for i, ip := range ips {
		if ips[i] = ip.Unmap(); !isPrivate(ip) {
			return nil, errOpenRoad(host)
		}
	}
	return ips, nil
}

// dialPrivate connects for http://. It checks the very addresses it connects to, so a name that changes
// between a check and a request cannot send the key elsewhere.
func (s *session) dialPrivate(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := s.privateAddrs(ctx, host)
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		var conn net.Conn
		if conn, err = s.dial(ctx, network, net.JoinHostPort(ip.String(), port)); err != nil {
			continue
		}
		if s.staysPrivate(conn) {
			return conn, nil
		}
		_ = conn.Close() // nothing was sent
		err = errOtherNetwork(host)
	}
	return nil, err
}

func errOtherNetwork(host string) *core.Error {
	return problem("other_network",
		"We did not send your key to %s: this computer is not in the network of that address right now, and no tunnel leads there. If you use a tunnel or a VPN, turn it on and try again. If you do not, use the https:// address of the panel, or open a tunnel in another window and keep it open:\n\n  ssh -o ExitOnForwardFailure=yes -L 7878:127.0.0.1:7878 YOUR-USER@YOUR-SERVER\n\nThen: gocker login http://127.0.0.1:7878",
		"Anahtarınızı %s adresine göndermedik: bu bilgisayar şu anda o adresin ağında değil ve oraya giden bir tünel yok. Tünel ya da VPN kullanıyorsanız açıp yeniden deneyin. Kullanmıyorsanız panelin https:// adresini kullanın ya da başka bir pencerede bir tünel açıp açık bırakın:\n\n  ssh -o ExitOnForwardFailure=yes -L 7878:127.0.0.1:7878 KULLANICINIZ@SUNUCUNUZ\n\nSonra: gocker login http://127.0.0.1:7878",
		word(host))
}

// link is one network connection of this machine.
type link struct {
	nets   []netip.Prefix // own addresses with the size of their network
	tunnel bool           // leads to the other end of a tunnel, not into a network with a router
}

func links() ([]link, error) {
	all, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []link
	for _, i := range all {
		addrs, err := i.Addrs()
		if err != nil {
			continue // it went away a moment ago
		}
		l := link{tunnel: i.Flags&net.FlagBroadcast == 0} // Ethernet and Wi-Fi can broadcast, tunnels cannot
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil {
				l.nets = append(l.nets, p)
			}
		}
		out = append(out, l)
	}
	return out, nil
}

// staysPrivate reports whether a connection really goes to this machine, into its own network or into a tunnel.
// A private address alone does not say so: while a tunnel is off, the system asks the router of whatever network
// the person is in for the same address, and somebody there could answer and read the key.
func (s *session) staysPrivate(conn net.Conn) bool {
	from, err1 := netip.ParseAddrPort(conn.LocalAddr().String())
	to, err2 := netip.ParseAddrPort(conn.RemoteAddr().String())
	if err1 != nil || err2 != nil {
		return false
	}
	here, there := from.Addr().Unmap(), to.Addr().Unmap()
	if there.IsLoopback() || here == there {
		return true
	}
	all, err := s.links()
	if err != nil || tunnelNet.Contains(there) && !tunnelNet.Contains(here) {
		return false
	}
	return slices.ContainsFunc(all, func(l link) bool {
		return slices.ContainsFunc(l.nets, func(p netip.Prefix) bool { return p.Addr() == here }) &&
			(l.tunnel || slices.ContainsFunc(l.nets, func(p netip.Prefix) bool { return p.Contains(there) }))
	})
}

// hostname takes the port off host[:port].
func hostname(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return strings.Trim(host, "[]")
}
