package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

const appCols = `id, slug, name, source, driver, COALESCE(repo_id,''), branch, root_dir, build_method, dockerfile, build_cmd, run_cmd, before_cmd, image, template_id, port, web, health_path, auto_deploy, memory_mb, cpu_milli, tags, noindex, copies, copies_max, copies_now, also_on, desired, current_id, created_by, created_at, updated_at, server_id, compose, from_file, environment_id, watch, COALESCE((SELECT e.project_id FROM environments e WHERE e.id = apps.environment_id),''), preview, tag_pattern, sleep_after, asleep_at, COALESCE((SELECT p.id FROM environments e JOIN projects p ON p.id = e.project_id WHERE e.id = apps.environment_id AND p.apart = 1),'')`

type scanner interface{ Scan(dest ...any) error }

func scanApp(r scanner) (a core.App, err error) {
	var compose, preview string
	err = r.Scan(&a.ID, &a.Slug, &a.Name, &a.Source, &a.Driver, &a.RepoID, &a.Branch, &a.RootDir, &a.BuildMethod, &a.Dockerfile, &a.BuildCmd, &a.RunCmd, &a.BeforeCmd, &a.Image, &a.TemplateID, &a.Port, &a.Web, &a.HealthPath, &a.AutoDeploy, &a.MemoryMB, &a.CPUMilli, &a.Tags, &a.NoIndex, &a.Copies, &a.CopiesMax, &a.CopiesNow, &a.AlsoOn, &a.Desired, &a.CurrentID, &a.CreatedBy, &a.CreatedAt, &a.UpdatedAt, &a.ServerID, &compose, &a.FromFile, &a.EnvironmentID, &a.Watch, &a.ProjectID, &preview, &a.TagPattern, &a.SleepAfter, &a.AsleepAt, &a.Room)
	if err == nil && preview != "" {
		err = json.Unmarshal([]byte(preview), &a.Preview)
	}
	if err != nil || a.Driver != core.DriverCompose {
		return a, err
	}
	return a, json.Unmarshal([]byte(compose), &a.Compose)
}

func composeJSON(a core.App) string {
	raw, _ := json.Marshal(a.Compose)
	return string(raw)
}

func collect[T any](rows *sql.Rows, err error, scan func(scanner) (T, error)) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Apps returns every app, oldest first. Callers filter by access.
func (s *Store) Apps(ctx context.Context) ([]core.App, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+appCols+` FROM apps ORDER BY created_at`)
	return collect(rows, err, scanApp)
}

// AppsByRepo returns the apps deployed from a repository.
func (s *Store) AppsByRepo(ctx context.Context, repoID string) ([]core.App, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+appCols+` FROM apps WHERE repo_id = ? ORDER BY created_at`, repoID)
	return collect(rows, err, scanApp)
}

