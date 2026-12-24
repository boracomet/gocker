// Package startup lets people decide in the panel whether Gocker starts together with their computer. A panel that was
// opened in a terminal ends with it, so turning this on also moves such a panel into the background.
package startup

import (
	"context"
	"log/slog"
	"runtime"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// State is how Gocker runs on this computer and starts with it.
type State struct {
	Possible bool      `json:"possible"` // the panel can change it
	Why      core.Text `json:"why"`      // why not
	Command  string    `json:"command"`  // what a person can type instead, or "" when nothing helps
	Start    string    `json:"start"`    // the command that opens it by hand when it did not start with the computer
	Service  bool      `json:"service"`  // the system runs this panel; otherwise it ends with its terminal
	On       bool      `json:"on"`       // it starts with the computer
	SignIn   bool      `json:"signIn"`   // only when its owner signs in there, not before
	Linger   string    `json:"linger"`   // the command that changes that, where there is one
	Program  string    `json:"program"`  // where the program goes when it lies in a folder that does not last
	Data     string    `json:"data"`     // the same for the data
}

type Options struct {
	Store   *store.Store
	Audit   core.Auditor
	Confirm gin.HandlerFunc
	Look    func(context.Context) State
	Set     func(on bool) error // for a panel that is a service
	Settle  func()              // ends this panel and lets the system start it
	Busy    func() core.Text
	Problem core.Text // why the last Settle did not work
}

type Service struct {
	o     Options
	leave time.Duration // the answer must arrive before the panel ends
}

func New(o Options) *Service { return &Service{o: o, leave: 300 * time.Millisecond} }

func (s *Service) Routes(_, api *gin.RouterGroup) {
	g := api.Group("/startup", httpx.Need(core.CapAll))
	g.GET("", s.get)
	g.PUT("", s.o.Confirm, s.put)
}

// settingAnswered remembers that somebody has decided, so that nobody is asked twice.
const settingAnswered = "startup.answered"

type view struct {
	State
	Ask      bool      `json:"ask"`      // nobody has decided yet
	Busy     core.Text `json:"busy"`     // what a move into the background would interrupt
	Problem  core.Text `json:"problem"`  // why the last one did not work
	Settling bool      `json:"settling"` // the panel ends now and comes back in the background
	System   string    `json:"system"`   // darwin, linux, windows or freebsd
}

func (s *Service) view(ctx context.Context) view {
	v := view{State: s.o.Look(ctx), Problem: s.o.Problem, System: runtime.GOOS}
	if v.Possible && !v.Service {
		v.Busy = s.o.Busy()
	}
	answered := false
	if _, err := s.o.Store.Setting(ctx, settingAnswered, &answered); err != nil {
		slog.Error("setting not read", "key", settingAnswered, "err", err)
		answered = true
	}
	v.Ask = !answered && v.Possible && !v.On
	return v
}

func (s *Service) get(c *gin.Context) { httpx.OK(c, s.view(c.Request.Context())) }

func (s *Service) put(c *gin.Context) {
	var in struct {
		On bool `json:"on"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	now := s.o.Look(ctx)
	if in.On != now.On && !now.Possible {
		httpx.Fail(c, core.Conflict("startup_impossible", now.Why))
		return
	}
	settle := in.On && now.Possible && !now.Service
	if !settle && in.On != now.On {
		if err := s.o.Set(in.On); err != nil {
			httpx.Fail(c, errNotChanged.With(err))
			return
		}
	}
	if err := s.o.Store.SetSetting(ctx, settingAnswered, true); err != nil {
		httpx.Fail(c, err)
		return
	}
	if in.On != now.On || settle {
		s.o.Audit.Record(ctx, httpx.User(c), "panel.startup", "panel", "", map[string]any{"on": in.On})
	}
	v := s.view(ctx)
	v.Settling = settle
	httpx.OK(c, v)
	if settle {
		time.AfterFunc(s.leave, s.o.Settle)
	}
}

var errNotChanged = &core.Error{Status: 500, Code: "startup_failed", Message: core.T(
	"The system did not accept this change, so everything is as before.", "Sistem bu değişikliği kabul etmedi, bu yüzden her şey eskisi gibi.")}
