package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	workPrefix    = ".work-"    // in the backups folder: one folder per job, for everything unfinished
	restorePrefix = ".restore-" // in the data folder: an unpacked panel backup

	reserve    = 256 << 20 // always left free, because a full disk also stops the apps
	checkEvery = 64 << 20  // how much is written between two looks at the free space
)

// save writes the file of a backup: under a temporary name first, and with its checksum taken on the way.
// It fills in the size and the checksum of r. work is a private folder that is deleted afterwards.
func (s *Service) save(r *record, write func(w io.Writer, work string) error) (err error) {
	root, err := s.openFolder()
	if err != nil {
		return err
	}
	defer root.Close()
	work, clean, err := s.workFolder(root, r.ID)
	if err != nil {
		return err
	}
	defer clean()
	const unfinished = "archive"
	sum := sha256.New()
	out := &roomWriter{s: s}
	err = createFile(filepath.Join(s.folder, work, unfinished), func(w io.Writer) error {
		out.w = io.MultiWriter(w, sum)
		return write(out, filepath.Join(s.folder, work))
	})
	if err != nil {
		return err
	}
	if err := root.Rename(filepath.Join(work, unfinished), r.File); err != nil {
		return err
	}
	r.Size, r.SHA256 = out.n, hex.EncodeToString(sum.Sum(nil))
	return syncDir(s.folder)
}

func (s *Service) workFolder(root *os.Root, id string) (name string, clean func(), err error) {
	name = workPrefix + id
	if err := root.Mkdir(name, 0o700); err != nil {
		return "", nil, err
	}
	return name, func() { logIf("temporary files not removed", os.RemoveAll(filepath.Join(s.folder, name))) }, nil
}

// need checks that n bytes fit on the disk and still leave the reserve. An unknown size is no reason to
// refuse: writing stops in time by itself.
func (s *Service) need(dir string, n uint64) error {
	free, err := s.free(dir)
	if err != nil {
		logIf("free space unknown", err, "folder", dir)
		return nil
	}
	if want := n + reserve; free < want || want < n {
		return errNoSpace(free, want)
	}
	return nil
}

// roomWriter counts what is written and stops before the disk is full.
type roomWriter struct {
	s    *Service
	w    io.Writer
	n    int64
	next int64 // look at the free space when n gets here
}

func (r *roomWriter) Write(p []byte) (int, error) {
	if r.n >= r.next {
		if err := r.s.need(r.s.folder, 0); err != nil {
			return 0, err
		}
		r.next = r.n + checkEvery
	}
	n, err := r.w.Write(p)
	r.n += int64(n)
	return n, err
}

// openBackup opens the file of a finished backup.
func (s *Service) openBackup(r record) (*os.File, error) {
	if r.Status != statusDone {
		return nil, errNotReady
	}
	root, err := s.openFolder()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(r.File)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errFileMissing.With(err)
	}
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, errFileMissing.With(errors.Join(err, errors.New("not a regular file")))
	}
	return f, nil
}

// removeFile deletes the file of a backup. One that is already gone is fine.
func (s *Service) removeFile(r record) error {
	if !filePattern.MatchString(r.File) {
		return nil // not a name we ever gave, so not ours to delete
	}
	root, err := s.openFolder()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Remove(r.File); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// sweep deletes folders that an interrupted job left behind.
func sweep(dir, prefix string, keep func(id string) bool) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	for _, e := range entries {
		id, ok := strings.CutPrefix(e.Name(), prefix)
		if ok && e.IsDir() && (keep == nil || !keep(id)) {
			err = errors.Join(err, os.RemoveAll(filepath.Join(dir, e.Name())))
		}
	}
	return err
}

// moving keeps a copy alive as long as its data moves.
type moving struct {
	t     *time.Timer
	limit time.Duration
}

// stalling cancels a copy whose data does not move for too long.
func (s *Service) stalling(ctx context.Context) (_ context.Context, m moving, stop func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	m = moving{time.AfterFunc(s.tm.stall, func() { cancel(errStalled) }), s.tm.stall}
	return ctx, m, func() { m.t.Stop(); cancel(nil) }
}

type watched struct {
	r io.Reader
	m moving
}

func (w *watched) Read(p []byte) (int, error) {
	n, err := w.r.Read(p)
	switch {
	case err != nil:
		w.m.t.Stop() // the driver may still have a lot to do with what it read
	case n > 0:
		w.m.t.Reset(w.m.limit)
	}
	return n, err
}

// stalled returns the reason a copy was given up, which the driver does not know.
func stalled(ctx context.Context, err error) error {
	if err != nil && errors.Is(context.Cause(ctx), errStalled) {
		return errStalled.With(err)
	}
	return err
}
