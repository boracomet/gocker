// Package share gives an app a temporary address on the internet, for showing it to somebody without a domain or an
// open port. Cloudflare's program cloudflared makes the connection from the inside ("quick tunnel"); it is a separate
// program and only runs while an address is open.
package share

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/runtime"
)

// What a person sees of an address.
const (
	Preparing  = "preparing"  // the program is being fetched
	Connecting = "connecting" // the address does not work yet, or not at the moment
	Open       = "open"       // it was reached from the internet
	Failed     = "failed"     // it is over, Problem says why
)

const maxOpen = 10 // each one is a program of its own with about 40 MB

// State is the temporary address of one app.
type State struct {
	Status  string    `json:"status"`
	URL     string    `json:"url"` // "" until Cloudflare has given one out
	Problem core.Text `json:"problem"`
	Since   int64     `json:"since"` // unix milliseconds: when somebody asked for it
}

// Options is what New needs from the other modules.
type Options struct {
	Dir     string                          // the folder of this package
	Handler func(appID string) http.Handler // answers the visitors of one app
	Names   http.Handler                    // answers the visitors of permanent tunnels, by the name they used
	Changed func(appID string)              // called after every change; may be nil
}

// timing holds every waiting time in one place, so tests can shorten them.
type timing struct {
	tick    time.Duration // between two questions while it connects
	connect time.Duration // until Cloudflare has given out an address and is connected
	reach   time.Duration // until that address works from the internet; Cloudflare has been seen to need 20 minutes and more
	try     time.Duration // between two tries to reach it, at first
	watch   time.Duration // how often an open one is checked
	lost    time.Duration // after this long without a connection the address is gone for good
	grace   time.Duration // for the program to end
}

// Service keeps the temporary addresses of all apps. They are not kept over a restart: Cloudflare gives a new
// address each time, and nobody should be online without having asked for it.
type Service struct {
	o  Options
	tm timing

	program func(ctx context.Context) (string, error)               // finds or fetches cloudflared
	reached func(ctx context.Context, host, path, want string) bool // asks for a page through the internet

	base  context.Context
	stop  context.CancelFunc
	ready chan struct{} // closed when the traces of an earlier run are gone
	wg    sync.WaitGroup

	fetching chan struct{} // one download at a time

	mu     sync.Mutex
	closed bool
	open   map[string]*address
}

// address is the work behind one State.
type address struct {
	state  State
	cancel context.CancelFunc // nil when nothing runs any more
	done   chan struct{}
}

// New builds the service. Nothing runs before Run is called.
func New(o Options) *Service {
	s := &Service{
		o: o, open: map[string]*address{}, ready: make(chan struct{}), fetching: make(chan struct{}, 1), reached: reachedFromOutside,
		tm: timing{
			tick: 500 * time.Millisecond, connect: 90 * time.Second, reach: time.Hour, try: 3 * time.Second,
			watch: 30 * time.Second, lost: 10 * time.Minute, grace: 4 * time.Second,
		},
	}
	s.program = s.findProgram
	s.base, s.stop = context.WithCancel(context.Background())
	return s
}

// Run ends what an earlier run left behind, then waits for ctx and closes every address.
func (s *Service) Run(ctx context.Context) {
	notes, _ := filepath.Glob(filepath.Join(s.o.Dir, "*.json"))
	for _, n := range notes {
		runtime.EndTool(n)
	}
	close(s.ready)
	<-ctx.Done()
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.stop()
	s.wg.Wait()
}

var (
	errTooMany = core.Conflict("too_many_shares", core.Tf(
		"At most %d temporary addresses can be open at the same time. Close one you no longer need.",
		"Aynı anda en fazla %d geçici adres açık olabilir. Artık gerekmeyen birini kapatın.", maxOpen))
	errClosing = core.Unavailable("shutting_down", core.T(
		"Gocker is restarting. Please try again in a moment.",
		"Gocker yeniden başlatılıyor. Lütfen birazdan tekrar deneyin."))
)

