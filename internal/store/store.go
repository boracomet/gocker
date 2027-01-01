// Package store opens the database, a SQLite file or PostgreSQL, and holds the queries that several modules share.
// A module that is the only user of a table keeps its own SQL.
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/secret"
)

//go:embed schema.sql
var schema string

// passkeys came with 0.3: a fingerprint or a security key as the second step.
const passkeys = `
CREATE TABLE passkeys (
  id TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  credential_id TEXT NOT NULL UNIQUE, public_key BLOB NOT NULL, sign_count INTEGER NOT NULL DEFAULT 0,
  host TEXT NOT NULL, -- the name of the panel it works under
  name TEXT NOT NULL, created_at INTEGER NOT NULL, last_used_at INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE INDEX passkeys_user ON passkeys(user_id);`

// githubApps came with 0.3: GitHub accounts that were approved on GitHub. token_enc then holds the key of the app.
const githubApps = `
ALTER TABLE git_accounts ADD COLUMN app_id TEXT NOT NULL DEFAULT '';
ALTER TABLE git_accounts ADD COLUMN app_slug TEXT NOT NULL DEFAULT '';
ALTER TABLE git_accounts ADD COLUMN installation_id TEXT NOT NULL DEFAULT '';
ALTER TABLE git_accounts ADD COLUMN manage_url TEXT NOT NULL DEFAULT '';`

// version03 is what came with 0.3.
const version03 = `
CREATE TABLE servers ( -- other machines this panel runs apps on, reached over SSH
  id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE COLLATE NOCASE, host TEXT NOT NULL, port INTEGER NOT NULL, username TEXT NOT NULL,
  host_key TEXT NOT NULL, direct INTEGER NOT NULL DEFAULT 1, addrs TEXT NOT NULL DEFAULT '[]', created_at INTEGER NOT NULL
) STRICT;
ALTER TABLE git_accounts ADD COLUMN base_url TEXT NOT NULL DEFAULT ''; -- of a Git server that is not github.com
ALTER TABLE repos ADD COLUMN public_key TEXT NOT NULL DEFAULT ''; -- of a repository with an SSH address
ALTER TABLE repos ADD COLUMN key_enc TEXT NOT NULL DEFAULT '';
ALTER TABLE repos ADD COLUMN host_key TEXT NOT NULL DEFAULT ''; -- the server as it was seen the first time, '' = not checked yet
ALTER TABLE apps ADD COLUMN server_id TEXT NOT NULL DEFAULT ''; -- '' = this machine
ALTER TABLE deployments ADD COLUMN server_id TEXT NOT NULL DEFAULT '';
ALTER TABLE apps ADD COLUMN compose TEXT NOT NULL DEFAULT '{}'; -- of an app of several containers, core.Compose as JSON
CREATE TABLE app_compose ( -- compose files that no repository holds; they can hold passwords
  app_id TEXT PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE, text_enc TEXT NOT NULL
) STRICT;
ALTER TABLE domains ADD COLUMN service TEXT NOT NULL DEFAULT ''; -- of such an app, '' = the one that answers the visitors
ALTER TABLE domains ADD COLUMN port INTEGER NOT NULL DEFAULT 0;
ALTER TABLE domains ADD COLUMN via TEXT NOT NULL DEFAULT ''; -- 'record' = a DNS record we made, 'tunnel' = the permanent tunnel
CREATE TABLE left_behind ( -- data of an app that stayed on a machine when the app moved away
  app_id TEXT NOT NULL, server_id TEXT NOT NULL, at INTEGER NOT NULL, PRIMARY KEY (app_id, server_id)
) STRICT;
CREATE TABLE remote_copies ( -- backups in a storage somewhere else; a row outlives the file on this machine
  id TEXT PRIMARY KEY, -- of the backup
  kind TEXT NOT NULL, app_id TEXT NOT NULL DEFAULT '', app_name TEXT NOT NULL DEFAULT '', file TEXT NOT NULL,
  size INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL, error TEXT NOT NULL DEFAULT '',
  attempts INTEGER NOT NULL DEFAULT 0, next_at INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL,
  auto INTEGER NOT NULL DEFAULT 0 -- made by the schedule
) STRICT;
CREATE TABLE registries ( -- where private images come from
  id TEXT PRIMARY KEY, host TEXT NOT NULL UNIQUE, username TEXT NOT NULL, secret_enc TEXT NOT NULL, created_at INTEGER NOT NULL
) STRICT;
CREATE TABLE redirects ( -- names that lead to another address
  id TEXT PRIMARY KEY, host TEXT NOT NULL UNIQUE COLLATE NOCASE, target TEXT NOT NULL, https INTEGER NOT NULL DEFAULT 1,
  keep_path INTEGER NOT NULL DEFAULT 1, permanent INTEGER NOT NULL DEFAULT 1, created_at INTEGER NOT NULL
) STRICT;
CREATE TABLE traffic ( -- what visitors asked of an app within a few minutes
  app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE, at INTEGER NOT NULL,
  requests INTEGER NOT NULL, refused INTEGER NOT NULL, failed INTEGER NOT NULL, bytes INTEGER NOT NULL, times TEXT NOT NULL,
  PRIMARY KEY (app_id, at)
) STRICT;
CREATE INDEX traffic_at ON traffic(at);
CREATE TABLE checks ( -- addresses that are asked again and again
  id TEXT PRIMARY KEY, name TEXT NOT NULL, url TEXT NOT NULL, method TEXT NOT NULL, every INTEGER NOT NULL, timeout INTEGER NOT NULL,
  expect INTEGER NOT NULL DEFAULT 0, keyword TEXT NOT NULL DEFAULT '', fails INTEGER NOT NULL, enabled INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'new', since INTEGER NOT NULL DEFAULT 0, failed INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '',
  last_at INTEGER NOT NULL DEFAULT 0, last_ms INTEGER NOT NULL DEFAULT 0, cert_until INTEGER NOT NULL DEFAULT 0, cert_told INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
) STRICT;
CREATE TABLE check_history (
  check_id TEXT NOT NULL REFERENCES checks(id) ON DELETE CASCADE, at INTEGER NOT NULL,
  total INTEGER NOT NULL, bad INTEGER NOT NULL, ms INTEGER NOT NULL, PRIMARY KEY (check_id, at)
) STRICT;
CREATE TABLE check_incidents (
  id TEXT PRIMARY KEY, check_id TEXT NOT NULL REFERENCES checks(id) ON DELETE CASCADE,
  started_at INTEGER NOT NULL, ended_at INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE TABLE log_targets ( -- where the logs of apps are sent to
  id TEXT PRIMARY KEY, name TEXT NOT NULL, kind TEXT NOT NULL, address TEXT NOT NULL, secret_enc TEXT NOT NULL DEFAULT '',
  apps TEXT NOT NULL DEFAULT '[]', enabled INTEGER NOT NULL DEFAULT 1, created_at INTEGER NOT NULL -- no apps = all of them
) STRICT;` + version03More

