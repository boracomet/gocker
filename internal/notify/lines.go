package notify

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	newsLife = 24 * time.Hour   // older news would only confuse
	late     = 10 * time.Minute // from then on a message says when it happened
	holdUp   = time.Hour        // how long a message is tried that a service refuses while it takes others
	quick    = 3                // so many repeats come soon; after them only a problem that can pass is worth another try
)

// Run delivers queued events until ctx ends. Every channel has a line and a worker of its own, so a service
// that does not answer only holds up itself. What waits stands in the database too, for the next start.
func (s *Service) Run(ctx context.Context) {
	var workers sync.WaitGroup
	s.resume(ctx, &workers)
	// Even when ctx has just ended: the message then waits for the next start.
	keep := context.WithoutCancel(ctx)
	accept := func(m message) {
		ids := s.listeners(keep, m)
		s.file(keep, m, ids)
		for _, id := range ids {
			s.enqueue(ctx, &workers, id, m)
		}
	}
	for {
		select {
		case m := <-s.queue:
			accept(m)
		case <-ctx.Done():
			s.mu.Lock()
			s.stopped = true
			s.mu.Unlock()
			for len(s.queue) > 0 {
				accept(<-s.queue)
			}
			workers.Wait()
			return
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
	line, busy := s.lines[id]
	var dropped message
	if len(line) >= lineSize {
		dropped = line[1] // the first one is being sent, so the second is the oldest that waits
		line = slices.Delete(line, 1, 2)
	}
	s.lines[id] = append(line, m)
	if !busy {
		s.pokes[id] = make(chan struct{}, 1)
	}
	s.mu.Unlock()
	if busy {
		s.poke(id)
	} else {
		workers.Go(func() { s.work(ctx, id) })
	}
	if dropped.ID != "" {
		slog.Warn("notification dropped: its channel does not keep up", "channel", id, "kind", dropped.Event.Kind)
		s.finish(context.WithoutCancel(ctx), id, dropped, false)
	}
}

// poke ends a long pause of a channel: with news, or after a repair, the next try must not wait half an hour.
func (s *Service) poke(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case s.pokes[id] <- struct{}{}:
	default:
	}
}

// work empties one line and ends. When ctx ends first, the rest waits in the database.
func (s *Service) work(ctx context.Context, id string) {
	for {
		s.mu.Lock()
		line := s.lines[id]
		if len(line) == 0 {
			delete(s.lines, id)
			delete(s.pokes, id)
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

// deliver sends one message to one channel and remembers the outcome. A problem that can pass is tried again until
// the message is too old. It returns false when ctx ended before the message was delivered.
func (s *Service) deliver(ctx context.Context, id string, m message) (done bool) {
	keep := context.WithoutCancel(ctx)
	s.mu.Lock()
	poke := s.pokes[id]
	s.mu.Unlock()
	for attempt := 0; ; attempt++ {
		// Read each time: somebody may repair the channel while a message waits.
		c, err := s.channel(ctx, id)
		switch {
		case ctx.Err() != nil:
			return false
		case errors.Is(err, core.ErrNotFound), err == nil && !c.enabled:
			s.finish(keep, id, m, false) // removed or switched off in the meantime
			return true
		case err != nil:
			slog.Error("a notification waits for the next start: its channel could not be read", "channel", id, "err", err)
			return true
		}
		locale, age := s.ownerLocale(ctx), s.now().Sub(time.UnixMilli(m.At))
		err = s.send(ctx, c, m, locale)
		if attempt >= quick && refusedNow(err) && s.othersPass(ctx, c, locale) {
			if err = s.send(ctx, c, m, locale); refusedNow(err) && age > holdUp {
				err = notThis{err}
			}
		}
		if ctx.Err() != nil && err != nil {
			return false
		}
		over := err == nil || attempt >= quick && (!passes(err) || age > newsLife)
		if err != nil && attempt == quick {
			// Never log err itself: addresses of webhooks and bots hold secrets.
			slog.Warn("notification not delivered", "channel", c.id, "again", !over, "reason", explain(err).EN)
		}
		if over || attempt >= quick {
			s.remember(keep, c.id, err)
		}
		if over {
			s.finish(keep, id, m, err == nil)
			return true
		}
		var early chan struct{}
		if attempt >= quick {
			early = poke
		}
		select {
		case <-ctx.Done():
			return false
		case <-early:
		case <-time.After(s.delays[min(attempt, len(s.delays)-1)]):
		}
	}
}

// passes reports whether a delivery that failed may work later without anybody changing something.
func passes(err error) bool {
	var status statusError
	switch {
	case errors.As(err, new(notThis)), errors.Is(err, errBlocked), errors.Is(err, errPlain), errors.Is(err, errNoMail):
		return false
	case errors.As(err, &status):
		return status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500
	}
	return true
}

// notThis is a refusal that concerns one message only, because the service took another one.
type notThis struct{ error }

func (e notThis) Unwrap() error { return e.error }

// refusedNow reports whether the service answered and says that the fault is its own. It may mean this one message.
func refusedNow(err error) bool {
	var status statusError
	return errors.As(err, &status) && status >= 500
}

// othersPass sends what waits behind the first message of a line until the service refuses that too. It reports whether
// something got through.
func (s *Service) othersPass(ctx context.Context, c channel, locale string) (some bool) {
	if c.kind == kindPagerDuty {
		return false // the end of a problem before its beginning would leave an incident open
	}
	for s.nextPasses(ctx, c, locale) {
		some = true
	}
	return some
}

func (s *Service) nextPasses(ctx context.Context, c channel, locale string) bool {
	s.mu.Lock()
	line := s.lines[c.id]
	if len(line) < 2 {
		s.mu.Unlock()
		return false
	}
	next := line[1]
	s.mu.Unlock()
	if s.send(ctx, c, next, locale) != nil {
		return false
	}
	s.mu.Lock()
	s.lines[c.id] = slices.DeleteFunc(s.lines[c.id], func(m message) bool { return m.ID == next.ID })
	s.mu.Unlock()
	s.finish(context.WithoutCancel(ctx), c.id, next, true)
	return true
}
