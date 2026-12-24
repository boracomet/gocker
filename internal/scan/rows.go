package scan

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/boracomet/gocker/internal/core"
)

const settingsKey = "scan.settings"

// Settings are the panel-wide choices for scans.
type Settings struct {
	Online      bool `json:"online"`      // ask osv.dev about packages
	AfterDeploy bool `json:"afterDeploy"` // scan every version that goes live
}

func (s *Service) settings(ctx context.Context) (Settings, error) {
	v := Settings{AfterDeploy: true}
	_, err := s.st.Setting(ctx, settingsKey, &v)
	return v, err
}

// row is one line of the scans table without its report.
type row struct {
	status, commit        string
	online                bool
	startedAt, finishedAt int64
	err                   core.Text
}

// scanRow returns nil when the app was never scanned.
func (s *Service) scanRow(ctx context.Context, appID string) (*row, error) {
	var r row
	var problem string
	err := s.st.DB.QueryRowContext(ctx, `SELECT status, commit_sha, online, started_at, finished_at, error FROM scans WHERE app_id = ?`, appID).
		Scan(&r.status, &r.commit, &r.online, &r.startedAt, &r.finishedAt, &problem)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err == nil && problem != "" {
		err = json.Unmarshal([]byte(problem), &r.err)
	}
	return &r, err
}

// report returns the last complete report, which is empty when there is none.
func (s *Service) report(ctx context.Context, appID string) (r saved, err error) {
	return r, s.reportInto(ctx, appID, &r)
}

func (s *Service) reportInto(ctx context.Context, appID string, into any) error {
	var raw string
	err := s.st.DB.QueryRowContext(ctx, `SELECT report FROM scans WHERE app_id = ?`, appID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || err == nil && raw == "" {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), into)
}

func (s *Service) markRunning(ctx context.Context, appID string) error {
	_, err := s.st.DB.ExecContext(ctx, `INSERT INTO scans (app_id, status, started_at) VALUES (?1, 'running', ?2)
		ON CONFLICT (app_id) DO UPDATE SET status = 'running', started_at = ?2, error = ''`, appID, core.Now())
	return err
}

// markFailed keeps the older report. sha is the version that was tried, nil when that is not known.
func (s *Service) markFailed(ctx context.Context, appID string, sha *string, e *core.Error) error {
	msg, err := json.Marshal(e.Message)
	if err != nil {
		return err
	}
	_, err = s.st.DB.ExecContext(ctx, `UPDATE scans SET status = 'failed', error = ?, commit_sha = COALESCE(?, commit_sha), finished_at = ? WHERE app_id = ?`,
		string(msg), sha, core.Now(), appID)
	return err
}

func (s *Service) markDone(ctx context.Context, appID, sha string, r saved) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.st.DB.ExecContext(ctx, `UPDATE scans SET status = 'done', error = '', commit_sha = ?, online = ?, finished_at = ?, report = ? WHERE app_id = ?`,
		sha, r.Online, core.Now(), string(raw), appID)
	return err
}

// updateReport changes only the report: a new scan may already be waiting.
func (s *Service) updateReport(ctx context.Context, appID string, r saved) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.st.DB.ExecContext(ctx, `UPDATE scans SET online = ?, report = ? WHERE app_id = ?`, r.Online, string(raw), appID)
	return err
}

func (s *Service) ignoredKeys(ctx context.Context, appID string) (map[string]bool, error) {
	list, err := s.ids(ctx, `SELECT finding_key FROM scan_ignored WHERE app_id = ?`, appID)
	out := make(map[string]bool, len(list))
	for _, k := range list {
		out[k] = true
	}
	return out, err
}

func (s *Service) setIgnored(ctx context.Context, appID, key string, on bool) error {
	query := `DELETE FROM scan_ignored WHERE app_id = ? AND finding_key = ?`
	if on {
		query = `INSERT INTO scan_ignored (app_id, finding_key) VALUES (?, ?) ON CONFLICT DO NOTHING`
	}
	_, err := s.st.DB.ExecContext(ctx, query, appID, key)
	return err
}

