// Package deploy keeps apps running: it builds and starts new versions, moves the traffic over
// when they work, goes back when they do not, and watches what is running.
package deploy

import (
	"context"
	"crypto/tls"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/shirou/gopsutil/v4/mem"

	"github.com/boracomet/gocker/internal/catalog"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/events"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/metrics"
	"github.com/boracomet/gocker/internal/store"
)

// Source is where the code of apps comes from that lies in a repository.
type Source interface {
	core.SourceFetcher
	core.TagFinder
}

// Options is what New needs from the other modules.
type Options struct {
	Store     *store.Store
	Drivers   *core.Drivers
	Fronts    core.Fronts // of the servers, nil when there are none
	Bridges   core.Bridges
	Online    func(server string) bool // whether a server answers at all; may be nil
	Source    Source
	Code      core.CodeKeeper // code that people sent themselves
	Changes   core.ChangeLister
	Marks     core.CommitMarker // nil when nobody is told
	Router    core.Router
	Gates     core.Gates // ports for apps that do not speak HTTP; nil when none can be opened
	OwnPorts  []int      // of the panel and its web server; no app may have one
	Proxy     ProxyInfo
	Bus       *events.Bus
	Notify    core.Notifier
	Audit     core.Auditor
	DataDir   string
	PublicIPs func(context.Context) []string     // addresses of this machine that are reachable from outside
	Share     Sharer                             // temporary addresses; nil when there are none
	Kept      func(host string) *tls.Certificate // the certificate people brought along for a name, nil without; may be nil
	Names     Namer                              // makes names lead here; nil when there is none
	RecordIPs func(context.Context) []string     // what a DNS record for this machine should say

	Template   func(id string) (catalog.Template, bool)                           // catalog.Get
	PanelNames func() []string                                                    // every name the panel is opened under; no app may take one
	Tasks      func(context.Context, *core.Principal, core.App, core.Task) error  // gives an app a command that ran at fixed times in another panel
	Repos      Adopter                                                            // connects the repositories of apps from another panel
	Newest     func(ctx context.Context, image string) (digest string, err error) // what a registry has behind the name of an image; nil = never asked
	Backup     func(ctx context.Context, appID string) error                      // copies the data of an app now; it tells people itself when that fails
	WebClosed  func(context.Context) core.Text                                    // how to open the ports for visitors when a firewall closes them; may be nil
	Company    Company                                                            // the sign-in provider, for apps that open with an account; may be nil
	Confirm    gin.HandlerFunc                                                    // the *confirm* rule; without it nothing can be deleted
	Person     gin.HandlerFunc                                                    // the same, but never for a key; without it no app gets a folder of the machine

	HealthTimeout time.Duration                                            // how long a new version may take to answer, 0 = 90 seconds
	LookupHost    func(ctx context.Context, host string) ([]string, error) // nil = the system's resolver
}

// timing holds every waiting time in one place, so tests can shorten them.
type timing struct {
	health     time.Duration // a new version must answer within this time
	slow       time.Duration // the same while it runs and nothing answers yet
	healthTick time.Duration
	settle     time.Duration // an app without a port is fine when it survives this long
	drain      time.Duration // the old version finishes its requests
	grace      time.Duration // between "please stop" and "stop now"
	dataGrace  time.Duration // the same for apps that keep data; databases need longer
	watch      time.Duration // how often running apps are checked
	steady     time.Duration // without a crash for this long, an incident is over
	build      time.Duration // longest build or download
	before     time.Duration // longest command before a new version
	again      time.Duration // before a version that failed for a passing reason is tried once more

	// An engine can take a request and never answer. No app may wait for that without end.
	ask    time.Duration // the driver tells what runs
	launch time.Duration // it starts an instance
	remove time.Duration // it removes one, or stops one on top of the grace time
	prune  time.Duration // it removes all old versions of an app

	logLook time.Duration // how often an open log whose instance ended looks for a new one
	sortOut time.Duration // the parts of a compose app may take to find each other
	tidy    time.Duration // before the second try to take back a key in the old panel; each later wait is twice as long
}

const (
	keepArtifacts = 5
	keepLogs      = 50
	smallMachine  = 2 << 30 // bytes of memory; below it only one build runs at a time
	maxRepairs    = 4       // apps repaired at the same time
)

