package httpx

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"syscall"
	"time"
)

// CloudData is where cloud machines are told about themselves, and at many companies that includes keys and passwords:
// the usual address with its neighbours, then those of Alibaba, Azure, AWS, Google and Scaleway.
var CloudData = []netip.Prefix{
	netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("100.100.100.200/32"), netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("fd00:ec2::254/128"), netip.MustParsePrefix("fd20:ce::254/128"), netip.MustParsePrefix("fd00:42::42/128"),
}

// NotHidden is a net.Dialer.Control for addresses that people type in. It keeps connections away from the addresses at
// which cloud machines hand out their own passwords.
func NotHidden(_, address string, _ syscall.RawConn) error {
	a, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	ip := a.Addr().Unmap()
	if ip.IsLinkLocalUnicast() || ip.IsMulticast() || slices.ContainsFunc(CloudData, func(p netip.Prefix) bool { return p.Contains(ip.WithZone("")) }) {
		return errors.New("this address is not allowed")
	}
	return nil
}

// Careful is the usual way to other machines, except that it obeys NotHidden, also after a redirect.
func Careful() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: NotHidden}).DialContext
	return t
}
