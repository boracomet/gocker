// Package engine opens the program that runs containers on this machine, or installs it, so that nobody has to leave
// the panel for it. What the makers want to know (their terms, a password) they ask in their own windows.
package engine

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// Driver is Docker on this machine.
type Driver interface {
	Status(ctx context.Context) core.DriverStatus
	Bound() string // the address it uses since it first answered, or ""
}

type Options struct {
	Driver  Driver
	Audit   core.Auditor
	Confirm gin.HandlerFunc
	DataDir string
	Fixed   bool // somebody set the address of the engine by hand, so another one would not help
	Hidden  bool // Gocker runs where nobody sees a window, as a service on Windows does
}

type Service struct {
	o            Options
	goos, goarch string
	root         bool
	apps         string // where programs lie on a Mac
	home         string
	client       *http.Client
	exec         func(ctx context.Context, out *job, env []string, name string, args ...string) error
	pause, limit time.Duration // between two looks at the engine, and how long it may take to answer

	mu  sync.Mutex
	run context.Context
	job *job
	wg  sync.WaitGroup
}

func New(o Options) *Service {
	home, _ := os.UserHomeDir()
	return &Service{
		o: o, goos: goruntime.GOOS, goarch: goruntime.GOARCH, root: os.Geteuid() == 0, apps: "/Applications", home: home,
		client: &http.Client{CheckRedirect: onlyHTTPS}, exec: command, pause: 2 * time.Second, limit: 10 * time.Minute,
	}
}

// Run lets work happen until ctx ends.
func (s *Service) Run(ctx context.Context) {
	s.sweep(ctx)
	s.mu.Lock()
	s.run = ctx
	s.mu.Unlock()
	<-ctx.Done()
	s.wg.Wait()
}

func (s *Service) Routes(_, api *gin.RouterGroup) {
	g := api.Group("/engine", httpx.Need(core.CapAll))
	g.GET("", s.get)
	g.POST("/open", s.open)
	g.POST("/install", s.o.Confirm, s.install)
	g.DELETE("/job", s.cancel)
}

// choice is one program that could run containers here.
type choice struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Installed bool      `json:"installed"`
	About     core.Text `json:"about"` // what happens when somebody installs it
	Terms     core.Text `json:"terms"` // who may use it for free
	TermsURL  string    `json:"termsUrl"`

	open, install func(ctx context.Context, j *job) error
}

type view struct {
	Available bool     `json:"available"`
	Choices   []choice `json:"choices"`
	Job       *jobView `json:"job"`
}

func (s *Service) look(ctx context.Context) view {
	v := view{Choices: []choice{}}
	s.mu.Lock()
	if s.job != nil { // before the engine is asked: work that has ended well must not stand beside an engine that is missing
		v.Job = s.job.view()
	}
	s.mu.Unlock()
	st := s.o.Driver.Status(ctx)
	if v.Available = st.Available; !v.Available {
		v.Choices = append(v.Choices, s.choices(st.State)...)
	}
	return v
}

func (s *Service) get(c *gin.Context) { httpx.OK(c, s.look(c.Request.Context())) }

func (s *Service) open(c *gin.Context)    { s.begin(c, "open") }
func (s *Service) install(c *gin.Context) { s.begin(c, "install") }

var (
	errBusy    = core.Conflict("already_running", core.T("This is already running.", "Bu zaten çalışıyor."))
	errChanged = core.Conflict("engine_changed", core.T("Something has changed here in the meantime. Load the page again.", "Burada bu arada bir şey değişti. Sayfayı yenileyin."))
	errStopped = core.Conflict("engine_stopped", core.T("Stopped.", "Durduruldu."))
)