// Open asks for a temporary address. It returns at once; State tells how it goes. An app that has one keeps it.
func (s *Service) Open(appID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errClosing
	}
	running := 0
	for id, a := range s.open {
		if a.cancel == nil {
			continue
		}
		if id == appID {
			return nil
		}
		running++
	}
	if running >= maxOpen {
		return errTooMany
	}
	ctx, cancel := context.WithCancel(s.base)
	a := &address{state: State{Status: Preparing, Since: core.Now()}, cancel: cancel, done: make(chan struct{})}
	s.open[appID] = a
	s.wg.Go(func() {
		defer close(a.done)
		defer cancel()
		err := s.serve(ctx, appID, a)
		if ctx.Err() != nil {
			return // a person closed it, or Gocker stops
		}
		slog.Warn("temporary address ended", "app", appID, "err", err)
		s.change(appID, a, func(st *State) { st.Status, st.URL, st.Problem = Failed, "", reason(err) })
	})
	return nil
}

// Close ends an address, or forgets why there is none. It reports whether there was something to close.
func (s *Service) Close(appID string) bool {
	s.mu.Lock()
	a := s.open[appID]
	delete(s.open, appID)
	if a != nil && a.cancel != nil {
		a.cancel()
	}
	s.mu.Unlock()
	if a == nil {
		return false
	}
	<-a.done // afterwards nobody can reach the app any more
	return true
}

// Busy reports whether any temporary address is open. Its name changes when Gocker starts again.
func (s *Service) Busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.open {
		if a.cancel != nil {
			return true
		}
	}
	return false
}

// State returns nil for an app without a temporary address.
func (s *Service) State(appID string) *State {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.open[appID]
	if a == nil {
		return nil
	}
	st := a.state
	return &st
}

// change updates a state that is still wanted and tells open pages when something is different.
func (s *Service) change(appID string, a *address, set func(*State)) {
	s.mu.Lock()
	old := a.state.Status + a.state.URL
	set(&a.state)
	if a.state.Status == Failed {
		a.cancel = nil
	}
	tell := s.open[appID] == a && old != a.state.Status+a.state.URL
	s.mu.Unlock()
	if tell && s.o.Changed != nil {
		s.o.Changed(appID)
	}
}

func problem(code, en, tr string) *core.Error {
	return &core.Error{Code: code, Message: core.T(en, tr)}
}

// Why there is no address, or no longer one.
var (
	errNoAddress = problem("no_address", "Cloudflare did not give out an address. Please try again in a few minutes.",
		"Cloudflare bir adres vermedi. Lütfen birkaç dakika sonra tekrar deneyin.")
	errTooOften = problem("too_often", "Cloudflare gives out only a few addresses in a short time, and that limit is reached. Please try again in a few minutes.",
		"Cloudflare kısa sürede yalnızca birkaç adres verir ve bu sınıra ulaşıldı. Lütfen birkaç dakika sonra tekrar deneyin.")
	errNoConnection = problem("no_connection", "This machine could not connect to Cloudflare. Its network or firewall must allow outgoing connections to port 7844.",
		"Bu makine Cloudflare'e bağlanamadı. Ağın ya da güvenlik duvarının 7844 numaralı porta giden bağlantılara izin vermesi gerekir.")
	errNotReachable = problem("not_reachable", "Cloudflare gave out an address, but it did not start to work. The cause is usually on Cloudflare's side; please try again later.",
		"Cloudflare bir adres verdi ama adres çalışmaya başlamadı. Sebep genellikle Cloudflare tarafındadır; lütfen daha sonra tekrar deneyin.")
	errLost = problem("lost", "The connection to Cloudflare was gone for too long, so the address no longer exists. You can get a new one.",
		"Cloudflare bağlantısı çok uzun süre kesildi, bu yüzden adres artık yok. Yeni bir adres alabilirsiniz.")
	errEnded = problem("ended", "The program behind the address ended by itself, so the address no longer exists. You can get a new one.",
		"Adresin arkasındaki program kendiliğinden kapandı, bu yüzden adres artık yok. Yeni bir adres alabilirsiniz.")
	errNotStarted = problem("not_started", "The program cloudflared could not be started. The details are in Gocker's log.",
		"cloudflared programı başlatılamadı. Ayrıntılar Gocker günlüğünde.")
)

func reason(err error) core.Text {
	var e *core.Error
	if errors.As(err, &e) {
		return e.Message
	}
	return errNotStarted.Message
}

func (s *Service) makeDir(name string) (string, error) {
	dir := filepath.Join(s.o.Dir, name)
	return dir, os.MkdirAll(dir, 0o700)
}
