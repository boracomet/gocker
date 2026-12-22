package security

import "golang.org/x/sys/windows"

func isAdmin() bool { return windows.GetCurrentProcessToken().IsElevated() }

// onlyRootWrites is not asked on Windows: its PATH starts with the system folders.
func onlyRootWrites(string) bool { return true }
