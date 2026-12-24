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
// again the others answer. One of them is the instance everything else works with, as without copies; the ones beside it
// are the same version. The periodic check keeps as many of them running as people asked for.

const maxCopies = 10

var (
	errCopies = core.Bad("copies", "bad_copies", core.Tf("Choose a number from 1 to %d.", "1 ile %d arasında bir sayı seçin.", maxCopies))

	errCopiesPages = core.Bad("copies", "copies_not_possible", core.T(
		"Only an app that visitors open can run several times. Write 1 here.",
		"Yalnızca ziyaretçilerin açtığı bir uygulama birden çok kez çalışabilir. Buraya 1 yazın."))
	errCopiesCompose = core.Bad("copies", "copies_not_possible", core.T(
		"An app with several containers cannot run several times.", "Birkaç konteynerli bir uygulama birden çok kez çalışamaz."))
	errCopiesData = core.Bad("copies", "copies_not_possible", core.T(
		"This app stores data in its own folders. Several copies writing there at the same time would damage it, so it can only run once.",
		"Bu uygulama kendi klasörlerinde veri saklıyor. Oraya aynı anda yazan birkaç kopya verilere zarar verir, bu yüzden yalnızca bir kez çalışabilir."))
	errDataCopies = core.Conflict("has_copies", core.T(
		"This app runs several times at once, and several copies must not write to the same folder. Set the number of copies to 1 first.",
		"Bu uygulama aynı anda birden çok kez çalışıyor ve birkaç kopya aynı klasöre yazmamalı. Önce kopya sayısını 1 yapın."))

	textOneCopy = core.T("This version stores data in its own folders, so only one copy of it runs.",
		"Bu sürüm kendi klasörlerinde veri saklıyor, bu yüzden yalnızca bir kopyası çalışacak.")
	textCopyFailed = core.T("Another copy did not start. The app goes online with those that work, and we try again later.",
		"Bir kopya daha başlatılamadı. Uygulama çalışanlarla yayına giriyor, sonra yeniden denenecek.")
)

// checkCopies tells whether an app may run as many times as its settings say.
func (s *Service) checkCopies(ctx context.Context, a core.App) error {
	switch {
	case a.Copies < 1 || a.Copies > maxCopies:
		return errCopies
	case a.Copies == 1:
		return nil
	case a.Driver == core.DriverCompose:
		return errCopiesCompose
	case !a.Web || a.Port == 0:
		return errCopiesPages
	}
	vols, err := s.st.Volumes(ctx, a.ID)
	if err != nil {
		return err
	}
	if len(vols) > 0 {
		return errCopiesData
	}
	if a.CurrentID == "" {
		return nil // looked at again before the copies start
	}
	cur, err := s.st.Deployment(ctx, a.CurrentID)
	if err != nil {
		return err
	}
	if drv, err := s.driver(ctx, a.Place()); err == nil && s.keepsData(ctx, drv, cur.Artifact, nil) {
		return errCopiesData
	}
	return nil
}

// besideOf is how many copies should run next to the instance of an app.
func besideOf(a core.App) int {
	if !a.Web || a.Port == 0 || a.Driver == core.DriverCompose || a.CurrentID == "" || a.Desired != core.StateRunning {
		return 0
	}
	return min(a.Copies, maxCopies) - 1
}

// copies is what a lane knows about them. Guarded by Service.mu.
type copies struct {
	run    []core.Instance // those that get visitors, never changed, only replaced
	single string          // a version that must run only once, because it stores data
	next   time.Time       // the earliest moment to start another one
	pause  time.Duration
	yield  context.CancelFunc // stops a start that others wait for
}

func sameCopy(a, b core.Instance) bool { return a.ID == b.ID && a.Addr == b.Addr }

// sortOut finds the copies among the instances of an app. rest are those it says nothing about, surplus are running
// copies nobody wants any more, missing is how many to start now.
func (c *copies) sortOut(now time.Time, steady time.Duration, app core.App, version string, found []core.Instance) (rest []core.Instance, surplus []string, missing int, changed bool) {
	want := besideOf(app)
	if version == "" || c.single == version {
		want = 0
	}
	slices.SortFunc(found, func(a, b core.Instance) int {
		return cmp.Or(cmp.Compare(a.StartedAt, b.StartedAt), cmp.Compare(a.ID, b.ID))
	})
	var run []core.Instance
	for _, in := range found {
		known := slices.ContainsFunc(c.run, func(k core.Instance) bool { return k.ID == in.ID })
		switch ours := version != "" && in.DeploymentID == version && in.Running && in.Addr != ""; {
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

func (s *Service) copiesOf(appID string) []core.Instance {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.lanes[appID]; l != nil {
		return l.copies.run
	}
	return nil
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
		inst, err := r.s.startCopy(ctx, r.drv, core.InstanceSpec{App: r.app, DeploymentID: r.d.ID, Artifact: r.d.Artifact, Env: r.env, Volumes: r.vols}, r.log)
		if ctx.Err() != nil {
			return // canceled: going live is what notices it
		}
		if err != nil {
			slog.Warn("copy not started", "app", r.app.ID, "err", r.hide(err.Error()))
			r.say(textCopyFailed)
			return
		}
		r.copies = append(r.copies, inst)
	}
}

// mendCopies starts the copies that are missing. The lane must be held; whoever wants it ends this early.
func (s *Service) mendCopies(ctx context.Context, r *repair) {
	for _, id := range r.surplus {
		s.retire(r.drv, id)
	}
	if r.copies == 0 {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	c := &s.laneLocked(r.app.ID).copies
	c.begin(s.now())
	c.yield = cancel
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		c.yield = nil
		s.mu.Unlock()
	}()
	err := s.fillCopies(ctx, r)
	if err != nil && ctx.Err() == nil {
		slog.Warn("copy not started, trying again later", "app", r.app.ID, "err", err)
	}
}

func (s *Service) fillCopies(ctx context.Context, r *repair) error {
	cur, err := s.st.Deployment(ctx, r.app.CurrentID)
	if err != nil {
		return err
	}
	vols, err := s.st.Volumes(ctx, r.app.ID)
	if err != nil {
		return err
	}
	if cur.Artifact == "" || s.keepsData(ctx, r.drv, cur.Artifact, vols) {
		s.mu.Lock()
		s.laneLocked(r.app.ID).copies.single = cur.ID
		s.mu.Unlock()
		return nil
	}
	env, err := s.st.StartEnv(ctx, r.app)
	if err == nil {
		err = s.addLiveSecrets(ctx, r.app.ID, env)
	}
	if err != nil {
		return err
	}
	for range r.copies {
		inst, err := s.startCopy(ctx, r.drv, core.InstanceSpec{App: r.app, DeploymentID: cur.ID, Artifact: cur.Artifact, Env: env, Volumes: vols}, nil)
		if err != nil {
			return err
		}
		s.mu.Lock()
		c := &s.laneLocked(r.app.ID).copies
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
	if len(s.copiesOf(app.ID)) == 0 {
		return
	}
	look, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := s.waitHealthy(look, drv, app, s.hostOf(ctx, app), inst); err != nil {
		return // the old copies are all that answers
	}
	old := s.setCopies(app.ID, nil)
	s.applyRoutes(ctx)
	for _, in := range old {
		s.retire(drv, in.ID)
	}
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
