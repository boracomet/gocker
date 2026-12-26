package metrics

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	statsParallel = 4
	driverWait    = 5 * time.Second
	lateMax       = 3 // answers of one driver that may take too long in a round
)

// runApps looks at the apps once a minute and tidies the history once an hour.
func (s *Service) runApps(ctx context.Context) {
	defer s.flushApps(ctx)
	t := time.NewTicker(appsEvery)
	defer t.Stop()
	var cleaned time.Time
	for {
		if s.now().Sub(cleaned) >= time.Hour {
			s.clean(ctx)
			cleaned = s.now()
		}
		s.sampleApps(ctx)
		for wait := true; wait; {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				wait = false
			case <-s.look:
				s.lookAtApps(ctx)
			}
		}
	}
}

// lookAtApps measures between two minutes, because somebody has the apps in front of them. The history stays as it is.
func (s *Service) lookAtApps(ctx context.Context) {
	found, now := s.collect(ctx), s.now().UnixMilli()
	list := make([]AppUsage, 0, len(found))
	for _, u := range found {
		u.At = now
		list = append(list, u)
	}
	slices.SortFunc(list, func(a, b AppUsage) int { return strings.Compare(a.AppID, b.AppID) })
	if ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	s.apps = list
	s.mu.Unlock()
}

// collect asks the drivers what every running instance uses and adds them up per app.
// A driver that cannot be reached is skipped: the driver page already says why.
func (s *Service) collect(ctx context.Context) map[string]AppUsage {
	type job struct {
		at string // the driver
		d  core.Driver
		in core.Instance
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	var jobs []job
	for at, d := range s.drivers.All() { // all at once: a server that is away must not hold up the others
		wg.Go(func() {
			lctx, cancel := context.WithTimeout(ctx, s.wait)
			defer cancel()
			list, err := d.List(lctx)
			if err != nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for _, in := range list {
				if in.Running && in.AppID != "" {
					jobs = append(jobs, job{at, d, in})
				}
			}
		})
	}
	wg.Wait()
	seen := make(map[string]counters, len(jobs))
	out := map[string]AppUsage{}
	late := map[string]int{}
	slots := make(chan struct{}, statsParallel)
	for _, j := range jobs {
		slots <- struct{}{}
		mu.Lock()
		skip := late[j.at] >= lateMax // half a machine must not hold up the figures of all others
		mu.Unlock()
		if skip {
			<-slots
			continue
		}
		wg.Go(func() {
			defer func() { <-slots }()
			sctx, cancel := context.WithTimeout(ctx, s.wait)
			defer cancel()
			st, err := j.d.Stats(sctx, j.in.ID)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if sctx.Err() != nil {
					late[j.at]++
				}
				return
			}
			// Two instances of one app run side by side during a deployment.
			u := out[j.in.AppID]
			u.AppID = j.in.AppID
			u.Instances++
			u.CPUPercent += st.CPUPercent
			u.MemoryBytes += st.MemoryBytes
			u.MemoryLimit += st.MemoryLimit
			u.NoTraffic = u.NoTraffic || st.NoTraffic
			now := counters{at: s.now(), n: [4]uint64{st.NetRxBytes, st.NetTxBytes, st.DiskReadBytes, st.DiskWriteBytes}}
			u.add(s.appSeen[j.in.ID].until(now))
			seen[j.in.ID] = now
			out[j.in.AppID] = u
		})
	}
	wg.Wait()
	s.appSeen = seen
	return out
}

// counters are the running totals of one instance: network in and out, disk read and written.
type counters struct {
	at time.Time
	n  [4]uint64
}

// until returns the speed between two looks. A counter that went back belongs to an instance that started again.
func (c counters) until(now counters) Rates {
	dt := now.at.Sub(c.at).Seconds()
	if c.at.IsZero() || dt <= 0 {
		return Rates{}
	}
	var r [4]uint64
	for i := range r {
		if now.n[i] >= c.n[i] {
			r[i] = uint64(float64(now.n[i]-c.n[i]) / dt)
		}
	}
	return Rates{r[0], r[1], r[2], r[3]}
}

func (r *Rates) add(o Rates) {
	r.NetRx += o.NetRx
	r.NetTx += o.NetTx
	r.DiskRead += o.DiskRead
	r.DiskWrite += o.DiskWrite
}

func (s *Service) sampleApps(ctx context.Context) {
	found := s.collect(ctx)
	apps, err := s.st.Apps(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("apps not measured", "err", err)
		}
		return
	}
	now := s.now().UnixMilli()
	list := []AppUsage{}
	for _, a := range apps {
		u, ok := found[a.ID]
		if !ok {
			continue
		}
		u.At = now
		list = append(list, u)
		r := Reading{NetOK: true, IOOK: true, Sample: Sample{At: now, CPU: u.CPUPercent, MemUsed: u.MemoryBytes, NetRx: u.NetRx, NetTx: u.NetTx, DiskRead: u.DiskRead, DiskWrite: u.DiskWrite}}
		minute := r.Sample
		minute.At -= now % 60_000
		s.save(ctx, a.ID, 60, minute)
		b := s.appLong[a.ID]
		if b == nil {
			b = &bucket{width: (15 * time.Minute).Milliseconds()}
			s.appLong[a.ID] = b
		}
		if done, full := b.add(r); full {
			s.save(ctx, a.ID, 900, done)
		}
	}
	// An app that stopped still has its last quarter hour waiting.
	for id, b := range s.appLong {
		if _, ok := found[id]; !ok && now-b.start >= b.width {
			if done, ok := b.take(); ok && slices.ContainsFunc(apps, func(a core.App) bool { return a.ID == id }) {
				s.save(ctx, id, 900, done)
			}
			delete(s.appLong, id)
		}
	}
	slices.SortFunc(list, func(a, b AppUsage) int { return strings.Compare(a.AppID, b.AppID) })
	s.mu.Lock()
	s.apps = list
	s.mu.Unlock()
}

func (s *Service) flushApps(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	for id, b := range s.appLong {
		if done, ok := b.take(); ok {
			s.save(ctx, id, 900, done)
		}
	}
}
