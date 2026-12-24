package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/boracomet/gocker/internal/core"
)

func previewScope(appID string) string { return "app_previews:" + appID }

// PreviewRules returns the apps that get a copy for every open change request: one app, or all when appID is "".
func (s *Store) PreviewRules(ctx context.Context, appID string) (map[string]core.PreviewRules, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT app_id, rules_enc FROM app_previews WHERE ?1 = '' OR app_id = ?1`, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]core.PreviewRules{}
	for rows.Next() {
		var id, sealed string
		var r core.PreviewRules
		if err := rows.Scan(&id, &sealed); err != nil {
			return nil, err
		}
		raw, err := s.Box.Open(previewScope(id), sealed)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			return nil, err
		}
		out[id] = r
	}
	return out, rows.Err()
}

// SetPreviewRules changes them. nil = the app gets no copies any more.
func (s *Store) SetPreviewRules(ctx context.Context, appID string, r *core.PreviewRules) error {
	if r == nil {
		_, err := s.DB.ExecContext(ctx, `DELETE FROM app_previews WHERE app_id=?`, appID)
		return err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO app_previews (app_id, rules_enc) VALUES (?,?) ON CONFLICT (app_id) DO UPDATE SET rules_enc=excluded.rules_enc`,
		appID, s.Box.Seal(previewScope(appID), string(raw)))
	return err
}

// SetPreview notes what changed about the request a copy is for.
func (s *Store) SetPreview(ctx context.Context, a core.App) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE apps SET preview=?, branch=?, environment_id=? WHERE id=?`, previewJSON(a), a.Branch, a.EnvironmentID, a.ID)
	return err
}

func previewJSON(a core.App) string {
	if a.Preview.Of == "" {
		return ""
	}
	raw, _ := json.Marshal(a.Preview)
	return string(raw)
}

// PreviewEnv returns the variables that the previews of an app start with, and what is left out of them.
func (s *Store) PreviewEnv(ctx context.Context, from core.App, r core.PreviewRules) ([]core.EnvVar, []core.LeftOut, error) {
	all, err := s.StartEnv(ctx, from)
	if err != nil {
		return nil, nil, err
	}
	apps, err := s.Apps(ctx)
	if err != nil {
		return nil, nil, err
	}
	others := map[string]string{}
	for _, a := range apps {
		if a.Preview.Of == "" {
			others[a.Slug] = a.Name
		}
	}
	given, left := r.Env(all, others)
	return given, left, nil
}

// sourceOf returns the app that a preview is a copy of. ok is false when that has no previews any more: then the copy
// is about to be deleted, and gets nothing.
func (s *Store) sourceOf(ctx context.Context, app core.App) (from core.App, r core.PreviewRules, ok bool, err error) {
	from, err = s.App(ctx, app.Preview.Of)
	if errors.Is(err, core.ErrNotFound) {
		return from, r, false, nil
	} else if err != nil {
		return from, r, false, err
	}
	rules, err := s.PreviewRules(ctx, from.ID)
	r, ok = rules[from.ID]
	return from, r, ok, err
}

// StartFiles returns the files an app starts with. A preview has its own, then those of the app it is a copy of; the
// secret ones only when somebody chose them.
func (s *Store) StartFiles(ctx context.Context, app core.App) ([]core.ConfigFile, error) {
	files, err := s.ConfigFiles(ctx, app.ID)
	if err != nil || app.Preview.Of == "" {
		return files, err
	}
	from, rules, ok, err := s.sourceOf(ctx, app)
	if err != nil || !ok {
		return files, err
	}
	more, err := s.ConfigFiles(ctx, from.ID)
	for _, f := range more {
		there := slices.ContainsFunc(files, func(o core.ConfigFile) bool { return o.Path == f.Path })
		if !there && (!f.Secret || slices.Contains(rules.Files, f.Path)) {
			files = append(files, f)
		}
	}
	return files, err
}
