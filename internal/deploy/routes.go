package deploy

import (
	"context"
	"log/slog"

	"github.com/boracomet/gocker/internal/core"
)

// point sends an app's traffic to addr; "" shows visitors a friendly page instead.
func (s *Service) point(ctx context.Context, appID, addr string) {
	s.mu.Lock()
	l := s.laneLocked(appID)
	l.target = addr
	s.mu.Unlock()
	s.applyRoutes(ctx)
}

// applyRoutes hands the proxy the whole table. When the table cannot be read, the periodic check tries again.
func (s *Service) applyRoutes(ctx context.Context) {
	ctx = context.WithoutCancel(ctx)
	s.routeMu.Lock()
	defer s.routeMu.Unlock()
	routes, err := s.routes(ctx)
	s.routeStale = err != nil
	if err != nil {
		slog.Error("addresses not updated", "err", err)
		return
	}
	s.o.Router.Apply(routes)
}

func (s *Service) routes(ctx context.Context) ([]core.Route, error) {
	apps, err := s.st.Apps(ctx)
	if err != nil {
		return nil, err
	}
	domains, err := s.st.Domains(ctx, "")
	if err != nil {
		return nil, err
	}
	targets := s.snapshotTargets()
	at := make(map[string]int, len(apps))
	routes := make([]core.Route, 0, len(apps))
	for _, a := range apps {
		if !a.Web || a.Port == 0 {
			continue
		}
		at[a.ID] = len(routes)
		routes = append(routes, core.Route{
			AppID: a.ID, AppName: a.Name, Target: targets[a.ID], NoIndex: a.NoIndex,
			Hosts: []core.RouteHost{{Host: a.Slug + ".localhost"}},
		})
	}
	for _, d := range domains {
		if i, ok := at[d.AppID]; ok {
			routes[i].Hosts = append(routes[i].Hosts, core.RouteHost{Host: d.Host, HTTPS: d.HTTPS})
		}
	}
	redirects, err := s.redirects(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range redirects {
		routes = append(routes, core.Route{Hosts: []core.RouteHost{{Host: r.Host, HTTPS: r.HTTPS}}, Redirect: &core.Redirect{Target: r.Target, KeepPath: r.KeepPath, Permanent: r.Permanent}})
	}
	return routes, nil
}

// hostOf is the name a new version is asked for: some frameworks refuse names they do not know.
func (s *Service) hostOf(ctx context.Context, app core.App) string {
	if ds, err := s.st.Domains(ctx, app.ID); err == nil && len(ds) > 0 {
		return ds[0].Host
	}
	return app.Slug + ".localhost"
}
