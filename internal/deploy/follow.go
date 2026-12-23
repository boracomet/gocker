package deploy

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/events"
)

// fromStart is how many lines of a new version are read that it wrote before anybody looked.
const fromStart = 10000

// Follow hands on what an app writes from now on, over all its versions, until ctx ends. The values of secret settings
// are hidden. service is "" unless the app has several containers.
func (s *Service) Follow(ctx context.Context, appID string, emit func(service, line string)) {
	news, stop := s.o.Bus.Subscribe(events.TopicPanel)
	defer stop()
	look := time.NewTicker(s.tm.logLook)
	defer look.Stop()
	begun, last := false, ""
	for ctx.Err() == nil {
		switch app, id, err := s.liveInstance(ctx, appID); {
		case err != nil: // perhaps its machine is away; that says nothing about the app
		case id == "":
			begun, last = true, "" // whatever starts later is read from its beginning
		default:
			o := core.LogOptions{Follow: true, New: true}
			if begun && id != last {
				o = core.LogOptions{Follow: true, Tail: fromStart}
			}
			if err := s.followInstance(ctx, app, id, o, emit); err != nil {
				slog.Debug("log of an app cannot be followed", "app", appID, "err", err)
				break
			}
			begun, last = true, id
		}
		for wait := true; wait; {
			select {
			case <-ctx.Done():
				return
			case <-look.C:
				wait = false
			case m := <-news:
				p, ok := m.Data.(PanelStatus)
				wait = !ok || p.AppID != appID || p.State == stateDeploying
			}
		}
	}
}

// liveInstance returns the instance that answers for an app, "" when none runs.
func (s *Service) liveInstance(ctx context.Context, appID string) (core.App, string, error) {
	app, err := s.st.App(ctx, appID)
	if err != nil || app.CurrentID == "" {
		return app, "", err
	}
	cur, err := s.st.Deployment(ctx, app.CurrentID)
	if err != nil {
		return app, "", err
	}
	drv, err := s.driver(ctx, app.Place())
	if err != nil {
		return app, "", err
	}
	inst, err := s.find(ctx, drv, cur.InstanceID)
	if err != nil || inst == nil || !inst.Running {
		return app, "", err
	}
	return app, cur.InstanceID, nil
}

func (s *Service) followInstance(ctx context.Context, app core.App, id string, o core.LogOptions, emit func(service, line string)) error {
	mask, err := s.maskOf(ctx, app.ID)
	if err != nil {
		return err
	}
	drv, err := s.driver(ctx, app.Place())
	if err != nil {
		return err
	}
	logs, err := drv.Logs(ctx, id, o)
	if err != nil {
		return err
	}
	defer logs.Close()
	defer context.AfterFunc(ctx, func() { _ = logs.Close() })()
	w := &lineWriter{mask: mask, emit: func(line string) {
		service := ""
		if app.Driver == core.DriverCompose {
			if name, text, ok := strings.Cut(line, " | "); ok {
				service, line = strings.TrimSpace(name), text
			}
		}
		emit(service, line)
	}}
	_, _ = io.Copy(w, logs)
	w.flush()
	return nil
}

// maskOf hides the secrets of an app. One that was changed is still in use, and in the log, until the next version is live.
func (s *Service) maskOf(ctx context.Context, appID string) (*strings.Replacer, error) {
	env, err := s.st.Env(ctx, appID)
	if err != nil {
		return nil, err
	}
	used, err := s.liveSecrets(ctx, appID)
	if err != nil {
		return nil, err
	}
	return newMask(append(env, used...)), nil
}
