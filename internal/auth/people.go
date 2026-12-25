package auth

import (
	"context"
	"database/sql"
	"errors"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

func (s *Service) getUsers(c *gin.Context) {
	type item struct {
		ID          string `json:"id"`
		Email       string `json:"email"`
		Name        string `json:"name"`
		RoleID      string `json:"roleId"`
		RoleName    string `json:"roleName"`
		TwoFactor   bool   `json:"twoFactor"`
		Disabled    bool   `json:"disabled"`
		CreatedAt   int64  `json:"createdAt"`
		LastLoginAt int64  `json:"lastLoginAt"`
	}
	rows, err := s.store.DB.QueryContext(c.Request.Context(), `SELECT u.id, u.email, u.name, u.role_id, r.name, `+store.TwoFactorOn+`, u.disabled, u.created_at, u.last_login_at
		FROM users u JOIN roles r ON r.id = u.role_id ORDER BY u.created_at, u.id`)
	items, err := collect(rows, err, func(r *sql.Rows) (i item, err error) {
		return i, r.Scan(&i.ID, &i.Email, &i.Name, &i.RoleID, &i.RoleName, &i.TwoFactor, &i.Disabled, &i.CreatedAt, &i.LastLoginAt)
	})
	answerList(c, items, err)
}

type personChange struct {
	Name     *string `json:"name"`
	RoleID   *string `json:"roleId"`
	Disabled *bool   `json:"disabled"`
}

func (s *Service) patchUser(c *gin.Context) {
	var in personChange
	if !httpx.Bind(c, &in) {
		return
	}
	if in.Name != nil {
		name, err := validName(*in.Name)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		in.Name = &name
	}
	if err := s.changePerson(context.WithoutCancel(c.Request.Context()), httpx.User(c), c.Param("id"), in); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, nil)
}

