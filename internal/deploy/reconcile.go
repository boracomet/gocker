package deploy

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// place is where the live version of an app should be running.
type place struct {
	id               string // of the version
	instanceID, addr string
}

// mute tells that this version has no port: its copies work without an address.
func (p place) mute(app core.App) bool { return p.addr == "" || app.Port == 0 }

// find looks for its instance, -1 when it is gone.
func (p place) find(found []core.Instance) int {
	if p.id == "" {
		return -1
	}
	if i := slices.IndexFunc(found, func(i core.Instance) bool { return i.ID == p.instanceID }); i >= 0 {
		return i
	}
	// The ID changed, e.g. after the driver made it anew, or one of several copies steps in: one that runs, and of
	// those the oldest, so that every look comes to the same one.
	best := -1
	for i, in := range found {
		if in.DeploymentID == p.id && (best < 0 || stepsIn(in, found[best]) < 0) {
			best = i
		}
	}
	return best
}

// stepsIn sorts the instance that is to take the place of a lost one to the front.
func stepsIn(a, b core.Instance) int {
	if a.Running != b.Running {
		if a.Running {
			return -1
		}
		return 1
	}
	return cmp.Or(cmp.Compare(a.StartedAt, b.StartedAt), cmp.Compare(a.ID, b.ID))
}

// repair is what one app needs so that it is in the state people asked for.
type repair struct {
	app       core.App
	drv       core.Driver
	gen       int
	leftovers []string
	start     bool
	stop      []string       // instances to stop
	moved     *core.Instance // runs somewhere else than the database says
	news      news
	exitCode  int
	why       core.Text    // when a start was tried and failed
	second    secondRepair // for the version on trial
	surplus   []string     // copies nobody wants any more
	copies    int          // how many to start
	away      []awayRepair // the same on other machines
}

func (r *repair) needed() bool {
	return len(r.leftovers) > 0 || r.start || len(r.stop) > 0 || r.moved != nil || r.second != (secondRepair{}) || len(r.surplus) > 0 || r.copies > 0 || len(r.away) > 0
}

// reconcile compares what runs with what should run, with one question per driver, and corrects the difference
// in the background, so that one app that is slow to repair does not keep the others waiting.
// Apps somebody is working on right now are left for the next round.
func (s *Service) reconcile(ctx context.Context) {
	s.finishUnsaved(ctx)
	gens := s.generations()
	apps, err := s.st.Apps(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("apps not checked", "err", err)
		}
		return
	}
	places, trials, err := s.places(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("apps not checked", "err", err)
		}
		return
	}
	gone, err := s.goneApps(ctx)
	if err != nil {
		slog.Error("copies of deleted apps not looked up", "err", err)
	}
	type answer struct {
		drv   core.Driver
		found map[string][]core.Instance
		ok    bool
	}
	answers := map[string]*answer{}
	var asking sync.WaitGroup
	ask, everywhere := s.toAsk(apps, gone)
	for name := range ask { // all at once: a server that is away must not hold up the others
		a := &answer{drv: s.o.Drivers.Get(name)}
		answers[name] = a
		asking.Go(func() { a.found, a.ok = s.look(ctx, name, a.drv) })
	}
	asking.Wait()
	for name, a := range answers {
		if a.ok {
			s.house(name, a.drv, apps, a.found, gens)
			if everywhere {
				s.tidyRooms(a.drv)
			}
		}
	}
	var repairs []*repair
	s.tellSilence(ctx, apps, s.now())
	changed := s.silence()
	for _, a := range apps {
		home, away := answers[a.Place()], map[string]seenOn{}
		for name, other := range answers {
			server := core.ServerOf(name)
			if a.Driver == core.DriverDocker && other.ok && server != a.ServerID && name == core.Place(core.DriverDocker, server) {
				away[server] = seenOn{other.drv, other.found[a.ID]}
			}
			if everywhere && a.Driver == core.DriverCompose && a.Compose.Project == "" && other.ok && home.ok && server != a.ServerID && name == core.Place(a.Driver, server) && len(other.found[a.ID]) > 0 {
				s.spawn(func() { s.endStray(a, gens[a.ID], home.drv, other.drv, server) })
			}
		}
		if !home.ok && len(a.Others()) == 0 {
			continue // not reachable: we know nothing, so we change nothing
		}
		r, moved := s.compare(a, places[a.ID], trials[a.ID], home.found[a.ID], home.ok, away, gens[a.ID])
		changed = changed || moved
		if r != nil {
			r.drv = home.drv
			repairs = append(repairs, r)
		}
	}
	for _, g := range gone {
		if from := answers[g.place()]; from != nil && from.ok {
			s.endGone(ctx, from.drv, g, from.found[g.id])
		}
	}
	s.routeMu.Lock()
	stale := s.routeStale
	s.routeMu.Unlock()
	if changed || stale {
		s.applyRoutes(ctx)
	} else if now := s.now(); now.Sub(s.bridged).Abs() >= roamTime {
		s.bridged = now
		s.bridge(ctx)
	}
	for _, r := range repairs {
		if !r.needed() || !s.fixSoon(r) {
			s.report(ctx, r)
		}
	}
	s.weigh(ctx, apps, trials)
	s.rest(apps)
}

