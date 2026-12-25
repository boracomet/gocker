package uptime

import (
	"context"
	"database/sql"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// The status page is open to everybody under a name of its own. It shows only what somebody chose for it, under the
// names typed for it: never an address, the name of a check or the reason of an outage.

const (
	settingStatus = "uptime.status"

	day       = 24 * time.Hour
	shownDays = 90
	maxShown  = 50               // checks on the page, and outages
	pause     = 5 * time.Second  // so long nobody tries again after the page could not be made
	fresh     = 30 * time.Second // the page is not made anew more often than this
	stale     = 10 * time.Minute // older than this it is not shown, even when the database does not answer
)

// statusPage is what somebody chose for the page.
type statusPage struct {
	On        bool     `json:"on"`
	Host      string   `json:"host"`
	Title     string   `json:"title"`
	Message   string   `json:"message"`
	MessageAt int64    `json:"messageAt"` // when it was typed, 0 without one
	Items     []listed `json:"items"`     // in the order of the page
}

type listed struct {
	ID   string `json:"id"`   // of the check
	Name string `json:"name"` // what visitors read
}

func (s *Service) loadStatus() {
	p := &statusPage{}
	if _, err := s.st.Setting(context.Background(), settingStatus, p); err != nil {
		slog.Error("setting not read", "key", settingStatus, "err", err)
	}
	s.chosen.Store(p)
}

// StatusHost is the name of the status page, "" while it is off.
func (s *Service) StatusHost() string {
	if p := s.chosen.Load(); p.On {
		return p.Host
	}
	return ""
}

func (s *Service) getStatus(c *gin.Context) {
	s.answerStatus(c, nil)
}

func (s *Service) answerStatus(c *gin.Context, more gin.H) {
	all, err := s.all(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	p := *s.chosen.Load()
	p.Items = slices.DeleteFunc(append([]listed{}, p.Items...), func(l listed) bool {
		return !slices.ContainsFunc(all, func(x check) bool { return x.ID == l.ID })
	})
	out := gin.H{"item": p, "url": "", "problem": core.Text{}}
	if p.On && s.o.Where != nil {
		out["url"], out["problem"] = s.o.Where(p.Host)
	}
	for k, v := range more {
		out[k] = v
	}
	httpx.OK(c, out)
}

func (s *Service) setStatus(c *gin.Context) {
	var in statusPage
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	s.saving.Lock()
	defer s.saving.Unlock()
	old := s.chosen.Load()
	in, err := s.readStatus(ctx, in, *old)
	if err == nil {
		err = s.st.SetSetting(ctx, settingStatus, in)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.making.Lock() // whoever makes the page right now still has the old choice
	s.chosen.Store(&in)
	s.made.Store(nil)
	s.broken = nil
	s.making.Unlock()
	s.o.Audit.Record(ctx, httpx.User(c), "status.update", "settings", settingStatus, map[string]any{"on": in.On, "host": in.Host, "items": len(in.Items)})
	more := gin.H{}
	if in.On && s.o.Leads != nil {
		ok, message := s.o.Leads(ctx, in.Host)
		more["dns"] = gin.H{"ok": ok, "message": message}
	}
	s.answerStatus(c, more)
}

func (s *Service) readStatus(ctx context.Context, in, old statusPage) (statusPage, error) {
	in.Title, in.Message = strings.TrimSpace(in.Title), strings.TrimSpace(strings.ReplaceAll(in.Message, "\r\n", "\n"))
	in.Host = strings.TrimSpace(in.Host)
	switch {
	case len([]rune(in.Title)) > 80:
		return in, core.Bad("title", "bad_title", core.Tf("Use at most %d characters.", "En fazla %d karakter kullanın.", 80))
	case len([]rune(in.Message)) > 1000:
		return in, core.Bad("message", "bad_message", core.Tf("Use at most %d characters.", "En fazla %d karakter kullanın.", 1000))
	case len(in.Items) > maxShown:
		return in, core.Bad("items", "too_many_items", core.Tf("The status page can show at most %d checks.", "Durum sayfası en fazla %d kontrol gösterebilir.", maxShown))
	case in.On && len(in.Items) == 0:
		return in, core.Bad("items", "no_items", core.T("Choose at least one check that the page shall show.", "Sayfanın göstereceği en az bir kontrol seçin."))
	}
	if s.o.Free != nil && (in.On || in.Host != "") {
		host, err := s.o.Free(ctx, in.Host, s.StatusHost()) // while the page is off, an app may have taken its name
		if err != nil {
			return in, err
		}
		in.Host = host
	}
	in.MessageAt = 0
	if in.Message != "" {
		if in.MessageAt = old.MessageAt; in.Message != old.Message {
			in.MessageAt = s.now().UnixMilli()
		}
	}
	all, err := s.all(ctx)
	if err != nil {
		return in, err
	}
	seen := map[string]bool{}
	for i := range in.Items {
		l := &in.Items[i]
		l.Name = strings.TrimSpace(l.Name)
		if seen[l.ID] || !slices.ContainsFunc(all, func(x check) bool { return x.ID == l.ID }) {
			return in, core.Bad("items", "no_check", core.T("One of the chosen checks does not exist any more. Open this page again.", "Seçilen kontrollerden biri artık yok. Bu sayfayı yeniden açın."))
		}
		seen[l.ID] = true
		if n := len([]rune(l.Name)); n == 0 || n > 80 {
			return in, core.Bad("items", "bad_item_name", core.T("Give every chosen check a name for the visitors, with at most 80 characters.", "Seçilen her kontrole ziyaretçilerin göreceği, en fazla 80 karakterlik bir ad verin."))
		}
	}
	return in, nil
}

// rollDays adds up the days that are over, in UTC. The page looks back further than the history is kept.
func (s *Service) rollDays(ctx context.Context) error {
	today := s.now().Truncate(day)
	// The history of the oldest day may be half deleted already, so a day never gets smaller.
	return s.st.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO check_days (check_id, day, total, bad)
			SELECT check_id, at - at % 86400000, SUM(total), SUM(bad) FROM check_history WHERE at < ? GROUP BY check_id, at - at % 86400000
			ON CONFLICT (check_id, day) DO UPDATE SET total=excluded.total, bad=excluded.bad WHERE excluded.total > check_days.total`, today.UnixMilli()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM check_days WHERE day < ?`, today.Add(-shownDays*day).UnixMilli())
		return err
	})
}

