package auth

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

const inviteLife = 7 * 24 * time.Hour

func (s *Service) getInvites(c *gin.Context) {
	type item struct {
		ID        string `json:"id"`
		Email     string `json:"email"`
		RoleID    string `json:"roleId"`
		RoleName  string `json:"roleName"`
		CreatedAt int64  `json:"createdAt"`
		ExpiresAt int64  `json:"expiresAt"`
	}
	rows, err := s.store.DB.QueryContext(c.Request.Context(), `SELECT i.id, i.email, i.role_id, r.name, i.created_at, i.expires_at
		FROM invites i JOIN roles r ON r.id = i.role_id WHERE i.accepted_at = 0 AND i.expires_at > ? ORDER BY i.created_at DESC`, s.now().UnixMilli())
	items, err := collect(rows, err, func(r *sql.Rows) (i item, err error) {
		return i, r.Scan(&i.ID, &i.Email, &i.RoleID, &i.RoleName, &i.CreatedAt, &i.ExpiresAt)
	})
	answerList(c, items, err)
}

func (s *Service) postInvite(c *gin.Context) {
	var in struct {
		Email  string `json:"email"`
		RoleID string `json:"roleId"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	email, err := validEmail(in.Email)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	by, ctx, now := httpx.User(c), context.WithoutCancel(c.Request.Context()), s.now()
	id, token := core.NewID("inv"), core.NewSecret(secretBytes)
	var r role
	err = s.store.Tx(ctx, func(tx *sql.Tx) error {
		by, err := s.caller(ctx, tx, by, core.CapUsersManage)
		if err != nil {
			return err
		}
		if r, err = roleByID(ctx, tx, in.RoleID); errors.Is(err, core.ErrNotFound) {
			return errUnknownRole
		} else if err != nil {
			return err
		}
		if err := mayHandle(ctx, tx, by, r); err != nil {
			return err
		}
		if _, err := personByEmail(ctx, tx, email); err == nil {
			return errMember
		} else if !errors.Is(err, core.ErrNotFound) {
			return err
		}
		if err := s.dropOldInvites(ctx, tx, by, email); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO invites (id, email, role_id, token_hash, invited_by, created_at, expires_at) VALUES (?,?,?,?,?,?,?)`,
			id, email, r.ID, hashToken(token), by.UserID, now.UnixMilli(), now.Add(inviteLife).UnixMilli())
		return err
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.store.Record(ctx, by, "invite.create", "invite", id, map[string]any{"name": email, "role": r.ID})
	link := s.link("/#/invite/" + token)
	httpx.OK(c, gin.H{"link": link, "mailed": s.mailInvite(ctx, by, email, r, link)})
}

// dropOldInvites makes a new invitation replace the open ones for the same address, as far as by may touch them.
func (s *Service) dropOldInvites(ctx context.Context, tx *sql.Tx, by *core.Principal, email string) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT role_id FROM invites WHERE email = ?`, email)
	roles, err := collect(rows, err, func(r *sql.Rows) (id string, err error) { return id, r.Scan(&id) })
	if err != nil {
		return err
	}
	for _, id := range roles {
		r, err := roleByID(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := mayHandle(ctx, tx, by, r); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM invites WHERE email = ?`, email)
	return err
}

func (s *Service) mailInvite(ctx context.Context, by *core.Principal, email string, r role, link string) bool {
	if !s.mailReady() {
		return false
	}
	label := roleLabel(r.ID, r.Name)
	err := s.opt.Mail.Send(ctx, core.Mail{
		To: email, Locale: by.Locale,
		Subject: core.T("You are invited to a Gocker panel", "Bir Gocker paneline davet edildiniz"),
		Heading: core.T("You are invited", "Davet edildiniz"),
		Body: core.Tf("%s invited you to the panel where they run their apps. Your role: %s.\n\nUse the button below to choose a password. The link works once, for 7 days.",
			"%s sizi uygulamalarını yönettiği panele davet etti. Rolünüz: %s.\n\nParolanızı seçmek için aşağıdaki düğmeyi kullanın. Bağlantı 7 gün boyunca ve yalnızca bir kez çalışır.", by.Name, label),
		Button: core.T("Accept the invitation", "Daveti kabul et"),
		Link:   link,
		Until:  s.now().Add(inviteLife).UnixMilli(),
	})
	if err != nil {
		slog.Warn("invitation mail not queued", "err", err)
	}
	return err == nil
}

