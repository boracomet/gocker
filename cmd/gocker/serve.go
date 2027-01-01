package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/alerts"
	"github.com/boracomet/gocker/internal/auth"
	"github.com/boracomet/gocker/internal/backup"
	"github.com/boracomet/gocker/internal/build"
	"github.com/boracomet/gocker/internal/calm"
	"github.com/boracomet/gocker/internal/catalog"
	"github.com/boracomet/gocker/internal/certs"
	"github.com/boracomet/gocker/internal/cloudflare"
	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/config"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/deploy"
	"github.com/boracomet/gocker/internal/drain"
	engines "github.com/boracomet/gocker/internal/engine"
	"github.com/boracomet/gocker/internal/events"
	"github.com/boracomet/gocker/internal/extend"
	"github.com/boracomet/gocker/internal/files"
	"github.com/boracomet/gocker/internal/gitsrc"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/lang"
	"github.com/boracomet/gocker/internal/listen"
	"github.com/boracomet/gocker/internal/mail"
	"github.com/boracomet/gocker/internal/mcp"
	"github.com/boracomet/gocker/internal/metrics"
	"github.com/boracomet/gocker/internal/notify"
	"github.com/boracomet/gocker/internal/proxy"
	"github.com/boracomet/gocker/internal/reach"
	"github.com/boracomet/gocker/internal/recent"
	"github.com/boracomet/gocker/internal/registry"
	"github.com/boracomet/gocker/internal/rent"
	gruntime "github.com/boracomet/gocker/internal/runtime"
	"github.com/boracomet/gocker/internal/scan"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/security"
	"github.com/boracomet/gocker/internal/servers"
	"github.com/boracomet/gocker/internal/share"
	"github.com/boracomet/gocker/internal/shield"
	"github.com/boracomet/gocker/internal/startup"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/tasks"
	"github.com/boracomet/gocker/internal/terminal"
	"github.com/boracomet/gocker/internal/traffic"
	"github.com/boracomet/gocker/internal/tunnel"
	"github.com/boracomet/gocker/internal/update"
	"github.com/boracomet/gocker/internal/uptime"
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

// serve runs the panel until ctx ends, or until a newer version of it takes over.
func serve(ctx context.Context, cfg config.Config) error {
	debug.SetGCPercent(50) // a little more work for the processor, clearly less memory
	if err := configureDNS(); err != nil {
		return err
	}
	if err := cfg.MakeDataDir(); err != nil {
		return err
	}
	held, err := backup.Lock(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("another Gocker is already using %s: %w", cfg.DataDir, err)
	}
	unlock := func() {
		if held != nil {
			held()
		}
		held = nil
	}
	defer unlock()
	if err := backup.FinishSwap(cfg.DataDir); err != nil {
		return fmt.Errorf("a restore was cut off, and the files from before it (*.before-restore in %s) could not be put back: %w", cfg.DataDir, err)
	}
	guard, err := update.Begin(cfg.DataDir, cfg.Source(), version, unlock)
	if err != nil {
		return err
	}
	var stayed core.Text // why the panel could not move into the background
	for {
		if err := backup.Land(ctx, cfg.DataDir, cfg.Source()); err != nil {
			slog.Error("the panel that was sent here could not be put in place", "err", err)
		}
		if since, yes := backup.Resting(cfg.DataDir); yes {
			if err := rest(ctx, cfg, since); err != nil || ctx.Err() != nil {
				return err
			}
			continue
		}
		if backup.StandsBy(cfg.DataDir) {
			next, err := standBy(ctx, cfg, guard)
			if ctx.Err() != nil {
				return err
			}
			if err != nil || next != nil {
				return guard.End(next, err)
			}
			continue
		}
		next, err := panel(ctx, cfg, guard, stayed)
		if ctx.Err() != nil {
			return err // somebody stops Gocker, so nothing takes over
		}
		if errors.Is(err, errSettle) {
			if err := guard.Seen(); err != nil { // somebody used it, so it works
				slog.Error("the notes about the last update stay unfinished", "err", err)
			}
			unlock()
			slog.Info("the panel moves into the background")
			if err = settle(context.WithoutCancel(ctx), cfg); err == nil {
				fmt.Println(say("Gocker now runs in the background and starts with this machine.", "Gocker artık arka planda çalışıyor ve bu makineyle birlikte başlıyor."))
				return nil
			}
			slog.Error("the panel could not move into the background", "err", err)
			stayed = whyStayed(err)
			if held, err = lockWithin(cfg.DataDir, stopLimit); err != nil {
				return err
			}
			continue
		}
		if !errors.Is(err, errAgain) {
			return guard.End(next, err)
		}
	}
}

