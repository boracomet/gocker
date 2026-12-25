package deploy

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

const (
	domainPending = "pending"
	domainActive  = "active"
	domainError   = "error"

	maxDomains = 50
)

func badHost(code string, msg core.Text) error { return core.Bad("host", code, msg) }

// cleanName is cleanHost for the names of apps, which may begin with a star.
func cleanName(in string) (string, error) {
	rest, star := strings.CutPrefix(strings.TrimSpace(in), "*.")
	host, err := cleanHost(rest)
	if err == nil && star {
		host = "*." + host
	}
	return host, err
}

// cleanHost turns what a person typed into a host name, or explains what is wrong with it.
func cleanHost(in string) (string, error) {
	h := strings.ToLower(strings.TrimSpace(in))
	// People paste the address from their browser.
	h = strings.TrimPrefix(strings.TrimPrefix(h, "https://"), "http://")
	h = strings.TrimSuffix(strings.TrimSuffix(h, "/"), ".")
	if h == "" {
		return "", badHost("missing_host", core.T("Please type a name such as blog.example.com.", "Lütfen blog.example.com gibi bir ad yazın."))
	}
	if strings.ContainsFunc(h, func(r rune) bool { return r > 127 }) {
		return "", badHost("not_ascii", core.T(
			"Names with letters such as ü or ş have a second spelling that starts with xn--. Your domain provider shows it (often called punycode); please type that one.",
			"ü ya da ş gibi harfler içeren adların xn-- ile başlayan ikinci bir yazımı vardır. Alan adı sağlayıcınız bunu gösterir (genellikle punycode denir); lütfen o yazımı girin."))
	}
	if strings.Contains(h, "*") {
		return "", badHost("wildcard", core.T("A star only works at the beginning of a name that leads to an app, as in *.example.com.", "Yıldız yalnızca bir uygulamaya götüren adın başında olur, *.example.com gibi."))
	}
	if _, err := netip.ParseAddr(strings.Trim(h, "[]")); err == nil {
		return "", badHost("is_address", core.T("This is an IP address. Please type a name such as blog.example.com.", "Bu bir IP adresi. Lütfen blog.example.com gibi bir ad yazın."))
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return "", badHost("localhost", core.T("Names that end in localhost only work on this machine, and every app already has one.", "localhost ile biten adlar yalnızca bu makinede çalışır ve her uygulamanın zaten böyle bir adı var."))
	}
	bad := badHost("bad_host", core.T(
		"This is not a valid name. Write it without a path or port, for example blog.example.com.",
		"Bu geçerli bir ad değil. Yol ya da port olmadan yazın, örneğin blog.example.com."))
	labels := strings.Split(h, ".")
	if len(h) > 253 || len(labels) < 2 {
		return "", bad
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' ||
			strings.ContainsFunc(l, func(r rune) bool { return r != '-' && (r < '0' || r > '9') && (r < 'a' || r > 'z') }) {
			return "", bad
		}
	}
	if !strings.ContainsFunc(labels[len(labels)-1], func(r rune) bool { return r >= 'a' && r <= 'z' }) {
		return "", bad // no top-level domain is a number; 1.2.3 is a cut-off IP address
	}
	return h, nil
}

func (s *Service) listDomains(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelView)
	if !ok {
		return
	}
	ds, err := s.st.Domains(c.Request.Context(), app.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	for i := range ds {
		ds[i] = domainFor(p, ds[i])
	}
	own, others, err := s.pathsOf(c.Request.Context(), p, app)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	zones := s.zones(p)
	out := gin.H{"items": append(ds, own...), "paths": others, "zones": zones, "tunnels": s.tunnels(zones), "recordIps": []string{}}
	if len(zones) > 0 {
		out["recordIps"] = append([]string{}, s.recordIPs(c.Request.Context(), app, s.direct(app))...)
	}
	httpx.OK(c, out)
}

