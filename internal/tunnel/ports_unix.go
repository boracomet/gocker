//go:build !windows

package tunnel

import (
	"errors"
	"syscall"
)

func portBusy(err error) bool { return errors.Is(err, syscall.EADDRINUSE) }

// addrMissing: this machine does not have the address, or not yet.
func addrMissing(err error) bool { return errors.Is(err, syscall.EADDRNOTAVAIL) }