func (s *Service) deleteInvite(c *gin.Context) {
	by, id, ctx := httpx.User(c), c.Param("id"), c.Request.Context()
	var email string
	err := s.store.Tx(ctx, func(tx *sql.Tx) error {
		by, err := s.caller(ctx, tx, by, core.CapUsersManage)
		if err != nil {
			return err
		}
		var roleID string
		err = tx.QueryRowContext(ctx, `SELECT email, role_id FROM invites WHERE id = ? AND accepted_at = 0`, id).Scan(&email, &roleID)
		if errors.Is(err, sql.ErrNoRows) {
			return core.ErrNotFound
		}
		if err != nil {
			return err
		}
		r, err := roleByID(ctx, tx, roleID)
		if err != nil {
			return err
		}
		if err := mayHandle(ctx, tx, by, r); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM invites WHERE id = ?`, id)
		return err
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.store.Record(ctx, by, "invite.delete", "invite", id, map[string]any{"name": email})
	httpx.OK(c, nil)
}

type invite struct {
	id, email string
	role      role
}

// findInvite returns the open invitation whose link has this hash. It counts only while the person who sent it may still give
// its role: they have the link as well, and since then either role may have changed.
func (s *Service) findInvite(ctx context.Context, q querier, hash string) (i invite, err error) {
	var roleID, sentBy string
	err = q.QueryRowContext(ctx, `SELECT id, email, role_id, invited_by FROM invites WHERE token_hash = ? AND accepted_at = 0 AND expires_at > ?`,
		hash, s.now().UnixMilli()).Scan(&i.id, &i.email, &roleID, &sentBy)
	if errors.Is(err, sql.ErrNoRows) {
		return i, errInviteLink
	}
	if err != nil {
		return i, err
	}
	if i.role, err = roleByID(ctx, q, roleID); err != nil {
		return i, err
	}
	p, err := personByID(ctx, q, sentBy)
	if errors.Is(err, core.ErrNotFound) {
		return i, errInviteLink
	}
	if err != nil {
		return i, err
	}
	sender := p.principal("")
	if sender.Grants, err = grantsOf(ctx, q, p.roleID); err != nil {
		return i, err
	}
	if p.disabled || !sender.Can(core.CapUsersManage) {
		return i, errInviteLink
	}
	err = mayHandle(ctx, q, sender, i.role)
	if errors.Is(err, errOnlyOwner) || errors.Is(err, errMoreThanYou) {
		err = errInviteLink
	}
	return i, err
}

// openInvite is findInvite for a request. It answers the request when there is no such invitation.
func (s *Service) openInvite(c *gin.Context) (i invite, ok bool) {
	good, ok := s.allow(c, guardInvite, "")
	if !ok {
		return i, false
	}
	i, err := s.findInvite(c.Request.Context(), s.store.DB, hashToken(c.Param("token")))
	if err != nil {
		httpx.Fail(c, err)
		return i, false
	}
	good()
	return i, true
}

func (s *Service) getInvite(c *gin.Context) {
	if i, ok := s.openInvite(c); ok {
		httpx.OK(c, gin.H{"email": i.email, "roleName": i.role.Name})
	}
}

func (s *Service) postAcceptInvite(c *gin.Context) {
	var in struct {
		Name     string `json:"name"`
		Password string `json:"password"`
		Locale   string `json:"locale"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	i, ok := s.openInvite(c)
	if !ok {
		return
	}
	p, err := s.newPerson(c.Request.Context(), i.email, in.Name, in.Password, in.Locale, i.role.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	ctx := context.WithoutCancel(c.Request.Context())
	err = s.store.Tx(ctx, func(tx *sql.Tx) error {
		// Looking again decides when the same link is used twice at once, or when it stopped counting in between.
		if _, err := s.findInvite(ctx, tx, hashToken(c.Param("token"))); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE invites SET accepted_at = ? WHERE id = ?`, s.now().UnixMilli(), i.id); err != nil {
			return err
		}
		if err := insertPerson(ctx, tx, p); err != nil {
			return err
		}
		p, err = personByID(ctx, tx, p.id)
		return err
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.recordOwn(ctx, p.principal(c.RemoteIP()), "invite.accept", map[string]any{"role": p.roleID})
	s.signIn(c, p, byInvite)
}
