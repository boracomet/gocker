package deploy

import (
	"context"
	"net/netip"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/lazyre"
)

// ipNames is a public service that answers every name with the IP address written in it: blog.203-0-113-7.sslip.io
// leads to 203.0.113.7. So an app gets a name without a domain. Visitors come straight to this machine.
const ipNames = ".sslip.io"

// likeAddress finds app names in which that service would see an address of their own.
var likeAddress = lazyre.New(`^[0-9a-f]{8}$|(^|-)([0-9]{1,3}-){3}[0-9]{1,3}(-|$)|(^|-)([0-9a-f]{1,4}-){7}[0-9a-f]{1,4}(-|$)`)

// sharedByProviders is used between providers and their customers. Nobody on the internet can reach it.
var sharedByProviders = netip.MustParsePrefix("100.64.0.0/10")

func ipName(slug string, ip netip.Addr) string {
	if likeAddress.MatchString(slug) {
		slug = "app" + strings.ReplaceAll(slug, "-", "")
	}
	number := strings.ReplaceAll(ip.String(), ".", "-")
	if ip.Is6() { // in full, because a part of a name must not end with a dash
		number = strings.ReplaceAll(ip.StringExpanded(), ":", "-")
	}
	return slug + "." + number + ipNames
}

// ipInName returns the address that is written in such a name, or false for every other name.
func ipInName(host string) (netip.Addr, bool) {
	rest, ok := strings.CutSuffix(host, ipNames)
	if !ok {
		return netip.Addr{}, false
	}
	number := rest[strings.LastIndex(rest, ".")+1:]
	for _, sign := range []string{".", ":"} {
		if ip, err := netip.ParseAddr(strings.ReplaceAll(number, "-", sign)); err == nil {
			return ip, true
		}
	}
	return netip.Addr{}, false
}

// ownAddress checks the address a person typed. Without one it takes the public IPv4 address of the machine that
// receives the visitors of the app: an IPv6 address at home changes every few days and the router usually blocks it,
// so that one has to be typed.
func (s *Service) ownAddress(ctx context.Context, app core.App, typed string) (netip.Addr, error) {
	if typed = strings.Trim(strings.TrimSpace(typed), "[]"); typed != "" {
		ip, err := netip.ParseAddr(typed)
		if ip = ip.Unmap(); err != nil || ip.Zone() != "" || !ip.IsGlobalUnicast() {
			return ip, core.Bad("address", "bad_address", core.T(
				"This is not an IP address that others can reach. It looks like 203.0.113.10; your server provider shows it.",
				"Bu, başkalarının ulaşabileceği bir IP adresi değil. 203.0.113.10 gibi görünür; sunucu sağlayıcınız gösterir."))
		}
		return ip, nil
	}
	var own []string
	switch {
	case s.direct(app):
		own = s.o.Fronts.Addresses(app.ServerID)
	case s.o.PublicIPs != nil:
		own = s.o.PublicIPs(ctx)
	}
	for _, a := range addresses(own) {
		if ip, err := netip.ParseAddr(a); err == nil && ip.Is4() {
			return ip, nil
		}
	}
	return netip.Addr{}, core.Bad("address", "address_unknown", core.T(
		"Gocker cannot see the public address of this machine from here. Please type it; your server provider shows it.",
		"Gocker bu makinenin dış adresini buradan göremiyor. Lütfen yazın; sunucu sağlayıcınız gösterir."))
}

// addIPName gives an app a name that is made from the machine's IP address. From then on it is a domain like others.
func (s *Service) addIPName(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	var b struct {
		Address string `json:"address"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	ip, err := s.ownAddress(c.Request.Context(), app, b.Address)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	// The certificate authority has to reach the machine, which it cannot inside a home or company network.
	st, direct := s.proxyStatus(), s.direct(app)
	https := (direct || st.secure()) && !ip.IsPrivate() && !sharedByProviders.Contains(ip)
	d, err := s.attach(c.Request.Context(), p, app, core.Domain{Host: ipName(app.Slug, ip), HTTPS: https}, false)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	plain := d
	plain.HTTPS = https && !direct && (st.HTTP == "" || st.HTTP == "off") // http works at once and leads to https later
	httpx.OK(c, gin.H{"item": domainFor(p, d), "url": s.domainURL(app, plain)})
}
