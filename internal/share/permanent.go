package share

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
	"github.com/boracomet/gocker/internal/runtime"
)

var (
	errNoLonger = problem("tunnel_gone", "Cloudflare no longer knows this tunnel. Somebody probably deleted it there; press “Check” at a name that uses it to make a new one.",
		"Cloudflare bu tüneli artık tanımıyor. Büyük olasılıkla biri onu orada sildi; yenisini oluşturmak için onu kullanan bir adın yanındaki “Kontrol et” düğmesine basın.")
	tunnelName = lazyre.New(`^[a-zA-Z0-9-]{1,64}$`)
)

// Keep runs a permanent tunnel until ctx ends or the program does. The visitors of every name that leads through it
// arrive at Options.Names. connected is told whenever the connection comes or goes.
func (s *Service) Keep(ctx context.Context, name, token string, connected func(bool)) error {
	if !tunnelName.MatchString(name) {
		return errNotStarted
	}
	select {
	case <-s.ready:
	case <-ctx.Done():
		return ctx.Err()
	}
	exe, err := s.program(ctx)
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	base, cut := context.WithCancel(context.WithoutCancel(ctx))
	srv := &http.Server{
		Handler: s.o.Names, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10,
		BaseContext: func(net.Listener) context.Context { return base }, ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug),
	}
	served := make(chan struct{})
	go func() { defer close(served); _ = srv.Serve(l) }()
	defer func() { cut(); _ = srv.Close(); <-served }()

	info, err := freeAddr()
	if err != nil {
		return err
	}
	home, err := s.makeDir("home")
	if err != nil {
		return err
	}
	// JSON is YAML too. One rule for everything: which app a name belongs to is decided here, not at Cloudflare.
	rules, err := json.Marshal(map[string]any{"ingress": []any{map[string]string{"service": "http://" + l.Addr().String()}}})
	if err != nil {
		return err
	}
	config := filepath.Join(s.o.Dir, "tunnel-"+name+".yml")
	if err := os.WriteFile(config, rules, 0o600); err != nil {
		return err
	}
	defer os.Remove(config)
	said := &tail{}
	// The token goes in as a variable: arguments can be read by everybody on the machine.
	tool, err := runtime.StartTool(exe, []string{"tunnel", "--config", config, "--no-autoupdate", "--grace-period", "2s", "--metrics", info, "run"},
		map[string]string{"TUNNEL_TOKEN": token}, home, filepath.Join(s.o.Dir, core.NewID("run")+".json"), said)
	if err != nil {
		return err
	}
	defer tool.Stop(s.tm.grace)
	t := &link{info: info, tool: tool, said: said}
	defer t.http.CloseIdleConnections()
	for up, wait := false, s.tm.tick; ; {
		if err := t.pause(ctx, wait); err != nil {
			if err == errEnded { //nolint:errorlint // our own value
				err = said.whyKept()
			}
			return err
		}
		if now := t.connected(ctx); now != up {
			up = now
			connected(up)
		}
		wait = s.tm.tick
		if up {
			wait = s.tm.watch / 3
		}
	}
}

// whyKept explains the end of a permanent tunnel.
func (t *tail) whyKept() error {
	text := t.text()
	if strings.Contains(text, "Unauthorized") || strings.Contains(text, "Tunnel not found") || strings.Contains(text, "tunnel has been deleted") {
		return errNoLonger.With(t.err())
	}
	if strings.Contains(text, "Failed to dial") || strings.Contains(text, "no route") || strings.Contains(text, "7844") {
		return errNoConnection.With(t.err())
	}
	return errNotStarted.With(t.err())
}
