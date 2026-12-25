package store

import (
	"context"
	"encoding/json"
	"log/slog"
)

// Durably runs one statement whose result survives a power cut as soon as it returns. The database normally gives that
// up for speed. This is for a note about something that is done right afterwards and cannot be done again without it.
func (s *Store) Durably(ctx context.Context, query string, args ...any) error {
	if s.pg { // it always waits for the disk
		_, err := s.DB.ExecContext(ctx, query, args...)
		return err
	}
	c, err := s.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	// fullfsync only means something on macOS, whose normal flush stops at the disk's own memory.
	if _, err := c.ExecContext(ctx, `PRAGMA synchronous=FULL; PRAGMA fullfsync=ON`); err != nil {
		return err
	}
	defer func() {
		if _, err := c.ExecContext(context.WithoutCancel(ctx), `PRAGMA synchronous=NORMAL; PRAGMA fullfsync=OFF`); err != nil {
			slog.Error("database connection stays slow", "err", err)
		}
	}()
	_, err = c.ExecContext(ctx, query, args...)
	return err
}

// KeepSetting is SetSetting for a note that has to be on the disk when it returns.
func (s *Store) KeepSetting(ctx context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.Durably(ctx, `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, string(raw))
}
