package deploy

import (
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	crashAfter  = 3 // deaths in a row before people are told
	longestWait = 5 * time.Minute
)

// watch counts how often a live app ended by itself. Guarded by Service.mu.
type watch struct {
	instance string
	restarts int       // restarts already counted
	up       bool      // it should be running: the next time it is not, that is a death
	since    time.Time // when the current run was first seen
	deaths   int
	next     time.Time // not started again before this
	exitCode int
	crashed  bool
	why      core.Text // a reason to tell people that is not in the output of the app
}

// text says why the app is not running.
func (w *watch) text() core.Text {
	if w.why.EN != "" {
		return w.why
	}
	return crashText(w.exitCode)
}

// watching begins with an app that was just started.
func watching(inst core.Instance, now time.Time) watch {
	return watch{instance: inst.ID, restarts: inst.Restarts, up: true, since: now}
}

// news is what observe found out.
type news struct {
	died, crashed, recovered bool
}

// observe compares the instance with what we saw last time. inst.Running is false when it is gone.
func (w *watch) observe(now time.Time, inst core.Instance, steady time.Duration) news {
	if w.instance != inst.ID {
		*w = watching(inst, now)
	}
	if inst.Restarts < 0 { // not known this time
		inst.Restarts = w.restarts
	} else if w.restarts < 0 {
		w.restarts = inst.Restarts
	}
	var n news
	died := max(inst.Restarts-w.restarts, 0) // its driver starts it again by itself and counts that
	switch {
	case !inst.Running:
		if died > 0 { // this death may be among them
			w.restarts = inst.Restarts
		} else if w.up {
			died = 1
			if inst.Restarts >= 0 {
				w.restarts = inst.Restarts + 1 // the driver may count it later: the same death
			}
		}
		w.up = false
	case died > 0 || !w.up:
		w.restarts, w.up, w.since, w.why = inst.Restarts, true, now, core.Text{}
	default: // the same run as last time. Only that counts as steady: a long pause between two starts does not.
		w.restarts = inst.Restarts
		if w.deaths > 0 && now.Sub(w.since) >= steady {
			n.recovered = w.crashed
			w.deaths, w.crashed = 0, false
		}
	}
	if died > 0 {
		n = w.die(now, died, inst.ExitCode)
	}
	return n
}

// die counts deaths. The first ones are answered with a start at once, later ones with a growing pause.
func (w *watch) die(now time.Time, times, exitCode int) news {
	w.deaths += times
	w.next, w.exitCode = now, exitCode
	if over := w.deaths - crashAfter; over >= 0 {
		w.next = now.Add(min(30*time.Second<<min(over, 8), longestWait))
	}
	n := news{died: true, crashed: !w.crashed && w.deaths >= crashAfter}
	w.crashed = w.crashed || n.crashed
	return n
}
