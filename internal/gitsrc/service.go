// Package gitsrc connects Git accounts and repositories, downloads code, and notices
// when a branch moves, either from a webhook or by looking at regular intervals.
package gitsrc

import (
	"context"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// Options configures New.
type Options struct {
	Store *store.Store
	Audit core.Auditor
	// HookBase is the public address webhooks can reach, e.g. "https://hooks.example.com"; "" when there is none.
	HookBase func() string
	// DataDir is Gocker's own folder. Code that is only looked at is kept there for a moment; "" uses the system's temporary folder.
	DataDir string
	// Detect recognises the project in the folder sub of a repository that was checked out into dir.
	Detect func(ctx context.Context, dir, sub string) (Detected, error)
}

// Detected is what Options.Detect found out about a project, in the form the panel shows it.
type Detected struct {
	Language   string      `json:"detected"` // "go", "node", … or ""
	Label      string      `json:"label"`
	Dockerfile bool        `json:"dockerfile"`
	Port       int         `json:"port"`
	BuildCmd   string      `json:"buildCmd"`
	RunCmd     string      `json:"runCmd"`
	Pages      bool        `json:"pages"` // nothing has to be started: it is only web pages
	Notes      []core.Text `json:"notes"`

	Compose *compose.Outline `json:"compose"` // nil when there is no compose file
}

// Service is the Git module.
type Service struct {
	store  *store.Store
	audit  core.Auditor
	base   func() string
	detect func(ctx context.Context, dir, sub string) (Detected, error)
	gh     *github
	git    *gitHost
	now    func() time.Time

	jobs      chan pushJob
	bodies    places        // limits how many webhook bodies are in memory
	strangers places        // the same for messages to addresses that belong to no webhook
	inspector chan struct{} // limits temporary checkouts

	uploadDir string          // holds the code people sent, "" = none can be kept
	uploads   chan struct{}   // slots for receiving it
	coming    map[string]bool // uploads that are not in the database yet

	inspectDir string // holds temporary checkouts and nothing else, "" = the system's temporary folder
	sweep      sync.Once

	largeDir string       // keeps large files of Git LFS, "" = nowhere
	largeUse sync.RWMutex // read: files in it are in use; write: some of them are removed

	marked chan struct{} // there is something to tell a Git server

	following sync.Mutex // for changes of settingFollow
	allowing  sync.Mutex // for changes of settingMayRead

	mu       sync.Mutex
	deployer core.Deployer
	states   map[string]*repoState
	starts   map[string]appStart // by the random word GitHub gives back
	tokens   map[string]appToken // by account
}

var (
	_ httpx.Module       = (*Service)(nil)
	_ core.SourceFetcher = (*Service)(nil)
	_ core.CommitMarker  = (*Service)(nil)
)

// New builds the module. Call SetDeployer before Run.
func New(o Options) *Service {
	s := &Service{
		store: o.Store, audit: o.Audit, base: o.HookBase, detect: o.Detect, now: time.Now,
		jobs:      make(chan pushJob, hookQueue),
		inspector: make(chan struct{}, 2),
		uploads:   make(chan struct{}, uploadsAtOnce),
		coming:    map[string]bool{},
		states:    map[string]*repoState{},
		starts:    map[string]appStart{},
		tokens:    map[string]appToken{},
		marked:    make(chan struct{}, 1),
	}
	if o.DataDir != "" {
		s.inspectDir, s.uploadDir, s.largeDir = filepath.Join(o.DataDir, "inspect"), filepath.Join(o.DataDir, "uploads"), filepath.Join(o.DataDir, "lfs")
	}
	api := &http.Transport{
		Proxy:             http.ProxyFromEnvironment,
		DialContext:       (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2: true, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second,
		MaxIdleConnsPerHost: 2, IdleConnTimeout: time.Minute,
	}
	s.gh = newGitHub(githubAPI, api, func() time.Time { return s.now() })
	private := allowPrivateGit()
	s.git = newGitHost(guardedTransport(private), private, net.DefaultResolver.LookupNetIP)
	return s
}

// SetDeployer connects the module that carries out deployments.
func (s *Service) SetDeployer(d core.Deployer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deployer = d
}

func (s *Service) deploys() core.Deployer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deployer
}

// hookBase is the public address without a trailing slash, or "".
func (s *Service) hookBase() string {
	if s.base == nil {
		return ""
	}
	return strings.TrimRight(s.base(), "/")
}

// Routes implements httpx.Module.
func (s *Service) Routes(_, api *gin.RouterGroup) {
	api.POST("/uploads", s.receiveUpload)
	api.GET("/uploads/:id/inspect", s.inspectUpload)
	acc := api.Group("/git/accounts", httpx.Need(core.CapReposManage))
	acc.GET("", s.listAccounts)
	acc.POST("", s.addAccount)
	acc.DELETE("/:id", s.deleteAccount)
	acc.GET("/:id/repos", s.accountRepos)
	acc.PUT("/:id/follow", s.putFollow)
	app := api.Group("/git/github", httpx.Need(core.CapReposManage))
	app.POST("/start", s.startApp)
	app.POST("/finish", s.finishApp)
	app.POST("/refresh", s.refreshApps)

	api.GET("/repos", s.listRepos)
	api.POST("/repos", httpx.Need(core.CapReposManage), s.addRepo)
	api.POST("/repos/many", httpx.Need(core.CapReposManage), s.addMany)
	api.GET("/repos/:id", s.withRepo(core.LevelView, s.getRepo))
	api.PATCH("/repos/:id", s.withRepo(core.LevelManage, s.patchRepo))
	api.DELETE("/repos/:id", s.withRepo(core.LevelManage, s.deleteRepo))
	api.GET("/repos/:id/branches", s.withRepo(core.LevelView, s.listBranches))
	api.GET("/repos/:id/inspect", s.withRepo(core.LevelUse, s.inspect))
	api.POST("/repos/:id/webhook", s.withRepo(core.LevelManage, s.createWebhook))
	api.DELETE("/repos/:id/webhook", s.withRepo(core.LevelManage, s.removeWebhook))
	api.POST("/repos/:id/check", s.withRepo(core.LevelUse, s.checkNow))
	api.POST("/repos/:id/key", s.withRepo(core.LevelManage, s.renewKey))
	api.POST("/repos/:id/key/check", s.withRepo(core.LevelManage, s.checkKey))
}

// withRepo loads the repository of a route and checks the level. Without "view" the answer
// is "not found", so nobody learns which repositories exist.
func (s *Service) withRepo(want core.Level, h func(*gin.Context, repoRow)) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		have := httpx.User(c).RepoLevel(id)
		if have < core.LevelView {
			httpx.Fail(c, core.ErrNotFound)
			return
		}
		r, err := s.repo(c.Request.Context(), id)
		if err == nil && have < want {
			err = core.ErrForbidden
		}
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		h(c, r)
	}
}