// What a report says about the image: the version it belongs to, "" when it is about none, and whether looking failed.
const (
	lookedAt  = `COALESCE(CASE s.report WHEN '' THEN NULL ELSE json_extract(s.report, '$.image.of') END, '')`
	notLooked = `CAST(COALESCE(CASE s.report WHEN '' THEN NULL ELSE json_extract(s.report, '$.image.failed') END, '0') AS BIGINT) = 1`
)

// unscanned finds the apps whose live version is not the one that was scanned: its code or its image. Sent code has no
// commit; its own ID takes that place.
func (s *Service) unscanned(ctx context.Context, failedToo bool) ([]string, error) {
	return s.ids(ctx, `SELECT a.id FROM apps a JOIN deployments d ON d.id = a.current_id LEFT JOIN scans s ON s.app_id = a.id
		LEFT JOIN uploads u ON u.app_id = a.id AND a.source = 'upload'
		WHERE COALESCE(s.status, '') <> 'running' AND (
			(u.id IS NOT NULL OR a.source = 'git' AND a.repo_id IS NOT NULL AND d.commit_sha <> '')
				AND (COALESCE(s.commit_sha, '') <> COALESCE(u.id, d.commit_sha) OR ?1 = 1 AND s.status = 'failed')
			OR a.driver <> 'process' AND (`+lookedAt+` <> a.current_id
				OR ?1 = 1 AND `+notLooked+`))
		ORDER BY a.created_at`, failedToo)
}

// outdated finds the reports with packages whose last complete answer is older than before.
func (s *Service) outdated(ctx context.Context, before int64) ([]string, error) {
	return s.ids(ctx, `SELECT app_id FROM scans WHERE report <> '' AND status <> 'running'
		AND CAST(json_extract(report, '$.packages') AS BIGINT) + CAST(COALESCE(json_extract(report, '$.image.count'), '0') AS BIGINT) > 0
		AND CAST(json_extract(report, '$.checkedAt') AS BIGINT) < ?`, before)
}

func (s *Service) ids(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := s.st.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// sentCode is the ID of the code somebody sent for an app, "" when there is none.
func (s *Service) sentCode(ctx context.Context, appID string) (string, error) {
	ids, err := s.ids(ctx, `SELECT id FROM uploads WHERE app_id = ?`, appID)
	if err != nil || len(ids) == 0 {
		return "", err
	}
	return ids[0], nil
}

// summary is what the list of all apps shows.
type summary struct {
	status     string
	finishedAt int64
	counts     Counts
}

// summaries counts inside the database, so the reports themselves are not copied for a list.
func (s *Service) summaries(ctx context.Context) (map[string]*summary, error) {
	q := `SELECT s.app_id, s.status, s.finished_at, COALESCE(json_extract(f.value, '$.severity'), ''), COUNT(f.value)
		FROM scans s LEFT JOIN json_each(CASE s.report WHEN '' THEN '{}' ELSE s.report END, '$.findings') f
			ON json_extract(f.value, '$.key') NOT IN (SELECT finding_key FROM scan_ignored i WHERE i.app_id = s.app_id)
		GROUP BY 1, 4`
	if s.st.Postgres() {
		q = `SELECT s.app_id, s.status, s.finished_at, COALESCE(f.value ->> 'severity', ''), COUNT(f.value)
			FROM scans s LEFT JOIN LATERAL jsonb_array_elements(CASE s.report WHEN '' THEN '[]' ELSE COALESCE(NULLIF(s.report::jsonb -> 'findings', 'null'), '[]') END) f
				ON f.value ->> 'key' NOT IN (SELECT finding_key FROM scan_ignored i WHERE i.app_id = s.app_id)
			GROUP BY 1, 2, 3, 4`
	}
	rows, err := s.st.DB.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*summary{}
	for rows.Next() {
		var id, severity string
		var one summary
		var n int
		if err := rows.Scan(&id, &one.status, &one.finishedAt, &severity, &n); err != nil {
			return nil, err
		}
		if out[id] == nil {
			out[id] = &one
		}
		out[id].counts.add(severity, n)
	}
	return out, rows.Err()
}
