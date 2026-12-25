package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"slices"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const maxWrites = 3 // how often data is written again because somebody keeps starting the app

// restoreApp puts the volumes of a backup back into app. Before that everything that can be known is checked and
// the current data is saved as a backup of its own. notBack tells that the app did not start again.
func (s *Service) restoreApp(ctx context.Context, r record, app core.App, userID string) (notBack, err error) {
	drv, err := s.driver(app)
	if err != nil {
		return nil, err
	}
	f, err := s.openBackup(r)
	if err != nil {
		return nil, explain(err, textUnchanged)
	}
	defer f.Close() // the same open file is used from the check to the end
	m, err := s.verify(ctx, f, r, app)
	if err != nil {
		return nil, err
	}
	if m.Version == dumpVersion {
		return nil, s.restoreDump(ctx, f, m, app, userID)
	}
	// The current data and the new data both lie on the disk for a while, next to the safety copy.
	if err := s.need(s.folder, 2*m.size()+uint64(r.Size)); err != nil {
		return nil, explain(err, textUnchanged)
	}
	p, err := s.pause(ctx, app.ID, r.ID, 0)
	if err != nil {
		return nil, explain(err, textUnchanged)
	}
	err = s.replace(ctx, drv, f, p, userID)
	if errors.Is(err, errHalfBack) {
		p.release()
		return nil, err
	}
	return s.resume(ctx, p), err
}

// verify reads the whole file and compares it with the checksum we wrote down when it was made, with its
// own manifest and with the rules for volumes.
func (s *Service) verify(ctx context.Context, f io.ReadSeeker, r record, app core.App) (*manifest, error) {
	sum, _, err := sumOf(ctx, f)
	if err != nil {
		return nil, damaged(ctx, err)
	}
	if sum != r.SHA256 {
		return nil, errDamaged.With(errors.New("the file does not match its checksum"))
	}
	dump := false
	return unpackAgain(ctx, f, kindApp, func(m *manifest) error {
		if m.App == nil {
			return errDamaged.With(errors.New("the backup names no app"))
		}
		dump = m.Version == dumpVersion
		return s.volumesExist(ctx, app, m)
	}, func(_ manifestFile, in io.Reader) error {
		if dump {
			return nil // unpack compares the checksum
		}
		return checkVolume(in)
	})
}

func sumOf(ctx context.Context, f io.ReadSeeker) (sum string, n int64, err error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", 0, err
	}
	h := sha256.New()
	n, err = io.Copy(h, ctxReader{ctx, f})
	return hex.EncodeToString(h.Sum(nil)), n, err
}

func unpackAgain(ctx context.Context, f io.ReadSeeker, kind string, accept func(*manifest) error, take func(manifestFile, io.Reader) error) (*manifest, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return unpack(ctx, f, kind, accept, take)
}

// volumesExist refuses to fill storage that the app would never see. When the backup comes from another app, it
// also refuses to leave storage as it is that the backup says nothing about: the two would not fit together.
func (s *Service) volumesExist(ctx context.Context, app core.App, m *manifest) error {
	if m.Version == dumpVersion {
		return s.fits(ctx, m, app)
	}
	vols, err := s.volumes(ctx, app)
	if err != nil {
		return err
	}
	var inApp, inBackup []string // missing there
	for _, f := range m.Files {
		if !slices.ContainsFunc(vols, func(v core.Volume) bool { return v.Name == f.Volume }) {
			inApp = append(inApp, f.Volume)
		}
	}
	for _, v := range vols {
		if m.App.ID != app.ID && !slices.Contains(m.App.Unused, v.Name) && !slices.ContainsFunc(m.Files, func(f manifestFile) bool { return f.Volume == v.Name }) {
			inBackup = append(inBackup, v.Name)
		}
	}
	if len(inApp)+len(inBackup) > 0 {
		return errVolumeMissing(inApp, inBackup)
	}
	return nil
}

// replace changes the data of an app that holds still.
func (s *Service) replace(ctx context.Context, drv core.Driver, f *os.File, p *pause, userID string) error {
	safety, end, err := s.saveCurrent(ctx, p, userID)
	if err != nil {
		return explain(err, textNotSaved)
	}
	defer end()
	// Compressing the copy took a while. Never write under an app that somebody started meanwhile.
	if err := s.undisturbed(ctx, p); err != nil {
		return explain(err, textUnchanged)
	}
	before := p.note
	p.note.Writing, p.note.Undo = true, safety
	if err := s.remember(ctx, p); err != nil {
		p.note = before
		return explain(err, textUnchanged)
	}
	// From here on it is finished, or undone, even when Gocker is asked to stop.
	ctx = context.WithoutCancel(ctx)
	if err := s.write(ctx, drv, f, p); err != nil {
		return s.takeBack(ctx, drv, p, time.Now().Add(s.tm.bootLimit), err)
	}
	h, _, err := s.halfOf(ctx, p.app.ID)
	p.note = paused{Start: p.note.Start || h.Start, At: p.note.At}
	err = errors.Join(err, s.remember(ctx, p))
	if err == nil {
		err = s.drop(ctx, settingHalf+p.app.ID)
	}
	return err
}

