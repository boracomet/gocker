package update

import "strings"

// launchError keeps what the service manager said.
type launchError struct {
	err error
	out string
}

func (e *launchError) Error() string {
	return strings.TrimSpace(clip(e.out) + " (" + e.err.Error() + ")")
}
func (e *launchError) Unwrap() error { return e.err }
