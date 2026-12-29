package auth

import (
	"context"
	"database/sql"
	"errors"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

func totpScope(userID string) string { return "users:" + userID + ":totp_enc" }

// useCode accepts a code from the authenticator app or a recovery code, each only once.
func (s *Service) useCode(ctx context.Context, p person, code string) (how string, err error) {
	code = cleanCode(code)
	if len(code) == 6 {
		if !p.appOn {
			return "", errCode // they pass with a passkey, and a code nobody set up proves nothing
		}
		secret, err := s.store.Box.Open(totpScope(p.id), p.totpEnc)
		if err != nil {
			return "", errCodeKey.With(err)
		}
		step, ok := matchTOTP(secret, code, s.now())
		if !ok {
			return "", errCode
		}
		// Moving the last used step forward is what decides: of two requests with the same code only one gets through.
		res, err := s.store.DB.ExecContext(ctx, `UPDATE users SET totp_last_step = ? WHERE id = ? AND totp_on = 1 AND totp_enc = ? AND totp_last_step < ?`, step, p.id, p.totpEnc, step)
		return byCode, affected(res, err, errCode)
	}
	res, err := s.store.DB.ExecContext(ctx, `UPDATE recovery_codes SET used_at = ? WHERE user_id = ? AND code_hash = ? AND used_at = 0`, s.now().UnixMilli(), p.id, hashRecovery(p.id, code))
	if err := affected(res, err, errCode); err != nil {
		return "", err
	}
	s.tellRecoveryUsed(ctx, p.id)
	return byRecovery, nil
}

func (s *Service) tellRecoveryUsed(ctx context.Context, userID string) {
	var left int
	if err := s.store.DB.QueryRowContext(ctx, `SELECT count(*) FROM recovery_codes WHERE user_id = ? AND used_at = 0`, userID).Scan(&left); err != nil {
		return
	}
	s.tellAccount(ctx, userID, core.T("A recovery code was used", "Bir kurtarma kodu kullanıldı"),
		core.Tf("Somebody used one of your recovery codes instead of the code from your phone. You have %d left.\n\nIf this was not you, change your password now.",
			"Telefonunuzdaki kod yerine kurtarma kodlarınızdan biri kullanıldı. Geriye %d kodunuz kaldı.\n\nBunu siz yapmadıysanız parolanızı hemen değiştirin.", left))
}

// ownCode checks a code typed on the account page. It answers the request when the code is wrong.
func (s *Service) ownCode(c *gin.Context, check func() error) bool {
	id := httpx.User(c).UserID
	good, ok := s.allow(c, guardCode, id)
	if !ok {
		return false
	}
	if err := check(); err != nil {
		if errors.Is(err, errCodeKey) {
			good() // nothing was compared
		}
		httpx.Fail(c, err)
		return false
	}
	good()
	s.limit.reset(guardCode.account, id)
	return true
}

func (s *Service) postTwoFactorStart(c *gin.Context) {
	u, secret := httpx.User(c), newTOTPSecret()
	uri := totpURI(u.Email, secret)
	img, err := qrDataURI(uri)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	// totp_on stays 0: the secret counts for nothing until a code proves that the phone has it.
	res, err := s.store.DB.ExecContext(c.Request.Context(), `UPDATE users SET totp_enc = ? WHERE id = ? AND totp_on = 0`, s.store.Box.Seal(totpScope(u.UserID), secret), u.UserID)
	if err := affected(res, err, errTwoFactorOn); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"secret": secret, "uri": uri, "qr": img})
}

func (s *Service) postTwoFactorEnable(c *gin.Context) {
	code, ok := bindCode(c)
	if !ok {
		return
	}
	u, ctx := httpx.User(c), context.WithoutCancel(c.Request.Context())
	codes := []string{}
	if !s.ownCode(c, func() error {
		// Reading and changing in one write transaction: a start in another tab cannot slip a secret nobody proved in between.
		return s.store.Tx(ctx, func(tx *sql.Tx) error {
			if _, err := s.caller(ctx, tx, u); err != nil {
				return err
			}
			p, err := personByID(ctx, tx, u.UserID)
			if err != nil {
				return err
			}
			if p.appOn {
				return errTwoFactorOn
			}
			if p.totpEnc == "" {
				return errTwoFactorStart
			}
			secret, err := s.store.Box.Open(totpScope(p.id), p.totpEnc)
			if err != nil {
				return errTwoFactorStart.With(err) // sealed with another key; starting again makes a new secret
			}
			step, ok := matchTOTP(secret, code, s.now())
			if !ok {
				return errCode
			}
			if _, err := tx.ExecContext(ctx, `UPDATE users SET totp_on = 1, totp_last_step = ? WHERE id = ?`, step, p.id); err != nil {
				return err
			}
			if p.twoFactor {
				return nil // a passkey was there first, and the recovery codes made with it stay good
			}
			codes = newRecoveryCodes()
			return replaceRecoveryCodes(ctx, tx, p.id, codes)
		})
	}) {
		return
	}
	s.recordOwn(ctx, u, "auth.2fa_enable", nil)
	if len(codes) > 0 {
		s.tellTwoFactorOn(ctx, u.UserID)
	} else {
		s.tellWayAdded(ctx, u.UserID)
	}
	httpx.OK(c, gin.H{"recoveryCodes": codes})
}