func (s *Service) begin(c *gin.Context, kind string) {
	var in struct {
		ID string `json:"id"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	choices := s.look(c.Request.Context()).Choices
	at := slices.IndexFunc(choices, func(x choice) bool { return x.ID == in.ID && x.Installed == (kind == "open") })
	if at < 0 {
		httpx.Fail(c, errChanged)
		return
	}
	x := choices[at]
	work := x.open
	if kind == "install" {
		work = x.install
	}
	if err := s.launch(&job{kind: kind, id: x.ID, name: x.Name}, work); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(c.Request.Context(), httpx.User(c), "engine."+kind, "engine", x.ID, map[string]any{"name": x.Name})
	httpx.OK(c, s.look(c.Request.Context()))
}

func (s *Service) launch(j *job, work func(context.Context, *job) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.job != nil && s.job.view().Running {
		return errBusy
	}
	if s.run == nil || s.run.Err() != nil {
		return core.ErrNotFound // Gocker is stopping
	}
	ctx, cancel := context.WithTimeout(s.run, 90*time.Minute)
	j.running, j.cancel = true, cancel
	s.job = j
	s.wg.Go(func() {
		defer cancel()
		err := work(ctx, j)
		if err == nil {
			err = s.wait(ctx, j)
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			err = errStopped
		}
		if err != nil {
			slog.Warn("container engine is not ready", "engine", j.id, "kind", j.kind, "err", err)
		}
		j.end(err)
	})
	return nil
}

// cancel ends a download or the waiting. What a person sees in the window of the program stays theirs.
func (s *Service) cancel(c *gin.Context) {
	s.mu.Lock()
	j := s.job
	s.mu.Unlock()
	if j != nil {
		j.cancel()
	}
	httpx.OK(c, gin.H{})
}

// wait looks until the engine answers. The first start takes long, and the program asks its owner a few things.
func (s *Service) wait(ctx context.Context, j *job) error {
	switch s.goos {
	case "darwin", "windows":
		j.say(core.Tf("%s is starting. The first time it shows its terms and may ask for the password of the computer: look at its window there.",
			"%s açılıyor. İlk açılışta şartlarını gösterir ve bilgisayarın parolasını isteyebilir: oradaki penceresine bakın.", j.name))
	default:
		j.say(core.Tf("%s is starting…", "%s açılıyor…", j.name))
	}
	ctx, cancel := context.WithTimeout(ctx, s.limit)
	defer cancel()
	for {
		st := s.o.Driver.Status(ctx)
		if st.Available {
			return nil
		}
		select {
		case <-ctx.Done():
			return core.Unavailable("engine_silent", core.Join(" ", core.Tf("%s does not answer yet.", "%s henüz yanıt vermiyor.", j.name), st.Problem, st.Fix))
		case <-time.After(s.pause):
		}
	}
}

// job is the work the page reads along.
type job struct {
	kind, id, name string
	cancel         context.CancelFunc

	mu          sync.Mutex
	running     bool
	step        core.Text
	done, total int64
	out         bytes.Buffer
	problem     core.Text
}

type jobView struct {
	Kind    string    `json:"kind"` // "open", "install"
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Running bool      `json:"running"`
	Step    core.Text `json:"step"`
	Done    int64     `json:"done"` // bytes, while something is downloaded
	Total   int64     `json:"total"`
	Problem core.Text `json:"problem"` // only when it ended without success
	Output  string    `json:"output"`  // what the tools said
}

func (j *job) view() *jobView {
	j.mu.Lock()
	defer j.mu.Unlock()
	return &jobView{j.kind, j.id, j.name, j.running, j.step, j.done, j.total, j.problem, strings.ToValidUTF8(j.out.String(), "")}
}

func (j *job) say(step core.Text) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.step, j.done, j.total = step, 0, 0
}

func (j *job) end(err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.running, j.done, j.total = false, 0, 0
	if err == nil {
		return
	}
	j.problem = core.T("It did not work. What the tools of this machine said is below.", "Olmadı. Bu makinedeki araçların söylediği aşağıda.")
	if e := (*core.Error)(nil); errors.As(err, &e) {
		j.problem = e.Message
	} else if j.out.Len() == 0 {
		j.out.WriteString(err.Error())
	}
}

func (j *job) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.out.Write(p)
	if over := j.out.Len() - 64<<10; over > 0 {
		j.out.Next(over)
	}
	return len(p), nil
}

func command(ctx context.Context, out *job, env []string, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.WaitDelay = 5 * time.Second
	for _, v := range core.Environ() {
		if !strings.HasPrefix(v, "GOCKER_") { // passwords can be in there
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.Env = append(cmd.Env, env...)
	return cmd.Run()
}