// Service is the deploy engine and its part of the API.
type Service struct {
	o        Options
	st       *store.Store
	tm       timing
	memTotal uint64 // bytes, 0 = unknown
	now      func() time.Time
	readLock func(ctx context.Context, host string) (lock, error)
	withOwn  func(ctx context.Context, host string) bool // answersWithOwn

	base  context.Context // ends when Run does; everything in the background hangs on it
	stop  context.CancelFunc
	ready chan struct{} // closed when the traces of an earlier run are cleaned up
	slots chan struct{} // one per build that may run at the same time
	hands chan struct{} // one per repair that may run at the same time
	hauls chan struct{} // one per version on its way to another machine
	wg    sync.WaitGroup

	Usage   func() []metrics.AppUsage             // what the apps used at the last look; set both before Run
	Machine func(server string) core.MachineState // the same for the panel's machine ("") or a server

	saving   sync.Mutex // one change of settings at a time, so that none undoes another
	domainMu sync.Mutex // the same for the status of domains
	leading  sync.Mutex // and for DNS records

	mu       sync.Mutex
	closed   bool
	lanes    map[string]*lane
	down     map[string]core.Text       // drivers that do not answer, with the reason
	draining map[string]bool            // instances that finish their last requests
	silent   string                     // the drivers in down when the routes were made
	roamed   time.Time                  // the last look at every machine
	quiets   map[string]*quiet          // machines whose apps cannot be looked after, only for reconcile
	bridged  time.Time                  // the last look at what the bridges are needed for, only for reconcile
	unsaved  map[string]core.Deployment // ended, but the database could not take it yet
	trying   map[string]bool            // apps whose version on trial is on its way
	strays   map[stay]stayed            // apps that are not in the network where they belong
	unlaid   map[string]bool            // compose apps whose containers may be from a version that never went live

	looks    map[string]look // what the last look at the change requests of an app found
	lookSoon chan struct{}   // look at them now
	newVault chan struct{}   // somebody connected one

	soon chan struct{} // the periodic check should look now

	taken takeover  // the conversion of another panel on this machine
	data  movedData // of apps that came from another machine

	asking atomic.Bool // registries, about newer images

	routeMu    sync.Mutex // one route table at a time, so an older one never replaces a newer one
	routeStale bool
}

var (
	_ httpx.Module  = (*Service)(nil)
	_ core.Deployer = (*Service)(nil)
)

// New builds the service. Nothing runs before Run is called.
func New(o Options) *Service {
	s := &Service{
		o: o, st: o.Store, now: time.Now, readLock: readLock,
		tm: timing{
			health: 90 * time.Second, slow: 10 * time.Minute, healthTick: 500 * time.Millisecond, settle: 4 * time.Second,
			drain: 10 * time.Second, grace: 10 * time.Second, dataGrace: 30 * time.Second,
			watch: 15 * time.Second, steady: time.Minute, build: 45 * time.Minute, before: time.Hour, again: time.Minute,
			ask: 15 * time.Second, launch: 5 * time.Minute, remove: time.Minute, prune: 2 * time.Minute,
			logLook: 10 * time.Second, sortOut: 90 * time.Second, tidy: 15 * time.Second,
		},
		ready:    make(chan struct{}),
		hands:    make(chan struct{}, maxRepairs),
		hauls:    make(chan struct{}, 2),
		lanes:    map[string]*lane{},
		down:     map[string]core.Text{},
		quiets:   map[string]*quiet{},
		draining: map[string]bool{},
		unsaved:  map[string]core.Deployment{},
		strays:   map[stay]stayed{},
		trying:   map[string]bool{},
		unlaid:   map[string]bool{},
		soon:     make(chan struct{}, 1),
		looks:    map[string]look{},
		lookSoon: make(chan struct{}, 1),
		newVault: make(chan struct{}, 1),

		routeStale: true, // the proxy knows nothing yet
	}
	s.withOwn = s.answersWithOwn
	if o.HealthTimeout > 0 {
		s.tm.health = o.HealthTimeout
	}
	if s.o.LookupHost == nil {
		s.o.LookupHost = net.DefaultResolver.LookupHost
	}
	if s.o.Confirm == nil {
		s.o.Confirm = func(c *gin.Context) { httpx.Fail(c, errConfirm) }
	}
	if s.o.Person == nil {
		s.o.Person = func(c *gin.Context) { httpx.Fail(c, errConfirm) }
	}
	if m, err := mem.VirtualMemory(); err == nil {
		s.memTotal = m.Total
	}
	builds := 2
	if s.memTotal > 0 && s.memTotal < smallMachine {
		builds = 1
	}
	s.slots = make(chan struct{}, builds)
	s.base, s.stop = context.WithCancel(context.Background())
	return s
}

