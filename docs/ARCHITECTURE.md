# How Gocker is built

One Go binary holds everything: the web panel, the API, the reverse proxy, the build and deploy engine, and the database (SQLite, no CGO; or a PostgreSQL server named in `GOCKER_DB`). It runs on Linux, macOS, Windows and FreeBSD, on amd64 and arm64.

## Rules

1. **Clean room.** Gocker is an independent design. Nobody working on it reads, copies or translates the source code of haloy or any other deployment tool, and that includes API clients written for them. Public standards and official docs (Docker Engine API, GitHub REST API, RFCs, WireGuard) are fine.
2. **Few resources.** Target: as little memory as possible when idle (45 MB in 0.4, see BENCHMARK.md), no background work faster than every 10 seconds unless somebody is watching, no polling from hidden browser tabs. What only some need is made when it is first used: package variables hold regular expressions of `internal/lazyre`, not of `regexp`. Releases and the tests on GitHub are built with `GOFLAGS=-tags=nomsgpack`, which leaves out a data format of the web framework that Gocker never speaks. No new dependency without a strong reason; the standard library comes first.
3. **Safe by default.** The panel listens on 127.0.0.1 only. Secrets are sealed in the database, never logged and never returned by the API. Apps publish their ports on 127.0.0.1 only; the proxy is the only thing that faces the internet, also for the ports that people open for apps which do not speak HTTP.
4. **Plain words.** Every sentence a person can read is a `core.Text` and exists in every language. It says what happened and what to do next, without jargon. English is the main language and the default everywhere.
5. **Honest.** Show "not checked" when something was not checked. Never show an invented number.

## Pieces

