package proxy

import (
	"errors"

	"golang.org/x/sys/windows"
)

func problemOf(err error) listenProblem {
	switch {
	case errors.Is(err, windows.WSAEADDRINUSE):
		return portBusy
	case errors.Is(err, windows.WSAEACCES):
		return portReserved
	case errors.Is(err, windows.WSAEADDRNOTAVAIL):
		return addrMissing
	}
	return otherProblem
}