func (s *Service) addDomain(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	b := struct {
		Host    string `json:"host"`
		HTTPS   bool   `json:"https"`
		Service string `json:"service"` // of a compose app; empty for the one that answers the visitors
		Port    int    `json:"port"`
		Via     string `json:"via"`     // "record" or "tunnel" to have Gocker make the name lead here
		Replace bool   `json:"replace"` // what the name leads to now
		Path    string `json:"path"`    // may also stand in Host: only this part of a name that an app has already
		Strip   bool   `json:"strip"`
	}{HTTPS: true}
	if !httpx.Bind(c, &b) {
		return
	}
	if b.Path == "" {
		b.Host, b.Path = cutPath(b.Host)
	}
	if strings.Trim(b.Path, "/ ") != "" {
		d, err := s.addPath(c.Request.Context(), p, app, core.Domain{Host: b.Host, Path: b.Path, Strip: b.Strip, Service: b.Service, Port: b.Port})
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		httpx.OK(c, gin.H{"item": domainFor(p, d)})
		return
	}
	d, err := s.attach(c.Request.Context(), p, app, core.Domain{Host: b.Host, HTTPS: b.HTTPS || b.Via == core.ViaTunnel, Service: b.Service, Port: b.Port, Via: b.Via}, b.Replace)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": domainFor(p, d)})
}

// attach gives an app a name, has Gocker make it lead here if that was asked for, and starts to look whether it does.
func (s *Service) attach(ctx context.Context, p *core.Principal, app core.App, want core.Domain, replace bool) (core.Domain, error) {
	if err := s.mayLead(p, want.Via, want.Host); err != nil {
		return core.Domain{}, err
	}
	admin := p.Can(core.CapSettings)
	d, err := s.give(ctx, p, app, want, replace && admin)
	if !admin && isCode(err, "record_exists") {
		err = errLeadsElsewhere.With(err)
	}
	return d, err
}

func (s *Service) give(ctx context.Context, p *core.Principal, app core.App, want core.Domain, replace bool) (core.Domain, error) {
	d, err := s.newDomain(ctx, app, want)
	if err == nil && d.Via != "" {
		if err = s.lead(ctx, app, d, replace); err != nil {
			if !isCode(err, "record_exists") { // it broke off, so something may be there
				s.noteLeaving([]core.Domain{d})
				defer s.leadNoLonger([]core.Domain{d})
			}
			err = errors.Join(err, s.st.DeleteDomain(context.WithoutCancel(ctx), app.ID, d.ID))
		}
	}
	if err != nil {
		return d, err
	}
	s.o.Audit.Record(ctx, p, "domain.add", "app", app.ID, map[string]any{"name": app.Name, "host": d.Host, "https": d.HTTPS, "via": d.Via})
	s.applyRoutes(ctx)
	if d.Service != "" {
		s.spawn(func() { s.openPart(s.base, app.ID, d) })
	}
	if d.Via == core.ViaTunnel {
		s.TunnelsChanged() // it may be open already
		return d, nil
	}
	s.spawn(func() { // so the page can already say whether the name points here
		ctx, cancel := context.WithTimeout(s.base, 20*time.Second)
		defer cancel()
		s.noteDNS(ctx, app, d.ID, s.checkDNSOf(ctx, app, d))
		s.awaitLock(app, d)
		s.awaitShared(app, d)
	})
	return d, nil
}

var errStarSecure = &core.Error{Status: http.StatusConflict, Code: "star_needs_dns", Field: "host", Message: core.T(
	"For a name with a star, the certificate needs a DNS record that Gocker makes itself. First connect the account that looks after this domain (Settings → Domains), or add a certificate of your own for it (Settings). Without either, switch the secure connection off here, or add every name on its own.",
	"Yıldızlı bir adın sertifikası, Gocker’ın kendisinin oluşturacağı bir DNS kaydı ister. Önce bu alan adına bakan hesabı bağlayın (Ayarlar → Alan adları) ya da bu ad için kendi sertifikanızı ekleyin (Ayarlar). İkisi de olmadan burada güvenli bağlantıyı kapatın ya da her adı tek tek ekleyin.")}

// provable tells whether Gocker can make the records of a name.
func (s *Service) provable(host string) bool {
	return s.o.Names != nil && core.DomainOf(host, s.o.Names.Zones()) != ""
}

// kept is the certificate people brought along for a name, nil without.
func (s *Service) kept(host string) *tls.Certificate {
	if s.o.Kept == nil {
		return nil
	}
	return s.o.Kept(host)
}

