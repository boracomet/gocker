package backup

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"slices"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

func (s *Service) arrival(ctx context.Context) (a arrival, there bool, err error) {
	there, err = s.st.Setting(ctx, settingArrival, &a)
	return a, there, err
}

func (s *Service) arrivalView(ctx context.Context, a arrival, locale string) gin.H {
	apps := []gin.H{}
	for _, v := range a.Apps {
		app, err := s.st.App(ctx, v.ID)
		if err != nil {
			continue // deleted since
		}
		apps = append(apps, gin.H{"id": v.ID, "name": app.Name, "state": v.State, "run": v.Run, "error": v.Error.In(locale)})
	}
	return gin.H{"from": a.From, "at": a.At, "done": a.Done, "apps": apps, "standby": a.Standby, "server": a.Old, "wall": a.Wall, "lost": a.Lost}
}

// arrive gives the apps that came with a move their data and publishes them here, one after another.
func (s *Service) arrive(ctx context.Context) {
	a, there, err := s.arrival(ctx)
	logIf("arrival not read", err)
	if !there || a.Done || err != nil || s.take(ctx) != nil {
		return
	}
	defer s.give()
	if a.Standby && !a.Told { // first of all: what follows may have to wait for Docker
		a.Told = true
		logIf("arrival not saved", s.keep(ctx, settingArrival, a))
		s.tookOver(ctx, a)
	}
	deadline := time.Now().Add(s.tm.bootLimit) // Docker may still be starting
	if a.Front {
		if err := s.dropFront(ctx, deadline); err != nil {
			slog.Warn("what answered the visitors here before still runs", "err", err)
		}
		a.Front = false
		logIf("arrival not saved", s.keep(ctx, settingArrival, a))
	}
	if a.Woken {
		logIf("arrival not removed", s.drop(ctx, settingArrival))
		return
	}
	if a.Lost && !a.Listed {
		if err := s.listPlaces(ctx, &a); err != nil {
			slog.Warn("the storage was not looked through", "err", err) // tried again for every app, which says so then
		} else {
			logIf("arrival not saved", s.keep(ctx, settingArrival, a))
		}
	}
	failed := 0
	for i := range a.Apps {
		v := &a.Apps[i]
		if v.State == "done" || a.Standby && v.State == "failed" { // that one waits for somebody to decide
			continue
		}
		err := s.bringUp(ctx, &a, v, deadline)
		if ctx.Err() != nil {
			return // the next start of Gocker goes on
		}
		if v.State, v.Error = "done", (core.Text{}); err != nil {
			slog.Error("an app that came with the panel does not run here yet", "app", v.ID, "err", err)
			v.State, v.Error = "failed", messageOf(err)
			failed++
		}
		logIf("arrival not saved", s.keep(ctx, settingArrival, a))
	}
	a.Done = true
	logIf("arrival not saved", s.keep(ctx, settingArrival, a))
	if failed > 0 && s.o.Notify != nil {
		s.o.Notify.Notify(ctx, core.Event{Kind: core.EventBackupFailed, Severity: core.SeverityWarning, Link: "/settings",
			Title: core.Tf("%d apps do not run on the new computer yet", "%d uygulama yeni bilgisayarda henüz çalışmıyor", failed),
			Body:  core.T("Settings, Panel shows why and lets you try again. Their data is safe.", "Nedenini Ayarlar, Panel bölümü gösterir; oradan yeniden deneyebilirsiniz. Verileri güvende.")})
	}
}

// dropFront removes the container that held the ports 80 and 443 while this machine was a server. The panel answers the
// visitors itself now.
func (s *Service) dropFront(ctx context.Context, deadline time.Time) error {
	d, ok := s.o.Drivers.Get(core.DriverDocker).(interface{ RemoveFront(context.Context) error })
	if !ok {
		return nil
	}
	return s.patiently(deadline, func() error { return d.RemoveFront(ctx) })
}

// patiently tries again while the engine is away.
func (s *Service) patiently(deadline time.Time, f func() error) error {
	for {
		err := f()
		if err == nil || !away(err) || !time.Now().Before(deadline) || !sleep(s.base, s.tm.again) {
			return err
		}
	}
}

