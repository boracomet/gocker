package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/boracomet/gocker/internal/core"
)

// Projects returns every project with its environments, by name, the environments in the order they were made.
func (s *Store) Projects(ctx context.Context) ([]core.Project, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name, created_at, apart, max_memory_mb, max_cpu_milli, max_apps FROM projects ORDER BY name COLLATE NOCASE, id`)
	list, err := collect(rows, err, func(r scanner) (p core.Project, err error) {
		p.Environments = []core.Environment{}
		return p, r.Scan(&p.ID, &p.Name, &p.CreatedAt, &p.Apart, &p.Limits.MemoryMB, &p.Limits.CPUMilli, &p.Limits.Apps)
	})
	if err != nil {
		return nil, err
	}
	rows, err = s.DB.QueryContext(ctx, `SELECT id, project_id, name FROM environments ORDER BY position, id`)
	envs, err := collect(rows, err, scanEnvironment)
	for _, e := range envs {
		if i := slices.IndexFunc(list, func(p core.Project) bool { return p.ID == e.ProjectID }); i >= 0 {
			list[i].Environments = append(list[i].Environments, e)
		}
	}
	return list, err
}

func scanEnvironment(r scanner) (e core.Environment, err error) {
	return e, r.Scan(&e.ID, &e.ProjectID, &e.Name)
}

// Project returns one with its environments.
func (s *Store) Project(ctx context.Context, id string) (core.Project, error) {
	all, err := s.Projects(ctx)
	if err != nil {
		return core.Project{}, err
	}
	if i := slices.IndexFunc(all, func(p core.Project) bool { return p.ID == id }); i >= 0 {
		return all[i], nil
	}
	return core.Project{}, core.ErrNotFound
}

// Environment returns one of them.
func (s *Store) Environment(ctx context.Context, id string) (core.Environment, error) {
	e, err := scanEnvironment(s.DB.QueryRowContext(ctx, `SELECT id, project_id, name FROM environments WHERE id=?`, id))
	return e, NotFound(err)
}

// CreateProject saves a project with its environments.
func (s *Store) CreateProject(ctx context.Context, p core.Project) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO projects (id, name, created_at) VALUES (?,?,?)`, p.ID, p.Name, p.CreatedAt); err != nil {
			return err
		}
		for _, e := range p.Environments {
			if err := addEnvironment(ctx, tx, e); err != nil {
				return err
			}
		}
		return nil
	})
}

// AddEnvironment puts one behind the others of its project.
func (s *Store) AddEnvironment(ctx context.Context, e core.Environment) error {
	return s.Tx(ctx, func(tx *sql.Tx) error { return addEnvironment(ctx, tx, e) })
}

func addEnvironment(ctx context.Context, tx *sql.Tx, e core.Environment) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO environments (id, project_id, name, position) VALUES (?1,?2,?3,(SELECT COALESCE(MAX(position),0)+1 FROM environments WHERE project_id=?2))`, e.ID, e.ProjectID, e.Name)
	return err
}

// Rename gives a project or an environment another name.
func (s *Store) Rename(ctx context.Context, id, name string) error {
	for _, table := range []string{"projects", "environments"} {
		if _, err := s.DB.ExecContext(ctx, `UPDATE `+table+` SET name=? WHERE id=?`, name, id); err != nil {
			return err
		}
	}
	return nil
}

// SetApart says whether the apps of a project have a network of their own.
func (s *Store) SetApart(ctx context.Context, id string, apart bool) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE projects SET apart=? WHERE id=?`, apart, id)
	return err
}

