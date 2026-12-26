package alerts

import (
	"context"
	"errors"
	"fmt"
	"runtime"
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

// spot is what a state belongs to: a rule for whole machines watches each of them for itself.
type spot struct{ rule, server string } // server is "" for this machine and for apps

func (p spot) key() string {
	if p.server == "" {
		return p.rule
	}
	return p.rule + "@" + p.server
}

// here is this machine, with what was measured a moment ago.
func (s *Service) here(now time.Time) core.MachineState {
	out := core.MachineState{Cores: runtime.NumCPU(), CPU: -1, Load: -1}
	m, ok := s.usage.Reading()
	if !ok || now.Sub(time.UnixMilli(m.At)) > machineStale {
		return out
	}
	if m.CPUOK {
		out.CPU = m.CPU
	}
	if m.LoadOK && m.Cores > 0 {
		out.Load, out.Cores = m.Load1, m.Cores
	}
	if m.MemOK {
		out.MemUsed, out.MemTotal = m.MemUsed, m.MemTotal
	}
	out.DiskUsed, out.DiskTotal = m.FullUsed, m.FullTotal
	return out
}

// ofMachine is the value of a rule on one machine, if it was measured.
func ofMachine(metric string, m core.MachineState) (float64, bool) {
	switch {
	case metric == metricCPU && m.CPU >= 0:
		return m.CPU, true
	case metric == metricMemory && m.MemTotal > 0:
		return float64(m.MemUsed) / float64(m.MemTotal) * 100, true
	case metric == metricDisk && m.DiskTotal > 0:
		return float64(m.DiskUsed) / float64(m.DiskTotal) * 100, true
	case metric == metricLoad && m.Load >= 0 && m.Cores > 0:
		return m.Load / float64(m.Cores), true
	}
	return 0, false
}

// ofApp is the value of a rule about an app. An app without a limit may use all the memory of its machines, on.
func ofApp(r rule, now time.Time, apps []metrics.AppUsage, on []core.MachineState) (float64, bool) {
	i := slices.IndexFunc(apps, func(a metrics.AppUsage) bool { return a.AppID == r.AppID })
	if i < 0 || now.Sub(time.UnixMilli(apps[i].At)) > appStale {
		return 0, false
	}
	a := apps[i]
	if r.Metric == metricCPU {
		return a.CPUPercent, true
	}
	limit := a.MemoryLimit
	if limit == 0 {
		for _, m := range on {
			if m.MemTotal == 0 {
				return 0, false
			}
			limit += m.MemTotal
		}
	}
	if r.Metric != metricMemory || limit == 0 {
		return 0, false
	}
	return float64(a.MemoryBytes) / float64(limit) * 100, true
}

// machinesOf picks the machines an app runs on. One that is not known counts as one that says nothing.
func machinesOf(a core.App, all []core.MachineState) []core.MachineState {
	var out []core.MachineState
	for _, id := range append([]string{a.ServerID}, a.Others()...) {
		m := core.MachineState{ID: id, CPU: -1, Load: -1}
		if i := slices.IndexFunc(all, func(m core.MachineState) bool { return m.ID == id }); i >= 0 {
			m = all[i]
		}
		out = append(out, m)
	}
	return out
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
	var errs []error // a rule that fails must not keep the others from being checked
	now := s.now()
	machines := append([]core.MachineState{s.here(now)}, s.servers()...)
	for at := range s.state {
		if !slices.ContainsFunc(rules, func(r rule) bool { return r.ID == at.rule }) {
			delete(s.state, at) // the rule or its app was deleted
		} else if !slices.ContainsFunc(machines, func(m core.MachineState) bool { return m.ID == at.server }) {
			if err := s.close(ctx, at); err != nil { // the server is not part of this panel any more
				errs = append(errs, err)
			}
		}
	}
	usage := s.usage.AppUsage()
	var apps []core.App
	if slices.ContainsFunc(rules, func(r rule) bool { return r.Enabled && r.AppID != "" && r.Metric == metricMemory }) {
		if apps, err = s.st.Apps(ctx); err != nil {
			return err
		}
	}
	note := func(r rule, m core.MachineState, v float64, have bool) {
		at := spot{r.ID, m.ID}
		st := s.state[at]
		if st == nil {
			st = &state{}
			s.state[at] = st
		}
		var err error
		if have {
			err = s.step(ctx, r, m, st, v, now)
		} else {
			st.value = nil
			err = s.unmeasured(ctx, r, st, now)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("rule %s: %w", at.key(), err))
		}
	}
	for _, r := range rules {
		switch {
		case !r.Enabled:
		case aboutVisitors(r.Metric):
			v, have := s.visitors(r)
			note(r, core.MachineState{}, v, have)
		case r.AppID != "":
			var on []core.MachineState
			if i := slices.IndexFunc(apps, func(a core.App) bool { return a.ID == r.AppID }); i >= 0 {
				on = machinesOf(apps[i], machines)
			}
			v, have := ofApp(r, now, usage, on)
			note(r, core.MachineState{}, v, have)
		default:
			for _, m := range machines {
				v, have := ofMachine(r.Metric, m)
				note(r, m, v, have)
			}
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
	if !stopped && !a.Asleep() && now.Sub(st.seen) < appGone {
		return nil
	}
	if err := s.close(ctx, spot{rule: r.ID}); err != nil {
		return err
	}
	e := core.Event{Kind: core.EventAlertResolved, Severity: core.SeverityInfo, AppID: r.AppID, Link: "/apps/" + r.AppID, Key: r.ID}
	e.Title, e.Body = goneText(a.Name, stopped)
	if a.Asleep() {
		e.Title, e.Body = sleepText(a.Name)
	}
	s.notify.Notify(context.WithoutCancel(ctx), e)
	return nil
}

// step moves one rule forward with a measured value.
func (s *Service) step(ctx context.Context, r rule, m core.MachineState, st *state, v float64, now time.Time) error {
	// After a stretch without values nothing is known about the time in between, so the clocks start again.
	gap := machineStale
	if r.AppID != "" || m.ID != "" {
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
		s.tell(ctx, r, m, v, true)
		return s.writeEvent(ctx, r, m, st)
	}

	var unwritten error
	if st.event == 0 {
		unwritten = s.writeEvent(ctx, r, m, st)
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
	s.tell(ctx, r, m, v, false)
	return unwritten
}

// writeEvent stores the row of an alert that has started; it is tried again on every check until it works.
func (s *Service) writeEvent(ctx context.Context, r rule, m core.MachineState, st *state) error {
	// People were told, so the row must follow even while Gocker stops: the next start looks for it.
	return s.st.DB.QueryRowContext(context.WithoutCancel(ctx), `INSERT INTO alert_events (rule_id, server_id, value, started_at) VALUES (?,?,?,?) RETURNING id`, r.ID, m.ID, st.peak, st.started).Scan(&st.event)
}

func (s *Service) tell(ctx context.Context, r rule, m core.MachineState, v float64, firing bool) {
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
	e := core.Event{Kind: core.EventAlertFiring, Severity: core.SeverityWarning, AppID: r.AppID, Link: link, Key: spot{r.ID, m.ID}.key()}
	if firing {
		e.Title, e.Body = firingText(r, name, v)
		if r.Metric == metricDisk && v >= 95 {
			e.Severity = core.SeverityCritical
		}
	} else {
		e.Kind, e.Severity = core.EventAlertResolved, core.SeverityInfo
		e.Title, e.Body = resolvedText(r, name, v)
	}
	if m.ID != "" {
		e.Link = "/servers"
		e.Title = core.Tf("Server %s: %s", "%s sunucusu: %s", m.Name, e.Title)
	}
	s.notify.Notify(ctx, e)
}
