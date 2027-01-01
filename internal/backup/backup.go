// Package backup copies the panel's own data and the stored data of apps into files, every day if the
// owner likes, and puts them back.
//
// A backup is a tar.gz that starts with manifest.json, which names every other file with its size and
// SHA-256. A panel backup holds a snapshot of the database, the encryption key and the code
// that people sent for their apps. An app backup holds one tar per volume, exactly as the driver wrote it.
package backup

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/shirou/gopsutil/v4/disk"

	"github.com/boracomet/gocker/internal/calm"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// Options configures New. The command line only needs Store and DataDir, to write a panel backup.
type Options struct {
	Store    *store.Store
	Drivers  *core.Drivers
	Deployer core.Deployer
	DataDir  string
	Notify   core.Notifier
	Audit    core.Auditor
	Confirm  gin.HandlerFunc // the *confirm* rule; without it nothing can be downloaded, restored or deleted
	Person   gin.HandlerFunc // the same, but no key passes: before everything that is about the whole panel; nil = Confirm

	// Spec describes the live version of an app, secrets included. Without it no app can be packed.
	Spec func(ctx context.Context, appID string) (core.InstanceSpec, error)

	// Again ends the panel and starts it anew, for a move to or from another computer. Without it there is none.
	Again func()
	// Newcomer lets somebody with the setup code go on while nobody has an account, or answers the request itself.
	Newcomer func(c *gin.Context, token string) bool
	// Arrived is told about every app that runs here after such a move.
	Arrived func(app core.App)

	Neighbors Neighbors // for a standby, nil = none is possible
	Ports     []string  // where visitors arrive here
	Direct    bool      // these are the usual ones, 80 and 443
	Version   string    // of the program
}

var _ httpx.Module = (*Service)(nil)

// Service makes, keeps and restores backups. Only one of these jobs runs at a time.
type Service struct {
	o      Options
	st     *store.Store
	folder string

	now  func() time.Time
	free func(dir string) (uint64, error) // bytes that can still be written
	tm   timings

	slot   chan struct{} // held by the job that is running
	upload chan struct{} // held by whoever sends a file: that can take hours, and jobs go on beside it
	base   context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu        sync.Mutex
	closed    bool
	inUse     map[string]bool // backups whose files a job is working with
	restoring string          // the backup that is being put back or tried

	told map[string]time.Time // when people heard that a backup of this target failed, see news

	beside standbyState
	soon   chan struct{} // the standby should hear from us now

	leaving     *leaving  // a move to another computer that was begun
	moveProblem core.Text // why the last one did not get far

	planning sync.Mutex // held while the schedule or the storage is changed

	histories map[string]*history // by app, see moments.go

	packing *parcel       // the newest one, see takeout.go
	nudge   chan struct{} // the chosen databases changed
	copies  chan struct{} // held while the files of a database are copied

	wake    chan struct{} // something new waits for the storage
	masters masters
	outages map[string]*outage // by place, only for the loop that sends
}

// timings are the waits of a job; tests make them short.
type timings struct {
	again      time.Duration // between two attempts to stop or start an app
	stopLimit  time.Duration // how long a scheduled backup waits for a deployment to end
	startLimit time.Duration // the same before the app is started again
	startTries int           // attempts to start an app that does not come up
	bootLimit  time.Duration // how long to wait after a restart, when Docker may still be starting
	stall      time.Duration // a copy that brings nothing for this long is given up, so the app can start again
	silence    time.Duration // the same for a file that somebody sends
	retry      time.Duration // the shortest wait before the storage is asked again
	leave      time.Duration // so long the last answer has to go out before the panel ends
	look       time.Duration // between two looks at something that is starting
	wake       time.Duration // how long a database that was started for a trial may take
	moment     time.Duration // between two looks at the log of a database
	late       time.Duration // so much later than it happened something may appear in there
	stretch    time.Duration // between two beginnings of a history
	news       time.Duration // between two signs of life for the standby
	fresh      time.Duration // between two copies for it
	trouble    time.Duration // after so long people hear that it is not up to date
}

