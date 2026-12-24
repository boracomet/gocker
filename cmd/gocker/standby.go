package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/backup"
	"github.com/boracomet/gocker/internal/config"
	"github.com/boracomet/gocker/internal/listen"
	"github.com/boracomet/gocker/internal/update"
)

// standBy keeps the last copy of a panel on another machine until this Gocker takes its place, is let go, or stops.
// next is a newer version of Gocker that shall go on with this, because the panel has one.
func standBy(ctx context.Context, cfg config.Config, guard *update.Guard) (next *update.Next, err error) {
	w, err := backup.OpenWatch(cfg.DataDir, cfg.Source(), version)
	if err != nil {
		return nil, err
	}
	l, err := listen.TCP(cfg.PanelAddr)
	if err != nil {
		return nil, fmt.Errorf("the panel cannot listen on %s: %w", cfg.PanelAddr, err)
	}
	srv := &http.Server{Handler: w.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var served, followed error
	var wg sync.WaitGroup
	wg.Go(func() { served = srv.Serve(l); cancel() })
	wg.Go(func() {
		if next, followed = follow(ctx, cfg, guard, w, cancel); followed != nil {
			cancel()
		}
	})
	slog.Info("this Gocker stands by for a panel on another machine; gocker takeover makes it take over now", "addr", cfg.PanelAddr, "data", cfg.DataDir)
	err = w.Run(ctx)
	cancel()
	_ = srv.Close()
	wg.Wait()
	if !errors.Is(served, http.ErrServerClosed) {
		err = errors.Join(err, served)
	}
	return next, errors.Join(err, followed)
}

// follow makes sure that this version works, and then waits until the panel has a newer one. It calls leave when that
// is ready to go on here.
func follow(ctx context.Context, cfg config.Config, guard *update.Guard, w *backup.Watch, leave func()) (*update.Next, error) {
	if err := guard.Settle(ctx, func(ctx context.Context) error { return healthcheck(ctx, cfg) }); err != nil {
		return nil, err
	}
	tried, failed := "", time.Duration(0)
	for wait := 5 * time.Second; ; {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, nil
		case <-t.C:
		}
		if wait = 5 * time.Second; w.Panel() == "" {
			continue
		}
		next, err := guard.Follow(ctx, os.Getenv("GOCKER_UPDATE_API"), w.Panel(), func(ctx context.Context, to io.Writer) error {
			return w.Still(func() error {
				st, err := openStore(cfg)
				if err != nil {
					return err
				}
				defer st.Close()
				return backup.New(backup.Options{Store: st, DataDir: cfg.DataDir}).WriteBackup(ctx, to)
			})
		})
		if ctx.Err() != nil {
			return nil, nil
		}
		if next != nil {
			if err = w.Still(func() error { leave(); return nil }); err == nil {
				return next, nil
			}
		}
		if w.Stuck(err); err == nil {
			failed = 0
		} else {
			failed++
			if wait = min(failed*10*time.Minute, time.Hour); tried != err.Error() {
				slog.Warn("the panel has a newer version, and this standby cannot follow", "panel", w.Panel(), "err", err)
				tried = err.Error()
			}
		}
	}
}

// takeOver makes the Gocker that stands by on this machine the panel, without waiting for the other one to fail.
func takeOver(cfg config.Config) error {
	cfg, err := installed(cfg)
	if err != nil {
		return err
	}
	yes, err := backup.TakeOverNow(cfg.DataDir)
	if err != nil {
		return err
	}
	if !yes {
		return errors.New(say("this Gocker does not stand by for another panel, so there is nothing to take over", "bu Gocker başka bir panelin yedeği değil, devralacak bir şey yok"))
	}
	fmt.Println(say("This machine becomes the panel within a few seconds. The old one rests as soon as it hears of it.",
		"Bu makine birkaç saniye içinde panel olur. Eskisi bunu öğrenir öğrenmez dinlenmeye geçer."))
	return nil
}
