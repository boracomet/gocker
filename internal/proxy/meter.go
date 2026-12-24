package proxy

import (
	"net/netip"
	"sync"
	"time"
)

// maxCallers keeps the memory for counting small, at about 2 MB, whoever comes.
const maxCallers = 20_000

// caller is one visitor of one app. Wrong passwords are counted apart from requests.
type caller struct {
	app   string
	from  netip.Addr
	wrong bool
}

// meter limits how often a visitor may do something. For each it only keeps the time at which everything he did is
// forgotten again: every action moves that time on, and when it lies too far ahead, he has to wait.
type meter struct {
	mu    sync.Mutex
	now   func() time.Time
	until map[caller]int64 // unix nanoseconds
	swept int64
}

func newMeter() *meter { return &meter{now: time.Now, until: map[caller]int64{}} }

// take counts one action and reports whether it was allowed: n of them per span, all at once or one by one.
func (m *meter) take(c caller, n int, span time.Duration) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now().UnixNano()
	next := max(m.until[c], now) + int64(span)/int64(n)
	if next > now+int64(span) {
		return false
	}
	if _, known := m.until[c]; !known && (len(m.until) >= maxCallers || now-m.swept > int64(time.Minute)) {
		m.sweep(now)
	}
	m.until[c] = next
	return true
}

// full reports whether take would refuse the next action.
func (m *meter) full(c caller, n int, span time.Duration) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now().UnixNano()
	return max(m.until[c], now)+int64(span)/int64(n) > now+int64(span)
}

// sweep forgets everybody whose time is over. If too many are left, some go early: counting is not worth all the memory.
func (m *meter) sweep(now int64) {
	m.swept = now
	for c, until := range m.until {
		if until <= now {
			delete(m.until, c)
		}
	}
	for c := range m.until {
		if len(m.until) <= maxCallers*9/10 {
			break
		}
		delete(m.until, c)
	}
}
