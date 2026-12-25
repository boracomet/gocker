package deploy

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/events"
)

// fromStart is how many lines of a new version are read that it wrote before anybody looked.
const fromStart = 10000

// Follow hands on what an app writes from now on, over all its versions and copies and the version on trial, until ctx
// ends. The values of secret settings are hidden. service is "" unless the app has several containers.
func (s *Service) Follow(ctx context.Context, appID string, emit func(service, line string)) {
	news, stop := s.o.Bus.Subscribe(events.TopicPanel)
	defer stop()
	look := time.NewTicker(s.tm.logLook)
	defer look.Stop()
	var one sync.Mutex // several write at the same time
	hand := emit
	emit = func(service, line string) {
		one.Lock()
		defer one.Unlock()
		hand(service, line)
	}
	var all sync.WaitGroup
	defer all.Wait()
	var mu sync.Mutex
	busy := map[string]bool{} // the instances we know, true while their output is read
	begun, copiesBegun := false, false
	for ctx.Err() == nil {
		app, run, err := s.versionsUp(ctx, appID)
		s.mu.Lock()
		seen := s.lanes[appID] != nil && s.lanes[appID].seen
		s.mu.Unlock()
		versions, sure := len(run), err == nil // else perhaps its machine is away; that says nothing about the app
		run = append(run, s.besides(app)...)
		mu.Lock()
		for id, reading := range busy {
			if sure && !reading && !slices.ContainsFunc(run, func(c placed) bool { return c.ID == id }) {
				delete(busy, id)
			}
		}
		for i, c := range run {
			reading, known := busy[c.ID]
			if reading {
				continue
			}
			busy[c.ID] = true
			o := core.LogOptions{Follow: true, New: true}
			if !known && (i < versions && begun || i >= versions && copiesBegun) { // it started after we did
				o = core.LogOptions{Follow: true, Tail: fromStart}
			}
			all.Go(func() {
				err := s.followInstance(ctx, app, c.server, c.ID, o, emit)
				mu.Lock()
				defer mu.Unlock()
				if busy[c.ID] = false; err != nil {
					slog.Debug("log of an app cannot be followed", "app", appID, "err", err)
					if !o.New {
						delete(busy, c.ID) // the next try reads it from its beginning too
					}
				}
			})
		}
		mu.Unlock()
		begun, copiesBegun = begun || sure, copiesBegun || seen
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

// versionsUp returns what runs of the live version of an app, without its copies, and of the one on trial.
func (s *Service) versionsUp(ctx context.Context, appID string) (core.App, []placed, error) {
	app, err := s.st.App(ctx, appID)
	if err != nil || app.CurrentID == "" {
		return app, nil, err
	}
	cur, err := s.st.Deployment(ctx, app.CurrentID)
	if err != nil {
		return app, nil, err
	}
	_, second, err := s.onTrial(ctx, appID)
	if err != nil {
		return app, nil, err
	}
	drv, err := s.driver(ctx, app.Place())
	if err != nil {
		return app, nil, err
	}
	all, err := s.list(ctx, drv)
	var run []placed
	for _, in := range all {
		if in.Running && (in.ID == cur.InstanceID || in.ID == second.InstanceID) {
			run = append(run, placed{in, app.ServerID})
		}
	}
	return app, run, err
}

func (s *Service) followInstance(ctx context.Context, app core.App, server, id string, o core.LogOptions, emit func(service, line string)) error {
	mask, err := s.maskOf(ctx, app.ID)
	if err != nil {
		return err
	}
	drv, err := s.driver(ctx, core.Place(app.Driver, server))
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

// maskOf hides the secrets of an app, also those of its earlier versions: what they wrote can still be read.
func (s *Service) maskOf(ctx context.Context, appID string) (*strings.Replacer, error) {
	app, err := s.st.App(ctx, appID)
	if err != nil {
		return nil, err
	}
	env, err := s.st.StartEnv(ctx, app)
	if err != nil {
		return nil, err
	}
	used, err := s.liveSecrets(ctx, appID)
	if err != nil {
		return nil, err
	}
	past, err := s.pastSecrets(ctx, appID)
	if err != nil {
		return nil, err
	}
	env = append(env, used...)
	for _, v := range past {
		env = append(env, core.EnvVar{Value: v, Secret: true})
	}
	return newMask(env), nil
}
