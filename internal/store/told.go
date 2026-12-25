package store

import (
	"context"
	"log/slog"
)

// Told reports whether people heard of a problem and not yet that it is over. That outlives a restart, because a
// restart is often what ends a problem.
func (s *Store) Told(ctx context.Context, problem string) (told bool) {
	if _, err := s.Setting(ctx, "told."+problem, &told); err != nil {
		slog.Error("setting not read", "key", "told."+problem, "err", err)
	}
	return told
}

// SetTold remembers for Told that people heard of a problem, or of its end.
func (s *Store) SetTold(ctx context.Context, problem string, told bool) {
	var err error
	if ctx = context.WithoutCancel(ctx); told {
		err = s.SetSetting(ctx, "told."+problem, true)
	} else {
		_, err = s.DB.ExecContext(ctx, `DELETE FROM settings WHERE key=?`, "told."+problem)
	}
	if err != nil {
		slog.Error("setting not saved", "key", "told."+problem, "err", err)
	}
}
