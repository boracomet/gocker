package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

const maxGrants = 500

func (s *Service) getRoles(c *gin.Context) {
	ctx := c.Request.Context()
	rows, err := s.store.DB.QueryContext(ctx, roleSelect+`ORDER BY r.builtin DESC, r.created_at, r.rowid`)
	items, err := collect(rows, err, func(r *sql.Rows) (role, error) { return scanRole(r.Scan) })
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	at := map[string]int{}
	for i, r := range items {
		at[r.ID] = i
	}
	rows, err = s.store.DB.QueryContext(ctx, `SELECT role_id, kind, target_id, level FROM role_grants WHERE`+liveGrants+` ORDER BY kind, target_id`)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var g core.Grant
		var level int
		if err := rows.Scan(&id, &g.Kind, &g.TargetID, &level); err != nil {
			httpx.Fail(c, err)
			return
		}
		g.Level = core.Level(level)
		// A role made between the two queries is not in the list yet.
		if i, ok := at[id]; ok {
			items[i].Grants = append(items[i].Grants, g)
		}
	}
	answerList(c, items, rows.Err())
}

type roleInput struct {
	Name        string       `json:"name"`
	Description string       `json:"description"`
	Caps        []core.Cap   `json:"caps"`
	Grants      []core.Grant `json:"grants"`
}

// goodKind: "all of them" exists for apps and repositories. All projects would be nearly the same as all apps.
func goodKind(g core.Grant) bool {
	switch g.Kind {
	case core.GrantApp, core.GrantRepo:
		return true
	case core.GrantProject, core.GrantEnvironment:
		return g.TargetID != core.GrantAny
	}
	return false
}

// clean checks everything that needs no database.
func (in *roleInput) clean() (err error) {
	if in.Name, err = validLine("name", in.Name, 40, core.T("Write a name of 1 to 40 characters.", "1 ile 40 karakter arasında bir ad yazın.")); err != nil {
		return err
	}
	if in.Description = strings.TrimSpace(in.Description); in.Description != "" {
		if in.Description, err = validLine("description", in.Description, 200, core.T("The description can have at most 200 characters.", "Açıklama en fazla 200 karakter olabilir.")); err != nil {
			return err
		}
	}
	caps := []core.Cap{}
	for _, c := range core.AllCaps {
		if slices.Contains(in.Caps, c) {
			caps = append(caps, c)
		}
	}
	for _, c := range in.Caps {
		// "*" is not in AllCaps: only the built-in owner and admin have it.
		if !slices.Contains(core.AllCaps, c) {
			return core.Bad("caps", "unknown_cap", core.T("One of the chosen permissions does not exist. Reload the page and choose again.", "Seçilen yetkilerden biri yok. Sayfayı yenileyip yeniden seçin."))
		}
	}
	in.Caps = caps
	if len(in.Grants) > maxGrants {
		return core.Bad("grants", "too_many", core.T("A role can list at most 500 apps, projects and repositories. Choose \"all\" instead.", "Bir rolde en fazla 500 uygulama, proje ve kod deposu olabilir. Bunun yerine \"tümü\"nü seçin."))
	}
	seen := map[[2]string]bool{}
	for _, g := range in.Grants {
		key := [2]string{g.Kind, g.TargetID}
		if !goodKind(g) || g.TargetID == "" || g.Level < core.LevelView || g.Level > core.LevelManage || seen[key] {
			return core.Bad("grants", "bad_grant", core.T("Choose each app, project or repository once, with one of: view, use, manage.", "Her uygulamayı, projeyi ya da kod deposunu bir kez, şu düzeylerden biriyle seçin: görme, kullanma, yönetme."))
		}
		seen[key] = true
	}
	return nil
}

// check makes sure that the targets exist and that p holds everything the role would give.
func (in *roleInput) check(ctx context.Context, q querier, p *core.Principal) error {
	t, err := loadTargets(ctx, q)
	if err != nil {
		return err
	}
	for _, g := range in.Grants {
		if !t.visible(p, g) {
			return errGrantTarget
		}
	}
	return mayHandle(ctx, q, p, role{Caps: in.Caps, Grants: in.Grants})
}

func (s *Service) postRole(c *gin.Context) {
	s.saveRole(c, core.NewID("role"), "role.create", func(ctx context.Context, tx *sql.Tx, _ *core.Principal, id string, in roleInput, caps string) (old role, err error) {
		_, err = tx.ExecContext(ctx, `INSERT INTO roles (id, name, description, caps, created_at) VALUES (?,?,?,?,?)`, id, in.Name, in.Description, caps, s.now().UnixMilli())
		return old, err
	})
}

func (s *Service) putRole(c *gin.Context) {
	s.saveRole(c, c.Param("id"), "role.update", func(ctx context.Context, tx *sql.Tx, by *core.Principal, id string, in roleInput, caps string) (old role, err error) {
		if old, err = changeable(ctx, tx, by, id); err != nil {
			return old, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE roles SET name = ?, description = ?, caps = ? WHERE id = ?`, in.Name, in.Description, caps, id); err != nil {
			return old, err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM role_grants WHERE role_id = ?`, id)
		return old, err
	})
}

