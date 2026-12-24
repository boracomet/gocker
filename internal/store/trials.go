package store

import (
	"context"
	"database/sql"
	"log/slog"
	"net/netip"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// Trial is a version of an app that runs beside the live one.
type Trial struct {
	AppID        string
	DeploymentID string
	Key          string // opens it for whoever has the link; "" when it cannot be read any more
	Percent      int    // how many of 100 other visitors get it
	From         []netip.Prefix
	StartedAt    int64
}

func trialScope(appID string) string { return "app_trials:" + appID }

// Trials returns the trials of every app, or only that of one.
func (s *Store) Trials(ctx context.Context, appID string) (map[string]Trial, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT app_id, deployment_id, key_enc, percent, sources, started_at FROM app_trials WHERE ?1 = '' OR app_id = ?1`, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Trial{}
	for rows.Next() {
		var t Trial
		var sealed, from string
		if err := rows.Scan(&t.AppID, &t.DeploymentID, &sealed, &t.Percent, &from, &t.StartedAt); err != nil {
			return nil, err
		}
		if t.Key, err = s.Box.Open(trialScope(t.AppID), sealed); err != nil {
			slog.Error("link of a trial not readable", "app", t.AppID, "err", err) // the addresses of all other apps must not depend on it
		}
		for _, f := range strings.Fields(from) {
			if p, err := netip.ParsePrefix(f); err == nil {
				t.From = append(t.From, p)
			}
		}
		out[t.AppID] = t
	}
	return out, rows.Err()
}

// SetTrial puts a version on trial. When another one of the app already is, only the version changes.
func (s *Store) SetTrial(ctx context.Context, tx *sql.Tx, t Trial) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO app_trials (app_id, deployment_id, key_enc, percent, sources, started_at) VALUES (?,?,?,?,?,?)
		ON CONFLICT (app_id) DO UPDATE SET deployment_id=excluded.deployment_id, started_at=excluded.started_at`,
		t.AppID, t.DeploymentID, s.Box.Seal(trialScope(t.AppID), t.Key), t.Percent, sources(t.From), t.StartedAt)
	return err
}

// ShareTrial decides who gets the version on trial, besides those with the link. No row means core.ErrNotFound.
func (s *Store) ShareTrial(ctx context.Context, appID string, percent int, from []netip.Prefix) error {
	r, err := s.DB.ExecContext(ctx, `UPDATE app_trials SET percent=?, sources=? WHERE app_id=?`, percent, sources(from), appID)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 0 {
		return core.ErrNotFound.With(err)
	}
	return nil
}

func sources(from []netip.Prefix) string {
	all := make([]string, len(from))
	for i, p := range from {
		all[i] = p.String()
	}
	return strings.Join(all, " ")
}
