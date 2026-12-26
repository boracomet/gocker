package deploy

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// Containers find each other by their short names, but only on one machine. Where an app names another one that runs
// somewhere else, core.Bridges makes the name work there too.

var textNoBridge = core.T(
	"This app names another one that runs on another machine, and the way there could not be made. It may not reach it.",
	"Bu uygulama başka makinede çalışan birinin adını kullanıyor ama oraya giden yol kurulamadı. Ona ulaşamayabilir.")

// names tells whether what an app starts with leads to the app with this slug.
func names(spec core.InstanceSpec, slug string) bool {
	if slices.ContainsFunc(spec.Env, func(v core.EnvVar) bool { return core.LeadsTo(v.Value, slug) }) {
		return true
	}
	return slices.ContainsFunc(spec.Files, func(f core.ConfigFile) bool {
		if !strings.Contains(f.Content, slug) {
			return false
		}
		words := strings.FieldsFunc(f.Content, func(r rune) bool { return strings.ContainsRune(" \t\r\n\"'`=;<>(){}[]|", r) })
		return slices.ContainsFunc(words, func(w string) bool { return core.LeadsTo(w, slug) })
	})
}

// runsOn tells whether containers on that machine find the app by themselves.
func runsOn(app core.App, server string) bool {
	return app.ServerID == server || slices.Contains(app.Others(), server)
}

// bridges lists those that what is about to start on a server needs. None leads into or out of a project that is kept
// apart.
func bridges(spec core.InstanceSpec, server string, apps []core.App) []core.Bridge {
	var out []core.Bridge
	if spec.Apart || spec.App.Driver == core.DriverProcess {
		return nil
	}
	for _, a := range apps {
		if a.ID != spec.App.ID && a.Room == spec.App.Room && a.Port != 0 && a.Driver != core.DriverProcess && !runsOn(a, server) && names(spec, a.Slug) {
			out = append(out, core.Bridge{Server: server, Room: a.Room, AppID: a.ID, Slug: a.Slug, Port: a.Port})
		}
	}
	return out
}

// spread tells whether the apps run on more than one machine. Otherwise there is nothing to bridge.
func spread(apps []core.App) bool {
	return slices.ContainsFunc(apps, func(a core.App) bool { return a.ServerID != apps[0].ServerID || len(a.Others()) > 0 })
}

// cross makes sure that an app reaches those it names, before it starts. When that fails it starts all the same: it may
// not need them, and its own log says best what it misses.
func (s *Service) cross(ctx context.Context, drv core.Driver, spec core.InstanceSpec, log io.Writer) {
	if s.o.Bridges == nil {
		return
	}
	apps, err := s.st.Apps(ctx)
	if err == nil && spread(apps) {
		server := s.serverOf(drv)
		if need := bridges(spec, server, apps); len(need) > 0 {
			err = s.o.Bridges.Cross(ctx, server, need)
		}
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn("no way to an app on another machine", "app", spec.App.ID, "err", err)
		if l, ok := log.(*deployLog); ok && l != nil {
			l.Say(textNoBridge)
		}
	}
}

// serverOf returns the machine of a driver.
func (s *Service) serverOf(drv core.Driver) string {
	for place, d := range s.o.Drivers.All() {
		if d == drv {
			return core.ServerOf(place)
		}
	}
	return ""
}

// bridge says which bridges all running apps need.
func (s *Service) bridge(ctx context.Context) {
	if s.o.Bridges == nil {
		return
	}
	apps, err := s.st.Apps(ctx)
	if err != nil {
		slog.Error("bridges between machines not looked up", "err", err)
		return
	}
	all := map[core.Bridge]bool{}
	if !spread(apps) {
		apps = nil
	}
	for _, a := range apps {
		if a.CurrentID == "" || a.Desired != core.StateRunning || a.Driver == core.DriverProcess {
			continue
		}
		env, err := s.st.StartEnv(ctx, a)
		var spec core.InstanceSpec
		if err == nil {
			spec, err = s.complete(ctx, core.InstanceSpec{App: a, DeploymentID: a.CurrentID, Env: env})
		}
		if err != nil { // better none taken away than one too many
			slog.Error("bridges between machines not looked up", "app", a.ID, "err", err)
			return
		}
		for _, server := range append([]string{a.ServerID}, a.Others()...) {
			for _, b := range bridges(spec, server, apps) {
				all[b] = true
			}
		}
	}
	s.o.Bridges.Bridge(slices.Collect(maps.Keys(all)))
}

// Where tells at which address of this machine an app answers, "" when it does not. One of its copies is taken by chance.
func (s *Service) Where(appID string) string {
	app, err := s.st.App(s.base, appID)
	if err != nil || app.Desired != core.StateRunning {
		return ""
	}
	at := s.snapshotTargets()[appID].everywhere(app)
	if len(at) == 0 {
		return ""
	}
	return at[rand.N(len(at))]
}
