//go:build !windows

package proxy

import (
	"errors"
	"os"
	"syscall"
)

func problemOf(err error) listenProblem {
	switch {
	case errors.Is(err, syscall.EADDRINUSE):
		return portBusy
	case errors.Is(err, os.ErrPermission):
		return portNeedsRights
	case errors.Is(err, syscall.EADDRNOTAVAIL):
		return addrMissing
	}
	return otherProblem
}
