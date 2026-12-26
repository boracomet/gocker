package deploy

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// An app that nobody visits can be stopped until somebody does. That is noted in the database before it is stopped, so
// it stays asleep through a restart, and it is taken back before it is started: from then on it is an app like any
// other, also when it does not come up.

const wakeAgain = 10 * time.Second // after a try that never got as far as starting the app

// waking is one attempt to wake an app, for all who wait for it.
type waking struct {
	done  chan struct{}
	err   error     // set before done is closed, and until too
	until time.Time // a failed one answers for the next ones too, up to then
}

// failed tells whether it ended without having started the app.
func (w *waking) failed() bool {
	select {
	case <-w.done:
		return !w.until.IsZero()
	default:
		return false
	}
}

// doze returns what the users of an app and its sleep share. Whether it sleeps is only a guess at first: Wake looks.
func (s *Service) doze(appID string, asleep bool) *core.Doze {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.laneLocked(appID)
	if l.doze == nil {
		l.doze = core.NewDoze(asleep, func(ctx context.Context) error { return s.wake(ctx, appID) })
	}
	return l.doze
}

// mayDoze is what the web server gets about an app, nil when it never sleeps.
func (s *Service) mayDoze(app core.App) *core.Doze {
	if app.SleepAfter == 0 && app.AsleepAt == 0 {
		return nil
	}
	return s.doze(app.ID, app.Asleep())
}

// Awake wakes an app that sleeps and keeps it awake until done is called. It is for everything but visitors.
func (s *Service) Awake(ctx context.Context, appID string) (done func(), err error) {
	d := s.doze(appID, true)
	d.Enter()
	if d.Asleep() {
		if err := d.Wake(ctx); err != nil {
			d.LeaveUnseen()
			return nil, err
		}
	}
	return sync.OnceFunc(d.Leave), nil
}