// errAgain ends the panel so that it starts anew: it was moved here, or to another computer.
var errAgain = errors.New("the panel starts again")

// errSettle ends the panel so that a service of the system goes on with it.
var errSettle = errors.New("the panel moves into the background")

// panel runs everything until ctx ends. next is the version that shall take over, when that is why it ended.
// stayed is why the panel is still here after somebody wanted it to move into the background.
func panel(ctx context.Context, cfg config.Config, guard *update.Guard, stayed core.Text) (next *update.Next, err error) {
	st, err := openStore(cfg)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	release, err := st.Alone(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := moveIn(ctx, cfg, st); err != nil {
		return nil, err
	}

	var front *proxy.Proxy
	httpsPort := ""
	if cfg.HTTPSPort != "" && cfg.HTTPSPort != "443" {
		httpsPort = ":" + cfg.HTTPSPort
	}
	secureURL := func(host string) string {
		if front == nil || !front.Secure(host) {
			return ""
		}
		return "https://" + host + httpsPort
	}
	var sites *uptime.Service
	var code *scan.Service
	tun, err := tunnel.New(tunnel.Options{Store: st, Audit: st, PanelAddr: cfg.PanelAddr, DataDir: cfg.DataDir, Confirm: auth.RequireConfirm(), Person: auth.RequirePerson(), SecureURL: secureURL,
		StatusHost: func() string { return sites.StatusHost() }})
	if err != nil {
		return nil, err
	}
	bus := events.New()
	mailer := mail.New(mail.Options{Store: st, Audit: st, PanelURL: tun.PanelURL, Confirm: auth.RequireConfirm()})
	notes := notify.New(notify.Options{Store: st, Mail: mailer, Audit: st, PanelURL: tun.PanelURL})
	people, err := auth.New(auth.Options{Store: st, Mail: mailer, Notify: notes, DataDir: cfg.DataDir, PanelURL: tun.PanelURL, Version: version, Public: func() bool { return tun.Mode() == "public" }})
	if err != nil {
		return nil, err
	}
	process, err := gruntime.NewProcess(cfg.Path("process"))
	if err != nil {
		return nil, err
	}
	defer process.Close()                                    // its apps are children of this program; the next start brings them back
	stopHold := context.AfterFunc(ctx, process.HoldRestarts) // the system may stop the apps at the same moment
	defer stopHold()
	var signIns *registry.Service // needs the driver, and the driver needs it
	docker := gruntime.NewDocker(gruntime.DockerOptions{Dir: cfg.DataDir, Store: st, Logins: func(ctx context.Context) []gruntime.Login { return signIns.Logins(ctx) }})
	signIns = registry.New(registry.Options{Store: st, Audit: st, Confirm: auth.RequireConfirm(), Try: docker.TryLogin})
	drivers := core.NewDrivers(map[string]core.Driver{
		core.DriverDocker:  docker,
		core.DriverProcess: process,
		core.DriverCompose: gruntime.NewCompose(gruntime.ComposeOptions{Docker: docker, Dir: cfg.Path("compose"), Store: st}),
	})

	keep, err := certs.New(certs.Options{Store: st, Audit: st, Notify: notes, Confirm: auth.RequireConfirm()})
	if err != nil {
		return nil, err
	}
	machines, err := servers.New(servers.Options{
		Store: st, Audit: st, Notify: notes, Drivers: drivers, Local: docker, DataDir: cfg.DataDir, Confirm: auth.RequireConfirm(),
		Logins: func(ctx context.Context) []gruntime.Login { return signIns.Logins(ctx) },
		Email:  func() string { return setting(st, deploy.SettingProxyEmail) },
		Pair:   keep.Pair, Authority: keep.Authority,
	})
	if err != nil {
		return nil, err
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
	var jobs *tasks.Service
	var copies *backup.Service
	hooks := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, deploy.HookPath) {
			apps.HookHandler().ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, uptime.SignPath) {
			sites.SignHandler().ServeHTTP(w, r)
			return
		}
		git.HookHandler().ServeHTTP(w, r)
	})
	hookHost := func() string {
		if tun.Mode() == "public" && tun.TunnelHost() == "" {
			return tun.PanelHost()
		}
		return ""
	}
	visits := traffic.New(st)
	var shares *share.Service
	private := func() string { name, _ := tun.PrivateName(); return name }
	names := cloudflare.New(cloudflare.Options{
		Store: st, Audit: st, Notify: notes, Confirm: auth.RequireConfirm(), Changed: func() { apps.TunnelsChanged() }, API: os.Getenv("GOCKER_CLOUDFLARE_API"),
		Keep: func(ctx context.Context, name, token string, connected func(bool)) error {
			return shares.Keep(ctx, name, token, connected)
		},
		PanelName: private, PanelAddress: func() string { _, at := tun.PrivateName(); return at }, PanelSecure: func() bool { return front.Secure(private()) },
		OnPanel: func() { front.Retry(private()) }, Door: tun.TunnelHost,
	})
	tun.Names = names
	rented := rent.New(rent.Options{Store: st, Audit: st, Notify: notes, Machines: machines, Person: auth.RequirePerson(), Base: rentBase(os.Getenv("GOCKER_RENT_API"))})
	keepers := domains{names, rented.Domains()}
	shields, err := shield.New(shield.Options{Store: st, Audit: st, Notify: notes, Confirm: auth.RequireConfirm(), Dir: cfg.Path("countries"), Machine: machine(cfg, tun.Port)})
	if err != nil {
		return nil, err
	}
	ownNames := func() []string { // no app may take one of these
		if host := sites.StatusHost(); host != "" {
			return append(tun.PanelNames(), host)
		}
		return tun.PanelNames()
	}
	lately, err := recent.New(st, st)
	if err != nil {
		return nil, err
	}
	front = proxy.New(proxy.Options{
		Seen: visits.Seen, Shield: shields, Log: lately, Company: people,
		HTTPAddr: cfg.HTTPAddr, HTTPSAddr: cfg.HTTPSAddr, CertDir: cfg.Path("certs"), HTTPSPort: cfg.HTTPSPort, Front: cfg.Front,
		Email:     func() string { return setting(st, deploy.SettingProxyEmail) },
		PanelHost: hookHost, HookHost: hookHost, TunnelHost: tun.TunnelHost, PrivateHost: names.PrivateName, DNS: keepers, Own: ownNames,
		StatusHost: func() string { return sites.StatusHost() }, Status: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sites.ServeStatus(w, r) }),
		Panel:  http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }),
		Hooks:  hooks,
		OnCert: func(host string, err error) { apps.OnCert(host, err) },
		Kept:   keep.Kept, Authority: keep.Authority,
	})
	shares = share.New(share.Options{Dir: cfg.Path("share"), Handler: front.Tunneled, Names: front.TunneledNames(), Changed: func(appID string) { apps.ShareChanged(appID) }})
	shelf := catalog.NewShelf(catalog.Options{Store: st, Audit: st, Confirm: auth.RequireConfirm()})
	apps = deploy.New(deploy.Options{
		Store: st, Drivers: drivers, Source: git, Code: git, Changes: git, Marks: git, Tests: git, Router: front, Gates: gates{front, shields}, OwnPorts: ownPorts(cfg), Proxy: proxyInfo{front}, Bus: bus, Notify: notes, Audit: st,
		HookBase: hookBase, DataDir: cfg.DataDir, PublicIPs: tun.PublicIPs, RecordIPs: tun.RecordIPs, Share: shares, Names: keepers, Kept: keep.Kept, Template: shelf.Get, PanelNames: ownNames, Fronts: machines, Bridges: machines, Repos: git, Online: func(server string) bool { _, ok := machines.Machine(server); return ok },
		Tasks: func(ctx context.Context, p *core.Principal, a core.App, t core.Task) error {
			return jobs.Adopt(ctx, p, a, t)
		},
		Urgent: func(ctx context.Context, a core.App, v core.NewVersion) ([]core.Text, error) {
			return code.Urgent(ctx, a, v)
		},
		Newest: docker.Newest, Backup: func(ctx context.Context, app string) (string, error) { return copies.BeforeUpdate(ctx, app) },
		Restore:   func(ctx context.Context, id, app, user string) error { return copies.AfterUpdate(ctx, id, app, user) },
		WebClosed: security.WebClosed, Confirm: auth.RequireConfirm(), Person: auth.RequirePerson(), Company: people.Provider,
	})
	git.SetDeployer(apps)
	keep.TryAuthority, keep.Needed = front.TryAuthority, apps.NeedCertificate
	keep.Changed = func(ctx context.Context) { front.CertsChanged(); apps.Reroute(ctx) }
	keep.Moved = func(ctx context.Context) { front.AuthorityChanged(); apps.Reroute(ctx) }
	machines.Changed, machines.Where, visits.Aside = apps.Reroute, apps.Where, apps.Aside
	machines.Visits = visits
	machines.Shelter, shields.Spread, shields.Elsewhere = shields, machines.Spread, machines.Sheltered
	machines.Country, machines.Own = shields.Country, tun.PublicIPs
	tun.Awake = apps.Awake
	tun.Machines, tun.Where, tun.HereSSH = machines, apps.Where, func(ctx context.Context) int {
		if ports, _ := security.SSHPorts(ctx); len(ports) > 0 {
			return ports[0]
		}
		return 0
	}
	usage := metrics.New(metrics.Options{Store: st, Drivers: drivers, DataDir: cfg.DataDir})
	apps.Usage = usage.AppUsage
	notes.Disk = usage.DiskFull
	apps.Machine = func(server string) (m core.MachineState) {
		if server != "" {
			m, _ = machines.Machine(server) // without an answer nothing is known
		} else if r, ok := usage.Reading(); ok && time.Since(time.UnixMilli(r.At)) < 2*time.Minute {
			m.Cores = r.Cores
			if r.MemOK {
				m.MemUsed, m.MemTotal = r.MemUsed, r.MemTotal
			}
		}
		return m
	}
	warn := alerts.New(alerts.Options{Store: st, Metrics: usage, Visits: visits.Recent, Follow: apps.Follow, Notify: notes, Audit: st, Servers: machines.Machines})
	checks := security.New(security.Options{Store: st, Drivers: drivers, Access: tun.Mode, TunnelHost: tun.TunnelHost, Doors: tun.Doors, Audit: st, DataDir: cfg.DataDir, MailReady: mailer.Configured, KeysKept: shields.KeepsKeys, Servers: machines.Far})
	code = scan.New(scan.Options{Store: st, Source: git, Code: git, Drivers: drivers, Bus: bus, Notify: notes, Audit: st, DataDir: cfg.DataDir})
	sites = uptime.New(uptime.Options{
		Store: st, Notify: notes, Audit: st, Pass: front.OwnPass, Refuses: apps.Refuses, HookBase: hookBase, Well: front.Listening,
		Free: apps.FreeName, Leads: apps.NameLeads, Where: func(host string) (string, core.Text) {
			if slices.Contains(tun.PanelNames(), host) {
				return "", core.T("The panel uses this name now, so nobody sees the status page. Choose another name for it.", "Bu adı artık panel kullanıyor, bu yüzden durum sayfasını kimse göremiyor. Sayfa için başka bir ad seçin.")
			}
			if front.Status().HTTPS.Addr == "off" { // a web server in front of Gocker may do that part
				return "http://" + host, core.Text{}
			}
			for _, c := range front.Certificates() {
				if c.Host == host {
					return secureURL(host), c.Error
				}
			}
			return secureURL(host), core.Text{}
		},
	})
	usage.Export(apps.Export, visits.Export, sites.Export)
	shells := terminal.New(terminal.Options{Store: st, Drivers: drivers, Audit: st, Confirm: auth.RequirePerson(), Servers: machines, Metrics: usage, Tally: apps.Tally, Awake: apps.Awake})
	roads := reach.New(reach.Options{Store: st, Drivers: drivers, Audit: st, Awake: apps.Awake})
	jobs = tasks.New(tasks.Options{Store: st, Drivers: drivers, Notify: notes, Audit: st, Lines: apps.Lines, Awake: apps.Awake})
	inside := files.New(files.Options{Store: st, Drivers: drivers, Audit: st, Confirm: auth.RequireConfirm(), Awake: apps.Awake})
	disks := files.NewMachines(files.MachineOptions{Store: st, Servers: machines, Audit: st, Confirm: auth.RequirePerson(), Session: auth.SessionOnly, Still: people.Still, DataDir: cfg.DataDir})
	forward := drain.New(drain.Options{Store: st, Audit: st, Notify: notes, Confirm: auth.RequireConfirm(), Follow: apps.Follow})
	var replace func(*update.Next, error) // set below, before anything runs
	copies = backup.New(backup.Options{
		Store: st, Drivers: drivers, Deployer: apps, DataDir: cfg.DataDir, Notify: notes, Audit: st, Confirm: auth.RequireConfirm(), Person: auth.RequirePerson(),
		Spec:  apps.LiveSpec,
		Again: func() { replace(nil, errAgain) }, Newcomer: people.Newcomer, Arrived: apps.LeadHere,
		Neighbors: machines, Ports: portsOf(cfg.HTTPAddr, cfg.HTTPSAddr), Version: version,
		Direct: slices.Equal(portsOf(cfg.HTTPAddr, cfg.HTTPSAddr), []string{"80", "443"}),
	})
	machines.Needed = func(ctx context.Context, server string) error {
		if err := copies.OnServer(ctx, server); err != nil {
			return err
		}
		return tun.OnServer(ctx, server)
	}

	busy := func() core.Text {
		switch {
		case apps.Busy():
			return core.T("A new version of an app is on its way.", "Bir uygulamanın yeni sürümü yayına alınıyor.")
		case apps.Commands() > 0:
			return core.T("Somebody runs a command in an app.", "Biri bir uygulamada komut çalıştırıyor.")
		case copies.Busy():
			return core.T("A backup is running.", "Bir yedekleme sürüyor.")
		case jobs.Busy():
			return core.T("A scheduled task is running.", "Zamanlanmış bir görev çalışıyor.")
		case shares.Busy():
			return core.T("A temporary address is open. It ends when Gocker starts again.", "Geçici bir adres açık. Gocker yeniden açılınca bu adres kapanır.")
		case shells.Busy():
			return core.T("Somebody works in a terminal.", "Biri terminalde çalışıyor.")
		case disks.Busy():
			return core.T("Files are being copied.", "Dosyalar kopyalanıyor.")
		case rented.Busy():
			return core.T("A server is being opened or deleted at a company.", "Bir şirkette sunucu açılıyor ya da siliniyor.")
		}
		return core.Text{}
	}
	if err := lang.Open(filepath.Join(cfg.DataDir, "languages")); err != nil {
		slog.Warn("the languages that were fetched cannot be read", "err", err)
	}
	fresh := update.New(update.Options{
		Store: st, Audit: st, Notify: notes, Confirm: auth.RequireConfirm(), Version: version, Guard: guard, API: os.Getenv("GOCKER_UPDATE_API"),
		Tokens: git.Tokens, Busy: busy,
		Backup:  func(ctx context.Context, w io.Writer) error { return copies.WriteState(ctx, w) },
		Healthy: func(ctx context.Context) error { return healthcheck(ctx, cfg) },
		Restart: func(n *update.Next) { replace(n, nil) },
		Failed:  func(err error) { replace(nil, err) },
	})
	words := update.NewLanguages(version, os.Getenv("GOCKER_UPDATE_API"), git.Tokens)
	words.Used = people.Languages

	start := startup.New(startup.Options{
		Store: st, Audit: st, Confirm: auth.RequireConfirm(), Busy: busy, Problem: stayed,
		Look: func(context.Context) startup.State { return startupState(cfg) },
		Set:  func(on bool) error { return bootOf().Set(on) }, Settle: func() { replace(nil, errSettle) },
	})
	desk := engines.New(engines.Options{
		Driver: docker, Audit: st, Confirm: auth.RequireConfirm(), DataDir: cfg.DataDir, Fixed: os.Getenv("DOCKER_HOST") != "", Hidden: windowless(),
	})
	extras := extend.New(extend.Options{Store: st, Audit: st, Notify: notes, Git: git, DataDir: cfg.DataDir, Confirm: auth.RequireConfirm()})
	assistants := mcp.New(version, func() http.Handler { return handler })
	engine := httpx.New(httpx.Options{
		Auth: people, Net: tun, Static: web.Handler(cfg.Dev), Hooks: hooks, Dev: cfg.Dev,
		Modules: []httpx.Module{people, gruntime.NewAPI(drivers), git, apps, shelf, usage, warn, checks, code, mailer, notes, tun, copies, signIns, visits, sites, shells, roads, machines, rented, names, keep, forward, jobs, inside, disks, assistants, fresh, words, shields, desk, start, extras, lately},
	})
	if routesReady != nil {
		routesReady(engine.Routes())
	}
	var me running // set below, before the first request
	engine.GET("/healthz", func(c *gin.Context) {
		if nonce := c.Query("nonce"); nonce != "" && len(nonce) <= 64 {
			c.Header(proofHeader, me.proof(nonce))
		}
		c.String(http.StatusOK, "ok")
	})
	handler = engine

	// The address must be free before anything else starts, so a second copy fails with a clear message.
	main, err := listen.TCP(cfg.PanelAddr)
	if err != nil {
		return nil, fmt.Errorf("the panel cannot listen on %s: %w", cfg.PanelAddr, err)
	}
	me, gone, err := announce(cfg, main.Addr().String())
	if err != nil {
		_ = main.Close()
		return nil, err
	}
	defer gone()
	// Live streams stay open for as long as a browser tab does; when Gocker stops, this ends them.
	streams, cut := context.WithCancel(context.WithoutCancel(ctx))
	defer cut()
	srv := &http.Server{Handler: handler, BaseContext: func(net.Listener) context.Context { return streams }, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10, ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug)}
	visitors := listen.NewPolite(srv)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	failed := make(chan error, 2)
	takeover := make(chan *update.Next, 1)
	replace = func(n *update.Next, err error) {
		if err != nil {
			failed <- err
			return
		}
		listen.Keep() // before anything closes
		takeover <- n
	}
	tellFaults(notes)
	var wg sync.WaitGroup
	// These can begin again in the middle of their work. The others guard their parts themselves: with half of one of them
	// gone it is better that all of Gocker starts again, which takes the service two seconds.
	for what, f := range map[string]func(context.Context){
		"mail": mailer.Run, "messages": notes.Run, "accounts": people.Run, "certificates of your own": keep.Run, "alert rules": warn.Run,
		"scheduled commands": jobs.Run, "updates": fresh.Run, "languages": words.Run, "attacks": shields.Run, "extensions": extras.Run,
	} {
		wg.Go(func() { calm.Keep(ctx, what, f) })
	}
	for _, f := range []func(context.Context){git.Run, apps.Run, shares.Run, names.Run, forward.Run, usage.Run, code.Run, copies.Run, visits.Run, sites.Run, machines.Run, rented.Run, disks.Run, desk.Run, tun.Run, func(ctx context.Context) { extraListeners(ctx, srv, visitors, tun) }, func(ctx context.Context) {
		if err := front.Run(ctx); err != nil {
			slog.Error("proxy stopped", "err", err)
		}
	}} {
		wg.Go(func() { f(ctx) })
	}
	go func() { failed <- visitors.Serve(main, srv.Serve) }()
	defer time.AfterFunc(15*time.Second, listen.Rest).Stop() // the proxy has opened its ports by then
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
	case next = <-takeover:
		slog.Info("a newer version takes over")
	case <-ctx.Done():
		err = nil
	}
	cancel()
	sctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	time.AfterFunc(time.Second, cut)
	_ = visitors.Shutdown(sctx)
	_ = srv.Close()
	wg.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return next, err
}

