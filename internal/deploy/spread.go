package deploy

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// An app that keeps no data of its own can run on several machines. One of them is its home: there its versions are
// made and kept, and there runs the instance everything else works with. The others get a copy of each version. All
// visitors come through the panel's machine, which shares them out and leaves a machine out that does not answer.

const (
	maxMachines = 20        // that one app runs on
	imageTime   = time.Hour // to bring one version to another machine
	roamTime    = 10 * time.Minute
)

var (
	errSpreadPages = core.Bad("alsoOn", "copies_not_possible", core.T(
		"Only an app that visitors open can run on several machines.", "Yalnızca ziyaretçilerin açtığı bir uygulama birkaç makinede çalışabilir."))
	errSpreadCompose = core.Bad("alsoOn", "copies_not_possible", core.T(
		"An app with several containers can only run on one machine.", "Birkaç konteynerli bir uygulama yalnızca bir makinede çalışabilir."))
	errSpreadData = core.Bad("alsoOn", "copies_not_possible", core.T(
		"This app stores data in its own folders. On another machine it would have other data, so it can only run on one.",
		"Bu uygulama kendi klasörlerinde veri saklıyor. Başka bir makinede verisi başka olurdu, bu yüzden yalnızca birinde çalışabilir."))
	errSpreadMany   = core.Bad("alsoOn", "bad_machines", core.Tf("Choose up to %d machines.", "En çok %d makine seçin.", maxMachines))
	errSpreadSame   = core.Bad("alsoOn", "same_machine", core.T("Two of these addresses lead to the same machine.", "Bu adreslerin ikisi aynı makineye çıkıyor."))
	errSpreadServer = core.Bad("alsoOn", "no_server", errNoServer.Message)
	errSpreadRight  = core.Bad("alsoOn", "not_allowed", core.T(
		"You may change this app, but not put apps on machines. Ask somebody who may create apps.",
		"Bu uygulamayı değiştirebilirsiniz, ama makinelere uygulama koyamazsınız. Uygulama oluşturabilen birinden isteyin."))
	errOtherKind = core.Bad("alsoOn", "other_processor", core.T(
		"The processor of this machine is of another kind than that of the app's own machine, so the same version cannot run on both.",
		"Bu makinenin işlemcisi, uygulamanın kendi makinesininkinden farklı türde. Aynı sürüm ikisinde birden çalışamaz."))
)