// version03More came with 0.3 too. It has its own block because it was written beside the one above.
const version03More = `
ALTER TABLE app_env ADD COLUMN build INTEGER NOT NULL DEFAULT 0; -- a secret the build needs too
CREATE TABLE app_tasks (
  id TEXT PRIMARY KEY, app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE, name TEXT NOT NULL,
  command_enc TEXT NOT NULL, schedule TEXT NOT NULL, timeout INTEGER NOT NULL, enabled INTEGER NOT NULL, created_at INTEGER NOT NULL
) STRICT;
CREATE INDEX app_tasks_app ON app_tasks(app_id);
CREATE TABLE task_runs (
  id TEXT PRIMARY KEY, task_id TEXT NOT NULL REFERENCES app_tasks(id) ON DELETE CASCADE, status TEXT NOT NULL,
  by_hand INTEGER NOT NULL DEFAULT 0, code INTEGER NOT NULL DEFAULT 0, problem TEXT NOT NULL DEFAULT '', output TEXT NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL, ended_at INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE INDEX task_runs_task ON task_runs(task_id, started_at);
CREATE TABLE user_identities ( -- who somebody is at the sign-in provider
  issuer TEXT NOT NULL, subject TEXT NOT NULL, user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  email TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, last_used_at INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (issuer, subject), UNIQUE (user_id, issuer)
) STRICT;
CREATE TABLE shared_env ( -- variables that several apps use
  key TEXT PRIMARY KEY, value_enc TEXT NOT NULL, secret INTEGER NOT NULL, updated_at INTEGER NOT NULL
) STRICT;
ALTER TABLE app_env ADD COLUMN shared TEXT NOT NULL DEFAULT ''; -- the key in shared_env the value comes from
ALTER TABLE apps ADD COLUMN tags TEXT NOT NULL DEFAULT ''; -- with commas between them
ALTER TABLE apps ADD COLUMN noindex INTEGER NOT NULL DEFAULT 0;
ALTER TABLE apps ADD COLUMN copies INTEGER NOT NULL DEFAULT 1; -- how many times the app runs
ALTER TABLE metrics ADD COLUMN disk_read INTEGER NOT NULL DEFAULT 0;
ALTER TABLE metrics ADD COLUMN disk_write INTEGER NOT NULL DEFAULT 0;
CREATE TABLE traffic_versions ( -- the same as traffic for each of two versions, while they run side by side
  deployment_id TEXT NOT NULL REFERENCES deployments(id) ON DELETE CASCADE, at INTEGER NOT NULL,
  requests INTEGER NOT NULL, refused INTEGER NOT NULL, failed INTEGER NOT NULL, bytes INTEGER NOT NULL, times TEXT NOT NULL,
  PRIMARY KEY (deployment_id, at)
) STRICT;
CREATE INDEX traffic_versions_at ON traffic_versions(at);
ALTER TABLE deployments ADD COLUMN trial INTEGER NOT NULL DEFAULT 0;
CREATE TABLE app_trials ( -- the version of an app that runs beside the live one, and who gets it
  app_id TEXT PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE, deployment_id TEXT NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
  key_enc TEXT NOT NULL, percent INTEGER NOT NULL DEFAULT 0, sources TEXT NOT NULL DEFAULT '', started_at INTEGER NOT NULL
) STRICT;`

// TwoFactorOn is true in SQL for a row of "users u" whose person needs a second step to sign in.
const TwoFactorOn = `(u.totp_on = 1 OR EXISTS (SELECT 1 FROM passkeys k WHERE k.user_id = u.id))`

// protection came with 0.3 as well, as a step of its own: panels built from the code before it already had the others.
const protection = `
ALTER TABLE api_tokens ADD COLUMN full_rights INTEGER NOT NULL DEFAULT 0; -- also what needs the password in the panel
CREATE TABLE shield_bans ( -- addresses that get no answer; kept for a week after the end, so that the next one lasts longer
  address TEXT PRIMARY KEY, country TEXT NOT NULL DEFAULT '', reason TEXT NOT NULL, app_id TEXT NOT NULL DEFAULT '',
  since INTEGER NOT NULL, until INTEGER NOT NULL DEFAULT 0, times INTEGER NOT NULL DEFAULT 1, note TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE TABLE shield_attacks (
  id TEXT PRIMARY KEY, app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE, started_at INTEGER NOT NULL, ended_at INTEGER NOT NULL DEFAULT 0,
  peak INTEGER NOT NULL DEFAULT 0, asked INTEGER NOT NULL DEFAULT 0, passed INTEGER NOT NULL DEFAULT 0, verdict TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE TABLE shield_counts ( -- requests that were stopped, per hour
  at INTEGER NOT NULL, what TEXT NOT NULL, n INTEGER NOT NULL, PRIMARY KEY (at, what)
) STRICT;`