// AppIDs returns the IDs of all apps there are.
func (s *Store) AppIDs(ctx context.Context) (map[string]bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM apps`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids[id] = true
	}
	return ids, rows.Err()
}

// App returns one app or core.ErrNotFound.
func (s *Store) App(ctx context.Context, id string) (core.App, error) {
	a, err := scanApp(s.DB.QueryRowContext(ctx, `SELECT `+appCols+` FROM apps WHERE id = ?`, id))
	return a, NotFound(err)
}

// CreateApp inserts a, with its variables and volumes. A taken slug gives an error IsUnique recognises.
func (s *Store) CreateApp(ctx context.Context, a core.App, env []core.EnvVar, vols []core.Volume) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO apps (id, slug, name, source, driver, repo_id, branch, root_dir, build_method, dockerfile, build_cmd, run_cmd, before_cmd, image, template_id, port, web, health_path, auto_deploy, memory_mb, cpu_milli, tags, noindex, copies, also_on, desired, current_id, created_by, created_at, updated_at, server_id, compose, environment_id, preview, watch, tag_pattern, sleep_after) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			a.ID, a.Slug, a.Name, a.Source, a.Driver, nullable(a.RepoID), a.Branch, a.RootDir, a.BuildMethod, a.Dockerfile, a.BuildCmd, a.RunCmd, a.BeforeCmd, a.Image, a.TemplateID, a.Port, a.Web, a.HealthPath, a.AutoDeploy, a.MemoryMB, a.CPUMilli, a.Tags, a.NoIndex, max(a.Copies, 1), a.AlsoOn, a.Desired, a.CurrentID, a.CreatedBy, a.CreatedAt, a.UpdatedAt, a.ServerID, composeJSON(a), a.EnvironmentID, previewJSON(a), a.Watch, a.TagPattern, a.SleepAfter)
		if err != nil {
			return err
		}
		if a.Compose.Text != "" {
			if err := s.putCompose(ctx, tx, a.ID, a.Compose.Text); err != nil {
				return err
			}
		}
		if err := s.putEnv(ctx, tx, a.ID, env); err != nil {
			return err
		}
		return putVolumes(ctx, tx, a.ID, vols)
	})
}

// UpdateApp saves the settings a person can change. State columns (desired, current_id, asleep_at) are left alone.
func (s *Store) UpdateApp(ctx context.Context, a core.App) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE apps SET name=?, branch=?, root_dir=?, build_method=?, dockerfile=?, build_cmd=?, run_cmd=?, before_cmd=?, image=?, port=?, web=?, health_path=?, auto_deploy=?, memory_mb=?, cpu_milli=?, tags=?, noindex=?, copies=?, copies_max=?, also_on=?, watch=?, updated_at=?, compose=?, from_file=?, tag_seen=CASE WHEN tag_pattern=? THEN tag_seen ELSE '' END, tag_pattern=?, sleep_after=? WHERE id=?`,
		a.Name, a.Branch, a.RootDir, a.BuildMethod, a.Dockerfile, a.BuildCmd, a.RunCmd, a.BeforeCmd, a.Image, a.Port, a.Web, a.HealthPath, a.AutoDeploy, a.MemoryMB, a.CPUMilli, a.Tags, a.NoIndex, max(a.Copies, 1), a.CopiesMax, a.AlsoOn, a.Watch, core.Now(), composeJSON(a), a.FromFile, a.TagPattern, a.TagPattern, a.SleepAfter, a.ID)
	return err
}

// SetCopiesNow notes how many copies the load of an app needs. ok is false when its settings are no longer those of a.
func (s *Store) SetCopiesNow(ctx context.Context, a core.App, n int) (ok bool, err error) {
	r, err := s.DB.ExecContext(ctx, `UPDATE apps SET copies_now=? WHERE id=? AND copies=? AND copies_max=? AND copies_now=?`, n, a.ID, a.Copies, a.CopiesMax, a.CopiesNow)
	if err != nil {
		return false, err
	}
	changed, err := r.RowsAffected()
	return changed == 1, err
}

func composeScope(appID string) string { return "app_compose:" + appID }

// ComposeText returns the compose file of an app whose code lies in no repository.
func (s *Store) ComposeText(ctx context.Context, appID string) (string, error) {
	var sealed string
	if err := s.DB.QueryRowContext(ctx, `SELECT text_enc FROM app_compose WHERE app_id=?`, appID).Scan(&sealed); err != nil {
		return "", NotFound(err)
	}
	return s.Box.Open(composeScope(appID), sealed)
}

// SetComposeText saves it.
func (s *Store) SetComposeText(ctx context.Context, appID, text string) error {
	return s.Tx(ctx, func(tx *sql.Tx) error { return s.putCompose(ctx, tx, appID, text) })
}

func (s *Store) putCompose(ctx context.Context, tx *sql.Tx, appID, text string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO app_compose (app_id, text_enc) VALUES (?,?) ON CONFLICT (app_id) DO UPDATE SET text_enc=excluded.text_enc`, appID, s.Box.Seal(composeScope(appID), text))
	return err
}

// SetAppEnvironment puts an app into an environment, or into none.
func (s *Store) SetAppEnvironment(ctx context.Context, id, environmentID string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE apps SET environment_id=?, updated_at=? WHERE id=?`, environmentID, core.Now(), id)
	return err
}

// SetAppDesired records whether the app should be running. Either way it does not sleep any more.
func (s *Store) SetAppDesired(ctx context.Context, id, desired string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE apps SET desired=?, asleep_at=0, updated_at=? WHERE id=?`, desired, core.Now(), id)
	return err
}

// SetAppAsleep records since when an app sleeps, 0 when it was woken.
func (s *Store) SetAppAsleep(ctx context.Context, id string, at int64) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE apps SET asleep_at=? WHERE id=?`, at, id)
	return err
}

