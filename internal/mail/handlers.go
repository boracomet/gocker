package mail

import (
	"database/sql"
	"errors"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// Routes implements httpx.Module.
func (s *Service) Routes(_, api *gin.RouterGroup) {
	g := api.Group("/mail", httpx.Need(core.CapMail))
	g.GET("/settings", func(c *gin.Context) { httpx.OK(c, s.cfg.Load().view()) })
	g.PUT("/settings", choosesServer, s.confirm, s.putSettings)
	g.GET("/presets", func(c *gin.Context) { httpx.OK(c, gin.H{"items": presets}) })
	g.POST("/test", s.postTest)
	g.GET("/outbox", s.getOutbox)
	g.POST("/outbox/:id/retry", s.postRetry)
	g.DELETE("/outbox/:id", s.deleteMail)
	g.GET("/dns", s.getDNS)
}

func (s *Service) record(c *gin.Context, action, id string, detail map[string]any) {
	s.audit.Record(c.Request.Context(), httpx.User(c), action, "mail", id, detail)
}

var (
	errConfirm = &core.Error{Status: 403, Code: "confirm_required", Message: core.T("Please type your password again to continue.", "Devam etmek için lütfen şifrenizi yeniden yazın.")}
	errServer  = &core.Error{Status: 403, Code: "forbidden", Message: core.T(
		"Only owners and administrators may choose the mail server, because the links for new passwords travel through it. You can still send a test mail and see what was sent.",
		"E-posta sunucusunu yalnızca sahipler ve yöneticiler seçebilir, çünkü yeni parola bağlantıları onun üzerinden gider. Siz yine de deneme iletisi gönderebilir ve gönderilenleri görebilirsiniz.")}
)

// choosesServer lets only people pass who may do everything: whoever runs the mail server can read the links
// for new passwords and open every account with them.
func choosesServer(c *gin.Context) {
	if !httpx.User(c).Can(core.CapAll) {
		httpx.Fail(c, errServer)
	}
}

func (s *Service) putSettings(c *gin.Context) {
	var in settingsInput
	if !httpx.Bind(c, &in) {
		return
	}
	cfg, err := s.save(c.Request.Context(), in)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.record(c, "mail.settings", "settings", map[string]any{"host": cfg.Host, "port": cfg.Port, "security": cfg.Security, "passwordChanged": in.Password != nil})
	httpx.OK(c, cfg.view())
}

func (s *Service) postTest(c *gin.Context) {
	var in struct {
		To string `json:"to"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	if !ValidAddress(in.To) {
		httpx.Fail(c, core.Bad("to", "bad_address", core.T("Write the address like name@example.com.", "Adresi ad@example.com biçiminde yazın.")))
		return
	}
	cfg := *s.cfg.Load()
	if !cfg.ready() {
		httpx.Fail(c, errNotConfigured)
		return
	}
	password, err := s.password(cfg)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	user := httpx.User(c)
	if !s.tests.Allow(user.UserID, s.now()) {
		httpx.Fail(c, core.ErrTooMany)
		return
	}
	locale := user.Locale
	t := func(en, tr string) string { return core.T(en, tr).In(locale) }
	msg, err := s.compose(cfg, in.To, letter{
		Locale:  locale,
		Subject: t("Gocker test mail", "Gocker deneme iletisi"),
		Heading: t("Your mail works", "E-postanız çalışıyor"),
		Body: t("This is a test from your Gocker panel. If you can read it, outgoing mail is set up correctly.",
			"Bu, Gocker panelinizden bir deneme iletisidir. Bunu okuyabiliyorsanız giden posta doğru ayarlanmış demektir."),
	}, core.NewID("test"), s.now())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.record(c, "mail.test", "settings", map[string]any{"to": in.To})
	out := gin.H{"ok": true, "detail": "", "message": core.T("The server accepted the test mail. Check the inbox, and the spam folder too.",
		"Sunucu deneme iletisini kabul etti. Gelen kutusunu ve istenmeyen klasörünü kontrol edin.")}
	maybeSent, err := s.transmit(c.Request.Context(), cfg, password, in.To, msg, s.live)
	switch {
	case maybeSent:
		out = gin.H{"ok": false, "detail": "", "message": core.T("The server took the mail but did not confirm it in time. Look in the inbox: it may have arrived all the same.",
			"Sunucu iletiyi aldı ama zamanında onaylamadı. Gelen kutusuna bakın: ileti yine de ulaşmış olabilir.")}
	case err != nil:
		out = gin.H{"ok": false, "message": explain(err, cfg), "detail": detail(err, cfg.Username, password)}
	}
	httpx.OK(c, out)
}

type mailItem struct {
	ID        string `json:"id"`
	To        string `json:"to"`
	Subject   string `json:"subject"`
	Status    string `json:"status"`
	Attempts  int    `json:"attempts"`
	NextAt    int64  `json:"nextAt"`
	LastError string `json:"lastError"`
	CreatedAt int64  `json:"createdAt"`
	SentAt    int64  `json:"sentAt"`
}

// public hides the internal states: to a person a mail being sent is still waiting.
func public(status string) string {
	if status == statusSent || status == statusFailed {
		return status
	}
	return statusQueued
}

func (s *Service) getOutbox(c *gin.Context) {
	status := c.Query("status")
	if status != "" && status != statusQueued && status != statusSent && status != statusFailed {
		httpx.Fail(c, core.Bad("status", "bad_status", core.T("Choose waiting, sent or failed.", "Bekleyen, gönderilen ya da başarısız seçin.")))
		return
	}
	limit, err := strconv.Atoi(c.DefaultQuery("limit", "50"))
	if err != nil || limit < 1 || limit > 200 {
		limit = 50
	}
	ctx, user := c.Request.Context(), httpx.User(c)
	locale := user.Locale
	// Subjects name apps, and the names of apps must not reach people who may not see them.
	seesApps := user.AppLevel(core.GrantAny, "") >= core.LevelView
	counts := map[string]int{statusQueued: 0, statusSent: 0, statusFailed: 0}
	rows, err := s.store.DB.QueryContext(ctx, `SELECT status, COUNT(*) FROM outbox GROUP BY status`)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			httpx.Fail(c, err)
			return
		}
		counts[public(st)] += n
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		httpx.Fail(c, err)
		return
	}
	list, err := s.store.DB.QueryContext(ctx, `SELECT id, to_addr, subject, status, attempts, next_at, last_error, created_at, sent_at FROM outbox
		WHERE ?1 = '' OR status = ?1 OR (?1 = 'queued' AND status NOT IN ('sent','failed')) ORDER BY created_at DESC, id LIMIT ?2`, status, limit)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	defer list.Close()
	items := []mailItem{}
	for list.Next() {
		var m mailItem
		if err := list.Scan(&m.ID, &m.To, &m.Subject, &m.Status, &m.Attempts, &m.NextAt, &m.LastError, &m.CreatedAt, &m.SentAt); err != nil {
			httpx.Fail(c, err)
			return
		}
		m.Status, m.LastError = public(m.Status), decodeFailure(m.LastError, locale)
		if m.Status != statusQueued {
			m.NextAt = 0
		}
		if !seesApps {
			m.Subject = core.T("Hidden, because your role does not see every app", "Gizli, çünkü rolünüz bütün uygulamaları görmüyor").In(locale)
		}
		items = append(items, m)
	}
	if err := list.Err(); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items, "counts": counts})
}

func (s *Service) postRetry(c *gin.Context) {
	id, ctx := c.Param("id"), c.Request.Context()
	var status string
	err := s.store.DB.QueryRowContext(ctx, `SELECT status FROM outbox WHERE id=?`, id).Scan(&status)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		httpx.Fail(c, core.ErrNotFound)
		return
	case err != nil:
		httpx.Fail(c, err)
		return
	case status == statusSent:
		httpx.Fail(c, core.Conflict("already_sent", core.T("This mail was already sent. Its content was erased, so it cannot be sent again.",
			"Bu ileti zaten gönderildi. İçeriği silindiği için yeniden gönderilemez.")))
		return
	}
	// A mail that is being sent right now is left alone.
	if _, err := s.store.DB.ExecContext(ctx, `UPDATE outbox SET status=?, attempts=0, next_at=?, last_error='' WHERE id=? AND status IN (?,?,?)`,
		statusQueued, s.now().UnixMilli(), id, statusQueued, statusRecovered, statusFailed); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.hold.release() // somebody wants to know now
	s.wakeUp()
	s.record(c, "mail.retry", id, nil)
	httpx.OK(c, nil)
}

func (s *Service) deleteMail(c *gin.Context) {
	id := c.Param("id")
	res, err := s.store.DB.ExecContext(c.Request.Context(), `DELETE FROM outbox WHERE id=?`, id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		httpx.Fail(c, core.ErrNotFound)
		return
	}
	s.record(c, "mail.delete", id, nil)
	httpx.OK(c, nil)
}