// changePerson checks the rules and makes the change in one write transaction, so two changes at once
// cannot get around a rule together.
func (s *Service) changePerson(ctx context.Context, by *core.Principal, id string, in personChange) error {
	// The activity list shows "name" for every entry.
	detail := map[string]any{}
	changed := false
	var newRole role
	err := s.store.Tx(ctx, func(tx *sql.Tx) error {
		by, err := s.caller(ctx, tx, by, core.CapUsersManage)
		if err != nil {
			return err
		}
		p, err := s.touchable(ctx, tx, by, id)
		if err != nil {
			return err
		}
		detail["name"], detail["email"] = p.name, p.email
		if in.Name != nil && *in.Name != p.name {
			detail["name"], detail["oldName"], changed = *in.Name, p.name, true
			if _, err := tx.ExecContext(ctx, `UPDATE users SET name = ? WHERE id = ?`, *in.Name, id); err != nil {
				return err
			}
		}
		if in.RoleID != nil && *in.RoleID != p.roleID {
			if id == by.UserID {
				return errOwnRole
			}
			if newRole, err = roleByID(ctx, tx, *in.RoleID); errors.Is(err, core.ErrNotFound) {
				return errUnknownRole
			} else if err != nil {
				return err
			}
			if err := mayHandle(ctx, tx, by, newRole); err != nil {
				return err
			}
			// Otherwise the provider could lock an owner out.
			if newRole.ID == core.RoleOwner && p.passwordHash == "" {
				return errOwnerPassword
			}
			if p.roleID == core.RoleOwner {
				if err := otherOwner(ctx, tx, id); err != nil {
					return err
				}
			}
			detail["oldRole"], detail["role"], changed = p.roleID, newRole.ID, true
			if _, err := tx.ExecContext(ctx, `UPDATE users SET role_id = ? WHERE id = ?`, newRole.ID, id); err != nil {
				return err
			}
			// Invitations they sent under the old role could bring them more rights than they have now.
			if err := dropInvitesBy(ctx, tx, id); err != nil {
				return err
			}
		}
		if in.Disabled == nil || *in.Disabled == p.disabled {
			return nil
		}
		detail["disabled"], changed = *in.Disabled, true
		if *in.Disabled {
			if id == by.UserID {
				return errOwnAccount
			}
			if p.roleID == core.RoleOwner {
				if err := otherOwner(ctx, tx, id); err != nil {
					return err
				}
			}
			if err := endSessions(ctx, tx, id, ""); err != nil {
				return err
			}
			if err := dropInvitesBy(ctx, tx, id); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE users SET disabled = ?, closed = 0 WHERE id = ?`, *in.Disabled, id)
		return err
	})
	if err != nil {
		return err
	}
	if changed {
		s.store.Record(ctx, by, "user.update", "user", id, detail)
	}
	if newRole.ID != "" {
		label := roleLabel(newRole.ID, newRole.Name)
		s.tellAccount(ctx, id, core.T("Your role has changed", "Rolünüz değişti"),
			core.Tf("An administrator changed your role in Gocker. Your role is now: %s.", "Bir yönetici Gocker'daki rolünüzü değiştirdi. Yeni rolünüz: %s.", label))
	}
	return nil
}

// touchable loads a person by may change.
func (s *Service) touchable(ctx context.Context, tx *sql.Tx, by *core.Principal, id string) (person, error) {
	p, err := personByID(ctx, tx, id)
	if err != nil {
		return p, err
	}
	r, err := roleByID(ctx, tx, p.roleID)
	if err != nil {
		return p, err
	}
	return p, mayHandle(ctx, tx, by, r)
}

// otherOwner makes sure somebody else is still an active owner.
func otherOwner(ctx context.Context, tx *sql.Tx, id string) error {
	var yes bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE role_id = ? AND disabled = 0 AND id <> ?)`, core.RoleOwner, id).Scan(&yes)
	if err == nil && !yes {
		return errLastOwner
	}
	return err
}

func dropInvitesBy(ctx context.Context, tx *sql.Tx, userID string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM invites WHERE invited_by = ? AND accepted_at = 0`, userID)
	return err
}

func (s *Service) deleteUser(c *gin.Context) {
	by, id, ctx := httpx.User(c), c.Param("id"), context.WithoutCancel(c.Request.Context())
	var p person
	err := s.store.Tx(ctx, func(tx *sql.Tx) error {
		by, err := s.caller(ctx, tx, by, core.CapUsersManage)
		if err != nil {
			return err
		}
		if p, err = s.touchable(ctx, tx, by, id); err != nil {
			return err
		}
		if id == by.UserID {
			return errOwnAccount
		}
		if p.roleID == core.RoleOwner {
			if err := otherOwner(ctx, tx, id); err != nil {
				return err
			}
		}
		if err := dropInvitesBy(ctx, tx, id); err != nil {
			return err
		}
		// Sessions, tokens and codes go with the row.
		_, err = tx.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, id)
		return err
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.store.Record(ctx, by, "user.delete", "user", id, map[string]any{"name": p.name, "email": p.email, "role": p.roleID})
	httpx.OK(c, nil)
}

func (s *Service) postResetTwoFactor(c *gin.Context) {
	by, id, ctx := httpx.User(c), c.Param("id"), context.WithoutCancel(c.Request.Context())
	var p person
	err := s.store.Tx(ctx, func(tx *sql.Tx) error {
		by, err := s.caller(ctx, tx, by, core.CapUsersManage)
		if err != nil {
			return err
		}
		if p, err = s.touchable(ctx, tx, by, id); err != nil {
			return err
		}
		// For one's own account this would go around the code that turning 2FA off asks for.
		if id == by.UserID {
			return errOwnAccount
		}
		if !p.twoFactor {
			return errTwoFactorOff
		}
		return clearTwoFactor(ctx, tx, id)
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.store.Record(ctx, by, "user.reset_2fa", "user", id, map[string]any{"name": p.name, "email": p.email})
	s.tellTwoFactorOff(ctx, id)
	httpx.OK(c, nil)
}