// changeable refuses built-in roles, the caller's own role and roles with more rights than the caller has.
func changeable(ctx context.Context, tx *sql.Tx, by *core.Principal, id string) (role, error) {
	r, err := roleByID(ctx, tx, id)
	if err != nil {
		return r, err
	}
	if r.Builtin {
		return r, errBuiltinRole
	}
	if id == by.RoleID {
		return r, errOwnRole
	}
	return r, mayHandle(ctx, tx, by, r)
}

// saveRole stores what was sent. write makes or changes the role itself and returns what it was before.
func (s *Service) saveRole(c *gin.Context, id, action string, write func(ctx context.Context, tx *sql.Tx, by *core.Principal, id string, in roleInput, caps string) (old role, err error)) {
	var in roleInput
	if !httpx.Bind(c, &in) {
		return
	}
	if err := in.clean(); err != nil {
		httpx.Fail(c, err)
		return
	}
	caps, err := json.Marshal(in.Caps)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	by, ctx := httpx.User(c), context.WithoutCancel(c.Request.Context())
	var old, saved role
	err = s.store.Tx(ctx, func(tx *sql.Tx) error {
		by, err := s.caller(ctx, tx, by, core.CapUsersManage)
		if err != nil {
			return err
		}
		if old, err = write(ctx, tx, by, id, in, string(caps)); err != nil {
			return err
		}
		if err := in.check(ctx, tx, by); err != nil {
			return err
		}
		for _, g := range in.Grants {
			if _, err := tx.ExecContext(ctx, `INSERT INTO role_grants (role_id, kind, target_id, level) VALUES (?,?,?,?)`, id, g.Kind, g.TargetID, int(g.Level)); err != nil {
				return err
			}
		}
		saved, err = roleByID(ctx, tx, id)
		return err
	})
	if store.IsUnique(err) {
		err = errRoleName
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	detail := map[string]any{"name": saved.Name, "caps": saved.Caps}
	auditGrants(detail, "grants", saved.Grants)
	if old.ID != "" {
		detail["oldName"], detail["oldCaps"] = old.Name, old.Caps
		auditGrants(detail, "oldGrants", old.Grants)
	}
	s.store.Record(ctx, by, action, "role", id, detail)
	httpx.OK(c, gin.H{"item": saved})
}

func (s *Service) deleteRole(c *gin.Context) {
	by, id, ctx := httpx.User(c), c.Param("id"), c.Request.Context()
	if set, err := s.provider(ctx); err == nil && set.gives(id) {
		httpx.Fail(c, errRoleGiven)
		return
	}
	var r role
	err := s.store.Tx(ctx, func(tx *sql.Tx) error {
		by, err := s.caller(ctx, tx, by, core.CapUsersManage)
		if err != nil {
			return err
		}
		if r, err = changeable(ctx, tx, by, id); err != nil {
			return err
		}
		var used bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE role_id = ?1) OR EXISTS (SELECT 1 FROM invites WHERE role_id = ?1 AND accepted_at = 0 AND expires_at > ?2)`, id, s.now().UnixMilli()).Scan(&used)
		if err != nil {
			return err
		}
		if used {
			return errRoleInUse
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM roles WHERE id = ?`, id)
		return err
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.store.Record(ctx, by, "role.delete", "role", id, map[string]any{"name": r.Name})
	httpx.OK(c, nil)
}

func (s *Service) getRoleOptions(c *gin.Context) {
	u, ctx := httpx.User(c), c.Request.Context()
	type app struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	type repo struct {
		ID       string `json:"id"`
		FullName string `json:"fullName"`
	}
	all, err := s.store.Apps(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	apps := []app{}
	for _, a := range all {
		if u.GrantedOn(a) >= core.LevelView {
			apps = append(apps, app{a.ID, a.Name})
		}
	}
	rows, err := s.store.DB.QueryContext(ctx, `SELECT id, full_name FROM repos ORDER BY full_name`)
	repos, err := collect(rows, err, func(r *sql.Rows) (x repo, err error) { return x, r.Scan(&x.ID, &x.FullName) })
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	projects, err := s.projectOptions(ctx, u)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	repos = slices.DeleteFunc(repos, func(r repo) bool { return u.RepoLevel(r.ID) < core.LevelView })
	httpx.OK(c, gin.H{"caps": capOptions, "apps": apps, "repos": repos, "projects": projects})
}

type projectOption struct {
	ID           string             `json:"id"` // "" when only some of its environments can be given
	Name         string             `json:"name"`
	Environments []core.Environment `json:"environments"`
}

func (s *Service) projectOptions(ctx context.Context, u *core.Principal) ([]projectOption, error) {
	all, err := s.store.Projects(ctx)
	out := []projectOption{}
	for _, p := range all {
		o := projectOption{Name: p.Name, Environments: []core.Environment{}}
		if u.ProjectLevel(p.ID) >= core.LevelView {
			o.ID = p.ID
		}
		for _, e := range p.Environments {
			if u.EnvironmentLevel(e) >= core.LevelView {
				o.Environments = append(o.Environments, e)
			}
		}
		if o.ID != "" || len(o.Environments) > 0 {
			out = append(out, o)
		}
	}
	return out, err
}