// version03Last is the rest of 0.3, a step of its own for the same reason.
const version03Last = `
ALTER TABLE shared_env ADD COLUMN source TEXT NOT NULL DEFAULT ''; -- the place in the vault it is read from, '' = written here
ALTER TABLE shared_env ADD COLUMN read_at INTEGER NOT NULL DEFAULT 0; -- when that worked the last time
ALTER TABLE shared_env ADD COLUMN problem TEXT NOT NULL DEFAULT ''; -- why it did not work since
ALTER TABLE apps ADD COLUMN also_on TEXT NOT NULL DEFAULT ''; -- more machines where it runs, with commas between them
ALTER TABLE apps ADD COLUMN before_cmd TEXT NOT NULL DEFAULT ''; -- runs once in a new version before it starts
ALTER TABLE api_tokens ADD COLUMN apps TEXT NOT NULL DEFAULT ''; -- the only apps it is for, as JSON; '' = everything its person may do
ALTER TABLE api_tokens ADD COLUMN level INTEGER NOT NULL DEFAULT 0; -- and the most it may do with them
ALTER TABLE log_targets ADD COLUMN audit INTEGER NOT NULL DEFAULT 0; -- gets the activity list too
ALTER TABLE log_targets ADD COLUMN audit_seen INTEGER NOT NULL DEFAULT 0; -- the last entry that arrived there
CREATE TABLE uploads ( -- code that people sent themselves; the files are in the folder uploads
  id TEXT PRIMARY KEY, app_id TEXT REFERENCES apps(id) ON DELETE CASCADE, -- none until an app uses it
  name TEXT NOT NULL, size INTEGER NOT NULL, files INTEGER NOT NULL, created_by TEXT NOT NULL, created_at INTEGER NOT NULL
) STRICT;
CREATE INDEX uploads_app ON uploads(app_id);
ALTER TABLE apps ADD COLUMN from_file TEXT NOT NULL DEFAULT ''; -- the settings that gocker.yaml decides, with the values from the panel
CREATE TABLE version_settings ( -- what gocker.yaml said in the code of a version
  deployment_id TEXT PRIMARY KEY REFERENCES deployments(id) ON DELETE CASCADE, text_enc TEXT NOT NULL
) STRICT;
CREATE TABLE app_files ( -- files that people wrote in the panel for an app
  app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE, path TEXT NOT NULL, content_enc TEXT NOT NULL, secret INTEGER NOT NULL,
  PRIMARY KEY (app_id, path)
) STRICT;
CREATE TABLE app_guards ( -- who may open an app; no row = everybody
  app_id TEXT PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE, lock_enc TEXT NOT NULL DEFAULT '', -- core.Lock as JSON, '' = no password
  sources TEXT NOT NULL DEFAULT '', both_needed INTEGER NOT NULL DEFAULT 0, blocked TEXT NOT NULL DEFAULT '',
  open_pages TEXT NOT NULL DEFAULT '', per_minute INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE TABLE app_notices ( -- maintenance pages in the owner's own words
  app_id TEXT PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE, active INTEGER NOT NULL DEFAULT 0,
  title TEXT NOT NULL DEFAULT '', body TEXT NOT NULL DEFAULT '', sources TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE TABLE app_releases ( -- who lets new versions go live, and when none does; no row = at once
  app_id TEXT PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE, rules TEXT NOT NULL -- core.Release as JSON
) STRICT;
ALTER TABLE deployments ADD COLUMN waits_for TEXT NOT NULL DEFAULT ''; -- of a version that is ready but not live yet
ALTER TABLE deployments ADD COLUMN approved_by TEXT NOT NULL DEFAULT '';
ALTER TABLE deployments ADD COLUMN in_freeze INTEGER NOT NULL DEFAULT 0; -- it may go live although no version does right now
CREATE INDEX deployments_waiting ON deployments(app_id) WHERE status='waiting';
CREATE TABLE projects ( -- apps that belong together
  id TEXT PRIMARY KEY, name TEXT NOT NULL, created_at INTEGER NOT NULL
) STRICT;
CREATE TABLE environments ( -- the places where the apps of a project run, such as the live one and one for tests
  id TEXT PRIMARY KEY, project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE, name TEXT NOT NULL, position INTEGER NOT NULL
) STRICT;
CREATE INDEX environments_project ON environments(project_id);
ALTER TABLE apps ADD COLUMN environment_id TEXT NOT NULL DEFAULT ''; -- '' = in no project
CREATE TABLE new_grants (
  role_id TEXT NOT NULL REFERENCES roles(id) ON DELETE CASCADE,
  kind TEXT NOT NULL CHECK (kind IN ('app','repo','project','environment')), target_id TEXT NOT NULL,
  level INTEGER NOT NULL CHECK (level BETWEEN 1 AND 3),
  PRIMARY KEY (role_id, kind, target_id)
) STRICT;
INSERT INTO new_grants (role_id, kind, target_id, level) SELECT role_id, kind, target_id, level FROM role_grants;
DROP TABLE role_grants;
ALTER TABLE new_grants RENAME TO role_grants;
CREATE TABLE group_env ( -- variables that every app in a project or an environment gets
  owner TEXT NOT NULL, key TEXT NOT NULL, value_enc TEXT NOT NULL, secret INTEGER NOT NULL, build INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (owner, key)
) STRICT;
ALTER TABLE apps ADD COLUMN preview TEXT NOT NULL DEFAULT ''; -- of a copy for a change request: core.Preview as JSON
CREATE TABLE app_previews ( -- apps that get a copy for every open change request
  app_id TEXT PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE, rules_enc TEXT NOT NULL -- core.PreviewRules as JSON
) STRICT;`

