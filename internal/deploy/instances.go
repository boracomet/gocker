package deploy

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// Spare describes the live version of an app, so that a copy of it can be started beside it. Its storage is left out.
func (s *Service) Spare(ctx context.Context, app core.App) (core.InstanceSpec, error) {
	if app.CurrentID == "" {
		return core.InstanceSpec{}, errNotDeployed
	}
	cur, err := s.st.Deployment(ctx, app.CurrentID)
	if err != nil {
		return core.InstanceSpec{}, err
	}
	env, err := s.st.StartEnv(ctx, app)
	if err != nil {
		return core.InstanceSpec{}, err
	}
	spec, err := s.complete(ctx, core.InstanceSpec{App: app, DeploymentID: cur.ID, Artifact: cur.Artifact, Env: env})
	spec.Volumes, spec.Folders = nil, nil // never the real data, also when the code names it
	return spec, err
}

// change runs fn while nothing else can touch the app's instances. It refuses while a deployment is on its way.
func (s *Service) change(ctx context.Context, appID string, fn func(ctx context.Context, drv core.Driver, app core.App, cur *core.Deployment) error) error {
	if _, err := s.st.App(ctx, appID); err != nil {
		return err
	}
	l := s.lane(appID)
	if err := s.acquireIdle(ctx, l); err != nil {
		return err
	}
	defer s.release(l)
	app, err := s.st.App(ctx, appID) // again: it may have changed while we waited
	if err != nil {
		return err
	}
	if app.CurrentID == "" {
		return errNotDeployed
	}
	cur, err := s.st.Deployment(ctx, app.CurrentID)
	if err != nil {
		return err
	}
	// The change is finished even when the browser goes away in the middle of it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.allowance(app))
	defer cancel()
	drv, err := s.driver(ctx, app.Place())
	if err != nil {
		return err
	}
	if err := fn(ctx, drv, app, &cur); err != nil {
		return err
	}
	if app, err = s.st.App(ctx, appID); err == nil {
		s.tellNow(ctx, app, &cur)
	}
	return nil
}

// acquireIdle takes the lane, but does not wait for a deployment that is on its way.
func (s *Service) acquireIdle(ctx context.Context, l *lane) error {
	s.makeWay(l)
	look := time.NewTicker(200 * time.Millisecond)
	defer look.Stop()
	for {
		if s.isBusy(l) {
			return errBusy
		}
		select {
		case l.sem <- struct{}{}:
			s.bump(l)
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-look.C:
		}
	}
}

var textNotStarted = core.T(
	"The app could not be started. Its log may say why; publishing it again often helps.",
	"Uygulama başlatılamadı. Nedenini günlüğü söyleyebilir; yeniden yayına almak çoğu zaman işe yarar.")

// Restart implements core.Deployer. A stopped app is started.
func (s *Service) Restart(ctx context.Context, appID string) error {
	ctx, err := s.fetch(ctx, appID)
	if err != nil {
		return err
	}
	return s.change(ctx, appID, func(ctx context.Context, drv core.Driver, app core.App, cur *core.Deployment) error {
		if s.held(app.ID) {
			return errHeld
		}
		t, second, err := s.onTrial(ctx, app.ID)
		if err != nil {
			return err
		}
		s.hideTrial(app.ID)
		s.point(ctx, app.ID, core.Instance{})
		if err := s.halt(ctx, drv, cur.InstanceID, s.patience(ctx, app.ID)); err != nil {
			return plain(err, "stop_failed", textNotStopped)
		}
		if t != nil { // up starts it again; if it could not be stopped, it just goes on
			_ = s.halt(ctx, drv, second.InstanceID, s.tm.grace)
		}
		if err := s.up(ctx, drv, app, cur); err != nil {
			return err
		}
		s.renewCopies(ctx, drv, app, core.Instance{ID: cur.InstanceID, Addr: cur.InstanceAddr})
		return nil
	})
}

// Start implements core.Deployer.
func (s *Service) Start(ctx context.Context, appID string) error {
	ctx, err := s.fetch(ctx, appID)
	if err != nil {
		return err
	}
	return s.change(ctx, appID, func(ctx context.Context, drv core.Driver, app core.App, cur *core.Deployment) error {
		if s.held(app.ID) {
			return errHeld
		}
		if app.Desired == core.StateRunning {
			if inst, err := s.find(ctx, drv, cur.InstanceID); err == nil && inst != nil && inst.Running {
				return nil
			}
		}
		return s.up(ctx, drv, app, cur)
	})
}

