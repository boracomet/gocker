// Package tasks runs commands inside the containers of apps at chosen times.
package tasks

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store"
)

// How a run can end.
const (
	runRunning     = "running"
	runOK          = "ok"
	runFailed      = "failed"
	runTimeout     = "timeout"
	runStopped     = "stopped"     // by a person
	runSkipped     = "skipped"     // the one before still ran, or the app is stopped
	runInterrupted = "interrupted" // Gocker ended
)

const (
	perApp    = 50
	keepRuns  = 30
	maxOutput = 64 << 10
	parallel  = 8
	late      = 10 * time.Minute // a machine that slept does not run everything it missed
	comingUp  = 5 * time.Minute  // for the apps, after a start of Gocker; often the whole machine has just started
	maxLost   = 100              // runs in memory that the database could not take yet
)

type task struct {
	ID        string `json:"id"`
	AppID     string `json:"-"`
	Name      string `json:"name"`
	Command   string `json:"command"`
	Service   string `json:"service"` // of a project of several containers, "" is the one that answers the visitors
	Schedule  string `json:"schedule"`
	Timeout   int    `json:"timeout"` // seconds
	Enabled   bool   `json:"enabled"`
	CreatedAt int64  `json:"createdAt"`

	next       int64 // as saved, for the next start of Gocker
	unreadable bool  // its command cannot be opened with the key of this panel
}

type record struct {
	ID        string    `json:"id"`
	Status    string    `json:"status"`
	ByHand    bool      `json:"byHand"`
	Code      int       `json:"code"` // of the command, when it ended by itself
	Problem   core.Text `json:"problem"`
	StartedAt int64     `json:"startedAt"`
	EndedAt   int64     `json:"endedAt"`
}

// Options is what New needs.
type Options struct {
	Store   *store.Store
	Drivers *core.Drivers
	Notify  core.Notifier
	Audit   core.Auditor
	// Lines returns a writer that gives out clean lines without the secrets of an app; Close gives out the last one.
	Lines func(ctx context.Context, appID string, emit func(line string)) (io.WriteCloser, error)
	Awake core.Awake // wakes an app that sleeps, for as long as somebody uses it
}

// Service implements httpx.Module.
type Service struct {
	o    Options
	st   *store.Store
	now  func() time.Time
	wake chan struct{}
	room chan struct{}

	again time.Duration // until the next look at something that did not work

	mu    sync.Mutex
	base  context.Context // ends with Gocker; nil before Run
	began time.Time
	busy  map[string]context.CancelCauseFunc
	lost  []ended
	wg    sync.WaitGroup
}

// ended is a run the database could not take yet, for example because the disk is full.
type ended struct {
	task   string
	r      record
	output string
}

func New(o Options) *Service {
	return &Service{o: o, st: o.Store, now: time.Now, again: 10 * time.Second, wake: make(chan struct{}, 1), room: make(chan struct{}, parallel), busy: map[string]context.CancelCauseFunc{}}
}

var (
	errGocker  = errors.New("gocker ends")
	errByHand  = errors.New("stopped by a person")
	errTooLong = errors.New("too long")

	textNotRunning = core.T("The app was not running.", "Uygulama çalışmıyordu.")
	textStoppedApp = core.T("The app is stopped.", "Uygulama durdurulmuş.")
	textStillRuns  = core.T("The run before it had not ended yet.", "Bir önceki çalışma henüz bitmemişti.")
	textMissed     = core.T("This machine or Gocker was not running at that time.", "O saatte bu makine ya da Gocker çalışmıyordu.")
	textUnreadable = core.T("The command of this task cannot be read any more. Type it again and save the task.", "Bu görevin komutu artık okunamıyor. Komutu yeniden yazıp görevi kaydedin.")
	textNoShell    = core.T("The command was not found in the container. Very small images have no command line at all.", "Komut konteynerde bulunamadı. Çok küçük imajlarda komut satırı hiç bulunmaz.")
	textFailed     = core.T("The command could not be run.", "Komut çalıştırılamadı.")
)