// SetAppCurrent records which deployment is live.
func (s *Store) SetAppCurrent(ctx context.Context, id, deploymentID string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE apps SET current_id=?, updated_at=? WHERE id=?`, deploymentID, core.Now(), id)
	return err
}

// DeleteApp removes the app with everything that belongs to it, including grants on it.
func (s *Store) DeleteApp(ctx context.Context, id string) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM role_grants WHERE kind='app' AND target_id=?`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM alert_rules WHERE app_id=?`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM metrics WHERE app_id=?`, id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM apps WHERE id=?`, id)
		return err
	})
}

func envScope(appID, key string) string { return "app_env:" + appID + ":" + key }

// Env returns the variables of an app with their plain values, sorted by key.
func (s *Store) Env(ctx context.Context, appID string) ([]core.EnvVar, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT e.key, e.value_enc, e.secret, e.build, e.shared, COALESCE(g.value_enc,''), COALESCE(g.secret,0)
		FROM app_env e LEFT JOIN shared_env g ON g.key = e.shared WHERE e.app_id=? ORDER BY e.key`, appID)
	return collect(rows, err, func(r scanner) (v core.EnvVar, err error) {
		var own, shared string
		var secret bool
		if err = r.Scan(&v.Key, &own, &v.Secret, &v.Build, &v.Shared, &shared, &secret); err != nil {
			return v, err
		}
		if v.Shared == "" {
			v.Value, err = s.Box.Open(envScope(appID, v.Key), own)
			return v, err
		}
		v.Secret = secret
		if shared != "" {
			v.Value, err = s.Box.Open(sharedScope(v.Shared), shared)
		}
		return v, err
	})
}

