package backup

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// A copy of files that are still being written, above all of a database, may not work later. So an app is
// stopped while its volumes are read or replaced, and started again afterwards. Only an app that was
// running is started: one that somebody stopped, before or during the job, stays stopped.

// holder is a Deployer that can refuse to start an app, or a new version of it, for as long as a job needs its data.
// Stopping stays possible. Without it the job finds out afterwards and begins again.
type holder interface {
	Hold(appID string) (release func())
}

// pause is an app that holds still.
type pause struct {
	app     core.App
	note    paused
	at      int64  // since when it does
	release func() // others may start it again
}

func (s *Service) remember(ctx context.Context, p *pause) error {
	return s.keep(ctx, settingPaused+p.app.ID, p.note)
}

// pause stops the app. It waits up to patience for a deployment that is on its way. restoring is the backup that
// will be put back, "" when the data is only read.
func (s *Service) pause(ctx context.Context, appID, restoring string, patience time.Duration) (*pause, error) {
	p := &pause{app: core.App{ID: appID}, release: func() {}}
	_, broken, err := s.halfOf(ctx, appID)
	if err == nil && !broken { // an earlier job may still owe it a start; an app with broken data gets none
		var old paused
		_, err = s.st.Setting(ctx, settingPaused+appID, &old)
		p.note.Start, p.note.At = old.Start, old.At
	}
	if err != nil {
		return nil, err
	}
	p.note.Backup = restoring
	err = s.halt(ctx, p, patience)
	switch {
	case err == nil:
		return p, nil
	case errors.Is(err, errDeploying), errors.Is(err, errAppGone): // it was not touched
		return nil, errors.Join(err, s.drop(ctx, settingPaused+appID))
	}
	// It may have been stopped halfway.
	if s.resume(ctx, p) != nil {
		err = explain(err, textNotBack)
	}
	return nil, explain(err, textNoCopy)
}

// halt stops the app and waits until it has ended. Also one that counts as stopped is asked again: it may still be
// writing its files down.
func (s *Service) halt(ctx context.Context, p *pause, patience time.Duration) error {
	id, deadline := p.app.ID, time.Now().Add(patience)
	for {
		// Looked at right before each attempt: a person may have stopped the app while we waited.
		at := core.Now()
		app, err := s.st.App(ctx, id)
		if errors.Is(err, core.ErrNotFound) {
			return errAppGone.With(err)
		}
		if err != nil {
			return err
		}
		wish, err := s.lastWish(ctx, id, p.note.At)
		if err != nil {
			return err
		}
		p.app, p.note.At = app, at
		p.note.Start = app.CurrentID != "" && (app.Desired == core.StateRunning || p.note.Start && wish != wishStop)
		if err := s.remember(ctx, p); err != nil {
			return err
		}
		if app.CurrentID == "" {
			p.at = core.Now()
			return nil
		}
		p.release()
		if h, ok := s.o.Deployer.(holder); ok {
			p.release = sync.OnceFunc(h.Hold(id))
		}
		err = s.o.Deployer.Stop(ctx, id)
		switch {
		case err == nil:
			p.at = core.Now()
			// Read again: a deployment we waited for may have changed the live version.
			if app, err = s.st.App(ctx, id); err == nil {
				p.app = app
			}
			return err
		case hasCode(err, "not_deployed"): // nothing runs, so nothing has to stop
			p.at, p.note.Start = core.Now(), false
			return nil
		case errors.Is(err, core.ErrNotFound):
			p.release()
			return errAppGone.With(err)
		case hasCode(err, "deploying"):
			p.release() // whoever has a newer version may still send it
			if time.Now().Before(deadline) && sleep(ctx, s.tm.again) {
				continue
			}
			return errDeploying
		}
		// The deployer often knows why, e.g. that Docker is not running.
		var known *core.Error
		if !errors.As(err, &known) {
			err = errNotStopped.With(err)
		}
		return err
	}
}

// resume starts the app again if it shall run. This happens in any case, also while Gocker is shutting down.
func (s *Service) resume(ctx context.Context, p *pause) error {
	return s.start(ctx, p, func(tries int) bool { return tries < s.tm.startTries })
}

