package backup

import (
	"errors"
	"os/user"
)

func writeOwnTurn(_ *user.User, _ int) error {
	return errors.New("updating the local standby ownership file securely is not supported on Windows")
}