// BuildSecretsMark changes whenever the variables of an app were saved. It is made from the sealed values, which are
// different every time, so it says nothing about the secrets themselves.
func (s *Store) BuildSecretsMark(ctx context.Context, app core.App) (string, error) {
	id, rules := app.ID, ""
	if app.Preview.Of != "" { // its variables come from there
		from, _, ok, err := s.sourceOf(ctx, app)
		if err != nil {
			return "", err
		} else if ok {
			if err := s.DB.QueryRowContext(ctx, `SELECT rules_enc FROM app_previews WHERE app_id=?`, from.ID).Scan(&rules); err != nil {
				return "", err
			}
			app = from
		}
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT e.key, COALESCE(g.value_enc, e.value_enc) FROM app_env e LEFT JOIN shared_env g ON g.key = e.shared WHERE e.app_id IN (?1, ?4) AND e.build=1
		UNION ALL SELECT e.key, e.value_enc FROM group_env e WHERE e.owner IN (?2, ?3) AND e.build=1 ORDER BY 1, 2`, app.ID, app.EnvironmentID, app.ProjectID, id)
	list, err := collect(rows, err, func(r scanner) (line string, err error) {
		var key, sealed string
		err = r.Scan(&key, &sealed)
		return key + "=" + sealed, err
	})
	if err != nil || len(list) == 0 && rules == "" {
		return "", err
	}
	sum := sha256.Sum256([]byte(strings.Join(append(list, rules), "\n")))
	return hex.EncodeToString(sum[:8]), nil
}

// SetEnv replaces all variables of an app.
func (s *Store) SetEnv(ctx context.Context, appID string, env []core.EnvVar) error {
	return s.Tx(ctx, func(tx *sql.Tx) error { return s.putEnv(ctx, tx, appID, env) })
}

func (s *Store) putEnv(ctx context.Context, tx *sql.Tx, appID string, env []core.EnvVar) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM app_env WHERE app_id=?`, appID); err != nil {
		return err
	}
	for _, v := range env {
		value := v.Value
		if v.Shared != "" {
			value = "" // it is kept once, with the shared variable
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO app_env (app_id, key, value_enc, secret, build, shared) VALUES (?,?,?,?,?,?)`,
			appID, v.Key, s.Box.Seal(envScope(appID, v.Key), value), v.Secret, v.Secret && v.Build, v.Shared); err != nil {
			return err
		}
	}
	return nil
}

func sharedScope(key string) string { return "shared_env:" + key }

// SharedVar is a variable several apps can use.
type SharedVar struct {
	core.EnvVar
	UpdatedAt int64
	Source    string   // the place in the vault the value is read from, "" = it was written here
	ReadAt    int64    // when that worked the last time
	Problem   string   // why it did not work since
	Apps      []string // the IDs of the apps that use it
}

// SharedEnv returns the shared variables with their values.
func (s *Store) SharedEnv(ctx context.Context) ([]SharedVar, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT key, value_enc, secret, updated_at, source, read_at, problem FROM shared_env ORDER BY key`)
	list, err := collect(rows, err, func(r scanner) (v SharedVar, err error) {
		var sealed string
		if err = r.Scan(&v.Key, &sealed, &v.Secret, &v.UpdatedAt, &v.Source, &v.ReadAt, &v.Problem); err != nil {
			return v, err
		}
		v.Value, err = s.Box.Open(sharedScope(v.Key), sealed)
		return v, err
	})
	if err != nil {
		return nil, err
	}
	at := map[string]int{}
	for i, v := range list {
		at[v.Key] = i
	}
	rows, err = s.DB.QueryContext(ctx, `SELECT DISTINCT shared, app_id FROM app_env WHERE shared != '' ORDER BY shared, app_id`)
	uses, err := collect(rows, err, func(r scanner) (u [2]string, err error) { return u, r.Scan(&u[0], &u[1]) })
	for _, u := range uses {
		if i, ok := at[u[0]]; ok {
			list[i].Apps = append(list[i].Apps, u[1])
		}
	}
	return list, err
}

// SetSharedVar adds a shared variable or replaces its value. One with a source was just read from there.
func (s *Store) SetSharedVar(ctx context.Context, v core.EnvVar, source string) error {
	now, read := core.Now(), int64(0)
	if source != "" {
		read = now
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO shared_env (key, value_enc, secret, updated_at, source, read_at) VALUES (?,?,?,?,?,?)
		ON CONFLICT (key) DO UPDATE SET value_enc=excluded.value_enc, secret=excluded.secret, updated_at=excluded.updated_at,
		source=excluded.source, read_at=excluded.read_at, problem=''`,
		v.Key, s.Box.Seal(sharedScope(v.Key), v.Value), v.Secret, now, source, read)
	return err
}

// SetSharedRead notes how reading a variable from its source went. A person may have changed the source meanwhile; then
// that counts.
func (s *Store) SetSharedRead(ctx context.Context, old SharedVar, value, problem string) error {
	now := core.Now()
	if problem == "" {
		old.ReadAt = now
	}
	_, err := s.DB.ExecContext(ctx, `UPDATE shared_env SET read_at=?, problem=? WHERE key=? AND source=?`, old.ReadAt, problem, old.Key, old.Source)
	if err == nil && value != old.Value { // sealing the same one again would look like a change to BuildSecretsMark
		_, err = s.DB.ExecContext(ctx, `UPDATE shared_env SET value_enc=?, updated_at=? WHERE key=? AND source=?`,
			s.Box.Seal(sharedScope(old.Key), value), now, old.Key, old.Source)
	}
	return err
}

// DeleteSharedVar removes a shared variable. An app that uses it would lose the value, so the caller checks first.
func (s *Store) DeleteSharedVar(ctx context.Context, key string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM shared_env WHERE key=?`, key)
	return err
}

// Volumes returns the storage of an app.
func (s *Store) Volumes(ctx context.Context, appID string) ([]core.Volume, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT name, path FROM app_volumes WHERE app_id=? ORDER BY name`, appID)
	return collect(rows, err, func(r scanner) (v core.Volume, err error) { return v, r.Scan(&v.Name, &v.Path) })
}

// SetVolumes replaces the volume list. It never deletes stored data.
func (s *Store) SetVolumes(ctx context.Context, appID string, vols []core.Volume) error {
	return s.Tx(ctx, func(tx *sql.Tx) error { return putVolumes(ctx, tx, appID, vols) })
}

func putVolumes(ctx context.Context, tx *sql.Tx, appID string, vols []core.Volume) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM app_volumes WHERE app_id=?`, appID); err != nil {
		return err
	}
	for _, v := range vols {
		if _, err := tx.ExecContext(ctx, `INSERT INTO app_volumes (app_id, name, path) VALUES (?,?,?)`, appID, v.Name, v.Path); err != nil {
			return err
		}
	}
	return nil
}

