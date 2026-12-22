package runtime

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
)

// skipFunc decides about one path (with slashes): leave it out, and for folders whether to look inside anyway.
type skipFunc func(rel string, dir bool) (skip, descend bool)

// writeTree writes the folder root as a tar archive. Links are stored as links and never followed.
func writeTree(ctx context.Context, tw *tar.Writer, root *os.Root, skip skipFunc) error {
	return walkTree(root, ".", func(rel string, d fs.DirEntry) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if skip != nil {
			if out, descend := skip(rel, d.IsDir()); out {
				if d.IsDir() && !descend {
					return fs.SkipDir
				}
				return nil
			}
		}
		return writeEntry(tw, root, rel, d)
	})
}

// walkTree visits everything below dir in the order of the names. fs.WalkDir would refuse names that are not UTF-8,
// which are ordinary on Linux, and with them the whole folder.
func walkTree(root *os.Root, dir string, visit func(rel string, d fs.DirEntry) error) error {
	f, err := root.Open(filepath.FromSlash(dir))
	if errors.Is(err, fs.ErrNotExist) && dir != "." {
		return nil // a folder that was deleted while we were looking; databases do that all the time
	}
	if err != nil {
		return err
	}
	list, err := f.ReadDir(-1)
	if err = errors.Join(err, f.Close()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	slices.SortFunc(list, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	for _, d := range list {
		rel := path.Join(dir, d.Name())
		err := visit(rel, d)
		if err == nil && d.IsDir() {
			err = walkTree(root, rel, visit)
		} else if err == fs.SkipDir {
			err = nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func writeEntry(tw *tar.Writer, root *os.Root, rel string, d fs.DirEntry) error {
	info, err := d.Info()
	if errors.Is(err, fs.ErrNotExist) {
		return nil // deleted while we were looking
	}
	if err != nil {
		return err
	}
	// Owners are left out on purpose: they mean nothing on another machine or inside an image.
	h := &tar.Header{Name: rel, Mode: int64(info.Mode().Perm()), ModTime: info.ModTime()}
	if goruntime.GOOS == "windows" { // it has no execute bit, and scripts would not start without one
		h.Mode = 0o755
	}
	switch {
	case info.IsDir():
		h.Typeflag, h.Name = tar.TypeDir, rel+"/"
		return tw.WriteHeader(h)
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := root.Readlink(filepath.FromSlash(rel))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		h.Typeflag, h.Linkname = tar.TypeSymlink, filepath.ToSlash(relativeLink(root.Name(), rel, target))
		return tw.WriteHeader(h)
	case !info.Mode().IsRegular():
		return nil // sockets, pipes and devices hold no data
	}
	f, err := root.Open(filepath.FromSlash(rel))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if info, err = f.Stat(); err != nil {
		return err
	}
	h.Typeflag, h.Size = tar.TypeReg, info.Size()
	if err := tw.WriteHeader(h); err != nil {
		return err
	}
	// A file that grows meanwhile is cut at the announced size.
	if _, err := io.CopyN(tw, f, h.Size); err != nil {
		return fmt.Errorf("%s changed while it was read: %w", rel, err)
	}
	return nil
}

// relativeLink turns a link with a full path into a relative one when it stays inside dir. The archive is unpacked
// somewhere else, where the full path means nothing.
func relativeLink(dir, rel, target string) string {
	if !filepath.IsAbs(target) {
		return target
	}
	dirs := []string{dir}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dirs = append(dirs, real)
	}
	for _, dir := range dirs {
		if in, err := filepath.Rel(dir, target); err == nil && filepath.IsLocal(in) {
			if out, err := filepath.Rel(filepath.Dir(filepath.FromSlash(rel)), in); err == nil {
				return out
			}
		}
	}
	return target
}

// removeTree deletes a folder, also when tools protected parts of it against writing, as Go does with its modules.
func removeTree(dir string) error {
	if os.RemoveAll(dir) == nil {
		return nil
	}
	_ = filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(name, 0o700)
		}
		return nil
	})
	return os.RemoveAll(dir)
}

var errUnsafePath = errors.New("archive entry leaves its folder")

// entryName returns the clean relative name of an archive entry, "." for the folder itself.
func entryName(name string) (string, error) {
	if strings.ContainsRune(name, 0) || path.IsAbs(name) {
		return "", errUnsafePath
	}
	clean := path.Clean(name)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", errUnsafePath
	}
	return clean, nil
}

