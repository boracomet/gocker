package auth

import (
	"cmp"
	"crypto/sha256"
	"net/netip"
	"slices"
	"sync"
	"time"
)

// rule says how many attempts are free and how the wait grows after them: first, 2×first, 4×first … up to max.
// A counter that was quiet for forget starts again at zero.
type rule struct {
	name               string
	free               int
	first, max, forget time.Duration
}

type bucket struct {
	count       int
	until, last time.Time
	forget      time.Duration
}

// maxBuckets bounds the memory: about 100 bytes each.
const maxBuckets = 4096

// limiter counts attempts in memory. A restart forgets them, which costs an attacker more than it gives.
type limiter struct {
	now func() time.Time
	mu  sync.Mutex
	m   map[[16]byte]*bucket
}

func newLimiter(now func() time.Time) *limiter {
	return &limiter{now: now, m: map[[16]byte]*bucket{}}
}

// Keys are hashed so that a long address cannot make an entry large.
func (r rule) key(who string) (k [16]byte) {
	sum := sha256.Sum256([]byte(r.name + "\x00" + who))
	copy(k[:], sum[:])
	return k
}

// take counts an attempt and returns 0, or returns how long to wait without counting it.
// Counting comes before the check itself, so many requests at once cannot slip through together.
func (l *limiter) take(r rule, who string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	k := r.key(who)
	b := l.m[k]
	if b == nil {
		l.makeRoom(now)
		b = &bucket{forget: r.forget}
		l.m[k] = b
	}
	if now.Sub(b.last) > b.forget {
		b.count = 0
	}
	if b.until.After(now) {
		return b.until.Sub(now)
	}
	b.count++
	b.last = now
	if over := b.count - r.free; over >= 0 {
		wait := r.max
		if over < 20 {
			wait = min(r.max, r.first<<over)
		}
		b.until = now.Add(wait)
	}
	return 0
}

// refund takes one attempt back: it was a good one.
func (l *limiter) refund(r rule, who string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if b := l.m[r.key(who)]; b != nil && b.count > 0 {
		b.count--
		if b.count < r.free {
			b.until = time.Time{}
		}
	}
}

func (l *limiter) reset(r rule, who string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.m, r.key(who))
}

func (l *limiter) sweep() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dropQuiet(l.now())
}

func (l *limiter) dropQuiet(now time.Time) {
	for k, b := range l.m {
		if now.Sub(b.last) > b.forget {
			delete(l.m, k)
		}
	}
}

// makeRoom keeps the map bounded. It frees a quarter at once so a flood does not make every call search the whole map.
func (l *limiter) makeRoom(now time.Time) {
	if len(l.m) < maxBuckets {
		return
	}
	l.dropQuiet(now)
	if len(l.m) < maxBuckets {
		return
	}
	keys := make([][16]byte, 0, len(l.m))
	for k := range l.m {
		keys = append(keys, k)
	}
	// Counters that hold somebody back stay longest.
	slices.SortFunc(keys, func(a, b [16]byte) int {
		x, y := l.m[a], l.m[b]
		return cmp.Or(x.until.Compare(y.until), x.last.Compare(y.last))
	})
	for _, k := range keys[:maxBuckets/4] {
		delete(l.m, k)
	}
}

// network is the unit that is limited: one IPv4 address, or the /64 a single IPv6 customer gets.
func network(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	a = a.Unmap().WithZone("")
	if a.Is4() {
		return a.String()
	}
	p, _ := a.Prefix(64)
	return p.String()
}

func isLoopback(ip string) bool {
	a, err := netip.ParseAddr(ip)
	return err == nil && a.Unmap().IsLoopback()
}
