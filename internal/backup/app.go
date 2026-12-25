package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func (s *Service) driver(app core.App) (core.Driver, error) {
	if d := s.o.Drivers.Get(app.Place()); d != nil && s.o.Deployer != nil {
		return d, nil
	}
	return nil, errNoDriver
}

// backupApp copies the volumes of an app into the file of r. notBack tells that the app did not start
// again, which can happen after a good copy as well as after a failed one.
func (s *Service) backupApp(ctx context.Context, r *record, app core.App, patience time.Duration) (notBack, err error) {
	if r.CreatedBy == "" {
		if err := s.worthIt(ctx, app); err != nil {
			return nil, err
		}
	}
	if err := s.need(s.folder, s.guess(ctx, app.ID)); err != nil {
		return nil, err
	}
	switch err := s.backupByDump(ctx, r, app); {
	case err == nil || ctx.Err() != nil || hasCode(err, "no_space"):
		return nil, err
	case !errors.Is(err, errNoDump): // the files are still a good copy, only the app has to stop for them
		slog.Warn("backup: the database did not write its data out, copying its files instead", "app", app.ID, "err", err)
		r.Note = textFilesInstead
	}
	p, err := s.pause(ctx, app.ID, "", patience)
	if err != nil {
		return nil, err
	}
	// The app comes back as soon as its files are read. Compressing them takes much longer and goes on beside it.
	back := make(chan error, 1)
	resume := sync.OnceFunc(func() { go func() { back <- s.resume(ctx, p) }() })
	err = s.saveApp(ctx, r, p.app, func() error {
		defer resume()
		return s.undisturbed(ctx, p)
	})
	resume() // also when it failed before anything was read
	switch {
	case err == nil:
		logIf("note not removed", s.drop(ctx, settingRoom+app.ID))
	case hasCode(err, "no_space"):
		logIf("note not saved", s.keep(ctx, settingRoom+app.ID, s.room()))
	}
	return <-back, err
}

// worthIt stops the schedule from stopping an app every night for a copy that is of no use.
func (s *Service) worthIt(ctx context.Context, app core.App) error {
	h, broken, err := s.halfOf(ctx, app.ID)
	if broken { // it would take the place of a good one
		return explain(s.halfBack(ctx, h.Safety), textNotCopied)
	}
	if err != nil {
		return err
	}
	var last uint64
	if there, err := s.st.Setting(ctx, settingRoom+app.ID, &last); err != nil || !there {
		return err
	}
	if s.room() <= last+last/20 { // the free space always changes a little
		return errTooBig(app.Name)
	}
	return nil
}

// room is how much the data of one app may take. It lies on the disk twice for a while, once inside the backup, and a
// few files with holes in them can be far larger in the copy than they were.
func (s *Service) room() uint64 {
	free, err := s.free(s.folder)
	if err != nil {
		logIf("free space unknown", err)
		return math.MaxInt64
	}
	return (max(free, reserve) - reserve) / 2
}

// guess is how much space the next backup of an app will take, going by the last one: 0 when there is none.
func (s *Service) guess(ctx context.Context, appID string) uint64 {
	r, ok := s.newest(ctx, appID)
	if !ok {
		return 0
	}
	f, err := s.openBackup(r)
	if err != nil {
		return uint64(r.Size)
	}
	defer f.Close()
	m, err := peek(f, kindApp)
	if err != nil {
		return uint64(r.Size)
	}
	return uint64(r.Size) + m.size()
}

// saveApp writes the backup of an app that holds still. copied is called when its volumes are read.
func (s *Service) saveApp(ctx context.Context, r *record, app core.App, copied func() error) error {
	drv, err := s.driver(app)
	if err != nil {
		return err
	}
	return s.save(r, func(w io.Writer, work string) error {
		files, unused, err := s.copyVolumes(ctx, drv, app, work)
		if copied != nil {
			err = errors.Join(err, copied())
		}
		if err != nil {
			return err
		}
		m := newManifest(kindApp, s.now())
		m.App = &manifestApp{ID: app.ID, Slug: app.Slug, Name: app.Name, Driver: app.Driver, Unused: unused}
		m.Note, m.Files = textVolumesNote, files
		return pack(ctx, w, m,
			func(i int) (io.ReadCloser, error) { return os.Open(copyName(work, i)) },
			func(i int) { logIf("temporary file not removed", os.Remove(copyName(work, i))) })
	})
}

// volumes lists the storage of an app. That of a project of several containers is only known where it runs.
func (s *Service) volumes(ctx context.Context, app core.App) ([]core.Volume, error) {
	if app.Driver != core.DriverCompose {
		return s.st.Volumes(ctx, app.ID)
	}
	d, err := s.driver(app)
	if err != nil {
		return nil, err
	}
	k, ok := d.(interface {
		StoredVolumes(ctx context.Context, appID string) ([]string, error)
	})
	if !ok {
		return nil, errNoDriver
	}
	names, err := k.StoredVolumes(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	out := make([]core.Volume, len(names))
	for i, n := range names {
		out[i].Name = n
	}
	return out, nil
}

func copyName(work string, i int) string { return filepath.Join(work, strconv.Itoa(i)+".tar") }

// copyVolumes reads every volume into a file of its own: a tar has to say how long an entry is before its
// content, and plain copying keeps the app stopped for the shortest time. unused are volumes without any data yet.
func (s *Service) copyVolumes(ctx context.Context, drv core.Driver, app core.App, work string) (files []manifestFile, unused []string, err error) {
	vols, err := s.volumes(ctx, app)
	if err != nil {
		return nil, nil, err
	}
	if len(vols) == 0 {
		return nil, nil, errNoStorage
	}
	room := s.room()
	for _, v := range vols {
		if !volumePattern.MatchString(v.Name) {
			return nil, nil, fmt.Errorf("volume name %q", v.Name)
		}
		f, err := s.copyVolume(ctx, drv, app, v.Name, copyName(work, len(files)), room)
		if errors.Is(err, core.ErrNotFound) {
			unused = append(unused, v.Name)
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("volume %s: %w", v.Name, err)
		}
		room -= uint64(f.Size)
		f.Path = v.Path
		files = append(files, f)
	}
	if len(files) == 0 {
		return nil, nil, errNothingStored
	}
	return files, unused, nil
}

func (s *Service) copyVolume(ctx context.Context, drv core.Driver, app core.App, volume, to string, room uint64) (manifestFile, error) {
	ctx, alive, stop := s.stalling(ctx)
	defer stop()
	in, err := drv.ReadVolume(ctx, app.ID, volume)
	if err != nil {
		return manifestFile{}, stalled(ctx, err)
	}
	sum := sha256.New()
	out := &roomWriter{s: s}
	err = createFile(to, func(w io.Writer) error {
		out.w = &atMost{io.MultiWriter(w, sum), room, errTooBig(app.Name)}
		// Checked on the way, so a copy that could never be put back is noticed today and not on the day it is needed.
		return checkVolume(io.TeeReader(&watched{ctxReader{ctx, in}, alive}, out))
	})
	if err = errors.Join(err, in.Close()); err != nil {
		return manifestFile{}, stalled(ctx, err)
	}
	return manifestFile{Name: volumeFile(volume), Size: out.n, SHA256: hex.EncodeToString(sum.Sum(nil)), Volume: volume}, nil
}

// atMost refuses to write more than left bytes.
type atMost struct {
	w    io.Writer
	left uint64
	full error
}

func (a *atMost) Write(p []byte) (int, error) {
	if uint64(len(p)) > a.left {
		return 0, a.full
	}
	a.left -= uint64(len(p))
	return a.w.Write(p)
}