func (s *Service) bringUp(ctx context.Context, a *arrival, v *arrivedApp, deadline time.Time) error {
	app, err := s.st.App(ctx, v.ID)
	if errors.Is(err, core.ErrNotFound) {
		return nil // deleted since
	}
	if err != nil {
		return err
	}
	step := func(state string) {
		v.State, v.Error = state, core.Text{}
		logIf("arrival not saved", s.keep(ctx, settingArrival, a))
	}
	dump := false
	if v.Backup != "" && !v.Data {
		step("data")
		if a.Lost {
			if err := s.bringLost(ctx, a, v.Backup, app); err != nil {
				return err
			}
		}
		if dump, err = s.fillNew(ctx, v, app, deadline); err != nil {
			return err
		}
		v.Data = !dump
	}
	if !v.Run {
		return nil
	}
	if app.CurrentID == "" || app.Desired != core.StateRunning { // otherwise somebody was faster
		step("start")
		if err := s.patiently(deadline, func() error { return s.publish(ctx, app.ID, v.Commit) }); err != nil {
			return err
		}
	}
	if s.o.Arrived != nil {
		s.o.Arrived(app)
	}
	if !dump {
		return nil
	}
	step("data")
	if app, err = s.st.App(ctx, app.ID); err != nil {
		return err
	}
	r, err := s.record(ctx, v.Backup)
	if err != nil {
		return err
	}
	notBack, err := s.restoreApp(ctx, r, app, "")
	if err = errors.Join(err, notBack); err == nil {
		v.Data = true
	}
	return err
}

// fillNew writes the data of an app that never ran here. The dump of a database has to wait until the database runs.
func (s *Service) fillNew(ctx context.Context, v *arrivedApp, app core.App, deadline time.Time) (dump bool, err error) {
	r, err := s.record(ctx, v.Backup)
	if err != nil {
		return false, err
	}
	f, err := s.openBackup(r)
	if err != nil {
		return false, err
	}
	defer f.Close()
	m, err := peekAgain(f)
	if err != nil || m.Version == dumpVersion {
		return err == nil, err
	}
	sum, _, err := sumOf(ctx, f)
	if err != nil || sum != r.SHA256 {
		return false, errDamaged.With(err)
	}
	drv, err := s.driver(app)
	if err != nil {
		return false, err
	}
	if err := s.need(s.folder, m.size()); err != nil {
		return false, err
	}
	return false, s.patiently(deadline, func() error { return s.putBack(ctx, drv, app.ID, f) })
}

func peekAgain(f *os.File) (*manifest, error) {
	if _, err := f.Seek(0, 0); err != nil {
		return nil, err
	}
	return peek(f, kindApp)
}

// publish starts the version that ran before and waits until it answers.
func (s *Service) publish(ctx context.Context, appID, commit string) error {
	d, err := s.o.Deployer.Deploy(ctx, core.DeployRequest{AppID: appID, Trigger: core.TriggerArrive, CommitSHA: commit})
	if err != nil {
		return err
	}
	for {
		now, err := s.st.Deployment(ctx, d.ID)
		if err != nil {
			return err
		}
		switch now.Status {
		case core.DeployLive, core.DeployReplaced:
			return nil
		case core.DeployFailed:
			return core.Conflict("not_started", now.Error)
		case core.DeployCanceled, core.DeploySuperseded:
			return core.Conflict("not_started", core.T("Somebody stopped this. Publish the app on its page.", "Bu işlem durduruldu. Uygulamayı kendi sayfasından yayına alın."))
		}
		if !sleep(ctx, s.tm.look) {
			return ctx.Err()
		}
	}
}

// retryArrival takes up again what did not work, for example after Docker was installed.
func (s *Service) retryArrival(c *gin.Context) {
	ctx := c.Request.Context()
	if !s.tryTake() {
		httpx.Fail(c, errBusy)
		return
	}
	a, there, err := s.arrival(ctx)
	if err == nil && there && slices.ContainsFunc(a.Apps, func(v arrivedApp) bool { return v.State == "failed" }) {
		for i := range a.Apps {
			if a.Apps[i].State == "failed" {
				a.Apps[i].State, a.Apps[i].Error = "waiting", core.Text{}
			}
		}
		a.Done = false
		err = s.keep(ctx, settingArrival, a)
	}
	s.give()
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if !s.launch(s.arrive) {
		httpx.Fail(c, errClosing)
		return
	}
	httpx.OK(c, nil)
}

func (s *Service) hideArrival(c *gin.Context) {
	ctx := c.Request.Context()
	if a, there, err := s.arrival(ctx); err != nil {
		httpx.Fail(c, err)
		return
	} else if there && !a.Done {
		httpx.Fail(c, errBusy)
		return
	}
	if err := s.drop(ctx, settingArrival); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, nil)
}
