package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime/debug"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/alerts"
	"github.com/boracomet/gocker/internal/auth"
	"github.com/boracomet/gocker/internal/backup"
	"github.com/boracomet/gocker/internal/build"
	"github.com/boracomet/gocker/internal/catalog"
	"github.com/boracomet/gocker/internal/config"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/deploy"
	"github.com/boracomet/gocker/internal/events"
	"github.com/boracomet/gocker/internal/files"
	"github.com/boracomet/gocker/internal/gitsrc"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/mail"
	"github.com/boracomet/gocker/internal/mcp"
	"github.com/boracomet/gocker/internal/metrics"
	"github.com/boracomet/gocker/internal/notify"
	"github.com/boracomet/gocker/internal/proxy"
	"github.com/boracomet/gocker/internal/registry"
	gruntime "github.com/boracomet/gocker/internal/runtime"
	"github.com/boracomet/gocker/internal/scan"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/security"
	"github.com/boracomet/gocker/internal/share"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/tasks"
	"github.com/boracomet/gocker/internal/terminal"
	"github.com/boracomet/gocker/internal/traffic"
	"github.com/boracomet/gocker/internal/tunnel"
	"github.com/boracomet/gocker/internal/update"
	"github.com/boracomet/gocker/internal/uptime"
	"github.com/boracomet/gocker/scripts"
	"github.com/boracomet/gocker/web"
)

func openStore(cfg config.Config) (*store.Store, error) {
	if err := cfg.MakeDataDir(); err != nil {
		return nil, err
	}
	box, err := secret.Open(cfg.DataDir, cfg.Secret)
	if err != nil {
		return nil, err
	}
	return store.Open(cfg.Source(), box)
}

// movedSuffix marks the file whose content now lives in PostgreSQL.
const movedSuffix = ".moved-to-postgres"

// moveIn takes everything along when a panel that used the file is given a PostgreSQL database for the first time.
func moveIn(ctx context.Context, cfg config.Config, st *store.Store) error {
	file := cfg.Path(config.DatabaseFile)
	if !st.Postgres() || !exists(file) {
		return nil
	}
	if empty, err := st.Empty(ctx); err != nil {
		return err
	} else if !empty {
		slog.Warn("the PostgreSQL database is in use, so the file beside it is ignored", "file", file)
		return nil
	}
	if err := st.Fill(ctx, file); err != nil {
		return err
	}
	slog.Info("everything was moved to PostgreSQL; the file stays as a copy", "file", file+movedSuffix)
	for _, end := range []string{"-wal", "-shm", ""} { // it was closed, so usually only the last one exists
		if err := os.Rename(file+end, file+movedSuffix+end); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("the old file keeps its name", "err", err)
		}
	}
	return nil
}

