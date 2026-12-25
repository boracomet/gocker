package deploy

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// SettingAddress is the settings key of the name under which every new app gets its address.
const SettingAddress = "apps.address"

// baseName is that name. With apps.example.com the app blog opens at blog.apps.example.com.
type baseName struct {
	Host string `json:"host"` // "" while apps get no address by themselves
	Via  string `json:"via"`  // as for a Domain; "" when somebody made a DNS record for *.Host that leads here
}

func (s *Service) baseName(ctx context.Context) (b baseName, err error) {
	_, err = s.st.Setting(ctx, SettingAddress, &b)
	return b, err
}

// certificateOf names the certificate a name shares with its neighbours, "" when it needs one of its own. One for
// all of them spares the few that the authority gives out per week, and no public list shows how the apps are called.
func (s *Service) certificateOf(b baseName, app core.App, d core.Domain) string {
	star := core.StarOf(d.Host)
	if b.Host == "" || star != "*."+b.Host || !d.HTTPS || d.Via == core.ViaTunnel || s.straight(app, d) || !s.provable(star) {
		return ""
	}
	return star
}

// sharing lists the names that use a certificate: its own, and those that share it.
func (s *Service) sharing(ctx context.Context, host string) []string {
	out := []string{host}
	b, err := s.baseName(ctx)
	if err != nil || host != "*."+b.Host {
		return out
	}
	apps, err := s.st.Apps(ctx)
	if err != nil {
		return out
	}
	names, err := s.st.Domains(ctx, "")
	if err != nil {
		return out
	}
	for _, d := range names {
		if i := slices.IndexFunc(apps, func(a core.App) bool { return a.ID == d.AppID }); i >= 0 && s.certificateOf(b, apps[i], d) == host {
			out = append(out, d.Host)
		}
	}
	return out
}

// awaitShared watches a name whose certificate is there already: nothing else would tell when visitors get here.
func (s *Service) awaitShared(app core.App, d core.Domain) {
	b, err := s.baseName(s.base)
	if err != nil {
		return
	}
	star := s.certificateOf(b, app, d)
	if star == "" {
		return
	}
	for _, wait := range []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute} {
		if now, err := s.domain(s.base, app, d.ID); err != nil || now.Status == domainActive {
			return
		}
		select {
		case <-time.After(wait):
		case <-s.base.Done():
			return
		}
		s.noteDNS(s.base, app, d.ID, s.checkDNSOf(s.base, app, d))
	}
}

// certified tells whether a certificate is there and works.
func (s *Service) certified(host string) bool {
	return host != "" && slices.ContainsFunc(s.proxyStatus().Certificates, func(c Certificate) bool { return c.Host == host && c.ExpiresAt > core.Now() })
}

// unreached tells that the name for new apps leads here, but visitors of this app go straight to its server.
func (s *Service) unreached(b baseName, app core.App) bool {
	return b.Host != "" && b.Via == "" && s.direct(app)
}

// welcome gives a new app its address. The app works without one, so a problem only goes to the log.
func (s *Service) welcome(ctx context.Context, p *core.Principal, app core.App) (host string) {
	b, err := s.baseName(ctx)
	if err != nil || b.Host == "" || !app.Web || app.Port == 0 || s.unreached(b, app) {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	d := core.Domain{Host: app.Slug + "." + b.Host, Via: b.Via, HTTPS: b.Via == core.ViaTunnel || s.direct(app) || s.proxyStatus().secure()}
	if d, err = s.give(ctx, p, app, d, false); err != nil {
		slog.Warn("a new app got no address", "app", app.Name, "host", d.Host, "err", err)
		return ""
	}
	return d.Host
}

func (s *Service) getAddress(c *gin.Context) {
	b, err := s.baseName(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"host": b.Host, "via": b.Via, "zones": s.zones(httpx.User(c))})
}

func (s *Service) putAddress(c *gin.Context) {
	var b struct {
		baseName
		Existing bool `json:"existing"` // apps without an address get one too
	}
	if !httpx.Bind(c, &b) {
		return
	}
	ctx, p := c.Request.Context(), httpx.User(c)
	if err := s.checkBase(&b.baseName); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := s.st.SetSetting(ctx, SettingAddress, b.baseName); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "address.update", "settings", SettingAddress, map[string]any{"host": b.Host, "via": b.Via})
	s.applyRoutes(ctx) // names under it share a certificate from now on, or no longer
	added, left, out := []string{}, []string{}, gin.H{"host": b.Host, "via": b.Via}
	if b.Host != "" && b.Existing {
		var err error
		if added, left, err = s.welcomeAll(ctx, p, b.baseName); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	out["left"] = left
	if out["added"] = added; b.Host != "" && b.Via == "" {
		out["check"] = s.checkDNSOf(ctx, core.App{}, core.Domain{Host: "*." + b.Host})
	}
	httpx.OK(c, out)
}

func (s *Service) checkBase(b *baseName) error {
	b.Host = strings.TrimPrefix(strings.TrimSpace(b.Host), "*.") // as it stands in the DNS record
	if b.Host == "" {
		b.Via = ""
		return nil
	}
	host, err := cleanHost(b.Host)
	if err != nil {
		return err
	}
	b.Host = host
	switch b.Via {
	case "":
		return nil
	case core.ViaRecord, core.ViaTunnel:
	default:
		return core.Bad("via", "bad_choice", core.T("Please choose one of the options.", "Lütfen seçeneklerden birini seçin."))
	}
	if !s.provable(host) {
		return core.Bad("host", "not_at_cloudflare", core.T("This name belongs to no domain of the connected Cloudflare account.", "Bu ad, bağlı Cloudflare hesabındaki hiçbir alan adına ait değil."))
	}
	if b.Via == core.ViaTunnel && !slices.Contains(s.o.Names.Zones(), host) {
		return core.Bad("host", "tunnel_one_level", core.T(
			"Through the tunnel the free certificate of Cloudflare only covers names directly under your domain. Take the domain itself, such as example.com.",
			"Tünelde Cloudflare’in ücretsiz sertifikası yalnızca alan adınızın hemen altındaki adları kapsar. example.com gibi alan adının kendisini yazın."))
	}
	return nil
}

// welcomeAll gives an address to every app that people could visit but that has no name yet. left are the apps that cannot
// have one, because their visitors go straight to a server.
func (s *Service) welcomeAll(ctx context.Context, p *core.Principal, b baseName) (added, left []string, err error) {
	added, left = []string{}, []string{}
	apps, err := s.st.Apps(ctx)
	if err != nil {
		return added, left, err
	}
	names, err := s.st.Domains(ctx, "")
	if err != nil {
		return added, left, err
	}
	for _, app := range apps {
		if p.LevelOn(app) < core.LevelManage || slices.ContainsFunc(names, func(d core.Domain) bool { return d.AppID == app.ID }) {
			continue
		}
		if host := s.welcome(ctx, p, app); host != "" {
			added = append(added, host)
		} else if app.Web && s.unreached(b, app) {
			left = append(left, app.Name)
		}
	}
	return added, left, nil
}
