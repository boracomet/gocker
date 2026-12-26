// Package terminal opens a command line in the browser: inside an app's container, or on the machine itself.
package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/metrics"
	"github.com/boracomet/gocker/internal/socket"
	"github.com/boracomet/gocker/internal/store"
)

const (
	settingMachine = "terminal.machine"

	perPerson  = 8
	atAll      = 32
	ticketLife = 30 * time.Second
	idle       = 30 * time.Minute
)

// Options is what New needs.
type Options struct {
	Store   *store.Store
	Drivers *core.Drivers
	Audit   core.Auditor
	Confirm gin.HandlerFunc
	Servers Servers    // nil = there are none
	Awake   core.Awake // wakes an app that sleeps, for as long as somebody uses it

	// For the greeting. What is nil is not told.
	Metrics Metrics
	Tally   func(ctx context.Context, server string) (all, running, broken int, err error) // the apps of a machine, "" is this one
}

// Metrics knows how this machine and the apps are doing.
type Metrics interface {
	Machine(ctx context.Context) core.MachineState
	AppUsage() []metrics.AppUsage
}

// Servers are the other machines on which a command line can be opened.
type Servers interface {
	Name(id string) string // "" when there is no such server
	Shell(ctx context.Context, id string, s core.ExecSpec) (int, error)
	Machine(id string) (state core.MachineState, ok bool)
}

// Service implements httpx.Module.
type Service struct {
	o       Options
	machine func(ctx context.Context, s core.ExecSpec) (int, error) // the shell of the machine
	idle    time.Duration

	mu      sync.Mutex
	tickets map[string]ticket
	open    map[string]int // sessions by person
	total   int
}

// ticket lets a page open one connection. A WebSocket cannot carry the header that proves a request came from our own
// page, so that proof is given before, when the ticket is handed out.
type ticket struct {
	user, session string
	app           *core.App // nil is a machine
	service       string    // of that app
	server        string    // which one, "" is this one
	until         time.Time
}

// mayOpen tells why p may not open a terminal in a, nil when they may.
func mayOpen(p *core.Principal, a core.App) error {
	switch l := p.LevelOn(a); {
	case l < core.LevelView:
		return core.ErrNotFound
	case l < core.LevelManage: // who may change the app could run the same commands with a new version of it
		return core.ErrForbidden
	case a.OnMachine() && !p.Can(core.CapHostRun): // from such a container the way to the machine is short
		return core.ErrForbidden
	}
	return nil
}

// Busy reports whether somebody works in a terminal.
func (s *Service) Busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.total > 0
}

func New(o Options) *Service {
	return &Service{o: o, machine: machineShell, idle: idle, tickets: map[string]ticket{}, open: map[string]int{}}
}

func (s *Service) Routes(_, api *gin.RouterGroup) {
	g := api.Group("/terminal")
	g.GET("", httpx.Need(core.CapAll), s.status)
	g.PUT("", httpx.Need(core.CapAll), s.o.Confirm, s.allow)
	g.POST("/tickets", s.o.Confirm, s.ticket)
	g.GET("/ws", s.serve)
}

func (s *Service) allowed(ctx context.Context) (bool, error) {
	var on bool
	_, err := s.o.Store.Setting(ctx, settingMachine, &on)
	return on, err
}