// write puts every volume of a verified backup into the app. When somebody started the app meanwhile, it has worked
// with half of the files and may write its own over the others as it ends. So it is stopped and all is written again.
func (s *Service) write(ctx context.Context, drv core.Driver, f io.ReadSeeker, p *pause) error {
	for tries := 1; ; tries++ {
		if err := s.putBack(ctx, drv, p.app.ID, f); err != nil {
			return err
		}
		err := s.undisturbed(ctx, p)
		if !errors.Is(err, errDisturbed) || tries == maxWrites {
			return err
		}
		if err := s.halt(ctx, p, s.tm.stopLimit); err != nil {
			return err
		}
	}
}

func (s *Service) putBack(ctx context.Context, drv core.Driver, appID string, f io.ReadSeeker) error {
	var failed error
	_, err := unpackAgain(ctx, f, kindApp, nil, func(v manifestFile, in io.Reader) error {
		failed = s.writeVolume(ctx, drv, appID, v.Volume, in)
		return failed
	})
	if failed != nil {
		return failed // not a damaged file, which unpack would make of it
	}
	return err
}

func (s *Service) writeVolume(ctx context.Context, drv core.Driver, appID, volume string, in io.Reader) error {
	ctx, alive, stop := s.stalling(ctx)
	defer stop()
	return stalled(ctx, drv.WriteVolume(ctx, appID, volume, &watched{in, alive}))
}

// takeBack brings back the data from before, because cause kept the new data from getting in.
func (s *Service) takeBack(ctx context.Context, drv core.Driver, p *pause, deadline time.Time, cause error) error {
	err := errors.New("nothing was stored before")
	if p.note.Undo != "" { // also when the first volume failed: only this makes the state certain
		err = s.undo(ctx, drv, p, deadline)
	}
	if err != nil {
		return s.leaveHalf(ctx, p, errors.Join(cause, err), away(err))
	}
	return errors.Join(explain(cause, textUndone), s.undone(ctx, p))
}

// undo writes what saveCurrent kept. While Docker is away it tries again until the deadline.
func (s *Service) undo(ctx context.Context, drv core.Driver, p *pause, deadline time.Time) error {
	r, err := s.record(ctx, p.note.Undo)
	if err != nil {
		return err
	}
	f, err := s.openBackup(r)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := s.verify(ctx, f, r, p.app); err != nil {
		return err
	}
	for {
		if err = s.halt(ctx, p, s.tm.stopLimit); err == nil {
			err = s.write(ctx, drv, f, p)
		}
		if !away(err) || !time.Now().Before(deadline) || !sleep(s.base, s.tm.again) {
			return err
		}
	}
}

// undone writes down that the data from before is in place. When that was already broken, by an earlier restore, the
// app stays stopped.
func (s *Service) undone(ctx context.Context, p *pause) error {
	h, broken, err := s.halfOf(ctx, p.app.ID)
	if err == nil && broken && h.Safety == p.note.Undo {
		broken, err = false, s.drop(ctx, settingHalf+p.app.ID)
	}
	p.note = paused{Start: p.note.Start && !broken, At: p.note.At}
	return errors.Join(err, s.remember(ctx, p))
}

// leaveHalf writes down that the data of an app is broken and returns what to tell people. The app stays stopped.
// With later the next start of Gocker tries once more to bring the earlier data back.
func (s *Service) leaveHalf(ctx context.Context, p *pause, cause error, later bool) error {
	if errors.Is(cause, errAppGone) { // deleted in the meantime, and its data with it
		return errAppGone.With(cause)
	}
	h, broken, err := s.halfOf(ctx, p.app.ID)
	if !broken { // otherwise the copy from the first time stays the good one
		h = half{Safety: p.note.Undo, Start: p.note.Start}
		err = errors.Join(err, s.keep(ctx, settingHalf+p.app.ID, h))
	}
	if p.note.Told = true; later {
		err = errors.Join(err, s.remember(ctx, p))
	} else {
		err = errors.Join(err, s.drop(ctx, settingPaused+p.app.ID))
	}
	return s.halfBack(ctx, h.Safety).With(errors.Join(cause, err))
}

// saveCurrent makes a normal backup of what is stored now and returns its ID, or "" when nothing is stored
// yet. The backup cannot be deleted until end is called.
func (s *Service) saveCurrent(ctx context.Context, p *pause, userID string) (id string, end func(), err error) {
	r, end, err := s.begin(ctx, kindApp, p.app, userID, markSafety)
	if err != nil {
		return "", nil, err
	}
	err = s.saveApp(ctx, r, p.app, func() error { return s.undisturbed(ctx, p) })
	id = r.ID
	if errors.Is(err, errNothingStored) {
		id, err = "", s.forget(ctx, r.ID)
	} else {
		err = s.finish(ctx, r, err)
	}
	if err != nil {
		end()
		return "", nil, err
	}
	return id, end, nil
}
