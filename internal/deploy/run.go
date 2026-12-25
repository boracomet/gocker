package deploy

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/build"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/events"
	"github.com/boracomet/gocker/internal/httpx"
)

// A command that somebody runs by hand gets a container of its own that is like those of the live version. It ends with
// the connection of the person, so nothing goes on that nobody sees.

const maxOnce = 8 // each takes as much memory as the app may

// once is one such command.
type once struct {
	stop context.CancelCauseFunc
	done chan struct{}
}

// onceEnd is the last message of its output.
type onceEnd struct {
	Code    int       `json:"code"`
	Problem core.Text `json:"problem"` // why it could not run or was ended
}

var (
	errOnceEmpty = core.Bad("command", "no_command", core.T("Write the command to run.", "Çalıştırılacak komutu yazın."))
	errOnceParts = core.Conflict("no_single_container", core.T(
		"This app is made of several containers, so there is no single version to run a command in. Use the terminal on the app's page, or a scheduled task.",
		"Bu uygulama birkaç konteynerden oluşuyor, bu yüzden komutun çalışacağı tek bir sürüm yok. Uygulama sayfasındaki terminali ya da zamanlanmış bir görevi kullanın."))
	errOnceMany = core.Conflict("too_many_commands", core.T(
		"Too many commands are running. Wait until one of them has ended.", "Çok fazla komut çalışıyor. Birinin bitmesini bekleyin."))
	errOnceEnded = core.Conflict("command_ended", core.T(
		"The command was stopped, because the app is being deleted or moved, or its stored data is being backed up or restored.",
		"Komut durduruldu, çünkü uygulama siliniyor, taşınıyor ya da saklanan verileri yedekleniyor veya geri yükleniyor."))
	errOnceShell = core.Conflict("no_shell", core.T(
		"The live version has no shell inside, so no command can run in it. Very small images leave it out.",
		"Yayındaki sürümün içinde kabuk (shell) yok, bu yüzden içinde komut çalıştırılamaz. Çok küçük imajlarda bulunmaz."))
	textOnceFailed = core.T( // it may have done half of its work
		"The command could not be run to its end. Check what it has done before you run it again.",
		"Komut sonuna kadar çalıştırılamadı. Yeniden çalıştırmadan önce neleri yaptığına bakın.")
)

// enterRun counts a command, unless the app is in a state in which none may touch its data.
func (s *Service) enterRun(l *lane, stop context.CancelCauseFunc) (*once, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.shut(l); err != nil {
		return nil, err
	}
	switch {
	case l.running != nil || l.waiting != nil:
		return nil, errBusy
	case s.commandsLocked() >= maxOnce:
		return nil, errOnceMany
	}
	o := &once{stop: stop, done: make(chan struct{})}
	l.runs = append(l.runs, o)
	return o, nil
}

func (s *Service) leaveRun(l *lane, o *once) {
	s.mu.Lock()
	l.runs = slices.DeleteFunc(l.runs, func(x *once) bool { return x == o })
	s.mu.Unlock()
	close(o.done)
}

// endRuns stops the commands of an app and waits until they are gone. The caller has made sure that no new one begins.
func (s *Service) endRuns(l *lane) {
	s.mu.Lock()
	runs := slices.Clone(l.runs)
	s.mu.Unlock()
	for _, o := range runs {
		o.stop(errOnceEnded)
	}
	limit := time.After(s.tm.remove)
	for _, o := range runs {
		select {
		case <-o.done:
		case <-limit:
			slog.Warn("a command did not end in time")
			return
		}
	}
}

// Commands counts what people run beside their apps right now.
func (s *Service) Commands() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commandsLocked()
}

func (s *Service) commandsLocked() (n int) {
	for _, l := range s.lanes {
		n += len(l.runs)
	}
	return n
}

// runOnce runs a command in a new container of the live version and streams what it writes.
func (s *Service) runOnce(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	var in struct {
		Command string `json:"command"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	cmd := strings.TrimSpace(in.Command)
	err := errors.Join(onHost(p, app), build.CheckCommand("command", cmd))
	switch {
	case err != nil:
	case cmd == "":
		err = errOnceEmpty
	case app.Driver == core.DriverCompose:
		err = errOnceParts
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	reqCtx := c.Request.Context()
	ctx, stop := context.WithCancelCause(reqCtx)
	defer stop(nil)
	l := s.lane(app.ID)
	o, err := s.enterRun(l, stop)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	defer s.leaveRun(l, o)
	drv, spec, err := s.liveSpec(ctx, app.ID)
	var w io.WriteCloser
	var emit func(line string) // set before anything is written
	if err == nil {
		w, err = s.Lines(ctx, app.ID, func(line string) { emit(line) })
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(reqCtx, p, "app.run", "app", app.ID, map[string]any{"name": app.Name}) // not the command: people write passwords into them
	s.live(c, func(open context.Context, send func(events.Message) bool) {
		defer context.AfterFunc(open, func() { stop(context.Cause(open)) })() // Gocker ends, or the person has left
		emit = func(line string) { send(events.Message{Event: "log", Data: logLine{line}}) }
		s.cross(ctx, drv, spec, w)
		code, err := drv.Prepare(ctx, spec, cmd, w)
		_ = w.Close()
		end := onceEnd{Code: code}
		if err != nil {
			end.Problem = onceProblem(ctx, app.ID, err)
		}
		send(events.Message{Event: "exit", Data: end})
	})
}

func onceProblem(ctx context.Context, appID string, err error) core.Text {
	var known *core.Error
	switch {
	case errors.Is(context.Cause(ctx), errOnceEnded):
		return errOnceEnded.Message
	case errors.As(err, &known) && known.Code == "no_shell": // the driver speaks of the command before a version
		return errOnceShell.Message
	case known != nil:
		return known.Message
	case ctx.Err() == nil:
		slog.Warn("command not run", "app", appID, "err", err)
	}
	return textOnceFailed
}

type preparer interface {
	core.Driver
	core.Preparer
}

// liveSpec describes the live version with everything it has: variables, files and storage.
func (s *Service) liveSpec(ctx context.Context, appID string) (preparer, core.InstanceSpec, error) {
	none := core.InstanceSpec{}
	app, err := s.st.App(ctx, appID)
	if err != nil {
		return nil, none, err
	}
	if app.CurrentID == "" {
		return nil, none, errNotDeployed
	}
	cur, err := s.st.Deployment(ctx, app.CurrentID)
	if err != nil {
		return nil, none, err
	}
	env, err := s.st.StartEnv(ctx, app)
	if err != nil {
		return nil, none, err
	}
	vols, err := s.st.Volumes(ctx, app.ID)
	if err != nil {
		return nil, none, err
	}
	d, err := s.driver(ctx, app.Place())
	if err != nil {
		return nil, none, err
	}
	drv, ok := d.(preparer)
	if !ok {
		return nil, none, errOnceParts
	}
	spec, err := s.complete(ctx, core.InstanceSpec{App: app, DeploymentID: cur.ID, Artifact: cur.Artifact, Env: env, Volumes: vols})
	return drv, spec, err
}