| Package | Job |
|---|---|
| `internal/core` | shared types, the access model, the interfaces between modules |
| `internal/lang` | the languages: one file each, read only when somebody uses it |
| `internal/httpx` | the guarded Gin engine: address and host checks, origin check, sign-in, errors, live streams |
| `internal/store` | the database: SQLite in a file or PostgreSQL, schema, shared queries, the move from one to the other |
| `internal/config`, `internal/listen` | the few settings needed before the database opens; the open ports, which go over to the new program during an update, and an end for a web server that answers everybody who is already in (`Shutdown` of Go drops a request that arrives right after it) |
| `internal/secret` | seals values (XChaCha20-Poly1305) |
| `internal/events` | live messages for browsers |
| `internal/auth` | first-run setup, sign-in, 2FA (authenticator app, passkeys), password rules, sessions, people, roles, invitations, API tokens, audit list, the company account (OpenID Connect) and its directory (SCIM) |
| `internal/runtime` | the drivers: `docker` (Docker or Podman, through the Engine API), `compose` (several containers, with Docker Compose) and `process` (no containers) |
| `internal/compose` | understands compose files: their parts, what would reach beyond their own containers, what has to change; also reads a pasted `docker run` command, and refuses an option it does not know instead of leaving it out silently |
| `internal/engine` | opens or installs Docker Desktop, OrbStack or Docker's own packages on this computer |
| `internal/servers` | runs apps on other machines: one SSH connection each, to their Docker; puts a small proxy there when visitors come directly, tells it who is shut out (one empty file for each address in the memory of its container, so a ban changes no configuration), reads its log for `internal/shield`, has a small shell and awk program there add up the visits for `internal/traffic` and count what one visitor sends (`visits.go`), renews it, and makes the names of apps work across machines |
| `internal/registry` | sign-ins for private images |
| `internal/build` | recognises the language of a project and writes a Dockerfile for it |
| `internal/gitsrc` | GitHub accounts (each one a private GitHub App of its owner; access lasts an hour and stays in memory), GitLab, Gitea, Forgejo and GitHub Enterprise with a token, any other Git server with a password or a deploy key; repositories, checkout, webhooks, branch checks; Git submodules (`submodules.go`) and the large files of Git LFS (`lfs.go`); code that people send themselves, kept in the folder `uploads` |
| `internal/vault` | reads single values from HashiCorp Vault or OpenBao, and (`stores.go`) from AWS Secrets Manager, Azure Key Vault, Doppler, Google Secret Manager and Infisical, and (`managers.go`) from a 1Password Connect server and Bitwarden Secrets Manager; `internal/deploy/vault.go` gives them to shared variables |
| `internal/cloudkey` | signs requests for Amazon and asks for access at Google, for `internal/rent` and `internal/vault` |
| `internal/deploy` | apps, deployments, rollbacks, apps that sleep until somebody visits them (`sleep.go`; `internal/proxy` wakes them through `core.Doze`, everything else through `Awake`), several copies, also on several machines, a version on trial, moving an app to another machine, copies of an app, projects and their environments, domains, redirects, crash watching |
| `internal/appfile` | reads and writes `gocker.yaml`, the settings an app brings along with its code, and the file of a whole panel for `gocker export` and `gocker apply` |
| `internal/movein` | reads the apps of a Coolify or Dokploy through its public API, or those of Kamal from its containers (`kamal.go`), and says them in Gocker's words, with a note for everything that is different here. For a panel on the same machine it also compares that with the containers that really run (`onserver.go`), and makes itself a key there that lives for an hour (`makekey.go`), for which it may have to switch on the API of Coolify for that moment; nothing else is ever written there. `afar.go` says what of an app on another machine can be copied, and how |
| `internal/catalog` | ready-made apps and databases: those in the program, those saved here and the list of the owner |
| `internal/proxy` | reverse proxy with automatic certificates; asks for the password of an app or for a company account, and keeps out addresses; passes TCP and UDP on for ports opened for apps (`gates.go`) |
| `internal/certs` | certificates people bring along (the key is sealed), the warning before one ends, and which authority gives out all others; `internal/proxy` and `internal/servers` ask it |
| `internal/share` | temporary addresses: runs one `cloudflared` per app, which reaches only that app through a listener of its own |
| `internal/cloudflare` | DNS records, the permanent tunnel and certificates through a Cloudflare account |
| `internal/reach` | carries the connection of a program on somebody's own computer to the port of an app, for `gocker connect`; no port is opened for it |
| `internal/socket` | the WebSockets of the terminal and of `gocker connect`: either side may take nothing for as long as it has to, and the connection ends only when the other side is gone. Use it instead of the library itself, which gives up after five seconds |
| `internal/metrics`, `internal/alerts` | machine and app usage, alert rules |
| `internal/traffic` | visits of every app: how many, how fast, how many went wrong. Numbers only, never who. Sums of servers that count themselves go into the database together with the mark up to where they are there (`far.go`), so each counts once |
| `internal/uptime` | asks addresses regularly whether they still answer |
| `internal/drain` | sends logs to a service elsewhere (Loki, JSON over https, syslog) |
| `internal/terminal`, `internal/files`, `internal/tasks` | a command line, the files and scheduled commands inside an app's container; a command line and the files of this machine and of the servers, for people only, no keys |
| `internal/sftp` | the files of a server through its SSH connection. What the server answers is not trusted: a name with `/` in it is refused |
| `internal/security` | checks the machine and explains what to fix; reads the same from the other servers with one script over SSH (`far.go`), when somebody opens that page or the start page |
| `internal/mail`, `internal/notify` | outgoing mail with retries, DNS check for mail, notification channels |
| `internal/tunnel` | who may open the panel; WireGuard split tunnel wizard; doors through which devices in the tunnel reach the servers; a WireGuard tunnel of its own for a server |
| `internal/backup`, `internal/s3` | backups of the panel, of app storage and of databases without stopping them; encrypted copies in S3 storage or in a folder over SFTP (`box.go`); opening them now and then to see whether they work; taking a PostgreSQL back to any moment; moving the whole panel to another computer |
| `internal/scan` | looks through code for secrets, vulnerable packages and risky Dockerfiles, and into images for packages with known holes |
| `internal/service` | installs Gocker as a system service on every platform |
| `internal/update` | replaces Gocker by a newer release and goes back when that does not come up |
| `internal/shield` | shuts attackers out, closes sites to countries, tells a rush of visitors from an attack and writes the port rules of the machine (nftables) |
| `internal/mcp` | lets AI assistants use the public API with a key of their own |
| `internal/cli`, `internal/tui` | the client commands and the interactive terminal interface; both only use the public API |
| `internal/ignore` | understands `.gitignore` files |
| `internal/prom` | writes numbers in the text format of Prometheus |
| `internal/startup` | whether Gocker starts together with the computer |
| `cmd/gocker` | command line and wiring |
| `web` | the panel's pages: plain HTML, CSS and ES modules, no build step, embedded in the binary |