// start tries until the app runs, again says no, or a deployment takes too long to end. When Gocker shuts
// down first, or Docker stays away, the note about the app stays and the next start of Gocker goes on.
func (s *Service) start(ctx context.Context, p *pause, again func(tries int) bool) error {
	p.release()
	ctx, id := context.WithoutCancel(ctx), p.app.ID
	deadline, boot := time.Now().Add(s.tm.startLimit), time.Now().Add(s.tm.bootLimit)
	for tries := 1; ; tries++ {
		wish, err := s.lastWish(ctx, id, p.note.At)
		logIf("not known whether somebody stopped the app", err, "app", id)
		if !p.note.Start || wish == wishStop {
			logIf("note not removed", s.drop(ctx, settingPaused+id), "app", id)
			return nil
		}
		err = s.o.Deployer.Start(ctx, id)
		switch {
		case err == nil, hasCode(err, "not_deployed"), errors.Is(err, core.ErrNotFound):
			logIf("note not removed", s.drop(ctx, settingPaused+id), "app", id)
			if err == nil {
				logIf("new code not looked for", s.catchUp(ctx, id, p.note.At), "app", id)
			}
			return nil
		case hasCode(err, "deploying") && time.Now().Before(deadline):
			tries = 0 // the new version decides first whether the app runs
		case away(err) && time.Now().Before(boot): // it is being restarted or updated
		case !again(tries):
			slog.Error("backup: app not started again", "app", id, "err", err)
			if away(err) {
				p.note.Told = true
				return errors.Join(err, s.remember(ctx, p))
			}
			return errors.Join(err, s.drop(ctx, settingPaused+id))
		}
		if !sleep(s.base, s.tm.again) {
			return err
		}
	}
}

// away reports whether Docker, or whatever runs the app, did not answer. That often passes.
func away(err error) bool {
	return hasCode(err, "containers_unavailable") || hasCode(err, "driver_unavailable")
}

// catchUp deploys the code that was pushed while the app was stopped for us. A push never starts a stopped app, and
// nobody reports it a second time. Commits from before stay out: somebody may have gone back to an older version.
func (s *Service) catchUp(ctx context.Context, appID string, since int64) error {
	var sha string
	err := s.st.DB.QueryRowContext(ctx, `SELECT h.sha FROM apps a JOIN repos r ON r.id=a.repo_id
		JOIN repo_heads h ON h.repo_id=r.id AND h.branch=CASE a.branch WHEN '' THEN r.default_branch ELSE a.branch END
		JOIN deployments d ON d.id=a.current_id
		WHERE a.id=?1 AND a.source='git' AND a.tag_pattern='' AND a.auto_deploy=1 AND h.seen_at>=?2 AND h.sha<>d.commit_sha
		AND NOT EXISTS (SELECT 1 FROM deployments WHERE app_id=a.id AND commit_sha=h.sha AND created_at>=?2)`, appID, since).Scan(&sha)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err == nil {
		_, err = s.o.Deployer.Deploy(ctx, core.DeployRequest{AppID: appID, Trigger: core.TriggerPoll, CommitSHA: sha})
	}
	return err
}

// undisturbed makes sure that nobody started the app, or a new version of it, since it holds still. One that was
// stopped again counts too: it has worked with the files in between.
func (s *Service) undisturbed(ctx context.Context, p *pause) error {
	app, err := s.st.App(ctx, p.app.ID)
	if errors.Is(err, core.ErrNotFound) {
		return errAppGone.With(err)
	}
	if err != nil {
		return err
	}
	var disturbed bool
	err = s.st.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deployments WHERE app_id=?1 AND (status='starting' OR finished_at>=?2 AND
			(status IN ('live','replaced','failed') OR status='canceled' AND started_at>0 AND artifact<>'')))
		OR EXISTS (SELECT 1 FROM audit_log WHERE target_kind='app' AND target_id=?1 AND at>=?2 AND action IN ('app.start','app.restart'))`, app.ID, p.at).Scan(&disturbed)
	if err != nil {
		return err
	}
	if disturbed || app.Desired != p.app.Desired || app.CurrentID != p.app.CurrentID {
		return errDisturbed
	}
	return nil
}

const wishStop = "app.stop"

// lastWish returns the last thing a person asked for since then: to start, restart or stop the app. The state of the
// app does not tell, because our own stop looks the same.
func (s *Service) lastWish(ctx context.Context, appID string, since int64) (action string, err error) {
	err = s.st.DB.QueryRowContext(ctx, `SELECT action FROM audit_log WHERE target_kind='app' AND target_id=? AND at>=? AND
		action IN ('app.start','app.restart','app.stop') ORDER BY id DESC LIMIT 1`, appID, since).Scan(&action)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return action, err
}

// sleep waits and returns false when ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