func (s *Service) postTwoFactorDisable(c *gin.Context) {
	var in struct {
		Code    string `json:"code"`
		Ticket  string `json:"ticket"`
		Passkey *proof `json:"passkey"` // instead of a code, with the ticket of /me/2fa/ask
	}
	if !httpx.Bind(c, &in) {
		return
	}
	u, ctx := httpx.User(c), context.WithoutCancel(c.Request.Context())
	if !s.ownCode(c, func() error {
		p, err := personByID(ctx, s.store.DB, u.UserID)
		if err != nil {
			return err
		}
		if !p.twoFactor {
			return errTwoFactorOff
		}
		if in.Passkey != nil {
			if t, ok := s.tickets.use(forProof, in.Ticket); !ok || t.userID != p.id || !s.tickets.redeem(in.Ticket) {
				return errPasskeyLate
			}
			err = s.usePasskey(ctx, p, s.asked(c, in.Ticket), *in.Passkey)
		} else {
			_, err = s.useCode(ctx, p, in.Code)
		}
		if err != nil {
			return err
		}
		return s.store.Tx(ctx, func(tx *sql.Tx) error {
			if _, err := s.caller(ctx, tx, u); err != nil {
				return err
			}
			return clearTwoFactor(ctx, tx, p.id)
		})
	}) {
		return
	}
	s.recordOwn(ctx, u, "auth.2fa_disable", nil)
	s.tellTwoFactorOff(ctx, u.UserID)
	httpx.OK(c, nil)
}

func (s *Service) postRecoveryCodes(c *gin.Context) {
	u, ctx := httpx.User(c), context.WithoutCancel(c.Request.Context())
	codes := newRecoveryCodes()
	err := s.store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := s.caller(ctx, tx, u); err != nil {
			return err
		}
		p, err := personByID(ctx, tx, u.UserID)
		if err != nil {
			return err
		}
		if !p.twoFactor {
			return errTwoFactorOff
		}
		return replaceRecoveryCodes(ctx, tx, p.id, codes)
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.recordOwn(ctx, u, "auth.2fa_recovery", nil)
	s.tellAccount(ctx, u.UserID, core.T("New recovery codes", "Yeni kurtarma kodları"),
		core.T("New recovery codes were made for your Gocker account. The old ones no longer work.\n\nIf this was not you, change your password now.",
			"Gocker hesabınız için yeni kurtarma kodları oluşturuldu. Eskileri artık çalışmaz.\n\nBunu siz yapmadıysanız parolanızı hemen değiştirin."))
	httpx.OK(c, gin.H{"recoveryCodes": codes})
}

func bindCode(c *gin.Context) (string, bool) {
	var in struct {
		Code string `json:"code"`
	}
	ok := httpx.Bind(c, &in)
	return cleanCode(in.Code), ok
}

func replaceRecoveryCodes(ctx context.Context, tx *sql.Tx, userID string, codes []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for _, code := range codes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO recovery_codes (user_id, code_hash) VALUES (?,?)`, userID, hashRecovery(userID, code)); err != nil {
			return err
		}
	}
	return nil
}

func clearTwoFactor(ctx context.Context, tx *sql.Tx, userID string) error {
	res, err := tx.ExecContext(ctx, `UPDATE users SET totp_on = 0, totp_enc = '' WHERE id = ?`, userID)
	if err := affected(res, err, core.ErrNotFound); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM passkeys WHERE user_id = ?`, userID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, userID)
	return err
}

func (s *Service) tellTwoFactorOff(ctx context.Context, userID string) {
	s.tellAccount(ctx, userID, core.T("Two-step sign-in is off", "İki adımlı giriş kapatıldı"),
		core.T("Your Gocker account can now be opened with the password alone. Turn two-step sign-in on again on your account page.\n\nIf you did not expect this, change your password and tell an administrator.",
			"Gocker hesabınız artık yalnızca parolayla açılabiliyor. İki adımlı girişi hesap sayfanızdan yeniden açabilirsiniz.\n\nBunu beklemiyorsanız parolanızı değiştirin ve bir yöneticiye haber verin."))
}
