package deploy

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/events"
	"github.com/boracomet/gocker/internal/httpx"
)

// live streams what produce sends until produce returns, the browser leaves or Gocker stops.
// produce runs in its own goroutine, which has ended when live returns.
func (s *Service) live(c *gin.Context, produce func(ctx context.Context, send func(events.Message) bool)) {
	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	defer context.AfterFunc(s.base, cancel)()
	out := make(chan events.Message, 32)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(out)
		produce(ctx, func(m events.Message) bool {
			select {
			case out <- m:
				return true
			case <-ctx.Done():
				return false
			}
		})
	}()
	httpx.Stream(c, out)
	cancel()
	<-done
}

// whileSeen ends a stream about an app that the person no longer sees.
func (s *Service) whileSeen(c *gin.Context, appID string) {
	p := httpx.User(c)
	httpx.StillOn(c, s.st.App, appID, func(a core.App) bool { return p.LevelOn(a) >= core.LevelView })
}

func isOver(status string) bool {
	switch status {
	case core.DeployQueued, core.DeployBuilding, core.DeployStarting:
		return false
	}
	return true
}

// streamDeployment sends the lines so far, then every new one. Messages from the bus only wake it up:
// the lines come from the file, so none is lost or sent twice even when the browser is slow.
func (s *Service) streamDeployment(c *gin.Context) {
	d, app, ok := s.deployment(c, core.LevelView)
	if !ok {
		return
	}
	s.whileSeen(c, app.ID)
	s.live(c, func(ctx context.Context, send func(events.Message) bool) {
		news, stop := s.o.Bus.Subscribe(events.DeployTopic(d.ID))
		defer stop()
		tick := time.NewTicker(10 * time.Second)
		defer tick.Stop()
		file := &follower{path: s.logPath(d.ID)}
		defer file.close()
		var sent core.Deployment
		reload := true
		for {
			if reload { // the status first: when it says the deployment is over, every line is in the file
				var err error
				if d, err = s.st.Deployment(ctx, d.ID); err != nil {
					return // deleted, or the browser left
				}
			}
			more, err := file.next(func(line string) bool { return send(events.Message{Event: "log", Data: logLine{line}}) })
			if err != nil {
				slog.Warn("deployment log not read", "deployment", d.ID, "err", err)
			}
			if !more {
				return
			}
			if !reflect.DeepEqual(d, sent) {
				if !send(events.Message{Event: "status", Data: d}) {
					return
				}
				sent = d
			}
			if isOver(d.Status) {
				send(events.Message{Event: "end", Data: struct{}{}})
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				reload = true
			case m := <-news:
				// Many lines at once need one look at the file. The bus drops messages while the channel is
				// full, and only this loop empties it: seeing it full means that a status may be missing.
				reload = m.Event != "log" || len(news) >= cap(news)-1
				for len(news) > 0 {
					full := len(news) == cap(news)
					m := <-news
					reload = reload || full || m.Event != "log"
				}
			}
		}
	})
}

var errNoCopy = core.Conflict("copy_not_running", core.T(
	"This copy does not run right now, or its machine does not answer, so there is no output to show.",
	"Bu kopya şu anda çalışmıyor ya da makinesi yanıt vermiyor, bu yüzden gösterilecek bir çıktı yok."))

// appLogs shows what the live version writes.
func (s *Service) appLogs(c *gin.Context) {
	app, _, ok := s.app(c, core.LevelView)
	if !ok {
		return
	}
	s.whileSeen(c, app.ID)
	tail, ok := number(c, "tail", 300, 1, 5000)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	news, stop := s.o.Bus.Subscribe(events.TopicPanel)
	defer stop()
	second := c.Query("version") == "trial"
	var logs io.ReadCloser
	if app.CurrentID != "" {
		cur, err := s.versionOf(ctx, app, second)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		id, place := cur.InstanceID, app.Place()
		if part := c.Query("service"); part != "" && app.Driver == core.DriverCompose {
			if !compose.ServiceName.MatchString(part) {
				httpx.Fail(c, core.ErrNotFound)
				return
			}
			id += "/" + part
		}
		n, ok := number(c, "copy", 1, 1, maxCopies)
		if !ok {
			return
		}
		on := cmp.Or(c.Query("server"), app.ServerID)
		if on == core.OnPanel {
			on = ""
		}
		there := false
		if on == app.ServerID {
			n-- // the first one there is the instance itself
			there = n == 0
		}
		for _, one := range s.besides(app) {
			if one.server == on {
				if n--; n == 0 {
					id, place, there = one.ID, core.Place(app.Driver, on), true
				}
			}
		}
		if !there { // the lines of another copy would be taken for its own
			httpx.Fail(c, errNoCopy)
			return
		}
		drv, err := s.driver(ctx, place)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		if logs, err = drv.Logs(ctx, id, core.LogOptions{Tail: tail, Follow: true}); err != nil {
			httpx.Fail(c, plain(err, "logs_unavailable", core.T(
				"We cannot read this app's log right now. Please try again in a moment.",
				"Bu uygulamanın günlüğü şu anda okunamıyor. Lütfen birazdan tekrar deneyin.")))
			return
		}
		defer logs.Close()
	}
	mask, err := s.maskOf(ctx, app.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.live(c, func(ctx context.Context, send func(events.Message) bool) {
		if logs != nil {
			defer context.AfterFunc(ctx, func() { _ = logs.Close() })()
			w := &lineWriter{mask: mask, emit: func(line string) { send(events.Message{Event: "log", Data: logLine{line}}) }}
			_, _ = io.Copy(w, logs)
			w.flush()
		}
		// The instance ended. When the app moves on, close: the browser connects again by itself and gets the new instance.
		if len(news) == cap(news) {
			return // we may have missed that it did
		}
		look := time.NewTicker(s.tm.logLook) // after a restart of the engine nobody reports that the app runs again
		defer look.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-look.C:
				if s.runsNow(ctx, app.ID, second) {
					return
				}
			case m := <-news:
				if p, ok := m.Data.(PanelStatus); ok && p.AppID == app.ID && p.State != stateDeploying {
					return
				}
			}
		}
	})
}