// serve runs everything until ctx ends.
func serve(ctx context.Context, cfg config.Config) error {
	debug.SetGCPercent(50) // a little more work for the processor, clearly less memory
	if err := cfg.MakeDataDir(); err != nil {
		return err
	}
	unlock, err := backup.Lock(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("another Gocker is already using %s: %w", cfg.DataDir, err)
	}
	defer unlock()
	st, err := openStore(cfg)
	if err != nil {
		return err
	}
	defer st.Close()
	release, err := st.Alone(ctx)
	if err != nil {
		return err
	}
	defer release()
	if err := moveIn(ctx, cfg, st); err != nil {
		return err
	}

	tun, err := tunnel.New(tunnel.Options{Store: st, Audit: st, PanelAddr: cfg.PanelAddr, DataDir: cfg.DataDir, Confirm: auth.RequireConfirm()})
	if err != nil {
		return err
	}
	bus := events.New()
	mailer := mail.New(mail.Options{Store: st, Audit: st, PanelURL: tun.PanelURL, Confirm: auth.RequireConfirm()})
	notes := notify.New(notify.Options{Store: st, Mail: mailer, Audit: st, PanelURL: tun.PanelURL})
	people, err := auth.New(auth.Options{Store: st, Mail: mailer, Notify: notes, DataDir: cfg.DataDir, PanelURL: tun.PanelURL, Version: version, Public: func() bool { return tun.Mode() == "public" }})
	if err != nil {
		return err
	}
	process, err := gruntime.NewProcess(cfg.Path("process"))
	if err != nil {
		return err
	}
	defer process.Close()                                    // its apps are children of this program; the next start brings them back
	stopHold := context.AfterFunc(ctx, process.HoldRestarts) // the system may stop the apps at the same moment
	defer stopHold()
	var signIns *registry.Service // needs the driver, and the driver needs it
	docker := gruntime.NewDocker(gruntime.DockerOptions{Dir: cfg.DataDir, Logins: func(ctx context.Context) []gruntime.Login { return signIns.Logins(ctx) }})
	signIns = registry.New(registry.Options{Store: st, Audit: st, Confirm: auth.RequireConfirm(), Try: docker.TryLogin})
	drivers := map[string]core.Driver{
		core.DriverDocker:  docker,
		core.DriverProcess: process,
	}

	hookBase := func() string {
		if tun.Mode() == "public" {
			return tun.PanelURL()
		}
		return "" // GitHub cannot reach a private panel; branches are checked on a timer instead
	}
	git := gitsrc.New(gitsrc.Options{Store: st, Audit: st, HookBase: hookBase, Detect: detect, DataDir: cfg.DataDir})

	var handler http.Handler // set below; the proxy only calls it once it runs
	var apps *deploy.Service
	hookHost := func() string {
		if tun.Mode() == "public" {
			return tun.PanelHost()
		}
		return ""
	}
	visits := traffic.New(st)
	front := proxy.New(proxy.Options{
		Seen:     visits.Seen,
		HTTPAddr: cfg.HTTPAddr, HTTPSAddr: cfg.HTTPSAddr, CertDir: cfg.Path("certs"), HTTPSPort: cfg.HTTPSPort, Front: cfg.Front,
		Email:     func() string { return setting(st, deploy.SettingProxyEmail) },
		PanelHost: hookHost, HookHost: hookHost,
		Panel:  http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }),
		Hooks:  git.HookHandler(),
		OnCert: func(host string, err error) { apps.OnCert(host, err) },
	})
	shares := share.New(share.Options{Dir: cfg.Path("share"), Handler: front.Tunneled, Changed: func(appID string) { apps.ShareChanged(appID) }})
	apps = deploy.New(deploy.Options{
		Store: st, Drivers: drivers, Source: git, Router: front, Proxy: proxyInfo{front}, Bus: bus, Notify: notes, Audit: st,
		DataDir: cfg.DataDir, PublicIPs: tun.PublicIPs, Share: shares, Template: catalog.Get, PanelNames: tun.PanelNames, Confirm: auth.RequireConfirm(),
	})
	git.SetDeployer(apps)
	usage := metrics.New(metrics.Options{Store: st, Drivers: drivers, DataDir: cfg.DataDir})
	warn := alerts.New(alerts.Options{Store: st, Metrics: usage, Visits: visits.Recent, Notify: notes, Audit: st})
	checks := security.New(security.Options{Store: st, Drivers: drivers, Access: tun.Mode, Audit: st, DataDir: cfg.DataDir, MailReady: mailer.Configured})
	code := scan.New(scan.Options{Store: st, Source: git, Bus: bus, Notify: notes, Audit: st, DataDir: cfg.DataDir})
	sites := uptime.New(uptime.Options{Store: st, Notify: notes, Audit: st})
	shells := terminal.New(terminal.Options{Store: st, Drivers: drivers, Audit: st, Confirm: auth.RequireConfirm()})
	jobs := tasks.New(tasks.Options{Store: st, Drivers: drivers, Notify: notes, Audit: st, Lines: apps.Lines})
	inside := files.New(files.Options{Store: st, Drivers: drivers, Audit: st, Confirm: auth.RequireConfirm()})
	copies := backup.New(backup.Options{Store: st, Drivers: drivers, Deployer: apps, DataDir: cfg.DataDir, Notify: notes, Audit: st, Confirm: auth.RequireConfirm()})

	fresh := update.New(update.Options{
		Store: st, Notify: notes, Audit: st, DataDir: cfg.DataDir, Version: version, Confirm: auth.RequireConfirm(),
		Ready: func(context.Context) error { return canReplaceItself(cfg) },
		Launch: func(ctx context.Context, script []byte, env []string, log string) error {
			return launchInstaller(ctx, cfg, script, env, log)
		},
	}, scripts.Installer)
	assistants := mcp.New(version, func() http.Handler { return handler })
	engine := httpx.New(httpx.Options{
		Auth: people, Net: tun, Static: web.Handler(cfg.Dev), Hooks: git.HookHandler(), Dev: cfg.Dev,
		Modules: []httpx.Module{people, gruntime.NewAPI(drivers), git, apps, catalog.New(), usage, warn, checks, code, mailer, notes, tun, copies, signIns, visits, sites, shells, jobs, inside, assistants, fresh},
	})
	var me running // set below, before the first request
	engine.GET("/healthz", func(c *gin.Context) {
		if nonce := c.Query("nonce"); nonce != "" && len(nonce) <= 64 {
			c.Header(proofHeader, me.proof(nonce))
		}
		c.String(http.StatusOK, "ok")
	})
	handler = engine

	// The address must be free before anything else starts, so a second copy fails with a clear message.
	main, err := net.Listen("tcp", cfg.PanelAddr)
	if err != nil {
		return fmt.Errorf("the panel cannot listen on %s: %w", cfg.PanelAddr, err)
	}
	me, gone, err := announce(cfg, main.Addr().String())
	if err != nil {
		_ = main.Close()
		return err
	}
	defer gone()
	// Live streams stay open for as long as a browser tab does; when Gocker stops, this ends them.
	streams, cut := context.WithCancel(context.WithoutCancel(ctx))
	defer cut()
	srv := &http.Server{Handler: handler, BaseContext: func(net.Listener) context.Context { return streams }, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10, ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug)}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	for _, f := range []func(context.Context){mailer.Run, notes.Run, people.Run, git.Run, apps.Run, shares.Run, usage.Run, warn.Run, code.Run, copies.Run, visits.Run, sites.Run, jobs.Run, fresh.Run, func(ctx context.Context) { extraListeners(ctx, srv, tun) }, func(ctx context.Context) {
		if err := front.Run(ctx); err != nil {
			slog.Error("proxy stopped", "err", err)
		}
	}} {
		wg.Go(func() { f(ctx) })
	}
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(main) }()
	slog.Info("Gocker is running", "version", version, "panel", "http://"+cfg.PanelAddr, "data", cfg.DataDir)
	if token, needed, err := people.SetupToken(ctx); err != nil {
		slog.Error("no setup code", "err", err)
	} else if needed {
		if out, err := os.Stdout.Stat(); err == nil && out.Mode()&os.ModeCharDevice != 0 {
			printWelcome(cfg, token)
		} else { // a log, which others on this machine may read
			slog.Info("nobody has an account yet; this command shows the address for the first one: gocker setup-token")
		}
	}

	select {
	case err = <-failed:
	case <-ctx.Done():
		err = nil
	}
	cancel()
	sctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	time.AfterFunc(time.Second, cut)
	_ = srv.Shutdown(sctx)
	_ = srv.Close()
	wg.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