// SetProjectLimits says how much the apps of a project may use together.
func (s *Store) SetProjectLimits(ctx context.Context, id string, l core.ProjectLimits) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE projects SET max_memory_mb=?, max_cpu_milli=?, max_apps=? WHERE id=?`, l.MemoryMB, l.CPUMilli, l.Apps, id)
	return err
}

// DeleteGroup removes a project or an environment with its variables. It returns false while an app is in it.
func (s *Store) DeleteGroup(ctx context.Context, id string) (gone bool, err error) {
	err = s.Tx(ctx, func(tx *sql.Tx) error {
		const inside = `(SELECT id FROM environments WHERE id=?1 OR project_id=?1)`
		var used bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM apps WHERE environment_id IN `+inside+`)`, id).Scan(&used); err != nil || used {
			return err
		}
		for _, q := range []string{
			`DELETE FROM role_grants WHERE (kind='project' AND target_id=?1) OR (kind='environment' AND target_id IN ` + inside + `)`,
			`DELETE FROM group_env WHERE owner=?1 OR owner IN ` + inside,
			`DELETE FROM environments WHERE id=?1 OR project_id=?1`,
			`DELETE FROM projects WHERE id=?1`,
		} {
			if _, err := tx.ExecContext(ctx, q, id); err != nil {
				return err
			}
		}
		gone = true
		return nil
	})
	return gone, err
}

func groupScope(owner, key string) string { return "group_env:" + owner + ":" + key }

// GroupEnv returns the variables of a project or an environment: every app in it gets them.
func (s *Store) GroupEnv(ctx context.Context, owner string) ([]core.EnvVar, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT key, value_enc, secret, build FROM group_env WHERE owner=? ORDER BY key`, owner)
	return collect(rows, err, func(r scanner) (v core.EnvVar, err error) {
		var sealed string
		if err = r.Scan(&v.Key, &sealed, &v.Secret, &v.Build); err != nil {
			return v, err
		}
		v.Value, err = s.Box.Open(groupScope(owner, v.Key), sealed)
		return v, err
	})
}

// SetGroupEnv replaces them.
func (s *Store) SetGroupEnv(ctx context.Context, owner string, env []core.EnvVar) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM group_env WHERE owner=?`, owner); err != nil {
			return err
		}
		for _, v := range env {
			if _, err := tx.ExecContext(ctx, `INSERT INTO group_env (owner, key, value_enc, secret, build) VALUES (?,?,?,?,?)`,
				owner, v.Key, s.Box.Seal(groupScope(owner, v.Key), v.Value), v.Secret, v.Secret && v.Build); err != nil {
				return err
			}
		}
		return nil
	})
}

// GivenEnv returns what an app gets from its environment and its project. The nearer one wins.
func (s *Store) GivenEnv(ctx context.Context, environmentID string) ([]core.EnvVar, error) {
	if environmentID == "" {
		return []core.EnvVar{}, nil
	}
	e, err := s.Environment(ctx, environmentID)
	if errors.Is(err, core.ErrNotFound) { // deleted in the moment the app was made: it has to start anyway
		return []core.EnvVar{}, nil
	} else if err != nil {
		return nil, err
	}
	near, err := s.GroupEnv(ctx, e.ID)
	if err != nil {
		return nil, err
	}
	far, err := s.GroupEnv(ctx, e.ProjectID)
	return under(near, far), err
}

// StartEnv returns every variable an app starts with: its own, then those of its environment and its project. A preview
// has its own, then those that the app it is a copy of lets it have.
func (s *Store) StartEnv(ctx context.Context, app core.App) ([]core.EnvVar, error) {
	own, err := s.Env(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	if app.Preview.Of != "" {
		from, rules, ok, err := s.sourceOf(ctx, app)
		if err != nil || !ok {
			return own, err
		}
		given, _, err := s.PreviewEnv(ctx, from, rules)
		return under(own, given), err
	}
	given, err := s.GivenEnv(ctx, app.EnvironmentID)
	return under(own, given), err
}

// under adds the variables of more that env does not have.
func under(env, more []core.EnvVar) []core.EnvVar {
	for _, v := range more {
		if !slices.ContainsFunc(env, func(o core.EnvVar) bool { return o.Key == v.Key }) {
			env = append(env, v)
		}
	}
	return env
}
