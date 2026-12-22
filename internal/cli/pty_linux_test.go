package cli

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func terminalName(fd int) (string, error) {
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		return "", err
	}
	n, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	return fmt.Sprint("/dev/pts/", n), err
}
