package core

import (
	"context"
	"io"
	"net/netip"
	"time"
)

// Driver runs apps. There are three: containers (Docker or Podman), projects of several containers, and plain processes.
type Driver interface {
	Name() string
	Status(ctx context.Context) DriverStatus
	// Build turns a source folder into an artifact Start can run later. It writes its progress to log.
	Build(ctx context.Context, r BuildRequest, log io.Writer) (artifact string, err error)
	// Pull makes an image available and returns a reference pinned by digest when possible.
	Pull(ctx context.Context, image string, log io.Writer) (artifact string, err error)
	Start(ctx context.Context, s InstanceSpec) (Instance, error)
	// Stop asks the instance to end and kills it after grace. It keeps the instance so StartExisting can run it again.
	Stop(ctx context.Context, id string, grace time.Duration) error
	StartExisting(ctx context.Context, id string) (Instance, error)
	// Remove deletes a stopped or running instance, never its volumes. A missing instance is not an error.
	Remove(ctx context.Context, id string) error
	// List returns the instances Gocker started, and nothing else on the machine.
	List(ctx context.Context) ([]Instance, error)
	// Logs streams plain text lines, oldest first. With Follow it ends when ctx does.
	Logs(ctx context.Context, id string, o LogOptions) (io.ReadCloser, error)
	Stats(ctx context.Context, id string) (InstanceStats, error)
	RemoveArtifact(ctx context.Context, artifact string) error
	// ReadVolume streams a volume as a tar archive; WriteVolume replaces its content with one.
	ReadVolume(ctx context.Context, appID, volume string) (io.ReadCloser, error)
	WriteVolume(ctx context.Context, appID, volume string, tar io.Reader) error
	RemoveVolume(ctx context.Context, appID, volume string) error
}

// DriverStatus tells whether a driver can be used and, when it cannot, what to do about it.
type DriverStatus struct {
	Name      string `json:"name"`
	Available bool   `json:"available"`
	Engine    string `json:"engine"` // "Docker", "Podman", "This machine"
	Version   string `json:"version"`
	Problem   Text   `json:"problem"` // plain words, only when not available
	Fix       Text   `json:"fix"`     // what the person can do
	HelpURL   string `json:"helpUrl"`
	State     string `json:"state"` // why it is not available: EngineMissing, EngineStopped or "" for anything else
}

// What keeps a container engine from answering when nothing is wrong with it.
const (
	EngineMissing = "missing"
	EngineStopped = "stopped"
)

// BuildRequest is the input of Driver.Build.
type BuildRequest struct {
	App          App
	DeploymentID string
	Number       int
	Dir          string            // checked-out source; the driver honours App.RootDir and must not leave it
	Env          map[string]string // variables available while building

	// Secrets are for the commands of the build only and never become part of what it makes. SecretsMark changes
	// together with them and tells nothing about them, so that no step from before is used again.
	Secrets     map[string]string
	SecretsMark string

	// Adopt names, by service of a compose app, the Neighbor whose image is used instead of downloading or building one.
	Adopt map[string]string
}

// InstanceSpec is the input of Driver.Start.
type InstanceSpec struct {
	App          App
	DeploymentID string
	Artifact     string
	MadeFor      string // the app that Artifact was built for, "" = this one
	Env          []EnvVar
	Volumes      []Volume
	Folders      []HostFolder
	Files        []ConfigFile
	Apart        bool // it must not reach the other apps

	Open []string // ports besides App.Port that this machine has to reach, such as 22/tcp or 19132/udp
}

// Instance is one running (or stopped) copy of an app.
type Instance struct {
	ID           string
	AppID        string
	DeploymentID string
	Addr         string // "127.0.0.1:49153", or "" when App.Port is 0
	Running      bool
	ExitCode     int
	StartedAt    int64
	Restarts     int               // -1 = not known this time
	Rooms        []string          // only from Driver.List: the networks of this panel it is in, see RoomOf; nil = not known
	Ports        map[string]string // further addresses, as far as somebody needs them: by InstanceSpec.Open, of a compose app by "service:port"
}

