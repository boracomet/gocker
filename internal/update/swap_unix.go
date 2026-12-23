//go:build !windows

package update

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/boracomet/gocker/internal/listen"
)

// replace puts file in the place of exe in one step and keeps the old program beside it.
func replace(file, exe string) error {
	old := beside(exe, "old")
	if err := os.Remove(old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if os.Link(exe, old) != nil { // not every file system has a second name for a file
		if err := duplicate(exe, old); err != nil {
			return err
		}
	}
	if err := os.Rename(file, exe); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(exe)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func duplicate(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Sync(), out.Close(), sameOwner(from, to))
}

func putBack(old, exe string) error { return os.Rename(old, exe) }

// sameOwner gives a file the owner and the rights of another one.
func sameOwner(as, name string) error {
	st, err := os.Stat(as)
	if err != nil {
		return err
	}
	if s, ok := st.Sys().(*syscall.Stat_t); ok && os.Geteuid() == 0 {
		if err := os.Chown(name, int(s.Uid), int(s.Gid)); err != nil {
			return err
		}
	}
	return os.Chmod(name, st.Mode().Perm()|0o500)
}

// restart goes on as another program, under the same process number: whoever watches over this one, such as systemd,
// notices nothing. It returns only when that is impossible.
func restart(exe string) error {
	return syscall.Exec(exe, append([]string{exe}, os.Args[1:]...), append(os.Environ(), listen.Env()...))
}
