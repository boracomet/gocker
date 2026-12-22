package store

import (
	"context"
	"log/slog"

	"github.com/boracomet/gocker/internal/core"
)

// Record implements core.Auditor. Never put secrets in detail.
func (s *Store) Record(ctx context.Context, p *core.Principal, action, targetKind, targetID string, detail map[string]any) {
	// The change already happened: write the entry even when the browser has gone away.
	if err := s.record(context.WithoutCancel(ctx), p, action, targetKind, targetID, detail); err != nil {
		slog.Error("audit entry not written", "action", action, "target", targetID, "err", err)
	}
}
