package mail

import (
	"slices"
	"sync"
	"time"
)

// Pace allows something only a number of times per window for each key. Mail and alert tests use it, so
// nobody can flood a stranger or use the panel to look around in a network.
type Pace struct {
	times  int
	window time.Duration

	mu   sync.Mutex
	seen map[string][]time.Time
}

// NewPace returns a Pace that allows each key the given number of times per window.
func NewPace(times int, window time.Duration) *Pace {
	return &Pace{times: times, window: window, seen: map[string][]time.Time{}}
}

// Allow reports whether key may go on now, and counts it if so.
func (p *Pace) Allow(key string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, at := range p.seen { // a handful of people: cheap
		if at = slices.DeleteFunc(at, func(t time.Time) bool { return now.Sub(t) >= p.window }); len(at) == 0 {
			delete(p.seen, k)
		} else {
			p.seen[k] = at
		}
	}
	if len(p.seen[key]) >= p.times {
		return false
	}
	p.seen[key] = append(p.seen[key], now)
	return true
}
