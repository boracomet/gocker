package deploy

import (
	"context"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"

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

// Reroute tells everybody who receives visitors where they go from now on.
func (s *Service) Reroute(ctx context.Context) { s.applyRoutes(ctx) }

// applyRoutes hands the proxy the whole table. When the table cannot be read, the periodic check tries again.
func (s *Service) applyRoutes(ctx context.Context) {
	ctx = context.WithoutCancel(ctx)
	s.routeMu.Lock()
	defer s.routeMu.Unlock()
	routes, far, err := s.routes(ctx)
	s.routeStale = err != nil
	if err != nil {
		slog.Error("addresses not updated", "err", err)
		return
	}
	s.o.Router.Apply(routes)
	if s.o.Fronts != nil {
		s.o.Fronts.Apply(far)
	}
}

// routes returns the table of this machine, and those of the servers that receive their visitors themselves.
func (s *Service) routes(ctx context.Context) ([]core.Route, map[string][]core.Route, error) {
	apps, err := s.st.Apps(ctx)
	if err != nil {
		return nil, nil, err
	}
	domains, err := s.st.Domains(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	places, err := s.places(ctx)
	if err != nil {
		return nil, nil, err
	}
	targets, seen := s.snapshotTargets()
	far := map[string][]core.Route{}
	farAt := map[string]int{} // place of an app in the table of its server
	owner := map[string]string{}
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
		if s.direct(a) {
			owner[a.ID] = a.ServerID
			r := core.Route{AppID: a.ID, AppName: a.Name, NoIndex: a.NoIndex}
			// Until the app was looked at, the database knows best: the server must not show it as stopped meanwhile.
			if id := places[a.CurrentID].instanceID; len(id) >= 12 && a.Desired == core.StateRunning && (targets[a.ID] != "" || !seen[a.ID]) {
				r.Inside = net.JoinHostPort(id[:12], strconv.Itoa(a.Port)) // a container answers to the start of its ID
			}
			farAt[a.ID] = len(far[a.ServerID])
			far[a.ServerID] = append(far[a.ServerID], r)
		}
	}
	serverOf := map[string]string{}
	for _, d := range domains {
		if server := owner[d.AppID]; server != "" {
			serverOf[d.Host] = server
			r := &far[server][farAt[d.AppID]]
			r.Hosts = append(r.Hosts, core.RouteHost{Host: d.Host, HTTPS: d.HTTPS})
			continue
		}
		if i, ok := at[d.AppID]; ok {
			routes[i].Hosts = append(routes[i].Hosts, core.RouteHost{Host: d.Host, HTTPS: d.HTTPS})
		}
	}
	redirects, err := s.redirects(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, r := range redirects {
		route := core.Route{Hosts: []core.RouteHost{{Host: r.Host, HTTPS: r.HTTPS}}, Redirect: &core.Redirect{Target: r.Target, KeepPath: r.KeepPath, Permanent: r.Permanent}}
		if u, err := url.Parse(r.Target); err == nil {
			if server := serverOf[strings.ToLower(u.Hostname())]; server != "" { // it belongs where the app it leads to is
				far[server] = append(far[server], route)
				continue
			}
		}
		routes = append(routes, route)
	}
	return routes, far, nil
}

// hostOf is the name a new version is asked for: some frameworks refuse names they do not know.
func (s *Service) hostOf(ctx context.Context, app core.App) string {
	if ds, err := s.st.Domains(ctx, app.ID); err == nil && len(ds) > 0 {
		return ds[0].Host
	}
	return app.Slug + ".localhost"
}
