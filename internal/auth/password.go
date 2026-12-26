package auth

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// assess is the full password check: the local rules and, when it is turned on, the comparison with known leaks.
// mayAsk decides whether the other service may be asked now.
func (s *Service) assess(ctx context.Context, password, email, name string, mayAsk func() bool) verdict {
	v := judge(password, email, name)
	if !v.OK || !s.settings.Load().CheckBreaches {
		return v
	}
	found, checked := false, false
	if mayAsk() {
		found, checked = s.breach.leaked(ctx, password)
	}
	switch {
	case found:
		v.refuse(core.T("This password is part of a known data leak, so attackers try it. Choose another one.", "Bu parola bilinen bir veri sızıntısında yer alıyor, bu yüzden saldırganlar onu dener. Başka bir parola seçin."))
	case !checked:
		v.Tips = append(v.Tips, core.T("We could not compare this password with known data leaks just now.", "Bu parolayı şu anda bilinen veri sızıntılarıyla karşılaştıramadık."))
	}
	return v
}

// newPassword refuses weak passwords and hashes good ones.
func (s *Service) newPassword(ctx context.Context, password, email, name string) (hash string, err error) {
	if v := s.assess(ctx, password, email, name, func() bool { return true }); !v.OK {
		return "", core.Bad("password", "weak_password", v.Problems[0])
	}
	return s.hasher.hash(ctx, password)
}

func (s *Service) postPasswordCheck(c *gin.Context) {
	var in struct {
		Password string `json:"password"`
		Email    string `json:"email"`
		Name     string `json:"name"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	if _, ok := s.allow(c, guardCheck, ""); !ok {
		return
	}
	// This route is open to everybody; it must not turn this machine into a way to flood another service.
	mayAsk := func() bool { return s.limit.take(ruleBreach, network(c.RemoteIP())) == 0 }
	httpx.OK(c, s.assess(c.Request.Context(), in.Password, cut(in.Email, 254), cut(in.Name, 320), mayAsk))
}

// checkOwnPassword asks the signed-in person for their password. It answers the request when it is wrong.
func (s *Service) checkOwnPassword(c *gin.Context, password, field string) (person, bool) {
	u := httpx.User(c)
	good, ok := s.allow(c, guardConfirm, u.UserID)
	if !ok {
		return person{}, false
	}
	p, err := personByID(c.Request.Context(), s.store.DB, u.UserID)
	if err != nil {
		httpx.Fail(c, err)
		return p, false
	}
	right, _, err := s.hasher.verify(c.Request.Context(), password, p.passwordHash)
	if err != nil {
		httpx.Fail(c, err)
		return p, false
	}
	if !right {
		s.recordOwn(c.Request.Context(), u, "auth.confirm_failed", nil)
		e := *errWrongPassword
		e.Field = field
		httpx.Fail(c, &e)
		return p, false
	}
	good()
	s.limit.reset(guardConfirm.account, u.UserID)
	return p, true
}

func (s *Service) postConfirm(c *gin.Context) {
	var in struct {
		Password string `json:"password"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	if _, ok := s.checkOwnPassword(c, in.Password, "password"); !ok {
		return
	}
	if _, err := s.store.DB.ExecContext(c.Request.Context(), `UPDATE sessions SET confirmed_at = ? WHERE id_hash = ?`, s.now().UnixMilli(), httpx.User(c).SessionID); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, nil)
}