func (s *Service) up(ctx context.Context, drv core.Driver, app core.App, cur *core.Deployment) error {
	inst, err := s.bringUp(ctx, drv, app, cur)
	if err != nil {
		return plain(err, "start_failed", textNotStarted)
	}
	if err := s.st.SetAppDesired(ctx, app.ID, core.StateRunning); err != nil {
		return err
	}
	s.mu.Lock() // somebody took care of it: earlier crashes no longer count
	l := s.laneLocked(app.ID)
	l.w = watching(inst, s.now())
	if l.doze != nil {
		l.doze.SetAsleep(false)
	}
	s.mu.Unlock()
	s.point(ctx, app.ID, inst)
	t, second, err := s.onTrial(ctx, app.ID)
	if err == nil && t != nil {
		err = s.startTrial(ctx, drv, app, &second)
	}
	if err != nil {
		slog.Warn("version on trial not started, trying again later", "app", app.ID, "err", err)
	}
	if app.Several() || len(app.Others()) > 0 {
		s.checkSoon()
	}
	return nil
}

var textNotStopped = core.T(
	"The app could not be stopped. Please try again in a moment.",
	"Uygulama durdurulamadı. Lütfen birazdan tekrar deneyin.")

// Stop implements core.Deployer. The app keeps its data and can be started again.
func (s *Service) Stop(ctx context.Context, appID string) error {
	return s.change(ctx, appID, func(ctx context.Context, drv core.Driver, app core.App, cur *core.Deployment) error {
		t, second, err := s.onTrial(ctx, app.ID)
		if err != nil {
			return err
		}
		// The wish is saved first: an app may need long to end, and code pushed meanwhile must not start it again.
		if err := s.st.SetAppDesired(ctx, app.ID, core.StateStopped); err != nil {
			return err
		}
		s.hideTrial(app.ID)
		copies, away := s.setCopies(app.ID, nil), s.setAway(app.ID, nil)
		s.point(ctx, app.ID, core.Instance{})
		s.endCopies(ctx, drv, copies)
		s.endAway(ctx, app, away)
		if t != nil { // it comes back when the app is started
			if err := s.halt(ctx, drv, second.InstanceID, s.tm.grace); err != nil {
				slog.Warn("version on trial still runs, trying again later", "app", app.ID, "err", err)
			}
		}
		if err := s.halt(ctx, drv, cur.InstanceID, s.tm.dataGrace); err != nil {
			if back := s.st.SetAppDesired(context.WithoutCancel(ctx), app.ID, app.Desired); back != nil {
				slog.Error("app is still marked as stopped", "app", app.ID, "err", back)
			}
			return plain(err, "stop_failed", textNotStopped)
		}
		return nil
	})
}

// list asks a driver what runs. One that does not answer in time counts as not reachable.
func (s *Service) list(ctx context.Context, drv core.Driver) ([]core.Instance, error) {
	ctx, cancel := context.WithTimeout(ctx, s.tm.ask)
	defer cancel()
	return drv.List(ctx)
}

// find returns one instance, or nil when it does not exist.
func (s *Service) find(ctx context.Context, drv core.Driver, id string) (*core.Instance, error) {
	all, err := s.list(ctx, drv)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].ID == id {
			return &all[i], nil
		}
	}
	return nil, nil
}

// allowance is how long a change of a running app may take. Several containers wait for each other.
func (s *Service) allowance(app core.App) time.Duration {
	if app.Driver == core.DriverCompose {
		return 2*time.Minute + 4*s.tm.launch
	}
	return 2 * time.Minute
}

func (s *Service) launch(ctx context.Context, drv core.Driver, spec core.InstanceSpec) (core.Instance, error) {
	return s.launchTo(ctx, drv, spec, nil)
}

// teller is a driver that has something to say while it starts an app.
type teller interface {
	StartLogged(ctx context.Context, spec core.InstanceSpec, log io.Writer) (core.Instance, error)
}

