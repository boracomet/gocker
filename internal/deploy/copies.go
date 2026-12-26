package deploy

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// An app that keeps no data of its own can run several times. Its visitors are shared out, and while one copy starts
// again the others answer. One without a port gets no visitors: its copies share the work among themselves. One of them is the instance everything else works with, as without copies; the ones beside it
// are the same version. The periodic check keeps as many of them running as people asked for.

const maxCopies = 10

var (
	errCopies        = core.Bad("copies", "bad_copies", core.Tf("Choose a number from 1 to %d.", "1 ile %d arasında bir sayı seçin.", maxCopies))
	errCopiesCompose = core.Bad("copies", "copies_not_possible", core.T(
		"An app with several containers cannot run several times.", "Birkaç konteynerli bir uygulama birden çok kez çalışamaz."))
	errCopiesData = core.Bad("copies", "copies_not_possible", core.T(
		"This app stores data in its own folders. Several copies writing there at the same time would damage it, so it can only run once.",
		"Bu uygulama kendi klasörlerinde veri saklıyor. Oraya aynı anda yazan birkaç kopya verilere zarar verir, bu yüzden yalnızca bir kez çalışabilir."))
	errDataCopies = core.Conflict("has_copies", core.T(
		"This app runs several times at once, and several copies must not write to the same folder. Set the number of copies to 1 first.",
		"Bu uygulama aynı anda birden çok kez çalışıyor ve birkaç kopya aynı klasöre yazmamalı. Önce kopya sayısını 1 yapın."))
	errDataSpread = core.Conflict("has_copies", core.T(
		"This app runs on several machines, and each would have its own data. Take it off the other machines first.",
		"Bu uygulama birkaç makinede çalışıyor ve her birinin verisi ayrı olurdu. Önce onu öteki makinelerden kaldırın."))

	textOneCopy = core.T("This version stores data in its own folders, so only one copy of it runs.",
		"Bu sürüm kendi klasörlerinde veri saklıyor, bu yüzden yalnızca bir kopyası çalışacak.")
	textCopyFailed = core.T("Another copy did not start. The app goes online with those that work, and we try again later.",
		"Bir kopya daha başlatılamadı. Uygulama çalışanlarla yayına giriyor, sonra yeniden denenecek.")
)

// checkCopies tells whether an app may run as many times as its settings say.
func (s *Service) checkCopies(ctx context.Context, a core.App) error {
	spread := len(a.Others()) > 0
	switch {
	case a.Copies < 1 || a.Copies > maxCopies:
		return errCopies
	case a.CopiesMax != 0 && (a.CopiesMax < a.Copies || a.CopiesMax > maxCopies):
		return errLoadMost
	case !a.Several() && !spread:
		return nil
	case a.Driver == core.DriverProcess && spread:
		return errOnlyContainers
	case a.Driver == core.DriverCompose:
		return either(spread, errSpreadCompose, errCopiesCompose)
	case a.CopiesMax != 0 && spread:
		return errLoadSpread
	}
	folders, err := s.st.HostFolders(ctx, a.ID)
	if err == nil {
		err = foldersFit(a, folders)
	}
	if err != nil {
		return err
	}
	vols, err := s.st.Volumes(ctx, a.ID)
	if err != nil {
		return err
	}
	if len(vols) > 0 {
		return either(spread, errSpreadData, errCopiesData)
	}
	if a.CurrentID == "" {
		return nil // looked at again before the copies start
	}
	cur, err := s.st.Deployment(ctx, a.CurrentID)
	if err != nil {
		return err
	}
	if drv, err := s.driver(ctx, a.Place()); err == nil && s.keepsData(ctx, drv, a.ID, cur.Artifact, nil) {
		return either(spread, errSpreadData, errCopiesData)
	}
	return nil
}

func either(first bool, a, b error) error {
	if first {
		return a
	}
	return b
}

// onEach is how many copies should run on each machine of an app, the instance itself included.
func onEach(a core.App) int {
	if a.Driver == core.DriverCompose || a.CurrentID == "" || a.Desired != core.StateRunning {
		return 0
	}
	return onOne(a)
}

// besideOf is how many copies should run next to the instance of an app.
func besideOf(a core.App) int { return max(onEach(a)-1, 0) }

// copies is what a lane knows about those on one machine. Guarded by Service.mu.
type copies struct {
	run    []core.Instance // those that work, never changed, only replaced
	single string          // a version that must run only once, because it stores data
	next   time.Time       // the earliest moment to start another one
	pause  time.Duration
	yield  context.CancelFunc // stops a start that others wait for
	coming bool               // the version is on its way to this machine
}

