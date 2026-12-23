// Package scripts holds the installer, so that a panel can update itself with the one it came with.
package scripts

import _ "embed"

// Installer is a sh script and a PowerShell script in one file.
//
//go:embed install.sh
var Installer []byte