const version04 = `
ALTER TABLE app_tasks ADD COLUMN service TEXT NOT NULL DEFAULT ''; -- of a project of several containers, '' = the one that answers the visitors`

// version05 came with 0.4.
const version05 = `
CREATE TABLE rent_accounts ( -- accounts at companies that rent out servers
  id TEXT PRIMARY KEY, company TEXT NOT NULL, name TEXT NOT NULL UNIQUE COLLATE NOCASE, key_enc TEXT NOT NULL,
  zones TEXT NOT NULL DEFAULT '[]', zones_at INTEGER NOT NULL DEFAULT 0, -- the domains it looks after, as a list of names, and when we last asked
  everyone INTEGER NOT NULL DEFAULT 0, -- 1: whoever manages an app may use these domains for it
  created_by TEXT NOT NULL, created_at INTEGER NOT NULL
) STRICT;
CREATE TABLE rent_records ( -- DNS records we made there. Only these are ever changed or deleted without asking
  id TEXT PRIMARY KEY, account_id TEXT NOT NULL REFERENCES rent_accounts(id) ON DELETE CASCADE, zone TEXT NOT NULL,
  name TEXT NOT NULL, type TEXT NOT NULL, value TEXT NOT NULL, created_at INTEGER NOT NULL,
  UNIQUE (account_id, zone, name, type, value)
) STRICT;
CREATE TABLE rent_orders ( -- servers opened there. A row is written before the company hears of it and stays until the server is gone
  id TEXT PRIMARY KEY, account_id TEXT NOT NULL REFERENCES rent_accounts(id), mark TEXT NOT NULL UNIQUE, -- the mark is on the server at the company
  name TEXT NOT NULL, offer TEXT NOT NULL, -- what the person saw and agreed to, with the price, as JSON
  direct INTEGER NOT NULL, state TEXT NOT NULL, problem TEXT NOT NULL DEFAULT '', -- why it stopped, core.Text as JSON
  remote_id TEXT NOT NULL DEFAULT '', address TEXT NOT NULL DEFAULT '', port INTEGER NOT NULL DEFAULT 22,
  server_id TEXT NOT NULL, -- its ID in servers, chosen with the order
  secret_enc TEXT NOT NULL DEFAULT '', host_key TEXT NOT NULL DEFAULT '', -- how the server proves itself the first time, and how it is known since
  created_by TEXT NOT NULL, created_at INTEGER NOT NULL, changed_at INTEGER NOT NULL
) STRICT;
ALTER TABLE app_tasks ADD COLUMN next_at INTEGER NOT NULL DEFAULT 0; -- when it was to run next, so that a restart does not swallow it
CREATE TABLE messages ( -- the last things Gocker had to tell, also those nobody was told
  id TEXT PRIMARY KEY, at INTEGER NOT NULL, event_enc TEXT NOT NULL,
  channels INTEGER NOT NULL -- how many wanted to hear it
) STRICT;
CREATE TABLE message_waits ( -- channels that did not get a message yet, or never did
  message_id TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE, channel_id TEXT NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
  lost INTEGER NOT NULL DEFAULT 0, -- 1: given up
  PRIMARY KEY (message_id, channel_id)
) STRICT;
DELETE FROM settings WHERE key = 'notify.pending'; -- message_waits took its place
ALTER TABLE remote_copies ADD COLUMN tried TEXT NOT NULL DEFAULT ''; -- how it went when the copy was last read from there, as JSON
ALTER TABLE alert_events ADD COLUMN server_id TEXT NOT NULL DEFAULT ''; -- the machine it was about, '' = this one or an app
ALTER TABLE tunnel_peers ADD COLUMN servers INTEGER NOT NULL DEFAULT 0; -- may use the doors
ALTER TABLE tunnel_peers ADD COLUMN knows TEXT NOT NULL DEFAULT ''; -- where its file leads besides the panel: '', or 'doors' and servers with a tunnel of their own
CREATE TABLE tunnel_places ( -- the address of a machine inside the tunnel
  server_id TEXT PRIMARY KEY, place INTEGER NOT NULL UNIQUE -- '' = the panel's machine
) STRICT;
CREATE TABLE tunnel_doors ( -- openings to other machines. The place says at which address people see one and never changes, server_id where it leads
  id TEXT PRIMARY KEY, place INTEGER NOT NULL, port INTEGER NOT NULL, server_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('ssh','port','app')), app_id TEXT REFERENCES apps(id) ON DELETE CASCADE, name TEXT NOT NULL,
  host TEXT NOT NULL DEFAULT '', target INTEGER NOT NULL DEFAULT 0, web INTEGER NOT NULL DEFAULT 0,
  created_by TEXT NOT NULL, created_at INTEGER NOT NULL,
  UNIQUE (place, port)
) STRICT;
ALTER TABLE deployments ADD COLUMN again INTEGER NOT NULL DEFAULT 0; -- it was tried once more by itself
CREATE TABLE names_due ( -- names whose DNS record still has to follow: to where the app is now, or away when nobody uses the name
  host TEXT PRIMARY KEY,
  turn INTEGER NOT NULL DEFAULT 1 -- higher each time it is noted anew
) STRICT;
ALTER TABLE left_behind ADD COLUMN driver TEXT NOT NULL DEFAULT 'docker'; -- what ran the app there, once the app itself is deleted
ALTER TABLE left_behind ADD COLUMN drop_data INTEGER NOT NULL DEFAULT 0; -- the app was deleted with its data
CREATE TABLE tunnel_own ( -- servers with a tunnel of their own beside the doors
  server_id TEXT PRIMARY KEY, endpoint TEXT NOT NULL, port INTEGER NOT NULL,
  public_key TEXT NOT NULL DEFAULT '', applied TEXT NOT NULL DEFAULT '' -- the key is made there; applied tells which settings it has
) STRICT;
ALTER TABLE rent_accounts ADD COLUMN servers INTEGER NOT NULL DEFAULT 1; -- 0: its key could not open any when it was last tried
ALTER TABLE apps ADD COLUMN watch TEXT NOT NULL DEFAULT ''; -- what else in the repository the app is built from, with commas between
ALTER TABLE deployments ADD COLUMN code_mark TEXT NOT NULL DEFAULT ''; -- the sum of the code it was built from, '' = not known
CREATE TABLE app_images ( -- what registries said about the images of apps. A row for another image than the app has now does not count
  app_id TEXT PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE, image TEXT NOT NULL,
  next_at INTEGER NOT NULL, answered_at INTEGER NOT NULL, -- when to ask again, and when we last got an answer
  newer_than TEXT NOT NULL, -- the version that runs something older, '' = none
  done TEXT NOT NULL, told INTEGER NOT NULL -- the digest that was dealt with, and whether people know that a newer one is there
) STRICT;
UPDATE apps SET auto_deploy = 0 WHERE source IN ('image','template'); -- it had no meaning for them before
ALTER TABLE repos ADD COLUMN marks INTEGER NOT NULL DEFAULT 0; -- 1: its Git server hears how every version went
ALTER TABLE repos ADD COLUMN marks_error TEXT NOT NULL DEFAULT ''; -- why it did not take that, core.Text as JSON
CREATE TABLE commit_marks ( -- what a Git server has not heard yet about a commit. Only the newest word under each name counts
  repo_id TEXT NOT NULL REFERENCES repos(id) ON DELETE CASCADE, sha TEXT NOT NULL, name TEXT NOT NULL,
  state TEXT NOT NULL, note TEXT NOT NULL, url TEXT NOT NULL, at INTEGER NOT NULL,
  turn INTEGER NOT NULL DEFAULT 1, -- higher with each newer word
  tries INTEGER NOT NULL DEFAULT 0, next_at INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (repo_id, sha, name)
) STRICT;
ALTER TABLE apps ADD COLUMN tag_pattern TEXT NOT NULL DEFAULT ''; -- it follows new tags that look like this, '' = its branch
ALTER TABLE apps ADD COLUMN tag_seen TEXT NOT NULL DEFAULT ''; -- the newest one we know, as commit and name; '-' = there was none, '' = nobody looked
ALTER TABLE deployments ADD COLUMN made_for TEXT NOT NULL DEFAULT ''; -- the app that a version was built for, '' = its own
CREATE TABLE certificates ( -- that people brought along for their names
  id TEXT PRIMARY KEY, names TEXT NOT NULL, -- a list, in order
  chain TEXT NOT NULL, key_enc TEXT NOT NULL,
  told INTEGER NOT NULL DEFAULT 0, -- what people heard about its end: 1 soon, 2 in the last week, 3 it has ended
  created_by TEXT NOT NULL, created_at INTEGER NOT NULL
) STRICT;
CREATE TABLE check_days ( -- check_history added up by days in UTC, and kept longer, for the public status page
  check_id TEXT NOT NULL REFERENCES checks(id) ON DELETE CASCADE, day INTEGER NOT NULL, -- when it began
  total INTEGER NOT NULL, bad INTEGER NOT NULL, PRIMARY KEY (check_id, day)
) STRICT;
ALTER TABLE sessions ADD COLUMN ends_at INTEGER NOT NULL DEFAULT 0; -- it never lasts longer than this, 0 = as long as it is used
ALTER TABLE user_identities ADD COLUMN role_id TEXT NOT NULL DEFAULT ''; -- the role a group at the provider gave, '' = none did
ALTER TABLE users ADD COLUMN closed INTEGER NOT NULL DEFAULT 0; -- 1: the provider turned the account off, so it may turn it on again
ALTER TABLE app_guards ADD COLUMN people_enc TEXT NOT NULL DEFAULT ''; -- core.People as JSON, '' = nobody has to sign in
CREATE TABLE recipes ( -- ready-made apps that do not come with Gocker
  id TEXT PRIMARY KEY, body_enc TEXT NOT NULL, -- the description as JSON; its compose file can hold passwords
  place INTEGER NOT NULL, -- in the list of the owner, which is replaced as a whole; 0 = saved here
  created_by TEXT NOT NULL, created_at INTEGER NOT NULL
) STRICT;
CREATE TABLE domain_paths ( -- parts of a name that lead to another app than the name itself
  id TEXT PRIMARY KEY, domain_id TEXT NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
  app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
  path TEXT NOT NULL, strip INTEGER NOT NULL, -- strip: the app does not get to see the path
  service TEXT NOT NULL, port INTEGER NOT NULL, created_at INTEGER NOT NULL,
  UNIQUE (domain_id, path)
) STRICT;
CREATE TABLE app_ports ( -- ports of the panel's machine that lead to an app, for programs that do not speak HTTP
  id TEXT PRIMARY KEY, app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
  port INTEGER NOT NULL, proto TEXT NOT NULL CHECK (proto IN ('tcp','udp')), -- what people outside use
  service TEXT NOT NULL, inside INTEGER NOT NULL, -- where the app listens, 0 = at its own port
  sources TEXT NOT NULL, -- a list of networks as JSON, [] = everybody
  created_by TEXT NOT NULL, created_at INTEGER NOT NULL,
  UNIQUE (port, proto)
) STRICT;`

