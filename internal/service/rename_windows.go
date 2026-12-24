package service

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// Rename waits up to ten seconds for a file that somebody holds. A virus scanner does that for a moment with a program
// that was just written or has just ended, and Windows does not move it then.
func Rename(from, to string) error {
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		err := os.Rename(from, to)
		if held := errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_ACCESS_DENIED); !held || time.Now().After(end) {
			return err
		}
	}
}