// LogOptions narrows Driver.Logs.
type LogOptions struct {
	Tail   int // last lines, 0 = 200
	Follow bool
	New    bool // no old lines, only those that come from now on

	Stamped      bool      // every line starts with its time as in time.RFC3339Nano and a space, as far as it is known
	Since, Until time.Time // only lines from this time, zero = no limit; a driver may hand on others too
}

// InstanceStats is a snapshot of what an instance uses.
type InstanceStats struct {
	CPUPercent     float64 `json:"cpuPercent"` // 100 = one core
	MemoryBytes    uint64  `json:"memoryBytes"`
	MemoryLimit    uint64  `json:"memoryLimit"` // 0 = none
	NetRxBytes     uint64  `json:"netRxBytes"`
	NetTxBytes     uint64  `json:"netTxBytes"`
	DiskReadBytes  uint64  `json:"diskReadBytes"` // since the start, as the two above
	DiskWriteBytes uint64  `json:"diskWriteBytes"`
	NoTraffic      bool    `json:"noTraffic"` // the four above are not known: without a container nobody counts them
}

// Deployer is what other modules use to move apps.
type Deployer interface {
	Deploy(ctx context.Context, r DeployRequest) (*Deployment, error)
	Rollback(ctx context.Context, appID, deploymentID, userID string) (*Deployment, error)
	Restart(ctx context.Context, appID string) error
	Stop(ctx context.Context, appID string) error
	Start(ctx context.Context, appID string) error
}

// SettingTurn counts how often the panel moved to another computer. A server keeps the highest number it saw, and only the
// panel with that number looks after it: two at once would remove what the other one starts.
const SettingTurn = "servers.turn"

// SettingBuilds is the settings key of the machine that makes the versions. Its value is a BuildsOn.
const SettingBuilds = "apps.builds"

// BuildsOn says where versions are made: "" where the app runs, BuildsOnPanel on the panel's own machine, else on this
// server.
type BuildsOn struct {
	On string `json:"on"`
}

const BuildsOnPanel = OnPanel

// SettingWall is the settings key of the rules for the ports of the panel's machine; "on" in it puts them in force.
const SettingWall = "shield.wall"

// OnPanel names the panel's own machine where "" would say something else.
const OnPanel = "panel"

// DeployRequest asks for a new deployment.
type DeployRequest struct {
	AppID     string
	Trigger   string
	CommitSHA string // "" = newest on the app's branch, or its newest tag
	Tag       string // the tag that names this commit, "" = it is one of the branch
	UserID    string // "" = automatic
	Trial     bool   // run it beside the live version; while there is such a version, every new one takes its place
	Agreed    bool   // the person may let versions of this app go live, so nobody else has to unless two are asked for
	InFreeze  bool   // go live although no version does right now
}

// SourceFetcher gets code from a connected repository.
type SourceFetcher interface {
	// Checkout puts one commit into dir (created if missing) without its Git history or credentials. branch may also be
	// TagRef and the name of a tag.
	Checkout(ctx context.Context, repoID, branch, sha, dir string, log io.Writer) (Commit, error)
}

// TagFinder knows the tags of the connected repositories.
type TagFinder interface {
	// NewestTag returns the newest tag that an app follows, and its commit.
	NewestTag(ctx context.Context, app App) (tag, sha string, err error)
}

// CommitMark is what a Git server shows beside a commit, also to people without an account in the panel.
type CommitMark struct {
	SHA   string
	Name  string // tells the marks of one commit apart; a rule there can wait for the one with this name
	State string
	Note  string
	URL   string // where the version can be seen, "" = nowhere yet
}

// States of a CommitMark.
const (
	MarkPending  = "pending"
	MarkGood     = "good"
	MarkBad      = "bad"
	MarkCanceled = "canceled"
)

// CommitMarker tells the Git server of a repository how a version went, when somebody wants that for it. It does not
// wait for the server.
type CommitMarker interface {
	MarkCommit(ctx context.Context, repoID string, m CommitMark)
}

type codeOnly struct{}

// CodeOnly marks a download for somebody who reads the code but does not need the large files of the project, which
// Git LFS keeps in another place.
func CodeOnly(ctx context.Context) context.Context { return context.WithValue(ctx, codeOnly{}, true) }

