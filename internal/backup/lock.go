package backup

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
)

const lockName = "gocker.lock"

var errHeld = errors.New("the lock is held by another process")

// Lock makes sure that only one Gocker works with a data folder. The operating system keeps the lock, not
// the file: when the process dies, however that happens, the lock is gone. The empty file stays, because
// deleting it would let two processes lock two different files of the same name.
func Lock(dataDir string) (release func(), err error) {
	f, err := os.OpenFile(filepath.Join(dataDir, lockName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockFile(f); err != nil {
		_ = f.Close()
		if errors.Is(err, errHeld) {
			return nil, errRunning
		}
		return nil, err
	}
	return sync.OnceFunc(func() {
		unlockFile(f)
		_ = f.Close()
	}), nil
}