// New prepares the module and changes nothing: the command line uses it beside a running panel.
func New(o Options) *Service {
	if o.Confirm == nil {
		o.Confirm = func(c *gin.Context) { httpx.Fail(c, errConfirm) }
	}
	if o.Person == nil {
		o.Person = o.Confirm
	}
	s := &Service{
		o: o, st: o.Store, folder: filepath.Join(o.DataDir, "backups"),
		now: time.Now, free: freeSpace,
		tm: timings{
			again: 5 * time.Second, stopLimit: 30 * time.Minute, startLimit: 2 * time.Hour,
			startTries: 3, bootLimit: 10 * time.Minute, stall: 10 * time.Minute, silence: time.Minute, retry: 2 * time.Second,
			leave: 500 * time.Millisecond, look: time.Second, wake: 5 * time.Minute,
			moment: time.Minute, late: 2 * time.Second, stretch: 10 * time.Minute, news: 15 * time.Second, fresh: time.Minute, trouble: 30 * time.Minute,
		},
		slot: make(chan struct{}, 1), upload: make(chan struct{}, 1), wake: make(chan struct{}, 1), soon: make(chan struct{}, 1), inUse: map[string]bool{},
		histories: map[string]*history{}, nudge: make(chan struct{}, 1), copies: make(chan struct{}, 1),
	}
	s.base, s.cancel = context.WithCancel(context.Background())
	return s
}

func freeSpace(dir string) (uint64, error) {
	u, err := disk.Usage(dir)
	if err != nil {
		return 0, err
	}
	return u.Free, nil
}

// Run cleans up after an interrupted job, then follows the schedule until ctx ends and waits for the job
// that is running to stop.
func (s *Service) Run(ctx context.Context) {
	stop := context.AfterFunc(ctx, s.close)
	defer func() {
		stop()
		s.close() // no new job may begin once we wait for the last one
		s.wg.Wait()
	}()
	logIf("folder not created", os.MkdirAll(s.folder, 0o700)) // the free space can only be asked for a folder that exists
	s.recoverJobs(s.base)
	s.launch(s.lockUncleaned)
	s.launch(func(ctx context.Context) { calm.Keep(ctx, "sending backups away", s.send) })
	s.launch(s.arrive)
	s.launch(func(ctx context.Context) { calm.Keep(ctx, "following databases", s.followAll) })
	s.launch(func(ctx context.Context) { calm.Keep(ctx, "the standby panel", s.keepStandby) })
	for ctx.Err() == nil {
		_ = calm.Do("planned backups", func() {
			s.tick(s.base)
			s.lockUncleaned(s.base)
			s.renewTests(s.base)
		})
		wait := time.NewTimer(untilNextHour(s.now()))
		select {
		case <-ctx.Done():
		case <-wait.C:
		}
		wait.Stop()
	}
}

func (s *Service) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.cancel()
}

// launch runs a job in the background. It returns false when Gocker is about to stop.
func (s *Service) launch(job func(ctx context.Context)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.wg.Go(func() { _ = calm.Do("backups, in the background", func() { job(s.base) }) })
	return true
}

// enter counts a request as work that has to end before Gocker does.
func (s *Service) enter() (leave func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, false
	}
	s.wg.Add(1)
	return s.wg.Done, true
}

// Busy reports whether a backup is being made or put back.
func (s *Service) Busy() bool { return len(s.slot) > 0 }

// tryTake takes the only slot for jobs when it is free.
func (s *Service) tryTake() bool {
	select {
	case s.slot <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s *Service) take(ctx context.Context) error {
	select {
	case s.slot <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) give() { <-s.slot }

// hold protects a backup from being deleted while a job needs it. The returned function ends that.
func (s *Service) hold(id string) func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inUse[id] = true
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.inUse, id)
	}
}

func (s *Service) held(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inUse[id]
}

func (s *Service) setRestoring(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.restoring = id
}

func (s *Service) isRestoring(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restoring == id
}

// openFolder opens the folder that holds the backups. Everything in it is reached through the returned
// root, so a damaged file name in the database can never lead anywhere else.
func (s *Service) openFolder() (*os.Root, error) {
	if err := os.MkdirAll(s.folder, 0o700); err != nil {
		return nil, err
	}
	return os.OpenRoot(s.folder)
}

func (s *Service) notify(ctx context.Context, e core.Event) {
	if s.o.Notify == nil {
		return
	}
	e.Kind, e.Link = core.EventBackupFailed, "/backups"
	s.o.Notify.Notify(ctx, e)
}

func (s *Service) audit(ctx context.Context, p *core.Principal, action, id string, detail map[string]any) {
	if s.o.Audit != nil {
		s.o.Audit.Record(ctx, p, action, "backup", id, detail)
	}
}

func logIf(what string, err error, args ...any) {
	if err != nil {
		slog.Error("backup: "+what, append(args, "err", err)...)
	}
}
