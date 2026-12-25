package backup

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// recoverJobs puts everything in order that was left when Gocker ended in the middle of a job.
func (s *Service) recoverJobs(ctx context.Context) {
	if s.take(ctx) != nil {
		return
	}
	defer s.give()
	left, err := s.records(ctx, `WHERE status='running'`)
	logIf("interrupted backups not read", err)
	var complete []record
	for _, r := range left {
		if s.held(r.ID) {
			continue // somebody began it a moment ago
		}
		if there, err := s.hasFile(r); err != nil {
			logIf("interrupted backup not looked for", err, "backup", r.ID)
		} else if there {
			complete = append(complete, r)
		} else {
			s.interrupted(ctx, r)
		}
	}
	logIf("temporary files not removed", errors.Join(
		sweep(s.folder, workPrefix, s.held),
		sweep(filepath.Clean(s.o.DataDir), restorePrefix, nil)))
	logIf("old notes not removed", s.forgetDeleted(ctx))
	logIf("interrupted restores not told", s.tellLoading(ctx))
	apps, err := s.pausedApps(ctx)
	logIf("paused apps not read", err)
	// After a restart of the whole machine Docker may need some minutes.
	deadline := time.Now().Add(s.tm.bootLimit)
	for id, note := range apps {
		s.recoverApp(ctx, id, note, deadline)
	}
	// Reading whole files takes long, so the apps came first.
	for _, r := range complete {
		s.adoptRunning(ctx, r)
	}
	logIf("list not compared with the folder", s.matchFolder(ctx))
}

func (s *Service) interrupted(ctx context.Context, r record) {
	again := s.interruptedDaily(ctx, r)
	r.Status, r.Note, r.Size, r.SHA256 = statusFailed, textInterrupted, 0, ""
	if again {
		r.Note = textInterruptedAgain
	}
	if err := s.settle(ctx, &r); err != nil {
		logIf("interrupted backup not marked", err, "backup", r.ID)
		return
	}
	logIf("file not removed", s.removeFile(r), "backup", r.ID)
	if !again {
		s.tellFailed(ctx, r.Kind, s.appOf(ctx, r), r.Note, false)
	}
}

// adoptRunning keeps a backup that was complete although nobody wrote that down any more. A file gets its final name
// only once all of it is on the disk.
func (s *Service) adoptRunning(ctx context.Context, r record) {
	_, err := s.read(ctx, &r)
	switch {
	case ctx.Err() != nil:
	case err != nil:
		slog.Warn("backup: interrupted backup is not usable", "backup", r.ID, "err", err)
		s.interrupted(ctx, r)
	default:
		r.Status = statusDone
		if err := s.settle(ctx, &r); err != nil {
			logIf("finished backup not marked", err, "backup", r.ID)
			return
		}
		s.queue(ctx, r, s.appOf(ctx, r))
	}
}

// read checks the file of a backup from its start to its end and fills in the size and the checksum.
func (s *Service) read(ctx context.Context, r *record) (*manifest, error) {
	done := *r
	done.Status = statusDone
	f, err := s.openBackup(done)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if r.SHA256, r.Size, err = sumOf(ctx, f); err != nil {
		return nil, err
	}
	m, err := unpackAgain(ctx, f, r.Kind, nil, func(_ manifestFile, in io.Reader) error {
		if r.Kind == kindPanel {
			return nil // reading it to the end is all there is to check
		}
		return checkVolume(in)
	})
	if err == nil && r.Kind == kindApp && m.App == nil {
		return nil, errDamaged
	}
	if err == nil && r.Kind == kindPanel {
		r.Note = panelNote(m)
	}
	return m, err
}

// recoverApp finishes with an app that was stopped for an interrupted job.
func (s *Service) recoverApp(ctx context.Context, appID string, note paused, deadline time.Time) {
	app, err := s.st.App(ctx, appID)
	if err != nil {
		logIf("paused app not found", err, "app", appID)
		return
	}
	if note.Told { // since we gave up, somebody may have started it: then its data is newer than ours
		if wish, err := s.lastWish(ctx, appID, note.At); err != nil || wish != "" || app.Desired == core.StateRunning {
			logIf("note not removed", errors.Join(err, s.drop(ctx, settingPaused+appID)), "app", appID)
			return
		}
	}
	p := &pause{app: app, note: note, release: func() {}}
	switch {
	case note.Writing:
		if !s.recoverData(ctx, p, deadline) {
			return
		}
	case note.Backup != "":
		logIf("result not saved", s.setNote(ctx, note.Backup, textRestoreInterrupted), "backup", note.Backup)
	}
	err = s.start(ctx, p, func(int) bool { return time.Now().Before(deadline) })
	if err != nil && ctx.Err() == nil && !note.Told {
		s.tellNotBack(ctx, app)
	}
}

