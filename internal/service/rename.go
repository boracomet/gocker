//go:build !windows

package service

import "os"

// Rename is os.Rename where a program that is open somewhere can be moved at any time.
func Rename(from, to string) error { return os.Rename(from, to) }
