# Wiring

The constructor each package must offer, so `cmd/gocker` can join them. `Run(ctx)` blocks until ctx ends and is called in its own goroutine.

```go
auth.New(auth.Options{Store *store.Store, Mail core.Mailer, Notify core.Notifier, DataDir string, PanelURL func() string, Version string, Public func() bool}) (*auth.Service, error)
    // httpx.Module, httpx.Authenticator
    // (*Service) SetupToken(ctx) (token string, needed bool, err error)   creates <data>/setup-token (0600) while no owner exists
    // (*Service) ResetPassword(ctx, email string) (newPassword string, err error)   for the command line; also ends sessions and deletes the person's API tokens
    // (*Service) DisableTwoFactor(ctx, email string) error                           for the command line
    // (*Service) Run(ctx)                                                            removes expired rows
auth.RequireConfirm() gin.HandlerFunc     // the *confirm* rule; API tokens never pass it

runtime.NewDocker(runtime.DockerOptions{Host, Dir string}) *runtime.Docker    // core.Driver; connects lazily, survives a missing engine
runtime.NewProcess(dir string) (*runtime.Process, error)                                                // core.Driver
runtime.NewAPI(drivers map[string]core.Driver) httpx.Module

gitsrc.New(gitsrc.Options{Store, Audit core.Auditor, HookBase func() string, Detect func(dir, sub string) (gitsrc.Detected, error), DataDir string}) *gitsrc.Service
    // httpx.Module, core.SourceFetcher; SetDeployer(core.Deployer); HookHandler() http.Handler; Run(ctx)

proxy.New(proxy.Options{HTTPAddr, HTTPSAddr, CertDir string, Email func() string, PanelHost func() string, Panel http.Handler, HookHost func() string, Hooks http.Handler, HTTPSPort string, Front []netip.Prefix, OnCert func(host string, err error)}) *proxy.Proxy
    // core.Router; Run(ctx) error; Certificates() []proxy.Certificate; Status() proxy.Status; Retry(host string)

deploy.New(deploy.Options{Store, Drivers map[string]core.Driver, Source core.SourceFetcher, Code core.CodeKeeper, Router core.Router, Proxy deploy.ProxyInfo, Bus *events.Bus, Notify core.Notifier, Audit core.Auditor, DataDir string, PublicIPs func(context.Context) []string}) *deploy.Service
    // httpx.Module, core.Deployer; Run(ctx)

metrics.New(metrics.Options{Store, Drivers map[string]core.Driver, DataDir string}) *metrics.Service        // httpx.Module; Run(ctx); Latest() metrics.Sample
alerts.New(alerts.Options{Store, Metrics *metrics.Service, Notify core.Notifier, Audit}) *alerts.Service     // httpx.Module; Run(ctx)
security.New(security.Options{Store, Drivers, Access func() string /* access mode */, Doors func() string /* tunnel.Doors */, Audit, KeysKept func() bool /* shield.KeepsKeys */, Servers func() []security.Far /* servers.Far */}) *security.Service   // httpx.Module

mail.New(mail.Options{Store, Audit, PanelURL func() string}) *mail.Service       // httpx.Module, core.Mailer; Run(ctx)
notify.New(notify.Options{Store, Mail core.Mailer, Audit, PanelURL func() string}) *notify.Service    // httpx.Module, core.Notifier; Run(ctx)
tunnel.New(tunnel.Options{Store, Audit, PanelAddr string, DataDir string, Confirm, Person gin.HandlerFunc}) (*tunnel.Service, error)
    // httpx.Module, core.NetPolicy; Mode() string; PanelHost() string; PanelURL() string
    // Machines (*servers.Service), Where func(appID string) string, HereSSH func(ctx) int: set before Run(ctx), which keeps the doors to the servers and their own tunnels; OnServer(ctx, id) error: goes into machines.Needed beside the one of backup; Doors() string: their addresses, "" while switched off
    // ExtraListen() []string: private addresses the panel should also listen on; Changed() <-chan struct{}; Listened(addr string, err error): result of opening an address of ExtraListen
    // AllowedPlain(ip netip.Addr) bool: may this address use the panel without TLS
    // PublicIPs(ctx) []string: addresses of this machine that are reachable from outside, from its own interfaces only
backup.New(backup.Options{Store, Drivers, Deployer core.Deployer, DataDir string, Notify, Audit}) *backup.Service   // httpx.Module; Run(ctx)
```