func (s *Service) launchTo(ctx context.Context, drv core.Driver, spec core.InstanceSpec, log io.Writer) (core.Instance, error) {
	limit := s.tm.launch
	if spec.App.Driver == core.DriverCompose { // its parts wait for each other
		limit *= 3
	}
	spec, err := s.complete(ctx, spec)
	if err != nil {
		return core.Instance{}, err
	}
	if err := s.notePastSecrets(ctx, spec.App.ID, spec.Env); err != nil {
		return core.Instance{}, err
	}
	s.cross(ctx, drv, spec, log)
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	if t, ok := drv.(teller); ok && log != nil {
		return t.StartLogged(ctx, spec, log)
	}
	return drv.Start(ctx, spec)
}

// take removes an instance. What it wrote stays readable.
func (s *Service) take(ctx context.Context, drv core.Driver, id string) error {
	s.keepOutput(ctx, drv, id, "")
	ctx, cancel := context.WithTimeout(ctx, s.tm.remove)
	defer cancel()
	return drv.Remove(ctx, id)
}

// halt stops an instance. One that is already gone or stopped is fine.
func (s *Service) halt(ctx context.Context, drv core.Driver, id string, grace time.Duration) error {
	if id == "" {
		return nil
	}
	sctx, cancel := context.WithTimeout(ctx, grace+s.tm.remove)
	defer cancel()
	err := drv.Stop(sctx, id, grace)
	if err == nil {
		return nil
	}
	if inst, lerr := s.find(ctx, drv, id); lerr == nil && (inst == nil || !inst.Running) {
		return nil
	}
	return err
}

// patience is how long an app may take to end before it is killed. One that keeps data, above all a database,
// has to write everything down first.
func (s *Service) patience(ctx context.Context, appID string) time.Duration {
	app, err := s.st.App(ctx, appID)
	if err != nil || app.Driver == core.DriverCompose { // its storage is described in its own file
		return s.tm.dataGrace
	}
	folders, ferr := s.st.HostFolders(ctx, appID)
	if vols, err := s.st.Volumes(ctx, appID); err == nil && len(vols) == 0 && ferr == nil && !writes(folders) {
		return s.tm.grace
	}
	return s.tm.dataGrace
}

var errNotAlone = core.Conflict("still_running", core.T(
	"Another copy of this app is still running and could not be ended. Two copies at the same time would damage its stored data, so nothing was started. Please try again in a moment; if it stays like this, restart this machine.",
	"Bu uygulamanın başka bir kopyası hâlâ çalışıyor ve kapatılamadı. Aynı anda iki kopya saklanan verilere zarar verir, bu yüzden hiçbir şey başlatılmadı. Lütfen birazdan tekrar deneyin; böyle kalırsa bu makineyi yeniden başlatın."))

// alone removes every instance of an app that keeps data, except keep. It comes before every start of such an app:
// two writers can damage a database for good, so when one may still run, nothing is started. The lane must be held.
func (s *Service) alone(ctx context.Context, drv core.Driver, appID string, data bool, keep string) error {
	if !data {
		return nil
	}
	all, err := s.list(ctx, drv)
	if err != nil {
		return core.Unavailable("driver_unavailable", downText(core.DriverStatus{})).With(err)
	}
	for _, i := range all {
		if i.AppID != appID || i.ID == keep {
			continue
		}
		alive := s.halt(ctx, drv, i.ID, s.tm.dataGrace)
		err := s.take(ctx, drv, i.ID) // ends it too
		if err != nil && alive != nil {
			return errNotAlone.With(errors.Join(alive, err))
		}
		if err != nil {
			slog.Warn("ended copy not removed, trying again later", "app", appID, "instance", i.ID, "err", err)
		}
	}
	return nil
}

// bringUp runs the live version again, from its stopped instance or, when that is gone, from its artifact.
// It remembers the new address: the port on this machine may be another one now. The lane must be held.
func (s *Service) bringUp(ctx context.Context, drv core.Driver, app core.App, cur *core.Deployment) (core.Instance, error) {
	vols, err := s.st.Volumes(ctx, app.ID)
	if err != nil {
		return core.Instance{}, err
	}
	if err := s.alone(ctx, drv, app.ID, s.keepsData(ctx, drv, app.ID, cur.Artifact, vols), cur.InstanceID); err != nil {
		return core.Instance{}, err
	}
	inst, err := s.revive(ctx, drv, app, cur, vols)
	if err != nil {
		return inst, err
	}
	s.remember(ctx, cur, inst)
	s.mu.Lock()
	l := s.laneLocked(app.ID)
	l.w.instance, l.w.restarts, l.w.up, l.w.since, l.w.why = inst.ID, inst.Restarts, true, s.now(), core.Text{}
	s.mu.Unlock()
	return inst, nil
}

