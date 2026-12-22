package tunnel

import (
	"errors"

	"golang.org/x/sys/windows"
)

// portBusy: Windows answers "access denied" for a port that another program holds for itself.
func portBusy(err error) bool {
	return errors.Is(err, windows.WSAEADDRINUSE) || errors.Is(err, windows.WSAEACCES)
}

// addrMissing: this machine does not have the address, or not yet.
func addrMissing(err error) bool { return errors.Is(err, windows.WSAEADDRNOTAVAIL) }