## Languages

English and Turkish stand in the code, next to each other: `core.T("Save", "Kaydet")` in Go, `t('Save', 'Kaydet')` in the pages. Every other language is one file, `internal/lang/<code>.json`, that maps the English sentence to its translation. Values are placeholders, so each language can put them where its grammar wants them: `core.Tf("%s has %d apps", …)` is `"{0} has {1} apps"` in the file.

The panel follows the language of the account, the terminal the one of the last `gocker login` (or `GOCKER_LANG`), a mail the one of its reader, and the pages visitors see when an app is down follow the visitor's browser.

`go test ./internal/lang` reads the source code and fails when a sentence is missing in a file, has lost a value, or is not used any more. To add a language, add it to `lang.All` and to `LANGS` in `i18n.js`, create its file with `{}`, and let the test write what is missing:

```sh
go test ./internal/lang -run Languages -args -missing /tmp/missing
```

## How a deployment works

1. A request is queued. One deployment per app runs at a time, at most 2 builds overall (1 on machines with less than 2 GB of memory). A newer request replaces one that is still waiting.
2. The code is checked out into `<data>/work/<deployment>` and built into an artifact (an image, or a release folder for the process driver). When the code holds a [gocker.yaml](APP-FILE.md), its text is kept with this version, and `InstanceSpec`s for it are made from it: `Service.complete` lays it over the settings of the panel each time something starts, so a version that is gone back to, repaired, copied or moved uses the file it was built with. When a version goes live, `keepSettings` writes the outcome into the app, and the values of the panel under it into `App.FromFile`.
3. An app may have a command that comes before a new version (`beforeCmd`). It runs once with the new artifact, the app's variables, config files and volumes: next to the old instance when the app has no volumes, after the old one was stopped when it has. If it ends with an error, nothing else happens and the old version stays (or is started again).
4. Without volumes: the new instance starts next to the old one. When it is healthy the proxy switches in one step, the old one gets 10 seconds to finish its requests and is removed. If it never becomes healthy it is removed and the old one keeps serving.
5. With volumes two copies must not write to the same data, so the old instance is stopped first. If the new one fails, the old one is started again.
6. The newest 5 artifacts of an app are kept for rollbacks.
7. The other copies of an app start one after the other before the switch, also those on [other machines](#one-app-on-several-machines), and the proxy shares the visitors among all of them. When one does not start, the version goes live with those that work and the periodic check tries again later. Only for apps that keep no data of their own. With `copiesMax` the number follows the load (`load.go`): the periodic check reads the figures that `internal/metrics` collects once a minute, changes `copies_now` by one, and the usual repair does the rest.
8. A version on trial (`trial: true`) stops after step 4's "healthy": both keep running until a person opens it to everybody or takes it back.
9. After step 3, when its artifact is ready, a version can end as `waiting`: somebody has to agree (`app_releases`), or it is a time in which nothing goes live. It holds neither the lane nor a build slot. An approval or the end of that time queues the same deployment again, and it goes on with what was built. A newer version that is ready takes its place. Rollbacks, moves and trials that only testers see never wait.

## What earlier versions wrote

`internal/deploy/oldlogs.go`. Before an instance is removed, the end of its output is written to `<data>/logs/apps/<app>` with the time of every line: at most 10,000 lines and 2 MB of text for each instance, compressed, and 5 MB of files for each app, where a small file counts as the 4 KB it takes on the disk. Nothing runs for this while an app works. Containers of a compose app are changed in place, so their output is kept before every update, and only what is newer than the last file. Apps without a container end together with Gocker; their files, named after the app and the version, are taken over in the background at the next start, and of them only the 2 MB count. A search reads what the instances still hold and then these files.

Secret values are hidden before anything reaches the disk. For that the values that versions were started with are remembered, sealed, also after others took their place (the last 200 of an app).

## One app on several machines

`internal/deploy/spread.go`. An app without data of its own can run on more machines than the one it belongs to (`App.AlsoOn`), with `copies` instances on each. Its own machine stays its home: versions are built and kept there, and the instance there is the one that everything else works with (terminal, trial, first command). The others hold only the version that is live.

- **A new version** is brought to the other machines first, while the old one still answers everywhere: by its digest from the registry, or from the home machine as an image. Then it starts at home, then on the others, and the proxy switches to all of them in one step. A machine that is away or refuses holds nobody up; the periodic check brings the version there later, in the background, at most two at a time.
- **Visitors** always come through the panel's machine, because only that one reaches all others. A visitor stays with one copy; when it cannot be reached the next one answers. As soon as the check finds a machine silent, its copies get no visitors until it answers again. If no machine answers, all addresses stay in the table: the panel may be the one that is cut off.
- **When the home machine is lost** the others go on. Moving the app to one of them needs nothing from the lost one, because the version is there already.
- **What nobody wants any more is removed**, but only containers and images, never stored data. The check looks at the machines of an app all the time, and at every other server each ten minutes, since an app can be taken off a machine while that is away. For an app that was deleted meanwhile, a line in `left_behind` remembers where it still runs.

This keeps an app online when a server fails. It does not when the panel's own machine fails.

## Names across machines

Containers find each other by the short names of their apps, but only on one machine. Where an app names one that runs somewhere else, there is a bridge (`internal/servers/bridges.go`): a small nginx container that answers to that name in the network of the apps and passes every connection on to a door. The panel holds the door and takes each visitor to the place where the app runs at that moment, so nobody has to be told when it moves.

- **On a server** the door is a socket in `~/.gocker/<server>`, a folder that only the account and root can open, and it leads through the SSH connection. So nothing listens on any network, no port has to be opened, and what goes over the internet is encrypted. On the panel's machine it is a socket in the data folder, or where containers cannot use one (Docker Desktop) a port of 127.0.0.1.
- **Which ones are needed** is read from the variables and config files an app starts with (`internal/deploy/bridges.go`): the name of another app as a host, such as `postgres://…@main-database:5432`. They are up before the app starts. When one cannot be built the app starts all the same and its log says so. A name that stands only in the code of an app is not found. A bridge leads to the app's own port and no other.
- **What this costs:** everything goes through the panel's machine, so a database on another machine answers slower than one beside the app, and while the panel restarts these connections break. A preview that must not reach the other apps gets no bridges. On its machine a bridge can be used by every app, as the app itself could if it ran there.

## Public repositories on GitHub

GitHub's API answers 60 questions an hour for an address without an account, and other people may share the address. So a public repository without an account is read as any other Git server is (`smarthttp.go`, `gitcmd.go`): the branches, their newest commits and the default branch from the list of refs, the code, the words of a commit and its submodules with the program git. `public.go` steps in where git is missing, too old or fails: the code then comes as the archive of GitHub's website, which is no question to the API either. Only then is the API asked, for the words of a commit (without an answer they stay empty), for whether an older version belongs to the branch, and for the commits of submodules. An archive leaves out what `.gitattributes` marks with `export-ignore`; git brings it. Connected accounts use the API as before.

## Submodules and large files

A checkout is completed before the app sees it. **Submodules** are read from `.gitmodules`: the commit comes from the tree, or, where the code came as an archive of GitHub, from its API because archives leave it out. Public ones are downloaded without any access. Whoever can write to a repository also writes its `.gitmodules`, so a private one is only read when somebody who manages both repositories chose it on the page of the project (`git.may_read` in the settings); the log says so instead of using another access silently. The deploy key of a project is tried on its own server, because only the owner of that server can have added it there. All submodules together count towards the limits of one project (1 GB, 200,000 files), and there are at most 100, five levels deep.

**Git LFS** needs no program: Gocker asks the server for the files that the small placeholders name, compares each one with its SHA-256 and puts it in place. Access is only shown to the server of the repository, below its own address. One project gets up to 2 GB. Downloaded files stay in the folder `lfs/<repository>` (2 GB for all, the oldest go first), since many servers count what is downloaded; one repository never gets a file from the folder of another. `fetchinclude` and `fetchexclude` in `.lfsconfig` work, and so does `update = none` in `.gitmodules`.

What cannot be had for a lasting reason stays empty, with a line in the log, so a project that worked without it still works. What failed for a passing reason stops the new version, and so do large files that were there for the version before: an app must not lose its pictures quietly.

## Projects that are kept apart

Every app has a room (`core.RoomOf`): the network that all share, that of its project when it is kept apart (`gocker-<panel>-<project>`), or one for previews. A container is in exactly one of them. Nothing remembers that a move is due: `Driver.List` tells the rooms of every container, and each look compares them with what the database says (`internal/deploy/rooms.go`). So a restart in the middle and a server that was away are made good by the next look. `Rehouse` connects a running container with the new network first and then disconnects it from the old one; its port on the machine may change with that, which the same look notices. Bridges between machines exist inside a room only, and the front of a server is in all of them. `TidyRooms` removes a network when no container needs it any more, a quarter of an hour after it was last asked for at the earliest.

## Previews of pull requests

`internal/deploy/previews.go` asks `internal/gitsrc` once a minute, and soon after a webhook, which requests into an app's branch are open, and makes the previews fit: a missing one is created as an app of its own (`App.Preview`), one whose request is closed is deleted with its data. An answer that does not come closes nothing, and when the list is too long to be read to its end, each missing request is asked for by its number first.

Nobody has looked at the code of a request yet, and it runs. So a preview gets no secret, no address with a password in it, no variable that contains the name of another app and no secret config file, unless somebody chose that for previews. This is decided each time a version starts (`Store.PreviewEnv`), so a secret that is added to the app later stays out as well. Previews also run in a container network of their own (`InstanceSpec.Apart`), where the other apps cannot be reached; a database without a password would be open to them otherwise. Once somebody gives them a value that leads to another app, they join the usual network with their next version. What `gocker.yaml` in the request says does not count for that. Docker on Linux keeps two networks apart completely, and Podman does when the network is made with `isolate=strict`; a Podman that does not know this starts no preview. Docker Desktop does not: a container there reaches the ports of other networks and whatever listens on the computer itself. The panel says so where previews are set up (`KeepsApart`), as it does for compose projects with Podman. Requests from forks get no preview, because anybody can open one. Apps that run directly on the machine, or that may use it, cannot have any. Whoever may see an app sees its previews; a password in front of it stands in front of them too.

## Names and certificates

A host is looked up in the table of the proxy as it is, then with its first part replaced by a star. A star never covers a name under which the panel is opened, because browsers would send the panel's cookies to the app. A name can hold paths of other apps; the longest one that fits wins, and each path has the guard of the app it leads to, not that of the name.

A name gets its certificate over port 80, or through a DNS record when the account that looks after its domain is connected. A name with a star can only use the second way. The names that apps get by themselves (`internal/deploy/address.go`) share the certificate of `*.<that name>` whenever it can be had, which spares the few that the authority gives out per week and keeps the names of apps out of the public lists. When names begin to share one, the certificate from before stays in use until the new one is there.

DNS records are made at Cloudflare (`internal/cloudflare`) or at another company through one of the accounts in `rent_accounts` (`internal/rent/domains.go`). `cmd/gocker/names.go` puts both together: a name goes to whoever has the longest domain it belongs to, and to Cloudflare when both have the same. At Cloudflare our records carry a comment. Other companies have nothing like that, so each record is written into `rent_records`, onto the disk, before it is made, and its row goes only after the company has deleted it. Only what stands there is changed or deleted without a question. A new address is added before the old one goes, and when something breaks off, Gocker goes back to what was there.

The authority looks at a DNS record once and counts failures. So nobody calls it before all name servers of the domain show the record, asked directly and not through the resolver of this machine. Companies that publish every few minutes get up to 20 minutes for that, and a try for such a name 30; the other certificates do not wait for it. A name that can be proven over its ports too gives up on the record after six minutes and takes that way. When the authority does not see the record although we did not notice that, it goes on over the ports as well. A text that was left behind because Gocker was killed or the company was away is taken away at the next start, or ten minutes later and then at growing distances. The address of a name whose app is gone is removed the same way as records follow a move: `names_due` keeps the name until that has worked. Which domains an account has is asked at most every six hours, and only while something uses them.

## Several machines

The panel stays one program on one machine. A server needs SSH and Docker, nothing of Gocker. The panel keeps one SSH connection per server, speaks the Docker API through it, and remembers the server's key, so another machine in between is noticed. Visitors either come to the server itself, where a small container of ours holds the ports 80 and 443 and gets its routes from the panel, or through the panel's machine.

Every panel writes a number (its turn) to its servers. When a panel moves to another computer the new one takes the next number, and an old panel that sees a higher one than its own does not touch that server any more.

A version is made where its app runs, unless a machine was chosen for that under Servers (`internal/deploy/builder.go`). Then that machine builds the image, the panel passes it on to the machine of the app, and the first one forgets it. When the two have different processors the app's own machine builds after all; when the chosen one does not answer, the deployment fails and says so, because building on a small server without being asked could take down what runs there.

## Doors to other machines

Devices in the tunnel can reach the servers too, without a tunnel on the servers and without an open port. The last /27 of the tunnel's network belongs to the machines: every server gets the next free address of it (`tunnel_places`), and this machine normally the first. A door (`tunnel_doors`) is a port at such an address, usually the real port plus 20000, so that browsers never refuse it and nothing else on the machine has it by accident.

- **Gocker itself listens** at these addresses, and only while a person has switched it on and the tunnel is up. Nothing is forwarded by the system, so there is no `ip_forward` and no rule for NAT. A connection to a server goes through its SSH connection, one to an app to where the app runs now.
- **All 30 addresses stand in the settings of WireGuard from the start**, also in those of the devices. A server or a door that comes later therefore changes neither the tunnel nor a device. A tunnel from before needs one restart, and a device from before one changed line; the panel says so.
- **Who gets in:** WireGuard proves the address of a device, and Gocker looks up whether this device has the right. Everybody else is cut off before anything is dialled. Taking the right away, removing the device or closing the door ends open connections.
- **The panel does not answer there.** Browsers send a cookie to every port of an address, so the panel refuses these addresses as its name and never listens at them, also not with a wide list of networks.
- Address and port are fixed. They stay when a standby takes over and when the panel moves to another computer. After a move the doors of the panel's own machine lead to the new computer, all others to the same machines as before.

### A tunnel of its own for a server

Doors hang on the panel's machine. A Linux server can therefore have a tunnel of its own beside them (`own.go`, `own_script.go`, `tunnel_own`). Its address comes from the /27 before the last one and has the same number as its doors. On a device it is one more `[Peer]` in the same tunnel, because a phone runs only one VPN at a time.

- **One script** sets everything up and brings it up to date: it installs WireGuard, makes the interface `wg-gocker`, opens the port in ufw or firewalld and starts it through systemd or OpenRC. The interface is not called `gocker`, because a standby panel on that server needs that name. New devices come in without a restart.
- **Keys:** the server makes its private key itself and never shows it. The preshared key of a device and a server is an HMAC of the device's own one, so nothing more is stored and no server learns the key of another.
- **Where the panel is root there**, or may use sudo without a password, it runs the script itself whenever the devices are others than those in `applied`. Elsewhere it leaves the script in the home of its account (`~/.gocker/tunnel-<id>.sh`, only for that account, it deletes itself) and shows one line. It does not lie in `~/.gocker/<id>`, because containers see that folder. What the server has stands there in `/var/lib/gocker-tunnel/state`, without secrets.
- **What a device knows** stands in `tunnel_peers.knows`. When the key, address or port of such a server changes, the panel says that the device needs a new code. A new code is a new key and a new address: with the old address a lost key would keep the rights of the device until the panel's tunnel was told.
- **It ends when the panel comes to that server**, by a takeover or a move. Both tunnels would have a way to the same devices, so the steps there begin with ending the old one, and the script refuses a machine that has the panel's tunnel.

## Moving the panel

`POST /backups/move` stops the apps of this computer, copies their data and packs it with the panel's own backup into one file, encrypted with a passphrase. The new computer opens the file during its setup and starts the apps one after the other. The old panel rests (`<data>/moved.json`) and looks after nothing; `gocker wake` ends that. The rules for the ports of the old machine come along switched off, because nobody has tried them on the new one.

## Converting a server of Coolify, Dokploy or Kamal

`internal/deploy/takeover*.go` turns the machine of another panel into one of ours. The old containers are never changed, only stopped, and their data is only read, so there is a way back at any time until a person removes the old panel by hand.

1. **Look.** `movein` finds the panel among the containers, reads its apps through its API and compares each one with what runs. What an app may do with the machine itself needs a person's agreement. The data is measured: a copy has to fit, and 1 GB has to stay free.
2. **Prepare**, while everything goes on over there. Each app is made here with `desired: stopped`, and its ID is written down before that, so none can be left behind unknown. Its first version takes the image that runs (`Adopt` in `internal/runtime/docker_neighbor_data.go`): pinned to its content when a registry has it and it starts as the image says, otherwise as an image of our own, made from a fresh container without its variables. The version then waits with `waits_for = switch`, and no approval can start it early. When something could not be prepared, a person decides.
3. **Switch.** The old panel stops first, or it would start its apps again. Then the apps stop, those without an address first, because the sites stay up meanwhile, then the databases and the old web server. Our proxy, which had left ports 80 and 443 to it (`Yield` in `internal/proxy/yield.go`), takes them, with the certificates from the old `acme.json`. The data is copied into new storage by a helper container that sees the old side read-only. Databases start, then the others, and every address is asked the way a visitor would.
4. **Back.** Our apps stop, the proxy leaves the ports, and the old web server, databases, apps and panel start with the restart policy they had. When data could not be copied this happens by itself.

**Kamal** is a third source of the same steps (`internal/movein/kamal.go`). It has no panel to ask, so everything is read from its containers: the labels `service`, `role` and `destination` make the apps, containers without a role are its accessories. Which address leads where, and where the certificates lie, comes from the file `kamal-proxy.state` inside kamal-proxy. Accessories start before the apps, as databases do.

The state is one setting, `panel.takeover`, written before each step. Every step can be done again, so a conversion goes on after a restart in the middle of it. `cmd/gocker/takeover_real_test.go` and `takeover_kamal_test.go` do all of this with a real Coolify, a real Dokploy and a real Kamal on GitHub (Actions → Real apps, `takeover`), there and back, also with the power cut twice.

The key that Gocker makes itself for reading is a second setting, `panel.takeover.keys`: its fingerprint and whether the API of Coolify was off, written before anything is changed over there. It is emptied when the key is gone and the switch is back. When Gocker or the machine stops in between, the next start tries that until it worked once or the old panel is gone, and so does the next reading before it makes a new key (`takeover_key.go`). Key and switch change in one transaction, so a switch without our key was somebody else's. It also stays on when a person made a key there since, or changed the settings and uses an older key. While nothing is written down, nothing runs.

## A standby panel

<!-- coderabbit-ai-generated:v1 -->

<!-- coderabbit-ai-generated-section:v1:64b34ff291ef37b7fe51149e442ed62beb8668804b2a42a4308373c58a75e364 -->

Gocker on one of the servers can wait for the panel's machine to fail (`internal/backup/standby.go` on the panel, `watch.go` over there). It has no account and looks after nothing. The panel reaches the standby API through SSH at `127.0.0.1:7879` on that server. TLS checks the standby's key before the panel sends credentials or backup data. The setup code identifies the peer during enrollment; after enrollment, the shared standby secret identifies it, even after takeover. The browser still uses the panel's usual address.

Upgrade both peers together so the panel can resume sending backups and the standby keeps hearing from it. If SSH forwarding is limited to specific destinations, allow `127.0.0.1:7879` on the standby host. This port only listens on loopback.

<!-- /coderabbit-ai-generated:v1 -->

Every 15 seconds the panel gives a sign of life. When its log of changes or its list of versions has grown, it also sends a copy: its own backup, the files of compose projects and the code that people sent. Files are named by their SHA-256, so only what is new goes over. The standby opens every copy as if it were to use it, and refuses one that it could not. It keeps the last good one, readable only for its own account, because the encryption key is part of it: whoever is root on that server can read the secrets of the panel. The data of apps is not copied.

Silence alone is not enough to take over. It has to last as long as people chose, counted only while the standby runs; the ports at which the panel's machine answered its visitors when the standby was set up have to be silent too, three times, where an open port that says nothing counts as silent (the system of a frozen machine still accepts connections); and the standby has to reach another server or a public address, so that it does not take its own broken line for a failure. For that it opens a connection to 1.1.1.1, 8.8.8.8 or 9.9.9.9 and closes it again when no other server answers. While something of the panel's machine still answers, it asks once a minute. After more than a day it leaves the decision to people (`gocker takeover`).

Taking over changes the database, not the apps (`takeover.go`). The machine that failed becomes a server of the new panel, one that does not answer at the moment. That is why setting up a standby already tries from over there to sign in here. Copies of apps on other machines go on; apps that ran only on the lost machine wait for it with all their data, and nobody starts them elsewhere with an empty volume. The new panel takes the next turn, so the servers listen to it. DNS records that Gocker looks after are changed.

When the old machine comes back, its panel asks its standby first, hears that it was replaced and rests, without touching a container. Between the start and that answer both run for some seconds; the turn keeps the old one away from the servers. If the two machines cannot see each other but both can be reached, both are a panel until the line is back, and what was changed on the old one in that time is lost. `gocker wake` turns everything around again.

A standby cannot read the data of a newer Gocker, so it installs the newest version as soon as the panel is ahead of it (`internal/update/follow.go`), with the same checks and the same way back. It does so only while it hears the panel, because a restart begins to count the silence anew.

## Back to a moment

PostgreSQL writes every change into its log before it changes its files, so a full copy of the files and the log from there on hold every moment since. `internal/backup/moments.go` asks the running database once a minute how long its log is and copies the new part with `head` and `tail`, through the same way as every other command in a container. It needs no restart, no second program and no open port, and works on other servers too. The full copy comes from `pg_basebackup`; there is a new one after a week, or after a day when a lot was written.

A replication slot (`gocker_moments`) makes the database keep the part that we do not have yet. It moves on only when our copy is on the disk. Should Gocker be away for good, the database throws the log away after 4 GB (`max_slot_wal_keep_size`, unless somebody chose a limit) instead of filling its disk. The last 8 KB are read twice each time: when they are not the same any more, or the slot is gone, somebody replaced the files of the database, and a new stretch of history begins beside the old one.

Going back never happens in the database that is in use. A copy of the app without a network gets the files and the log, works through it up to the moment and writes its data out. That is an ordinary backup from then on, with everything the others have: it can be tried and downloaded, and putting it back saves the present data first. The price is time and room for a second copy, which a database of some hundred GB would feel.

The history lies in `<data>/moments` and goes neither to the S3 storage nor along to another computer; the daily backups do. Tables marked `UNLOGGED` are empty in it, because PostgreSQL does not write them into its log. It ends with the app: when that is deleted, or when this is turned off, everything of it is deleted too.

## Looking into images

`internal/scan/image.go` opens the list that the package manager of an image keeps (dpkg, apk, or the SQLite database of rpm) through the container of the live version, so nothing is started and nothing is downloaded. It asks osv.dev about every package under the name of its system and release (`internal/scan/distro.go`), which has an entry for each problem and says in which version of that release it was repaired. The packages of the kernel are left out: a container runs on the kernel of its machine.

A large image has hundreds of holes that nobody has repaired yet. They are counted and not listed, and asked about again every day. A system whose makers have stopped looking after it would show fewer and fewer holes, because nobody writes them down any more; that is why the days on which this happens are in the code. The list in `distro.go` needs a new line for every new release of Debian, Ubuntu and Alpine. A release that is not in it is taken for one that is still looked after.

What an image holds beside the packages of its system, such as the program itself, is not looked at.

## Access

A person has one role. A role has panel-wide capabilities (`core.Cap`) and grants (`core.Grant`): a level (`view`, `use`, `manage`) on one app or repository, or on all. A repository grant also covers the apps deployed from it. An app or repository without at least `view` answers 404, not 403, so names do not leak (exception: notification channels, which whoever has `alerts.manage` chooses). Lists contain only what the role may see. Whoever created an app manages it while their role may still create such apps. `core.Principal.LevelOn` is the only place that decides this.

A grant can also be on a project or on one of its environments; it covers the apps in it, also later ones, and `manage` opens its variables. So whoever moves an app into an environment needs *manage* there, and nobody can lose or gain an app by moving it without that right.

Built-in roles: `owner`, `admin`, `developer`, `viewer` (seeded in `internal/store`). Only an owner may create, change or remove an owner. Nobody can hand out a capability or grant they do not have, or change their own role. The last owner cannot be removed or disabled.
