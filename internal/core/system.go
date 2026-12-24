package core

import (
	"errors"
	"os"
	"slices"
	"strings"
	"syscall"
)

// Refused tells that nothing listens where a connection should go. Windows has a number of its own for that, which Go
// does not count as ECONNREFUSED; no other system uses it.
func Refused(err error) bool {
	const wsaRefused = syscall.Errno(10061)
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, wsaRefused)
}

// Environ is os.Environ for the programs Gocker starts. Whoever starts Gocker in PowerShell 7 leaves a list of folders
// in it with which the PowerShell of Windows does not find its own commands. Without the list it looks in the right ones.
func Environ() []string {
	return slices.DeleteFunc(os.Environ(), func(v string) bool {
		name, _, _ := strings.Cut(v, "=")
		return strings.EqualFold(name, "PSModulePath")
	})
}