// routesReady gets the list of all addresses. Only a test sets it.
var routesReady func(gin.RoutesInfo)

// tellFaults lets people know that a part of Gocker had a fault, once a day at most.
func tellFaults(notes core.Notifier) {
	var mu sync.Mutex
	var told time.Time
	f := func(what string) {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(told) < 24*time.Hour {
			return
		}
		told = time.Now()
		notes.Notify(context.Background(), core.Event{Kind: core.EventUpdate, Severity: core.SeverityWarning, Link: "/settings/panel", Key: "fault",
			Title: core.T("A part of Gocker had a fault", "Gocker'ın bir bölümünde hata oluştu"),
			Body: core.T("Your sites and everything else go on. If something in the panel stands still, restart Gocker. The log has the details; please report them, so that we can repair it.",
				"Siteleriniz ve diğer her şey çalışmaya devam ediyor. Panelde takılan bir şey olursa Gocker'ı yeniden başlatın. Ayrıntılar günlükte; lütfen bize bildirin, düzeltelim.")})
	}
	calm.Tell.Store(&f)
}

// extraListeners opens the panel on the tunnel's address too. That address only exists while the tunnel
// is up, so binding is tried again until it works.
func extraListeners(ctx context.Context, srv *http.Server, visitors *listen.Polite, tun *tunnel.Service) {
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
			go func() { _ = visitors.Serve(l, srv.Serve) }()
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

// portsOf lists the ports at which visitors arrive.
func portsOf(addrs ...string) []string {
	var out []string
	for _, a := range addrs {
		if _, port, err := net.SplitHostPort(a); err == nil {
			out = append(out, port)
		}
	}
	return out
}

func setting(st *store.Store, key string) string {
	var v string
	if _, err := st.Setting(context.Background(), key, &v); err != nil {
		slog.Error("setting not read", "key", key, "err", err)
	}
	return v
}

func detect(dir, sub string) (gitsrc.Detected, error) {
	several := composeIn(dir, sub)
	_, p, err := build.Find(dir, core.App{RootDir: sub})
	if err != nil {
		if several != nil { // that is all it needs
			return gitsrc.Detected{Compose: several}, nil
		}
		return gitsrc.Detected{}, err
	}
	return gitsrc.Detected{Compose: several, Language: p.Lang, Label: p.Label, Dockerfile: p.HasDockerfile, Port: p.Port, BuildCmd: p.BuildCmd, RunCmd: p.RunCmd, Pages: p.StaticDir != "", Notes: p.Notes}, nil
}

// composeIn looks for a compose file in the folder sub of the code in dir. One that cannot be read counts as none.
func composeIn(dir, sub string) *compose.Outline {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil
	}
	defer root.Close()
	for _, name := range compose.Names {
		f, err := root.Open(filepath.Join(filepath.FromSlash(sub), name))
		if err != nil {
			continue
		}
		text, err := io.ReadAll(io.LimitReader(f, compose.MaxText+1))
		_ = f.Close()
		if o, perr := compose.Peek(text); err == nil && perr == nil {
			o.File = name
			return &o
		}
		return nil
	}
	return nil
}
