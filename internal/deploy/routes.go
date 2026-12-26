package deploy

import (
	"cmp"
	"context"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// point sends an app's traffic to an instance; an empty one shows visitors a friendly page instead.
func (s *Service) point(ctx context.Context, appID string, to core.Instance) {
	s.mu.Lock()
	l := s.laneLocked(appID)
	l.target, l.ports, l.up = to.Addr, to.Ports, to.ID != ""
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
	if err := s.openGates(ctx); err != nil {
		s.routeStale = true
		slog.Error("open ports not updated", "err", err)
	}
	if s.o.Fronts != nil {
		s.o.Fronts.Apply(far)
	}
	s.bridge(ctx)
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
	paths, err := s.st.Paths(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	places, _, err := s.places(ctx)
	if err != nil {
		return nil, nil, err
	}
	trials, err := s.st.Trials(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	guards, err := s.st.Guards(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	guard := func(appID string) *core.Guard {
		if g, ok := guards[appID]; ok {
			return &g
		}
		return nil
	}
	notices, err := s.st.Notices(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	notice := func(appID string) *core.Notice {
		if n, ok := notices[appID]; ok {
			return &n
		}
		return nil
	}
	base, err := s.baseName(ctx)
	if err != nil {
		return nil, nil, err
	}
	targets := s.snapshotTargets()
	far := map[string][]core.Route{}
	farAt := map[string]int{} // place of an app in the table of its server
	owner := map[string]string{}
	parts, all := map[string]core.App{}, map[string]core.App{}
	at := make(map[string]int, len(apps))
	routes := make([]core.Route, 0, len(apps))
	for _, a := range apps {
		to := targets[a.ID]
		all[a.ID] = a
		if a.Driver == core.DriverCompose {
			parts[a.ID] = a
		}
		if !a.Web || a.Port == 0 {
			continue
		}
		at[a.ID] = len(routes)
		routes = append(routes, core.Route{
			AppID: a.ID, AppName: a.Name, Target: to.addr, NoIndex: a.NoIndex, Guard: guard(a.ID), Notice: notice(a.ID), Doze: s.mayDoze(a),
			Hosts: []core.RouteHost{{Host: a.Slug + ".localhost"}},
		})
		if all := to.everywhere(a); len(all) > 0 {
			routes[at[a.ID]].Target, routes[at[a.ID]].Also = all[0], all[1:]
		}
		if t, ok := trials[a.ID]; ok && t.Key != "" && a.ServerID == "" {
			routes[at[a.ID]].Trial = &core.Trial{Target: to.second, Version: t.DeploymentID, Live: a.CurrentID, Key: t.Key, Percent: t.Percent, From: t.From}
		}
		// A server that receives visitors itself also gets the names of an app on several machines, although they should
		// lead to this one: until their DNS records are changed, it answers with the copies that it has.
		if s.fronted(a) {
			owner[a.ID] = a.ServerID
			r := core.Route{AppID: a.ID, AppName: a.Name, NoIndex: a.NoIndex, Guard: guard(a.ID), Notice: notice(a.ID)}
			// Until the app was looked at, the database knows best: the server must not show it as stopped meanwhile.
			if id := places[a.ID].instanceID; len(id) >= 12 && a.Desired == core.StateRunning && (to.addr != "" || !to.seen) {
				name := id[:12] // a container answers to the start of its ID
				if a.Driver == core.DriverCompose {
					name = core.InsideName(a.ID, a.Compose.Service)
				}
				r.Inside = net.JoinHostPort(name, strconv.Itoa(a.Port))
			}
			for _, c := range to.copies {
				if len(c.ID) >= 12 {
					r.InsideAlso = append(r.InsideAlso, net.JoinHostPort(c.ID[:12], strconv.Itoa(a.Port)))
				}
			}
			if r.Inside == "" && len(r.InsideAlso) > 0 {
				r.Inside, r.InsideAlso = r.InsideAlso[0], r.InsideAlso[1:]
			}
			farAt[a.ID] = len(far[a.ServerID])
			far[a.ServerID] = append(far[a.ServerID], r)
		}
	}
	serverOf := map[string]string{}
	for _, d := range append(domains, paths...) {
		named := all[cmp.Or(d.Of, d.AppID)] // the app that has the name
		name := core.RouteHost{Host: d.Host, HTTPS: d.HTTPS, Tunnel: d.Via == core.ViaTunnel, Cert: s.certificateOf(base, named, d), Path: d.Path, Strip: d.Strip}
		server, onlyHere := owner[d.AppID], false
		if d.Path != "" {
			at, why := s.arrives(named, all[d.AppID], d)
			if !why.IsZero() {
				continue // the panel says so at the address
			}
			server, onlyHere = at, at == ""
		}
		if a, ok := parts[d.AppID]; ok && d.Service != "" {
			key, to := net.JoinHostPort(d.Service, strconv.Itoa(d.Port)), targets[a.ID]
			r := core.Route{AppID: a.ID, AppName: a.Name, NoIndex: a.NoIndex, Guard: guard(a.ID), Notice: notice(a.ID), Doze: s.mayDoze(a), Hosts: []core.RouteHost{name}}
			if onlyHere || !s.straight(a, d) {
				r.Target = to.ports[key]
				routes = append(routes, r)
				continue
			}
			if a.CurrentID != "" && a.Desired == core.StateRunning && (to.ports[key] != "" || !to.seen) {
				r.Inside = net.JoinHostPort(core.InsideName(a.ID, d.Service), strconv.Itoa(d.Port))
			}
			serverOf[d.Host] = a.ServerID
			far[a.ServerID] = append(far[a.ServerID], r)
			continue
		}
		if server != "" && !name.Tunnel && !core.IsStar(d.Host) {
			r := &far[server][farAt[d.AppID]]
			r.Hosts = append(r.Hosts, name)
			if s.direct(all[d.AppID]) {
				serverOf[d.Host] = server
				continue
			}
		}
		if i, ok := at[d.AppID]; ok {
			routes[i].Hosts = append(routes[i].Hosts, name)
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
	if ds, err := s.st.Domains(ctx, app.ID); err == nil {
		star := ""
		for _, d := range ds {
			if d.Service == "" && !core.IsStar(d.Host) {
				return d.Host
			}
			if rest, ok := strings.CutPrefix(d.Host, "*."); ok && d.Service == "" && star == "" {
				star = "www." + rest
			}
		}
		if star != "" {
			return star
		}
	}
	if ds, err := s.st.Paths(ctx, app.ID); err == nil {
		for _, d := range ds {
			if d.AppID == app.ID && d.Service == "" && !core.IsStar(d.Host) {
				return d.Host
			}
		}
	}
	return app.Slug + ".localhost"
}