func (s *Service) status(c *gin.Context) {
	on, err := s.allowed(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	name, all := whoami()
	httpx.OK(c, gin.H{"machine": on, "user": name, "everything": all})
}

func (s *Service) allow(c *gin.Context) {
	var in struct {
		Machine bool `json:"machine"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	if err := s.o.Store.SetSetting(ctx, settingMachine, in.Machine); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "terminal.allow", "settings", "terminal", map[string]any{"machine": in.Machine})
	httpx.OK(c, nil)
}

var (
	errOff = core.Conflict("terminal_off", core.T(
		"The terminal of the machine is switched off. An owner or administrator can switch it on.",
		"Makinenin terminali kapalı. Bir sahip ya da yönetici açabilir."))
	errNoContainer = core.Conflict("no_container", core.T(
		"This app runs directly on the machine, so there is no container to look into.",
		"Bu uygulama doğrudan makinede çalışıyor; içine bakılacak bir konteyner yok."))
	errNotRunning = core.Conflict("not_running", core.T("The app is not running. Start it and try again.", "Uygulama çalışmıyor. Başlatıp yeniden deneyin."))
	errTooMany    = core.Conflict("too_many_terminals", core.T("Too many terminals are open. Close one and try again.", "Çok fazla terminal açık. Birini kapatıp yeniden deneyin."))
	errTicket     = &core.Error{Status: 403, Code: "bad_ticket", Message: core.T("This terminal can no longer be opened. Try again.", "Bu terminal artık açılamaz. Yeniden deneyin.")}
)

func (s *Service) ticket(c *gin.Context) {
	var in struct {
		AppID   string `json:"appId"`   // "" is a machine
		Server  string `json:"server"`  // which one, "" is this one
		Service string `json:"service"` // of an app of several containers, "" is the one that answers the visitors
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx, p := c.Request.Context(), httpx.User(c)
	t := ticket{server: in.Server, service: in.Service, user: p.UserID, session: p.SessionID, until: time.Now().Add(ticketLife)}
	err := func() error {
		if in.AppID == "" {
			if !p.Can(core.CapAll) {
				return core.ErrForbidden
			}
			if in.Server != "" { // the panel's key opens that machine anyway, so there is no switch for it
				if s.o.Servers == nil || s.o.Servers.Name(in.Server) == "" {
					return core.ErrNotFound
				}
				return nil
			}
			on, err := s.allowed(ctx)
			if err == nil && !on {
				err = errOff
			}
			return err
		}
		a, err := s.o.Store.App(ctx, in.AppID)
		if err != nil {
			return err
		}
		if err := mayOpen(p, a); err != nil {
			return err
		}
		if _, ok := s.o.Drivers.Get(a.Place()).(core.Execer); !ok {
			return errNoContainer
		}
		if in.Service != "" && (a.Driver != core.DriverCompose || !compose.ServiceName.MatchString(in.Service)) {
			return core.ErrNotFound
		}
		done, err := s.o.Awake.Keep(ctx, a.ID)
		if err != nil {
			return err
		}
		defer done()
		_, err = s.instance(ctx, a)
		t.app = &a
		return err
	}()
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	id := core.NewID("tkt")
	s.mu.Lock()
	for k, v := range s.tickets {
		if time.Now().After(v.until) {
			delete(s.tickets, k)
		}
	}
	if s.open[t.user] >= perPerson || s.total >= atAll || len(s.tickets) >= 4*atAll {
		err = errTooMany
	} else {
		s.tickets[id] = t
	}
	s.mu.Unlock()
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"ticket": id})
}

// instance finds the running container of an app; during a deployment the one that visitors see.
func (s *Service) instance(ctx context.Context, a core.App) (string, error) {
	list, err := s.o.Drivers.Get(a.Place()).List(ctx)
	if err != nil {
		return "", err
	}
	id := ""
	for _, in := range list {
		if in.AppID == a.ID && (in.Running || a.Driver == core.DriverCompose) && (id == "" || in.DeploymentID == a.CurrentID) {
			id = in.ID
		}
	}
	if id == "" {
		return "", errNotRunning
	}
	return id, nil
}

// enter uses up a ticket and counts the session. It must be left again.
func (s *Service) enter(id string, p *core.Principal) (ticket, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tickets[id]
	delete(s.tickets, id)
	if !ok || time.Now().After(t.until) || t.user != p.UserID || t.session != p.SessionID {
		return t, errTicket
	}
	if s.open[t.user] >= perPerson || s.total >= atAll {
		return t, errTooMany
	}
	s.open[t.user]++
	s.total++
	return t, nil
}

func (s *Service) leave(user string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.total--
	if s.open[user]--; s.open[user] <= 0 {
		delete(s.open, user)
	}
}

// hello is the first message of the page, note any later one that is not typed text.
type hello struct {
	Ticket string `json:"ticket"`
	core.TermSize
}

// bye tells the page how it ended.
type bye struct {
	End  string `json:"end"`
	Code int    `json:"code"`
}

func (s *Service) serve(c *gin.Context) {
	p := httpx.User(c)
	conn, err := socket.Accept(c.Writer, c.Request) // refuses pages of other sites
	if err != nil {
		return // it has answered
	}
	defer conn.CloseNow()
	// Two contexts, because a read whose context ends takes the connection with it, and the page should still hear why
	// its shell was ended.
	line := c.Request.Context()
	ctx, cancel := context.WithCancelCause(line)
	defer cancel(nil)
	conn.SetReadLimit(64 << 10)

	first, done := context.WithTimeout(line, 10*time.Second)
	kind, raw, err := conn.Read(first)
	done()
	var hi hello
	if err != nil || kind != websocket.MessageText || json.Unmarshal(raw, &hi) != nil {
		return
	}
	say := func(v any) error {
		raw, _ := json.Marshal(v)
		wctx, done := context.WithTimeout(line, 20*time.Second)
		defer done()
		return conn.Write(wctx, websocket.MessageText, raw)
	}
	finish := func(code int, err error) {
		b := bye{Code: code}
		if err != nil {
			b.End = httpx.Message(err).In(p.Locale)
		}
		_ = say(b)
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}
	t, err := s.enter(hi.Ticket, p)
	if err != nil {
		finish(-1, err)
		return
	}
	defer s.leave(t.user)
	if t.app != nil {
		httpx.StillOn(c, s.o.Store.App, t.app.ID, func(a core.App) bool { return mayOpen(p, a) == nil })
	}

	var last atomic.Int64 // when something was typed or shown
	touch := func() { last.Store(time.Now().UnixNano()) }
	touch()
	in, typed := io.Pipe()
	defer in.Close()
	sizes := make(chan core.TermSize, 1)
	go func() {
		defer cancel(errGone)
		defer typed.Close()
		for {
			kind, raw, err := conn.Read(line)
			if err != nil {
				return
			}
			if kind == websocket.MessageBinary {
				touch()
				if _, err := typed.Write(raw); err != nil {
					return
				}
				continue
			}
			var size core.TermSize
			if json.Unmarshal(raw, &size) == nil && size.Rows > 0 && size.Cols > 0 {
				select { // only the newest counts
				case <-sizes:
				default:
				}
				sizes <- limit(size)
			}
		}
	}()
	go func() {
		tick := time.NewTicker(socket.Pulse)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			switch {
			case !httpx.Still(c):
				cancel(errRights)
			case time.Since(time.Unix(0, last.Load())) > s.idle:
				cancel(errIdle)
			case conn.Nudge(websocket.MessageText, []byte("{}")) != nil: // also keeps routers in between from forgetting the connection
				cancel(errGone)
			}
		}
	}()

	begin, target, name := time.Now(), "machine", ""
	if t.app != nil {
		target, name = t.app.ID, t.app.Name
	} else if t.server != "" {
		target, name = t.server, s.o.Servers.Name(t.server)
	}
	log := func(what string, more map[string]any) {
		kind := "app"
		if t.server != "" {
			kind = "server"
		} else if t.app == nil {
			kind = "settings"
		}
		detail := map[string]any{"name": name}
		for k, v := range more {
			detail[k] = v
		}
		s.o.Audit.Record(context.WithoutCancel(ctx), p, what, kind, target, detail)
	}
	log("terminal.open", nil)
	spec := core.ExecSpec{Stdin: in, TTY: true, Size: limit(hi.TermSize), Resize: sizes}
	spec.Stdout = s.greet(ctx, t, p.Locale, spec.Size, out{ctx, conn, touch})
	code, err := s.shell(ctx, t, spec)
	why := context.Cause(ctx)
	if errors.Is(why, errGone) {
		err = nil
	} else if why != nil {
		err = why
	}
	log("terminal.close", map[string]any{"seconds": int(time.Since(begin).Seconds())})
	if err != nil && !isKnown(err) {
		slog.Warn("terminal ended", "target", target, "err", err)
	}
	finish(code, err)
}

var (
	errGone   = errors.New("the page is gone")
	errIdle   = core.Conflict("terminal_idle", core.T("Closed, because nothing happened for half an hour.", "Yarım saattir bir şey olmadığı için kapatıldı."))
	errRights = core.Conflict("rights_changed", core.T("Closed, because what you may do has changed.", "Yapabilecekleriniz değiştiği için kapatıldı."))
)

func isKnown(err error) bool { var e *core.Error; return errors.As(err, &e) }

func (s *Service) shell(ctx context.Context, t ticket, spec core.ExecSpec) (int, error) {
	if t.server != "" {
		return s.o.Servers.Shell(ctx, t.server, spec)
	}
	if t.app == nil {
		if on, err := s.allowed(ctx); err != nil {
			return -1, err
		} else if !on {
			return -1, errOff
		}
		return s.machine(ctx, spec)
	}
	done, err := s.o.Awake.Keep(ctx, t.app.ID)
	if err != nil {
		return -1, err
	}
	defer done()
	id, err := s.instance(ctx, *t.app)
	if err != nil {
		return -1, err
	}
	if t.service != "" {
		id += "/" + t.service
	}
	spec.Cmd = []string{"/bin/sh", "-c", "if command -v bash >/dev/null 2>&1; then exec bash; else exec sh; fi"}
	spec.Env = []string{"TERM=xterm-256color"}
	code, err := s.o.Drivers.Get(t.app.Place()).(core.Execer).Exec(ctx, id, spec)
	if err == nil && (code == 126 || code == 127) {
		err = core.Conflict("no_shell", core.T(
			"This container has no command line. Very small images leave it out.", "Bu konteynerde komut satırı yok. Çok küçük imajlarda bulunmaz."))
	}
	return code, err
}

func limit(s core.TermSize) core.TermSize {
	if s.Rows == 0 || s.Cols == 0 {
		return core.TermSize{Rows: 24, Cols: 80}
	}
	return core.TermSize{Rows: min(s.Rows, 500), Cols: min(s.Cols, 1000)}
}

// out sends what the program prints to the page. The program waits for as long as the page takes nothing, for example
// while the computer sleeps.
type out struct {
	ctx   context.Context
	conn  *socket.Conn
	touch func()
}

func (o out) Write(p []byte) (int, error) {
	o.touch()
	n := len(p)
	for part := range slices.Chunk(p, 32<<10) {
		if err := o.conn.Write(o.ctx, websocket.MessageBinary, part); err != nil {
			return 0, err
		}
	}
	return n, nil
}