// revive starts the stopped instance of a version, or makes a new one from its artifact when that is gone.
func (s *Service) revive(ctx context.Context, drv core.Driver, app core.App, cur *core.Deployment, vols []core.Volume) (core.Instance, error) {
	inst, err := core.Instance{}, error(core.ErrNotFound)
	if !s.isUnlaid(app.ID) {
		inst, err = drv.StartExisting(ctx, cur.InstanceID)
	}
	if err != nil {
		// Of several containers some may be missing; then the stored version brings them back.
		there, lerr := s.find(ctx, drv, cur.InstanceID)
		if lerr != nil || cur.Artifact == "" || (there != nil && app.Driver != core.DriverCompose) {
			return inst, err
		}
		env, eerr := s.st.StartEnv(ctx, app)
		if eerr == nil {
			eerr = s.addLiveSecrets(ctx, app.ID, env)
		}
		if eerr != nil {
			return inst, eerr
		}
		if inst, err = s.launch(ctx, drv, core.InstanceSpec{App: app, DeploymentID: cur.ID, Artifact: cur.Artifact, Env: env, Volumes: vols}); err != nil {
			return inst, err
		}
		s.setUnlaid(ctx, app.ID, false)
	}
	return inst, nil
}

// fetch downloads the image of the live version again when somebody cleaned it away. That may take far longer than a
// start, so it comes before the time for that begins to run, and before anything is stopped.
func (s *Service) fetch(ctx context.Context, appID string) (context.Context, error) {
	app, err := s.st.App(ctx, appID)
	if err != nil || app.CurrentID == "" || app.HasCode() || app.Driver != core.DriverDocker {
		return ctx, err
	}
	cur, err := s.st.Deployment(ctx, app.CurrentID)
	if err != nil {
		return ctx, err
	}
	drv := s.o.Drivers.Get(app.Place())
	m, ok := drv.(mover)
	if !ok {
		return ctx, nil
	}
	ask, stop := context.WithTimeout(ctx, s.tm.ask)
	defer stop()
	if inst, err := s.find(ask, drv, cur.InstanceID); err != nil || inst != nil {
		return ctx, nil // it needs no image, or starting it says what is wrong
	}
	if has, err := m.HasImage(ask, cur.Artifact); err != nil || has {
		return ctx, nil
	}
	ctx = context.WithoutCancel(ctx) // the app starts even when the browser goes away meanwhile
	pull, cancel := context.WithTimeout(ctx, s.tm.build)
	defer cancel()
	defer context.AfterFunc(s.base, cancel)()
	_, err = drv.Pull(pull, cur.Artifact, io.Discard)
	return ctx, err
}

// The containers of a compose app are changed in place and do not say which version they are from. When Gocker ends in
// the middle of that, they may be from one that never went live. Then the live version has to be laid over them.

const keyUnlaid = "deploy.unlaid:" // + app ID

func (s *Service) isUnlaid(appID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unlaid[appID]
}

func (s *Service) setUnlaid(ctx context.Context, appID string, on bool) {
	s.mu.Lock()
	was := s.unlaid[appID]
	if on {
		s.unlaid[appID] = true
	} else {
		delete(s.unlaid, appID)
	}
	s.mu.Unlock()
	if was == on {
		return
	}
	err := error(nil)
	if on {
		err = s.st.SetSetting(ctx, keyUnlaid+appID, true)
	} else {
		_, err = s.st.DB.ExecContext(ctx, `DELETE FROM settings WHERE key=?`, keyUnlaid+appID)
	}
	if err != nil {
		slog.Warn("note about the containers of an app not saved", "app", appID, "err", err)
	}
}

