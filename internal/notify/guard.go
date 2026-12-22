package notify

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

const httpTimeout = 10 * time.Second

var errBlocked = errors.New("the address is not public")

// Ranges that netip does not call private but that still lead inside, or nowhere.
var reserved = func() (list []netip.Prefix) {
	for _, p := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "240.0.0.0/4",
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

// newClient checks every address right before connecting, so a name that resolves to an inside
// address is refused too. No proxy (it would hide the real address) and no redirects.
func (s *Service) newClient() *http.Client {
	dialer := &net.Dialer{Timeout: httpTimeout, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !s.allow(ap.Addr()) {
			return errBlocked
		}
		return nil
	}}
	return &http.Client{
		Timeout:       httpTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DialContext: dialer.DialContext, ForceAttemptHTTP2: true,
			DisableKeepAlives: true, TLSHandshakeTimeout: httpTimeout, MaxResponseHeaderBytes: 16 << 10},
	}
}
