//go:build deps

// Package deps pins the direct dependencies while the modules are being written.
package deps

import (
	_ "github.com/Microsoft/go-winio"
	_ "github.com/gin-gonic/gin"
	_ "github.com/kardianos/service"
	_ "github.com/shirou/gopsutil/v4/cpu"
	_ "golang.org/x/crypto/acme/autocert"
	_ "golang.org/x/sys/cpu"
	_ "modernc.org/sqlite"
	_ "rsc.io/qr"
)