// extraListeners opens the panel on the tunnel's address too. That address only exists while the tunnel
// is up, so binding is tried again until it works.
func extraListeners(ctx context.Context, srv *http.Server, tun *tunnel.Service) {
	open := map[string]net.Listener{}
	defer func() {
		for _, l := range open {
			_ = l.Close()
		}
	}()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		want := map[string]bool{}
		for _, a := range tun.ExtraListen() {
			want[a] = true
			if open[a] != nil {
				continue
			}
			l, err := net.Listen("tcp", a)
			tun.Listened(a, err) // it logs, and warns the owner when another program has the address
			if err != nil {
				continue
			}
			open[a] = l
			slog.Info("the panel also listens on the tunnel", "addr", a)
			go func() { _ = srv.Serve(l) }()
		}
		for a, l := range open {
			if !want[a] {
				_ = l.Close()
				delete(open, a)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tun.Changed():
		case <-tick.C:
		}
	}
}

func setting(st *store.Store, key string) string {
	var v string
	if _, err := st.Setting(context.Background(), key, &v); err != nil {
		slog.Error("setting not read", "key", key, "err", err)
	}
	return v
}

func detect(dir, sub string) (gitsrc.Detected, error) {
	_, p, err := build.Find(dir, core.App{RootDir: sub})
	if err != nil {
		return gitsrc.Detected{}, err
	}
	return gitsrc.Detected{Language: p.Lang, Label: p.Label, Dockerfile: p.HasDockerfile, Port: p.Port, BuildCmd: p.BuildCmd, RunCmd: p.RunCmd, Notes: p.Notes}, nil
}
