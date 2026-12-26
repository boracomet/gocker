package core

import (
	"encoding/json"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
)

// App sources, drivers and states.
const (
	SourceGit      = "git"
	SourceImage    = "image"
	SourceTemplate = "template" // an image from the catalog, e.g. PostgreSQL
	SourceCompose  = "compose"  // a compose file somebody typed, or a project that existed before
	SourceUpload   = "upload"   // a folder or a packed file somebody sent

	DriverDocker  = "docker"  // Docker or Podman
	DriverProcess = "process" // directly on the machine, works without containers on every OS
	DriverCompose = "compose" // several containers that a compose file describes

	StateRunning = "running"
	StateStopped = "stopped"

	BuildAuto       = "auto"       // detect the language and write a Dockerfile for it
	BuildDockerfile = "dockerfile" // use the repository's Dockerfile
	BuildCommand    = "command"    // process driver: run BuildCmd, then RunCmd
)

// App is one thing Gocker keeps running.
type App struct {
	ID          string `json:"id"`
	Slug        string `json:"slug"` // unique, DNS-safe; also its host name inside the Docker network
	Name        string `json:"name"`
	Source      string `json:"source"`
	Driver      string `json:"driver"`
	ServerID    string `json:"serverId"` // "" = this machine
	RepoID      string `json:"repoId"`
	Branch      string `json:"branch"`
	RootDir     string `json:"rootDir"` // folder inside the repository, "" for the top
	BuildMethod string `json:"buildMethod"`
	Dockerfile  string `json:"dockerfile"` // path inside RootDir
	BuildCmd    string `json:"buildCmd"`
	RunCmd      string `json:"runCmd"`
	BeforeCmd   string `json:"beforeCmd"` // runs once in a new version before it starts, "" = nothing
	Image       string `json:"image"`
	TemplateID  string `json:"templateId"`
	Port        int    `json:"port"`       // port the app listens on; 0 = no port
	Web         bool   `json:"web"`        // speaks HTTP: gets an address through the proxy
	HealthPath  string `json:"healthPath"` // "" = only check that the port opens
	TagPattern  string `json:"tagPattern"` // follow new tags that look like this, such as v*, instead of the branch; "" = the branch
	AutoDeploy  bool   `json:"autoDeploy"` // deploy when there is new code, or when its image has new content
	Watch       Tags   `json:"watch"`      // folders and files outside RootDir that the app is built from too
	MemoryMB    int    `json:"memoryMb"`   // 0 = no limit
	CPUMilli    int    `json:"cpuMilli"`   // 1000 = one core, 0 = no limit
	Tags        Tags   `json:"tags"`

	EnvironmentID string  `json:"environmentId"` // "" = in no project
	ProjectID     string  `json:"projectId"`     // the project of that environment
	Room          string  `json:"-"`             // that project too, when it is kept apart from all other apps
	FromFile      Covered `json:"fromFile"`      // the settings that the live version takes from gocker.yaml in its code
	NoIndex       bool    `json:"noIndex"`       // ask search engines to leave its pages out
	Copies        int     `json:"copies"`        // how many times it runs on each of its machines, at least 1
	CopiesMax     int     `json:"copiesMax"`     // more than Copies: as many as its load needs, from Copies up to this; 0 = always Copies
	CopiesNow     int     `json:"-"`             // how many the load needed last
	AlsoOn        Tags    `json:"alsoOn"`        // the servers where it runs besides ServerID, OnPanel for the panel's machine
	Desired       string  `json:"desired"`       // running or stopped
	SleepAfter    int     `json:"sleepAfter"`    // minutes without a visitor after which it is stopped until the next one, 0 = never
	AsleepAt      int64   `json:"asleepAt"`      // since when it sleeps, 0 = it does not; see Asleep
	CurrentID     string  `json:"currentDeploymentId"`
	CreatedBy     string  `json:"createdBy"`
	CreatedAt     int64   `json:"createdAt"`
	UpdatedAt     int64   `json:"updatedAt"`

	Compose Compose `json:"compose"` // only with DriverCompose
	Preview Preview `json:"preview"` // only of a copy for a change request
}

