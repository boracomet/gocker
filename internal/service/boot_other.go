//go:build !windows

package service

func windowsOn() (bool, error) { return false, nil }

func windowsSet(bool) error { return nil }
