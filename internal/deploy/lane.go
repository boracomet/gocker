package deploy

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/events"
	"github.com/boracomet/gocker/internal/store"
)

// lane keeps everything that happens to one app in order.
type lane struct {
	sem   chan struct{} // held by whoever changes the app's instances; not while a new version is only being built
	wake  chan struct{} // the waiting request changed
	queue sync.Mutex    // held while a request gets its number and its place, so the newest one wins

	// Guarded by Service.mu.
	gen     int // grows whenever sem is taken or given back; tells the periodic check that its picture is old
	running *job
	waiting *job
	working bool // work is running for this lane
	fixing  bool // a repair is on its way
	deleted bool
	holds   int               // backup jobs that work with the app's data: nothing may start it
	target  string            // where the proxy sends traffic, "" = nowhere
	ports   map[string]string // as Instance.Ports
	up      bool              // the instance itself runs, also one without an address
	seen    bool              // the driver told us about this app at least once
	w       watch
	second  string // where the version on trial answers, "" = nowhere
	w2      watch  // the same as w for that version
	copies  copies // more of the live version beside its instance
	load    *load  // how busy they are, only when their number follows that

	away map[string]*copies // those on other machines, by server
	runs []*once            // commands that people run beside the live version

	doze   *core.Doze // nil until somebody needs it, then always the same
	waking *waking    // the app is being woken, or that failed a moment ago
}

// job is one deployment in memory.
type job struct {
	id     string
	d      core.Deployment // belongs to the goroutine that runs it
	builds bool            // needs one of the build slots
	ctx    context.Context
	cancel context.CancelCauseFunc
	done   chan struct{} // closed when it no longer runs

	committed bool      // guarded by Service.mu: traffic is moving, too late to cancel
	after     time.Time // it does not begin before
}

func (s *Service) lane(appID string) *lane {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.laneLocked(appID)
}

func (s *Service) laneLocked(appID string) *lane {
	l := s.lanes[appID]
	if l == nil {
		l = &lane{sem: make(chan struct{}, 1), wake: make(chan struct{}, 1)}
		s.lanes[appID] = l
	}
	return l
}

func (s *Service) acquire(ctx context.Context, l *lane) error {
	s.makeWay(l)
	select {
	case l.sem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	s.bump(l)
	return nil
}

func (s *Service) release(l *lane) {
	s.bump(l)
	<-l.sem
}

func (s *Service) bump(l *lane) {
	s.mu.Lock()
	l.gen++
	s.mu.Unlock()
}

func (s *Service) isBusy(l *lane) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return l.running != nil || l.waiting != nil
}

// Deploy implements core.Deployer: it queues a new version and returns at once.
func (s *Service) Deploy(ctx context.Context, r core.DeployRequest) (*core.Deployment, error) {
	app, err := s.st.App(ctx, r.AppID)
	if err != nil {
		return nil, err
	}
	if automatic(r.Trigger) && app.Desired == core.StateStopped {
		return nil, errStopped
	}
	d := core.Deployment{Trigger: r.Trigger, CreatedBy: r.UserID, InFreeze: r.InFreeze}
	if r.Agreed {
		d.ApprovedBy = r.UserID
	}
	if d.Trigger == "" {
		d.Trigger = core.TriggerManual
	}
	if app.Source == core.SourceGit {
		d.Branch, d.CommitSHA = app.Branch, r.CommitSHA
		if r.Tag != "" {
			d.Branch = core.TagRef + r.Tag
		} else if r.CommitSHA != "" && !automatic(r.Trigger) { // one it had before may lie on no branch
			err := s.st.DB.QueryRowContext(ctx, `SELECT branch FROM deployments WHERE app_id=? AND commit_sha=? AND branch LIKE 'refs/tags/%' ORDER BY number DESC LIMIT 1`, app.ID, r.CommitSHA).Scan(&d.Branch)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
		}
	}
	if d.Trial, err = s.triesFirst(ctx, app, r); err != nil {
		return nil, err
	}
	return s.enqueue(ctx, app, d)
}

// triesFirst tells whether a new version runs beside the live one: because somebody asked for that, or because another
// version is on trial already. Then what was never tried does not go live for everybody.
func (s *Service) triesFirst(ctx context.Context, app core.App, r core.DeployRequest) (bool, error) {
	all, err := s.st.Trials(ctx, app.ID)
	if err != nil {
		return false, err
	}
	if _, there := all[app.ID]; !there && !r.Trial {
		return false, nil
	}
	err = s.mayTry(ctx, app)
	var e *core.Error
	if !r.Trial && !automatic(r.Trigger) && errors.As(err, &e) && e.Code == errTrialData.Code {
		return false, nil // the settings were changed so that no trial is possible any more, and a person publishes them
	}
	return err == nil, err
}