func errTaken() *core.Error {
	e := core.Conflict("domain_taken", core.T("This name is already in use here. A name can only lead to one place.", "Bu ad burada zaten kullanılıyor. Bir ad yalnızca tek bir yere götürebilir."))
	e.Field = "host"
	return e
}

func (s *Service) panelName(host string) bool {
	return s.o.PanelNames != nil && slices.ContainsFunc(s.o.PanelNames(), func(n string) bool {
		return strings.EqualFold(strings.TrimSuffix(n, "."), host)
	})
}

func (s *Service) newDomain(ctx context.Context, app core.App, want core.Domain) (core.Domain, error) {
	var d core.Domain
	if err := checkPart(app, &want); err != nil {
		return d, err
	}
	if want.Service == "" && (!app.Web || app.Port == 0) {
		return d, errNotWeb
	}
	host, err := cleanName(want.Host)
	if err != nil {
		return d, err
	}
	if core.IsStar(host) && want.HTTPS && want.Via != core.ViaTunnel && !s.provable(host) && s.kept(host) == nil {
		return d, errStarSecure
	}
	taken := errTaken()
	// Browsers send a cookie to every port of a name, so an app under a name of the panel would get its sessions.
	isPanel := func() bool { return s.panelName(host) }
	if isPanel() {
		return d, taken
	}
	if leads, err := s.isRedirect(ctx, host); err != nil || leads {
		return d, cmp.Or(err, error(taken))
	}
	have, err := s.st.Domains(ctx, app.ID)
	if err != nil {
		return d, err
	}
	if len(have) >= maxDomains {
		return d, core.Conflict("too_many_domains", core.Tf("An app can have at most %d names.", "Bir uygulamanın en fazla %d adı olabilir.", maxDomains))
	}
	d = core.Domain{ID: core.NewID("dom"), AppID: app.ID, Host: host, HTTPS: want.HTTPS, Status: domainPending, CreatedAt: core.Now(), Service: want.Service, Port: want.Port, Via: want.Via}
	if err := s.st.AddDomain(ctx, d); store.IsUnique(err) {
		return d, taken
	} else if store.IsForeignKey(err) {
		return d, core.ErrNotFound.With(err)
	} else if err != nil {
		return d, err
	}
	if isPanel() { // the owner has given the panel this name in the meantime
		return core.Domain{}, errors.Join(taken, s.st.DeleteDomain(ctx, app.ID, d.ID))
	}
	return d, nil
}

func (s *Service) domain(ctx context.Context, app core.App, id string) (core.Domain, error) {
	ds, err := s.st.Domains(ctx, app.ID)
	if err != nil {
		return core.Domain{}, err
	}
	i := slices.IndexFunc(ds, func(d core.Domain) bool { return d.ID == id })
	if i < 0 {
		return core.Domain{}, core.ErrNotFound
	}
	return ds[i], nil
}

func (s *Service) deleteDomain(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	d, err := s.removeDomain(ctx, app, c.Param("domainId"))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "domain.delete", "app", app.ID, map[string]any{"name": app.Name, "host": d.Host + d.Path})
	s.applyRoutes(ctx)
	if d.Path == "" {
		s.leadNoLonger([]core.Domain{d})
	}
	httpx.OK(c, nil)
}

func (s *Service) checkDomain(c *gin.Context) {
	app, _, ok := s.app(c, core.LevelUse)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	d, err := s.domain(ctx, app, c.Param("domainId"))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if d.Via != "" { // somebody may have deleted the record or the tunnel
		if err := s.lead(ctx, app, d, false); err != nil {
			httpx.OK(c, dnsResult{Message: httpx.Message(err), Found: []string{}, Expected: []string{}})
			return
		}
	}
	if d.Via == core.ViaTunnel {
		httpx.OK(c, s.tunnelResult(d))
		return
	}
	r := s.checkDNSOf(ctx, app, d)
	s.noteDNS(ctx, app, d.ID, r)
	if s.straight(app, d) {
		if len(r.Found) > 0 {
			s.spawn(func() { s.awaitLock(app, d) })
		}
	} else if len(r.Found) > 0 && s.o.Proxy != nil { // not only when r.OK: behind a router or Cloudflare the addresses differ
		s.o.Proxy.Retry(d.Host)
		s.spawn(func() { s.awaitShared(app, d) })
	}
	httpx.OK(c, r)
}

