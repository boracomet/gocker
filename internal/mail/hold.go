package mail

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// hold stops the whole queue while the server refuses the account: every waiting mail would get the same
// answer, and many wrong sign-ins make providers lock an account. New settings end it.
type hold struct {
	mu           sync.Mutex
	since, until time.Time // zero while the account works
	why          core.Text
}

// start begins or extends the break and says when the next mail may try.
func (h *hold) start(now time.Time, why core.Text) time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.since.IsZero() {
		h.since = now
	}
	h.until, h.why = now.Add(backoff(now.Sub(h.since))), why
	return h.until
}

func (h *hold) release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.since, h.until, h.why = time.Time{}, time.Time{}, core.Text{}
}

func (h *hold) left(now time.Time) time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.until.Sub(now)
}

func (h *hold) reason() core.Text {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.why
}

// backoff is the pause after a failure that already lasts for age.
func backoff(age time.Duration) time.Duration { return min(max(age/2, time.Minute), time.Hour) }

// Trouble says why mail to this address does not arrive at the moment; it is empty when nothing is known to be
// wrong. Send only puts a mail into the outbox, so this is how others learn what became of it.
func (s *Service) Trouble(ctx context.Context, to string) core.Text {
	if !s.Configured() {
		return errNotConfigured.Message
	}
	if why := s.hold.reason(); !why.IsZero() {
		return why
	}
	var raw string
	err := s.store.DB.QueryRowContext(ctx, `SELECT last_error FROM outbox WHERE to_addr = ? COLLATE NOCASE AND (status = ? OR last_error <> '')
		ORDER BY created_at DESC, id LIMIT 1`, to, statusSent).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		slog.Warn("state of sent mail unknown", "err", err)
	}
	var f failure
	if raw == "" || json.Unmarshal([]byte(raw), &f) != nil {
		return core.Text{}
	}
	return f.Text
}
