// Package auth is the front door of the panel: first-run setup, sign-in, 2FA, sessions, people, roles,
// invitations, API tokens and the audit list.
package auth

import (
	"context"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// Options is what the service needs. Mail and Notify may be nil.
type Options struct {
	Store          *store.Store
	Mail           core.Mailer
	Notify         core.Notifier
	DataDir        string
	PanelURL       func() string
	PasskeyOrigins func() []string // trusted browser origins, from panel configuration
	Public         func() bool     // is the panel open to the internet? nil means no
	Version        string          // shown on the account page; the build information is used when empty
}

// Service implements httpx.Module and httpx.Authenticator.
type Service struct {
	opt     Options
	store   *store.Store
	now     func() time.Time
	hasher  *hasher
	breach  *breachChecker
	limit   *limiter
	tickets *ticketBox
	strange *ticketBox // for people nobody knows yet, apart from the others: a flood of them pushes out nobody else
	oidc    *providerClient

	settingsMu sync.Mutex // one change at a time, so memory and database agree
	settings   atomic.Pointer[securitySettings]

	jobs chan struct{} // bounds the work that goes on after an answer
}

// New loads the security settings and prepares the service. It writes nothing.
func New(o Options) (*Service, error) {
	s := &Service{opt: o, store: o.Store, now: time.Now, hasher: newHasher(), breach: newBreachChecker(), jobs: make(chan struct{}, 32)}
	clock := func() time.Time { return s.now() }
	s.limit, s.tickets, s.strange, s.oidc = newLimiter(clock), newTicketBox(clock), newTicketBox(clock), newProviderClient(clock)
	if s.opt.Version == "" {
		s.opt.Version = buildVersion()
	}
	set := defaultSettings
	if _, err := s.store.Setting(context.Background(), settingsKey, &set); err != nil {
		return nil, err
	}
	s.settings.Store(&set)
	return s, nil
}

func buildVersion() string {
	if b, ok := debug.ReadBuildInfo(); ok && b.Main.Version != "" && b.Main.Version != "(devel)" {
		return b.Main.Version
	}
	return "dev"
}

// Routes implements httpx.Module.
func (s *Service) Routes(open, api *gin.RouterGroup) {
	open.GET("/setup", s.getSetup)
	open.POST("/setup", s.postSetup)
	open.POST("/auth/password-check", s.postPasswordCheck)
	open.POST("/auth/login", s.postLogin)
	open.POST("/auth/login/2fa", s.postLoginTwoFactor)
	open.POST("/auth/passkey/start", s.postKeyLoginStart)
	open.POST("/auth/passkey", s.postKeyLogin)
	open.POST("/auth/forgot", s.postForgot)
	open.POST("/auth/reset", s.postReset)
	open.GET("/auth/invite/:token", s.getInvite)
	open.POST("/auth/invite/:token", s.postAcceptInvite)
	open.GET("/auth/oidc", s.getOIDC)
	open.POST("/auth/oidc/start", s.postOIDCStart)
	open.GET("/auth/oidc/callback", s.getOIDCCallback)
	open.POST("/auth/oidc/finish", s.postOIDCFinish)
	s.scimRoutes(open.Group("/scim/v2", s.requireSCIM))

	confirm := RequireConfirm()
	api.GET("/me", s.getMe)
	own := api.Group("", SessionOnly)
	own.POST("/auth/logout", s.postLogout)
	own.POST("/auth/confirm", s.postConfirm)
	own.PATCH("/me", s.slowDown, s.patchMe)
	own.POST("/me/password", s.postPassword)
	own.POST("/me/2fa/start", confirm, s.postTwoFactorStart)
	own.POST("/me/2fa/enable", confirm, s.postTwoFactorEnable)
	own.POST("/me/2fa/ask", s.slowDown, s.postTwoFactorAsk)
	own.POST("/me/2fa/disable", confirm, s.postTwoFactorDisable)
	own.POST("/me/2fa/recovery", confirm, s.slowDown, s.postRecoveryCodes)
	own.GET("/me/passkeys", s.getPasskeys)
	own.POST("/me/passkeys/start", confirm, s.slowDown, s.postPasskeyStart)
	own.POST("/me/passkeys", confirm, s.postPasskey)
	own.PATCH("/me/passkeys/:id", confirm, s.patchPasskey)
	own.DELETE("/me/passkeys/:id", confirm, s.deletePasskey)
	own.GET("/me/oidc", s.getLink)
	own.POST("/me/oidc/start", confirm, s.slowDown, s.postLinkStart)
	own.POST("/me/oidc", s.slowDown, s.postLink)
	own.DELETE("/me/oidc", confirm, s.deleteLink)
	own.POST("/me/oidc/confirm/start", s.slowDown, s.postSureStart)
	own.POST("/me/oidc/confirm", s.slowDown, s.postSure)
	own.GET("/me/sessions", s.getSessions)
	own.DELETE("/me/sessions/:id", s.deleteSession)
	own.POST("/me/sessions/end-others", s.slowDown, s.postEndOthers)
	own.GET("/me/tokens", s.getTokens)
	own.POST("/me/tokens", confirm, s.slowDown, s.postToken)
	own.DELETE("/me/tokens/:id", s.deleteToken)

	people := api.Group("", httpx.Need(core.CapUsersManage))
	people.GET("/users", s.getUsers)
	people.GET("/invites", s.getInvites)
	people.GET("/roles", s.getRoles)
	people.GET("/roles/options", s.getRoleOptions)
	changes := people.Group("", SessionOnly)
	// An unlocked laptop must not be enough to make somebody else an owner.
	changes.PATCH("/users/:id", confirm, s.patchUser)
	changes.DELETE("/users/:id", confirm, s.deleteUser)
	changes.POST("/users/:id/reset-2fa", confirm, s.postResetTwoFactor)
	changes.POST("/invites", confirm, s.postInvite)
	changes.DELETE("/invites/:id", s.deleteInvite)
	changes.POST("/roles", confirm, s.postRole)
	changes.PUT("/roles/:id", confirm, s.putRole)
	changes.DELETE("/roles/:id", s.deleteRole)

	api.GET("/audit", httpx.Need(core.CapAudit), s.getAudit)
	api.GET("/audit/file", httpx.Need(core.CapAudit), s.getAuditFile)
	api.GET("/settings/security", httpx.Need(core.CapSettings), s.getSettings)
	// These settings decide who needs 2FA, so a token may read but not change them.
	api.PUT("/settings/security", httpx.Need(core.CapSettings), SessionOnly, confirm, s.putSettings)
	api.GET("/settings/oidc", httpx.Need(core.CapSettings), s.getProvider)
	api.PUT("/settings/oidc", httpx.Need(core.CapSettings), SessionOnly, confirm, s.putProvider)
	api.DELETE("/settings/oidc", httpx.Need(core.CapSettings), SessionOnly, confirm, s.deleteProvider)
	api.POST("/settings/oidc/scim", httpx.Need(core.CapSettings), SessionOnly, confirm, s.postSCIM)
	api.DELETE("/settings/oidc/scim", httpx.Need(core.CapSettings), SessionOnly, confirm, s.deleteSCIM)
}

const (
	auditLife    = 365 * 24 * time.Hour // longer than rememberSeen, which reads the list
	maxAuditRows = 20000                // per person
)

// Run removes expired rows every hour until ctx ends, then waits for work that is still going on.
func (s *Service) Run(ctx context.Context) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		if err := s.cleanUp(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("expired sign-in data not removed", "err", err)
		}
		s.limit.sweep()
		s.tickets.sweep()
		s.strange.sweep()
		select {
		case <-ctx.Done():
			s.finishJobs()
			return
		case <-tick.C:
		}
	}
}