// migrations run in order; the index + 1 is the version kept in PRAGMA user_version.
// Never edit one that was released: add another.
// version06 came with 0.5.
const (
	version06      = version06Sleep + version06Copies + version06Projects + version06Rest
	version06Sleep = `
-- apps that sleep while nobody visits them
ALTER TABLE apps ADD COLUMN sleep_after INTEGER NOT NULL DEFAULT 0; -- minutes without a visitor, 0 = it never sleeps
ALTER TABLE apps ADD COLUMN asleep_at INTEGER NOT NULL DEFAULT 0; -- 0 = it is awake
`
	version06Copies = `
-- copies of workers, and copies by load
ALTER TABLE apps ADD COLUMN copies_max INTEGER NOT NULL DEFAULT 0; -- from copies up to so many, as the load needs; 0 = always copies
ALTER TABLE apps ADD COLUMN copies_now INTEGER NOT NULL DEFAULT 0; -- how many the load needed last
`
	version06Projects = `
-- a network and limits for a project
ALTER TABLE projects ADD COLUMN apart INTEGER NOT NULL DEFAULT 0; -- its apps have a network of their own
ALTER TABLE projects ADD COLUMN max_memory_mb INTEGER NOT NULL DEFAULT 0; -- for all its apps together, 0 = no limit
ALTER TABLE projects ADD COLUMN max_cpu_milli INTEGER NOT NULL DEFAULT 0;
ALTER TABLE projects ADD COLUMN max_apps INTEGER NOT NULL DEFAULT 0;
`
	version06Rest = `
-- folders of the machine, numbers of servers that receive visitors themselves, other stores of secrets
CREATE TABLE app_folders (
  app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE, path TEXT NOT NULL, -- inside the container
  folder TEXT NOT NULL, read_only INTEGER NOT NULL DEFAULT 1,
  server_id TEXT NOT NULL DEFAULT '', place TEXT NOT NULL, disk TEXT NOT NULL DEFAULT '', host TEXT NOT NULL DEFAULT '', -- what it was when it was added
  PRIMARY KEY (app_id, path)
) STRICT;

-- visits that servers counted themselves
CREATE TABLE traffic_taken ( -- up to where the sums of a server are in traffic, by the clock of that server
  server_id TEXT PRIMARY KEY REFERENCES servers(id) ON DELETE CASCADE, at INTEGER NOT NULL
) STRICT;
CREATE TABLE traffic_gaps ( -- when nobody counted the visitors of an app
  app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE, since INTEGER NOT NULL, until INTEGER NOT NULL,
  PRIMARY KEY (app_id, since)
) STRICT;
CREATE INDEX traffic_gaps_until ON traffic_gaps(until);

-- sign-in without the password
ALTER TABLE passkeys ADD COLUMN alone INTEGER NOT NULL DEFAULT 0; -- it is enough by itself; those from before 0.5 stay a second step
`
)

