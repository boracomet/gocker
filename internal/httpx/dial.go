package httpx

import (
	"errors"
	"net/netip"
	"syscall"
)

var metadataIPv6 = netip.MustParseAddr("fd00:ec2::254")

// NotHidden is a net.Dialer.Control for addresses that people type in. It keeps connections away from the addresses at
// which cloud machines hand out their own passwords.
func NotHidden(_, address string, _ syscall.RawConn) error {
	a, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	if ip := a.Addr().Unmap(); ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip == metadataIPv6 {
		return errors.New("this address is not allowed")
	}
	return nil
}