// IsCodeOnly tells whether a download was marked that way.
func IsCodeOnly(ctx context.Context) bool { return ctx.Value(codeOnly{}) != nil }

// CodeKeeper keeps the code that people send themselves, for apps without a repository.
type CodeKeeper interface {
	// Waiting tells whether this person sent it and no app uses it yet.
	Waiting(ctx context.Context, uploadID, userID string) error
	// Give makes it the code of an app, in place of what the app had.
	Give(ctx context.Context, uploadID, userID, appID string) error
	// Copy gives another app the same code.
	Copy(ctx context.Context, fromApp, toApp, userID string) error
	// Unpack puts the code of an app into dir (created if missing).
	Unpack(ctx context.Context, appID, dir string, log io.Writer) (Commit, error)
	// TidyUploads removes what no app needs any more.
	TidyUploads(ctx context.Context)
}

// ErrNotSent refuses new code for an app that gets it from somewhere else.
var ErrNotSent = Conflict("code_not_sent", T(
	"This app does not run code that was sent by hand, so it cannot take any. Create a new app for this folder.",
	"Bu uygulama elle gönderilen bir kodla çalışmıyor, bu yüzden kod alamaz. Bu klasör için yeni bir uygulama oluşturun."))

// Router is the reverse proxy. Apply replaces the whole table at once, so traffic never sees half a change.
type Router interface {
	Apply(routes []Route)
	// LocalURL is where an app answers on this machine, e.g. http://blog.localhost:8080.
	LocalURL(slug string) string
}

// Route sends every host to one address.
type Route struct {
	AppID   string
	Hosts   []RouteHost
	Target  string // host:port; "" shows a friendly "this app is stopped" page
	AppName string
	NoIndex bool     // ask search engines to leave the pages out
	Also    []string // where the other copies of the app answer; only together with Target
	Guard   *Guard   // who may open it, nil = everybody
	Notice  *Notice  // the owner's maintenance page, nil = none

	Doze     *Doze     // of an app that may sleep, nil for all others
	Trial    *Trial    // a second version beside Target, usually nil
	Redirect *Redirect // instead of an app

	Inside string // on a server: name and port of the app inside the container network there, "" while it is stopped

	InsideAlso []string // the same for its other copies
}

// What a port of an Opening speaks.
const (
	TCP = "tcp"
	UDP = "udp"
)

// Opening is a port of this machine through which programs that do not speak HTTP reach an app.
type Opening struct {
	ID      string
	AppID   string
	AppName string
	Port    int
	Proto   string         // TCP or UDP
	From    []netip.Prefix // who may use it, empty = everybody
	Blocked []netip.Prefix // who may not in any case, as for the pages of the app
	Targets []string       // where the app answers, host:port; empty while it does not run
}

// Gates opens such ports.
type Gates interface {
	Open(all []Opening) // all there are from now on
	// Trouble tells why one cannot be opened, empty while it is open.
	Trouble(id string) Text
	// CanOpen tells why a port could not be opened right now, empty when it could.
	CanOpen(port int, proto string) Text
}

// Trial is a new version of an app that runs beside the live one and gets a part of its visitors.
type Trial struct {
	Target  string // host:port; "" while it does not run: then everybody gets the live version
	Version string // its deployment and that of the live version, under which their visits are counted
	Live    string
	Key     string         // a secret made for this trial: whoever opens a page with ?gocker-try=Key gets the new version
	Percent int            // how many of 100 other visitors get it
	From    []netip.Prefix // visitors from these addresses always get it
}

// Fronts publish the apps of servers on the servers themselves, so that visitors do not depend on this machine.
type Fronts interface {
	// Direct reports whether a server receives its visitors itself. If not, they come through this machine.
	Direct(server string) bool
	// Apply hands over the routes of every such server. It does not wait for them.
	Apply(byServer map[string][]Route)
	// Addresses are the public addresses of a server, as far as they are known.
	Addresses(server string) []string
	// Name is what people call a server.
	Name(server string) string
}

// Bridge lets the apps of one machine reach an app of another one by its short name.
type Bridge struct {
	Server string // where the name is needed, "" = this machine
	Room   string // the apps that may use it: "" = all, else those of a project that is kept apart
	AppID  string // the app it leads to
	Slug   string
	Port   int
}