// automatic tells that nobody asked for a deployment by hand. Such a one never starts a stopped app.
func automatic(trigger string) bool {
	return trigger == core.TriggerPush || trigger == core.TriggerPoll || trigger == core.TriggerImage
}

// Rollback implements core.Deployer: it starts an older version again, with today's variables.
func (s *Service) Rollback(ctx context.Context, appID, deploymentID, userID string) (*core.Deployment, error) {
	app, err := s.st.App(ctx, appID)
	if err != nil {
		return nil, err
	}
	old, err := s.st.Deployment(ctx, deploymentID)
	if err != nil {
		return nil, err
	}
	if old.AppID != app.ID {
		return nil, core.ErrNotFound
	}
	if !canRollback(app, old) {
		return nil, errNoRollback
	}
	settings, err := s.st.VersionSettings(ctx, old.ID)
	if err != nil {
		return nil, err
	}
	return s.enqueue(ctx, app, core.Deployment{
		Trigger: core.TriggerRollback, CreatedBy: userID, Artifact: old.Artifact, Settings: settings,
		Branch: old.Branch, CommitSHA: old.CommitSHA, CommitMessage: old.CommitMessage, CommitAuthor: old.CommitAuthor, MadeFor: old.MadeFor,
	})
}

func canRollback(app core.App, d core.Deployment) bool {
	return d.Status == core.DeployReplaced && d.Artifact != "" && d.ID != app.CurrentID && d.ServerID == app.ServerID
}

func (s *Service) enqueue(ctx context.Context, app core.App, d core.Deployment) (*core.Deployment, error) {
	ctx = context.WithoutCancel(ctx)
	l := s.lane(app.ID)
	l.queue.Lock()
	defer l.queue.Unlock()
	s.mu.Lock()
	err := s.shut(l)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}

	d.ID, d.AppID, d.Status, d.CreatedAt = core.NewID("dep"), app.ID, core.DeployQueued, core.Now()
	if d.Trigger != core.TriggerMove {
		d.ServerID = app.ServerID
	}
	if err := s.st.CreateDeployment(ctx, &d); err != nil {
		if store.IsForeignKey(err) { // deleted a moment ago
			return nil, core.ErrNotFound.With(err)
		}
		return nil, err
	}
	j := s.newJob(app, d)
	older, err := s.put(l, j)
	if err != nil {
		s.settle(ctx, j, core.DeployCanceled)
		return nil, err
	}
	if older != nil {
		s.settle(ctx, older, core.DeploySuperseded)
	}
	s.tell(app, stateDeploying, &d)
	return &d, nil
}

func (s *Service) newJob(app core.App, d core.Deployment) *job {
	j := &job{id: d.ID, d: d, builds: (app.HasCode() || app.Source == core.SourceCompose) && d.Artifact == "", done: make(chan struct{})}
	j.ctx, j.cancel = context.WithCancelCause(s.base)
	return j
}

// shut tells why a lane takes no requests any more. Service.mu must be held.
func (s *Service) shut(l *lane) error {
	switch {
	case l.deleted:
		return core.ErrNotFound
	case s.closed:
		return errClosing
	case l.holds > 0:
		return errHeld
	}
	return nil
}

// closing tells why an app takes no new version right now.
func (s *Service) closing(appID string) error {
	l := s.lane(appID)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shut(l)
}

var errHeld = core.Conflict("app_held", core.T(
	"The stored data of this app is being backed up or restored right now. Please wait until that is done; it starts again by itself if it was running.",
	"Şu anda bu uygulamanın saklanan verileri yedekleniyor ya da geri yükleniyor. Lütfen bitmesini bekleyin; çalışıyorduysa kendiliğinden yeniden başlar."))

// Hold keeps an app from being started, also as a new version, until release is called. It may still be stopped. Commands
// that people run beside it are ended.
func (s *Service) Hold(appID string) (release func()) {
	l := s.lane(appID)
	s.mu.Lock()
	l.holds++
	s.mu.Unlock()
	s.endRuns(l)
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		l.holds--
	})
}

func (s *Service) held(appID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.laneLocked(appID).holds > 0
}

// put makes j the request that waits and returns the one it replaces.
func (s *Service) put(l *lane, j *job) (older *job, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.shut(l); err != nil {
		return nil, err
	}
	older, l.waiting = l.waiting, j
	if !l.working {
		l.working = true
		s.wg.Go(func() { s.work(l) })
	}
	l.nudge()
	return older, nil
}