// HostFolders returns the folders of the machine that an app has.
func (s *Store) HostFolders(ctx context.Context, appID string) ([]core.HostFolder, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT folder, path, read_only, server_id, place, disk, host FROM app_folders WHERE app_id=? ORDER BY path`, appID)
	return collect(rows, err, func(r scanner) (f core.HostFolder, err error) {
		return f, r.Scan(&f.Folder, &f.Path, &f.ReadOnly, &f.ServerID, &f.Real, &f.Disk, &f.Host)
	})
}

// SetHostFolders replaces the folders of the machine that an app has.
func (s *Store) SetHostFolders(ctx context.Context, appID string, folders []core.HostFolder) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM app_folders WHERE app_id=?`, appID); err != nil {
			return err
		}
		for _, f := range folders {
			if _, err := tx.ExecContext(ctx, `INSERT INTO app_folders (app_id, path, folder, read_only, server_id, place, disk, host) VALUES (?,?,?,?,?,?,?,?)`,
				appID, f.Path, f.Folder, f.ReadOnly, f.ServerID, f.Real, f.Disk, f.Host); err != nil {
				return err
			}
		}
		return nil
	})
}

func versionScope(deploymentID string) string { return "version_settings:" + deploymentID }

// SetVersionSettings keeps what gocker.yaml said in the code of a version, "" = there is none.
func (s *Store) SetVersionSettings(ctx context.Context, deploymentID, text string) error {
	return s.Tx(ctx, func(tx *sql.Tx) error { return s.putVersionSettings(ctx, tx, deploymentID, text) })
}

func (s *Store) putVersionSettings(ctx context.Context, tx *sql.Tx, deploymentID, text string) error {
	if text == "" {
		_, err := tx.ExecContext(ctx, `DELETE FROM version_settings WHERE deployment_id=?`, deploymentID)
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO version_settings (deployment_id, text_enc) VALUES (?,?) ON CONFLICT (deployment_id) DO UPDATE SET text_enc=excluded.text_enc`,
		deploymentID, s.Box.Seal(versionScope(deploymentID), text))
	return err
}

// VersionSettings returns it, "" when there was no such file.
func (s *Store) VersionSettings(ctx context.Context, deploymentID string) (string, error) {
	var sealed string
	err := s.DB.QueryRowContext(ctx, `SELECT text_enc FROM version_settings WHERE deployment_id=?`, deploymentID).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return s.Box.Open(versionScope(deploymentID), sealed)
}

func fileScope(appID, path string) string { return "app_file:" + appID + ":" + path }

// ConfigFiles returns the files people wrote for an app, with their content.
func (s *Store) ConfigFiles(ctx context.Context, appID string) ([]core.ConfigFile, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT path, content_enc, secret FROM app_files WHERE app_id=? ORDER BY path`, appID)
	return collect(rows, err, func(r scanner) (f core.ConfigFile, err error) {
		var sealed string
		if err = r.Scan(&f.Path, &sealed, &f.Secret); err != nil {
			return f, err
		}
		f.Content, err = s.Box.Open(fileScope(appID, f.Path), sealed)
		return f, err
	})
}

// SetConfigFiles replaces them.
func (s *Store) SetConfigFiles(ctx context.Context, appID string, files []core.ConfigFile) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM app_files WHERE app_id=?`, appID); err != nil {
			return err
		}
		for _, f := range files {
			if _, err := tx.ExecContext(ctx, `INSERT INTO app_files (app_id, path, content_enc, secret) VALUES (?,?,?,?)`,
				appID, f.Path, s.Box.Seal(fileScope(appID, f.Path), f.Content), f.Secret); err != nil {
				return err
			}
		}
		return nil
	})
}

const domainCols = `id, app_id, host, https, status, last_error, created_at, service, port, via`

func scanDomain(r scanner) (d core.Domain, err error) {
	err = r.Scan(&d.ID, &d.AppID, &d.Host, &d.HTTPS, &d.Status, &d.LastError, &d.CreatedAt, &d.Service, &d.Port, &d.Via)
	return d, err
}

// Domains returns the domains of one app, or of every app when appID is "".
func (s *Store) Domains(ctx context.Context, appID string) ([]core.Domain, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+domainCols+` FROM domains WHERE ?1 = '' OR app_id = ?1 ORDER BY created_at`, appID)
	return collect(rows, err, scanDomain)
}

// Paths returns the paths of names that lead to an app, and those of its own names that lead to others; all with "".
func (s *Store) Paths(ctx context.Context, appID string) ([]core.Domain, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT p.id, p.app_id, d.host, d.https, d.status, d.last_error, p.created_at, p.service, p.port, d.via, p.path, p.strip, d.app_id
		FROM domain_paths p JOIN domains d ON d.id = p.domain_id WHERE ?1 = '' OR p.app_id = ?1 OR d.app_id = ?1 ORDER BY p.created_at, p.id`, appID)
	return collect(rows, err, func(r scanner) (d core.Domain, err error) {
		err = r.Scan(&d.ID, &d.AppID, &d.Host, &d.HTTPS, &d.Status, &d.LastError, &d.CreatedAt, &d.Service, &d.Port, &d.Via, &d.Path, &d.Strip, &d.Of)
		return d, err
	})
}