// noteUnlaid is for a version that was being started when Gocker ended.
func (s *Service) noteUnlaid(ctx context.Context, d core.Deployment) error {
	app, err := s.st.App(ctx, d.AppID)
	if err == nil && app.Driver == core.DriverCompose && app.CurrentID != "" && d.ServerID == app.ServerID {
		s.setUnlaid(ctx, app.ID, true)
	}
	return err
}

func (s *Service) readUnlaid(ctx context.Context) error {
	keys, err := s.ids(ctx, `SELECT key FROM settings WHERE key LIKE ?`, keyUnlaid+"%")
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range keys {
		s.unlaid[strings.TrimPrefix(k, keyUnlaid)] = true
	}
	return err
}

// remember saves where a version runs now.
func (s *Service) remember(ctx context.Context, cur *core.Deployment, inst core.Instance) {
	if cur.InstanceID == inst.ID && cur.InstanceAddr == inst.Addr {
		return
	}
	cur.InstanceID, cur.InstanceAddr = inst.ID, inst.Addr
	if _, err := s.st.DB.ExecContext(ctx, `UPDATE deployments SET instance_id=?, instance_addr=? WHERE id=?`, inst.ID, inst.Addr, cur.ID); err != nil {
		slog.Error("new address not saved", "deployment", cur.ID, "err", err)
	}
}

// retire removes the old version after it had time to finish its requests.
func (s *Service) retire(drv core.Driver, id string) {
	s.mu.Lock()
	s.draining[id] = true
	s.mu.Unlock()
	remove := func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(s.base), 30*time.Second+keepTime)
		defer cancel()
		_ = s.halt(ctx, drv, id, s.tm.grace) // it is removed either way
		if err := s.take(ctx, drv, id); err != nil {
			slog.Warn("old version not removed, trying again later", "instance", id, "err", err)
		}
		s.mu.Lock()
		delete(s.draining, id)
		s.mu.Unlock()
	}
	ok := s.spawn(func() {
		t := time.NewTimer(s.tm.drain)
		defer t.Stop()
		select {
		case <-t.C:
		case <-s.base.Done():
		}
		remove()
	})
	if !ok {
		remove()
	}
}

// Delete removes an app: a deployment on its way is canceled, then instances, stored versions and routes go.
// Stored data goes only with withData.
func (s *Service) Delete(ctx context.Context, app core.App, withData bool) error {
	_, err := s.deleteFrom(ctx, app, withData, false)
	return err
}