func (s *Service) cleanUp(ctx context.Context) error {
	now := s.now()
	ms := now.UnixMilli()
	for _, q := range []struct {
		sql string
		arg int64
	}{
		{`DELETE FROM sessions WHERE expires_at <= ?`, ms},
		{`DELETE FROM sessions WHERE last_seen_at <= ?`, ms - s.settings.Load().sessionLife().Milliseconds()},
		{`DELETE FROM password_resets WHERE expires_at <= ? OR used_at > 0`, ms},
		{`DELETE FROM invites WHERE expires_at <= ? OR accepted_at > 0`, ms},
		// An expired token stays in the list for a month, so its owner can see why a script stopped working.
		{`DELETE FROM api_tokens WHERE expires_at > 0 AND expires_at <= ?`, now.AddDate(0, -1, 0).UnixMilli()},
		{`DELETE FROM audit_log WHERE at <= ?`, now.Add(-auditLife).UnixMilli()},
		// Counted per person, so somebody who makes a lot of noise pushes out only their own entries.
		{`DELETE FROM audit_log WHERE id IN (SELECT id FROM (SELECT id, row_number() OVER (PARTITION BY user_id ORDER BY id DESC) AS n FROM audit_log) WHERE n > ?)`, maxAuditRows},
	} {
		if _, err := s.store.DB.ExecContext(ctx, q.sql, q.arg); err != nil {
			return err
		}
	}
	return nil
}

// later does short work after the answer was sent, so the time an answer takes tells nothing.
// When too much is waiting the work is dropped.
func (s *Service) later(ctx context.Context, what string, fn func(ctx context.Context) error) {
	select {
	case s.jobs <- struct{}{}:
	default:
		slog.Warn("too busy, work dropped", "work", what)
		return
	}
	go func() {
		defer func() { <-s.jobs }()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := fn(ctx); err != nil {
			slog.Warn("background work failed", "work", what, "err", err)
		}
	}()
}

// finishJobs waits for later's work by taking every slot; work that arrives afterwards is dropped.
func (s *Service) finishJobs() {
	for range cap(s.jobs) {
		s.jobs <- struct{}{}
	}
}

// link builds an absolute panel address for a mail.
func (s *Service) link(path string) string {
	base := ""
	if s.opt.PanelURL != nil {
		base = strings.TrimRight(s.opt.PanelURL(), "/")
	}
	return base + path
}

func (s *Service) mailReady() bool { return s.opt.Mail != nil && s.opt.Mail.Configured() }

// tellAccount tells a person that something about their account changed.
func (s *Service) tellAccount(ctx context.Context, userID string, title, body core.Text) {
	s.notify(ctx, core.Event{Kind: core.EventAccountChanged, Severity: core.SeverityWarning, Title: title, Body: body, UserID: userID})
}

func (s *Service) notify(ctx context.Context, e core.Event) {
	if s.opt.Notify != nil {
		s.opt.Notify.Notify(context.WithoutCancel(ctx), e)
	}
}
