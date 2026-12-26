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
	settingOnline = "uptime.online" // the doors answer from here, so their silence means something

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

// prove finds out whether the doors can be reached from here at all, while something else in the internet answers. In
// a network that keeps such connections in, their silence would hide every outage. It asks once after a start, since
// the panel may have moved, again when the doors were silent, and every hour while they are.
func (s *Service) prove(ctx context.Context) {
	s.line.Lock()
	defer s.line.Unlock()
	if s.lost.IsZero() && !s.asked.IsZero() && (s.proved || s.now().Sub(s.asked).Abs() < time.Hour) {
		return
	}
	open := s.knock(ctx)
	if ctx.Err() != nil {
		return
	}
	s.asked, s.proved = s.now(), open
	if err := s.st.SetSetting(ctx, settingOnline, open); err != nil {
		slog.Warn("setting not saved", "key", settingOnline, "err", err)
	}
	if !open {
		s.lost = time.Time{} // the line was never gone
	}
	s.backLocked(ctx)
}

// offline tells whether it is this machine that lost its line, and not the address that did not answer.
func (s *Service) offline(ctx context.Context) bool {
	s.line.Lock()
	defer s.line.Unlock()
	if !s.proved && s.asked.IsZero() {
		if _, err := s.st.Setting(ctx, settingOnline, &s.proved); err != nil {
			return false
		}
	}
	if !s.proved {
		return false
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

var noLine = core.T("The panel's machine has no internet at the moment, so this cannot be checked.", "Panelin makinesinde şu anda internet yok, bu yüzden bu adres kontrol edilemiyor.")

var sleeps = core.T("The app sleeps, because nobody visited it for a while. Gocker does not wake it only to check it.", "Bir süredir ziyaretçisi olmadığı için uygulama uyuyor. Gocker onu yalnızca kontrol etmek için uyandırmaz.")

// hold writes down why a look says nothing about the address: it counts neither as an answer nor as a failure.
func (s *Service) hold(ctx context.Context, c check, why core.Text) error {
	_, err := s.st.DB.ExecContext(ctx, `UPDATE checks SET last_at=?, error=? WHERE id=? AND url=? AND enabled=1`, s.now().UnixMilli(), why.JSON(), c.ID, c.URL)
	return err
}
