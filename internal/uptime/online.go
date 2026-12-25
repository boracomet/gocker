package uptime

import (
	"context"
	"log/slog"
	"net"
	"net/netip"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	settingOnline = "uptime.online" // the doors answered once, so their silence means something

	askAgain = 15 * time.Second // checks that fail together ask only once
	shortest = 2 * time.Minute  // nobody needs to hear of a shorter break
)

// doors are asked whether this machine is online. A connection is opened and closed, nothing is said.
var doors = []string{"1.1.1.1:443", "8.8.8.8:443", "9.9.9.9:443"}

var carriers = netip.MustParsePrefix("100.64.0.0/10") // of providers and of networks like Tailscale

// outside tells whether an address of a connection lies in the internet.
func outside(address string) bool {
	a, err := netip.ParseAddrPort(address)
	if err != nil {
		return false
	}
	ip := a.Addr().Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !carriers.Contains(ip)
}

func knock(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	open := make(chan bool, len(doors))
	for _, at := range doors {
		go func() {
			conn, err := new(net.Dialer).DialContext(ctx, "tcp", at)
			if err == nil {
				_ = conn.Close()
			}
			open <- err == nil
		}()
	}
	for range doors {
		if <-open {
			return true
		}
	}
	return false
}

// prove finds out, once and for good, whether the doors can be reached from here at all. In a network that keeps such
// connections in, their silence would hide every outage.
func (s *Service) prove(ctx context.Context) {
	s.line.Lock()
	defer s.line.Unlock()
	if s.proved || s.asked {
		return
	}
	if _, err := s.st.Setting(ctx, settingOnline, &s.proved); err != nil || s.proved {
		return
	}
	if s.asked = true; s.knock(ctx) {
		if err := s.st.SetSetting(ctx, settingOnline, true); err != nil {
			slog.Warn("setting not saved", "key", settingOnline, "err", err)
		}
		s.proved = true
	}
}

// offline tells whether it is this machine that lost its line, and not the address that did not answer.
func (s *Service) offline(ctx context.Context) bool {
	s.line.Lock()
	defer s.line.Unlock()
	if !s.proved {
		if _, err := s.st.Setting(ctx, settingOnline, &s.proved); err != nil || !s.proved {
			return false
		}
	}
	now := s.now()
	if now.Sub(s.knocked).Abs() < askAgain {
		return !s.lost.IsZero()
	}
	open := s.knock(ctx)
	s.knocked = s.now()
	switch {
	case ctx.Err() != nil:
	case open:
		s.backLocked(ctx)
	case s.lost.IsZero():
		s.lost = now
	}
	return !open
}

// back notes that the internet can be reached.
func (s *Service) back(ctx context.Context) {
	s.line.Lock()
	defer s.line.Unlock()
	s.backLocked(ctx)
}

func (s *Service) backLocked(ctx context.Context) {
	if s.lost.IsZero() {
		return
	}
	away := s.now().Sub(s.lost)
	s.lost = time.Time{}
	if away < shortest {
		return
	}
	s.o.Notify.Notify(ctx, core.Event{Kind: core.EventSiteDown, Severity: core.SeverityWarning, Link: "/sites", Key: "line",
		Title: core.T("The panel's machine had no internet", "Panelin makinesinde internet yoktu"),
		Body: core.Tf("For about %d minutes it could reach nothing outside, so Gocker could not check your addresses. Apps on this machine could probably not be opened either. The line is back now.",
			"Yaklaşık %d dakika boyunca dışarıda hiçbir yere ulaşamadı; bu yüzden Gocker adreslerinizi kontrol edemedi. Bu makinedeki uygulamalar da büyük olasılıkla açılmadı. Bağlantı şimdi geri geldi.", int(away.Minutes()))})
}

// hold writes down that a look says nothing about the address: it counts neither as an answer nor as a failure.
func (s *Service) hold(ctx context.Context, c check) error {
	why := core.T("The panel's machine has no internet at the moment, so this cannot be checked.", "Panelin makinesinde şu anda internet yok, bu yüzden bu adres kontrol edilemiyor.")
	_, err := s.st.DB.ExecContext(ctx, `UPDATE checks SET last_at=?, error=? WHERE id=? AND url=? AND enabled=1`, s.now().UnixMilli(), why.JSON(), c.ID, c.URL)
	return err
}