// recoverData brings back the data that a restore was replacing. It returns false when the app has to stay stopped.
func (s *Service) recoverData(ctx context.Context, p *pause, deadline time.Time) bool {
	note, app := p.note, p.app
	if note.Undo != "" {
		end := s.hold(note.Undo)
		defer end()
	}
	drv, err := s.driver(app)
	if err != nil {
		err = s.leaveHalf(ctx, p, err, true)
	} else {
		err = s.takeBack(ctx, drv, p, deadline, errors.New("Gocker ended during a restore"))
	}
	half := errors.Is(err, errHalfBack)
	if half && ctx.Err() != nil { // the next start goes on
		p.note = note
		logIf("note not saved", s.remember(ctx, p), "app", app.ID)
		return false
	}
	what, severity := textRestoreUndone, core.SeverityWarning
	if half {
		slog.Error("backup: interrupted restore not undone", "app", app.ID, "err", err)
		what, severity = messageOf(err), core.SeverityCritical
	}
	logIf("result not saved", s.setNote(ctx, note.Backup, what), "backup", note.Backup)
	if !half || !note.Told {
		s.tellRestore(ctx, app, severity, what)
	}
	return !half
}

func (s *Service) hasFile(r record) (bool, error) {
	root, err := s.openFolder()
	if err != nil {
		return false, err
	}
	defer root.Close()
	st, err := root.Lstat(r.File)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil && st.Mode().IsRegular(), err
}

// matchFolder brings the list in line with the folder. The two differ above all after "gocker restore", which brings
// back a list that is as old as that backup.
func (s *Service) matchFolder(ctx context.Context) error {
	entries, err := os.ReadDir(s.folder)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	all, err := s.records(ctx, ``) // after the folder: a file gets its entry first
	if err != nil {
		return err
	}
	files, ids := map[string]bool{}, map[string]bool{}
	for _, r := range all {
		files[r.File], ids[r.ID] = true, true
		lost := r.Status == statusFailed && r.Note.EN == errFileMissing.Message.EN
		if s.held(r.ID) || r.Status != statusDone && !lost {
			continue
		}
		there, err := s.hasFile(r)
		if err != nil {
			return err
		}
		switch {
		case there && lost: // its disk is back
			r.Status, r.Note = statusDone, core.Text{}
		case !there && !lost:
			r.Status, r.Note = statusFailed, errFileMissing.Message
		default:
			continue
		}
		if err := s.amend(ctx, r); err != nil {
			return err
		}
	}
	entries = slices.DeleteFunc(entries, func(e os.DirEntry) bool {
		_, _, id := nameParts(e.Name())
		return id == "" || files[e.Name()] || !e.Type().IsRegular()
	})
	for _, e := range entries {
		if err := s.adoptFile(ctx, e, ids); err != nil {
			return err
		}
	}
	return nil
}

// adoptFile makes an entry for a file that has none.
func (s *Service) adoptFile(ctx context.Context, e os.DirEntry, taken map[string]bool) error {
	slug, mark, id := nameParts(e.Name())
	if taken[id] {
		id = core.NewID("bak")
	}
	taken[id] = true
	r := record{ID: id, Kind: kindPanel, File: e.Name(), Status: statusDone, CreatedBy: foundBy, From: textFound}
	if slug != "" {
		r.Kind = kindApp
	}
	if st, err := e.Info(); err == nil {
		r.CreatedAt = st.ModTime().UnixMilli()
	}
	m, err := s.read(ctx, &r)
	var known *core.Error
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, errFileMissing):
		return nil // deleted a moment ago
	case errors.As(err, &known): // listed all the same, so that somebody sees it and can delete it
		r.Status, r.Note, r.SHA256 = statusFailed, known.Message, ""
		return s.insert(ctx, r)
	case err != nil:
		return err
	}
	if at, err := time.Parse(time.RFC3339, m.Time); err == nil {
		r.CreatedAt = at.UnixMilli()
	}
	switch mark {
	case markDaily:
		r.CreatedBy, r.From = "", core.Text{} // the schedule goes on counting it
	case markSafety:
		r.From = textBeforeRestore
	}
	if m.App != nil {
		r.AppID = m.App.ID
	}
	if mark == markUpload { // what such a file says about its app came from outside
		r.AppID = ""
		apps, err := s.st.Apps(ctx)
		if err != nil {
			return err
		}
		if i := slices.IndexFunc(apps, func(a core.App) bool { return a.Slug == slug }); i >= 0 {
			r.AppID = apps[i].ID
		}
	}
	return s.insert(ctx, r)
}
