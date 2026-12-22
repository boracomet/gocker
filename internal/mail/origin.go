package mail

import (
	"net/netip"
	"net/url"
	"os"
	"strings"
	"unicode"
)

// MachineName is the host name of this machine, or "". Messages carry it, because people with several
// servers must see which one is speaking.
func MachineName() string {
	name, err := os.Hostname()
	if err != nil || len(name) > 100 || strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return ""
	}
	return name
}

// OnlyHere reports whether an address leads to whichever computer opens it. In a message, such a link
// opens nothing or, worse, the reader's own panel.
func OnlyHere(address string) bool {
	u, err := url.Parse(address)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	ip, err := netip.ParseAddr(host)
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || err == nil && ip.Unmap().IsLoopback()
}