func (s *Service) generations() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := make(map[string]int, len(s.lanes))
	for id, l := range s.lanes {
		g[id] = l.gen
	}
	return g
}

// places reads where the live version of every app was running last, and the one on trial.
func (s *Service) places(ctx context.Context) (live, trials map[string]place, err error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT a.id, 0, d.id, d.instance_id, d.instance_addr FROM apps a JOIN deployments d ON d.id = a.current_id
		UNION ALL SELECT t.app_id, 1, d.id, d.instance_id, d.instance_addr FROM app_trials t JOIN deployments d ON d.id = t.deployment_id`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	live, trials = map[string]place{}, map[string]place{}
	for rows.Next() {
		var app string
		var trial int
		var p place
		if err := rows.Scan(&app, &trial, &p.id, &p.instanceID, &p.addr); err != nil {
			return nil, nil, err
		}
		if trial == 1 {
			trials[app] = p
		} else {
			live[app] = p
		}
	}
	return live, trials, rows.Err()
}

// look lists a driver's instances by app. When it does not answer, the reason is kept for the pages.
func (s *Service) look(ctx context.Context, name string, drv core.Driver) (map[string][]core.Instance, bool) {
	if drv == nil {
		s.setDown(name, core.T("This machine cannot run this kind of app.", "Bu makine bu tür uygulamaları çalıştıramıyor."))
		return nil, false
	}
	all, err := s.list(ctx, drv)
	if err != nil {
		if ctx.Err() == nil {
			sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			s.setDown(name, downText(drv.Status(sctx)))
		}
		return nil, false
	}
	s.setDown(name, core.Text{})
	byApp := map[string][]core.Instance{}
	for _, i := range all {
		byApp[i.AppID] = append(byApp[i.AppID], i)
	}
	return byApp, true
}

func (s *Service) setDown(name string, why core.Text) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if why.IsZero() {
		delete(s.down, name)
	} else {
		s.down[name] = why
	}
}

// toAsk lists the places to look at: where apps run, and now and then every other machine too. An app can have been
// taken off a machine while that was away.
func (s *Service) toAsk(apps []core.App, gone []goneApp) (ask map[string]bool, everywhere bool) {
	ask = map[string]bool{}
	for _, a := range apps {
		ask[a.Place()] = true
		for _, server := range a.Others() {
			ask[core.Place(a.Driver, server)] = true
		}
	}
	for _, g := range gone {
		ask[g.place()] = true
	}
	composed := slices.ContainsFunc(apps, func(a core.App) bool { return a.Driver == core.DriverCompose })
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.lanes {
		for server := range l.away {
			ask[core.Place(core.DriverDocker, server)] = true
		}
	}
	now := s.now()
	if now.Sub(s.roamed).Abs() < roamTime {
		return ask, false
	}
	s.roamed = now
	for place := range s.o.Drivers.All() {
		server := core.ServerOf(place)
		if place == core.Place(core.DriverDocker, server) || composed && place == core.Place(core.DriverCompose, server) {
			ask[place] = true
		}
	}
	return ask, true
}

// silence tells that other machines than at the last look do not answer.
func (s *Service) silence() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := strings.Join(slices.Sorted(maps.Keys(s.down)), " ")
	changed := now != s.silent
	s.silent = now
	return changed
}

// compare decides what one app needs and notes what it saw. moved tells that its traffic goes somewhere else now.
// answered is false when its own machine did not: then only its copies elsewhere are looked after.
func (s *Service) compare(app core.App, at, try place, found []core.Instance, answered bool, away map[string]seenOn, gen int) (r *repair, moved bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.laneLocked(app.ID)
	if l.deleted || l.gen != gen || len(l.sem) > 0 {
		return nil, false // our picture is old
	}
	r = &repair{app: app, gen: gen}
	var home map[string]bool
	if answered {
		home = make(map[string]bool, len(found))
		for _, in := range found {
			home[in.ID] = true
		}
		moved = s.compareHome(l, r, at, try, found)
	}
	var elsewhere bool
	r.away, elsewhere = s.compareAway(l, app, at, home, away)
	moved = moved || elsewhere
	if !r.needed() && r.news == (news{}) {
		return nil, moved
	}
	return r, moved
}

func (s *Service) compareHome(l *lane, r *repair, at, try place, found []core.Instance) (moved bool) {
	app := r.app
	live, beside := at.find(found), try.find(found)
	var more []core.Instance
	for i := range found {
		if i != live && i != beside && !s.draining[found[i].ID] {
			more = append(more, found[i])
		}
	}
	more, r.surplus, r.copies, moved = l.copies.sortOut(s.now(), s.tm.steady, besideOf(app), at.id, at.mute(app), more)
	for _, i := range more {
		r.leftovers = append(r.leftovers, i.ID)
	}

	l.seen = true
	target, ports := "", map[string]string(nil)
	l.up = false
	switch {
	case app.CurrentID == "":
	case app.Desired == core.StateStopped, app.Asleep():
		l.w = watch{}
		if live >= 0 && found[live].Running {
			r.stop = append(r.stop, found[live].ID)
		}
	default:
		inst := core.Instance{ID: at.instanceID, ExitCode: -1} // gone
		if live >= 0 {
			inst = found[live]
		}
		now := s.now()
		r.news = l.w.observe(now, inst, s.tm.steady)
		r.exitCode = l.w.exitCode
		if inst.Running {
			l.up = true
			target, ports = inst.Addr, inst.Ports
			if inst.ID != at.instanceID || inst.Addr != at.addr {
				r.moved = &inst
			}
		} else {
			r.start = !now.Before(l.w.next)
		}
		if app.Driver == core.DriverCompose { // the page stays open while a part behind it is repaired
			target, ports = inst.Addr, inst.Ports
			if s.unlaid[app.ID] {
				r.start, r.moved = !now.Before(l.w.next), nil
			}
		}
	}
	second := ""
	switch {
	case try.id == "":
		l.w2 = watch{}
	case app.Desired == core.StateStopped:
		l.w2 = watch{}
		if beside >= 0 && found[beside].Running {
			r.stop = append(r.stop, found[beside].ID)
		}
	default:
		inst := core.Instance{ID: try.instanceID, ExitCode: -1} // gone
		if beside >= 0 {
			inst = found[beside]
		}
		now := s.now()
		l.w2.observe(now, inst, s.tm.steady)
		switch {
		case l.w2.crashed:
			r.second.hopeless = true
		case !inst.Running && !now.Before(l.w2.next):
			r.second.start, r.second.exitCode = true, l.w2.exitCode
		case inst.Running && (inst.ID != try.instanceID || inst.Addr != try.addr):
			r.second.moved = &inst
		}
		if inst.Running {
			second = inst.Addr
		}
	}
	moved = moved || l.target != target || !maps.Equal(l.ports, ports) || l.second != second
	l.target, l.ports, l.second = target, ports, second
	return moved
}

// fixSoon repairs an app in the background. It returns false when an earlier repair of the app has not ended yet.
func (s *Service) fixSoon(r *repair) bool {
	l := s.lane(r.app.ID)
	s.mu.Lock()
	busy := l.fixing
	l.fixing = true
	s.mu.Unlock()
	if busy {
		return false
	}
	end := func() {
		s.mu.Lock()
		l.fixing = false
		s.mu.Unlock()
	}
	ok := s.spawn(func() {
		defer end()
		select {
		case s.hands <- struct{}{}:
			defer func() { <-s.hands }()
			s.fix(s.base, r)
		case <-s.base.Done():
		}
	})
	if !ok {
		end()
	}
	return ok
}

// fix carries out one repair, unless somebody else started to work on the app, and tells people what happened.
func (s *Service) fix(ctx context.Context, r *repair) {
	if r.start {
		if _, err := s.fetch(ctx, r.app.ID); err != nil {
			slog.Warn("image of an app not downloaded again", "app", r.app.ID, "err", err)
		}
	}
	if l := s.lane(r.app.ID); s.takeOver(l, r.gen) {
		s.mend(ctx, r)
		s.mendCopies(ctx, r)
		s.release(l)
	}
	s.report(ctx, r)
}

// report tells people what happened to an app.
func (s *Service) report(ctx context.Context, r *repair) {
	if r.news != (news{}) {
		if app, err := s.st.App(ctx, r.app.ID); err == nil {
			s.tellNow(ctx, app, nil)
		}
	}
	if r.news.crashed {
		slog.Warn("app keeps stopping", "app", r.app.ID, "exit", r.exitCode)
		if r.why.EN == "" {
			r.why = crashText(r.exitCode)
		}
		s.notifyCrash(ctx, r.app, r.why)
	}
}

// takeOver takes the lane when it is free and nothing happened in it since gen.
func (s *Service) takeOver(l *lane, gen int) bool {
	select {
	case l.sem <- struct{}{}:
	default:
		return false
	}
	s.mu.Lock()
	ok := l.gen == gen && !l.deleted
	l.gen++
	s.mu.Unlock()
	if !ok {
		s.release(l)
	}
	return ok
}

func (s *Service) mend(ctx context.Context, r *repair) {
	ctx, cancel := context.WithTimeout(ctx, s.allowance(r.app))
	defer cancel()
	// Leftovers go first. If one stays, bringUp decides whether the live version may still be started.
	for _, id := range r.leftovers {
		_ = s.halt(ctx, r.drv, id, s.patience(ctx, r.app.ID)) // Remove ends it if this did not
		if err := s.take(ctx, r.drv, id); err != nil {
			slog.Warn("leftover not removed, trying again later", "app", r.app.ID, "instance", id, "err", err)
		}
	}
	for _, id := range r.stop {
		if err := s.halt(ctx, r.drv, id, s.tm.dataGrace); err != nil {
			slog.Warn("stopped app still runs, trying again later", "app", r.app.ID, "err", err)
		}
	}
	s.mendLive(ctx, r)
	s.mendTrial(ctx, r)
}

func (s *Service) mendLive(ctx context.Context, r *repair) {
	if !r.start && r.moved == nil {
		return
	}
	cur, err := s.st.Deployment(ctx, r.app.CurrentID)
	if err != nil {
		slog.Error("live version not read", "app", r.app.ID, "err", err)
		return
	}
	if r.moved != nil {
		s.remember(ctx, &cur, *r.moved)
		return
	}
	inst, err := s.bringUp(ctx, r.drv, r.app, &cur)
	if err == nil {
		s.point(ctx, r.app.ID, inst)
		return
	}
	slog.Warn("app not started again", "app", r.app.ID, "err", err)
	if _, lerr := s.list(ctx, r.drv); lerr != nil || errors.Is(err, errNotAlone) {
		return // the driver went away in between, or an old copy is in the way: not the app's fault
	}
	s.mu.Lock()
	w := &s.laneLocked(r.app.ID).w
	n := w.die(s.now(), 1, r.exitCode)
	w.why = folderReason(err)
	r.why = w.text()
	s.mu.Unlock()
	r.news.died, r.news.crashed = true, r.news.crashed || n.crashed
}

// target is where the traffic of an app goes.
type target struct {
	addr  string
	runs  bool              // the instance itself, which has no address without a port
	ports map[string]string // as Instance.Ports
	seen  bool              // looked at since Gocker started

	second string // the same as addr for the version on trial

	copies []core.Instance            // those beside it
	away   map[string][]core.Instance // and on other machines, by server

	silent map[string]bool // the servers that do not answer
}

// home lists the addresses where the live version answers on its own machine.
func (t target) home() []string {
	var out []string
	if t.addr != "" {
		out = append(out, t.addr)
	}
	return append(out, addrsOf(t.copies)...)
}

func addrsOf(all []core.Instance) (out []string) {
	for _, c := range all {
		if c.Addr != "" {
			out = append(out, c.Addr)
		}
	}
	return out
}

// up counts the copies at work on one machine, whether it answers right now or not.
func (t target) up(app core.App, server string) int {
	all, n := t.away[server], 0
	if server == app.ServerID {
		all = t.copies
		if t.addr != "" || t.runs && app.Port == 0 {
			n = 1
		}
	}
	if app.Port == 0 {
		return n + len(all)
	}
	return n + len(addrsOf(all))
}

// working counts those of all machines that answer; without a port nothing else tells that they are there.
func (t target) working(app core.App) (n int) {
	if app.Port > 0 || app.Driver == core.DriverCompose {
		return len(t.everywhere(app))
	}
	for _, server := range append([]string{app.ServerID}, app.Others()...) {
		if !t.silent[server] {
			n += t.up(app, server)
		}
	}
	return n
}

// everywhere lists all of them, the instance itself first. A machine that does not answer is left out as long as
// another one does.
func (t target) everywhere(app core.App) []string {
	open, shut := t.home(), []string(nil)
	if t.silent[app.ServerID] {
		open, shut = nil, open
	}
	for _, server := range app.Others() {
		if at := addrsOf(t.away[server]); t.silent[server] {
			shut = append(shut, at...)
		} else {
			open = append(open, at...)
		}
	}
	if len(open) == 0 {
		return shut
	}
	return open
}

func (s *Service) snapshotTargets() map[string]target {
	s.mu.Lock()
	defer s.mu.Unlock()
	silent := map[string]bool{}
	for place := range s.down {
		if server := core.ServerOf(place); place == core.Place(core.DriverDocker, server) { // only its apps have copies
			silent[server] = true
		}
	}
	out := make(map[string]target, len(s.lanes))
	for id, l := range s.lanes {
		out[id] = target{l.target, l.up, l.ports, l.seen, l.second, l.copies.run, l.awayNow(), silent} // ports and copies are never changed, only replaced
	}
	return out
}
