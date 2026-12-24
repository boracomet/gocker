package tunnel

import (
	"net/netip"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/lazyre"
)

// Everything that ends up in a config file or a command passes one of these, so nothing can be injected.
var (
	hostLabel  = lazyre.New(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	hasLetter  = lazyre.New(`[a-z]`)
	deviceName = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9-]{0,31}$`)

	privateRanges = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("192.168.0.0/16")}
	insideRanges  = append([]netip.Prefix{cgnat, netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("fc00::/7"), netip.MustParsePrefix("fe80::/10")}, privateRanges...)
)

// within reports whether p lies completely inside one of the ranges.
func within(p netip.Prefix, ranges []netip.Prefix) bool {
	return slices.ContainsFunc(ranges, func(r netip.Prefix) bool { return r.Bits() <= p.Bits() && r.Contains(p.Addr()) })
}

func cleanHost(h string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
}

// domainName reports whether h is a domain name with at least one dot, in ASCII (punycode).
func domainName(h string) bool {
	labels := strings.Split(h, ".")
	if len(h) > 253 || len(labels) < 2 || labels[len(labels)-1] == "localhost" || !hasLetter.MatchString(labels[len(labels)-1]) {
		return false
	}
	return !slices.ContainsFunc(labels, func(l string) bool { return !hostLabel.MatchString(l) })
}

// parseHost reads a name or an IP address a person may open the panel with.
func parseHost(h string) (string, bool) {
	h = cleanHost(h)
	if ip, err := netip.ParseAddr(strings.Trim(h, "[]")); err == nil {
		return ip.String(), ip.Zone() == ""
	}
	single := hostLabel.MatchString(h) && hasLetter.MatchString(h) && h != "localhost"
	return h, single || domainName(h)
}

// parseEndpoint reads the address devices use to reach the server.
func parseEndpoint(h string) (string, bool) {
	h = cleanHost(h)
	if ip, err := netip.ParseAddr(strings.Trim(h, "[]")); err == nil {
		ip = ip.Unmap()
		return ip.String(), ip.Zone() == "" && ip.IsGlobalUnicast()
	}
	return h, domainName(h)
}

// parseAllow reads one entry of the allow list: an address or a range.
func parseAllow(s string) (netip.Prefix, bool) {
	s = strings.TrimSpace(s)
	p, err := netip.ParsePrefix(s)
	if err != nil {
		ip, err := netip.ParseAddr(s)
		if err != nil || ip.Zone() != "" {
			return netip.Prefix{}, false
		}
		p = netip.PrefixFrom(ip.Unmap(), ip.Unmap().BitLen())
	}
	if p.Addr().Is4In6() {
		return netip.Prefix{}, false
	}
	p = p.Masked()
	// A huge public range would be "open to everyone" without the checks that mode has.
	smallest := 16
	if p.Addr().Is6() {
		smallest = 32
	}
	return p, p.Bits() >= smallest || within(p, insideRanges)
}

// parseNetwork reads the WireGuard network: private IPv4, big enough for some devices.
func parseNetwork(s string) (netip.Prefix, bool) {
	p, err := netip.ParsePrefix(strings.TrimSpace(s))
	if err != nil || !p.Addr().Is4() || p.Bits() < 16 || p.Bits() > 29 {
		return netip.Prefix{}, false
	}
	p = p.Masked()
	return p, within(p, privateRanges)
}