func sameCopy(a, b core.Instance) bool { return a.ID == b.ID && a.Addr == b.Addr }

// sortOut finds the copies among the instances of an app. rest are those it says nothing about, surplus are running
// copies nobody wants any more, missing is how many to start now. Without mute one that has no address does not count.
func (c *copies) sortOut(now time.Time, steady time.Duration, want int, version string, mute bool, found []core.Instance) (rest []core.Instance, surplus []string, missing int, changed bool) {
	if version == "" || c.single == version {
		want = 0
	}
	slices.SortFunc(found, func(a, b core.Instance) int {
		return cmp.Or(cmp.Compare(a.StartedAt, b.StartedAt), cmp.Compare(a.ID, b.ID))
	})
	var run []core.Instance
	for _, in := range found {
		known := slices.ContainsFunc(c.run, func(k core.Instance) bool { return k.ID == in.ID })
		switch ours := version != "" && in.DeploymentID == version && in.Running && (mute || in.Addr != ""); {
		case ours && len(run) < want:
			run = append(run, in)
		case ours && known:
			surplus = append(surplus, in.ID) // it may still finish its requests
		default:
			rest = append(rest, in)
		}
	}
	changed = !slices.EqualFunc(c.run, run, sameCopy)
	c.run = run
	missing = want - len(run)
	if missing == 0 && c.pause > 0 && now.Sub(c.next) >= steady {
		c.pause = 0
	}
	if now.Before(c.next) {
		missing = 0
	}
	return rest, surplus, missing, changed
}

// begin notes that copies are being started. When they do not stay, every further try waits longer.
func (c *copies) begin(now time.Time) {
	c.pause = min(max(2*c.pause, 5*time.Second), longestWait)
	c.next = now.Add(c.pause)
}

// setCopies puts others in the place of the copies an app has, and returns those it had.
func (s *Service) setCopies(appID string, run []core.Instance) (old []core.Instance) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := &s.laneLocked(appID).copies
	old = c.run
	c.run, c.next, c.pause = run, time.Time{}, 0
	return old
}

// startCopy runs a version once more and waits until it works. When it does not, nothing of it is left.
func (s *Service) startCopy(ctx context.Context, drv core.Driver, spec core.InstanceSpec, log io.Writer) (core.Instance, error) {
	inst, err := s.launchTo(ctx, drv, spec, log)
	if err == nil {
		inst, err = s.waitHealthy(ctx, drv, spec.App, s.hostOf(ctx, spec.App), inst)
	}
	if err != nil && inst.ID != "" {
		if terr := s.take(context.WithoutCancel(ctx), drv, inst.ID); terr != nil {
			slog.Warn("copy that did not start not removed, trying again later", "instance", inst.ID, "err", terr)
		}
	}
	return inst, err
}

// addCopies starts the copies of a new version before it gets its first visitors.
func (r *rollout) addCopies(ctx context.Context) {
	app := r.app
	app.CurrentID, app.Desired = r.d.ID, core.StateRunning
	want := besideOf(app)
	if want > 0 && r.data {
		r.say(textOneCopy)
		return
	}
	for n := range want {
		r.say(core.Tf("Starting copy %d of %d", "%d. kopya başlatılıyor (toplam %d)", n+2, want+1))
		inst, ok := r.oneMore(ctx, r.drv)
		if !ok {
			break
		}
		r.copies = append(r.copies, inst)
	}
	for _, server := range r.sent {
		r.say(join(core.T("Starting it on:", "Başlatıldığı makine:"), r.s.whereText(server)))
		for range onEach(app) {
			inst, ok := r.oneMore(ctx, r.s.o.Drivers.Get(core.Place(app.Driver, server)))
			if !ok {
				break
			}
			if r.away == nil {
				r.away = map[string][]core.Instance{}
			}
			r.away[server] = append(r.away[server], inst)
		}
	}
}

func (r *rollout) oneMore(ctx context.Context, drv core.Driver) (core.Instance, bool) {
	if drv == nil || ctx.Err() != nil { // canceled: going live is what notices it
		return core.Instance{}, false
	}
	inst, err := r.s.startCopy(ctx, drv, core.InstanceSpec{App: r.app, DeploymentID: r.d.ID, Artifact: r.d.Artifact, Env: r.env, Volumes: r.vols}, r.log)
	if err != nil && ctx.Err() == nil {
		slog.Warn("copy not started", "app", r.app.ID, "err", r.hide(err.Error()))
		r.say(textCopyFailed)
	}
	return inst, err == nil
}