// versionOf is the live version of an app, or the second one that is on trial.
func (s *Service) versionOf(ctx context.Context, app core.App, second bool) (core.Deployment, error) {
	if !second {
		return s.st.Deployment(ctx, app.CurrentID)
	}
	t, d, err := s.onTrial(ctx, app.ID)
	if err == nil && t == nil {
		err = errNoTrial
	}
	return d, err
}

// runsNow asks the driver whether a version of an app is running.
func (s *Service) runsNow(ctx context.Context, appID string, second bool) bool {
	app, err := s.st.App(ctx, appID)
	if err != nil || app.CurrentID == "" || s.o.Drivers.Get(app.Place()) == nil {
		return false
	}
	cur, err := s.versionOf(ctx, app, second)
	if err != nil {
		return second && errors.Is(err, errNoTrial) // the stream has to end, there is nothing to wait for
	}
	inst, err := s.find(ctx, s.o.Drivers.Get(app.Place()), cur.InstanceID)
	return err == nil && inst != nil && inst.Running
}

// PanelStatus is the message on events.TopicPanel when an app or its newest deployment changes.
type PanelStatus struct {
	AppID      string           `json:"appId"`
	RepoID     string           `json:"repoId"`
	State      string           `json:"state"`
	Deployment *core.Deployment `json:"deployment"`
	app        core.App         // decides who may see it
}

// tell sends a new state to every open panel.
func (s *Service) tell(app core.App, state string, d *core.Deployment) {
	if d != nil {
		c := *d
		d = &c
	}
	s.o.Bus.Publish(events.TopicPanel, events.Message{Event: "status", Data: PanelStatus{
		AppID: app.ID, RepoID: app.RepoID, State: state, Deployment: d, app: app,
	}})
}

// tellNow works the state out first. Without d the newest deployment is sent.
func (s *Service) tellNow(ctx context.Context, app core.App, d *core.Deployment) {
	latest, err := s.latest(ctx, app.ID)
	if err != nil {
		slog.Warn("state not sent to the panel", "app", app.ID, "err", err)
		return
	}
	if d == nil {
		d = latest
	}
	state, _ := s.condition(app, latest)
	s.tell(app, state, d)
}

// streamEvents keeps the lists in open browsers up to date, each with the apps its person may see.
func (s *Service) streamEvents(c *gin.Context) {
	p := httpx.User(c)
	news, stop := s.o.Bus.Subscribe(events.TopicPanel) // before the answer starts, so nothing after it is missed
	defer stop()
	var taken <-chan events.Message // of the conversion of another panel; only for whoever may start one
	if p.Can(core.CapSettings) && p.Can(core.CapHostRun) {
		ch, end := s.o.Bus.Subscribe(topicTakeover)
		defer end()
		taken = ch
	}
	s.live(c, func(ctx context.Context, send func(events.Message) bool) {
		for {
			select {
			case <-ctx.Done():
				return
			case m := <-taken:
				if !send(m) {
					return
				}
			case m := <-news:
				v, ok := m.Data.(PanelStatus)
				if !ok || p.LevelOn(v.app) < core.LevelView {
					continue
				}
				if !send(events.Message{Event: "status", Data: gin.H{"appId": v.AppID, "state": v.State, "deployment": v.Deployment}}) {
					return
				}
			}
		}
	})
}

// number reads a whole number from the query and refuses nonsense.
func number(c *gin.Context, key string, def, low, high int) (int, bool) {
	raw := c.Query(key)
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < low {
		httpx.Fail(c, core.Bad(key, "bad_number", core.Tf("Please use a number between %d and %d.", "Lütfen %d ile %d arasında bir sayı kullanın.", low, high)))
		return 0, false
	}
	return min(n, high), true
}