// Run cleans up after an earlier run, then keeps apps in the state people asked for until ctx ends.
// It returns when everything it started in the background has ended.
func (s *Service) Run(ctx context.Context) {
	defer context.AfterFunc(ctx, s.shutdown)()
	defer s.wg.Wait()
	defer s.shutdown()

	s.tidyOutput()
	s.spawn(s.keepEarlier) // no app waits for it
	s.recover(ctx)
	s.resumeTakeover(ctx)
	s.resumeMoved(ctx)
	close(s.ready)
	s.reconcile(ctx)
	s.spawn(s.watchChanges)
	s.spawn(s.watchVault)
	tick := time.NewTicker(s.tm.watch)
	defer tick.Stop()
	thawed, named, locks, images := time.Time{}, s.now(), s.now().Add(locksFirst-locksEvery), s.now()
	s.spawn(s.leadDue)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			s.reconcile(ctx)
			if now := s.now(); now.Sub(thawed).Abs() >= time.Minute {
				thawed = now
				s.thaw(ctx)
				if now.Sub(locks).Abs() >= locksEvery {
					locks = now
					s.spawn(s.checkLocks)
				}
			}
			if now := s.now(); now.Sub(images).Abs() >= imageRound {
				images = now
				s.spawn(s.lookAtImages)
			}
			if now := s.now(); now.Sub(named).Abs() >= roamTime {
				named = now
				s.spawn(func() { s.leadDue(); s.lookAtNames() })
			}
		case <-s.soon:
			s.reconcile(ctx)
		}
	}
}

func (s *Service) shutdown() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.stop()
}

// spawn runs fn in the background, unless Gocker is stopping.
func (s *Service) spawn(fn func()) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.wg.Go(fn)
	return true
}