// Several tells whether an app may run more than once on a machine.
func (a App) Several() bool { return max(a.Copies, a.CopiesMax) > 1 }

// Project keeps apps together that belong together. Each environment is one place where they run, such as the live one
// and one for tests.
type Project struct {
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	CreatedAt    int64         `json:"createdAt"`
	Apart        bool          `json:"apart"` // its apps and those of other projects do not reach each other
	Limits       ProjectLimits `json:"limits"`
	Environments []Environment `json:"environments"`
}

// ProjectLimits is what all apps of a project may use together, every copy counted. 0 = no limit.
type ProjectLimits struct {
	MemoryMB int `json:"memoryMb"`
	CPUMilli int `json:"cpuMilli"`
	Apps     int `json:"apps"`
}

type Environment struct {
	ID        string `json:"id"`
	ProjectID string `json:"projectId"`
	Name      string `json:"name"`
}

// Compose is what an app of several containers has on top. Its Port is one of Service.
type Compose struct {
	File    string `json:"file"`    // the compose file in RootDir, "" for the usual names
	Service string `json:"service"` // answers the visitors, "" when nobody visits the app
	Trusted bool   `json:"trusted"` // may use the machine itself: its files, devices and open ports
	Project string `json:"project"` // a project that existed before: the name it keeps
	Folder  string `json:"folder"`  // and the folder on the machine in which its files lie

	Text string `json:"-"` // the file itself when no repository holds it; stored apart because it can hold passwords
}