// dnsResult is the answer of a DNS check.
type dnsResult struct {
	OK       bool      `json:"ok"`
	Message  core.Text `json:"message"`
	Found    []string  `json:"found"`
	Expected []string  `json:"expected"`
	unknown  bool      // the DNS did not answer
}

// checkDNSOf looks up a name that should lead to an app, wherever its visitors arrive.
func (s *Service) checkDNSOf(ctx context.Context, app core.App, d core.Domain) dnsResult {
	own, host := s.o.PublicIPs, d.Host
	if s.straight(app, d) {
		own = func(context.Context) []string { return s.o.Fronts.Addresses(app.ServerID) }
	}
	rest, star := strings.CutPrefix(host, "*.")
	if star { // nobody can look up a star, only one of the names it stands for
		host = "gocker-check." + rest
	}
	r := s.lookUp(ctx, host, own)
	if star && !r.OK && !r.unknown && len(r.Found) == 0 && len(r.Expected) > 0 {
		r.Message = core.Tf("The names under %s do not lead anywhere yet. At your domain provider, create a record of type %s with the name %s and the value %s. It can take up to a few hours to show up.",
			"%s altındaki adlar henüz bir yere götürmüyor. Alan adı sağlayıcınızda türü %s, adı %s, değeri %s olan bir kayıt oluşturun. Görünmesi birkaç saat sürebilir.", rest, recordType(r.Expected[0]), d.Host, r.Expected[0])
	}
	if d.Via == core.ViaRecord && !r.OK && !r.unknown { // the record is right, so nobody has to go to the domain provider
		r.Message = core.T("Gocker has created the DNS record. It can take a few minutes until the name leads here everywhere.",
			"Gocker DNS kaydını oluşturdu. Adın her yerde buraya götürmesi birkaç dakika sürebilir.")
	}
	return r
}

// awaitLock watches for the certificate of a name whose visitors arrive on a server of their own: only opening the
// address like a browser tells whether it is there.
func (s *Service) awaitLock(app core.App, d core.Domain) {
	if !s.straight(app, d) || !d.HTTPS {
		return
	}
	for _, wait := range []time.Duration{0, 5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute} {
		select {
		case <-time.After(wait):
		case <-s.base.Done():
			return
		}
		if answersSafely(s.base, d.Host) || s.withOwn(s.base, d.Host) {
			s.setDomain(s.base, d.Host, domainActive, core.Text{})
			return
		}
	}
	s.changeDomain(s.base, d.Host, func(now string) (string, core.Text) {
		return now, core.T("The secure address does not work yet. Check that the name leads to the server and that its ports 80 and 443 are open, then check again.",
			"Güvenli adres henüz çalışmıyor. Adın sunucuya götürdüğünü ve sunucunun 80 ile 443 portlarının açık olduğunu kontrol edip yeniden deneyin.")
	})
}

// checkDNS looks a name up and compares it with the addresses of this machine.
func (s *Service) checkDNS(ctx context.Context, host string) dnsResult {
	return s.lookUp(ctx, host, s.o.PublicIPs)
}