// Run waits for the next time and starts what is due.
func (s *Service) Run(ctx context.Context) {
	base, end := context.WithCancelCause(context.WithoutCancel(ctx))
	if _, err := s.st.DB.ExecContext(ctx, `UPDATE task_runs SET status=?, ended_at=? WHERE status=?`, runInterrupted, s.now().UnixMilli(), runRunning); err != nil {
		slog.Error("tasks: old runs not closed", "err", err)
	}
	s.mu.Lock()
	s.base, s.began = base, s.now()
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.base = nil // nothing new
		s.mu.Unlock()
		end(errGocker)
		s.wg.Wait()
		s.saveLost(context.WithoutCancel(ctx))
	}()
	type plan struct {
		line string
		at   time.Time
	}
	plans := map[string]plan{}
	for {
		now := s.now()
		list, err := s.list(ctx, `WHERE enabled=1`)
		if err != nil && ctx.Err() == nil {
			slog.Error("tasks not read", "err", err)
		}
		s.saveLost(ctx)
		wait := time.Minute // the clock may be set, and a sleeping machine stops timers
		if err == nil {
			known := plans
			plans = make(map[string]plan, len(list))
			for _, t := range list {
				p, old := known[t.ID]
				if p.line != t.Schedule {
					p = plan{line: t.Schedule}
				}
				if was := time.UnixMilli(t.next); !old && t.next > 0 && !was.After(now) { // it was due while Gocker did not run
					p.at = was.In(now.Location())
				}
				if !p.at.IsZero() && !p.at.After(now) {
					if now.Sub(p.at) < late {
						s.start(t, false, "")
					} else {
						at := p.at.UnixMilli()
						s.finish(ctx, ended{t.ID, record{ID: core.NewID("run"), Status: runSkipped, Problem: textMissed, StartedAt: at, EndedAt: at}, ""})
					}
					p.at = time.Time{}
				}
				if c, err := parse(t.Schedule); err == nil && (p.at.IsZero() || p.at.Sub(now) > time.Hour) { // again when far away: the clock may have been set back
					p.at = c.next(now)
				}
				if !p.at.IsZero() {
					wait = min(wait, p.at.Sub(now))
					s.saveNext(ctx, t, p.at)
				}
				plans[t.ID] = p
			}
		}
		if s.losing() {
			wait = min(wait, s.again)
		}
		timer := time.NewTimer(max(wait, 10*time.Millisecond))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// Busy reports whether a task runs.
func (s *Service) Busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.busy) > 0
}

func (s *Service) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// start runs a task in the background and reports whether it could begin.
func (s *Service) start(t task, byHand bool, id string) bool {
	if id == "" {
		id = core.NewID("run")
	}
	s.mu.Lock()
	base := s.base
	_, runs := s.busy[t.ID]
	if base == nil || runs {
		s.mu.Unlock()
		if runs && !byHand {
			s.save(context.Background(), t, record{ID: id, Status: runSkipped, Problem: textStillRuns, StartedAt: s.now().UnixMilli(), EndedAt: s.now().UnixMilli()})
		}
		return false
	}
	ctx, stop := context.WithCancelCause(base)
	s.busy[t.ID] = stop
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		defer stop(nil)
		defer func() {
			s.mu.Lock()
			delete(s.busy, t.ID)
			s.mu.Unlock()
		}()
		s.run(ctx, t, id, byHand)
	}()
	return true
}

