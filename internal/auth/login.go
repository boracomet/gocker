package auth

import (
	"context"
	"errors"
	"log/slog"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

func (s *Service) postLogin(c *gin.Context) {
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx, email := c.Request.Context(), normalEmail(in.Email)
	p, err := personByEmail(ctx, s.store.DB, email)
	unknown := errors.Is(err, core.ErrNotFound)
	if err != nil && !unknown {
		httpx.Fail(c, err)
		return
	}
	limits, account := s.entrance(c, guardLogin, email, loginCounter(email, p.changedAt))
	good, ok := s.allow(c, limits, account)
	if !ok {
		return
	}
	if unknown {
		// Same work and same answer as for a wrong password.
		if err = s.hasher.waste(ctx, in.Password); err == nil {
			err = errLogin
		}
		httpx.Fail(c, err)
		return
	}
	right, stale, err := s.hasher.verify(ctx, in.Password, p.passwordHash)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if !right {
		who := p.principal(c.RemoteIP())
		s.later(ctx, "failed sign-in", func(ctx context.Context) error {
			s.recordOwn(ctx, who, "auth.login_failed", nil)
			return nil
		})
		httpx.Fail(c, errLogin)
		return
	}
	// Only somebody who knows the password learns that the account exists and is turned off.
	// This stays counted as an attempt, because each one is written down.
	if p.disabled {
		s.recordOwn(ctx, p.principal(c.RemoteIP()), "auth.login_failed", map[string]any{"reason": "disabled"})
		httpx.Fail(c, errDisabled)
		return
	}
	good()
	if p.roleID != core.RoleOwner && s.onlyProvider(ctx) {
		httpx.Fail(c, errOnlyProvider)
		return
	}
	if stale {
		s.rehash(ctx, p, in.Password)
	}
	if !p.twoFactor {
		s.limit.reset(limits.account, account)
	}
	s.enter(c, p, byPassword)
}

// enter signs somebody in who passed the first step, or asks for the second one.
func (s *Service) enter(c *gin.Context, p person, how string) {
	if !p.twoFactor {
		s.signIn(c, p, how)
		return
	}
	w, err := s.waysFor(c, p, forSignIn)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, struct {
		TwoFactor bool `json:"twoFactor"`
		ways
	}{true, w})
}

// rehash stores the password with today's costs. The sign-in goes on when that fails.
func (s *Service) rehash(ctx context.Context, p person, password string) {
	hash, err := s.hasher.hash(ctx, password)
	if err == nil {
		_, err = s.store.DB.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ? AND password_hash = ?`, hash, p.id, p.passwordHash)
	}
	if err != nil {
		slog.Warn("password hash not renewed", "user", p.id, "err", err)
	}
}

func (s *Service) postLoginTwoFactor(c *gin.Context) {
	var in struct {
		Ticket  string `json:"ticket"`
		Code    string `json:"code"`
		Passkey *proof `json:"passkey"` // instead of a code
	}
	if !httpx.Bind(c, &in) {
		return
	}
	t, ok := s.tickets.use(forSignIn, in.Ticket)
	if !ok {
		// Guessing tickets is hopeless, but it should not be free either.
		if _, ok := s.allow(c, guardCode, ""); ok {
			httpx.Fail(c, errTicket)
		}
		return
	}
	// Only the right password gives a ticket, so there is no limit for the network here: wrong tickets from others
	// on the same address must not get in the way.
	good, ok := s.allow(c, guard{account: guardCode.account}, t.userID)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	p, err := personByID(ctx, s.store.DB, t.userID)
	if errors.Is(err, core.ErrNotFound) || err == nil && (p.disabled || !p.twoFactor || p.changedAt != t.changedAt) {
		s.tickets.redeem(in.Ticket)
		err = errTicket
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	p.provided = t.provided
	how := byPasskey
	if in.Passkey != nil {
		err = s.usePasskey(ctx, p, s.asked(c, in.Ticket), *in.Passkey)
	} else {
		how, err = s.useCode(ctx, p, in.Code)
	}
	switch {
	case errors.Is(err, errPasskey):
		s.wrongKey(ctx, p.principal(c.RemoteIP()), err)
	case errors.Is(err, errCode):
		s.wrongCode(ctx, p.principal(c.RemoteIP()))
	case errors.Is(err, errCodeKey):
		good() // nothing was compared, and the attempts are needed for a recovery code
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if !s.tickets.redeem(in.Ticket) {
		httpx.Fail(c, errTicket)
		return
	}
	good()
	s.limit.reset(guardCode.account, p.id)
	s.limit.reset(ruleWrongCodes, p.id)
	limits, account := s.entrance(c, guardLogin, p.email, loginCounter(p.email, p.changedAt))
	s.limit.reset(limits.account, account)
	s.signIn(c, p, how)
}

// wrongCode leaves a trace of a wrong 2FA code: whoever types one already has the password.
func (s *Service) wrongCode(ctx context.Context, who *core.Principal) {
	s.recordOwn(ctx, who, "auth.login_failed", map[string]any{"method": byCode})
	if s.limit.take(ruleWrongCodes, who.UserID) == 0 || s.limit.take(ruleCodesTold, who.UserID) > 0 {
		return
	}
	s.tellAccount(ctx, who.UserID, core.T("Wrong codes at sign-in", "Girişte yanlış kodlar"),
		core.T("Somebody typed the right password for your Gocker account, but then several wrong codes. Without a right code they cannot get in.\n\nIf this was you, there is nothing to do. If not, somebody knows your password: change it now.",
			"Birisi Gocker hesabınızın parolasını doğru girdi, ama ardından birkaç kez yanlış kod yazdı. Doğru kod olmadan hesabınıza giremez.\n\nBunu yapan sizseniz yapmanız gereken bir şey yok. Değilseniz birisi parolanızı biliyor: parolanızı hemen değiştirin."))
}
