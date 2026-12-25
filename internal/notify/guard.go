package notify

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"syscall"
	"time"
)

const httpTimeout = 10 * time.Second

var (
	errBlocked = errors.New("the address is not public")
	errPlain   = errors.New("no https to a public address")
)

// Ranges that netip does not call private but that still lead inside, or nowhere.
var reserved = func() (list []netip.Prefix) {
	for _, p := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "240.0.0.0/4", "168.63.129.16/32", // the last one belongs to the machines of Azure
		// IPv6 forms that carry an IPv4 address inside, and documentation or old local ranges.
		"::/96", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/32", "2001:db8::/32", "2002::/16", "fec0::/10",
	} {
		list = append(list, netip.MustParsePrefix(p))
	}
	return list
}()

// publicAddr reports whether an address is on the open internet: not this machine, not the
// private network and not a cloud's metadata service.
func publicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.Zone() != "" || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, p := range reserved {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// Where clouds hand out the keys of a machine. Nobody has a service for messages there.
var cloudData = []netip.Addr{netip.MustParseAddr("100.100.100.200"), netip.MustParseAddr("fd00:ec2::254"), netip.MustParseAddr("fd20:ce::254")}

var sharedRange = netip.MustParsePrefix("100.64.0.0/10") // Tailscale and others

// insideAddr reports whether an address is this machine or lies in a private network. Link-local addresses are
// left out: most clouds answer there with the keys of the machine.
func insideAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.Zone() == "" && !slices.Contains(cloudData, ip) && (ip.IsPrivate() || ip.IsLoopback() || sharedRange.Contains(ip))
}

// reach returns what sends to the address of a channel. Only a channel that an owner opened for the own network
// gets there, and without https nowhere else.
func (s *Service) reach(c config) *http.Client {
	switch {
	case !c.Inside:
		return s.client
	case !strings.HasPrefix(strings.ToLower(c.URL), "https:"):
		return newClient(insideAddr)
	}
	return newClient(func(ip netip.Addr) bool { return insideAddr(ip) || s.allow(ip) })
}

// newClient checks every address right before connecting, so a name that resolves to an address that is not
// allowed is refused too. No proxy (it would hide the real address) and no redirects.
func newClient(allow func(netip.Addr) bool) *http.Client {
	dialer := &net.Dialer{Timeout: httpTimeout, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		switch {
		case err != nil:
			return errBlocked
		case allow(ap.Addr()):
			return nil
		case publicAddr(ap.Addr()):
			return errPlain
		}
		return errBlocked
	}}
	return &http.Client{
		Timeout:       httpTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DialContext: dialer.DialContext, ForceAttemptHTTP2: true,
			DisableKeepAlives: true, TLSHandshakeTimeout: httpTimeout, MaxResponseHeaderBytes: 16 << 10},
	}
}