func (l *lane) nudge() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// settle ends a deployment that never started.
func (s *Service) settle(ctx context.Context, j *job, status string) {
	j.cancel(errCanceled)
	d := j.d
	d.Status, d.FinishedAt = status, core.Now()
	s.finish(ctx, d)
	s.announce(ctx, d)
}

// finish saves how a deployment ended. When the database cannot take it, e.g. because the disk is full, the
// periodic check tries again: otherwise the deployment would seem to run until Gocker is restarted.
func (s *Service) finish(ctx context.Context, d core.Deployment) {
	err := s.st.SaveDeployment(context.WithoutCancel(ctx), d)
	if err != nil {
		slog.Error("deployment status not saved, trying again later", "deployment", d.ID, "err", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.unsaved[d.ID] = d
	} else {
		delete(s.unsaved, d.ID)
	}
}

func (s *Service) finishUnsaved(ctx context.Context) {
	s.mu.Lock()
	list := slices.Collect(maps.Values(s.unsaved))
	s.mu.Unlock()
	for _, d := range list {
		s.finish(ctx, d)
	}
}

// work runs the requests of one lane, one after the other, and ends when none is left.
// What still waits when Gocker stops stays queued in the database, and recover puts it back.
func (s *Service) work(l *lane) {
	select {
	case <-s.ready:
	case <-s.base.Done():
		return
	}
	for {
		s.mu.Lock()
		next := l.waiting
		if next == nil || s.closed {
			l.working = false
			s.mu.Unlock()
			return
		}
		builds, wait := next.builds, next.after.Sub(s.now())
		s.mu.Unlock()
		if wait > 0 {
			select {
			case <-time.After(wait):
			case <-l.wake: // replaced or canceled: look again
			case <-s.base.Done():
			}
			continue
		}

		free := func() {}
		if builds {
			select {
			case s.slots <- struct{}{}:
				free = sync.OnceFunc(func() { <-s.slots })
			case <-l.wake: // replaced or canceled: look again
				continue
			case <-s.base.Done():
				continue
			}
		}
		s.mu.Lock()
		j := l.waiting
		if j == nil || j.builds != builds || s.closed {
			s.mu.Unlock()
			free()
			continue
		}
		l.waiting, l.running = nil, j
		s.mu.Unlock()

		asleep, err := s.Awake(j.ctx, j.d.AppID) // a new version takes over from one that runs
		if err != nil {
			slog.Warn("app that sleeps not woken for its new version", "app", j.d.AppID, "err", err)
		}
		d, drv := s.run(l, j, free)
		if asleep != nil {
			asleep()
		}
		free()
		j.cancel(nil)
		again := d.Status == core.DeployQueued
		s.mu.Lock()
		l.running = nil
		over := l.waiting != nil || l.deleted
		if again && !over && !s.closed {
			l.waiting = &job{id: d.ID, d: d, builds: j.builds, done: make(chan struct{}), after: s.now().Add(s.tm.again)}
			l.waiting.ctx, l.waiting.cancel = context.WithCancelCause(s.base)
		}
		s.mu.Unlock()
		close(j.done)
		if again {
			if over {
				j.d = d
				s.settle(context.WithoutCancel(s.base), j, core.DeploySuperseded)
			}
			continue
		}
		s.announce(context.WithoutCancel(s.base), d)
		if drv != nil { // last: whatever goes wrong here must not keep the app busy
			s.pruneOthers(d.AppID) // first: afterwards nobody knows the oldest ones any more
			s.prune(drv, d.AppID, d.ServerID)
		}
	}
}

// commit is the point of no return: after it a deployment can no longer be canceled.
func (s *Service) commit(j *job) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if j.ctx.Err() != nil {
		return context.Cause(j.ctx)
	}
	j.committed = true
	return nil
}

// Cancel stops a deployment that is waiting or running. The version that is live stays live.
func (s *Service) Cancel(ctx context.Context, d core.Deployment) error {
	s.mu.Lock()
	l := s.lanes[d.AppID]
	if l == nil { // nothing happened to the app since Gocker started, but a version can still wait
		l = s.laneLocked(d.AppID)
	}
	if j := l.waiting; j != nil && j.id == d.ID {
		l.waiting = nil
		s.mu.Unlock()
		l.nudge()
		s.settle(context.WithoutCancel(ctx), j, core.DeployCanceled)
		return nil
	}
	if j := l.running; j != nil && j.id == d.ID && !j.committed {
		defer s.mu.Unlock()
		j.cancel(errCanceled)
		return nil
	}
	s.mu.Unlock()
	return s.dismiss(context.WithoutCancel(ctx), l, d.ID)
}