// Bridges is implemented by what knows the servers.
type Bridges interface {
	// Bridge says which are needed from now on. It does not wait for them.
	Bridge(all []Bridge)
	// Cross waits for those that an app needs on a server before it starts there.
	Cross(ctx context.Context, server string, need []Bridge) error
	// Unhold ends the claim that Cross gave to apps, because others may use their bridges now.
	Unhold(apps []string)
}

// Redirect sends the visitors of a host to another address.
type Redirect struct {
	Target    string // "https://example.com" or with a path
	KeepPath  bool   // add the path and query the visitor asked for
	Permanent bool
}

// RouteHost is one host name of a Route.
type RouteHost struct {
	Host  string
	HTTPS bool   // get a certificate and send http:// visitors to https://
	Cert  string // the name on that certificate when it is shared, such as *.example.com; "" = Host

	Tunnel bool // visitors only come through the permanent tunnel, which takes care of https

	Path  string // only for what lies below it, such as /api; another route has the name itself
	Strip bool   // the app does not get to see Path
}

// Severity of an Event.
const (
	SeverityInfo     = "info"
	SeverityWarning  = "warning"
	SeverityCritical = "critical"
)

// Event kinds people can be told about.
const (
	EventDeployLive     = "deploy.live"
	EventDeployFailed   = "deploy.failed"
	EventDeployWaiting  = "deploy.waiting" // somebody has to agree
	EventAppCrashed     = "app.crashed"
	EventAlertFiring    = "alert.firing"
	EventAlertResolved  = "alert.resolved"
	EventSignIn         = "security.signin" // from a browser or address not seen before
	EventAccountChanged = "security.account"
	EventBackupFailed   = "backup.failed"
	EventCertificate    = "certificate.failed" // visitors rely on it, and it could not be renewed
	EventScanFound      = "security.scan"      // a new serious finding in an app's code
	EventSiteDown       = "site.down"          // a checked address does not answer any more
	EventSiteUp         = "site.up"
	EventTaskFailed     = "task.failed" // a scheduled command; told once until it works again
	EventServerDown     = "server.down" // a server of this panel cannot be reached
	EventServerUp       = "server.up"
	EventServerOrder    = "server.order"    // a server opened at a company is ready, or needs a person
	EventAttack         = "security.attack" // an app gets far more requests than usual, or no longer
	EventNewerImage     = "app.image"       // the registry has something newer than what an app runs
	EventUpdate         = "panel.update"    // a new version of Gocker is out, was installed, or did not come up
)

// Event is something worth telling people about.
type Event struct {
	Kind     string
	Severity string
	Title    Text
	Body     Text
	AppID    string
	UserID   string // for account events: only this person is told, by mail
	Link     string // panel path, e.g. /apps/app_x
	Key      string // tells apart events of one kind and app that come close together, e.g. the id of an alert rule
}

// Notifier delivers events to the configured channels. It never blocks for long and never fails the caller.
type Notifier interface {
	Notify(ctx context.Context, e Event)
}

// Mailer queues a message; delivery is retried in the background.
type Mailer interface {
	// Configured reports whether outgoing mail is set up.
	Configured() bool
	// Send queues one mail. button and link may be empty.
	Send(ctx context.Context, m Mail) error
}

// Mail is one message, rendered with Gocker's own layout.
type Mail struct {
	To      string
	Locale  string
	Subject Text
	Heading Text
	Body    Text // plain text, blank lines separate paragraphs
	Button  Text
	Link    string // absolute URL for the button
	Until   int64  // unix milliseconds: when the link stops working; a mail that waited longer is not sent. 0 = no end
}

// Auditor records who did what.
type Auditor interface {
	Record(ctx context.Context, p *Principal, action, targetKind, targetID string, detail map[string]any)
}

// NetPolicy decides which addresses may open the panel. Loopback always may.
type NetPolicy interface {
	Allowed(ip netip.Addr) bool
	// HostAllowed guards against DNS rebinding: is this Host header one of ours?
	HostAllowed(host string) bool
}
