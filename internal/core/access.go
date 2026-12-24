package core

import "slices"

// Cap is something a role may do on the whole panel.
type Cap string

const (
	CapAll         Cap = "*"            // owner and admin
	CapAppsCreate  Cap = "apps.create"  // create apps (from a repository the role may use, an image or a template)
	CapHostRun     Cap = "host.run"     // run apps directly on the machine, without a container
	CapReposManage Cap = "repos.manage" // connect Git accounts and repositories
	CapUsersManage Cap = "users.manage" // people, roles and invitations
	CapMonitoring  Cap = "monitoring.view"
	CapAlerts      Cap = "alerts.manage"
	CapSecurity    Cap = "security.view"
	CapMail        Cap = "mail.manage"
	CapBackups     Cap = "backups.manage"
	CapNetwork     Cap = "network.manage" // private access (split tunnel), panel addresses
	CapServers     Cap = "servers.manage" // other machines on which this panel runs apps
	CapSettings    Cap = "settings.manage"
	CapAudit       Cap = "audit.view"
)

// AllCaps lists every capability a custom role can be given.
var AllCaps = []Cap{CapAppsCreate, CapHostRun, CapReposManage, CapUsersManage, CapMonitoring, CapAlerts, CapSecurity, CapMail, CapBackups, CapNetwork, CapServers, CapSettings, CapAudit}

// Level is how much a role may do with one app or repository. Each level includes the ones below it.
type Level int

const (
	LevelNone   Level = 0
	LevelView   Level = 1 // see it: status, logs, history
	LevelUse    Level = 2 // app: deploy, restart, stop, roll back. repository: create apps from it
	LevelManage Level = 3 // change its settings, variables and domains, or delete it
)

var levelNames = map[Level]string{LevelNone: "none", LevelView: "view", LevelUse: "use", LevelManage: "manage"}

func (l Level) String() string { return levelNames[l] }

// ParseLevel reads "view", "use" or "manage".
func ParseLevel(s string) (Level, bool) {
	for l, n := range levelNames {
		if n == s && l != LevelNone {
			return l, true
		}
	}
	return LevelNone, false
}

func (l Level) MarshalText() ([]byte, error) { return []byte(l.String()), nil }

func (l *Level) UnmarshalText(b []byte) error {
	v, ok := ParseLevel(string(b))
	if !ok && string(b) != "none" {
		return Bad("level", "bad_level", T("Unknown access level.", "Bilinmeyen erişim düzeyi."))
	}
	*l = v
	return nil
}

const (
	GrantApp         = "app"
	GrantRepo        = "repo"
	GrantProject     = "project"
	GrantEnvironment = "environment"
	GrantAny         = "*" // Grant.TargetID for "all of them"
)

// Built-in role IDs. They cannot be edited or deleted.
const (
	RoleOwner     = "owner"     // everything, including other owners
	RoleAdmin     = "admin"     // everything except changing owners
	RoleDeveloper = "developer" // creates apps, sees and uses every app and repository
	RoleViewer    = "viewer"    // sees every app and the monitoring page, changes nothing
)

// Grant gives a role a level on one app, repository, project or environment.
// All but the first also cover every app that is deployed from it or lies in it.
type Grant struct {
	Kind     string `json:"kind"`     // "app", "repo", "project" or "environment"
	TargetID string `json:"targetId"` // an ID or "*"
	Level    Level  `json:"level"`
}

// Principal is the signed-in person (or API token) behind a request.
type Principal struct {
	UserID    string
	Email     string
	Name      string
	Locale    string
	RoleID    string
	Caps      []Cap
	Grants    []Grant
	SessionID string // hash of the session, empty for API tokens
	TokenID   string // set for API tokens
	ReadOnly  bool   // read-only API token
	Full      bool   // API token that may also do what needs the password in the panel
	IP        string
}

// IsOwner reports whether this is an owner, and not just a key of one that is for some apps only.
func (p *Principal) IsOwner() bool { return p != nil && p.RoleID == RoleOwner && p.Can(CapAll) }

// Can reports whether the role has a panel-wide capability.
func (p *Principal) Can(c Cap) bool {
	return p != nil && (slices.Contains(p.Caps, CapAll) || slices.Contains(p.Caps, c))
}

func (p *Principal) level(kind, id string) Level {
	if p == nil || id == "" {
		return LevelNone
	}
	if slices.Contains(p.Caps, CapAll) {
		return LevelManage
	}
	best := LevelNone
	for _, g := range p.Grants {
		if g.Kind == kind && (g.TargetID == GrantAny || g.TargetID == id) && g.Level > best {
			best = g.Level
		}
	}
	return best
}

// RepoLevel is the access to one repository.
func (p *Principal) RepoLevel(repoID string) Level { return p.level(GrantRepo, repoID) }

// AppLevel is the access to one app: the better of the grant on the app and
// the grant on the repository it comes from (repoID may be empty).
func (p *Principal) AppLevel(appID, repoID string) Level {
	return max(p.level(GrantApp, appID), p.level(GrantRepo, repoID))
}

// EnvironmentLevel is the access to one environment: the better of the grant on it and the one on its project.
func (p *Principal) EnvironmentLevel(e Environment) Level {
	return max(p.level(GrantEnvironment, e.ID), p.level(GrantProject, e.ProjectID))
}

// ProjectLevel is the access to a whole project.
func (p *Principal) ProjectLevel(id string) Level { return p.level(GrantProject, id) }

// GrantedOn is what the role gives on app a, whoever created it. A preview belongs to those who have its app.
func (p *Principal) GrantedOn(a App) Level {
	return max(p.AppLevel(a.ID, a.RepoID), p.level(GrantApp, a.Preview.Of), p.EnvironmentLevel(Environment{ID: a.EnvironmentID, ProjectID: a.ProjectID}))
}

// LevelOn is what this person may do with app a. Whoever created an app manages it, but only as long as their
// role still lets them create such apps: otherwise a smaller role would take nothing away.
func (p *Principal) LevelOn(a App) Level {
	if p != nil && p.UserID != "" && a.CreatedBy == p.UserID && p.Can(CapAppsCreate) && (!a.OnMachine() || p.Can(CapHostRun)) {
		return LevelManage
	}
	return p.GrantedOn(a)
}
