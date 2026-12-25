// Package alerts watches usage against rules and tells people once when a problem starts
// and once when it is over.
package alerts

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/metrics"
	"github.com/boracomet/gocker/internal/store"
)

const (
	checkEvery   = 10 * time.Second
	machineStale = 30 * time.Second
	appStale     = 150 * time.Second // apps and servers are measured once a minute
	resolveFor   = time.Minute
	appGone      = 10 * time.Minute // an alert of an app without values for this long is closed
	hysteresis   = 0.95             // resolved only below the threshold minus five percent of it
)

// usage is the part of the metrics service the rules read.
type usage interface {
	Reading() (metrics.Reading, bool)
	AppUsage() []metrics.AppUsage
}

// Options configures New.
type Options struct {
	Store   *store.Store
	Metrics *metrics.Service
	Visits  func(appID string) (failed, slow float64, ok bool) // of the last minutes
	Servers func() []core.MachineState                         // the other machines of this panel
	Unseen  func(context.Context, core.App) bool               // no visitor of the app passes this machine
	Notify  core.Notifier
	Audit   core.Auditor
}

// Service evaluates the rules and answers the /alerts routes.
type Service struct {
	st      *store.Store
	usage   usage
	visits  func(string) (float64, float64, bool)
	servers func() []core.MachineState
	unseen  func(context.Context, core.App) bool
	notify  core.Notifier
	audit   core.Auditor
	now     func() time.Time

	mu     sync.Mutex // guards state and keeps rule changes and checks apart
	state  map[spot]*state
	loaded bool
}

// New returns the service. Run must be called for rules to be checked.
func New(o Options) *Service {
	s := &Service{st: o.Store, usage: o.Metrics, visits: o.Visits, servers: o.Servers, unseen: o.Unseen, notify: o.Notify, audit: o.Audit, now: time.Now, state: map[spot]*state{}}
	if s.servers == nil {
		s.servers = func() []core.MachineState { return nil }
	}
	if s.unseen == nil {
		s.unseen = func(context.Context, core.App) bool { return false }
	}
	return s
}

// Run checks the rules until ctx ends.
func (s *Service) Run(ctx context.Context) {
	if err := s.seed(ctx); err != nil && ctx.Err() == nil {
		slog.Warn("default alert rules not created", "err", err)
	}
	t := time.NewTicker(checkEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.check(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("alert rules not checked", "err", err)
			}
		}
	}
}