func (s *Service) run(ctx context.Context, t task, id string, byHand bool) {
	r := record{ID: id, Status: runRunning, ByHand: byHand, StartedAt: s.now().UnixMilli()}
	keep := context.WithoutCancel(ctx) // how it ended is written down in any case
	s.save(keep, t, r)
	out := &tail{}
	app, err := s.st.App(ctx, t.AppID)
	if err == nil && t.unreadable {
		err = errUnreadable
	}
	if err == nil && !byHand && !app.Asleep() {
		s.waitUp(ctx, app)
	}
	if err == nil {
		select {
		case s.room <- struct{}{}:
			r.Code, err = s.exec(ctx, app, t, out)
			<-s.room
		case <-ctx.Done():
			err = context.Cause(ctx)
		}
	}
	if err != nil && ctx.Err() != nil { // whatever was being done then
		err = context.Cause(ctx)
	}
	switch {
	case errors.Is(err, errGocker):
		r.Status = runInterrupted
	case errors.Is(err, errByHand):
		r.Status = runStopped
	case errors.Is(err, errTooLong):
		r.Status, r.Problem = runTimeout, core.Tf("It took longer than %s and was ended.", "%s süresini aştığı için sonlandırıldı.", (time.Duration(t.Timeout)*time.Second).String())
	case errors.Is(err, errNotRunning) && app.Desired != core.StateRunning:
		r.Status, r.Problem = runSkipped, textStoppedApp
	case err != nil:
		r.Status, r.Problem = runFailed, textFailed
		var known *core.Error
		if errors.As(err, &known) {
			r.Problem = known.Message
		} else {
			slog.Warn("task failed", "task", t.ID, "app", t.AppID, "err", err)
		}
	case r.Code == 127:
		r.Status, r.Problem = runFailed, textNoShell
	case r.Code != 0:
		r.Status, r.Problem = runFailed, core.Tf("The command ended with the code %d.", "Komut %d koduyla bitti.", r.Code)
	default:
		r.Status = runOK
	}
	r.EndedAt = s.now().UnixMilli()
	first := s.firstFailure(keep, t.ID, r)
	if s.finish(keep, ended{t.ID, r, out.String()}) && first {
		s.o.Notify.Notify(keep, core.Event{Kind: core.EventTaskFailed, Severity: core.SeverityWarning, AppID: app.ID, Link: "/apps/" + app.ID + "/tasks/" + t.ID, Key: t.ID,
			Title: core.Tf("The task “%s” of %s failed", "%[2]s uygulamasının “%[1]s” görevi başarısız oldu", t.Name, app.Name), Body: r.Problem})
	}
}

// firstFailure keeps a task that fails every minute from sending a message every minute.
func (s *Service) firstFailure(ctx context.Context, id string, r record) bool {
	if r.Status != runFailed && r.Status != runTimeout {
		return false
	}
	if last := s.lastLost(id); last != "" {
		return last == runOK
	}
	var last string
	err := s.st.DB.QueryRowContext(ctx, `SELECT status FROM task_runs WHERE task_id=? AND id<>? AND status IN ('ok','failed','timeout') ORDER BY started_at DESC, id DESC LIMIT 1`, id, r.ID).Scan(&last)
	return err != nil || last == runOK // rather once too often than never
}

var (
	errNotRunning  = core.Conflict("not_running", textNotRunning)
	errNoContainer = core.Conflict("no_container", core.T(
		"This app runs directly on the machine. Scheduled tasks are only there for apps in a container; on the machine itself, cron does the same.",
		"Bu uygulama doğrudan makinede çalışıyor. Zamanlanmış görevler yalnızca konteynerdeki uygulamalar içindir; makinenin kendisinde aynı işi cron yapar."))
	errUnreadable = core.Conflict("task_unreadable", textUnreadable)
	errNoPart     = core.Bad("service", "no_part", core.T("Choose the service the command runs in.", "Komutun çalışacağı servisi seçin."))
)

type execer interface {
	core.Driver
	core.Execer
}

// execer is what runs the commands.
func (s *Service) execer(app core.App) (execer, error) {
	drv, ok := s.o.Drivers.Get(app.Place()).(execer)
	if !ok {
		return nil, errNoContainer
	}
	return drv, nil
}

