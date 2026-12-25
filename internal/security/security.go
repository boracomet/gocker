// Package security looks at the panel, the machine, the network and the apps and explains
// what to fix. It only reads: it never uses sudo and never changes anything.
package security

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/config"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

const (
	cacheFor   = 10 * time.Minute
	runLimit   = 20 * time.Second
	checkLimit = 5 * time.Second
	parallel   = 8
	ignoredKey = "security.ignored"
)

// Options configures New.
type Options struct {
	Store   *store.Store
	Drivers *core.Drivers
	Access  func() string // "local", "tunnel" or "public"
	Audit   core.Auditor
	DataDir string
	// Doors is the block of addresses in the tunnel at which devices reach the servers, "" while nobody does.
	Doors func() string
	// MailReady reports whether outgoing mail is set up. Without it that check says "unknown".
	MailReady func() bool
	// KeysKept reports whether Gocker's firewall keeps containers away from the keys of this machine.
	KeysKept func() bool
	// Servers lists the other machines apps run on.
	Servers func() []Far
}

// Service runs the checks and answers the /security routes.
type Service struct {
	o   Options
	env *env
	// listen tells where the panel itself listens and whether the proxy offers HTTPS.
	listen func() (addr string, https bool, err error)
	checks []check
	now    func() time.Time

	run     sync.Mutex // one run at a time; it also guards the cache
	cached  []Check
	checked time.Time

	farRun  sync.Mutex // like run, for the other servers
	farLast map[string]farServer

	ignore sync.Mutex // the ignore list is read, changed and written
}

// New returns the service.
func New(o Options) *Service {
	s := &Service{o: o, env: hostEnv(), now: time.Now, listen: func() (string, bool, error) {
		c, err := config.Load()
		return c.PanelAddr, c.HTTPSAddr != "off", err
	}}
	s.env.private = s.private
	if o.KeysKept != nil {
		s.env.keysKept = o.KeysKept
	}
	s.checks = slices.Concat(s.panelChecks(), s.dockerChecks(), machineChecks(o.DataDir), networkChecks())
	return s
}

// Routes implements httpx.Module.
func (s *Service) Routes(_, api *gin.RouterGroup) {
	api.GET("/security", httpx.Need(core.CapSecurity), func(c *gin.Context) { s.answer(c, false) })
	api.POST("/security/run", httpx.Need(core.CapSecurity), func(c *gin.Context) { s.answer(c, true) })
	api.POST("/security/:id/ignore", httpx.Need(core.CapSettings), func(c *gin.Context) { s.setIgnored(c, true) })
	api.DELETE("/security/:id/ignore", httpx.Need(core.CapSettings), func(c *gin.Context) { s.setIgnored(c, false) })
}

type report struct {
	Score     int         `json:"score"`
	CheckedAt int64       `json:"checkedAt"`
	Items     []Check     `json:"items"`
	Servers   []farServer `json:"servers"`
}

func (s *Service) answer(c *gin.Context, again bool) {
	r, err := s.report(c.Request.Context(), httpx.User(c), again)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, r)
}

// results returns the cached machine checks or runs them. Whoever waited for a run that
// started after they asked gets that run instead of starting another.
func (s *Service) results(ctx context.Context, again bool) ([]Check, time.Time) {
	asked := s.now()
	s.run.Lock()
	defer s.run.Unlock()
	fresh := s.cached != nil && s.now().Sub(s.checked) < cacheFor
	if !fresh || again && !s.checked.After(asked) {
		// The result is shared, so one browser leaving must not spoil it.
		s.cached = runChecks(context.WithoutCancel(ctx), s.env, s.checks)
		s.checked = s.now()
	}
	return slices.Clone(s.cached), s.checked
}

func (s *Service) report(ctx context.Context, p *core.Principal, again bool) (report, error) {
	var servers []farServer
	var both sync.WaitGroup
	both.Go(func() { servers = s.farResults(ctx, again) })
	items, at := s.results(ctx, again)
	both.Wait()
	for _, f := range servers {
		items = append(items, f.items...)
	}
	// The app checks name apps, so they are made for each person from what they may see.
	apps, err := s.appChecks(ctx, p)
	if err != nil {
		return report{}, err
	}
	items = append(items, apps...)
	ignored, err := s.ignored(ctx)
	if err != nil {
		return report{}, err
	}
	for i := range items {
		if slices.Contains(ignored, items[i].ID) {
			items[i].Status = statusIgnored
		}
	}
	return report{Score: score(items), CheckedAt: at.UnixMilli(), Items: items, Servers: servers}, nil
}

func (s *Service) ignored(ctx context.Context) ([]string, error) {
	var ids []string
	_, err := s.o.Store.Setting(ctx, ignoredKey, &ids)
	return ids, err
}

func (s *Service) known(id string) bool {
	return s.knownFar(id) || id == idAppsMemory || id == idAppsHTTPS || slices.ContainsFunc(s.checks, func(c check) bool { return c.id == id })
}

func (s *Service) setIgnored(c *gin.Context, on bool) {
	id := c.Param("id")
	if !s.known(id) {
		httpx.Fail(c, core.ErrNotFound)
		return
	}
	ctx := c.Request.Context()
	s.ignore.Lock()
	defer s.ignore.Unlock()
	ids, err := s.ignored(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	ids = slices.DeleteFunc(ids, func(v string) bool { return v == id })
	if on {
		ids = append(ids, id)
	}
	if err := s.o.Store.SetSetting(ctx, ignoredKey, ids); err != nil {
		httpx.Fail(c, err)
		return
	}
	action := "security.unignore"
	if on {
		action = "security.ignore"
	}
	s.o.Audit.Record(ctx, httpx.User(c), action, "security", id, nil)
	httpx.OK(c, nil)
}
