//go:build !windows

package cli

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// systemLanguage is unknown here: terminals on these systems set LANG themselves.
func systemLanguage() string { return "" }

func understandsColour(*os.File) bool { return os.Getenv("TERM") != "dumb" }

// arrives reports whether a terminal has something to read now or within the time.
func arrives(f *os.File, within time.Duration) bool {
	fd := int(f.Fd())
	for until := time.Now().Add(within); ; {
		var set unix.FdSet
		set.Set(fd)
		left := unix.NsecToTimeval(int64(max(0, time.Until(until))))
		if n, err := unix.Select(fd+1, &set, nil, nil, &left); err != unix.EINTR {
			return err == nil && n > 0
		}
	}
}