// container finds where a task runs. In a project of several containers its service is enough: one can work while another
// does not.
func container(ctx context.Context, drv core.Driver, app core.App, service string) (id string, err error) {
	switch {
	case app.Driver != core.DriverCompose:
		id, err = core.LiveInstance(ctx, drv, app)
	case service == "" && app.Compose.Service == "":
		return "", errNoPart
	case app.Desired != core.StateRunning:
	case service == "":
		id = app.ID
	default:
		id = app.ID + "/" + service
	}
	if err == nil && id == "" {
		err = errNotRunning
	}
	return id, err
}

// waitUp gives an app time to come up when Gocker itself has only just started.
func (s *Service) waitUp(ctx context.Context, app core.App) {
	drv, err := s.execer(app)
	if err != nil || app.Desired != core.StateRunning {
		return
	}
	s.mu.Lock()
	until := s.began.Add(comingUp)
	s.mu.Unlock()
	for s.now().Before(until) {
		if all, err := drv.List(ctx); err == nil && slices.ContainsFunc(all, func(in core.Instance) bool { return in.AppID == app.ID && in.Running }) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.again):
		}
	}
}

func (s *Service) exec(ctx context.Context, app core.App, t task, out *tail) (int, error) {
	drv, err := s.execer(app)
	if err != nil {
		return 0, err
	}
	done, err := s.o.Awake.Keep(ctx, app.ID)
	if err != nil {
		return 0, err
	}
	defer done()
	id, err := container(ctx, drv, app, t.Service)
	if err != nil {
		return 0, err
	}
	w, err := s.o.Lines(ctx, app.ID, out.add)
	if err != nil {
		return 0, err
	}
	defer w.Close()
	both := &locked{w: w}
	ctx, cancel := context.WithTimeoutCause(ctx, time.Duration(t.Timeout)*time.Second, errTooLong)
	defer cancel()
	code, err := drv.Exec(ctx, id, core.ExecSpec{Cmd: []string{"/bin/sh", "-c", t.Command}, Stdout: both, Stderr: both})
	if ctx.Err() != nil {
		err = context.Cause(ctx)
	} else if errors.Is(err, core.ErrNotFound) && app.Driver == core.DriverCompose {
		err = core.Conflict("no_part", core.Tf("The project has no service “%s” right now. Choose another one for this task, or publish the project again.",
			"Projede şu anda “%s” adında bir servis yok. Bu görev için başka bir servis seçin ya da projeyi yeniden yayınlayın.", cmp.Or(t.Service, app.Compose.Service)))
	}
	return code, err
}

// locked lets the output and the errors of a command share one writer.
type locked struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *locked) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// tail keeps the last lines of an output: they tell why something went wrong.
type tail struct {
	lines []string
	size  int
	cut   bool
}

func (t *tail) add(line string) {
	t.lines = append(t.lines, line)
	t.size += len(line) + 1
	drop := 0
	for t.size > maxOutput && drop < len(t.lines)-1 {
		t.size -= len(t.lines[drop]) + 1
		drop++
	}
	if drop > 0 {
		t.lines, t.cut = t.lines[drop:], true
	}
}

func (t *tail) String() string {
	text := strings.Join(t.lines, "\n")
	if t.cut {
		text = "…\n" + text
	}
	return text
}

// save writes down that a run begins or is left out. It is not an error when the task was deleted meanwhile.
func (s *Service) save(ctx context.Context, t task, r record) {
	_, err := s.st.DB.ExecContext(ctx, `INSERT INTO task_runs (id, task_id, status, by_hand, code, problem, output, started_at, ended_at) VALUES (?,?,?,?,?,?,'',?,?)`,
		r.ID, t.ID, r.Status, r.ByHand, r.Code, r.Problem.JSON(), r.StartedAt, r.EndedAt)
	if err != nil && !store.IsForeignKey(err) {
		slog.Error("task run not saved", "task", t.ID, "err", err)
	}
}

