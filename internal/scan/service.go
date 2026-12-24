package scan

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/events"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// Options is what New needs from the other modules.
type Options struct {
	Store   *store.Store
	Source  core.SourceFetcher
	Code    core.CodeKeeper // code that people sent themselves
	Drivers *core.Drivers   // to look into the images that apps run from
	Bus     *events.Bus
	Notify  core.Notifier
	Audit   core.Auditor
	DataDir string
}

// timing holds every waiting time in one place, so tests can shorten them.
type timing struct {
	settle  time.Duration // after news about a deployment; several messages come together
	first   time.Duration // from the start to the first look at all apps
	every   time.Duration // between two of these looks
	again   time.Duration // how old an answer of osv.dev may get
	longest time.Duration // for one scan
	write   time.Duration // for saving how it ended
}

const maxQueue = 500

// Service scans the code of apps and the images they run from, one app at a time.
type Service struct {
	o   Options
	st  *store.Store
	osv *osvClient
	tm  timing
	lim limits

	wake    chan struct{} // something was added to the queue
	changed chan struct{} // look at all apps now

	mu     sync.Mutex
	queue  []string // app IDs, oldest first
	jobs   map[string]job
	active string // the app being scanned, "" while asking about packages only
}

type job int

// From the least to the most work. A job that waits is replaced only by one that does more.
const (
	jobAsk  job = iota + 1 // ask again about the packages of the last report
	jobNew                 // look at what changed since then: the code, the image or both
	jobScan                // look at everything
)

const (
	workDir  = "work"
	workName = "scan-"
)

var _ httpx.Module = (*Service)(nil)

// New builds the service. Nothing runs before Run is called.
func New(o Options) *Service {
	return &Service{
		o: o, st: o.Store, osv: newOSV(osvAddress), lim: defaultLimits,
		tm:   timing{settle: 3 * time.Second, first: time.Minute, every: time.Hour, again: 24 * time.Hour, longest: 15 * time.Minute, write: 10 * time.Second},
		wake: make(chan struct{}, 1), changed: make(chan struct{}, 1), jobs: map[string]job{},
	}
}

// Run works until ctx ends.
func (s *Service) Run(ctx context.Context) {
	news, stop := s.o.Bus.Subscribe(events.TopicPanel)
	defer stop()
	s.sweep()
	if err := s.recover(ctx); err != nil {
		slog.Error("interrupted scans not closed", "err", err)
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { s.work(ctx) })

	timer := time.NewTimer(s.tm.first)
	defer timer.Stop()
	var settled <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-news:
			// Any news is only a hint to look into the database, so a lost message does no harm.
			if m.Event == "status" && settled == nil {
				settled = time.After(s.tm.settle)
			}
		case <-settled:
			settled = nil
			s.look(ctx, false)
		case <-s.changed:
			s.look(ctx, true)
		case <-timer.C:
			s.look(ctx, true)
			timer.Reset(s.tm.every)
		}
	}
}

// look puts apps into the queue whose live version was not scanned yet. all also tries failed ones again and
// asks about packages whose last answer is old, because new holes become known every day.
func (s *Service) look(ctx context.Context, all bool) {
	set, err := s.settings(ctx)
	if err != nil {
		slog.Error("scan settings not read", "err", err)
		return
	}
	if set.AfterDeploy {
		ids, err := s.unscanned(ctx, all)
		if err != nil {
			slog.Error("apps to scan not found", "err", err)
		}
		for _, id := range ids {
			if err := s.enqueue(ctx, id, jobNew); err != nil {
				slog.Warn("scan not started", "app", id, "err", err)
			}
		}
	}
	if all && set.Online {
		ids, err := s.outdated(ctx, core.Now()-s.tm.again.Milliseconds())
		if err != nil {
			slog.Error("old package answers not found", "err", err)
		}
		for _, id := range ids {
			if err := s.enqueue(ctx, id, jobAsk); err != nil {
				slog.Warn("packages not asked about", "app", id, "err", err)
			}
		}
	}
}

var errFull = &core.Error{Status: 429, Code: "scan_queue_full", Message: core.T(
	"Many apps are waiting for a scan already. Please try again in a few minutes.",
	"Tarama için bekleyen çok sayıda uygulama var. Lütfen birkaç dakika sonra tekrar deneyin.")}

// enqueue adds a job. An app is in the queue once: the scan takes the version that is live when its turn
// comes, so a newer request is served by the one that waits.
func (s *Service) enqueue(ctx context.Context, appID string, j job) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	waiting := s.jobs[appID]
	switch {
	case waiting >= j:
		return nil
	case waiting == 0 && len(s.queue) >= maxQueue:
		return errFull
	}
	if j != jobAsk {
		if s.active == appID {
			return nil // running; when it ends, look finds out whether a newer version is live by then
		}
		if err := s.markRunning(ctx, appID); err != nil {
			return err
		}
	}
	if waiting == 0 {
		s.queue = append(s.queue, appID)
	}
	s.jobs[appID] = j
	poke(s.wake)
	return nil
}

func poke(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// next takes the oldest job.
func (s *Service) next() (appID string, j job) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active = ""
	if len(s.queue) == 0 {
		return "", 0
	}
	appID = s.queue[0]
	s.queue = slices.Delete(s.queue, 0, 1)
	j = s.jobs[appID]
	delete(s.jobs, appID)
	if j != jobAsk {
		s.active = appID
	}
	return appID, j
}

func (s *Service) work(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		}
		scanned := false
		for ctx.Err() == nil {
			id, j := s.next()
			if j == 0 {
				break
			}
			if j == jobAsk {
				s.askAgain(ctx, id)
				continue
			}
			s.scanApp(ctx, id, j == jobScan)
			scanned = true
		}
		if scanned { // a newer version may have gone live meanwhile
			s.look(ctx, false)
		}
	}
}

// recover closes scans that ended with an earlier run of Gocker.
func (s *Service) recover(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock() // requests that came in since the start must stay
	ids, err := s.ids(ctx, `SELECT app_id FROM scans WHERE status = 'running'`)
	for _, id := range ids {
		if s.jobs[id] == 0 {
			if err := s.markFailed(ctx, id, nil, errInterrupted); err != nil {
				return err
			}
		}
	}
	return err
}

// sweep removes checked-out code a crash left behind.
func (s *Service) sweep() {
	root := filepath.Join(s.o.DataDir, workDir)
	entries, _ := os.ReadDir(root) // missing when nothing was ever built
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), workName) {
			remove(filepath.Join(root, e.Name()))
		}
	}
}

func remove(dir string) {
	if err := os.RemoveAll(dir); err != nil {
		slog.Warn("checked-out code not removed, trying again at the next start", "dir", filepath.Base(dir), "err", err)
	}
}

// Routes implements httpx.Module.
func (s *Service) Routes(_, api *gin.RouterGroup) {
	api.GET("/apps/:id/scan", s.getScan)
	api.POST("/apps/:id/scan", s.startScan)
	api.POST("/apps/:id/scan/ignore", s.ignore)
	api.GET("/scans", s.listScans)
	api.GET("/scan/settings", httpx.Need(core.CapSettings), s.getSettings)
	api.PUT("/scan/settings", httpx.Need(core.CapSettings), s.putSettings)
}