// version07 came with 0.7.2.
const version07 = `
CREATE TABLE app_hooks ( -- addresses that publish an app when somebody calls them; no row = it has none
  app_id TEXT PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
  token_hash TEXT NOT NULL UNIQUE, -- the address itself is shown once and never kept
  created_by TEXT NOT NULL, created_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0
) STRICT;`

// version08 came with 0.7.3.
const version08 = `
CREATE TABLE repo_copies ( -- whole repositories that are kept on this machine as a backup
  id TEXT PRIMARY KEY,
  repo_id TEXT UNIQUE REFERENCES repos(id) ON DELETE SET NULL, -- NULL = not connected any more; its copy stays
  name TEXT NOT NULL, url TEXT NOT NULL,
  folder TEXT NOT NULL, path TEXT NOT NULL, -- folder '' = the usual one in the data folder; path lies in it, with slashes
  active INTEGER NOT NULL, -- 0 = nobody wants it to be renewed any more
  tried_at INTEGER NOT NULL DEFAULT 0, ok_at INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '', fails INTEGER NOT NULL DEFAULT 0,
  size INTEGER NOT NULL DEFAULT 0, branches INTEGER NOT NULL DEFAULT 0, tags INTEGER NOT NULL DEFAULT 0, kept INTEGER NOT NULL DEFAULT 0,
  large INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL,
  UNIQUE (folder, path)
) STRICT;`

// version09 came with 0.7.5.
const version09 = `
CREATE TABLE signs ( -- jobs elsewhere that call an address when they are done
  id TEXT PRIMARY KEY, name TEXT NOT NULL, token_hash TEXT NOT NULL UNIQUE, -- the address itself is shown once and never kept
  every INTEGER NOT NULL, grace INTEGER NOT NULL, enabled INTEGER NOT NULL DEFAULT 1, -- seconds
  status TEXT NOT NULL DEFAULT 'new', since INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '',
  last_at INTEGER NOT NULL DEFAULT 0, due_at INTEGER NOT NULL DEFAULT 0, -- 0 = nobody has called yet
  created_at INTEGER NOT NULL
) STRICT;
ALTER TABLE apps ADD COLUMN ends_at INTEGER NOT NULL DEFAULT 0; -- when it is stopped and then deleted by itself, 0 = never
ALTER TABLE apps ADD COLUMN ends_told INTEGER NOT NULL DEFAULT 0; -- when it was stopped for that`