func (s *Service) lookUp(ctx context.Context, host string, own func(context.Context) []string) dnsResult {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	r := dnsResult{Found: []string{}, Expected: []string{}}
	if own != nil {
		r.Expected = addresses(own(ctx))
	}
	raw, err := s.o.LookupHost(ctx, host)
	r.Found = addresses(raw)
	var dns *net.DNSError
	inName, fromIP := ipInName(host)
	switch {
	case err != nil && !(errors.As(err, &dns) && dns.IsNotFound):
		slog.Warn("name not looked up", "host", host, "err", err)
		r.unknown = true
		r.Message = core.T("We could not ask the internet's phone book (DNS) right now. Please try again in a few minutes.",
			"İnternetin telefon rehberine (DNS) şu anda ulaşılamadı. Lütfen birkaç dakika sonra tekrar deneyin.")
		return r
	case len(r.Found) == 0 && fromIP:
		r.Message = core.T("The service sslip.io did not answer for this name. Some routers also hide names that lead into your own network. Please try again in a few minutes.",
			"sslip.io hizmeti bu ad için yanıt vermedi. Bazı yönlendiriciler de kendi ağınıza götüren adları gizler. Lütfen birkaç dakika sonra tekrar deneyin.")
		return r
	case fromIP && !slices.Contains(r.Expected, inName.String()) && slices.Equal(r.Found, []string{inName.String()}):
		r.OK, r.Expected = true, r.Found
		r.Message = core.Tf("This name leads to %s, the address written in it. Open it to see that this is your machine.",
			"Bu ad, içinde yazan %s adresine götürüyor. Bunun sizin makineniz olduğunu görmek için adresi açın.", inName.String())
		return r
	case len(r.Found) == 0:
		r.Message = core.T("This name does not lead anywhere yet. Create it at your domain provider; new names can take up to a few hours to show up.",
			"Bu ad henüz bir yere götürmüyor. Alan adı sağlayıcınızda oluşturun; yeni adların görünmesi birkaç saat sürebilir.")
		if len(r.Expected) > 0 {
			r.Message = core.Tf("This name does not lead anywhere yet. At your domain provider, create a record of type %s with the value %s. It can take up to a few hours to show up.",
				"Bu ad henüz bir yere götürmüyor. Alan adı sağlayıcınızda türü %s, değeri %s olan bir kayıt oluşturun. Görünmesi birkaç saat sürebilir.", recordType(r.Expected[0]), r.Expected[0])
		}
		return r
	case len(r.Expected) == 0:
		r.Message = core.Tf("This name leads to %s. We cannot see this server's public address from here, so please compare it yourself.",
			"Bu ad %s adresine götürüyor. Bu sunucunun dış adresi buradan görülemiyor, lütfen kendiniz karşılaştırın.", strings.Join(r.Found, ", "))
		return r
	}
	var other []string
	for _, ip := range r.Found {
		if !slices.Contains(r.Expected, ip) {
			other = append(other, ip)
		}
	}
	switch {
	case len(other) == 0:
		r.OK = true
		r.Message = core.T("This name leads to this server.", "Bu ad bu sunucuya götürüyor.")
	case len(other) == len(r.Found):
		r.Message = core.Tf("This name leads to %s, but this server is %s. Change the record at your domain provider. If you use a service such as Cloudflare in between, this can be fine.",
			"Bu ad %s adresine götürüyor, bu sunucunun adresi ise %s. Kaydı alan adı sağlayıcınızda değiştirin. Araya Cloudflare gibi bir hizmet koyduysanız bu normal olabilir.", strings.Join(r.Found, ", "), strings.Join(r.Expected, ", "))
	default:
		r.Message = core.Tf("This name leads to this server, but also to %s. Some visitors would end up there: remove that record at your domain provider.",
			"Bu ad bu sunucuya götürüyor ama aynı zamanda %s adresine de. Bazı ziyaretçiler oraya gider: o kaydı alan adı sağlayıcınızda silin.", strings.Join(other, ", "))
	}
	return r
}

func recordType(ip string) string {
	if strings.Contains(ip, ":") {
		return "AAAA"
	}
	return "A"
}

