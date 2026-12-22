package auth

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store"
)

// role is what a role gives. Grants on things that were deleted are left out.
type role struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Description string       `json:"description"`
	Builtin     bool         `json:"builtin"`
	Caps        []core.Cap   `json:"caps"`
	Grants      []core.Grant `json:"grants"`
	Users       int          `json:"users"`
}

const roleSelect = `SELECT r.id, r.name, r.description, r.builtin, r.caps, (SELECT count(*) FROM users u WHERE u.role_id = r.id) FROM roles r `

func scanRole(scan func(...any) error) (r role, err error) {
	var caps string
	if err = scan(&r.ID, &r.Name, &r.Description, &r.Builtin, &caps, &r.Users); err == nil {
		r.Caps, r.Grants = []core.Cap{}, []core.Grant{}
		err = json.Unmarshal([]byte(caps), &r.Caps)
	}
	return r, err
}

func roleByID(ctx context.Context, q querier, id string) (role, error) {
	r, err := scanRole(q.QueryRowContext(ctx, roleSelect+`WHERE r.id = ?`, id).Scan)
	if err != nil {
		return r, store.NotFound(err)
	}
	r.Grants, err = grantsOf(ctx, q, id)
	return r, err
}

const liveGrants = ` (target_id = '*' OR kind = 'app' AND target_id IN (SELECT id FROM apps) OR kind = 'repo' AND target_id IN (SELECT id FROM repos))`

func grantsOf(ctx context.Context, q querier, roleID string) ([]core.Grant, error) {
	rows, err := q.QueryContext(ctx, `SELECT kind, target_id, level FROM role_grants WHERE role_id = ? AND`+liveGrants+` ORDER BY kind, target_id`, roleID)
	return collect(rows, err, func(r *sql.Rows) (g core.Grant, err error) {
		var level int
		err = r.Scan(&g.Kind, &g.TargetID, &level)
		g.Level = core.Level(level)
		return g, err
	})
}

// targets are the apps and repositories grants can point at.
type targets struct {
	repoOfApp map[string]string // app ID → repository ID, "" without one
	repos     map[string]bool
}

func loadTargets(ctx context.Context, q querier) (targets, error) {
	t := targets{repoOfApp: map[string]string{}, repos: map[string]bool{}}
	rows, err := q.QueryContext(ctx, `SELECT 'app', id, COALESCE(repo_id, '') FROM apps UNION ALL SELECT 'repo', id, '' FROM repos`)
	if err != nil {
		return t, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, id, repo string
		if err := rows.Scan(&kind, &id, &repo); err != nil {
			return t, err
		}
		if kind == core.GrantApp {
			t.repoOfApp[id] = repo
		} else {
			t.repos[id] = true
		}
	}
	return t, rows.Err()
}

// level is what p may do with the target of a grant.
func (t targets) level(p *core.Principal, g core.Grant) core.Level {
	if g.Kind == core.GrantRepo {
		return p.RepoLevel(g.TargetID)
	}
	return p.AppLevel(g.TargetID, t.repoOfApp[g.TargetID])
}

// visible reports whether the target exists and p may see it. For everything else the answer is the same.
func (t targets) visible(p *core.Principal, g core.Grant) bool {
	if g.TargetID == core.GrantAny {
		return true
	}
	_, isApp := t.repoOfApp[g.TargetID]
	if g.Kind == core.GrantApp && !isApp || g.Kind == core.GrantRepo && !t.repos[g.TargetID] {
		return false
	}
	return t.level(p, g) >= core.LevelView
}

// mayHandle decides whether p may give, change or take away a role, or touch a person who has it:
// only owners deal with owners, and nobody deals with rights they do not have themselves.
func mayHandle(ctx context.Context, q querier, p *core.Principal, r role) error {
	if r.ID == core.RoleOwner && !p.IsOwner() {
		return errOnlyOwner
	}
	if p.Can(core.CapAll) {
		return nil
	}
	for _, c := range r.Caps {
		if !p.Can(c) {
			return errMoreThanYou
		}
	}
	if len(r.Grants) == 0 {
		return nil
	}
	t, err := loadTargets(ctx, q)
	if err != nil {
		return err
	}
	for _, g := range r.Grants {
		if t.level(p, g) < g.Level {
			return errMoreThanYou
		}
	}
	return nil
}
