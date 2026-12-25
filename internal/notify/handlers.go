package notify

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// Routes implements httpx.Module.
func (s *Service) Routes(_, api *gin.RouterGroup) {
	g := api.Group("/channels", httpx.Need(core.CapAlerts))
	g.GET("", s.list)
	g.POST("", s.create)
	g.PUT("/:id", s.update)
	g.DELETE("/:id", s.remove)
	g.POST("/:id/test", s.test)
	api.GET("/messages", httpx.Need(core.CapAlerts), s.messages)
}

type channelInput struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Config struct {
		config
		Inside *bool `json:"inside"` // left out: as it is
	} `json:"config"`
	Events  []string `json:"events"`
	Enabled bool     `json:"enabled"`
}

type channelView struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	Name      string   `json:"name"`
	Target    string   `json:"target"`
	Inside    bool     `json:"inside"`
	Events    []string `json:"events"`
	Enabled   bool     `json:"enabled"`
	LastError string   `json:"lastError"`
}

func (c channel) view(locale string) channelView {
	v := channelView{c.id, c.kind, c.name, c.masked(), c.config.Inside, c.events, c.enabled, ""}
	var t core.Text
	if c.lastError != "" && json.Unmarshal([]byte(c.lastError), &t) == nil {
		v.LastError = t.In(locale)
	}
	return v
}

// outbox tells what became of mails. For a mail channel "sent" only means that the mail waits in the outbox;
// without this question alerts could fail for weeks while the channel looks healthy.
type outbox interface {
	Trouble(ctx context.Context, to string) core.Text
}

func (s *Service) list(c *gin.Context) {
	channels, err := s.channels(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	items := []channelView{}
	for _, ch := range channels {
		v := ch.view(httpx.User(c).Locale)
		if box, ok := s.mail.(outbox); ok && ch.kind == kindMail && ch.enabled && v.LastError == "" {
			v.LastError = box.Trouble(c.Request.Context(), ch.config.To).In(httpx.User(c).Locale)
		}
		items = append(items, v)
	}
	httpx.OK(c, gin.H{"items": items, "events": offered})
}

const testKind = "test"

var errSeesTooLittle = &core.Error{Status: 403, Code: "needs_all_apps", Field: "events", Message: core.T(
	"These messages contain the names of all apps, and your role does not see every app. Choose only the sign-in event, or ask an administrator to set this up.",
	"Bu mesajlar bütün uygulamaların adlarını içerir, ama rolünüz her uygulamayı görmüyor. Yalnızca giriş olayını seçin ya da ayarı bir yöneticiden isteyin.")}

var errOwnerOnly = &core.Error{Status: 403, Code: "owner_only", Field: "inside", Message: core.T(
	"Only an owner can let Gocker send into your own network, and only an owner can change such a channel.",
	"Gocker'ın kendi ağınıza göndermesine yalnızca bir sahip izin verebilir ve böyle bir kanalı yalnızca bir sahip değiştirebilir.")}

// write checks the request, stores the channel and answers with it.
func (s *Service) write(c *gin.Context, ch channel, in channelInput, action string) {
	// Whoever chooses such an address makes this machine send requests to places that are closed from outside.
	if p := httpx.User(c); (ch.config.Inside || in.Config.Inside != nil && *in.Config.Inside) && (!p.IsOwner() || p.TokenID != "" && !p.Full) {
		httpx.Fail(c, errOwnerOnly)
		return
	}
	if err := s.merge(&ch, in); err != nil {
		httpx.Fail(c, err)
		return
	}
	// A channel hears about every app, and names of apps must not reach people who may not see them.
	if slices.ContainsFunc(ch.events, namesApps) && httpx.User(c).AppLevel(core.GrantAny, "") < core.LevelView {
		httpx.Fail(c, errSeesTooLittle)
		return
	}
	ctx := c.Request.Context()
	if err := s.save(ctx, ch); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.audit.Record(ctx, httpx.User(c), action, "channel", ch.id, map[string]any{"kind": ch.kind, "name": ch.name, "inside": ch.config.Inside})
	s.poke(ch.id)
	ch.lastError = ""
	httpx.OK(c, gin.H{"item": ch.view(httpx.User(c).Locale)})
}

func (s *Service) create(c *gin.Context) {
	var in channelInput
	if !httpx.Bind(c, &in) {
		return
	}
	var n int
	if err := s.store.DB.QueryRowContext(c.Request.Context(), `SELECT COUNT(*) FROM channels`).Scan(&n); err != nil {
		httpx.Fail(c, err)
		return
	}
	if n >= maxChannels {
		httpx.Fail(c, core.Conflict("too_many_channels", core.T("There are already 50 channels. Remove one you no longer use.", "Zaten 50 kanal var. Kullanmadığınız birini kaldırın.")))
		return
	}
	s.write(c, channel{id: core.NewID("chan")}, in, "channel.create")
}

func (s *Service) update(c *gin.Context) {
	var in channelInput
	if !httpx.Bind(c, &in) {
		return
	}
	old, err := s.channel(c.Request.Context(), c.Param("id"))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.write(c, old, in, "channel.update")
}

func (s *Service) remove(c *gin.Context) {
	ctx, id := c.Request.Context(), c.Param("id")
	res, err := s.store.DB.ExecContext(ctx, `DELETE FROM channels WHERE id=?`, id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		httpx.Fail(c, core.ErrNotFound)
		return
	}
	s.audit.Record(ctx, httpx.User(c), "channel.delete", "channel", id, nil)
	httpx.OK(c, nil)
}

func (s *Service) test(c *gin.Context) {
	ctx, user := c.Request.Context(), httpx.User(c)
	ch, err := s.channel(ctx, c.Param("id"))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	// Nobody asked the receiver: without a limit one person could flood a stranger and fill the outbox.
	if now := s.now(); !s.channelTests.Allow(ch.id, now) || !s.tests.Allow(user.UserID, now) {
		httpx.Fail(c, core.ErrTooMany)
		return
	}
	err = s.send(ctx, ch, message{core.NewID("evt"), s.now().UnixMilli(), core.Event{
		Kind: testKind, Severity: core.SeverityInfo,
		Title: core.T("Gocker test message", "Gocker deneme mesajı"),
		Body:  core.T("If you can read this, alerts will reach you here.", "Bunu okuyabiliyorsanız uyarılar size buradan ulaşacak."),
	}}, user.Locale)
	s.remember(context.WithoutCancel(ctx), ch.id, err)
	s.audit.Record(ctx, user, "channel.test", "channel", ch.id, nil)
	if err == nil {
		s.poke(ch.id)
	}
	switch {
	case err != nil:
		httpx.OK(c, gin.H{"ok": false, "message": explain(err)})
	case ch.kind == kindMail:
		httpx.OK(c, gin.H{"ok": true, "message": core.T("The mail is on its way. Check the inbox, and the sent mail list if it does not arrive.",
			"İleti yola çıktı. Gelen kutusunu kontrol edin; gelmezse giden kutusuna bakın.")})
	default:
		httpx.OK(c, gin.H{"ok": true, "message": core.T("The test message was delivered.", "Deneme mesajı iletildi.")})
	}
}
