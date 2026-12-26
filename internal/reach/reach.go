// Package reach lets a program on somebody's own computer talk to an app of the panel, for example to its database.
// No port is opened for that: everything travels inside the connection to the panel, which asks who it is first.
package reach

import (
	"context"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/socket"
	"github.com/boracomet/gocker/internal/store"
)

const (
	perPerson = 48 // a database program opens several
	atAll     = 200
	noteEvery = 10 * time.Minute // one line in the activity list for all connections of a program
)

// Options is what New needs.
type Options struct {
	Store   *store.Store
	Drivers *core.Drivers
	Audit   core.Auditor
	Awake   core.Awake // wakes an app that sleeps, for as long as somebody uses it
}

// Service implements httpx.Module.
type Service struct {
	o     Options
	pulse time.Duration

	mu    sync.Mutex
	open  map[string]int // connections by person
	total int
	noted map[string]time.Time // by person and app
}

func New(o Options) *Service {
	return &Service{o: o, pulse: socket.Pulse, open: map[string]int{}, noted: map[string]time.Time{}}
}

func (s *Service) Routes(_, api *gin.RouterGroup) {
	api.GET("/apps/:id/connect", s.connect)
}

var (
	errNoPort = core.Conflict("no_port", core.T(
		"This app listens on no port, so there is nothing to connect to.", "Bu uygulama hiçbir portu dinlemiyor, bu yüzden bağlanılacak bir şey yok."))
	errNotRunning = core.Conflict("not_running", core.T("The app is not running. Start it and try again.", "Uygulama çalışmıyor. Başlatıp yeniden deneyin."))
	errTooMany    = core.Conflict("too_many_connections", core.T(
		"Too many connections are open. Close some in your program and try again.", "Çok fazla bağlantı açık. Programınızda birkaçını kapatıp yeniden deneyin."))
)

// app returns the app of a request if the person may reach it. It takes the same right as changing the app, because
// what answers there does not ask who somebody is, or only for a password that this right shows anyway.
func (s *Service) app(c *gin.Context) (a core.App, err error) {
	p := httpx.User(c)
	if a, err = s.o.Store.App(c.Request.Context(), c.Param("id")); err != nil {
		return a, err
	}
	switch {
	case p.LevelOn(a) < core.LevelView:
		return a, core.ErrNotFound
	case !mayReach(p, a):
		return a, core.ErrForbidden
	case a.Port == 0:
		return a, errNoPort
	}
	return a, nil
}

func mayReach(p *core.Principal, a core.App) bool {
	return p.LevelOn(a) >= core.LevelManage && !p.ReadOnly
}

// address finds where an app answers; during a deployment the version that visitors see.
func (s *Service) address(ctx context.Context, a core.App) (string, error) {
	drv := s.o.Drivers.Get(a.Place())
	if drv == nil {
		return "", errNotRunning
	}
	list, err := drv.List(ctx)
	if err != nil {
		return "", err
	}
	addr := ""
	for _, in := range list {
		if in.AppID == a.ID && in.Running && in.Addr != "" && (addr == "" || in.DeploymentID == a.CurrentID) {
			addr = in.Addr
		}
	}
	if addr == "" {
		return "", errNotRunning
	}
	return addr, nil
}

// connect joins the caller with the port of an app. Without the wish to become a WebSocket it only tells whether that
// would work.
func (s *Service) connect(c *gin.Context) {
	ctx, p := c.Request.Context(), httpx.User(c)
	a, err := s.app(c)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	done, err := s.o.Awake.Keep(ctx, a.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	defer done()
	addr, err := s.address(ctx, a)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if !strings.EqualFold(c.GetHeader("Upgrade"), "websocket") {
		httpx.OK(c, gin.H{"port": a.Port})
		return
	}
	if !s.enter(p.UserID) {
		httpx.Fail(c, errTooMany)
		return
	}
	defer s.leave(p.UserID)
	to, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		httpx.Fail(c, errNotRunning.With(err))
		return
	}
	defer to.Close()
	conn, err := socket.Accept(c.Writer, c.Request) // refuses pages of other sites
	if err != nil {
		return // it has answered
	}
	defer conn.CloseNow()
	if s.first(p.UserID + " " + a.ID) {
		s.o.Audit.Record(context.WithoutCancel(ctx), p, "app.connect", "app", a.ID, map[string]any{"name": a.Name})
	}
	httpx.StillOn(c, s.o.Store.App, a.ID, func(a core.App) bool { return mayReach(p, a) })
	s.join(c, conn, to)
}

func (s *Service) join(c *gin.Context, conn *socket.Conn, to net.Conn) {
	ctx := c.Request.Context()
	err := conn.Join(ctx, to, s.pulse, func() bool { return httpx.Still(c) })
	if err != nil && ctx.Err() == nil {
		slog.Debug("connection to an app ended", "err", err)
	}
}

func (s *Service) enter(user string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open[user] >= perPerson || s.total >= atAll {
		return false
	}
	s.open[user]++
	s.total++
	return true
}

func (s *Service) leave(user string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.total--
	if s.open[user]--; s.open[user] <= 0 {
		delete(s.open, user)
	}
}

// first tells whether a connection is worth a line in the activity list.
func (s *Service) first(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, at := range s.noted {
		if now.Sub(at) > noteEvery {
			delete(s.noted, k)
		}
	}
	_, known := s.noted[key]
	s.noted[key] = now
	return !known
}
