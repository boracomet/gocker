package auth

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

const resetLife = time.Hour

func (s *Service) postForgot(c *gin.Context) {
	var in struct {
		Email string `json:"email"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	if !s.mailReady() {
		httpx.Fail(c, errNoMail)
		return
	}
	email, err := validEmail(in.Email)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	limits, account := s.entrance(c, guardForgot, email, email)
	if _, ok := s.allow(c, limits, account); !ok {
		return
	}
	// Looking the address up afterwards keeps the answer and its time the same for every address.
	s.later(c.Request.Context(), "password reset mail", func(ctx context.Context) error { return s.sendReset(ctx, email) })
	httpx.OK(c, nil)
}

func (s *Service) sendReset(ctx context.Context, email string) error {
	p, err := personByEmail(ctx, s.store.DB, email)
	if errors.Is(err, core.ErrNotFound) || err == nil && p.disabled {
		return nil
	}
	if err != nil {
		return err
	}
	if p.roleID != core.RoleOwner && s.onlyProvider(ctx) {
		return nil // a new password would not let them in
	}
	token := core.NewSecret(secretBytes)
	err = s.store.Tx(ctx, func(tx *sql.Tx) error {
		// Only the newest link works.
		if _, err := tx.ExecContext(ctx, `DELETE FROM password_resets WHERE user_id = ?`, p.id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO password_resets (token_hash, user_id, expires_at) VALUES (?,?,?)`, hashToken(token), p.id, s.now().Add(resetLife).UnixMilli())
		return err
	})
	if err != nil {
		return err
	}
	return s.opt.Mail.Send(ctx, core.Mail{
		To: p.email, Locale: p.locale,
		Subject: core.T("Choose a new Gocker password", "Yeni Gocker parolanızı seçin"),
		Heading: core.T("Choose a new password", "Yeni bir parola seçin"),
		Body: core.T("Somebody asked for a new password for your account. If it was you, use the button below. The link works once, for one hour.\n\nIf it was not you, ignore this mail; your password stays as it is.",
			"Hesabınız için yeni bir parola istendi. Bunu siz istediyseniz aşağıdaki düğmeyi kullanın. Bağlantı bir saat boyunca ve yalnızca bir kez çalışır.\n\nSiz istemediyseniz bu iletiyi dikkate almayın; parolanız değişmez."),
		Button: core.T("Choose a new password", "Yeni parola seç"),
		Link:   s.link("/#/reset/" + token),
		Until:  s.now().Add(resetLife).UnixMilli(),
	})
}

func (s *Service) postReset(c *gin.Context) {
	var in struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	good, ok := s.allow(c, guardReset, "")
	if !ok {
		return
	}
	ctx, now := c.Request.Context(), s.now().UnixMilli()
	var userID string
	err := s.store.DB.QueryRowContext(ctx, `SELECT r.user_id FROM password_resets r JOIN users u ON u.id = r.user_id
		WHERE r.token_hash = ? AND r.used_at = 0 AND r.expires_at > ? AND u.disabled = 0`, hashToken(in.Token), now).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		err = errResetLink
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	good()
	p, err := personByID(ctx, s.store.DB, userID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	// A refused password does not use up the link.
	hash, err := s.newPassword(ctx, in.Password, p.email, p.name)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	ctx = context.WithoutCancel(ctx)
	var tokens int64
	err = s.store.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE password_resets SET used_at = ? WHERE token_hash = ? AND used_at = 0 AND expires_at > ?`, now, hashToken(in.Token), now)
		if err := affected(res, err, errResetLink); err != nil {
			return err
		}
		tokens, err = s.resetPassword(ctx, tx, p.id, hash)
		return err
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.recordOwn(ctx, p.principal(c.RemoteIP()), "auth.password_reset", nil)
	s.tellPasswordReset(ctx, p.id, tokens)
	httpx.OK(c, nil)
}
