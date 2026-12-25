package proxy

import (
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// visitor is who sent a request, and how.
type visitor struct {
	addr   netip.Addr
	secure bool // over https
	local  bool // from this machine
}

// visitor believes only the connection itself, unless it comes from a web server the owner named in Options.Front
// or through a tunnel.
func (p *Proxy) visitor(r *http.Request) visitor {
	if r.Context().Value(tunneled{}) != nil {
		return fromTunnel(r)
	}
	peer, _ := netip.ParseAddrPort(r.RemoteAddr)
	v := visitor{addr: peer.Addr().Unmap(), secure: r.TLS != nil}
	if !p.inFront(v.addr) {
		v.local = v.addr.IsLoopback() && !passedOn(r.Header)
		return v
	}
	// The last entry is the one that server wrote; everything before it came from the visitor.
	if a, err := netip.ParseAddr(last(r.Header.Values("X-Forwarded-For"))); err == nil {
		v.addr = a.Unmap()
	}
	v.secure = v.secure || strings.EqualFold(last(r.Header.Values("X-Forwarded-Proto")), "https")
	return v
}

func (p *Proxy) inFront(a netip.Addr) bool {
	return slices.ContainsFunc(p.o.Front, func(f netip.Prefix) bool { return f.Contains(a.WithZone("")) })
}

func last(lines []string) string {
	all := strings.Join(lines, ",")
	return strings.TrimSpace(all[strings.LastIndexByte(all, ',')+1:])
}

// passedOn tells whether another web server handed the request over. Then even a stranger comes from
// 127.0.0.1, and names such as blog.localhost must stay closed to him.
func passedOn(h http.Header) bool {
	for k := range h {
		if n := plainName(k); n == "via" || isForwarding(n) {
			return true
		}
	}
	return false
}

// plainName is the form in which header names are compared. Many frameworks see X_Real_Ip and X-Real-Ip
// as the same thing.
func plainName(k string) string { return strings.ReplaceAll(strings.ToLower(k), "_", "-") }

func isForwarding(n string) bool {
	return n == "forwarded" || n == "x-forwarded" || strings.HasPrefix(n, "x-forwarded-") || n == "x-real-ip"
}

// claims are other names under which common libraries look for the visitor's address.
var claims = []string{
	"client-ip", "x-client-ip", "true-client-ip", "x-cluster-client-ip", "fastly-client-ip", "forwarded-for",
	"cf-connecting-ip", "cf-connecting-ipv6", "cf-pseudo-ipv4", "x-appengine-user-ip", "x-original-forwarded-for",
	"proxy", // CGI programs would take it for the HTTP_PROXY setting
}

// dropClaims removes headers with which a visitor could pretend to be somebody else.
func dropClaims(h http.Header) {
	for k := range h {
		if n := plainName(k); isForwarding(n) || slices.Contains(claims, n) {
			delete(h, k)
		}
	}
}

// panelCookies are secrets of the panel. Browsers send a cookie to every port of a name, so an app can
// receive them; with the session it could act as the owner. The version a visitor gets and his pass are no business of the app either.
var panelCookies = []string{"gocker_session", "__Host-gocker_session", "gocker_known", "__Host-gocker_known", trialCookie, passCookie, memberCookie, HumanCookie}

// dropPanelCookies leaves all other cookies as they are, byte for byte.
func dropPanelCookies(h http.Header) {
	lines := h["Cookie"]
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		all := strings.Split(line, ";")
		rest := slices.DeleteFunc(slices.Clone(all), func(c string) bool {
			name, _, _ := strings.Cut(c, "=")
			name = strings.TrimSpace(name)
			return slices.Contains(panelCookies, name) || strings.HasPrefix(name, "gocker_session_") || strings.HasPrefix(name, "gocker_known_") || strings.HasPrefix(name, wayCookie) // with a port
		})
		if len(rest) < len(all) {
			if line = strings.TrimLeft(strings.Join(rest, ";"), " \t"); line == "" {
				continue
			}
		}
		kept = append(kept, line)
	}
	if len(kept) == 0 {
		delete(h, "Cookie")
		return
	}
	h["Cookie"] = kept
}

// goodHost refuses a Host header with anything but a port behind the colon: apps build links from it.
func goodHost(h string) bool {
	host, port := h, ""
	if strings.HasPrefix(h, "[") {
		end := strings.IndexByte(h, ']')
		if end < 0 {
			return false
		}
		if a, err := netip.ParseAddr(h[1:end]); err != nil || !a.Is6() {
			return false
		}
		host, port = "", h[end+1:]
		if port != "" && port[0] != ':' {
			return false
		}
		port = strings.TrimPrefix(port, ":")
	} else if i := strings.IndexByte(h, ':'); i >= 0 {
		host, port = h[:i], h[i+1:]
	}
	if strings.ContainsAny(host, "[]") {
		return false
	}
	n, err := strconv.ParseUint(port, 10, 16)
	return port == "" || (err == nil && n > 0)
}

// cleanHost brings a Host header or a server name into the form the table uses:
// lower case, without port, brackets and the dot that may end a full name.
func cleanHost(h string) string {
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	return strings.ToLower(strings.TrimSuffix(strings.Trim(h, "[]"), "."))
}