// version10 came with 0.7.6.
const version10 = `
ALTER TABLE deployments ADD COLUMN holes TEXT NOT NULL DEFAULT '{}'; -- core.Text: urgent holes found before it went live
ALTER TABLE deployments ADD COLUMN holes_ok INTEGER NOT NULL DEFAULT 0; -- somebody lets it go live all the same
ALTER TABLE domains ADD COLUMN straight INTEGER NOT NULL DEFAULT 0; -- 1 = a name with a star goes straight to the app's server`

// version11 came with 0.7.10.
const version11 = `
ALTER TABLE apps ADD COLUMN follows TEXT NOT NULL DEFAULT ''; -- the app it is a process of, '' = an app of its own
ALTER TABLE apps ADD COLUMN stopped_with INTEGER NOT NULL DEFAULT 0; -- it was stopped together with that app`

// version12 came with 0.7.12.
const version12 = `
ALTER TABLE apps ADD COLUMN compress INTEGER NOT NULL DEFAULT 0; -- pack its texts on the way to the visitor
ALTER TABLE apps ADD COLUMN hsts INTEGER NOT NULL DEFAULT 0; -- browsers that were here once come over https alone
ALTER TABLE apps ADD COLUMN noframes INTEGER NOT NULL DEFAULT 0; -- other sites cannot show it inside theirs
ALTER TABLE alert_rules ADD COLUMN word TEXT NOT NULL DEFAULT ''; -- what a line of the app contains, for a rule about words`

// version13 came with 0.7.14.
const version13 = `
ALTER TABLE deployments ADD COLUMN tests_ok INTEGER NOT NULL DEFAULT 0; -- somebody lets it go live without waiting for the tests`

// version14 came with 0.7.15.
const version14 = `
ALTER TABLE apps ADD COLUMN takes TEXT NOT NULL DEFAULT ''; -- which variables of its project it gets, with commas between; '' = all, '-' = none`

// version15 came with 0.7.22.
const version15 = `
ALTER TABLE domains ADD COLUMN cloud INTEGER NOT NULL DEFAULT 0; -- 1 = Cloudflare stands in front of it once its certificate is there`

// version16 came with 0.7.23.
const version16 = `
CREATE TABLE env_sets ( -- variables that belong together and are used in several places; they lie in group_env
  id TEXT PRIMARY KEY, name TEXT NOT NULL, updated_at INTEGER NOT NULL
) STRICT;
CREATE TABLE env_set_uses ( -- where: owner is an app, an environment or a project
  set_id TEXT NOT NULL REFERENCES env_sets(id) ON DELETE CASCADE, owner TEXT NOT NULL,
  PRIMARY KEY (owner, set_id)
) STRICT`

// version17 came with 0.7.26.
const version17 = `
ALTER TABLE remote_copies ADD COLUMN place TEXT NOT NULL DEFAULT ''; -- which storage it is in, '' = the first one; the id of a copy in another one is that of the backup, a dot and the place
`

var migrations = []string{schema, passkeys, githubApps, version03, protection, version03Last, version04, version05, version06, version07, version08, version09, version10, version11, version12, version13, version14, version15, version16, version17}

// Store is the database plus the box that seals secrets in it.
type Store struct {
	DB  *sql.DB
	Box *secret.Box

	pg bool
}

// Open opens (or creates) the database and brings its schema up to date. source is a file, or the address of a
// PostgreSQL database (IsPostgres). It refuses a box whose key does not fit (ErrWrongKey); with a nil box no secret can
// be read and the key is not checked.
func Open(source string, box *secret.Box) (*Store, error) {
	if IsPostgres(source) {
		return openPostgres(source, box)
	}
	path := source
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600); err != nil {
		return nil, err
	} else if err := f.Close(); err != nil {
		return nil, err
	}
	q := url.Values{"_pragma": {"busy_timeout(5000)", "journal_mode(WAL)", "synchronous(NORMAL)", "foreign_keys(1)", "cache_size(-4000)"}, "_txlock": {"immediate"}}
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: strings.ReplaceAll(path, "\\", "/")}).EscapedPath()+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	s := &Store{DB: db, Box: box}
	// When two processes open a new database at the same moment, SQLite tells one of them at once that the file is
	// locked; busy_timeout does not cover that. On a slow disk the other one may also need longer than one such wait.
	for end := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		if err = s.prepare(context.Background()); !isBusy(err) || time.Now().After(end) {
			break
		}
	}
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("database %s: %w", path, err)
	}
	s.shrink(context.Background())
	return s, nil
}

// shrink gives room back that deleted history has left in the file. That happens at the start, when nobody waits for an
// answer, and only when most of the file is empty: what is empty gets used again anyway.
func (s *Store) shrink(ctx context.Context) {
	var size, pages, free int64
	for name, v := range map[string]*int64{"page_size": &size, "page_count": &pages, "freelist_count": &free} {
		if s.DB.QueryRowContext(ctx, "PRAGMA "+name).Scan(v) != nil {
			return
		}
	}
	if free*size < shrinkFrom || free*2 < pages || (pages-free)*size > 1<<30 {
		return
	}
	if _, err := s.DB.ExecContext(ctx, "VACUUM"); err != nil { // another process may be using it; the next start tries again
		slog.Info("database not made smaller", "err", err)
	}
}

var shrinkFrom int64 = 32 << 20

