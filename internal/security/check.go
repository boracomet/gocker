package security

import (
	"context"
	"log/slog"

	"github.com/boracomet/gocker/internal/core"
)

const (
	statusOK      = "ok"
	statusWarn    = "warn"
	statusBad     = "bad"
	statusUnknown = "unknown"
	statusIgnored = "ignored"

	groupPanel   = "panel"
	groupMachine = "machine"
	groupNetwork = "network"
	groupApps    = "apps"
)

// Command is something to copy into a terminal.
type Command struct {
	Label   core.Text `json:"label"`
	Command string    `json:"command"`
}

// Check is one finding.
type Check struct {
	ID       string    `json:"id"`
	Group    string    `json:"group"`
	Status   string    `json:"status"`
	Title    core.Text `json:"title"`
	Why      core.Text `json:"why"`
	Fix      core.Text `json:"fix"`
	Commands []Command `json:"commands"`
	Link     string    `json:"link"`

	weight   int    // how much it counts in the score
	firewall string // the name of the firewall that was found to be on
}

// check is one thing to look at. look returns nil when it does not apply to this machine.
type check struct {
	id, group string
	weight    int
	name      core.Text // the title when the check itself could not finish
	look      func(context.Context, *env) *Check
}

func okay(title, why core.Text) *Check { return &Check{Status: statusOK, Title: title, Why: why} }

func warn(title, why, fix core.Text, cmds ...Command) *Check {
	return &Check{Status: statusWarn, Title: title, Why: why, Fix: fix, Commands: cmds}
}

func bad(title, why, fix core.Text, cmds ...Command) *Check {
	return &Check{Status: statusBad, Title: title, Why: why, Fix: fix, Commands: cmds}
}

func unknown(title, why, fix core.Text, cmds ...Command) *Check {
	return &Check{Status: statusUnknown, Title: title, Why: why, Fix: fix, Commands: cmds}
}

func (c *Check) at(link string) *Check { c.Link = link; return c }

func cmd(en, tr, command string) Command { return Command{Label: core.T(en, tr), Command: command} }

func (c check) finish(r *Check) Check {
	r.ID, r.Group, r.weight = c.id, c.group, c.weight
	if r.Commands == nil {
		r.Commands = []Command{}
	}
	return *r
}

// runChecks looks at everything at once. A check that is too slow is reported as unknown
// and left behind; its commands are killed by the context.
func runChecks(ctx context.Context, e *env, checks []check) []Check {
	ctx, cancel := context.WithTimeout(ctx, runLimit)
	defer cancel()
	e = e.once(ctx)
	slots := make(chan struct{}, parallel)
	results := make([]chan *Check, len(checks))
	for i, c := range checks {
		results[i] = make(chan *Check, 1)
		go func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				results[i] <- slow(c.name)
				return
			}
			cctx, done := context.WithTimeout(ctx, checkLimit)
			defer done()
			inner := make(chan *Check, 1)
			go func() {
				// Nothing above this goroutine catches a panic: it would end the panel, the proxy and the apps.
				defer func() {
					if v := recover(); v != nil {
						slog.Error("panic in a security check", "check", c.id, "err", v)
						inner <- broken(c.name)
					}
				}()
				inner <- c.look(cctx, e)
			}()
			select {
			case r := <-inner:
				results[i] <- r
			case <-cctx.Done():
				results[i] <- slow(c.name)
			}
		}()
	}
	out := []Check{}
	for i, c := range checks {
		if r := <-results[i]; r != nil {
			out = append(out, c.finish(r))
		}
	}
	return out
}

func slow(name core.Text) *Check {
	return unknown(name, core.T("The check took too long, so we do not know the answer.", "Kontrol çok uzun sürdü, bu yüzden sonucu bilmiyoruz."),
		core.T("Run the security check again in a little while.", "Güvenlik kontrolünü biraz sonra yeniden çalıştırın."))
}

func broken(name core.Text) *Check {
	return unknown(name, core.T("This check failed inside Gocker, so we do not know the answer.", "Bu kontrol Gocker içinde hata verdi, bu yüzden sonucu bilmiyoruz."),
		core.T("Run the security check again. If it keeps happening, look at Gocker's log.", "Güvenlik kontrolünü yeniden çalıştırın. Sorun sürerse Gocker günlüğüne bakın."))
}

// score is the weighted share of what is fine: ok counts fully, a warning half, a bad
// finding nothing. Unknown and ignored items count neither for nor against. Nothing checked is 0.
func score(items []Check) int {
	earned, total := 0, 0
	for _, c := range items {
		switch c.Status {
		case statusOK:
			earned += 2 * c.weight
		case statusWarn:
			earned += c.weight
		case statusBad:
		default:
			continue
		}
		total += 2 * c.weight
	}
	if total == 0 {
		return 0
	}
	return (earned*100 + total/2) / total
}
