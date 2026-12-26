package uptime

import (
	"context"
	"database/sql"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/prom"
)

func (s *Service) Routes(_, api *gin.RouterGroup) {
	g := api.Group("/checks", httpx.Need(core.CapAlerts))
	g.GET("", s.list)
	g.POST("", s.create)
	g.PUT("/:id", s.update)
	g.DELETE("/:id", s.delete)
	g.GET("/:id/history", s.history)
	g.POST("/:id/run", s.run)
	api.GET("/heartbeat", httpx.Need(core.CapAlerts), s.getLife)
	api.PUT("/heartbeat", httpx.Need(core.CapAlerts), s.setLife)
	api.GET("/status-page", httpx.Need(core.CapAlerts), httpx.Need(core.CapSettings), s.getStatus)
	api.PUT("/status-page", httpx.Need(core.CapAlerts), httpx.Need(core.CapSettings), s.setStatus)
}

type view struct {
	check
	Error  string  `json:"error"`
	Up     float64 `json:"up"`     // percent of all looks of the last 24 hours that worked, -1 when there were none
	Asleep bool    `json:"asleep"` // the app sleeps and was not asked the last time
}

func (s *Service) list(c *gin.Context) {
	ctx, p := c.Request.Context(), httpx.User(c)
	all, err := s.all(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	good := map[string]float64{}
	rows, err := s.st.DB.QueryContext(ctx, `SELECT check_id, SUM(total), SUM(bad) FROM check_history WHERE at >= ? GROUP BY check_id`, s.now().Add(-24*time.Hour).UnixMilli())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var total, bad float64
		if err := rows.Scan(&id, &total, &bad); err != nil {
			httpx.Fail(c, err)
			return
		}
		good[id] = 100 * (total - bad) / total
	}
	if err := rows.Err(); err != nil {
		httpx.Fail(c, err)
		return
	}
	items := make([]view, 0, len(all))
	for _, x := range all {
		v := view{check: x, Error: x.Error.In(p.Locale), Up: -1, Asleep: x.Error.EN == sleeps.EN}
		if g, ok := good[x.ID]; ok {
			v.Up = g
		}
		items = append(items, v)
	}
	httpx.OK(c, gin.H{"items": items})
}

// Export adds the watched addresses to the page for monitoring programs.
func (s *Service) Export(ctx context.Context, u *core.Principal, out *prom.Page) error {
	if !u.Can(core.CapAlerts) {
		return nil
	}
	all, err := s.all(ctx)
	if err != nil {
		return err
	}
	for _, x := range all {
		if !x.Enabled || x.Status == statusNew {
			continue
		}
		up := 1.0
		if x.Status == statusDown {
			up = 0
		}
		out.Gauge("gocker_check_up", "1 while a watched address answers, 0 while it is down.", up, "check", x.Name, "id", x.ID)
		out.Gauge("gocker_check_response_seconds", "How long the last answer took.", float64(x.LastMs)/1000, "check", x.Name, "id", x.ID)
		if x.CertUntil > 0 {
			out.Gauge("gocker_check_certificate_expiry_timestamp_seconds", "When the certificate of a watched address ends.", float64(x.CertUntil)/1000, "check", x.Name, "id", x.ID)
		}
	}
	return nil
}

type input struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Method  string `json:"method"`
	Every   int    `json:"every"`
	Timeout int    `json:"timeout"`
	Expect  int    `json:"expect"`
	Keyword string `json:"keyword"`
	Fails   int    `json:"fails"`
	Enabled bool   `json:"enabled"`
}

func read(c *gin.Context) (check, bool) {
	in := input{Method: "GET", Every: 60, Timeout: 10, Fails: 2, Enabled: true}
	if !httpx.Bind(c, &in) {
		return check{}, false
	}
	x, err := in.check()
	if err != nil {
		httpx.Fail(c, err)
		return check{}, false
	}
	return x, true
}

// address reads what a person typed as the address of a page.
func address(in string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(in))
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil || len(in) > 2000 {
		return nil, core.Bad("url", "bad_url", core.T("Type a whole address, for example https://example.com.", "Tam bir adres yazın, örneğin https://example.com."))
	}
	return u, nil
}

