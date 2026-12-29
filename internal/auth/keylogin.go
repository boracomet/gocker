package auth

import (
	"context"
	"database/sql"
	"errors"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// Sign-in with a passkey and nothing else. The device names the key, the key names the account, so nobody types an
// address and the panel tells strangers nothing about who has one.

// keysAlone reports whether the sign-in page has a reason to offer it under this name of the panel.
func (s *Service) keysAlone(c *gin.Context) (yes bool, err error) {
	host, _ := s.passkeySite(c)
	if host == "" {
		return false, nil
	}
	err = s.store.DB.QueryRowContext(c.Request.Context(), `SELECT EXISTS (SELECT 1 FROM passkeys WHERE host = ? AND alone = 1)`, host).Scan(&yes)
	return yes, err
}

func (s *Service) postKeyLoginStart(c *gin.Context) {
	if _, ok := s.allow(c, guardCheck, ""); !ok {
		return
	}
	host, _ := s.passkeySite(c)
	if host == "" {
		httpx.Fail(c, errPasskeyAddress)
		return
	}
	ticket := s.strange.issue(forAlone, person{})
	httpx.OK(c, struct {
		Ticket string `json:"ticket"`
		keyAsk
	}{ticket, keyAsk{Challenge: challengeOf(ticket), Host: host, IDs: []string{}}})
}

func (s *Service) postKeyLogin(c *gin.Context) {
	var in struct {
		Ticket  string `json:"ticket"`
		Passkey proof  `json:"passkey"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	good, ok := s.allow(c, guardCode, "")
	if !ok {
		return
	}
	// One answer for one question, right or wrong: the next try asks anew.
	if _, ok := s.strange.use(forAlone, in.Ticket); !ok || !s.strange.redeem(in.Ticket) {
		httpx.Fail(c, errPasskeyLate)
		return
	}
	q := s.asked(c, in.Ticket)
	if q.host == "" {
		httpx.Fail(c, errPasskeyAlone)
		return
	}
	ctx := c.Request.Context()
	var userID string
	err := s.store.DB.QueryRowContext(ctx, `SELECT user_id FROM passkeys WHERE credential_id = ? AND host = ?`, in.Passkey.ID, q.host).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		err = errPasskeyAlone
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	p, err := personByID(ctx, s.store.DB, userID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	who := p.principal(c.RemoteIP())
	if wrong := s.usePasskey(ctx, p, q, in.Passkey); errors.Is(wrong, errPasskey) {
		s.later(ctx, "failed sign-in", func(ctx context.Context) error { s.wrongKey(ctx, who, wrong); return nil })
		httpx.Fail(c, errPasskeyAlone)
		return
	} else if wrong != nil {
		httpx.Fail(c, wrong)
		return
	}
	// Only somebody who has the key learns the rest. This is read after the person: a new password in between ends the
	// sign-in, and one from before has already taken the right away.
	var alone bool
	if err := s.store.DB.QueryRowContext(ctx, `SELECT alone FROM passkeys WHERE credential_id = ? AND user_id = ?`, in.Passkey.ID, p.id).Scan(&alone); err != nil {
		httpx.Fail(c, err)
		return
	}
	switch {
	case p.disabled:
		s.recordOwn(ctx, who, "auth.login_failed", map[string]any{"reason": "disabled"})
		err = errDisabled
	case !alone:
		err = errPasskeySecond
	case p.roleID != core.RoleOwner && s.onlyProvider(ctx):
		err = errOnlyProvider
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	good()
	s.signIn(c, p, byKeyAlone)
}

// patchPasskey decides whether a key also works without the password, and what it is called. What was not sent stays.
func (s *Service) patchPasskey(c *gin.Context) {
	var in struct {
		Alone *bool   `json:"alone"`
		Name  *string `json:"name"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	if in.Name != nil {
		name, err := validKeyName(*in.Name)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		in.Name = &name
	}
	u, ctx := httpx.User(c), context.WithoutCancel(c.Request.Context())
	var was, is passkey
	err := s.store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := s.caller(ctx, tx, u); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT id, name, alone FROM passkeys WHERE id = ? AND user_id = ?`, c.Param("id"), u.UserID).Scan(&was.ID, &was.Name, &was.Alone)
		if errors.Is(err, sql.ErrNoRows) {
			return core.ErrNotFound
		}
		if err != nil {
			return err
		}
		if is = was; in.Alone != nil {
			is.Alone = *in.Alone
		}
		if in.Name != nil {
			is.Name = *in.Name
		}
		if is == was {
			return nil
		}
		_, err = tx.ExecContext(ctx, `UPDATE passkeys SET name = ?, alone = ? WHERE id = ?`, is.Name, is.Alone, is.ID)
		return err
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if is != was {
		detail := map[string]any{"device": is.Name, "alone": is.Alone}
		if is.Name != was.Name {
			detail["oldName"] = was.Name
		}
		s.recordOwn(ctx, u, "auth.passkey_change", detail)
	}
	if is.Alone && !was.Alone {
		s.tellKeyAdded(ctx, u.UserID)
	}
	httpx.OK(c, nil)
}