// recover goes on after an earlier run of Gocker: what ran is over, what only waited gets its place back.
// Instances are sorted out by reconcile.
func (s *Service) recover(ctx context.Context) {
	rows, err := s.ids(ctx, `SELECT id FROM deployments WHERE status IN (?,?,?) ORDER BY number`, core.DeployQueued, core.DeployBuilding, core.DeployStarting)
	if err != nil {
		slog.Error("unfinished deployments not read", "err", err)
	}
	if err := s.readUnlaid(ctx); err != nil {
		slog.Error("notes about half started apps not read", "err", err)
	}
	mine := s.queued()
	for _, id := range rows {
		if mine[id] {
			continue
		}
		d, err := s.st.Deployment(ctx, id)
		if err == nil && d.Status == core.DeployStarting {
			err = s.noteUnlaid(ctx, d)
		}
		if err == nil && (d.Status == core.DeployQueued || s.onceMore(ctx, d)) {
			err = s.requeue(ctx, d)
		} else if err == nil {
			d.Status, d.Error, d.FinishedAt = core.DeployFailed, interrupted(d), core.Now()
			s.finish(ctx, d)
			s.announce(ctx, d)
		}
		if err != nil {
			slog.Error("unfinished deployment not sorted out", "deployment", id, "err", err)
		}
	}
	s.sweepWork(mine)
	s.sweepVersions(ctx)
}

// unasked tells whether nobody will ask for a version a second time: a push is reported only once.
func (s *Service) unasked(ctx context.Context, d core.Deployment) bool {
	if d.Trigger == core.TriggerCreate { // the first version of a preview
		app, err := s.st.App(ctx, d.AppID)
		return err == nil && app.Preview.Of != ""
	}
	return automatic(d.Trigger)
}

// tried tells whether such a version has had its second chance. When that is not known, it has.
func (s *Service) tried(ctx context.Context, id string) (yes bool) {
	err := s.st.DB.QueryRowContext(ctx, `SELECT again FROM deployments WHERE id=?`, id).Scan(&yes)
	return yes || err != nil
}

// onceMore gives a version that was cut short its second chance. There is no third one: perhaps it is the version
// that brings the machine down.
func (s *Service) onceMore(ctx context.Context, d core.Deployment) bool {
	if !s.unasked(ctx, d) || s.tried(ctx, d.ID) {
		return false
	}
	_, err := s.st.DB.ExecContext(ctx, `UPDATE deployments SET again=1 WHERE id=?`, d.ID)
	return err == nil
}

// requeue puts a request back that waited when Gocker ended: a push is reported only once, so without this
// its code would never go live. Only the newest request of an app counts.
func (s *Service) requeue(ctx context.Context, d core.Deployment) error {
	app, err := s.st.App(ctx, d.AppID)
	if err != nil {
		return err
	}
	l := s.lane(app.ID)
	l.queue.Lock()
	defer l.queue.Unlock()
	if s.queued()[d.ID] {
		return nil // it came in a moment ago
	}
	var newer bool
	if err := s.st.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deployments WHERE app_id=? AND number>?)`, app.ID, d.Number).Scan(&newer); err != nil {
		return err
	}
	cutShort := d.Status != core.DeployQueued
	d.Status, d.InstanceID, d.InstanceAddr = core.DeployQueued, "", ""
	j := s.newJob(app, d)
	if newer && (cutShort || d.StartedAt == 0) { // else it waited for an approval and somebody just agreed
		s.settle(ctx, j, core.DeploySuperseded)
		return nil
	}
	if cutShort {
		if err := s.st.SaveDeployment(ctx, d); err != nil {
			return err
		}
	}
	older, err := s.put(l, j)
	if older != nil {
		s.settle(ctx, older, core.DeploySuperseded)
	}
	return err
}

// Busy reports whether a version is on its way anywhere.
func (s *Service) Busy() bool { return len(s.queued()) > 0 }

// queued lists the deployments this process knows about.
func (s *Service) queued() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := map[string]bool{}
	for _, l := range s.lanes {
		for _, j := range []*job{l.running, l.waiting} {
			if j != nil {
				ids[j.id] = true
			}
		}
	}
	return ids
}

// ids runs a query that returns one text column.
func (s *Service) ids(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := s.st.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// announce tells every browser and notification channel how a deployment ended.
func (s *Service) announce(ctx context.Context, d core.Deployment) {
	topic := events.DeployTopic(d.ID)
	s.o.Bus.Publish(topic, events.Message{Event: "status", Data: d})
	s.o.Bus.Publish(topic, events.Message{Event: "end", Data: struct{}{}})
	app, err := s.st.App(ctx, d.AppID)
	if err != nil {
		return // deleted in the meantime
	}
	s.tellNow(ctx, app, &d)
	s.markCommit(ctx, app, d)
	s.notifyDeployment(ctx, app, d)
}