// AddPath inserts one below the name domainID. A path that is already used gives an error IsUnique recognises.
func (s *Store) AddPath(ctx context.Context, domainID string, d core.Domain) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO domain_paths (id, domain_id, app_id, path, strip, service, port, created_at) VALUES (?,?,?,?,?,?,?,?)`,
		d.ID, domainID, d.AppID, d.Path, d.Strip, d.Service, d.Port, d.CreatedAt)
	return err
}

// DeletePath removes one. The app it leads to can do that, and the one that has the name.
func (s *Store) DeletePath(ctx context.Context, appID, id string) error {
	r, err := s.DB.ExecContext(ctx, `DELETE FROM domain_paths WHERE id=?1 AND (app_id=?2 OR domain_id IN (SELECT id FROM domains WHERE app_id=?2))`, id, appID)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 0 {
		return NotFound(sql.ErrNoRows)
	}
	return nil
}

// Openings returns the ports that lead to an app, or to every app when appID is "".
func (s *Store) Openings(ctx context.Context, appID string) ([]core.AppPort, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, app_id, port, proto, service, inside, sources, created_by, created_at FROM app_ports WHERE ?1 = '' OR app_id = ?1 ORDER BY port, proto`, appID)
	return collect(rows, err, func(r scanner) (o core.AppPort, err error) {
		var from string
		if err = r.Scan(&o.ID, &o.AppID, &o.Port, &o.Proto, &o.Service, &o.Inside, &from, &o.CreatedBy, &o.CreatedAt); err == nil {
			err = json.Unmarshal([]byte(from), &o.From)
		}
		return o, err
	})
}

// AddOpening inserts one. A port that is already used gives an error IsUnique recognises.
func (s *Store) AddOpening(ctx context.Context, o core.AppPort) error {
	from, err := json.Marshal(o.From)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO app_ports (id, app_id, port, proto, service, inside, sources, created_by, created_at) VALUES (?,?,?,?,?,?,?,?,?)`,
		o.ID, o.AppID, o.Port, o.Proto, o.Service, o.Inside, string(from), o.CreatedBy, o.CreatedAt)
	return err
}

// DeleteOpening removes one of an app.
func (s *Store) DeleteOpening(ctx context.Context, appID, id string) error {
	r, err := s.DB.ExecContext(ctx, `DELETE FROM app_ports WHERE id=? AND app_id=?`, id, appID)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 0 {
		return NotFound(sql.ErrNoRows)
	}
	return nil
}

// AddDomain inserts a domain. A host that is already used gives an error IsUnique recognises.
func (s *Store) AddDomain(ctx context.Context, d core.Domain) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO domains (`+domainCols+`) VALUES (?,?,?,?,?,?,?,?,?,?)`, d.ID, d.AppID, d.Host, d.HTTPS, d.Status, d.LastError, d.CreatedAt, d.Service, d.Port, d.Via)
	return err
}