// isSparse finds files that claim a size without bringing the bytes. A tiny archive of them could fill the disk.
func isSparse(h *tar.Header) bool {
	if h.Typeflag == tar.TypeGNUSparse {
		return true
	}
	for k := range h.PAXRecords {
		if strings.HasPrefix(k, "GNU.sparse.") {
			return true
		}
	}
	return false
}

// extractVolume unpacks the stored data of an app exactly as it was, with its links and permissions: whatever is
// missing after a restore is lost. Empty and incomplete archives are an error. Links may point anywhere, as the app
// itself could have made them; they are never followed here.
func extractVolume(ctx context.Context, root *os.Root, r io.Reader) error {
	in := &wholeTar{r: r}
	if err := unpack(ctx, root, in, true); err != nil {
		return err
	}
	return in.check()
}

// wholeTar notices archives that were cut off. A tar ends with blocks of zeros; without them the reader of
// the standard library reports a normal end, and half a backup would look like a whole one.
type wholeTar struct {
	r     io.Reader
	zeros int // how many zero bytes were read last, counted up to one block
}

const tarBlock = 512

func (w *wholeTar) Read(p []byte) (int, error) {
	n, err := w.r.Read(p)
	run := 0
	for run < n && p[n-1-run] == 0 {
		run++
	}
	if run == n {
		run += w.zeros
	}
	w.zeros = min(run, tarBlock)
	return n, err
}

func (w *wholeTar) check() error {
	if w.zeros < tarBlock {
		return io.ErrUnexpectedEOF
	}
	return nil
}

// extractTree unpacks a tar archive into root. os.Root makes sure that nothing is written outside,
// not even through a link that came with the archive. Links that point outside are left out.
func extractTree(ctx context.Context, root *os.Root, r io.Reader) error {
	return unpack(ctx, root, r, false)
}

func unpack(ctx context.Context, root *os.Root, r io.Reader, exact bool) error {
	exactly := func(name string, perm fs.FileMode) error { // when a file is created, the system may hold some back
		if !exact || goruntime.GOOS == "windows" {
			return nil
		}
		return root.Chmod(name, perm)
	}
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		name, err := entryName(h.Name)
		if err != nil {
			return err
		}
		if name == "." {
			continue
		}
		if isSparse(h) {
			return fmt.Errorf("sparse file %q is not supported", name)
		}
		local := filepath.FromSlash(name)
		if err := root.MkdirAll(filepath.Dir(local), 0o755); err != nil {
			return err
		}
		perm := fs.FileMode(h.Mode) & fs.ModePerm
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(local, perm|0o700); err != nil {
				return err
			}
			// We have to get into every folder again, to put files there now and to copy them the next time.
			if err := exactly(local, perm|0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := writeFile(root, local, perm|0o600, tr); err != nil {
				return err
			}
			if err := root.Chtimes(local, h.ModTime, h.ModTime); err != nil {
				return err
			}
			if err := exactly(local, perm); err != nil {
				return err
			}
		case tar.TypeSymlink:
			target := filepath.FromSlash(h.Linkname)
			if !exact && (filepath.IsAbs(target) || path.IsAbs(h.Linkname) || !filepath.IsLocal(filepath.Join(filepath.Dir(local), target))) {
				continue
			}
			if err := root.Remove(local); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			if err := root.Symlink(target, local); err != nil {
				return err
			}
		case tar.TypeLink:
			old, err := entryName(h.Linkname)
			if err != nil {
				return err
			}
			if err := root.Link(filepath.FromSlash(old), local); err != nil {
				return err
			}
		}
	}
}

func writeFile(root *os.Root, name string, perm fs.FileMode, r io.Reader) error {
	// Removing first makes sure that we never write through a link or a shared file.
	if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if _, err = io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// isGit keeps the history (and anything a checkout left there) out of builds.
func isGit(rel string) bool { return path.Base(rel) == ".git" }