// deleteFrom does that. gone: when the server of the app does not answer, the app is forgotten all the same. later are
// the servers on which something of it goes as soon as they answer again.
func (s *Service) deleteFrom(ctx context.Context, app core.App, withData, gone bool) (later []string, err error) {
	l := s.lane(app.ID)
	s.mu.Lock()
	if l.deleted {
		s.mu.Unlock()
		return nil, core.ErrNotFound
	}
	l.deleted = true // from here on no new deployment gets in
	waiting, running := l.waiting, l.running
	l.waiting = nil
	s.mu.Unlock()
	l.nudge()
	s.endRuns(l)
	done := false
	defer func() {
		if !done {
			s.mu.Lock()
			l.deleted = false
			s.mu.Unlock()
		}
	}()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	defer cancel()
	if waiting != nil {
		s.settle(ctx, waiting, core.DeployCanceled)
	}
	wait, stop := context.WithTimeout(ctx, time.Minute)
	defer stop()
	if running != nil {
		running.cancel(errCanceled) // too late is fine too: then we remove what it started
		select {
		case <-running.done:
		case <-wait.Done():
			return nil, errBusy.With(wait.Err())
		}
	}
	if err := s.acquire(wait, l); err != nil {
		return nil, errBusy.With(err)
	}
	defer s.release(l)
	err = s.removeAll(ctx, app, withData)
	if err != nil && gone && app.ServerID != "" {
		if !s.canAsk(ctx, app.Place()) {
			err = nil
			if app.Compose.Project == "" { // else it goes on without us
				later = append(later, app.ServerID)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	if withData {
		later = append(later, s.dropLeft(ctx, app.ID)...)
	}
	if app.Driver == core.DriverDocker {
		later = append(later, s.removeAway(ctx, app)...)
	}
	logs, err := s.ids(ctx, `SELECT id FROM deployments WHERE app_id=?`, app.ID)
	if err != nil {
		return nil, err
	}
	names, err := s.st.Domains(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	slices.Sort(later)
	later = slices.Compact(later)
	if _, err := s.st.DB.ExecContext(ctx, `UPDATE left_behind SET driver=?, drop_data=0 WHERE app_id=?`, app.Driver, app.ID); err != nil {
		return nil, err
	}
	s.noteGone(ctx, app, later, withData) // first: nobody could tell any more afterwards
	s.noteLeaving(names)
	if err := s.st.DeleteApp(ctx, app.ID); err != nil {
		return nil, err
	}
	done = true
	s.endShare(app.ID)
	for _, id := range logs {
		s.removeLog(id)
	}
	s.dropOutput(app.ID)
	s.forgetApp(ctx, app.ID)
	s.mu.Lock()
	delete(s.lanes, app.ID)
	delete(s.looks, app.ID)
	s.mu.Unlock()
	s.applyRoutes(ctx)
	s.leadNoLonger(names)
	if app.Source == core.SourceUpload {
		s.o.Code.TidyUploads(ctx)
	}
	s.tell(app, stateDeleted, nil) // open lists drop it
	return later, nil
}

// canAsk tells whether a machine can be asked what runs there.
func (s *Service) canAsk(ctx context.Context, place string) bool {
	drv, err := s.driver(ctx, place)
	if err == nil {
		_, err = s.list(ctx, drv)
	}
	return err == nil
}

// removeAll takes away what the driver holds for an app.
func (s *Service) removeAll(ctx context.Context, app core.App, withData bool) error {
	artifacts, err := s.ids(ctx, `SELECT DISTINCT artifact FROM deployments WHERE app_id=? AND server_id=? AND artifact<>''`, app.ID, app.ServerID)
	if err != nil {
		return err
	}
	var started bool
	if err := s.st.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deployments WHERE app_id=? AND started_at>0)`, app.ID).Scan(&started); err != nil {
		return err
	}
	if !started {
		return nil // the driver never heard of it
	}
	drv, err := s.driver(ctx, app.Place())
	if err != nil {
		if len(artifacts) == 0 && app.CurrentID == "" {
			return nil // nothing was ever built, so nothing is left behind
		}
		return core.Unavailable("driver_unavailable", join(messageOf(err), core.T(
			"Then delete the app again, so nothing is left behind.",
			"Ardından uygulamayı yeniden silin, böylece geride bir şey kalmaz."))).With(err)
	}
	// If we have to stop halfway, the periodic check must not start it again.
	if err := s.st.SetAppDesired(ctx, app.ID, core.StateStopped); err != nil {
		return err
	}
	s.point(ctx, app.ID, core.Instance{})
	failed := core.T("Not everything could be removed, so the app is still listed. Please try again in a moment.",
		"Her şey kaldırılamadı, bu yüzden uygulama hâlâ listede. Lütfen birazdan tekrar deneyin.")
	all, err := s.list(ctx, drv)
	if err != nil {
		return plain(err, "delete_failed", failed)
	}
	grace := s.patience(ctx, app.ID)
	for _, i := range all {
		if i.AppID != app.ID || app.Compose.Project != "" { // a project that existed before us goes on without us
			continue
		}
		_ = s.halt(ctx, drv, i.ID, grace) // Remove ends it if this did not
		if err := s.take(ctx, drv, i.ID); err != nil {
			return plain(err, "delete_failed", failed)
		}
	}
	if withData {
		names, err := s.everyVolume(ctx, app.ID)
		if err != nil {
			return err
		}
		for _, name := range names {
			if err := drv.RemoveVolume(ctx, app.ID, name); err != nil {
				return plain(err, "delete_failed", failed)
			}
		}
		if app.Driver == core.DriverCompose && app.Compose.Project == "" { // only the driver knows its storage
			if err := s.dropData(ctx, drv, app.ID, app.ServerID); err != nil {
				return plain(err, "delete_failed", failed)
			}
		}
		if k, ok := drv.(dataKeeper); ok {
			if err := k.RemoveData(ctx, app.ID); err != nil {
				return plain(err, "delete_failed", failed)
			}
		}
	}
	for _, a := range artifacts {
		s.dropArtifact(ctx, drv, app.ID, app.ServerID, a)
	}
	return nil
}
