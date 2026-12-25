package deploy

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// Namer makes names lead to this machine. The real one is in cmd/gocker: Cloudflare and the accounts at other companies
// that look after domains.
type Namer interface {
	Zones() []string    // the domains it can do that for
	Everyone() []string // those of them that people who are not administrators may use for their apps
	Tunnels() []string  // those of them that a permanent tunnel can serve
	Lead(ctx context.Context, host string, ips []string, replace bool) error
	Through(ctx context.Context, host string, replace bool) error // the permanent tunnel
	Forget(ctx context.Context, host string) error
	Tunnel(host string) (open bool, problem core.Text)
	Wake()
}

var errNoNames = &core.Error{Status: http.StatusForbidden, Code: "no_domains", Message: core.T(
	"No domain is connected that you may use for your apps. An administrator does that under Settings → Domains.",
	"Uygulamalarınız için kullanabileceğiniz bağlı bir alan adı yok. Bunu bir yönetici Ayarlar → Alan adları bölümünden yapar.")}

var errNotShared = &core.Error{Status: http.StatusForbidden, Code: "domain_not_shared", Field: "host", Message: core.T(
	"You may not use this domain for your apps yet. An administrator can allow it under Settings → Domains.",
	"Bu alan adını uygulamalarınız için henüz kullanamazsınız. Bir yönetici buna Ayarlar → Alan adları bölümünden izin verebilir.")}

// errLeadsAway is what a Namer says about a name with a record that somebody else made. Only its code counts here.
var errLeadsAway = &core.Error{Code: "record_exists"}

var errLeadsElsewhere = &core.Error{Status: http.StatusForbidden, Code: "record_not_yours", Field: "host", Message: core.T(
	"This name already leads somewhere else. Only people who may change the panel’s settings can replace that. Ask an administrator, or choose another name.",
	"Bu ad zaten başka bir yere götürüyor. Bunu yalnızca panelin ayarlarını değiştirebilenler değiştirebilir. Bir yöneticiye sorun ya da başka bir ad seçin.")}

// zones are the domains a person may use without going to the domain provider. It is empty for everybody else.
func (s *Service) zones(p *core.Principal) []string {
	switch {
	case s.o.Names == nil:
		return []string{}
	case p.Can(core.CapSettings):
		return s.o.Names.Zones()
	}
	return append([]string{}, s.o.Names.Everyone()...)
}

// tunnels are those of the zones that a permanent tunnel can serve.
func (s *Service) tunnels(zones []string) []string {
	out := []string{}
	if len(zones) > 0 {
		all := s.o.Names.Tunnels()
		out = append(out, slices.DeleteFunc(slices.Clone(zones), func(z string) bool { return !slices.Contains(all, z) })...)
	}
	return out
}

func (s *Service) mayLead(p *core.Principal, via, host string) error {
	switch via {
	case "":
		return nil
	case core.ViaRecord, core.ViaTunnel:
		mine := s.zones(p)
		if len(mine) == 0 {
			return errNoNames
		}
		host, err := cleanName(host)
		if err != nil {
			return err
		}
		switch zone := core.DomainOf(host, s.o.Names.Zones()); {
		case zone == "":
			return core.ErrNoDomain
		case !slices.Contains(mine, zone):
			return errNotShared
		case via == core.ViaTunnel && len(s.tunnels([]string{zone})) == 0:
			return core.ErrNoTunnel
		}
		return nil
	}
	return core.Bad("via", "bad_choice", core.T("Please choose one of the options.", "Lütfen seçeneklerden birini seçin."))
}

// lead makes a name lead to its app. Doing it again changes nothing.
func (s *Service) lead(ctx context.Context, app core.App, d core.Domain, replace bool) error {
	if s.o.Names == nil {
		return errNoNames
	}
	if d.Via == core.ViaTunnel {
		return s.o.Names.Through(ctx, d.Host, replace)
	}
	return s.o.Names.Lead(ctx, d.Host, s.recordIPs(ctx, app, s.straight(app, d)), replace)
}