// addresses brings IP addresses into one form, so they can be compared.
func addresses(in []string) []string {
	out := []string{}
	for _, s := range in {
		if ip, err := netip.ParseAddr(s); err == nil {
			if v := ip.Unmap().WithZone("").String(); !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}
	return out
}

// noteDNS keeps what a check found. A name that already works stays active: something like Cloudflare may be in front.
func (s *Service) noteDNS(ctx context.Context, app core.App, id string, r dnsResult) {
	d, err := s.domain(ctx, app, id) // again: it may be gone by now
	if err != nil {
		return
	}
	secure := s.proxyStatus().secure() || s.straight(app, d)
	b, err := s.baseName(ctx)
	shared := err == nil && s.certified(s.certificateOf(b, app, d))
	s.changeDomain(ctx, d.Host, func(now string) (string, core.Text) {
		switch {
		case shared && secure && (d.Via == core.ViaRecord || len(r.Found) > 0): // behind a router the addresses differ
			return domainActive, core.Text{}
		case !r.OK && now == domainActive:
			return "", core.Text{}
		case !r.OK:
			return now, r.Message
		case d.HTTPS && !secure:
			return domainActive, core.T(
				"Visitors reach the app, but without the lock symbol: Gocker cannot use the port for encrypted connections (443) on this machine.",
				"Ziyaretçiler uygulamaya ulaşıyor ama kilit simgesi olmadan: Gocker bu makinede şifreli bağlantıların portunu (443) kullanamıyor.")
		case d.HTTPS && now != domainActive:
			return domainPending, core.Text{} // the certificate decides
		}
		return domainActive, core.Text{}
	})
}

// OnCert is called by the proxy when it got a certificate for a host, or could not get one.
func (s *Service) OnCert(host string, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.base), 10*time.Second)
	defer cancel()
	set := func(status string, problem core.Text, first bool) {
		for _, name := range s.sharing(ctx, host) {
			s.changeDomain(ctx, name, func(now string) (string, core.Text) {
				if first && name != host && now == domainActive {
					return "", core.Text{} // it still has a certificate of its own from before
				}
				return status, problem
			})
		}
	}
	if err == nil {
		set(domainActive, core.Text{}, false)
		return
	}
	why := messageOf(plain(err, "no_certificate", core.T(
		"We could not get a certificate for this name. Usually it does not lead to this server yet, or port 80 cannot be reached from the internet. We try again by itself.",
		"Bu ad için sertifika alınamadı. Genellikle ad henüz bu sunucuya götürmüyordur ya da 80 numaralı porta internetten ulaşılamıyordur. Kendiliğinden yeniden denenir."))) // the proxy has logged err
	var e *core.Error
	_ = errors.As(err, &e)
	switch {
	case e != nil && e.Code == "certificate_not_saved":
		set(domainActive, why, false) // visitors do not notice anything yet
	case e != nil && e.Code == "own_certificate_ends":
		set(domainActive, why, false) // internal/certs tells people, once for all names of the certificate
	case e != nil && e.Code == "own_certificate_ended":
		set(domainError, why, false)
	case e != nil && e.Code == "certificate_not_renewed":
		set(domainActive, why, false)
		s.notifyCertificate(ctx, host, core.SeverityWarning, why)
	case e != nil && e.Code == "certificate_expired":
		set(domainError, why, false)
		s.notifyCertificate(ctx, host, core.SeverityCritical, why)
	default:
		set(domainError, why, true)
	}
}

func (s *Service) setDomain(ctx context.Context, host, status string, problem core.Text) {
	s.changeDomain(ctx, host, func(string) (string, core.Text) { return status, problem })
}

// changeDomain saves the status that decide chooses, when it is a new one, and tells open pages. decide gets the
// status of this moment, or a check that ends together with a certificate would undo what the certificate brought.
// It returns "" to leave everything as it is. The problem is stored in both languages.
func (s *Service) changeDomain(ctx context.Context, host string, decide func(now string) (status string, problem core.Text)) {
	if appID := s.saveDomain(ctx, host, decide); appID != "" {
		if app, err := s.st.App(ctx, appID); err == nil {
			s.tellNow(ctx, app, nil)
		}
	}
}

// saveDomain returns the app whose domain changed, or "".
func (s *Service) saveDomain(ctx context.Context, host string, decide func(string) (string, core.Text)) string {
	s.domainMu.Lock()
	defer s.domainMu.Unlock()
	var appID, oldStatus, oldText string
	err := s.st.DB.QueryRowContext(ctx, `SELECT app_id, status, last_error FROM domains WHERE host=?`, host).Scan(&appID, &oldStatus, &oldText)
	if err != nil {
		return "" // not one of ours, e.g. the panel's own name
	}
	status, problem := decide(oldStatus)
	text := ""
	if !problem.IsZero() {
		b, err := json.Marshal(problem)
		if err != nil {
			return ""
		}
		text = string(b)
	}
	if status == "" || (status == oldStatus && text == oldText) {
		return ""
	}
	if err := s.st.SetDomainStatus(ctx, host, status, text); err != nil {
		slog.Error("domain status not saved", "host", host, "err", err)
		return ""
	}
	return appID
}
