package alerts

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/metrics"
)

// state is what one rule remembers between checks.
type state struct {
	firing  bool
	event   int64 // id of its alert_events row, 0 while that could not be written
	started int64
	peak    float64   // the value it started with
	above   time.Time // since when the value is over the threshold
	below   time.Time // since when it is low enough to resolve
	seen    time.Time // last check that had a value
	value   *float64
}

// observed is the current value of a rule, if it was measured recently.
func observed(r rule, now time.Time, m metrics.Reading, ok bool, apps []metrics.AppUsage) (float64, bool) {
	fresh := ok && now.Sub(time.UnixMilli(m.At)) <= machineStale
	if r.AppID != "" {
		i := slices.IndexFunc(apps, func(a metrics.AppUsage) bool { return a.AppID == r.AppID })
		if i < 0 || now.Sub(time.UnixMilli(apps[i].At)) > appStale {
			return 0, false
		}
		a := apps[i]
		switch r.Metric {
		case metricCPU:
			return a.CPUPercent, true
		case metricMemory:
			limit := a.MemoryLimit
			if limit == 0 && fresh && m.MemOK {
				limit = m.MemTotal
			}
			if limit == 0 {
				return 0, false
			}
			return float64(a.MemoryBytes) / float64(limit) * 100, true
		}
		return 0, false
	}
	if !fresh {
		return 0, false
	}
	switch {
	case r.Metric == metricCPU && m.CPUOK:
		return m.CPU, true
	case r.Metric == metricMemory && m.MemOK && m.MemTotal > 0:
		return float64(m.MemUsed) / float64(m.MemTotal) * 100, true
	case r.Metric == metricDisk && m.DiskOK && m.DiskTotal > 0:
		return float64(m.DiskUsed) / float64(m.DiskTotal) * 100, true
	case r.Metric == metricLoad && m.LoadOK && m.Cores > 0:
		return m.Load1 / float64(m.Cores), true
	}
	return 0, false
}

func aboutVisitors(metric string) bool { return metric == metricErrors || metric == metricSlow }

// visitors is the value of a rule about what the visitors of an app got. With hardly any visitors there is none.
func (s *Service) visitors(r rule) (float64, bool) {
	if s.visits == nil || !aboutVisitors(r.Metric) {
		return 0, false
	}
	failed, slow, ok := s.visits(r.AppID)
	if r.Metric == metricErrors {
		return failed, ok
	}
	return slow, ok
}

// check looks at every rule once.
func (s *Service) check(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.restore(ctx); err != nil {
		return err
	}
	rules, err := s.rules(ctx)
	if err != nil {
		return err
	}
	for id := range s.state {
		if !slices.ContainsFunc(rules, func(r rule) bool { return r.ID == id }) {
			delete(s.state, id) // the rule or its app was deleted
		}
	}
	now := s.now()
	m, ok := s.usage.Reading()
	apps := s.usage.AppUsage()
	var errs []error // a rule that fails must not keep the others from being checked
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		st := s.state[r.ID]
		if st == nil {
			st = &state{}
			s.state[r.ID] = st
		}
		v, have := s.visitors(r)
		if !aboutVisitors(r.Metric) {
			v, have = observed(r, now, m, ok, apps)
		}
		if have {
			err = s.step(ctx, r, st, v, now)
		} else {
			st.value = nil
			err = s.unmeasured(ctx, r, st, now)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("rule %s: %w", r.ID, err))
		}
	}
	return errors.Join(errs...)
}

// unmeasured ends the alert of an app that has nothing left to measure; it would otherwise go on for good.
// The machine always comes back, so its alerts wait.
func (s *Service) unmeasured(ctx context.Context, r rule, st *state, now time.Time) error {
	if !st.firing || r.AppID == "" {
		return nil
	}
	if st.seen.IsZero() {
		st.seen = now // it was firing when Gocker started
	}
	a, err := s.st.App(ctx, r.AppID)
	if err != nil {
		return err
	}
	stopped := a.Desired == core.StateStopped
	if !stopped && now.Sub(st.seen) < appGone {
		return nil
	}
	if err := s.close(ctx, r.ID); err != nil {
		return err
	}
	e := core.Event{Kind: core.EventAlertResolved, Severity: core.SeverityInfo, AppID: r.AppID, Link: "/apps/" + r.AppID, Key: r.ID}
	e.Title, e.Body = goneText(a.Name, stopped)
	s.notify.Notify(context.WithoutCancel(ctx), e)
	return nil
}

// step moves one rule forward with a measured value.
func (s *Service) step(ctx context.Context, r rule, st *state, v float64, now time.Time) error {
	// After a stretch without values nothing is known about the time in between, so the clocks start again.
	gap := machineStale
	if r.AppID != "" {
		gap = appStale
	}
	if now.Sub(st.seen) > gap {
		st.above, st.below = time.Time{}, time.Time{}
	}
	st.seen, st.value = now, &v

	if !st.firing {
		if v <= r.Threshold {
			st.above = time.Time{}
			return nil
		}
		if st.above.IsZero() {
			st.above = now
		}
		if now.Sub(st.above) < time.Duration(r.ForSeconds)*time.Second {
			return nil
		}
		st.firing, st.started, st.peak, st.below = true, now.UnixMilli(), v, time.Time{}
		// The message goes out even when the row cannot be written: on a full disk that is exactly the news.
		s.tell(ctx, r, v, true)
		return s.writeEvent(ctx, r, st)
	}

	var unwritten error
	if st.event == 0 {
		unwritten = s.writeEvent(ctx, r, st)
	}
	if v >= r.Threshold*hysteresis {
		st.below = time.Time{}
		return unwritten
	}
	if st.below.IsZero() {
		st.below = now
	}
	if now.Sub(st.below) < resolveFor {
		return unwritten
	}
	if _, err := s.st.DB.ExecContext(ctx, `UPDATE alert_events SET resolved_at = ? WHERE id = ?`, now.UnixMilli(), st.event); err != nil {
		return err
	}
	st.firing, st.event, st.started, st.above, st.below = false, 0, 0, time.Time{}, time.Time{}
	s.tell(ctx, r, v, false)
	return unwritten
}

// writeEvent stores the row of an alert that has started; it is tried again on every check until it works.
func (s *Service) writeEvent(ctx context.Context, r rule, st *state) error {
	// People were told, so the row must follow even while Gocker stops: the next start looks for it.
	return s.st.DB.QueryRowContext(context.WithoutCancel(ctx), `INSERT INTO alert_events (rule_id, value, started_at) VALUES (?,?,?) RETURNING id`, r.ID, st.peak, st.started).Scan(&st.event)
}

func (s *Service) tell(ctx context.Context, r rule, v float64, firing bool) {
	ctx = context.WithoutCancel(ctx) // the change is recorded, the message must follow
	name := ""
	link := "/monitoring"
	if r.AppID != "" {
		name, link = r.AppID, "/apps/"+r.AppID
		if a, err := s.st.App(ctx, r.AppID); err == nil {
			name = a.Name
		}
	}
	// The key keeps two rules that start together from being taken for one message.
	e := core.Event{Kind: core.EventAlertFiring, Severity: core.SeverityWarning, AppID: r.AppID, Link: link, Key: r.ID}
	if firing {
		e.Title, e.Body = firingText(r, name, v)
		if r.Metric == metricDisk && v >= 95 {
			e.Severity = core.SeverityCritical
		}
	} else {
		e.Kind, e.Severity = core.EventAlertResolved, core.SeverityInfo
		e.Title, e.Body = resolvedText(r, name, v)
	}
	s.notify.Notify(ctx, e)
}