// alsoOn is the form in which the machines are stored.
func alsoOn(servers []string) core.Tags {
	var out []string
	for _, id := range servers {
		if id == "" {
			id = core.OnPanel
		}
		if id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return core.Tags(strings.Join(out, ","))
}

// checkSpread looks at the machines that somebody added to an app.
func (s *Service) checkSpread(ctx context.Context, p *core.Principal, old core.App, app *core.App) error {
	others := app.Others()
	app.AlsoOn = alsoOn(others)
	added := slices.DeleteFunc(slices.Clone(others), func(id string) bool { return slices.Contains(old.Others(), id) })
	if len(added) == 0 {
		return nil
	}
	switch {
	case !p.Can(core.CapAppsCreate):
		return errSpreadRight
	case len(others) >= maxMachines:
		return errSpreadMany
	case app.Driver == core.DriverProcess:
		return errOnlyContainers
	case app.Driver == core.DriverCompose:
		return errSpreadCompose
	}
	seen := map[string]bool{}
	kind := ""
	for i, id := range append([]string{app.ServerID}, others...) {
		if s.o.Drivers.Get(core.Place(app.Driver, id)) == nil {
			return errSpreadServer
		}
		if i > 0 && !slices.Contains(added, id) {
			continue
		}
		drv, err := s.driver(ctx, core.Place(app.Driver, id))
		if err != nil {
			var e *core.Error
			if errors.As(err, &e) {
				return core.Unavailable(e.Code, core.Join(": ", s.whereText(id), e.Message)).With(err)
			}
			return err
		}
		m, ok := drv.(mover)
		if !ok {
			return errOnlyContainers
		}
		is, err := m.Machine(ctx)
		if err != nil {
			return err
		}
		if is.ID != "" && seen[is.ID] {
			return errSpreadSame
		}
		seen[is.ID] = true
		if kind == "" {
			kind = is.Platform
		} else if kind != is.Platform && app.HasCode() {
			return errOtherKind
		}
	}
	return nil
}

// bringImage sees to it that a version of an app is on the machine where a copy of it should start.
func (s *Service) bringImage(ctx context.Context, app core.App, artifact string, home, there core.Driver, log io.Writer) error {
	dst, ok := there.(mover)
	if !ok {
		return errOnlyContainers
	}
	if has, err := dst.HasImage(ctx, artifact); err != nil || has {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, imageTime)
	defer cancel()
	if !app.HasCode() {
		_, err := there.Pull(ctx, artifact, log)
		if err == nil {
			if has, herr := dst.HasImage(ctx, artifact); herr != nil || has {
				return herr
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	src, ok := home.(mover)
	if !ok {
		return errOnlyContainers
	}
	from, err := src.Machine(ctx)
	if err != nil {
		return err
	}
	to, err := dst.Machine(ctx)
	if err != nil {
		return err
	}
	if from.Platform != to.Platform {
		return errOtherKind
	}
	return copyImage(ctx, src, dst, artifact)
}

// send brings a new version to the other machines of its app, while the one before it still answers everywhere.
func (r *rollout) send(ctx context.Context) {
	app := r.app
	app.CurrentID, app.Desired, app.ServerID = r.d.ID, core.StateRunning, r.d.ServerID
	if r.data || r.d.Trial || onEach(app) == 0 {
		return
	}
	for _, server := range app.Others() {
		where := r.s.whereText(server)
		r.say(join(core.T("Copying it to:", "Kopyalandığı makine:"), where))
		drv, err := r.s.driver(ctx, core.Place(app.Driver, server))
		if err == nil {
			err = r.s.bringImage(ctx, app, r.d.Artifact, r.drv, drv, r.log)
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Warn("version not brought to another machine", "app", app.ID, "server", server, "err", err)
			r.say(core.Join(": ", where, messageOf(err)))
			r.say(core.T("The version goes online on the other machines, and we try this one again later.",
				"Sürüm öteki makinelerde yayına giriyor, bu makine sonra yeniden denenecek."))
			continue
		}
		r.sent = append(r.sent, server)
	}
}

// copiesOn returns what a lane knows about the copies on one machine. Service.mu must be held.
func (l *lane) copiesOn(app core.App, server string) *copies {
	if server == app.ServerID {
		return &l.copies
	}
	c := l.away[server]
	if c == nil {
		c = &copies{}
		if l.away == nil {
			l.away = map[string]*copies{}
		}
		l.away[server] = c
	}
	return c
}

// awayNow returns the copies on other machines, by server. Service.mu must be held.
func (l *lane) awayNow() map[string][]core.Instance {
	out := map[string][]core.Instance{}
	for server, c := range l.away {
		if len(c.run) > 0 {
			out[server] = c.run // never changed, only replaced
		}
	}
	return out
}

// setAway puts others in the place of all copies on other machines, and returns those that were there.
func (s *Service) setAway(appID string, run map[string][]core.Instance) (old map[string][]core.Instance) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.laneLocked(appID)
	old = l.awayNow()
	for _, c := range l.away { // the entries stay: the periodic check asks those machines once more
		c.run, c.next, c.pause = nil, time.Time{}, 0
	}
	for server, list := range run {
		c := l.away[server]
		if c == nil {
			c = &copies{}
			if l.away == nil {
				l.away = map[string]*copies{}
			}
			l.away[server] = c
		}
		c.run = list
	}
	return old
}

// retireAway ends copies on other machines after their last requests.
func (s *Service) retireAway(app core.App, away map[string][]core.Instance) {
	for server, list := range away {
		if drv := s.o.Drivers.Get(core.Place(app.Driver, server)); drv != nil {
			for _, in := range list {
				s.retire(drv, in.ID)
			}
		}
	}
}

// endAway ends them at once, because the app was stopped.
func (s *Service) endAway(ctx context.Context, app core.App, away map[string][]core.Instance) {
	var all sync.WaitGroup
	for server, list := range away {
		if drv := s.o.Drivers.Get(core.Place(app.Driver, server)); drv != nil {
			all.Go(func() { s.endCopies(ctx, drv, list) })
		}
	}
	all.Wait()
}

// bringSoon gets a version to another machine in the background. The app is not kept busy with it, and the next look
// starts what is missing there.
func (s *Service) bringSoon(app core.App, artifact string, t team) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.laneLocked(app.ID).copiesOn(app, t.server)
	if c.coming || s.closed {
		return
	}
	c.coming = true
	s.wg.Go(func() {
		var err error
		select {
		case s.hauls <- struct{}{}:
			err = s.bringImage(s.base, app, artifact, s.o.Drivers.Get(app.Place()), t.drv, io.Discard)
			<-s.hauls
		case <-s.base.Done():
			err = s.base.Err()
		}
		s.mu.Lock()
		c.coming = false
		if err == nil {
			c.next, c.pause = time.Time{}, 0
		}
		s.mu.Unlock()
		if err == nil {
			s.checkSoon()
		} else if s.base.Err() == nil {
			slog.Warn("version not brought to another machine, trying again later", "app", app.ID, "server", t.server, "err", err)
		}
	})
}

// placed is an instance and the machine it runs on.
type placed struct {
	core.Instance
	server string
}

// besides lists the copies of an app that can be reached, in the order in which people see them.
func (s *Service) besides(app core.App) []placed {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.lanes[app.ID]
	if l == nil {
		return nil
	}
	var out []placed
	for _, in := range l.copies.run {
		out = append(out, placed{in, app.ServerID})
	}
	for _, server := range app.Others() {
		if c := l.away[server]; c != nil && s.down[core.Place(app.Driver, server)].IsZero() {
			for _, in := range c.run {
				out = append(out, placed{in, server})
			}
		}
	}
	return out
}

// seenOn is what one machine said about an app.
type seenOn struct {
	drv   core.Driver
	found []core.Instance
}

// awayRepair is what the copies of an app need on one other machine.
type awayRepair struct {
	team
	leftovers []string
	surplus   []string
	gone      bool // nothing of the app should be there any more
}

func (a awayRepair) needed() bool {
	return len(a.leftovers) > 0 || len(a.surplus) > 0 || a.missing > 0 || a.gone
}

// compareAway does what compare does for the instances of an app on other machines. home are those on its own, nil when
// that did not answer: then nobody can tell whether an instance there is the same one, seen through another address.
func (s *Service) compareAway(l *lane, app core.App, version string, home map[string]bool, away map[string]seenOn) (all []awayRepair, changed bool) {
	others := app.Others()
	delete(l.away, app.ServerID) // it moved there
	for _, server := range slices.Sorted(maps.Keys(away)) {
		here := away[server]
		listed := slices.Contains(others, server)
		known := l.away[server]
		if known == nil && !listed && len(here.found) == 0 {
			continue
		}
		var theirs []core.Instance
		same := false
		for _, in := range here.found {
			same = same || home[in.ID]
			if !s.draining[in.ID] {
				theirs = append(theirs, in)
			}
		}
		if same {
			continue
		}
		c := l.copiesOn(app, server)
		want := 0
		if listed {
			want = onEach(app)
		}
		rest, surplus, missing, moved := c.sortOut(s.now(), s.tm.steady, want, version, theirs)
		changed = changed || moved
		a := awayRepair{team: team{server, here.drv, missing}, surplus: surplus}
		if home != nil {
			for _, in := range rest {
				a.leftovers = append(a.leftovers, in.ID)
			}
		}
		if !listed && len(here.found) == 0 {
			delete(l.away, server)
			a.gone = true
		}
		if a.needed() {
			all = append(all, a)
		}
	}
	for server, c := range l.away { // the server was removed from the panel
		if !slices.Contains(others, server) && s.o.Drivers.Get(core.Place(app.Driver, server)) == nil {
			changed = changed || len(c.run) > 0
			delete(l.away, server)
		}
	}
	return all, changed
}

// tidyAway removes what should not be on another machine. The lane must be held.
func (s *Service) tidyAway(ctx context.Context, app core.App, a awayRepair) {
	for _, id := range a.surplus {
		s.retire(a.drv, id)
	}
	for _, id := range a.leftovers {
		_ = s.halt(ctx, a.drv, id, s.patience(ctx, app.ID)) // it is removed either way
		if err := s.take(ctx, a.drv, id); err != nil {
			slog.Warn("leftover not removed, trying again later", "app", app.ID, "server", a.server, "instance", id, "err", err)
		}
	}
	if a.gone {
		s.spawn(func() { s.dropImages(app, a.server, "") })
	}
}

// pruneOthers removes the older versions of an app from its other machines. Its own keeps them for going back.
func (s *Service) pruneOthers(appID string) {
	app, err := s.st.App(s.base, appID)
	if err != nil || app.CurrentID == "" {
		return
	}
	cur, err := s.st.Deployment(s.base, app.CurrentID)
	if err != nil || cur.Artifact == "" {
		return
	}
	for _, server := range app.Others() {
		s.dropImages(app, server, cur.Artifact)
	}
}

func (s *Service) dropImages(app core.App, server, keep string) {
	drv := s.o.Drivers.Get(core.Place(app.Driver, server))
	if drv == nil || server == app.ServerID {
		return
	}
	ctx, cancel := context.WithTimeout(s.base, s.tm.prune)
	defer cancel()
	list, err := s.ids(ctx, `SELECT DISTINCT artifact FROM deployments d WHERE app_id=? AND artifact<>'' AND artifact<>?
		AND NOT EXISTS (SELECT 1 FROM deployments o WHERE o.artifact=d.artifact AND o.server_id=? AND o.app_id<>d.app_id)`, app.ID, keep, server)
	if err != nil {
		slog.Warn("versions on another machine not looked up", "app", app.ID, "server", server, "err", err)
		return
	}
	for _, a := range list {
		if err := drv.RemoveArtifact(ctx, a); err != nil {
			slog.Debug("version stays on another machine for now", "app", app.ID, "server", server, "artifact", a, "err", err)
		}
	}
}

// A machine that is away while an app is deleted still has it when it comes back. So that is written down.

func (s *Service) noteGone(ctx context.Context, app core.App, servers []string, data bool) {
	for _, server := range servers {
		_, err := s.st.DB.ExecContext(ctx, `INSERT INTO left_behind (app_id, server_id, at, driver, drop_data) VALUES (?,?,?,?,?)
			ON CONFLICT (app_id, server_id) DO UPDATE SET driver=excluded.driver, drop_data=excluded.drop_data`, app.ID, server, core.Now(), app.Driver, data)
		if err != nil {
			slog.Error("a deleted app on a machine that is away not noted", "app", app.ID, "server", server, "err", err)
		}
	}
}

// goneApp is a deleted app of which something may be left on a server.
type goneApp struct {
	id, server, driver string
	data               bool // its data goes too
}

func (g goneApp) place() string { return core.Place(g.driver, g.server) }

func (s *Service) goneApps(ctx context.Context) ([]goneApp, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT app_id, server_id, driver, drop_data FROM left_behind WHERE app_id NOT IN (SELECT id FROM apps)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []goneApp
	for rows.Next() {
		var g goneApp
		if err := rows.Scan(&g.id, &g.server, &g.driver, &g.data); err != nil {
			return nil, err
		}
		if s.o.Drivers.Get(g.place()) != nil {
			out = append(out, g)
		}
	}
	return out, rows.Err()
}

// ender is a driver that has to be told which app is gone, because it lists only those in the panel.
type ender interface {
	EndGone(ctx context.Context, appID string, data bool) error
}

// endGone ends what is left of a deleted app, now that its machine answers again.
func (s *Service) endGone(ctx context.Context, drv core.Driver, g goneApp, found []core.Instance) {
	for _, in := range found {
		s.mu.Lock()
		ending := s.draining[in.ID]
		s.mu.Unlock()
		if !ending {
			s.retire(drv, in.ID)
		}
	}
	if len(found) > 0 {
		return // the next look tells whether that worked
	}
	key := g.id + "@" + g.server
	s.mu.Lock()
	ending := s.draining[key]
	s.draining[key] = true
	s.mu.Unlock()
	if ending {
		return
	}
	end := func() {
		defer func() {
			s.mu.Lock()
			delete(s.draining, key)
			s.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(s.base, s.tm.prune+s.tm.remove)
		defer cancel()
		var err error
		if e, ok := drv.(ender); ok {
			err = e.EndGone(ctx, g.id, g.data)
		} else if g.data {
			err = s.dropData(ctx, drv, g.id, g.server)
		}
		if err == nil {
			err = forgetLeft(ctx, s.st.DB, g.id, g.server)
		}
		if err != nil && ctx.Err() == nil {
			slog.Warn("what a deleted app left behind not removed, trying again later", "app", g.id, "server", s.serverName(g.server), "err", err)
		}
	}
	if !s.spawn(end) {
		s.mu.Lock()
		delete(s.draining, key)
		s.mu.Unlock()
	}
}

// endStray removes what a compose app left on a machine from which it moved away. Its containers would start again with
// that machine and work on old data.
func (s *Service) endStray(app core.App, gen int, home, there core.Driver, server string) {
	l := s.lane(app.ID)
	if !s.takeOver(l, gen) {
		return
	}
	defer s.release(l)
	ctx, cancel := context.WithTimeout(s.base, s.allowance(app))
	defer cancel()
	a, ok := home.(mover)
	b, ok2 := there.(mover)
	if !ok || !ok2 {
		return
	}
	here, err := a.Machine(ctx)
	is, err2 := b.Machine(ctx)
	if err != nil || err2 != nil || here.ID == "" || is.ID == "" || here.ID == is.ID {
		return // two addresses can lead to one machine: then this is the app itself
	}
	_ = s.halt(ctx, there, app.ID, s.tm.dataGrace) // it is removed either way
	if err := s.take(ctx, there, app.ID); err != nil {
		slog.Warn("leftover not removed, trying again later", "app", app.ID, "server", s.serverName(server), "err", err)
	}
}

// removeAway takes the copies of an app that is being deleted away from the other machines, and returns those machines
// that did not answer.
func (s *Service) removeAway(ctx context.Context, app core.App) (left []string) {
	s.mu.Lock()
	servers := app.Others()
	if l := s.lanes[app.ID]; l != nil {
		for server := range l.away {
			if !slices.Contains(servers, server) {
				servers = append(servers, server)
			}
		}
	}
	s.mu.Unlock()
	s.setAway(app.ID, nil)
	for _, server := range servers {
		drv, err := s.driver(ctx, core.Place(app.Driver, server))
		var all []core.Instance
		if err == nil {
			all, err = s.list(ctx, drv)
		}
		for _, in := range all {
			if err == nil && in.AppID == app.ID {
				_ = s.halt(ctx, drv, in.ID, s.tm.grace)
				err = s.take(ctx, drv, in.ID)
			}
		}
		if err != nil {
			slog.Warn("copies of a deleted app stay until their machine answers", "app", app.ID, "server", s.serverName(server), "err", err)
			left = append(left, server)
			continue
		}
		s.dropImages(app, server, "")
	}
	return left
}

// onMachine is what the page shows about one machine of an app that runs on several.
type onMachine struct {
	ServerID string    `json:"serverId"`
	Name     core.Text `json:"name"`
	Up       int       `json:"up"`
	Away     bool      `json:"away"` // it does not answer
}

func (s *Service) machinesOf(app core.App, to target) []onMachine {
	out := []onMachine{}
	others := app.Others()
	if len(others) == 0 {
		return out
	}
	for _, server := range append([]string{app.ServerID}, others...) {
		m := onMachine{ServerID: server, Name: s.whereText(server), Up: len(to.away[server]), Away: to.silent[server]}
		if server == app.ServerID {
			m.Up = len(to.home())
		}
		if m.Away {
			m.Up = 0
		}
		out = append(out, m)
	}
	return out
}
