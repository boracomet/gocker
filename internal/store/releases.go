package store

import (
	"context"
	"encoding/json"

	"github.com/boracomet/gocker/internal/core"
)

// Releases returns who lets new versions of an app go live and when, or that of every app when appID is "".
func (s *Store) Releases(ctx context.Context, appID string) (map[string]core.Release, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT app_id, rules FROM app_releases WHERE ?1 = '' OR app_id = ?1`, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]core.Release{}
	for rows.Next() {
		var id, rules string
		var r core.Release
		if err := rows.Scan(&id, &rules); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(rules), &r); err != nil {
			return nil, err
		}
		out[id] = r
	}
	return out, rows.Err()
}

// SetRelease changes who lets new versions of an app go live, and when.
func (s *Store) SetRelease(ctx context.Context, appID string, r core.Release) error {
	if r.Empty() {
		_, err := s.DB.ExecContext(ctx, `DELETE FROM app_releases WHERE app_id=?`, appID)
		return err
	}
	rules, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO app_releases (app_id, rules) VALUES (?,?) ON CONFLICT (app_id) DO UPDATE SET rules=excluded.rules`, appID, string(rules))
	return err
}

// Waiting lists the versions that are ready but not live yet: of one app, or of every app when appID is "".
func (s *Store) Waiting(ctx context.Context, appID string) ([]core.Deployment, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+deployCols+` FROM deployments WHERE status='waiting' AND (?1 = '' OR app_id = ?1) ORDER BY number`, appID)
	return collect(rows, err, scanDeployment)
}
