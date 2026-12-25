package alerts

import (
	"context"
	"database/sql"
	"maps"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store"
)

const (
	metricCPU    = "cpu"
	metricMemory = "memory"
	metricDisk   = "disk"
	metricLoad   = "load"
	metricErrors = "errors" // percent of the answers to visitors, for one app
	metricSlow   = "slow"   // milliseconds within which 95 of 100 answers are given, for one app

	seededKey = "alerts.seeded"
)

type rule struct {
	ID         string  `json:"id"`
	Metric     string  `json:"metric"`
	Threshold  float64 `json:"threshold"`
	ForSeconds int     `json:"forSeconds"`
	AppID      string  `json:"appId"`
	Enabled    bool    `json:"enabled"`
}

var defaultRules = []rule{
	{Metric: metricDisk, Threshold: 85, ForSeconds: 600},
	{Metric: metricMemory, Threshold: 90, ForSeconds: 600},
	{Metric: metricCPU, Threshold: 95, ForSeconds: 900},
}

// seed adds the default rules once. Somebody who deletes them does not get them back.
func (s *Service) seed(ctx context.Context) error {
	var done bool
	if _, err := s.st.Setting(ctx, seededKey, &done); err != nil || done {
		return err
	}
	return s.st.Tx(ctx, func(tx *sql.Tx) error {
		for i, r := range defaultRules {
			if _, err := tx.ExecContext(ctx, `INSERT INTO alert_rules (id, metric, threshold, for_seconds, app_id, enabled, created_at) VALUES (?,?,?,?,'',1,?)`,
				core.NewID("alr"), r.Metric, r.Threshold, r.ForSeconds, core.Now()+int64(i)); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, 'true') ON CONFLICT (key) DO UPDATE SET value = excluded.value`, seededKey)
		return err
	})
}

func (s *Service) rules(ctx context.Context) ([]rule, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT id, metric, threshold, for_seconds, app_id, enabled FROM alert_rules ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []rule{}
	for rows.Next() {
		var r rule
		if err := rows.Scan(&r.ID, &r.Metric, &r.Threshold, &r.ForSeconds, &r.AppID, &r.Enabled); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) rule(ctx context.Context, id string) (rule, error) {
	var r rule
	err := s.st.DB.QueryRowContext(ctx, `SELECT id, metric, threshold, for_seconds, app_id, enabled FROM alert_rules WHERE id = ?`, id).
		Scan(&r.ID, &r.Metric, &r.Threshold, &r.ForSeconds, &r.AppID, &r.Enabled)
	return r, store.NotFound(err)
}

// restore brings back the alerts that were firing when Gocker stopped, so nobody is told twice.
func (s *Service) restore(ctx context.Context) error {
	if s.loaded {
		return nil
	}
	rows, err := s.st.DB.QueryContext(ctx, `SELECT rule_id, server_id, id, started_at FROM alert_events WHERE resolved_at = 0`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var at spot
		st := &state{firing: true}
		if err := rows.Scan(&at.rule, &at.server, &st.event, &st.started); err != nil {
			return err
		}
		s.state[at] = st
	}
	if err := rows.Err(); err != nil {
		return err
	}
	s.loaded = true
	return nil
}

// close ends an open alert without telling anybody: there is nothing left to watch.
func (s *Service) close(ctx context.Context, at spot) error {
	_, err := s.st.DB.ExecContext(ctx, `UPDATE alert_events SET resolved_at = ? WHERE rule_id = ? AND server_id = ? AND resolved_at = 0`, s.now().UnixMilli(), at.rule, at.server)
	if err == nil {
		delete(s.state, at)
	}
	return err
}

// closeAll does it on every machine: the rule was switched off or now watches something else.
func (s *Service) closeAll(ctx context.Context, ruleID string) error {
	s.forget(ruleID)
	_, err := s.st.DB.ExecContext(ctx, `UPDATE alert_events SET resolved_at = ? WHERE rule_id = ? AND resolved_at = 0`, s.now().UnixMilli(), ruleID)
	return err
}

func (s *Service) forget(ruleID string) {
	maps.DeleteFunc(s.state, func(at spot, _ *state) bool { return at.rule == ruleID })
}
