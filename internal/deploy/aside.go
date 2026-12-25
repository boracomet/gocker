package deploy

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const silentFor = 5 * time.Minute // Docker Desktop needs a while after a start or an update

// Aside names the server to which visitors of an app go without passing this machine, "" when there is none.
// all is false when some of its names lead here nevertheless.
func (s *Service) Aside(ctx context.Context, app core.App) (server string, all bool) {
	if !s.direct(app) {
		return "", false
	}
	ds, err := s.st.Domains(ctx, app.ID)
	paths, perr := s.st.Paths(ctx, app.ID)
	if err != nil || perr != nil {
		return "", false
	}
	ds = append(ds, slices.DeleteFunc(paths, func(d core.Domain) bool { return d.AppID != app.ID })...)
	straight := func(d core.Domain) bool { return s.goesAside(ctx, d) }
	if !slices.ContainsFunc(ds, straight) {
		return "", false
	}
	return s.serverName(app.ServerID), !slices.ContainsFunc(ds, func(d core.Domain) bool { return !straight(d) })
}

// goesAside tells whether visitors of a name or path go to a server. For a path that is up to the app with the name.
func (s *Service) goesAside(ctx context.Context, d core.Domain) bool {
	root, err := s.st.App(ctx, cmp.Or(d.Of, d.AppID))
	return err == nil && s.straight(root, d)
}

// Refuses tells whether a server turns everybody away from a name with this status, because its owner wants that: the
// app is guarded or closed for work. It is false for names whose visitors come here; there the panel has a pass.
func (s *Service) Refuses(ctx context.Context, host, path string, status int) bool {
	ds, err := s.st.Domains(ctx, "")
	paths, perr := s.st.Paths(ctx, "")
	if err != nil || perr != nil {
		return false
	}
	slices.SortStableFunc(paths, func(a, b core.Domain) int { return len(b.Path) - len(a.Path) })
	ds = append(paths, ds...) // the longest path wins, and the name itself comes last
	i := slices.IndexFunc(ds, func(d core.Domain) bool {
		return strings.EqualFold(d.Host, host) && (d.Path == "" || strings.HasPrefix(path+"/", d.Path+"/"))
	})
	if i < 0 {
		return false
	}
	app, err := s.st.App(ctx, ds[i].AppID)
	if err != nil || !s.goesAside(ctx, ds[i]) {
		return false
	}
	switch status {
	case 401, 403:
		all, err := s.st.Guards(ctx, app.ID)
		g := all[app.ID]
		return err == nil && (status == 401 && g.Lock != nil || status == 403 && (g.People != nil || len(g.From)+len(g.Blocked) > 0))
	case 503:
		all, err := s.st.Notices(ctx, app.ID)
		return err == nil && all[app.ID].On
	}
	return false
}

// silence of one machine: since when what runs the apps there does not answer, and whether people know.
type quiet struct {
	since time.Time
	told  bool
}

// tellSilence tells people once when the apps of a machine cannot be looked after, and once when that is over.
// Only the check calls it.
func (s *Service) tellSilence(ctx context.Context, apps []core.App, now time.Time) {
	why, names, silent := map[string]core.Text{}, map[string][]string{}, map[string]bool{}
	s.mu.Lock()
	for place := range s.down {
		silent[core.ServerOf(place)] = true
	}
	for _, a := range apps {
		if a.CurrentID == "" || a.Desired != core.StateRunning {
			continue
		}
		for _, server := range append([]string{a.ServerID}, a.Others()...) {
			if text := s.down[core.Place(a.Driver, server)]; !text.IsZero() {
				why[server], names[server] = text, append(names[server], a.Name)
			}
		}
	}
	s.mu.Unlock()
	for server, text := range why {
		q := s.quiets[server]
		if q == nil {
			q = &quiet{since: now}
			s.quiets[server] = q
		}
		if server != "" && s.o.Online != nil && !s.o.Online(server) {
			q.since = now // people hear that the server is away, and when it is back Docker needs a while to start
			continue
		}
		if q.told || now.Sub(q.since) < silentFor {
			continue
		}
		q.told = true
		s.tellMachine(ctx, core.Event{Kind: core.EventServerDown, Severity: core.SeverityCritical, Key: "engine@" + server,
			Title: core.Tf("Apps cannot be checked: %s", "Uygulamalar kontrol edilemiyor: %s", s.whereText(server)),
			Body:  core.Join("\n\n", text, core.Tf("Apps there: %s", "Oradaki uygulamalar: %s", strings.Join(names[server], ", ")))}, server)
	}
	for server, q := range s.quiets {
		if _, still := why[server]; still {
			continue
		}
		delete(s.quiets, server)
		if q.told && !silent[server] { // it may only be that no app is left there
			s.tellMachine(ctx, core.Event{Kind: core.EventServerUp, Severity: core.SeverityInfo, Key: "engine@" + server,
				Title: core.Tf("Apps can be checked again: %s", "Uygulamalar yeniden kontrol edilebiliyor: %s", s.whereText(server)),
				Body:  core.T("Gocker looks after them again.", "Gocker onlarla yeniden ilgileniyor.")}, server)
		}
	}
}

func (s *Service) tellMachine(ctx context.Context, e core.Event, server string) {
	slog.Warn(e.Title.EN, "server", server)
	if e.Link = "/apps"; server != "" {
		e.Link = "/servers"
	}
	if s.o.Notify != nil {
		s.o.Notify.Notify(ctx, e)
	}
}
