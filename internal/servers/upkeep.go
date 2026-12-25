package servers

import (
	"context"
	"log/slog"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/runtime"
)

// The web server of a server faces the internet, so it has to run and to be a recent one.

const (
	renewAfter = 30 * 24 * time.Hour // then at night, by the clock of the panel's machine
	renewLate  = 7 * 24 * time.Hour  // later than that at any hour: some panels sleep at night
	renewAgain = 7 * 24 * time.Hour  // after a newer one did not start
)

// upkeep looks whether the web server is still there and as the panel left it. publish and tell do the rest.
func (s *Service) upkeep(ctx context.Context, v *server) {
	v.mu.Lock()
	on := v.online && v.engine.Available && v.applied && len(v.have) > 0
	v.mu.Unlock()
	if !on {
		return
	}
	st, err := v.front.FrontState(ctx)
	if err != nil {
		return // the next look tells more
	}
	v.mu.Lock()
	if v.state.Start != "" && v.state.Start != st.Start {
		v.shelter.files = nil // it started again and remembers nobody
	}
	v.state = st
	if !st.Running {
		slog.Warn("the web server of a server is gone and is put back", "server", v.row.Name)
		v.applied, v.gone, v.retryAt, v.shelter.files = false, true, time.Time{}, nil
	}
	due := st.Running && renewDue(st.Made, v.renewed, time.Now())
	v.mu.Unlock()
	if due {
		s.renew(ctx, v)
	}
}

// renewDue tells whether it is time to look for a newer web server.
func renewDue(made, looked, now time.Time) bool {
	if made.IsZero() {
		return false
	}
	if looked.After(made) {
		made = looked
	}
	age := now.Sub(made)
	return age > renewAfter && (now.Hour() == 3 || now.Hour() == 4) || age > renewAfter+renewLate
}

func (s *Service) renew(ctx context.Context, v *server) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	changed, err := v.front.RenewFront(ctx)
	if ctx.Err() != nil && !changed {
		return
	}
	now := time.Now()
	v.mu.Lock()
	defer v.mu.Unlock()
	v.renewed, v.stale = now, core.Text{}
	if err != nil && !changed {
		slog.Warn("the web server of a server was not renewed", "server", v.row.Name, "err", err)
		v.renewed = now.Add(renewAgain - renewAfter)
		v.stale = core.T("A newer version of the web server could not be put there, so the old one goes on. Gocker tries again in a week.", "Web sunucusunun yeni sürümü oraya kurulamadı, bu yüzden eskisi çalışmaya devam ediyor. Gocker bir hafta sonra yeniden dener.")
	}
	if changed {
		slog.Info("the web server of a server was renewed", "server", v.row.Name)
	}
	v.shelter.files = nil // either of them has just started
}

// missedFront tells people once that the sites of a server are away, and once that they are back. v.mu is held.
func (v *server) missedFront(why core.Text) *core.Event {
	switch {
	case v.gone && why.EN != "" && !v.goneTold:
		v.goneTold = true
		return &core.Event{Kind: core.EventServerDown, Severity: core.SeverityCritical, Link: "/servers", Key: v.row.ID + "-front",
			Title: core.Tf("The sites on %s cannot be opened", "%s sunucusundaki siteler açılmıyor", v.row.Name), Body: why}
	case v.gone && why.EN == "":
		told := v.goneTold
		v.gone, v.goneTold = false, false
		if told {
			return &core.Event{Kind: core.EventServerUp, Severity: core.SeverityInfo, Link: "/servers", Key: v.row.ID + "-front",
				Title: core.Tf("The sites on %s open again", "%s sunucusundaki siteler yeniden açılıyor", v.row.Name),
				Body:  core.T("The web server there runs again.", "Oradaki web sunucusu yeniden çalışıyor.")}
		}
	}
	return nil
}

var _ front = (*runtime.Docker)(nil)