// Others lists the machines where the app runs besides its own, "" for the panel's.
func (a App) Others() []string {
	var out []string
	for _, id := range a.AlsoOn.List() {
		if id == OnPanel {
			id = ""
		}
		if id != a.ServerID && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// OnMachine tells that the app can do more on the machine than run in containers of its own.
func (a App) OnMachine() bool { return a.Driver == DriverProcess || a.Compose.Trusted }

// HasCode tells whether Gocker makes the app from its code instead of taking a ready-made image.
func (a App) HasCode() bool { return a.Source == SourceGit || a.Source == SourceUpload }

// InsideName is what a service of a compose app is called in the network that all apps of a panel share.
func InsideName(appID, service string) string { return strings.ToLower(appID + "-" + service) }

// EnvVar is one environment variable. Value is plain text in memory and encrypted in the database.
type EnvVar struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Secret bool   `json:"secret"` // the API never returns its value
	Build  bool   `json:"build"`  // a secret the build needs too; others are always there while building
	Shared string `json:"shared"` // the shared variable that gives value and secrecy, "" for one of its own
}

// Tags sort apps for people. They are kept with commas between them, so that an App can be compared with ==.
type Tags string

// List returns the single tags.
func (t Tags) List() []string {
	if t == "" {
		return []string{}
	}
	return strings.Split(string(t), ",")
}

// MarshalJSON writes them as a list.
func (t Tags) MarshalJSON() ([]byte, error) { return json.Marshal(t.List()) }

// UnmarshalJSON reads that list, as the command line does.
func (t *Tags) UnmarshalJSON(b []byte) error {
	var list []string
	err := json.Unmarshal(b, &list)
	*t = Tags(strings.Join(list, ","))
	return err
}

// Covered holds the settings that a file in the code decides, and under each name the value people chose in the panel:
// it counts again as soon as the file is silent. It is JSON, so that an App can be compared with ==.
type Covered string

// Names lists the settings, sorted.
func (c Covered) Names() []string {
	var all map[string]json.RawMessage
	if c != "" {
		_ = json.Unmarshal([]byte(c), &all) // written by Gocker itself
	}
	return slices.AppendSeq([]string{}, slices.Values(slices.Sorted(maps.Keys(all))))
}

// Has tells whether the file decides this setting.
func (c Covered) Has(name string) bool { return slices.Contains(c.Names(), name) }

// MarshalJSON gives away only the names.
func (c Covered) MarshalJSON() ([]byte, error) { return json.Marshal(c.Names()) }

// UnmarshalJSON reads those, as the command line does.
func (c *Covered) UnmarshalJSON(b []byte) error {
	var names []string
	if err := json.Unmarshal(b, &names); err != nil || len(names) == 0 {
		*c = ""
		return err
	}
	all := map[string]any{}
	for _, n := range names {
		all[n] = nil
	}
	raw, err := json.Marshal(all)
	*c = Covered(raw)
	return err
}

// Volume is storage that survives deployments.
type Volume struct {
	Name string `json:"name"` // e.g. "data"; the driver prefixes it with the app
	Path string `json:"path"` // absolute path inside the container
}

// StorageName makes a short name from the end of a path that none of the others has.
func StorageName(dir string, others []Volume) string {
	name := strings.Trim(strings.Map(func(r rune) rune {
		if 'a' <= r && r <= 'z' || '0' <= r && r <= '9' {
			return r
		}
		return '-'
	}, strings.ToLower(path.Base(dir))), "-")
	if name = strings.Trim(name[:min(len(name), 28)], "-"); name == "" {
		name = "data"
	}
	for i, one := 2, name; slices.ContainsFunc(others, func(v Volume) bool { return v.Name == name }); i++ {
		name = one + "-" + strconv.Itoa(i)
	}
	return name
}

// Task is a command that runs inside an app at fixed times, as another panel tells about it.
type Task struct {
	Name, Command string
	Schedule      string // as in cron
	Service       string // of an app of several containers, "" is the one that answers the visitors
	Timeout       int    // seconds
	Enabled       bool
}

// ConfigFile is a file that people wrote in the panel. It is put into every version of the app before it starts.
type ConfigFile struct {
	Path    string `json:"path"` // a full path inside the container, or one that begins in the folder the app runs in
	Content string `json:"content"`
	Secret  bool   `json:"secret"` // the API never returns its content
}

// Domain points a host name at an app.
type Domain struct {
	ID        string `json:"id"`
	AppID     string `json:"appId"`
	Host      string `json:"host"` // lower case, punycode
	HTTPS     bool   `json:"https"`
	Service   string `json:"service"` // of a compose app, "" for the one that answers the visitors
	Port      int    `json:"port"`    // of Service
	Via       string `json:"via"`     // how the name leads here: "" somebody else sees to it, or one of the Via constants
	Status    string `json:"status"`  // pending, active, error
	LastError string `json:"lastError"`
	CreatedAt int64  `json:"createdAt"`

	Path  string `json:"path"`  // only what lies below it, such as /api, leads to this app; "" = the whole name
	Strip bool   `json:"strip"` // the app does not get to see Path
	Of    string `json:"of"`    // with a Path: the app that the name itself leads to. Everything about the name comes from there
}

// AppPort is a port of the panel's machine that leads to an app, for programs that do not speak HTTP.
type AppPort struct {
	ID        string   `json:"id"`
	AppID     string   `json:"appId"`
	Port      int      `json:"port"`    // that people outside use
	Proto     string   `json:"proto"`   // TCP or UDP
	Service   string   `json:"service"` // of a compose app
	Inside    int      `json:"inside"`  // where the app listens, 0 = App.Port, also when that changes
	From      []string `json:"from"`    // addresses and networks that may use it, empty = everybody
	CreatedBy string   `json:"createdBy"`
	CreatedAt int64    `json:"createdAt"`
}

// Ways in which Gocker itself makes a name lead here.
const (
	ViaRecord = "record" // a DNS record it made
	ViaTunnel = "tunnel" // the permanent tunnel
)

// Deployment states.
const (
	DeployQueued     = "queued"
	DeployBuilding   = "building"
	DeployStarting   = "starting"
	DeployWaiting    = "waiting" // ready, but somebody has to agree first or no version goes live right now
	DeployLive       = "live"
	DeployTrial      = "trial"    // runs beside the live version for a part of the visitors
	DeployReplaced   = "replaced" // was live, a newer one took over; can be rolled back to
	DeployFailed     = "failed"
	DeployCanceled   = "canceled"
	DeploySuperseded = "superseded" // a newer request arrived before it started
	DeploySkipped    = "skipped"    // new code that changes nothing for this app

	TriggerManual   = "manual"
	TriggerPush     = "push" // webhook
	TriggerPoll     = "poll" // found by checking the branch
	TriggerRollback = "rollback"
	TriggerPromote  = "promote" // built and tried in another app
	TriggerCreate   = "create"
	TriggerConfig   = "config"   // settings or variables changed
	TriggerMove     = "move"     // to another machine
	TriggerArrive   = "arrive"   // together with the panel
	TriggerTakeover = "takeover" // from another panel on this machine
	TriggerImage    = "image"    // the registry has something newer
)

// Deployment is one attempt to put a version of an app live.
type Deployment struct {
	ID            string `json:"id"`
	AppID         string `json:"appId"`
	ServerID      string `json:"serverId"` // where it runs or ran, "" = this machine
	Number        int    `json:"number"`
	Status        string `json:"status"`
	Trigger       string `json:"trigger"`
	Trial         bool   `json:"trial"`      // it was to run beside the live version, not to take its place
	WaitsFor      string `json:"waitsFor"`   // of a waiting one: WaitsForApproval or WaitsForFreeze
	ApprovedBy    string `json:"approvedBy"` // user ID of who agreed to it, "" = nobody
	InFreeze      bool   `json:"inFreeze"`   // it may go live although no version does right now
	Branch        string `json:"branch"`     // or TagRef and the name of a tag
	CommitSHA     string `json:"commitSha"`
	CommitMessage string `json:"commitMessage"`
	CommitAuthor  string `json:"commitAuthor"`
	Artifact      string `json:"artifact"` // image reference or release folder
	InstanceID    string `json:"-"`
	InstanceAddr  string `json:"-"` // host:port the proxy sends traffic to
	Settings      string `json:"-"` // only for a new one: what gocker.yaml said in the code it takes over
	Error         Text   `json:"error"`
	CreatedBy     string `json:"createdBy"` // user ID, or "" for automatic ones
	CreatedAt     int64  `json:"createdAt"`
	StartedAt     int64  `json:"startedAt"`
	FinishedAt    int64  `json:"finishedAt"`
	MadeFor       string `json:"-"` // the app that Artifact was built for, "" = this one
}

// TagRef is how Git writes that a name belongs to a tag and not to a branch.
const TagRef = "refs/tags/"

// Repo is a connected Git repository.
type Repo struct {
	ID            string `json:"id"`
	AccountID     string `json:"accountId"` // "" for a public URL
	Provider      string `json:"provider"`  // github or git
	FullName      string `json:"fullName"`  // owner/name
	CloneURL      string `json:"cloneUrl"`  // https, never holds credentials
	DefaultBranch string `json:"defaultBranch"`
	Private       bool   `json:"private"`
	PollSeconds   int    `json:"pollSeconds"` // 0 = do not check on a timer
	WebhookOn     bool   `json:"webhookOn"`
	LastCheckedAt int64  `json:"lastCheckedAt"`
	LastError     string `json:"lastError"`
	CreatedAt     int64  `json:"createdAt"`
}

// Commit describes what was checked out.
type Commit struct {
	SHA     string `json:"sha"`
	Message string `json:"message"` // first line
	Author  string `json:"author"`
	At      int64  `json:"at"`
	Parent  string `json:"-"` // the SHA of the first commit before it, "" when that is not known
}
