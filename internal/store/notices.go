package store

import (
	"context"

	"github.com/boracomet/gocker/internal/core"
)

// Notices returns the maintenance pages of the apps, or only that of one. An app that is missing has none of its own.
func (s *Store) Notices(ctx context.Context, appID string) (map[string]core.Notice, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT app_id, active, title, body, sources FROM app_notices WHERE ?1 = '' OR app_id = ?1`, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]core.Notice{}
	for rows.Next() {
		var n core.Notice
		var id, from string
		if err := rows.Scan(&id, &n.On, &n.Title, &n.Text, &from); err != nil {
			return nil, err
		}
		if n.From, err = readNetworks(from); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// SetNotice changes the maintenance page of an app.
func (s *Store) SetNotice(ctx context.Context, appID string, n core.Notice) error {
	if n.Empty() {
		_, err := s.DB.ExecContext(ctx, `DELETE FROM app_notices WHERE app_id=?`, appID)
		return err
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO app_notices (app_id, active, title, body, sources) VALUES (?,?,?,?,?)
		ON CONFLICT (app_id) DO UPDATE SET active=excluded.active, title=excluded.title, body=excluded.body, sources=excluded.sources`,
		appID, n.On, n.Title, n.Text, writeNetworks(n.From))
	return err
}