// finish writes down how a run ended and forgets very old ones. It reports whether the task is still there. What the
// database cannot take now is kept and tried again.
func (s *Service) finish(ctx context.Context, e ended) bool {
	err := s.write(ctx, e)
	if store.IsForeignKey(err) {
		return false // deleted meanwhile
	}
	if err != nil {
		slog.Error("task run not saved, trying again soon", "task", e.task, "err", err)
		s.mu.Lock()
		s.lost = append(s.lost, e)
		s.lost = s.lost[max(0, len(s.lost)-maxLost):]
		s.mu.Unlock()
		s.poke()
	}
	return true
}

// write also works when not even the beginning of the run could be saved.
func (s *Service) write(ctx context.Context, e ended) error {
	r := e.r
	return s.st.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_runs (id, task_id, status, by_hand, code, problem, output, started_at, ended_at) VALUES (?,?,?,?,?,?,?,?,?)
			ON CONFLICT (id) DO UPDATE SET status=excluded.status, code=excluded.code, problem=excluded.problem, output=excluded.output, ended_at=excluded.ended_at`,
			r.ID, e.task, r.Status, r.ByHand, r.Code, r.Problem.JSON(), e.output, r.StartedAt, r.EndedAt); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM task_runs WHERE task_id=? AND id NOT IN (SELECT id FROM task_runs WHERE task_id=? ORDER BY started_at DESC, id DESC LIMIT ?)`, e.task, e.task, keepRuns)
		return err
	})
}

// saveLost tries again to write down what the database could not take, the oldest first.
func (s *Service) saveLost(ctx context.Context) {
	for {
		s.mu.Lock()
		if len(s.lost) == 0 {
			s.lost = nil
			s.mu.Unlock()
			return
		}
		e := s.lost[0]
		s.mu.Unlock()
		if err := s.write(ctx, e); err != nil && !store.IsForeignKey(err) {
			return
		}
		s.mu.Lock()
		s.lost = slices.DeleteFunc(s.lost, func(o ended) bool { return o.r.ID == e.r.ID })
		s.mu.Unlock()
	}
}

func (s *Service) losing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.lost) > 0
}

// fresh returns a run as it really ended when the database does not know that yet.
func (s *Service) fresh(r record, output string) (record, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.lost {
		if e.r.ID == r.ID {
			return e.r, e.output
		}
	}
	return r, output
}

// lastLost is how the newest run of a task ended that is only in memory, "" when there is none.
func (s *Service) lastLost(id string) (status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.lost {
		if e.task == id && (e.r.Status == runOK || e.r.Status == runFailed || e.r.Status == runTimeout) {
			status = e.r.Status
		}
	}
	return status
}

// saveNext remembers when a task is due, for the case that Gocker does not run then.
func (s *Service) saveNext(ctx context.Context, t task, at time.Time) {
	if at.UnixMilli() == t.next {
		return
	}
	if _, err := s.st.DB.ExecContext(ctx, `UPDATE app_tasks SET next_at=? WHERE id=? AND schedule=? AND enabled=1`, at.UnixMilli(), t.ID, t.Schedule); err != nil && ctx.Err() == nil {
		slog.Warn("next time of a task not saved", "task", t.ID, "err", err)
	}
}

const cols = `id, app_id, name, command_enc, schedule, timeout, enabled, created_at, service`

// commandScope ties a sealed command to its task: people write passwords into commands.
func commandScope(id string) string { return "task:" + id }

func (s *Service) list(ctx context.Context, where string, args ...any) ([]task, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT `+cols+`, next_at FROM app_tasks `+where+` ORDER BY name, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []task{}
	for rows.Next() {
		var t task
		var sealed string
		if err := rows.Scan(&t.ID, &t.AppID, &t.Name, &sealed, &t.Schedule, &t.Timeout, &t.Enabled, &t.CreatedAt, &t.Service, &t.next); err != nil {
			return nil, err
		}
		if t.Command, err = s.st.Box.Open(commandScope(t.ID), sealed); err != nil { // the others go on
			t.unreadable = true
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
