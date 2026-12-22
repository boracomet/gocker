-- Gocker schema, version 1. Times are unix milliseconds. Columns ending in _enc are sealed by internal/secret.

CREATE TABLE settings (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL            -- JSON; secret settings hold a sealed string
) STRICT;

CREATE TABLE roles (
  id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE COLLATE NOCASE, description TEXT NOT NULL DEFAULT '',
  builtin INTEGER NOT NULL DEFAULT 0, caps TEXT NOT NULL DEFAULT '[]', created_at INTEGER NOT NULL
) STRICT;
CREATE TABLE role_grants (
  role_id TEXT NOT NULL REFERENCES roles(id) ON DELETE CASCADE,
  kind TEXT NOT NULL CHECK (kind IN ('app','repo')), target_id TEXT NOT NULL,
  level INTEGER NOT NULL CHECK (level BETWEEN 1 AND 3),
  PRIMARY KEY (role_id, kind, target_id)
) STRICT;

CREATE TABLE users (
  id TEXT PRIMARY KEY, email TEXT NOT NULL UNIQUE COLLATE NOCASE, name TEXT NOT NULL,
  password_hash TEXT NOT NULL, role_id TEXT NOT NULL REFERENCES roles(id), locale TEXT NOT NULL DEFAULT 'en',
  totp_enc TEXT NOT NULL DEFAULT '', totp_on INTEGER NOT NULL DEFAULT 0, totp_last_step INTEGER NOT NULL DEFAULT 0,
  disabled INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL,
  last_login_at INTEGER NOT NULL DEFAULT 0, password_changed_at INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE TABLE recovery_codes (
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE, code_hash TEXT NOT NULL,
  used_at INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (user_id, code_hash)
) STRICT;
CREATE TABLE sessions (
  id_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at INTEGER NOT NULL, last_seen_at INTEGER NOT NULL, expires_at INTEGER NOT NULL,
  ip TEXT NOT NULL, user_agent TEXT NOT NULL, confirmed_at INTEGER NOT NULL DEFAULT 0  -- last time the password was typed
) STRICT;
CREATE INDEX sessions_user ON sessions(user_id);
CREATE TABLE api_tokens (
  id TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE, name TEXT NOT NULL,
  token_hash TEXT NOT NULL UNIQUE, read_only INTEGER NOT NULL DEFAULT 1, created_at INTEGER NOT NULL,
  last_used_at INTEGER NOT NULL DEFAULT 0, expires_at INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE TABLE invites (
  id TEXT PRIMARY KEY, email TEXT NOT NULL COLLATE NOCASE, role_id TEXT NOT NULL REFERENCES roles(id) ON DELETE CASCADE,
  token_hash TEXT NOT NULL UNIQUE, invited_by TEXT NOT NULL, created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL, accepted_at INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE TABLE password_resets (
  token_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  expires_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE TABLE audit_log (
  id INTEGER PRIMARY KEY, at INTEGER NOT NULL, user_id TEXT NOT NULL, user_email TEXT NOT NULL, ip TEXT NOT NULL,
  action TEXT NOT NULL, target_kind TEXT NOT NULL, target_id TEXT NOT NULL, detail TEXT NOT NULL DEFAULT '{}'
) STRICT;
CREATE INDEX audit_at ON audit_log(at);

CREATE TABLE git_accounts (
  id TEXT PRIMARY KEY, provider TEXT NOT NULL, name TEXT NOT NULL, login TEXT NOT NULL DEFAULT '',
  token_enc TEXT NOT NULL, created_at INTEGER NOT NULL, last_ok_at INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE TABLE repos (
  id TEXT PRIMARY KEY, account_id TEXT REFERENCES git_accounts(id) ON DELETE SET NULL, provider TEXT NOT NULL,
  full_name TEXT NOT NULL, clone_url TEXT NOT NULL UNIQUE COLLATE NOCASE, default_branch TEXT NOT NULL,
  private INTEGER NOT NULL DEFAULT 0, poll_seconds INTEGER NOT NULL DEFAULT 60,
  remote_id TEXT NOT NULL DEFAULT '', -- the Git host's own number: a name can be given to another repository, this cannot
  webhook_on INTEGER NOT NULL DEFAULT 0, webhook_remote_id TEXT NOT NULL DEFAULT '', webhook_secret_enc TEXT NOT NULL DEFAULT '',
  webhook_url TEXT NOT NULL DEFAULT '', -- the address the Git host was told
  last_checked_at INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL
) STRICT;
CREATE TABLE repo_heads (          -- newest commit seen per branch, so a push deploys once
  repo_id TEXT NOT NULL REFERENCES repos(id) ON DELETE CASCADE, branch TEXT NOT NULL, sha TEXT NOT NULL,
  seen_at INTEGER NOT NULL, PRIMARY KEY (repo_id, branch)
) STRICT;

CREATE TABLE apps (
  id TEXT PRIMARY KEY, slug TEXT NOT NULL UNIQUE, name TEXT NOT NULL, source TEXT NOT NULL, driver TEXT NOT NULL,
  repo_id TEXT REFERENCES repos(id) ON DELETE RESTRICT, branch TEXT NOT NULL DEFAULT '', root_dir TEXT NOT NULL DEFAULT '',
  build_method TEXT NOT NULL DEFAULT '', dockerfile TEXT NOT NULL DEFAULT '', build_cmd TEXT NOT NULL DEFAULT '', run_cmd TEXT NOT NULL DEFAULT '',
  image TEXT NOT NULL DEFAULT '', template_id TEXT NOT NULL DEFAULT '', port INTEGER NOT NULL DEFAULT 0, web INTEGER NOT NULL DEFAULT 1,
  health_path TEXT NOT NULL DEFAULT '', auto_deploy INTEGER NOT NULL DEFAULT 1, memory_mb INTEGER NOT NULL DEFAULT 0, cpu_milli INTEGER NOT NULL DEFAULT 0,
  desired TEXT NOT NULL DEFAULT 'running', current_id TEXT NOT NULL DEFAULT '', created_by TEXT NOT NULL,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
) STRICT;
CREATE INDEX apps_repo ON apps(repo_id);
CREATE TABLE app_env (
  app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE, key TEXT NOT NULL, value_enc TEXT NOT NULL,
  secret INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (app_id, key)
) STRICT;
CREATE TABLE app_volumes (
  app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE, name TEXT NOT NULL, path TEXT NOT NULL,
  PRIMARY KEY (app_id, name), UNIQUE (app_id, path)
) STRICT;
CREATE TABLE domains (
  id TEXT PRIMARY KEY, app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE, host TEXT NOT NULL UNIQUE COLLATE NOCASE,
  https INTEGER NOT NULL DEFAULT 1, status TEXT NOT NULL DEFAULT 'pending', last_error TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL
) STRICT;
CREATE INDEX domains_app ON domains(app_id);
CREATE TABLE deployments (
  id TEXT PRIMARY KEY, app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE, number INTEGER NOT NULL,
  status TEXT NOT NULL, trigger TEXT NOT NULL, branch TEXT NOT NULL DEFAULT '', commit_sha TEXT NOT NULL DEFAULT '',
  commit_message TEXT NOT NULL DEFAULT '', commit_author TEXT NOT NULL DEFAULT '', artifact TEXT NOT NULL DEFAULT '',
  instance_id TEXT NOT NULL DEFAULT '', instance_addr TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '{}',
  created_by TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, started_at INTEGER NOT NULL DEFAULT 0, finished_at INTEGER NOT NULL DEFAULT 0,
  UNIQUE (app_id, number)
) STRICT;
CREATE INDEX deployments_created ON deployments(created_at);

CREATE TABLE metrics (             -- app_id '' is the machine itself
  app_id TEXT NOT NULL, res INTEGER NOT NULL, at INTEGER NOT NULL,   -- res: seconds per row (60 or 900)
  cpu REAL NOT NULL, mem INTEGER NOT NULL, disk INTEGER NOT NULL DEFAULT 0, net_rx INTEGER NOT NULL DEFAULT 0, net_tx INTEGER NOT NULL DEFAULT 0, load1 REAL NOT NULL DEFAULT 0,
  PRIMARY KEY (app_id, res, at)
) STRICT, WITHOUT ROWID;
CREATE TABLE alert_rules (
  id TEXT PRIMARY KEY, metric TEXT NOT NULL, threshold REAL NOT NULL, for_seconds INTEGER NOT NULL,
  app_id TEXT NOT NULL DEFAULT '', enabled INTEGER NOT NULL DEFAULT 1, created_at INTEGER NOT NULL
) STRICT;
CREATE TABLE alert_events (
  id INTEGER PRIMARY KEY, rule_id TEXT NOT NULL REFERENCES alert_rules(id) ON DELETE CASCADE,
  value REAL NOT NULL, started_at INTEGER NOT NULL, resolved_at INTEGER NOT NULL DEFAULT 0
) STRICT;

CREATE TABLE channels (            -- where notifications go
  id TEXT PRIMARY KEY, kind TEXT NOT NULL, name TEXT NOT NULL, config_enc TEXT NOT NULL,
  events TEXT NOT NULL DEFAULT '[]', enabled INTEGER NOT NULL DEFAULT 1, last_error TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL
) STRICT;
CREATE TABLE outbox (              -- mails waiting, sent or failed
  id TEXT PRIMARY KEY, to_addr TEXT NOT NULL, subject TEXT NOT NULL, body_enc TEXT NOT NULL, status TEXT NOT NULL,
  attempts INTEGER NOT NULL DEFAULT 0, next_at INTEGER NOT NULL, last_error TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, sent_at INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE INDEX outbox_next ON outbox(status, next_at);

CREATE TABLE tunnel_peers (        -- devices allowed into the private network; their private keys are never stored
  id TEXT PRIMARY KEY, name TEXT NOT NULL, public_key TEXT NOT NULL UNIQUE, preshared_enc TEXT NOT NULL,
  address TEXT NOT NULL UNIQUE, created_by TEXT NOT NULL, created_at INTEGER NOT NULL
) STRICT;
CREATE TABLE backups (
  id TEXT PRIMARY KEY, kind TEXT NOT NULL, app_id TEXT NOT NULL DEFAULT '', file TEXT NOT NULL, size INTEGER NOT NULL DEFAULT 0,
  sha256 TEXT NOT NULL DEFAULT '', status TEXT NOT NULL, error TEXT NOT NULL DEFAULT '', created_by TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, finished_at INTEGER NOT NULL DEFAULT 0
) STRICT;

CREATE TABLE scans (               -- the newest security scan of each app's code
  app_id TEXT PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
  status TEXT NOT NULL CHECK (status IN ('running','done','failed')), commit_sha TEXT NOT NULL DEFAULT '',
  online INTEGER NOT NULL DEFAULT 0, started_at INTEGER NOT NULL, finished_at INTEGER NOT NULL DEFAULT 0,
  error TEXT NOT NULL DEFAULT '', report TEXT NOT NULL DEFAULT ''   -- JSON; findings never contain the secret itself
) STRICT;
CREATE TABLE scan_ignored (
  app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE, finding_key TEXT NOT NULL, PRIMARY KEY (app_id, finding_key)
) STRICT;
