package auth

import (
	"context"
	"database/sql"
	"errors"

	"github.com/boracomet/gocker/internal/core"
)

// ResetPassword gives a person a new random password, ends all their sessions and deletes their API tokens. It is for the command line,
// where whoever runs it already owns the machine.
func (s *Service) ResetPassword(ctx context.Context, email string) (newPassword string, err error) {
	p, err := s.personForCLI(ctx, email)
	if err != nil {
		return "", err
	}
	newPassword = core.NewSecret(15)
	hash, err := s.hasher.hash(ctx, newPassword)
	if err != nil {
		return "", err
	}
	var tokens int64
	err = s.store.Tx(ctx, func(tx *sql.Tx) (err error) {
		tokens, err = s.resetPassword(ctx, tx, p.id, hash)
		return err
	})
	if err != nil {
		return "", err
	}
	s.store.Record(ctx, nil, "auth.password_reset", "user", p.id, map[string]any{"name": p.name, "from": "command line"})
	s.tellPasswordReset(ctx, p.id, tokens)
	return newPassword, nil
}

// DisableTwoFactor turns 2FA off for somebody who lost their phone and their recovery codes. It is for the command line.
func (s *Service) DisableTwoFactor(ctx context.Context, email string) error {
	p, err := s.personForCLI(ctx, email)
	if err != nil {
		return err
	}
	if !p.twoFactor {
		return errTwoFactorOff
	}
	if err := s.store.Tx(ctx, func(tx *sql.Tx) error { return clearTwoFactor(ctx, tx, p.id) }); err != nil {
		return err
	}
	s.store.Record(ctx, nil, "auth.2fa_disable", "user", p.id, map[string]any{"name": p.name, "from": "command line"})
	s.tellTwoFactorOff(ctx, p.id)
	return nil
}

const localTokenDays = 365

// LocalToken makes an API token with write access for the first active owner. It is for "gocker login" on the
// machine itself, where whoever runs it can already read the database. It takes the place of the owner's token with
// the same name, so that signing in often does not fill their list.
func (s *Service) LocalToken(ctx context.Context, name string) (token string, err error) {
	if name, err = validTokenName(cut(name, 60)); err != nil {
		return "", err
	}
	t, token := s.newToken(name, false, localTokenDays)
	err = s.store.Tx(ctx, func(tx *sql.Tx) error {
		var owner string
		err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE role_id = ? AND disabled = 0 ORDER BY created_at, id LIMIT 1`, core.RoleOwner).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) {
			return errNoOwner
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM api_tokens WHERE user_id = ? AND name = ?`, owner, t.Name); err != nil {
			return err
		}
		return insertToken(ctx, tx, owner, t, token)
	})
	if err != nil {
		return "", err
	}
	s.store.Record(ctx, nil, "token.create", "token", t.ID, map[string]any{"name": t.Name, "readOnly": false, "days": localTokenDays, "from": "command line"})
	return token, nil
}

func (s *Service) personForCLI(ctx context.Context, email string) (person, error) {
	p, err := personByEmail(ctx, s.store.DB, normalEmail(email))
	if errors.Is(err, core.ErrNotFound) {
		err = errNoSuchPerson
	}
	return p, err
}