// mendCopies starts the copies that are missing. The lane must be held; whoever wants it ends this early.
func (s *Service) mendCopies(ctx context.Context, r *repair) {
	for _, id := range r.surplus {
		s.retire(r.drv, id)
	}
	places := []team{{r.app.ServerID, r.drv, r.copies}}
	for _, a := range r.away {
		s.tidyAway(ctx, r.app, a)
		places = append(places, a.team)
	}
	places = slices.DeleteFunc(places, func(t team) bool { return t.missing == 0 })
	if len(places) == 0 {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	l := s.laneLocked(r.app.ID)
	for _, t := range places {
		l.copiesOn(r.app, t.server).begin(s.now())
	}
	l.copies.yield = cancel
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		l.copies.yield = nil
		s.mu.Unlock()
	}()
	for _, t := range places {
		if err := s.fillCopies(ctx, r.app, t); err != nil && ctx.Err() == nil {
			slog.Warn("copy not started, trying again later", "app", r.app.ID, "server", t.server, "err", err)
		}
	}
}

// team is what is missing on one machine.
type team struct {
	server  string
	drv     core.Driver
	missing int
}

func (s *Service) fillCopies(ctx context.Context, app core.App, t team) error {
	cur, err := s.st.Deployment(ctx, app.CurrentID)
	if err != nil {
		return err
	}
	vols, err := s.st.Volumes(ctx, app.ID)
	if err != nil {
		return err
	}
	if cur.Artifact != "" && t.server != app.ServerID {
		m, ok := t.drv.(mover)
		if !ok {
			return errOnlyContainers
		}
		if has, err := m.HasImage(ctx, cur.Artifact); err != nil {
			return err
		} else if !has {
			s.bringSoon(app, cur.Artifact, t)
			return nil
		}
	}
	if cur.Artifact == "" || s.keepsData(ctx, t.drv, app.ID, cur.Artifact, vols) {
		s.mu.Lock()
		s.laneLocked(app.ID).copiesOn(app, t.server).single = cur.ID
		s.mu.Unlock()
		return nil
	}
	env, err := s.st.StartEnv(ctx, app)
	if err == nil {
		err = s.addLiveSecrets(ctx, app.ID, env)
	}
	if err != nil {
		return err
	}
	for range t.missing {
		inst, err := s.startCopy(ctx, t.drv, core.InstanceSpec{App: app, DeploymentID: cur.ID, Artifact: cur.Artifact, Env: env, Volumes: vols}, nil)
		if err != nil {
			return err
		}
		s.mu.Lock()
		c := s.laneLocked(app.ID).copiesOn(app, t.server)
		c.run = append(slices.Clone(c.run), inst)
		s.mu.Unlock()
		s.applyRoutes(ctx)
	}
	return nil
}

// makeWay asks whoever starts copies to let go of the lane.
func (s *Service) makeWay(l *lane) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l.copies.yield != nil {
		l.copies.yield()
	}
}

// renewCopies replaces the copies after the app itself was started again: it has to answer first, then the old ones go.
func (s *Service) renewCopies(ctx context.Context, drv core.Driver, app core.App, inst core.Instance) {
	if len(s.besides(app)) == 0 {
		return
	}
	look, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := s.waitHealthy(look, drv, app, s.hostOf(ctx, app), inst); err != nil {
		return // the old copies are all that answers
	}
	old, away := s.setCopies(app.ID, nil), s.setAway(app.ID, nil)
	s.applyRoutes(ctx)
	for _, in := range old {
		s.retire(drv, in.ID)
	}
	s.retireAway(app, away)
}

// endCopies ends the copies of an app that was stopped.
func (s *Service) endCopies(ctx context.Context, drv core.Driver, old []core.Instance) {
	var all sync.WaitGroup
	for _, in := range old {
		all.Go(func() {
			if err := errors.Join(s.halt(ctx, drv, in.ID, s.tm.grace), s.take(ctx, drv, in.ID)); err != nil {
				slog.Warn("copy not removed, trying again later", "instance", in.ID, "err", err)
			}
		})
	}
	all.Wait()
}

// checkSoon has the periodic check look now instead of in a few seconds.
func (s *Service) checkSoon() {
	select {
	case s.soon <- struct{}{}:
	default:
	}
}