// Close closes the database.
func (s *Store) Close() error { return s.DB.Close() }

// prepare may run again after it failed halfway.
func (s *Store) prepare(ctx context.Context) error {
	migrate := s.migrate
	if s.pg {
		migrate = s.migratePostgres
	}
	if err := migrate(ctx); err != nil || s.Box == nil {
		return err
	}
	return s.ensureKey(ctx)
}

func (s *Store) migrate(ctx context.Context) error {
	for {
		var v int
		if err := s.DB.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
			return err
		}
		if v > len(migrations) {
			return errNewer(v)
		}
		if v == len(migrations) {
			return nil
		}
		err := s.Tx(ctx, func(tx *sql.Tx) error {
			// Only from here on nobody else can change the schema: another process may just have done this step.
			var now int
			if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&now); err != nil || now != v {
				return err
			}
			if _, err := tx.ExecContext(ctx, migrations[v]); err != nil {
				return err
			}
			if v == 0 {
				if err := seedRoles(ctx, tx); err != nil {
					return err
				}
			}
			_, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", v+1))
			return err
		})
		if err != nil {
			return fmt.Errorf("migration %d: %w", v+1, err)
		}
	}
}

func errNewer(v int) error {
	return fmt.Errorf("it was written by a newer Gocker (schema %d, this one knows %d)", v, len(migrations))
}

func seedRoles(ctx context.Context, tx *sql.Tx) error {
	type role struct {
		id     string
		caps   []core.Cap
		grants []core.Grant
	}
	for _, r := range []role{
		{core.RoleOwner, []core.Cap{core.CapAll}, nil},
		{core.RoleAdmin, []core.Cap{core.CapAll}, nil},
		{core.RoleDeveloper, []core.Cap{core.CapAppsCreate, core.CapMonitoring}, []core.Grant{{Kind: core.GrantApp, TargetID: "*", Level: core.LevelUse}, {Kind: core.GrantRepo, TargetID: "*", Level: core.LevelUse}}},
		{core.RoleViewer, []core.Cap{core.CapMonitoring}, []core.Grant{{Kind: core.GrantApp, TargetID: "*", Level: core.LevelView}, {Kind: core.GrantRepo, TargetID: "*", Level: core.LevelView}}},
	} {
		caps, _ := json.Marshal(r.caps)
		if _, err := tx.ExecContext(ctx, `INSERT INTO roles (id, name, builtin, caps, created_at) VALUES (?, ?, 1, ?, ?)`, r.id, r.id, string(caps), core.Now()); err != nil {
			return err
		}
		for _, g := range r.grants {
			if _, err := tx.ExecContext(ctx, `INSERT INTO role_grants (role_id, kind, target_id, level) VALUES (?, ?, ?, ?)`, r.id, g.Kind, g.TargetID, int(g.Level)); err != nil {
				return err
			}
		}
	}
	return nil
}

// Tx runs fn in a write transaction and rolls back when it returns an error.
func (s *Store) Tx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	return s.tx(ctx, nil, fn)
}

func (s *Store) tx(ctx context.Context, opts *sql.TxOptions, fn func(tx *sql.Tx) error) error {
	tx, err := s.DB.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return errors.Join(err, ignoreDone(tx.Rollback()))
	}
	return tx.Commit()
}

func ignoreDone(err error) error {
	if errors.Is(err, sql.ErrTxDone) {
		return nil
	}
	return err
}

// NotFound turns sql.ErrNoRows into core.ErrNotFound and leaves other errors alone.
func NotFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return core.ErrNotFound.With(err)
	}
	return err
}

func isBusy(err error) bool { return liteCode(err)&0xff == 5 }

// IsUnique reports whether err is a broken UNIQUE or PRIMARY KEY rule.
func IsUnique(err error) bool {
	c := liteCode(err)
	return c == 2067 || c == 1555 || pgCode(err) == "23505"
}

// IsForeignKey reports whether err is a broken FOREIGN KEY rule.
func IsForeignKey(err error) bool {
	c, p := liteCode(err), pgCode(err)
	return c == 787 || c == 1811 || p == "23503" || p == "23001"
}

// Setting reads a JSON setting into v and reports whether it was set.
func (s *Store) Setting(ctx context.Context, key string, v any) (bool, error) {
	var raw string
	err := s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal([]byte(raw), v)
}

// SetSetting stores a JSON setting.
func (s *Store) SetSetting(ctx context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, string(raw))
	return err
}

// SecretSetting reads a sealed setting; "" when it was never set.
func (s *Store) SecretSetting(ctx context.Context, key string) (string, error) {
	var sealed string
	if ok, err := s.Setting(ctx, key, &sealed); err != nil || !ok {
		return "", err
	}
	return s.Box.Open("setting:"+key, sealed)
}

// SetSecretSetting seals and stores a setting.
func (s *Store) SetSecretSetting(ctx context.Context, key, plain string) error {
	return s.SetSetting(ctx, key, s.Box.Seal("setting:"+key, plain))
}

// Record implements core.Auditor. A failed write is returned to the log, not to the person.
func (s *Store) record(ctx context.Context, p *core.Principal, action, kind, id string, detail map[string]any) error {
	if p == nil {
		p = &core.Principal{Email: "gocker"}
	}
	raw := []byte("{}")
	if detail != nil {
		var err error
		if raw, err = json.Marshal(detail); err != nil {
			return err
		}
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO audit_log (at, user_id, user_email, ip, action, target_kind, target_id, detail) VALUES (?,?,?,?,?,?,?,?)`,
		core.Now(), p.UserID, p.Email, p.IP, action, kind, id, string(raw))
	return err
}
