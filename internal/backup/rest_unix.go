//go:build linux || darwin || freebsd

package backup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"
)

func writeOwnTurn(u *user.User, turn int) (err error) {
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return err
	}

	openDir := unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	home, err := unix.Open(u.HomeDir, openDir, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: u.HomeDir, Err: err}
	}
	defer unix.Close(home)

	dir, err := unix.Openat(home, ".gocker", openDir, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // the other panel never got here
	}
	if err != nil {
		return &os.PathError{Op: "open", Path: filepath.Join(u.HomeDir, ".gocker"), Err: err}
	}
	defer unix.Close(dir)

	name := filepath.Join(u.HomeDir, ".gocker", "turn")
	// Open without creating or truncating anything. Check the same descriptor that will be written.
	fd, err := unix.Openat(dir, "turn", unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return &os.PathError{Op: "open", Path: name, Err: err}
	}
	f := os.NewFile(uintptr(fd), name)
	defer func() { err = errors.Join(err, f.Close()) }()

	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return &os.PathError{Op: "stat", Path: name, Err: err}
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || uint64(st.Uid) != uid || st.Nlink != 1 {
		return fmt.Errorf("%s must be a regular file owned by %s with exactly one link", name, u.Username)
	}
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err = f.WriteString(strconv.Itoa(turn) + "\n")
	return err
}
