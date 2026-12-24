package core

import (
	"encoding/json"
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
	AutoDeploy  bool   `json:"autoDeploy"` // deploy when the branch moves
	MemoryMB    int    `json:"memoryMb"`   // 0 = no limit
	CPUMilli    int    `json:"cpuMilli"`   // 1000 = one core, 0 = no limit
	Tags        Tags   `json:"tags"`
	NoIndex     bool   `json:"noIndex"` // ask search engines to leave its pages out
	Copies      int    `json:"copies"`  // how many times it runs, at least 1
	Desired     string `json:"desired"` // running or stopped
	CurrentID   string `json:"currentDeploymentId"`
	CreatedBy   string `json:"createdBy"`
	CreatedAt   int64  `json:"createdAt"`
	UpdatedAt   int64  `json:"updatedAt"`

	Compose Compose `json:"compose"` // only with DriverCompose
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

// Volume is storage that survives deployments.
type Volume struct {
	Name string `json:"name"` // e.g. "data"; the driver prefixes it with the app
	Path string `json:"path"` // absolute path inside the container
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

	TriggerManual   = "manual"
	TriggerPush     = "push" // webhook
	TriggerPoll     = "poll" // found by checking the branch
	TriggerRollback = "rollback"
	TriggerCreate   = "create"
	TriggerConfig   = "config" // settings or variables changed
	TriggerMove     = "move"   // to another machine
	TriggerArrive   = "arrive" // together with the panel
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
	Branch        string `json:"branch"`
	CommitSHA     string `json:"commitSha"`
	CommitMessage string `json:"commitMessage"`
	CommitAuthor  string `json:"commitAuthor"`
	Artifact      string `json:"artifact"` // image reference or release folder
	InstanceID    string `json:"-"`
	InstanceAddr  string `json:"-"` // host:port the proxy sends traffic to
	Error         Text   `json:"error"`
	CreatedBy     string `json:"createdBy"` // user ID, or "" for automatic ones
	CreatedAt     int64  `json:"createdAt"`
	StartedAt     int64  `json:"startedAt"`
	FinishedAt    int64  `json:"finishedAt"`
}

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
}
