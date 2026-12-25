package servers

import (
	"context"
	"io"
	"log/slog"
	"time"

	"github.com/boracomet/gocker/internal/security"
)

// Far lists the servers for the security check, which only reads there.
func (s *Service) Far() []security.Far {
	out := []security.Far{}
	for _, v := range s.list() {
		v.mu.Lock()
		f := security.Far{ID: v.row.ID, Name: v.row.Name}
		online := v.online
		v.mu.Unlock()
		if online {
			f.Run = func(ctx context.Context, script string, w io.Writer) error {
				return v.link.run(ctx, script, &limited{w: w, left: 4 << 20})
			}
		}
		out = append(out, f)
	}
	return out
}

// Tests change nothing on the machine they run on.
var keysScript = `[ "$(id -u)" = 0 ] && command -v systemctl >/dev/null && { ` + security.KeysScript + `; }`

// shutKeys keeps apps on a server that Gocker opened away from what the company tells the machine about itself. An
// app works without it, and the security check looks whether it is there, so a failure stops nothing.
func (s *Service) shutKeys(ctx context.Context, v *server) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := v.link.run(ctx, keysScript, io.Discard); err != nil {
		slog.Warn("apps on a new server may ask for the keys of the machine", "server", v.name(), "err", err)
	}
}
