package auth

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store"
)

// querier is a database or a transaction. Code that runs inside a transaction must not ask the pool for
// a second connection, or a few such requests at once would wait for each other forever.
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// person is one row of users with the name and capabilities of its role.
type person struct {
	id, email, name, locale string
	passwordHash            string
	roleID, roleName        string
	caps                    []core.Cap
	totpEnc                 string
	appOn                   bool // codes from an authenticator app
	twoFactor, disabled     bool // twoFactor: codes, a passkey or both
	createdAt, changedAt    int64

	provided bool // they came here through the sign-in provider just now
}

const personSelect = `SELECT u.id, u.email, u.name, u.locale, u.password_hash, u.role_id, r.name, r.caps, u.totp_enc, u.totp_on, ` + store.TwoFactorOn + `, u.disabled, u.created_at, u.password_changed_at
	FROM users u JOIN roles r ON r.id = u.role_id `

func scanPerson(row *sql.Row) (p person, err error) {
	var caps string
	err = row.Scan(&p.id, &p.email, &p.name, &p.locale, &p.passwordHash, &p.roleID, &p.roleName, &caps, &p.totpEnc, &p.appOn, &p.twoFactor, &p.disabled, &p.createdAt, &p.changedAt)
	if err == nil {
		err = json.Unmarshal([]byte(caps), &p.caps)
	}
	return p, store.NotFound(err)
}

func personByID(ctx context.Context, q querier, id string) (person, error) {
	return scanPerson(q.QueryRowContext(ctx, personSelect+`WHERE u.id = ?`, id))
}

func personByEmail(ctx context.Context, q querier, email string) (person, error) {
	return scanPerson(q.QueryRowContext(ctx, personSelect+`WHERE u.email = ?`, email))
}

// me is what the panel knows about the signed-in person.
type me struct {
	ID                  string     `json:"id"`
	Email               string     `json:"email"`
	Name                string     `json:"name"`
	Locale              string     `json:"locale"`
	RoleID              string     `json:"roleId"`
	RoleName            string     `json:"roleName"`
	Caps                []core.Cap `json:"caps"`
	TwoFactor           bool       `json:"twoFactor"`
	HasPassword         bool       `json:"hasPassword"`  // false for somebody who only ever came through the sign-in provider
	TwoFactorApp        bool       `json:"twoFactorApp"` // codes from an authenticator app are one of the ways
	MustEnableTwoFactor bool       `json:"mustEnableTwoFactor"`
	CreatedAt           int64      `json:"createdAt"`
}

func (s *Service) view(p person) me {
	caps := p.caps
	if caps == nil {
		caps = []core.Cap{}
	}
	return me{ID: p.id, Email: p.email, Name: p.name, Locale: p.locale, RoleID: p.roleID, RoleName: p.roleName, Caps: caps,
		HasPassword: p.passwordHash != "", TwoFactor: p.twoFactor, TwoFactorApp: p.appOn, MustEnableTwoFactor: s.mustEnable(p.caps, p.twoFactor), CreatedAt: p.createdAt}
}

func insertPerson(ctx context.Context, q querier, p person) error {
	_, err := q.ExecContext(ctx, `INSERT INTO users (id, email, name, password_hash, role_id, locale, created_at, password_changed_at) VALUES (?,?,?,?,?,?,?,?)`,
		p.id, p.email, p.name, p.passwordHash, p.roleID, p.locale, p.createdAt, p.changedAt)
	if store.IsUnique(err) {
		return errMember
	}
	return err
}

func anyUsers(ctx context.Context, q querier) (yes bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users)`).Scan(&yes)
	return yes, err
}

// affected turns "no row was changed" into err.
func affected(res sql.Result, dbErr, err error) error {
	if dbErr != nil {
		return dbErr
	}
	if n, e := res.RowsAffected(); e != nil {
		return e
	} else if n == 0 {
		return err
	}
	return nil
}

// principal is what the audit list shows for somebody who is not signed in yet.
func (p person) principal(ip string) *core.Principal {
	return &core.Principal{UserID: p.id, Email: p.email, Name: p.name, Locale: p.locale, RoleID: p.roleID, Caps: p.caps, IP: ip}
}