// facts is what the page says, before it is said in a language.
type facts struct {
	at      time.Time
	title   string
	message string
	typed   time.Time
	checks  []fact
	outages []outage
	more    bool // there were more outages than the page shows

	mu    sync.Mutex
	pages map[string][]byte // by language
}

type fact struct {
	name  string
	state string             // statusUp, statusDown, or statusNew when nobody knows
	days  [shownDays]dayFact // the last one is today
}

type dayFact struct{ total, bad int64 }

type outage struct {
	name       string
	began, end time.Time // no end while it lasts
}

// current returns what the page says now. While one visitor waits for it to be made anew, all others get the last one.
func (s *Service) current(ctx context.Context) (*facts, error) {
	last := s.made.Load()
	if last != nil {
		age := s.now().Sub(last.at).Abs()
		if age < fresh || age < stale && !s.making.TryLock() {
			return last, nil
		}
		if age >= stale {
			s.making.Lock()
		}
	} else {
		s.making.Lock()
	}
	defer s.making.Unlock()
	if last = s.made.Load(); last != nil && s.now().Sub(last.at).Abs() < fresh {
		return last, nil // somebody else was quicker
	}
	if s.broken == nil || s.now().Sub(s.tried).Abs() >= pause {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		f, err := s.gather(ctx, *s.chosen.Load())
		if s.broken, s.tried = err, s.now(); err == nil {
			s.made.Store(f)
			return f, nil
		}
		slog.Warn("the status page could not be made", "err", err)
	}
	if last != nil && s.now().Sub(last.at).Abs() < stale {
		return last, nil
	}
	return nil, s.broken
}

func (s *Service) gather(ctx context.Context, p statusPage) (*facts, error) {
	now := s.now()
	f := &facts{at: now, title: p.Title, message: p.Message, typed: time.UnixMilli(p.MessageAt), pages: map[string][]byte{}}
	all, err := s.all(ctx)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, l := range p.Items {
		i := slices.IndexFunc(all, func(x check) bool { return x.ID == l.ID })
		if i < 0 {
			continue // deleted since
		}
		names[l.ID] = l.Name
		one := fact{name: l.Name, state: known(all[i], now)}
		if err := s.fillDays(ctx, l.ID, now, &one); err != nil {
			return nil, err
		}
		f.checks = append(f.checks, one)
	}
	return f, s.fillOutages(ctx, names, f)
}

// known is the state of a check as far as it is certain right now.
func known(c check, now time.Time) string {
	silent := c.LastAt > 0 && now.Sub(time.UnixMilli(c.LastAt)) > 2*time.Duration(c.Every)*time.Second+2*time.Minute
	held := c.Status == statusUp && c.Error.EN == noLine.EN
	if !c.Enabled || silent || held {
		return statusNew
	}
	return c.Status
}

func (s *Service) fillDays(ctx context.Context, id string, now time.Time, f *fact) error {
	first := now.Truncate(day).Add(-(shownDays - 1) * day)
	// The history tells about today, and about yesterday when that was not added up yet.
	for _, q := range []struct {
		sql  string
		from time.Time
	}{
		{`SELECT day, total, bad FROM check_days WHERE check_id=? AND day>=?`, first},
		{`SELECT at - at % 86400000, SUM(total), SUM(bad) FROM check_history WHERE check_id=? AND at>=? GROUP BY at - at % 86400000`, now.Truncate(day).Add(-day)},
	} {
		err := s.each(ctx, q.sql, []any{id, q.from.UnixMilli()}, func(scan func(...any) error) error {
			var at int64
			var d dayFact
			if err := scan(&at, &d.total, &d.bad); err != nil {
				return err
			}
			if i := int(time.UnixMilli(at).Sub(first) / day); i >= 0 && i < shownDays {
				f.days[i] = d
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) fillOutages(ctx context.Context, names map[string]string, f *facts) error {
	since := f.at.Truncate(day).Add(-(shownDays - 1) * day).UnixMilli()
	return s.each(ctx, `SELECT check_id, started_at, ended_at FROM check_incidents WHERE ended_at=0 OR ended_at>=? ORDER BY started_at DESC`, []any{since}, func(scan func(...any) error) error {
		var id string
		var began, end int64
		if err := scan(&id, &began, &end); err != nil {
			return err
		}
		name, ok := names[id]
		if !ok {
			return nil
		}
		if f.more = len(f.outages) == maxShown; f.more {
			return nil
		}
		o := outage{name: name, began: time.UnixMilli(began)}
		if end > 0 {
			o.end = time.UnixMilli(end)
		}
		f.outages = append(f.outages, o)
		return nil
	})
}

func (s *Service) each(ctx context.Context, q string, args []any, row func(scan func(...any) error) error) error {
	rows, err := s.st.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := row(rows.Scan); err != nil {
			return err
		}
	}
	return rows.Err()
}