func (s *Service) postPassword(c *gin.Context) {
	var in struct {
		Current  string `json:"current"`
		Password string `json:"password"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	p, err := personByID(c.Request.Context(), s.store.DB, httpx.User(c).UserID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if p.passwordHash == "" { // their first one
		if RequireConfirm()(c); c.IsAborted() {
			return
		}
	} else if _, ok := s.checkOwnPassword(c, in.Current, "current"); !ok {
		return
	} else if in.Password == in.Current {
		httpx.Fail(c, errSamePassword)
		return
	}
	hash, err := s.newPassword(c.Request.Context(), in.Password, p.email, p.name)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	u, ctx := httpx.User(c), context.WithoutCancel(c.Request.Context())
	err = s.store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := s.caller(ctx, tx, u); err != nil {
			return err
		}
		// Checking the current password was seconds ago. A change or reset since then must not be overwritten.
		if now, err := personByID(ctx, tx, p.id); err != nil {
			return err
		} else if now.changedAt != p.changedAt {
			return core.ErrUnauthorized
		}
		return s.changePassword(ctx, tx, p.id, hash, u.SessionID)
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.recordOwn(ctx, u, "auth.password_change", nil)
	s.tellPasswordChanged(ctx, p.id)
	httpx.OK(c, nil)
}

// changePassword stores a new hash and ends everything the old password opened:
// other sessions, unused reset links and (through password_changed_at) sign-ins that wait for a 2FA code.
func (s *Service) changePassword(ctx context.Context, tx *sql.Tx, userID, hash, keepSession string) error {
	now := s.now().UnixMilli()
	// The value changes even twice in the same millisecond.
	res, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ?1, password_changed_at = CASE WHEN ?2 > password_changed_at THEN ?2 ELSE password_changed_at + 1 END WHERE id = ?3`, hash, now, userID)
	if err := affected(res, err, core.ErrNotFound); err != nil {
		return err
	}
	if err := endSessions(ctx, tx, userID, keepSession); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET confirmed_at = ? WHERE id_hash = ?`, now, keepSession); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM password_resets WHERE user_id = ?`, userID); err != nil {
		return err
	}
	// Whoever had the old password may have added a fingerprint of their own. It stays, but only as the second step.
	_, err = tx.ExecContext(ctx, `UPDATE passkeys SET alone = 0 WHERE user_id = ?`, userID)
	return err
}

// resetPassword is changePassword for somebody who could not sign in. That may be the end of a break-in,
// so it also deletes their API tokens and their connection with a sign-in provider: whoever had the old password may
// have made one. A right connection comes back by itself at the next sign-in with the provider.
func (s *Service) resetPassword(ctx context.Context, tx *sql.Tx, userID, hash string) (tokens int64, err error) {
	if err := s.changePassword(ctx, tx, userID, hash, ""); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM user_identities WHERE user_id = ?`, userID); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM api_tokens WHERE user_id = ?`, userID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

var notYou = core.T("If this was not you, use \"Forgot password\" on the sign-in page now and tell an administrator.",
	"Bunu siz yapmadıysanız giriş sayfasındaki \"Parolamı unuttum\" bağlantısını hemen kullanın ve bir yöneticiye haber verin.")

// tellPasswordChanged also names the API tokens, because they still work.
func (s *Service) tellPasswordChanged(ctx context.Context, userID string) {
	body := core.T("The password of your Gocker account was changed and your other sessions were ended.", "Gocker hesabınızın parolası değiştirildi ve diğer oturumlarınız kapatıldı.")
	rows, err := s.store.DB.QueryContext(ctx, `SELECT name FROM api_tokens WHERE user_id = ? AND (expires_at = 0 OR expires_at > ?) ORDER BY created_at DESC`, userID, s.now().UnixMilli())
	names, err := collect(rows, err, func(r *sql.Rows) (n string, err error) { return n, r.Scan(&n) })
	if err != nil {
		slog.Warn("API tokens not named in a message", "user", userID, "err", err)
	}
	if len(names) > 0 {
		list := `"` + strings.Join(names, `", "`) + `"`
		body = core.Join("\n\n", body, core.Tf("These API tokens still work: %s. Delete the ones you do not know on your account page.",
			"Şu API anahtarları hâlâ çalışıyor: %s. Tanımadıklarınızı hesap sayfanızdan silin.", list))
	}
	s.tellAccount(ctx, userID, core.T("Your password was changed", "Parolanız değiştirildi"), core.Join("\n\n", body, notYou))
}

func (s *Service) tellPasswordReset(ctx context.Context, userID string, tokens int64) {
	body := core.T("A new password was set for your Gocker account and all your sessions were ended.", "Gocker hesabınız için yeni bir parola belirlendi ve tüm oturumlarınız kapatıldı.")
	if tokens > 0 {
		body = core.Join(" ", body, core.T("Your API tokens were deleted too; programs that used one need a new one.", "API anahtarlarınız da silindi; onları kullanan programlara yeni bir anahtar gerekir."))
	}
	s.tellAccount(ctx, userID, core.T("Your password was reset", "Parolanız sıfırlandı"), core.Join("\n\n", body, notYou))
}