func (in input) check() (check, error) {
	x := check{Name: strings.TrimSpace(in.Name), URL: strings.TrimSpace(in.URL), Method: strings.ToUpper(in.Method), Every: in.Every, Timeout: in.Timeout, Expect: in.Expect, Keyword: strings.TrimSpace(in.Keyword), Fails: in.Fails, Enabled: in.Enabled}
	if x.URL != "" && !strings.Contains(x.URL, "://") {
		x.URL = "https://" + x.URL
	}
	u, err := address(x.URL)
	if err != nil {
		return x, err
	}
	if x.Name == "" {
		x.Name = u.Host
	}
	switch {
	case len([]rune(x.Name)) > 80:
		return x, core.Bad("name", "bad_name", core.Tf("Use at most %d characters.", "En fazla %d karakter kullanın.", 80))
	case x.Method != "GET" && x.Method != "HEAD":
		return x, core.Bad("method", "bad_method", core.T("Choose GET or HEAD.", "GET ya da HEAD seçin."))
	case x.Method == "HEAD" && x.Keyword != "":
		return x, core.Bad("keyword", "keyword_needs_get", core.T("Only GET brings the page that could contain the word.", "Kelimeyi içerebilecek sayfayı yalnızca GET getirir."))
	case x.Every < 30 || x.Every > 3600:
		return x, core.Bad("every", "bad_interval", core.T("Choose between 30 seconds and 1 hour.", "30 saniye ile 1 saat arasında seçin."))
	case x.Timeout < 1 || x.Timeout > 30:
		return x, core.Bad("timeout", "bad_timeout", core.T("Choose between 1 and 30 seconds.", "1 ile 30 saniye arasında seçin."))
	case x.Expect != 0 && (x.Expect < 200 || x.Expect > 599):
		return x, core.Bad("expect", "bad_status", core.T("Choose a status between 200 and 599, or leave it empty.", "200 ile 599 arasında bir durum kodu seçin ya da boş bırakın."))
	case len(x.Keyword) > 200:
		return x, core.Bad("keyword", "bad_keyword", core.Tf("Use at most %d characters.", "En fazla %d karakter kullanın.", 200))
	case x.Fails < 1 || x.Fails > 10:
		return x, core.Bad("fails", "bad_fails", core.T("Choose between 1 and 10.", "1 ile 10 arasında seçin."))
	}
	return x, nil
}