`core.Notifier` is needed by `auth` and others, and `notify` needs `core.Mailer`; build order: store → tunnel → mail → notify → auth → drivers → gitsrc → proxy → deploy → gitsrc.SetDeployer → metrics → alerts → security → backup.

## Added later

```go
scan.New(scan.Options{Store *store.Store, Source core.SourceFetcher, Code core.CodeKeeper, Drivers *core.Drivers, Bus *events.Bus, Notify core.Notifier, Audit core.Auditor, DataDir string}) *scan.Service // Routes, Run(ctx)
reach.New(reach.Options{Store *store.Store, Drivers *core.Drivers, Audit core.Auditor}) *reach.Service // httpx.Module

scan.Dir(ctx, dir string, scan.DirOptions{Online bool}) (scan.Report, error) // also used by `gocker scan <folder>`, without a panel

cli.Run(ctx, cli.Env{Args []string, Stdin io.Reader, Stdout, Stderr io.Writer, Version string, LocalToken func(ctx context.Context) (address, token string, err error)}) (handled bool, err error)
```

`cli.Run` answers `handled == false` for words it does not know, so `cmd/gocker` can go on with its own commands. `LocalToken` makes an API token directly from the database of this machine, for `gocker login` without an address.

`auth.Service` also implements `httpx.Rechecker`: `Still(ctx, p *core.Principal) bool` is a read-only question whether p has exactly the role, capabilities and grants it had when its request began, the account and session or token are still valid, and the two-step rule is met. `httpx.Bind` asks it after the body arrived, `httpx.Stream` every 20 seconds.

New in 0.3. All of them are `httpx.Module`; those with something to do in the background have `Run(ctx)`:

```go
store.Open(source string, box) (*store.Store, error)         // source: a file, or postgres://…
registry.New(registry.Options{Store, Audit, Confirm, Try func(ctx, runtime.Login) error})   // also gives runtime.NewDocker its sign-ins
servers.New(servers.Options{…}) (*servers.Service, error)   // its drivers join those of this machine under core.Place(driver, serverID)
certs.New(certs.Options{…})              // people's own certificates and the authority; set TryAuthority, Changed and Moved before Run
cloudflare.New(cloudflare.Options{…})    // proves names to the certificate authority, too
traffic.New(store); uptime.New(uptime.Options{Store, Notify, Audit})
terminal.New(terminal.Options{Store, Drivers, Audit, Confirm, Servers, Metrics, Tally}); files.New(…); files.NewMachines(files.MachineOptions{Store, Servers, Audit, Confirm, Still: people.Still, DataDir}); tasks.New(…)
drain.New(drain.Options{Store, Audit, Confirm, Follow})      // Follow: deploy.Service.Follow, the live lines of every app
shield.New(shield.Options{Store, Audit, Notify, Confirm, Dir, Machine})   // proxy.Options.Shield asks it about every visitor; Machine is how it reaches nft
update.New(update.Options{…}); engine.New(engine.Options{…}); mcp.New(version, handler)
startup.New(startup.Options{…})          // Settle: ends the panel, then settle() in cmd/gocker makes it a service of the system
```

New in 0.4:

```go
rent.New(rent.Options{Store, Audit, Notify, Machines, Person, Base})   // Machines: internal/servers. Person: auth.RequirePerson(), because these routes cost money
```

`rent.Options.Base func(company string) string` is another address for the API of a company, for trials with a copy of it. `cmd/gocker` reads it from `GOCKER_RENT_API="hetzner=http://127.0.0.1:9000,vultr=http://127.0.0.1:9001"`; without it every company is asked at its own address.

`rented.Domains()` makes DNS records with the same accounts. `domains{names, rented.Domains()}` in `cmd/gocker/names.go` puts it together with Cloudflare; that is what `deploy.Options.Names` and `proxy.Options.DNS` get.

`cmd/gocker/serve.go` is the place where all of this is joined; read it for the full options.

## Decided after the review of access rights

