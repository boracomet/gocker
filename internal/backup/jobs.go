package backup

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// runBackup makes the backup that begin wrote down and tells people when it did not work.
func (s *Service) runBackup(ctx context.Context, r *record, app core.App, patience time.Duration) error {
	var notBack, err error
	if r.Kind == kindPanel {
		var note core.Text
		err = s.save(r, func(w io.Writer, work string) (err error) {
			note, err = s.writePanel(ctx, w, work, dailyCode)
			return err
		})
		if err == nil {
			r.Note = note
		}
	} else {
		notBack, err = s.backupApp(ctx, r, app, patience)
		if notBack != nil && err != nil {
			err = explain(err, textNotBack)
		} else if notBack != nil {
			r.Note = join(r.Note, textNotBack)
		}
	}
	if notBack == nil && r.CreatedBy == "" && hasCode(err, errNothingStored.Code) {
		if _, had := s.newest(ctx, app.ID); !had { // nothing to copy yet is no reason to wake anybody
			return errors.Join(err, s.forget(context.WithoutCancel(ctx), r.ID))
		}
	}
	err = s.finish(ctx, r, err)
	bg := context.WithoutCancel(ctx)
	switch {
	case ctx.Err() != nil: // the next start of Gocker goes on and tells people
	case err != nil:
		if notBack != nil || r.CreatedBy != "" || s.news(r.Kind+app.ID) {
			s.tellFailed(bg, r.Kind, app, messageOf(err), notBack != nil)
		}
	case notBack != nil:
		s.tellNotBack(bg, app)
	case r.Note.EN == textFilesInstead.EN && r.CreatedBy == "" && !s.saidBefore(bg, *r):
		s.notify(bg, core.Event{Severity: core.SeverityWarning, AppID: app.ID, Body: r.Note,
			Title: core.Tf("%s has to stop for its backup", "%s yedeklenirken durmak zorunda kalıyor", app.Name)})
	}
	logIf("old entries not removed", s.tidy(bg, r.Kind, r.AppID), "kind", r.Kind, "app", r.AppID)
	return err
}

// saidBefore tells whether the daily backup before this one had the same note.
func (s *Service) saidBefore(ctx context.Context, r record) bool {
	all, err := s.records(ctx, `WHERE kind=? AND app_id=? AND id<>? AND status='done' AND created_by='' ORDER BY rowid DESC LIMIT 1`, r.Kind, r.AppID, r.ID)
	return err == nil && len(all) == 1 && strings.HasPrefix(all[0].Note.EN, r.Note.EN)
}

// finish writes down how a backup ended. It returns err, or why a good backup cannot be kept.
func (s *Service) finish(ctx context.Context, r *record, err error) error {
	if err != nil && ctx.Err() != nil {
		return err // Gocker is stopping; the row still says running, so its next start cleans up
	}
	ctx = context.WithoutCancel(ctx)
	if err == nil {
		r.Status = statusDone
		if err = s.settle(ctx, r); err == nil {
			s.queue(ctx, *r, s.appOf(ctx, *r))
			return nil
		}
	}
	slog.Error("backup failed", "backup", r.ID, "kind", r.Kind, "app", r.AppID, "err", err)
	r.Status, r.Note, r.Size, r.SHA256 = statusFailed, messageOf(err), 0, ""
	logIf("file not removed", s.removeFile(*r), "backup", r.ID)
	logIf("result not saved", s.settle(ctx, r), "backup", r.ID)
	return err
}

// runRestore puts an app backup back into app. Its result is shown next to that backup.
func (s *Service) runRestore(ctx context.Context, r record, app core.App, userID string) error {
	logIf("old result not cleared", s.setNote(ctx, r.ID, core.Text{}), "backup", r.ID)
	notBack, err := s.restoreApp(ctx, r, app, userID)
	var note core.Text
	switch {
	case err != nil && errors.Is(err, context.Canceled):
		note = textRestoreInterrupted
	case err != nil:
		note = messageOf(err)
		slog.Error("restore failed", "backup", r.ID, "app", app.ID, "err", err)
	}
	if notBack != nil && ctx.Err() == nil {
		note = join(note, textNotBack)
	}
	ctx = context.WithoutCancel(ctx)
	logIf("result not saved", s.setNote(ctx, r.ID, note), "backup", r.ID)
	logIf("old entries not removed", s.tidy(ctx, kindApp, app.ID), "app", app.ID)
	if note.IsZero() {
		return nil
	}
	severity := core.SeverityWarning
	if notBack != nil || errors.Is(err, errHalfBack) {
		severity = core.SeverityCritical // the app is not running
	}
	s.tellRestore(ctx, app, severity, note)
	return errors.Join(err, notBack)
}

func (s *Service) tellRestore(ctx context.Context, app core.App, severity string, what core.Text) {
	s.notify(ctx, core.Event{Severity: severity, AppID: app.ID, Body: what, Title: core.Tf(
		"%s: the restore needs your attention", "%s: geri yükleme ilginizi bekliyor", app.Name)})
}

func (s *Service) tellFailed(ctx context.Context, kind string, app core.App, why core.Text, down bool) {
	e := core.Event{Severity: core.SeverityWarning, AppID: app.ID, Body: why}
	if down {
		e.Severity = core.SeverityCritical
	}
	if kind == kindPanel {
		e.Title = core.T("The panel could not be backed up", "Panel yedeklenemedi")
	} else {
		e.Title = core.Tf("%s could not be backed up", "%s yedeklenemedi", app.Name)
	}
	s.notify(ctx, e)
}

func (s *Service) tellNotBack(ctx context.Context, app core.App) {
	s.notify(ctx, core.Event{Severity: core.SeverityCritical, AppID: app.ID, Body: textNotBack,
		Title: core.Tf("%s did not start again after its backup", "%s yedeklendikten sonra yeniden başlamadı", app.Name)})
}

// appOf returns the app of a backup, or what is still known about one that was deleted.
func (s *Service) appOf(ctx context.Context, r record) core.App {
	if r.Kind == kindPanel {
		return core.App{}
	}
	app, err := s.st.App(ctx, r.AppID)
	if err != nil {
		return deletedApp(r)
	}
	return app
}

// deletedApp has no slug, which is how may recognises it.
func deletedApp(r record) core.App {
	slug, _, _ := nameParts(r.File)
	return core.App{ID: r.AppID, Name: slug}
}
