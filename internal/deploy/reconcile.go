package deploy

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// place is where the live version of an app should be running.
type place struct {
	instanceID, addr string
}

// repair is what one app needs so that it is in the state people asked for.
type repair struct {
	app       core.App
	drv       core.Driver
	gen       int
	leftovers []string
	start     bool
	stop      string         // instance to stop
	moved     *core.Instance // runs somewhere else than the database says
	news      news
	exitCode  int
}

func (r *repair) needed() bool {
	return len(r.leftovers) > 0 || r.start || r.stop != "" || r.moved != nil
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
	places, err := s.places(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("apps not checked", "err", err)
		}
		return
	}
	byDriver := map[string][]core.App{}
	for _, a := range apps {
		byDriver[a.Place()] = append(byDriver[a.Place()], a)
	}
	type answer struct {
		drv   core.Driver
		found map[string][]core.Instance
		ok    bool
	}
	answers := map[string]*answer{}
	var asking sync.WaitGroup
	for name := range byDriver { // all at once: a server that is away must not hold up the others
		a := &answer{drv: s.o.Drivers.Get(name)}
		answers[name] = a
		asking.Go(func() { a.found, a.ok = s.look(ctx, name, a.drv) })
	}
	asking.Wait()
	var repairs []*repair
	changed := false
	for name, group := range byDriver {
		drv, found := answers[name].drv, answers[name].found
		if !answers[name].ok {
			continue // not reachable: we know nothing, so we change nothing
		}
		for _, a := range group {
			r, moved := s.compare(a, places[a.CurrentID], found[a.ID], gens[a.ID])
			changed = changed || moved
			if r != nil {
				r.drv = drv
				repairs = append(repairs, r)
			}
		}
	}
	s.routeMu.Lock()
	stale := s.routeStale
	s.routeMu.Unlock()
	if changed || stale {
		s.applyRoutes(ctx)
	}
	for _, r := range repairs {
		if !r.needed() || !s.fixSoon(r) {
			s.report(ctx, r)
		}
	}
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

// places reads where every live version was running last.
func (s *Service) places(ctx context.Context) (map[string]place, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT d.id, d.instance_id, d.instance_addr FROM apps a JOIN deployments d ON d.id = a.current_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]place{}
	for rows.Next() {
		var id string
		var p place
		if err := rows.Scan(&id, &p.instanceID, &p.addr); err != nil {
			return nil, err
		}
		out[id] = p
	}
	return out, rows.Err()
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

// compare decides what one app needs and notes what it saw. moved tells that its traffic goes somewhere else now.
func (s *Service) compare(app core.App, at place, found []core.Instance, gen int) (r *repair, moved bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.laneLocked(app.ID)
	if l.deleted || l.gen != gen || len(l.sem) > 0 {
		return nil, false // our picture is old
	}
	r = &repair{app: app, gen: gen}
	live := -1
	for i := range found {
		if app.CurrentID != "" && found[i].ID == at.instanceID {
			live = i
		}
	}
	for i := range found { // the ID changed, e.g. after the driver made it anew
		if live < 0 && app.CurrentID != "" && found[i].DeploymentID == app.CurrentID {
			live = i
		}
	}
	for i := range found {
		if i != live && !s.draining[found[i].ID] {
			r.leftovers = append(r.leftovers, found[i].ID)
		}
	}

	l.seen = true
	target, ports := "", map[string]string(nil)
	switch {
	case app.CurrentID == "":
	case app.Desired == core.StateStopped:
		l.w = watch{}
		if live >= 0 && found[live].Running {
			r.stop = found[live].ID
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
			target = inst.Addr
			if inst.ID != at.instanceID || inst.Addr != at.addr {
				r.moved = &inst
			}
		} else {
			r.start = !now.Before(l.w.next)
		}
		if app.Driver == core.DriverCompose { // the page stays open while a part behind it is repaired
			target, ports = inst.Addr, inst.Ports
		}
	}
	moved = l.target != target || !maps.Equal(l.ports, ports)
	l.target, l.ports = target, ports
	if !r.needed() && r.news == (news{}) {
		return nil, moved
	}
	return r, moved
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
	if l := s.lane(r.app.ID); s.takeOver(l, r.gen) {
		s.mend(ctx, r)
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
		s.notifyCrash(ctx, r.app, r.exitCode)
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
	if r.stop != "" {
		if err := s.halt(ctx, r.drv, r.stop, s.tm.dataGrace); err != nil {
			slog.Warn("stopped app still runs, trying again later", "app", r.app.ID, "err", err)
		}
	}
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
	s.mu.Unlock()
	r.news.died, r.news.crashed = true, r.news.crashed || n.crashed
}

// target is where the traffic of an app goes.
type target struct {
	addr  string
	ports map[string]string // of a compose app, by "service:port"
	seen  bool              // looked at since Gocker started
}

func (s *Service) snapshotTargets() map[string]target {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]target, len(s.lanes))
	for id, l := range s.lanes {
		out[id] = target{l.target, l.ports, l.seen} // ports is never changed, only replaced
	}
	return out
}