// Routes implements httpx.Module.
func (s *Service) Routes(_, api *gin.RouterGroup) {
	api.GET("/apps", s.listApps)
	api.POST("/apps", httpx.Need(core.CapAppsCreate), s.createApp)
	api.GET("/apps/:id", s.getApp)
	api.PATCH("/apps/:id", s.patchApp)
	api.DELETE("/apps/:id", s.o.Confirm, s.deleteApp)
	api.GET("/apps/:id/env", s.getEnv)
	api.PUT("/apps/:id/env", s.putEnv)
	api.PUT("/apps/:id/volumes", s.putVolumes)
	api.PUT("/apps/:id/folders", httpx.Need(core.CapAll), s.o.Person, s.putFolders)
	api.GET("/apps/:id/file", s.getAppFile)
	api.GET("/apps/:id/configs", s.getConfigs)
	api.PUT("/apps/:id/configs", s.putConfigs)
	api.GET("/apps/:id/guard", s.getGuard)
	api.PATCH("/apps/:id/guard", s.patchGuard)
	api.GET("/apps/:id/notice", s.getNotice)
	api.PATCH("/apps/:id/notice", s.patchNotice)
	api.GET("/apps/:id/release", s.getRelease)
	api.PATCH("/apps/:id/release", s.patchRelease)
	api.GET("/apps/:id/previews", s.getPreviews)
	api.PUT("/apps/:id/previews", httpx.Need(core.CapAppsCreate), s.putPreviews)
	api.GET("/projects", s.listProjects)
	api.POST("/projects", httpx.Need(core.CapSettings), s.createProject)
	api.PATCH("/projects/:id", s.renameGroup(true))
	api.DELETE("/projects/:id", s.deleteGroup(true))
	api.GET("/projects/:id/env", s.getGroupEnv(true))
	api.PUT("/projects/:id/env", s.putGroupEnv(true))
	api.PUT("/projects/:id/limits", httpx.Need(core.CapSettings), s.putLimits)
	api.GET("/projects/:id/apart", s.getApart)
	api.PUT("/projects/:id/apart", s.putApart)
	api.POST("/projects/:id/environments", s.addEnvironment)
	api.PATCH("/environments/:id", s.renameGroup(false))
	api.DELETE("/environments/:id", s.deleteGroup(false))
	api.GET("/environments/:id/env", s.getGroupEnv(false))
	api.PUT("/environments/:id/env", s.putGroupEnv(false))
	api.GET("/variables", httpx.Need(core.CapSettings), s.listShared)
	api.PUT("/variables/:key", httpx.Need(core.CapSettings), s.putShared)
	api.DELETE("/variables/:key", httpx.Need(core.CapSettings), s.deleteShared)
	api.GET("/vault", httpx.Need(core.CapSettings), s.getVault)
	api.PUT("/vault", httpx.Need(core.CapSettings), s.o.Confirm, s.putVault)
	api.POST("/vault/try", httpx.Need(core.CapSettings), s.o.Confirm, s.tryVault)
	api.DELETE("/vault", httpx.Need(core.CapSettings), s.o.Confirm, s.deleteVault)
	api.POST("/apps/:id/deploy", s.deployApp)
	api.POST("/apps/:id/rollback", s.rollbackApp)
	api.GET("/apps/:id/targets", s.listTargets)
	api.POST("/apps/:id/promote", s.promoteApp)
	api.POST("/apps/:id/run", s.o.Confirm, s.runOnce)
	api.PATCH("/apps/:id/trial", s.patchTrial)
	api.POST("/apps/:id/trial/open", s.openTrial)
	api.DELETE("/apps/:id/trial", s.decideTrial("app.trial.end", s.TakeBack))
	api.POST("/apps/:id/restart", s.act("app.restart", s.Restart))
	api.POST("/apps/:id/stop", s.act("app.stop", s.Stop))
	api.POST("/apps/:id/start", s.act("app.start", s.Start))
	api.POST("/compose/read", httpx.Need(core.CapAppsCreate), s.readCompose)
	api.POST("/command/read", httpx.Need(core.CapAppsCreate), s.readCommand)
	api.POST("/movein/look", httpx.Need(core.CapSettings), httpx.Need(core.CapAppsCreate), s.lookMove)
	api.POST("/movein/bring", httpx.Need(core.CapSettings), httpx.Need(core.CapAppsCreate), s.bringMove)
	s.movedRoutes(api)
	s.takeoverRoutes(api)
	api.GET("/compose/found", httpx.Need(core.CapHostRun), s.foundProjects)
	api.GET("/apps/:id/compose", s.getCompose)
	api.PUT("/apps/:id/compose", s.putCompose)
	api.GET("/apps/:id/services", s.appServices)
	api.POST("/apps/:id/copy", httpx.Need(core.CapAppsCreate), s.duplicateApp)
	api.POST("/apps/:id/move", httpx.Need(core.CapAppsCreate), s.moveApp)
	api.GET("/apps/:id/left", s.getLeft)
	api.DELETE("/apps/:id/left", s.o.Confirm, s.deleteLeft)
	api.GET("/kept", httpx.Need(core.CapAll), s.listKept)
	api.DELETE("/kept/:id", httpx.Need(core.CapAll), s.o.Confirm, s.deleteKept)
	api.POST("/kept/:id/use", httpx.Need(core.CapAll), s.o.Confirm, s.useKept)
	api.GET("/apps/:id/deployments", s.appDeployments)
	api.GET("/apps/:id/logs", s.appLogs)
	api.GET("/apps/:id/logs/search", s.searchLogs)
	api.GET("/apps/:id/domains", s.listDomains)
	api.POST("/apps/:id/domains", s.addDomain)
	api.POST("/apps/:id/domains/ip", s.addIPName)
	api.DELETE("/apps/:id/domains/:domainId", s.deleteDomain)
	api.POST("/apps/:id/domains/:domainId/check", s.checkDomain)
	api.GET("/apps/:id/ports", s.listOpenings)
	api.POST("/apps/:id/ports", httpx.Need(core.CapNetwork), s.o.Confirm, s.addOpening)
	api.DELETE("/apps/:id/ports/:portId", s.deleteOpening)
	api.POST("/apps/:id/share", s.openShare)
	api.DELETE("/apps/:id/share", s.closeShare)
	api.GET("/deployments", s.recentDeployments)
	api.GET("/deployments/:id", s.getDeployment)
	api.GET("/deployments/:id/stream", s.streamDeployment)
	api.POST("/deployments/:id/cancel", s.cancelDeployment)
	api.POST("/deployments/:id/approve", s.approveDeployment)
	api.GET("/events", s.streamEvents)
	api.GET("/proxy", httpx.Need(core.CapSettings), s.getProxy)
	api.PUT("/proxy", httpx.Need(core.CapSettings), s.putProxy)
	api.GET("/address", httpx.Need(core.CapAppsCreate), s.getAddress)
	api.PUT("/address", httpx.Need(core.CapSettings), s.putAddress)
	api.GET("/builds", httpx.Need(core.CapServers), s.getBuilds)
	api.PUT("/builds", httpx.Need(core.CapServers), s.putBuilds)
	api.GET("/redirects", httpx.Need(core.CapSettings), s.listRedirects)
	api.POST("/redirects", httpx.Need(core.CapSettings), s.addRedirect)
	api.DELETE("/redirects/:id", httpx.Need(core.CapSettings), s.deleteRedirect)
}
