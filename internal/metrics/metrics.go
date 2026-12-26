// Package metrics measures the machine and the apps, keeps a short history and serves it to the panel.
package metrics

import (
	"context"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/events"
	"github.com/boracomet/gocker/internal/prom"
	"github.com/boracomet/gocker/internal/store"
)

const (
	idleEvery    = 10 * time.Second // nobody is watching
	watchedEvery = 2 * time.Second  // somebody has the live view open
	appsEvery    = time.Minute
	appsFresh    = 8 * time.Second        // while somebody looks at them
	primeGap     = 500 * time.Millisecond // between the two readings behind the first CPU figure
	maxWatchers  = 64
	maxPerPerson = 8 // so one person or token cannot take the live view from everybody else
)

// Sample is one moment of the machine (or of an app, then CPU is 100 per core).
type Sample struct {
	At       int64   `json:"at"`
	CPU      float64 `json:"cpu"`
	MemUsed  uint64  `json:"memUsed"`
	DiskUsed uint64  `json:"diskUsed"`
	NetRx    uint64  `json:"netRx"` // bytes per second
	NetTx    uint64  `json:"netTx"`
	Load1    float64 `json:"load1"`

	DiskRead  uint64 `json:"diskRead"` // bytes per second
	DiskWrite uint64 `json:"diskWrite"`
}

// Reading is a Sample plus what was really measured, so a failed reading is never taken for zero.
type Reading struct {
	Sample
	CPUOK, MemOK, DiskOK, LoadOK bool
	NetOK, IOOK                  bool
	MemTotal, DiskTotal          uint64
	FullUsed, FullTotal          uint64 // the fullest disk: that of Docker can be another one than DiskUsed, 0 = not measured
	Cores                        int
}

// AppUsage is what one app used at the last look.
type AppUsage struct {
	AppID       string
	CPUPercent  float64 // 100 = one core
	MemoryBytes uint64
	MemoryLimit uint64 // 0 = none
	Instances   int    // how many of it were measured
	NoTraffic   bool   // Rates are not known, because it runs without a container
	At          int64

	Rates
}

// Rates are bytes per second between two looks.
type Rates struct{ NetRx, NetTx, DiskRead, DiskWrite uint64 }

// Options configures New.
type Options struct {
	Store   *store.Store
	Drivers *core.Drivers
	DataDir string
}

// Service samples the machine and answers the monitoring routes.
type Service struct {
	st      *store.Store
	drivers *core.Drivers
	dataDir string
	src     source
	now     func() time.Time
	prime   time.Duration
	wait    time.Duration // for one answer of a driver
	wake    chan struct{} // a new watcher wants the faster pace
	look    chan struct{} // somebody looks at the apps and wants newer figures
	sources []prom.Source // see Export

	mu       sync.Mutex
	latest   Reading
	ring     ring
	fine     bucket // the ten seconds being filled
	apps     []AppUsage
	watchers map[chan events.Message]string // the person behind each live view
	closed   bool
	selfMem  uint64
	selfCPU  float64

	// Only the sampling goroutine touches these.
	prev         raw
	minute, long bucket

	// Only the apps goroutine touches this.
	appLong map[string]*bucket
	appSeen map[string]counters // by instance
}

// New returns the service. Run must be called for numbers to appear.
func New(o Options) *Service {
	dir := o.DataDir
	if dir == "" {
		dir = "."
	}
	return &Service{
		st: o.Store, drivers: o.Drivers, dataDir: dir,
		src: &hostSource{dirs: []string{dir, "/var/lib/docker", "/var/lib/containers"}}, now: time.Now, prime: primeGap, wait: driverWait,
		wake:     make(chan struct{}, 1),
		look:     make(chan struct{}, 1),
		watchers: map[chan events.Message]string{},
		ring:     ring{size: int(time.Hour / idleEvery)},
		fine:     bucket{width: idleEvery.Milliseconds()},
		minute:   bucket{width: time.Minute.Milliseconds()},
		long:     bucket{width: (15 * time.Minute).Milliseconds()},
		appLong:  map[string]*bucket{},
		appSeen:  map[string]counters{},
	}
}

// Latest is the newest sample of the machine; At is 0 before the first one.
func (s *Service) Latest() Sample {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.latest.Sample
}

// Reading is the newest sample with its validity. ok is false before the first one.
func (s *Service) Reading() (Reading, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.latest, s.latest.At != 0
}

// AppUsage lists what the running apps used at the last look.
func (s *Service) AppUsage() []AppUsage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]AppUsage(nil), s.apps...)
}

// Run samples until ctx ends.
func (s *Service) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { s.runApps(ctx) })
	s.runMachine(ctx)
	wg.Wait()
}

// watch adds a live view of one person. The returned function removes it.
func (s *Service) watch(userID string) (<-chan events.Message, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	mine := 0
	for _, id := range s.watchers {
		if id == userID {
			mine++
		}
	}
	if mine >= maxPerPerson || len(s.watchers) >= maxWatchers {
		return nil, nil, core.ErrTooMany
	}
	ch := make(chan events.Message, 4)
	if s.closed {
		close(ch)
		return ch, func() {}, nil
	}
	if s.latest.At != 0 {
		ch <- events.Message{Event: "sample", Data: s.latest.Sample}
	}
	s.watchers[ch] = userID
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return ch, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, ok := s.watchers[ch]; ok {
			delete(s.watchers, ch)
			close(ch)
		}
	}, nil
}

func (s *Service) interval() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.watchers) > 0 {
		return watchedEvery
	}
	return idleEvery
}
