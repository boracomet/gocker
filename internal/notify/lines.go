package notify

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	pendingKey = "notify.pending"
	newsLife   = 24 * time.Hour // older news would only confuse
)

// Run delivers queued events until ctx ends. Every channel has a line and a worker of its own, so a service
// that does not answer only holds up itself.
func (s *Service) Run(ctx context.Context) {
	var workers sync.WaitGroup
	s.unpark(ctx, &workers)
	for {
		select {
		case <-ctx.Done():
			workers.Wait()
			s.park()
			return
		case m := <-s.queue:
			// Even when ctx has just ended: the message then stays in its line for park.
			for _, id := range s.listeners(context.WithoutCancel(ctx), m) {
				s.enqueue(ctx, &workers, id, m)
			}
		}
	}
}

// listeners returns the IDs of the channels that want to hear about m.
func (s *Service) listeners(ctx context.Context, m message) (ids []string) {
	channels, err := s.channels(ctx)
	if err != nil {
		slog.Error("notification lost: the channels could not be read", "kind", m.Event.Kind, "err", err)
	}
	for _, c := range channels {
		if c.enabled && slices.Contains(c.events, m.Event.Kind) {
			ids = append(ids, c.id)
		}
	}
	return ids
}

// enqueue puts m at the end of a channel's line and starts a worker when the line was idle.
func (s *Service) enqueue(ctx context.Context, workers *sync.WaitGroup, id string, m message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	line, busy := s.lines[id]
	if len(line) >= lineSize {
		slog.Warn("notification dropped: its channel does not keep up", "channel", id, "kind", line[1].Event.Kind)
		line = slices.Delete(line, 1, 2) // the first one is being sent, so the second is the oldest that waits
	}
	s.lines[id] = append(line, m)
	if !busy {
		workers.Go(func() { s.work(ctx, id) })
	}
}

// work empties one line and ends. When ctx ends first, the rest stays in the line for park.
func (s *Service) work(ctx context.Context, id string) {
	for {
		s.mu.Lock()
		line := s.lines[id]
		if len(line) == 0 {
			delete(s.lines, id)
			s.mu.Unlock()
			return
		}
		m := line[0]
		s.mu.Unlock()
		if !s.deliver(ctx, id, m) {
			return
		}
		s.mu.Lock()
		s.lines[id] = s.lines[id][1:]
		s.mu.Unlock()
	}
}

// deliver sends one message to one channel, tries again a few times and remembers the outcome.
// It returns false when ctx ended before the message was delivered.
func (s *Service) deliver(ctx context.Context, id string, m message) (done bool) {
	c, err := s.channel(ctx, id)
	switch {
	case ctx.Err() != nil:
		return false
	case errors.Is(err, core.ErrNotFound), err == nil && !c.enabled:
		return true // removed or switched off in the meantime
	case err != nil:
		slog.Error("notification lost: its channel could not be read", "channel", id, "err", err)
		return true
	}
	locale := s.ownerLocale(ctx)
	for attempt := 0; ; attempt++ {
		if err = s.send(ctx, c, m, locale); err == nil || attempt == len(s.delays) {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(s.delays[attempt]):
		}
		if ctx.Err() != nil {
			return false
		}
	}
	if err != nil && ctx.Err() != nil {
		return false
	}
	if err != nil {
		// Never log err itself: addresses of webhooks and bots hold secrets.
		slog.Warn("notification not delivered", "channel", c.id, "reason", explain(err).EN)
	}
	s.remember(context.WithoutCancel(ctx), c.id, err)
	return true
}

// park keeps what was not delivered for the next start. Nobody else would tell it again: whoever reported an
// event has already written it down as told. It is sealed, because messages name apps and people's problems.
func (s *Service) park() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.mu.Lock()
	s.stopped = true
	lines := s.lines
	s.lines = map[string][]message{}
	s.mu.Unlock()
	for waiting := true; waiting; {
		select {
		case m := <-s.queue:
			for _, id := range s.listeners(ctx, m) {
				lines[id] = append(lines[id], m)
			}
		default:
			waiting = false
		}
	}
	for id, line := range lines {
		if len(line) == 0 {
			delete(lines, id)
		}
	}
	if len(lines) == 0 {
		return
	}
	raw, err := json.Marshal(lines)
	if err == nil {
		err = s.store.SetSecretSetting(ctx, pendingKey, string(raw))
	}
	if err != nil {
		slog.Error("undelivered notifications are lost", "channels", len(lines), "err", err)
		return
	}
	slog.Info("undelivered notifications are kept for the next start", "channels", len(lines))
}

// unpark continues with what the last stop left behind.
func (s *Service) unpark(ctx context.Context, workers *sync.WaitGroup) {
	raw, err := s.store.SecretSetting(ctx, pendingKey)
	if err == nil && raw == "" {
		return
	}
	lines := map[string][]message{}
	if err == nil {
		err = json.Unmarshal([]byte(raw), &lines)
	}
	if err != nil {
		slog.Error("notifications from before the last stop are lost", "err", err)
	}
	// Removed first: if Gocker ends while sending, losing a message is better than repeating it at every start.
	if _, err := s.store.DB.ExecContext(ctx, `DELETE FROM settings WHERE key=?`, pendingKey); err != nil {
		slog.Error("old notifications could not be removed", "err", err)
		return
	}
	for id, line := range lines {
		for _, m := range line {
			if s.now().Sub(time.UnixMilli(m.At)) < newsLife {
				s.enqueue(ctx, workers, id, m)
			}
		}
	}
}