// SetDomainStatus records the result of a DNS or certificate check.
func (s *Store) SetDomainStatus(ctx context.Context, host, status, lastError string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE domains SET status=?, last_error=? WHERE host=?`, status, lastError, host)
	return err
}

// DeleteDomain removes one domain of an app.
func (s *Store) DeleteDomain(ctx context.Context, appID, id string) error {
	r, err := s.DB.ExecContext(ctx, `DELETE FROM domains WHERE id=? AND app_id=?`, id, appID)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 0 {
		return NotFound(sql.ErrNoRows)
	}
	return nil
}

const deployCols = `id, app_id, number, status, trigger, branch, commit_sha, commit_message, commit_author, artifact, instance_id, instance_addr, error, created_by, created_at, started_at, finished_at, server_id, trial, waits_for, approved_by, in_freeze, made_for`

func scanDeployment(r scanner) (d core.Deployment, err error) {
	var errText string
	if err = r.Scan(&d.ID, &d.AppID, &d.Number, &d.Status, &d.Trigger, &d.Branch, &d.CommitSHA, &d.CommitMessage, &d.CommitAuthor, &d.Artifact, &d.InstanceID, &d.InstanceAddr, &errText, &d.CreatedBy, &d.CreatedAt, &d.StartedAt, &d.FinishedAt, &d.ServerID, &d.Trial, &d.WaitsFor, &d.ApprovedBy, &d.InFreeze, &d.MadeFor); err != nil {
		return d, err
	}
	return d, json.Unmarshal([]byte(errText), &d.Error)
}

// CreateDeployment inserts d and gives it the app's next number.
func (s *Store) CreateDeployment(ctx context.Context, d *core.Deployment) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(number),0)+1 FROM deployments WHERE app_id=?`, d.AppID).Scan(&d.Number); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO deployments (id, app_id, number, status, trigger, branch, commit_sha, commit_message, commit_author, artifact, created_by, created_at, server_id, trial, approved_by, in_freeze, made_for) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			d.ID, d.AppID, d.Number, d.Status, d.Trigger, d.Branch, d.CommitSHA, d.CommitMessage, d.CommitAuthor, d.Artifact, d.CreatedBy, d.CreatedAt, d.ServerID, d.Trial, d.ApprovedBy, d.InFreeze, d.MadeFor)
		if err != nil || d.Settings == "" {
			return err
		}
		return s.putVersionSettings(ctx, tx, d.ID, d.Settings)
	})
}

// SaveDeployment updates everything that changes while a deployment runs.
func (s *Store) SaveDeployment(ctx context.Context, d core.Deployment) error {
	raw, err := json.Marshal(d.Error)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `UPDATE deployments SET status=?, branch=?, commit_sha=?, commit_message=?, commit_author=?, artifact=?, instance_id=?, instance_addr=?, error=?, started_at=?, finished_at=?, server_id=?, waits_for=?, approved_by=?, in_freeze=?, made_for=? WHERE id=?`,
		d.Status, d.Branch, d.CommitSHA, d.CommitMessage, d.CommitAuthor, d.Artifact, d.InstanceID, d.InstanceAddr, string(raw), d.StartedAt, d.FinishedAt, d.ServerID, d.WaitsFor, d.ApprovedBy, d.InFreeze, d.MadeFor, d.ID)
	return err
}

// Deployment returns one deployment or core.ErrNotFound.
func (s *Store) Deployment(ctx context.Context, id string) (core.Deployment, error) {
	d, err := scanDeployment(s.DB.QueryRowContext(ctx, `SELECT `+deployCols+` FROM deployments WHERE id=?`, id))
	return d, NotFound(err)
}

// Deployments returns the newest deployments of an app, or of every app when appID is "".
func (s *Store) Deployments(ctx context.Context, appID string, limit int) ([]core.Deployment, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+deployCols+` FROM deployments WHERE ?1 = '' OR app_id = ?1 ORDER BY created_at DESC, number DESC LIMIT ?2`, appID, limit)
	return collect(rows, err, scanDeployment)
}

// SetCodeMark keeps the sum of the code a version is built from.
func (s *Store) SetCodeMark(ctx context.Context, deploymentID, mark string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE deployments SET code_mark=? WHERE id=?`, mark, deploymentID)
	return err
}

// StandingCodeMark returns the one of the newest version that is live, on trial or waits, "" when it is not known.
func (s *Store) StandingCodeMark(ctx context.Context, appID string) (mark string, err error) {
	err = s.DB.QueryRowContext(ctx, `SELECT code_mark FROM deployments WHERE app_id=? AND status IN ('live','trial','waiting') ORDER BY number DESC LIMIT 1`, appID).Scan(&mark)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return mark, err
}

// Served tells whether an app had this commit already, or did without it on purpose.
func (s *Store) Served(ctx context.Context, appID, sha string) (yes bool, err error) {
	err = s.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deployments WHERE app_id=? AND commit_sha=? AND status IN ('live','trial','waiting','replaced','skipped'))`, appID, sha).Scan(&yes)
	return yes, err
}