func (s *Service) create(c *gin.Context) {
	x, ok := read(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	x.ID, x.Status, x.CreatedAt = core.NewID("chk"), statusNew, core.Now()
	err := s.st.Tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM checks`).Scan(&n); err != nil {
			return err
		}
		if n >= maxChecks {
			return core.Conflict("too_many_checks", core.Tf("There can be at most %d checks.", "En fazla %d kontrol olabilir.", maxChecks))
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO checks (id, name, url, method, every, timeout, expect, keyword, fails, enabled, status, created_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
			x.ID, x.Name, x.URL, x.Method, x.Every, x.Timeout, x.Expect, x.Keyword, x.Fails, x.Enabled, x.Status, x.CreatedAt)
		return err
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "check.create", "check", x.ID, map[string]any{"name": x.Name, "url": x.URL})
	s.poke()
	httpx.OK(c, gin.H{"item": view{check: x, Up: -1}})
}

func (s *Service) update(c *gin.Context) {
	x, ok := read(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	old, err := s.one(ctx, c.Param("id"))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	err = s.st.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE checks SET name=?, url=?, method=?, every=?, timeout=?, expect=?, keyword=?, fails=?, enabled=?, last_at=0 WHERE id=?`,
			x.Name, x.URL, x.Method, x.Every, x.Timeout, x.Expect, x.Keyword, x.Fails, x.Enabled, old.ID); err != nil {
			return err
		}
		if x.URL == old.URL && x.Enabled {
			return nil
		}
		// What was known is about another address, or nobody looks any more.
		if _, err := tx.ExecContext(ctx, `UPDATE checks SET status='new', since=0, failed=0, error='', cert_until=0, cert_told=0 WHERE id=?`, old.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE check_incidents SET ended_at=? WHERE check_id=? AND ended_at=0`, s.now().UnixMilli(), old.ID)
		return err
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "check.update", "check", old.ID, map[string]any{"name": x.Name, "url": x.URL, "enabled": x.Enabled})
	s.poke()
	httpx.OK(c, nil)
}

func (s *Service) delete(c *gin.Context) {
	ctx := c.Request.Context()
	x, err := s.one(ctx, c.Param("id"))
	if err == nil {
		_, err = s.st.DB.ExecContext(ctx, `DELETE FROM checks WHERE id=?`, x.ID)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "check.delete", "check", x.ID, map[string]any{"name": x.Name})
	httpx.OK(c, nil)
}

// run looks at once and answers with what came out.
func (s *Service) run(c *gin.Context) {
	ctx, p := context.WithoutCancel(c.Request.Context()), httpx.User(c)
	x, err := s.one(ctx, c.Param("id"))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if !s.begin(x.ID) {
		httpx.Fail(c, core.Conflict("check_running", core.T("It is being checked right now.", "Şu anda kontrol ediliyor.")))
		return
	}
	defer s.end(x.ID)
	r := s.ask(ctx, x)
	if x.Enabled {
		if err := s.settle(ctx, x, r); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	if r.asleep {
		r.why = sleeps
	}
	httpx.OK(c, gin.H{"ok": r.why.IsZero(), "asleep": r.asleep, "error": r.why.In(p.Locale), "ms": r.ms})
}

var ranges = map[string]struct{ span, step time.Duration }{
	"1h": {time.Hour, slot}, "24h": {24 * time.Hour, 30 * time.Minute}, "7d": {7 * 24 * time.Hour, 3 * time.Hour}, "30d": {keep, 12 * time.Hour},
}

type point struct {
	At    int64 `json:"at"`
	Total int64 `json:"total"`
	Bad   int64 `json:"bad"`
	Ms    int64 `json:"ms"` // on average
}

type incident struct {
	ID        string `json:"id"`
	StartedAt int64  `json:"startedAt"`
	EndedAt   int64  `json:"endedAt"` // 0 while it lasts
	Error     string `json:"error"`
}

func (s *Service) history(c *gin.Context) {
	ctx, p := c.Request.Context(), httpx.User(c)
	x, err := s.one(ctx, c.Param("id"))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	r, ok := ranges[c.DefaultQuery("range", "24h")]
	if !ok {
		httpx.Fail(c, core.Bad("range", "bad_range", core.T("Choose 1 hour, 24 hours, 7 days or 30 days.", "1 saat, 24 saat, 7 gün veya 30 gün seçin.")))
		return
	}
	step := r.step.Milliseconds()
	last := s.now().UnixMilli() / step * step
	first := last - r.span.Milliseconds() + step
	points := make([]point, 0, (last-first)/step+1)
	for at := first; at <= last; at += step {
		points = append(points, point{At: at})
	}
	rows, err := s.st.DB.QueryContext(ctx, `SELECT at, total, bad, ms FROM check_history WHERE check_id=? AND at>=?`, x.ID, first)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	defer rows.Close()
	var total, bad int64
	for rows.Next() {
		var v point
		if err := rows.Scan(&v.At, &v.Total, &v.Bad, &v.Ms); err != nil {
			httpx.Fail(c, err)
			return
		}
		if i := (v.At - first) / step; i >= 0 && i < int64(len(points)) {
			points[i].Total += v.Total
			points[i].Bad += v.Bad
			points[i].Ms += v.Ms
		}
		total, bad = total+v.Total, bad+v.Bad
	}
	if err := rows.Err(); err != nil {
		httpx.Fail(c, err)
		return
	}
	rows.Close()
	for i, v := range points {
		if good := v.Total - v.Bad; good > 0 {
			points[i].Ms = v.Ms / good
		}
	}
	troubles, err := s.incidents(ctx, x.ID, p.Locale)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	up := -1.0
	if total > 0 {
		up = 100 * float64(total-bad) / float64(total)
	}
	httpx.OK(c, gin.H{"stepSeconds": step / 1000, "points": points, "up": up, "incidents": troubles})
}

func (s *Service) incidents(ctx context.Context, id, locale string) ([]incident, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT id, started_at, ended_at, error FROM check_incidents WHERE check_id=? ORDER BY started_at DESC LIMIT 20`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []incident{}
	for rows.Next() {
		var v incident
		var why string
		if err := rows.Scan(&v.ID, &v.StartedAt, &v.EndedAt, &why); err != nil {
			return nil, err
		}
		reason, err := core.ReadText(why)
		if err != nil {
			return nil, err
		}
		v.Error = reason.In(locale)
		out = append(out, v)
	}
	return out, rows.Err()
}