// wake returns when the app can be used, or the reason why not. However many call it, it is started once.
func (s *Service) wake(ctx context.Context, appID string) error {
	l := s.lane(appID)
	// The app first: it is noted as awake while it still starts, and whoever starts it is there until it answers.
	app, err := s.st.App(ctx, appID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	w := l.waking
	s.mu.Unlock()
	if w == nil || w.failed() {
		if !app.Asleep() {
			s.doze(appID, false).SetAsleep(false)
			return nil
		}
		w = s.startWaking(l, appID)
	}
	select {
	case <-w.done:
		return w.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) startWaking(l *lane, appID string) *waking {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w := l.waking; w != nil && (!w.failed() || s.now().Before(w.until)) { // somebody was faster
		return w
	}
	w := &waking{done: make(chan struct{})}
	if s.closed {
		w.err = errClosing
		close(w.done)
		return w
	}
	l.waking = w
	s.wg.Go(func() {
		begun, err := s.rouse(l, appID)
		s.mu.Lock()
		w.err = err
		if begun {
			l.waking = nil
		} else {
			w.until = s.now().Add(wakeAgain)
		}
		close(w.done)
		s.mu.Unlock()
		if app, err := s.st.App(s.base, appID); err == nil {
			s.tellNow(s.base, app, nil)
		}
	})
	return w
}

// rouse starts an app that sleeps and waits until it answers. begun tells that it counts as awake from now on, whether
// it came up or not.
func (s *Service) rouse(l *lane, appID string) (begun bool, err error) {
	ctx, err := s.fetch(s.base, appID)
	if err != nil {
		return false, err
	}
	if err := s.acquire(ctx, l); err != nil {
		return false, err
	}
	free := sync.OnceFunc(func() { s.release(l) })
	defer free()
	d := s.doze(appID, true)
	app, err := s.st.App(ctx, appID)
	if err != nil {
		return false, err
	}
	if !app.Asleep() { // somebody started or stopped it while we waited
		d.SetAsleep(false)
		return true, nil
	}
	if s.held(appID) {
		return false, errHeld
	}
	cur, err := s.st.Deployment(ctx, app.CurrentID)
	if err != nil {
		return false, err
	}
	drv, err := s.driver(ctx, app.Place())
	if err != nil {
		return false, err
	}
	if err := s.st.SetAppAsleep(ctx, appID, 0); err != nil {
		return false, err
	}
	defer d.SetAsleep(false)
	start, cancel := context.WithTimeout(ctx, s.allowance(app))
	defer cancel()
	inst, err := s.bringUp(start, drv, app, &cur)
	s.mu.Lock()
	l.w = watching(inst, s.now())
	if err != nil {
		l.w = watching(core.Instance{ID: cur.InstanceID, Restarts: -1}, s.now())
		l.w.die(s.now(), 1, -1)
		l.w.up = false
	}
	s.mu.Unlock()
	if err != nil {
		slog.Warn("app that slept not started", "app", appID, "err", err)
		s.checkSoon()
		return true, plain(err, "start_failed", textNotStarted)
	}
	s.point(ctx, appID, inst)
	free()
	app.AsleepAt = 0
	s.tellNow(ctx, app, nil)
	if _, err = s.waitHealthy(ctx, drv, app, s.hostOf(ctx, app), inst); err != nil {
		slog.Warn("app that slept does not answer", "app", appID, "err", err)
		s.checkSoon()
	}
	return true, err
}

// rest lets apps sleep that nobody has used for long, and wakes those that may not sleep any more.
func (s *Service) rest(apps []core.App) {
	for _, a := range apps {
		switch {
		case a.SleepAfter == 0 && a.AsleepAt == 0:
		case a.Asleep():
			if a.SleepAfter == 0 || s.restless(a) != nil {
				s.wakeSoon(a.ID)
			}
		case a.SleepAfter > 0 && a.Desired == core.StateRunning && a.CurrentID != "" && s.unused(a):
			s.spawn(func() { s.putToSleep(s.base, a.ID) })
		}
	}
}

func (s *Service) wakeSoon(appID string) {
	s.spawn(func() {
		if done, err := s.Awake(s.base, appID); err == nil {
			done()
		}
	})
}

// unused tells whether an app that runs well was left alone for as long as its owner said.
func (s *Service) unused(a core.App) bool {
	d := s.doze(a.ID, false)
	s.mu.Lock()
	defer s.mu.Unlock()
	l, limit := s.laneLocked(a.ID), time.Duration(a.SleepAfter)*time.Minute
	switch {
	case d.InUse(), l.deleted, l.running != nil, l.waiting != nil, l.waking != nil && !l.waking.failed(), l.fixing, l.holds > 0, len(l.runs) > 0:
		return false
	case !l.seen, !l.w.up, l.w.deaths > 0: // one in trouble stays as it is, so that people see it
		return false
	}
	return s.now().Sub(d.LastUse()) >= limit && s.now().Sub(l.w.since) >= limit
}

func (s *Service) putToSleep(ctx context.Context, appID string) {
	l := s.lane(appID)
	select {
	case l.sem <- struct{}{}:
	default:
		return // the next look comes soon
	}
	s.bump(l)
	defer s.release(l)
	app, err := s.st.App(ctx, appID)
	if err != nil || app.Asleep() || app.SleepAfter == 0 || app.Desired != core.StateRunning || app.CurrentID == "" || !s.unused(app) {
		return
	}
	if why, err := s.sleepless(ctx, app); err != nil || why != nil {
		return
	}
	if t, _, err := s.onTrial(ctx, appID); err != nil || t != nil {
		return
	}
	cur, err := s.st.Deployment(ctx, app.CurrentID)
	if err != nil {
		return
	}
	drv, err := s.driver(ctx, app.Place())
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.allowance(app))
	defer cancel()
	d := s.doze(appID, false)
	if err := s.st.SetAppAsleep(ctx, appID, s.now().UnixMilli()); err != nil {
		slog.Warn("app not put to sleep", "app", appID, "err", err)
		return
	}
	d.SetAsleep(true)
	back := func() {
		if err := s.st.SetAppAsleep(ctx, appID, 0); err != nil {
			slog.Error("app is still marked as asleep", "app", appID, "err", err)
			return // the next visitor puts that right
		}
		d.SetAsleep(false)
	}
	if d.InUse() {
		back()
		return
	}
	s.mu.Lock()
	was := core.Instance{Addr: l.target, Ports: l.ports}
	s.mu.Unlock()
	s.point(ctx, appID, core.Instance{})
	if err := s.halt(ctx, drv, cur.InstanceID, s.patience(ctx, appID)); err != nil {
		slog.Warn("app not put to sleep", "app", appID, "err", err)
		s.point(ctx, appID, was)
		back()
		return
	}
	s.mu.Lock()
	l.w = watch{}
	s.mu.Unlock()
	if app, err = s.st.App(ctx, appID); err == nil {
		s.tellNow(ctx, app, nil)
	}
}

// Why an app cannot sleep.
var (
	errSleepNoPage = core.Bad("sleepAfter", "sleep_no_page", core.T(
		"Only an app with a web page can sleep, because a visitor has to wake it. Databases and workers have to stay awake.",
		"Yalnızca web sayfası olan bir uygulama uyuyabilir, çünkü onu bir ziyaretçinin uyandırması gerekir. Veritabanları ve arka planda çalışan uygulamalar uyanık kalmalıdır."))
	errSleepCopies = core.Bad("sleepAfter", "sleep_copies", core.T(
		"An app with several copies or on several machines cannot sleep. Set it to one copy on one machine first.",
		"Birkaç kopyayla ya da birkaç makinede çalışan bir uygulama uyuyamaz. Önce tek makinede tek kopyaya düşürün."))
	errSleepStraight = core.Bad("sleepAfter", "sleep_straight", core.T(
		"The visitors of this app go straight to its server, so Gocker does not see them and could not wake the app for them.",
		"Bu uygulamanın ziyaretçileri doğrudan sunucusuna gidiyor. Gocker onları görmediği için uygulamayı onlar için uyandıramaz."))
	errSleepMachine = core.Bad("sleepAfter", "sleep_machine", core.T(
		"This app may use the machine itself and can have ports of its own there. Whoever uses those could not wake it, so it has to stay awake.",
		"Bu uygulama makinenin kendisini kullanabiliyor ve orada kendi portları olabilir. O portları kullananlar uygulamayı uyandıramaz, bu yüzden uyanık kalmalıdır."))
	errSleepPort = core.Bad("sleepAfter", "sleep_port", core.T(
		"A port of this machine is open for this app. Whoever uses that port could not wake it. Close the port first.",
		"Bu makinenin bir portu bu uygulama için açık. O portu kullananlar uygulamayı uyandıramaz. Önce portu kapatın."))
	errSleepTime = core.Bad("sleepAfter", "sleep_time", core.T(
		"Choose a time from 5 minutes to 7 days.", "5 dakika ile 7 gün arasında bir süre seçin."))
)

// restless tells what in the settings of an app keeps it from sleeping, nil when nothing does.
func (s *Service) restless(a core.App) error {
	switch {
	case !a.Web || a.Port == 0:
		return errSleepNoPage
	case a.Copies > 1 || a.CopiesMax > 1 || len(a.Others()) > 0:
		return errSleepCopies
	case s.fronted(a):
		return errSleepStraight
	case a.Compose.Trusted:
		return errSleepMachine
	}
	return nil
}

// sleepless looks at the open ports too. err tells that this was not possible.
func (s *Service) sleepless(ctx context.Context, a core.App) (why, err error) {
	if why := s.restless(a); why != nil {
		return why, nil
	}
	open, err := s.st.Openings(ctx, a.ID)
	if err == nil && len(open) > 0 {
		why = errSleepPort
	}
	return why, err
}

// checkSleep refuses the wish to let an app sleep when that cannot work. An app that had it before keeps it and stays
// awake, so that this does not stand in the way of other changes; its page says why.
func (s *Service) checkSleep(ctx context.Context, old, now core.App) error {
	if now.SleepAfter == old.SleepAfter || now.SleepAfter == 0 {
		return nil
	}
	if now.SleepAfter < core.MinSleepAfter || now.SleepAfter > core.MaxSleepAfter {
		return errSleepTime
	}
	why, err := s.sleepless(ctx, now)
	return errors.Join(err, why)
}

// sleepNote tells why an app that shall sleep does not.
func (s *Service) sleepNote(ctx context.Context, a core.App) (core.Text, error) {
	if a.SleepAfter == 0 {
		return core.Text{}, nil
	}
	why, err := s.sleepless(ctx, a)
	if err != nil || why == nil {
		return core.Text{}, err
	}
	return messageOf(why), nil
}