// recordIPs is what a DNS record for an app should say, nothing when the machine has no lasting address. straight: the
// visitors arrive on the server of the app.
func (s *Service) recordIPs(ctx context.Context, app core.App, straight bool) []string {
	switch {
	case straight:
		return s.o.Fronts.Addresses(app.ServerID)
	case s.o.RecordIPs != nil:
		return s.o.RecordIPs(ctx)
	}
	return nil
}

// leadAgain follows an app that moved to a machine with another address.
func (s *Service) leadAgain(app core.App) {
	s.spawn(func() {
		ctx, cancel := context.WithTimeout(s.base, 2*time.Minute)
		defer cancel()
		names, err := s.st.Domains(ctx, app.ID)
		if err != nil {
			return
		}
		for _, d := range names {
			if d.Via != core.ViaRecord {
				continue
			}
			if err := s.lead(ctx, app, d, false); err != nil {
				slog.Warn("a name still leads to the old machine", "host", d.Host, "err", err)
				continue
			}
			s.awaitLock(app, d)
		}
	})
}

// LeadHere makes the names of an app lead to this machine that Gocker looks after. The app came here with the panel.
func (s *Service) LeadHere(app core.App) { s.leadAgain(app) }

// leadNoLonger removes what we made for names that are gone. When that fails, accounts at other companies try again by
// themselves; at Cloudflare the record stays.
func (s *Service) leadNoLonger(gone []core.Domain) {
	if s.o.Names == nil {
		return
	}
	s.spawn(func() {
		ctx, cancel := context.WithTimeout(s.base, time.Minute)
		defer cancel()
		for _, d := range gone {
			if d.Via == "" {
				continue
			}
			if err := s.o.Names.Forget(ctx, d.Host); err != nil {
				slog.Warn("a DNS record stays although its app is gone", "host", d.Host, "err", err)
			}
			s.leadBack(ctx, d.Host)
		}
		s.o.Names.Wake()
	})
}

// leadBack makes the record of a name again that an app got while the one from before was being removed.
func (s *Service) leadBack(ctx context.Context, host string) {
	names, err := s.st.Domains(ctx, "")
	i := slices.IndexFunc(names, func(d core.Domain) bool { return d.Host == host && d.Via != "" })
	if err != nil || i < 0 {
		return
	}
	app, err := s.st.App(ctx, names[i].AppID)
	if err == nil {
		err = s.lead(ctx, app, names[i], false)
	}
	if err != nil {
		slog.Warn("a name that came back may lead nowhere", "host", host, "err", err)
	}
}

func (s *Service) tunnelResult(d core.Domain) dnsResult {
	open, problem := s.o.Names.Tunnel(d.Host)
	r := dnsResult{OK: open, Message: problem, Found: []string{}, Expected: []string{}}
	switch {
	case open:
		r.Message = core.T("The permanent tunnel is open and this name leads through it.", "Kalıcı tünel açık ve bu ad onun üzerinden geliyor.")
	case problem.IsZero():
		r.Message = core.T("The permanent tunnel is being opened. This takes up to a minute.", "Kalıcı tünel açılıyor. Bu bir dakikayı bulabilir.")
	}
	return r
}

// TunnelsChanged is called when a permanent tunnel came up or went down.
func (s *Service) TunnelsChanged() {
	if s.o.Names == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.base), 10*time.Second)
	defer cancel()
	names, err := s.st.Domains(ctx, "")
	if err != nil {
		slog.Warn("the state of tunnels was not saved", "err", err)
		return
	}
	for _, d := range names {
		if d.Via != core.ViaTunnel {
			continue
		}
		switch open, problem := s.o.Names.Tunnel(d.Host); {
		case open:
			s.setDomain(ctx, d.Host, domainActive, core.Text{})
		case problem.IsZero():
			s.setDomain(ctx, d.Host, domainPending, core.Text{})
		default:
			s.setDomain(ctx, d.Host, domainError, problem)
		}
	}
}
