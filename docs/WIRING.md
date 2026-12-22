# Wiring

> **Who writes what right now.** `internal/tunnel` and `internal/backup` are each being written by an engineer of their own (labels `tunnel` and `backup`). If your assignment is the older combined one ("Own: internal/tunnel/ and internal/backup/", label `access`), it has been handed over: create and change no file, and finish at once with a report whose summary is "handed over to tunnel and backup".

The constructor each package must offer, so `cmd/gocker` can join them. `Run(ctx)` blocks until ctx ends and is called in its own goroutine.

```go
auth.New(auth.Options{Store *store.Store, Mail core.Mailer, Notify core.Notifier, DataDir string, PanelURL func() string}) (*auth.Service, error)
    // httpx.Module, httpx.Authenticator
    // (*Service) SetupToken(ctx) (token string, needed bool, err error)   creates <data>/setup-token (0600) while no owner exists
    // (*Service) ResetPassword(ctx, email string) (newPassword string, err error)   for the command line; also ends sessions
    // (*Service) DisableTwoFactor(ctx, email string) error                           for the command line
    // (*Service) Run(ctx)                                                            removes expired rows
auth.RequireConfirm() gin.HandlerFunc     // the *confirm* rule; API tokens never pass it

runtime.NewDocker(runtime.DockerOptions{Host string}) *runtime.Docker    // core.Driver; connects lazily, survives a missing engine
runtime.NewProcess(dir string) (*runtime.Process, error)                                                // core.Driver
runtime.NewAPI(drivers map[string]core.Driver) httpx.Module

gitsrc.New(gitsrc.Options{Store, Audit core.Auditor, HookBase func() string}) *gitsrc.Service
    // httpx.Module, core.SourceFetcher; SetDeployer(core.Deployer); HookHandler() http.Handler; Run(ctx)

proxy.New(proxy.Options{HTTPAddr, HTTPSAddr, CertDir string, Email func() string, PanelHost func() string, Panel http.Handler, HookHost func() string, Hooks http.Handler, OnCert func(host string, err error)}) *proxy.Proxy
    // core.Router; Run(ctx) error; Certificates() []proxy.Certificate; Status() proxy.Status

deploy.New(deploy.Options{Store, Drivers map[string]core.Driver, Source core.SourceFetcher, Router core.Router, Proxy deploy.ProxyInfo, Bus *events.Bus, Notify core.Notifier, Audit core.Auditor, DataDir string, PublicIPs func(context.Context) []string}) *deploy.Service
    // httpx.Module, core.Deployer; Run(ctx)

metrics.New(metrics.Options{Store, Drivers map[string]core.Driver, DataDir string}) *metrics.Service        // httpx.Module; Run(ctx); Latest() metrics.Sample
alerts.New(alerts.Options{Store, Metrics *metrics.Service, Notify core.Notifier, Audit}) *alerts.Service     // httpx.Module; Run(ctx)
security.New(security.Options{Store, Drivers, Access func() string /* access mode */, Audit}) *security.Service   // httpx.Module

mail.New(mail.Options{Store, Audit, PanelURL func() string}) *mail.Service       // httpx.Module, core.Mailer; Run(ctx)
notify.New(notify.Options{Store, Mail core.Mailer, Audit, PanelURL func() string}) *notify.Service    // httpx.Module, core.Notifier; Run(ctx)
tunnel.New(tunnel.Options{Store, Audit, PanelAddr string, DataDir string}) (*tunnel.Service, error)
    // httpx.Module, core.NetPolicy; Mode() string; PanelHost() string; PanelURL() string
    // ExtraListen() []string: private addresses the panel should also listen on; Changed() <-chan struct{}
    // PublicIPs(ctx) []string: addresses of this machine that are reachable from outside, from its own interfaces only
backup.New(backup.Options{Store, Drivers, Deployer core.Deployer, DataDir string, Notify, Audit}) *backup.Service   // httpx.Module; Run(ctx)
```

`core.Notifier` is needed by `auth` and others, and `notify` needs `core.Mailer`; build order: store → tunnel → mail → notify → auth → drivers → gitsrc → proxy → deploy → gitsrc.SetDeployer → metrics → alerts → security → backup.

## Added later

```go
scan.New(scan.Options{Store *store.Store, Source core.SourceFetcher, Bus *events.Bus, Notify core.Notifier, Audit core.Auditor, DataDir string}) *scan.Service // Routes, Run(ctx)
scan.Dir(ctx, dir string, scan.DirOptions{Online bool}) (scan.Report, error) // also used by `gocker scan <folder>`, without a panel

cli.Run(ctx, cli.Env{Args []string, Stdin io.Reader, Stdout, Stderr io.Writer, Version string, LocalToken func(ctx context.Context) (address, token string, err error)}) (handled bool, err error)
```

`cli.Run` answers `handled == false` for words it does not know, so `cmd/gocker` can go on with its own commands. `LocalToken` makes an API token directly from the database of this machine, for `gocker login` without an address.