- `core.Principal.LevelOn(app)` decides what somebody may do with an app. No package keeps its own copy of the rule.
- `tunnel.Service.PanelNames() []string` returns every name under which the panel is opened (`hosts` and `panelHost`). `deploy.Options.PanelNames func() []string` takes the place of `PanelHost`; no app may take one of these names.
- `core.Sandboxer` is a driver that can start a throwaway copy of an app: no network, no storage of the app, no port. `backup` lets it read a database backup, with what `(*deploy.Service).Spare(ctx, app)` says about the live version. A driver without it only gets the file checked.
- A token with `Principal.Full` passes `auth.RequireConfirm()`, others never do. Routes behind `sessionOnly` (people, passwords, two-step sign-in, passkeys, tokens, sign-in settings) refuse every token, so a key can never make itself stronger or lock its owner out. `auth.RequirePerson()` is the *confirm* rule without the keys: for the terminal and for copies of the whole panel. New routes that could do that belong behind `sessionOnly`.
- `mail.Options`, `tunnel.Options` and `backup.Options` have `Confirm gin.HandlerFunc` (from `auth.RequireConfirm()`). When it is nil, the routes marked *confirm* refuse.
- `auth.Options.Public func() bool` tells whether the panel is open to the internet. Then everybody with `*` needs the two-step sign-in, whatever the setting says.
- The proxy never passes the panel's own cookies (`gocker_session`, `gocker_known` and both with the prefix `__Host-`) on to an app.
- Who may open an app is `core.Route.Guard`. The proxy asks before it does anything else with a request, also on a temporary address and while the app is stopped, and keeps whoever knows the password in with the cookie `gocker_pass` (30 days, signed with a key that is new with every password), which the app never sees. Answers of a guarded app are marked `private`, so no cache in between keeps them. A lock that cannot be read any more fits no password: the site stays closed. On servers that receive their visitors themselves `servers` writes the same rules for the web server there, except the limit per minute.
- `core.Route.Notice` is the maintenance page in the owner's words. The proxy shows it after the question who may open the app, and it uses the same words when the app is stopped or does not answer. `servers` does the same, except for an app that does not answer.
- `uptime.Options.Pass func(host string) *http.Cookie` is `(*proxy.Proxy).OwnPass`: a pass of two minutes that only looks, so that the panel's own check does not call a guarded site down, or one that shows its maintenance page. For names whose visitors go straight to a server there is no pass; `Refuses` is `(*deploy.Service).Refuses` and tells whether the answer 401, 403 or 503 is what the owner wants. `Well` is `(*proxy.Proxy).Listening`, asked before every sign of life.
- The public status page is `(*uptime.Service).ServeStatus` under the name `StatusHost()`; `proxy.Options` has both. `proxy.Options.Own` and `deploy.Options.PanelNames` contain that name, so no app and no star takes it. `uptime.Options.Free` and `Leads` are `(*deploy.Service).FreeName` and `NameLeads`, `Where` tells the address once there is a certificate.
- `alerts.Options.Servers` is `(*servers.Service).Machines`: the last look at every server, with nothing but the name and the cores for one that is silent. `Unseen` and `traffic.Service.Aside` come from `(*deploy.Service).Aside`: apps whose visitors never pass this machine.
- Two versions of an app can run side by side: `core.Route.Trial` names the second one. The proxy gives every visitor one of them and keeps him there with the cookie `gocker_version`, which the app never sees. What the visitor chose himself with the link (`?gocker-try=KEY`, back with `?gocker-try=off`) counts first, then the addresses in `From`, then `Percent`. `KEY` is made for one trial; the proxy takes it out of the address before the app sees it. `proxy.Visit.Version` and the table `traffic_versions` keep the visits of both apart, and `GET /apps/:id/traffic` returns them as `versions`. Apps that a server publishes itself (`core.Fronts`) ignore `Trial`. When the second version gives no answer, the live one is asked instead, unless the request may already have done something; `Visit` still counts it as a failure of the second one.
- `deploy` keeps the second version in `app_trials`, one per app at most. As long as there is one, everything that publishes (a push, a click, the CLI, an assistant) replaces the version on trial and never the live one; only `OpenTrial` and a rollback change what everybody sees. Apps that store data never run twice. The live version is always `apps.current_id`, so code that asks for the version of an app needs to know nothing about trials; whoever deletes or counts containers does.
- `http://gocker.localhost:<port>` is the panel's address on its own machine, so that apps on `127.0.0.1` do not receive its cookie. `tunnel` accepts this name in every mode; `127.0.0.1` keeps working.
- Built images are called `gocker/<slug>:<number>-<random>`, so nobody can guess another app's image.
- `(*auth.Service) LocalToken(ctx, name string) (token string, err error)` makes a token with write access for the first active owner, valid for one year, and records it; an earlier one of the same name is replaced. For `gocker login` on the machine itself.
