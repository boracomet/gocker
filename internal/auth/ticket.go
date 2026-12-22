package auth

import (
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	ticketLife  = 5 * time.Minute
	ticketTries = 5
	maxTickets  = 1000
)

// ticket stands between the right password and the 2FA code. It is good for nothing else.
type ticket struct {
	userID    string
	changedAt int64 // users.password_changed_at when the password was checked
	expires   time.Time
	tries     int
}

type ticketBox struct {
	now func() time.Time
	mu  sync.Mutex
	m   map[string]*ticket // by hash of the ticket
}

func newTicketBox(now func() time.Time) *ticketBox {
	return &ticketBox{now: now, m: map[string]*ticket{}}
}

func (b *ticketBox) issue(userID string, changedAt int64) string {
	raw := core.NewSecret(32)
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.m) >= maxTickets {
		b.dropOld()
	}
	b.m[hashToken(raw)] = &ticket{userID: userID, changedAt: changedAt, expires: b.now().Add(ticketLife)}
	return raw
}

// use counts one try and returns the ticket while it is still good.
func (b *ticketBox) use(raw string) (ticket, bool) {
	k := hashToken(raw)
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.m[k]
	if t == nil {
		return ticket{}, false
	}
	if t.tries >= ticketTries || !t.expires.After(b.now()) {
		delete(b.m, k)
		return ticket{}, false
	}
	t.tries++
	return *t, true
}

// redeem removes the ticket and reports whether this caller was the one who got it.
func (b *ticketBox) redeem(raw string) bool {
	k := hashToken(raw)
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.m[k]
	delete(b.m, k)
	return ok
}

func (b *ticketBox) sweep() {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	for k, t := range b.m {
		if !t.expires.After(now) {
			delete(b.m, k)
		}
	}
}

// dropOld removes expired tickets, and the oldest one when none was.
func (b *ticketBox) dropOld() {
	now := b.now()
	oldest := ""
	for k, t := range b.m {
		if !t.expires.After(now) {
			delete(b.m, k)
		} else if oldest == "" || t.expires.Before(b.m[oldest].expires) {
			oldest = k
		}
	}
	if len(b.m) >= maxTickets {
		delete(b.m, oldest)
	}
}
