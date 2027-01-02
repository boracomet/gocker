<p align="center"><img src="web/static/assets/img/gocker.svg" width="300" alt="The Gocker gopher standing on its whale"></p>

<h1 align="center">Gocker</h1>

<p align="center"><b>Put your apps online from a web panel anyone can understand.</b><br>
One small Go program for Linux, macOS, Windows and FreeBSD. No Docker knowledge needed.</p>

<p align="center"><a href="#install">Install</a> · <a href="#what-you-can-do-with-it">Examples</a> · <a href="#how-much-memory-it-needs">Memory benchmark</a> · <a href="#in-the-terminal">Terminal</a> · <a href="README.tr.md">Türkçe</a></p>

![The overview page: every app with its state, address and version](docs/img/overview.webp)

- **Your code, online by itself.** Connect GitHub, choose a repository or take all of them at once, done. GitLab, Gitea, Forgejo, GitHub Enterprise and any other Git server work too, with a token or a deploy key. Submodules and large files (Git LFS) come along. New commits go live without a gap; a version that does not start never replaces the one that works. One click goes back.
- **Or without GitHub.** Drop a folder or a zip file into the browser, or type `gocker create blog .` in your project.
- **No Dockerfile needed.** Gocker recognises Go, Node, Python, PHP, Ruby, Rust, Java, .NET, Deno and plain HTML. Your own Dockerfile works too, and settings can travel with the code in an optional [gocker.yaml](docs/APP-FILE.md). On systems without Docker, such as FreeBSD, apps can run directly on the machine.
- **70 ready-made apps and databases** such as PostgreSQL, MySQL, Redis, WordPress and n8n, sorted by what they are for. You can save an app of your own as another one, and Gocker tells you when an image has a newer version. Your own Docker Compose files run as well, and so do a pasted `docker run` command and images from private registries.
- **Moving in from Coolify or Dokploy.** Give the address and a key of the old panel; Gocker reads your apps, databases, variables and addresses from it and shows what it can bring. Nothing changes over there. Add the old machine as a server, and Gocker copies the data too. When the old panel runs on the same machine, Gocker converts the whole server: apps, databases, data, addresses and certificates move in one go, nothing old is deleted, and one click brings everything back.
- **Moving in from Kamal.** Install Gocker on the server that Kamal 2 deploys to and press **Convert this server**. Roles, accessories, data, addresses and certificates come along, and one click brings everything back. Gocker reads the containers, so it needs neither your `deploy.yml` nor your secrets. [How it works](docs/guide/kamal.md)
- **Several machines, one panel.** Add a server with its address and a password; Gocker needs only SSH and Docker there. Apps move between machines with their data, and the panel itself can move to another computer. If you like, Gocker on a second server stands by and becomes the panel when its machine fails. And a strong machine can make the new versions, so a small server only has to run them.
- **Rent a server from the panel.** Choose one at Hetzner, DigitalOcean, Amazon, Google, Azure or one of nine other companies, see the price, and Gocker orders it through your own account and sets it up. The company sends you the bill.
- **Several copies of an app**, on one machine or on several, share its visitors and answer for each other. A new version can first go to a few visitors. Gocker can add a copy when they are busy and take it away when it is quiet. Background workers can have copies too.
- **Workers from the same code.** A queue worker or a clock runs beside its app with its own command, copies and limits. The version is built once, and it goes live only when all of them work with it.
- **Apps that sleep.** An app nobody visits can stop and free its memory; the next visitor wakes it within a few seconds.
- **Projects, when apps belong together.** A project has environments such as Live and Test; its apps share variables, each gets all of them or only those you choose, values that several projects need are written once, and a role can be for one of them. A copy of an app lets you try something without touching the live one; it can delete itself after a few days, and its database can be filled from a backup without the personal data. For a few apps you need none of this. A project can also have a network of its own, so that other apps do not reach it, and limits for memory, processor and the number of apps.
- **Write a value once** and use it in several apps, such as the address of your mail server. A company can leave it in HashiCorp Vault, OpenBao, AWS Secrets Manager, Azure Key Vault, Google Secret Manager, Doppler, Infisical, 1Password or Bitwarden Secrets Manager; Gocker reads it again for every new version.
- **Somebody looks first, if you want.** A version can wait for an approval, also from a second person, and nothing goes live on evenings or holidays you choose. Going back is always possible.
- **A preview for every pull request.** Look at a change at its own address before it goes live; when the request is closed, the preview is gone with its data. Secrets and the way to your live database stay out unless you allow them. For GitHub, GitLab and Gitea.
- **Domains with free certificates**, renewed by themselves. The web server is built in. Every new app can get its own address under one name, and an app can answer under `*.example.com`. Gocker can make the DNS records for you at Cloudflare and 21 other companies, and a permanent tunnel at Cloudflare. A certificate of your own or another authority works too.
- **One name, several apps.** `shop.example.com` and `shop.example.com/api` can lead to two apps, and a game server or a database can get a TCP or UDP port of its own.
- **Several apps in one repository.** Only those whose code changed are published. An app can follow tags such as `v*` in place of a branch, and a version you tried in one app can go live in another without being built again.
- **A temporary address without a domain.** One click, and Cloudflare gives the app a random `trycloudflare.com` address, also behind a home router.
- **Not for everybody?** Give an app a password, let only certain addresses in, block others, or limit how often one visitor may ask. No change to the app itself.
- **A maintenance page in your own words.** Switch it on while you work; the app keeps running behind it, and you still get in.
- **People and roles.** Give a role only the repositories and apps it should see, and choose whether it may look, use or change.
- **Private by default.** The panel only answers on the machine itself. A guided split tunnel (WireGuard) lets your own devices in and nobody else. The same tunnel can lead to all your servers.
- **Sign in with a passkey**: your fingerprint, your face, a PIN or a security key, without typing a password. Or use the password with a code from an authenticator app, or your company's own sign-in (OpenID Connect), which can open accounts and give roles by group. Password check, activity list, and API keys that can be limited to a few apps.
- **Resources, visits, warnings and a security check** in plain words, with the command to copy for every fix. Gocker can also watch any address and tell you when it stops answering, or when a job elsewhere, such as a nightly backup, did not report in.
- **A firewall that needs no expert.** Attackers and password guessers are shut out by themselves, sites can be closed to countries on a map, and Gocker tells a rush of real visitors from an attack. On Linux it also closes the ports nobody needs, with a trial of one minute so that you cannot lock yourself out.
- **Claude can run it for you.** Give Claude or another assistant a key of its own, like an app password: it may only look, work, or have full control. Then say what you want. It can wait for a new version and see in one step why an app does not work, and `gocker guide` gives it one page about Gocker.
- **See what just happened.** The newest requests, those the firewall stopped and what Gocker itself writes, in one place. They stay in memory only, and the list of all requests is off until you turn it on.
- **A terminal in the browser** for every app, this machine and your servers. Up to four machines side by side, any of them on the full screen, and each one greets you with how it is doing.
- **Your files on every machine.** Two folders next to each other: drag from one server to another or from your desktop. What you delete goes to a trash folder first. This machine's files stay closed until you open them. You can also upload files into an app, and give an app a folder of the machine, such as photos on a NAS.
- **A public status page** shows your visitors what works and how the last 90 days were, if you want one.
- **Everything in one file.** `gocker export` writes your projects and apps down without their secrets, `gocker apply` shows what would change and changes it after your yes.
- **Everything an app does can be looked into**: the files inside it, commands at fixed times, and logs and the activity list sent on to Loki, syslog or another service. Prometheus and Grafana can read what Gocker measures.
- **Security scan** after every new version: passwords left in the code and risky Dockerfile lines. One switch also compares the packages in your code and in the images your apps run from with the public list of known holes (osv.dev), and shows the ones you can close today.
- **Mail**: your SMTP account, a queue with retries, and a check of the DNS records mail needs.
- **Copies of your repositories**, if you like: Gocker keeps your GitHub code on your machine too, with its whole history, and holds on to what somebody deletes there. An extension, off until you turn it on.
- **Backups** of the panel, of app data and of databases while they run, every day or every few hours if you like. Encrypted copies go to any S3 storage, to Nextcloud and others over WebDAV, or to another computer such as a NAS over SFTP or FTPS. Gocker can open the newest one once a week, and tells you when it does not work. A PostgreSQL from the catalogue can also go back to any second of the last days, up to 30.
- **Nothing holds you here.** An app can be downloaded with its data as a package that any Docker starts without Gocker.
- **Small or shared database.** Everything sits in one SQLite file; one setting puts it into PostgreSQL instead.
- **New versions of Gocker** come from the releases on GitHub and install themselves. If one does not start, the one from before comes back.
- **62 languages**, from right to left too. Nine are part of the program, the others are fetched when somebody chooses them. [The list](docs/LANGUAGES.md) says how far each is. Light and dark.

## How much memory it needs

![Idle memory: Gocker 47 MB, Dokploy 354 MB, Coolify 649 MB](docs/img/memory.svg)

Measured on fresh Linux machines (Ubuntu 24.04, Docker 28), Dokploy and Coolify on 22 December 2026, Gocker 0.7.13 on 30 December. Each product was installed with its own official command, then came ten minutes of rest and five minutes of samples. Two machines per product, averages:

| Linux with Docker, idle | Gocker | Dokploy 0.31.13 | Coolify 4.7.13 |
|---|---:|---:|---:|
| Memory of all its processes (PSS) | **47 MB** | 354 MB | 649 MB |
| Memory as `docker stats` counts it | **13.5 MB** | 195 MB | 475 MB |
| Processor, percent of one core | **0.05 %** | 0.2 % | 6 % |
| Disk after the installation | **52 MB** | 2.1 GB | 1.8 GB |
| Containers it needs for itself | **0** | 3 | 6 |

With WordPress, n8n and Uptime Kuma installed, the same images in each product, everything together needs (PSS):

| Linux with Docker and three apps, idle | Gocker 0.3.1 | Dokploy 0.31.13 | Coolify 4.7.13 |
|---|---:|---:|---:|
| The panel itself | **45 MB** | 404 MB | 661 MB |
| The three apps | 828 MB | 821 MB | 824 MB |
| The Docker engine | 160 MB | 185 MB | 209 MB |
| Together | **1,034 MB** | 1,410 MB | 1,697 MB |

| On a Mac, idle | Gocker | Dokploy, Coolify |
|---|---:|---|
| Memory (the number Activity Monitor shows) | **18 MB** | made for Linux servers, do not run directly on macOS |
| Processor, percent of one core | **under 0.1 %** | |

What this does not say: all of it is rest. Nobody visited the apps and nothing was built; visitors and builds need more in every product. The first version of Gocker needed 33 MB, and what it has learned since then costs the rest. How it was measured, every single number and how to repeat it: [docs/BENCHMARK.md](docs/BENCHMARK.md).

## What you can do with it

### 1. Put a website from GitHub online

Press **Connect GitHub**, confirm on GitHub and choose there which repositories Gocker may read. There is no key to copy: the connection belongs to your account, may only read the code, and you can end it on GitHub at any time.

Your repository holds a Node shop, a Go API or just a folder of HTML. Open **Apps → New app**, choose the repository and press the button. Gocker recognises the language, builds it, starts it and shows every step while it happens.

![A new version being built, with its live output](docs/img/deploy.webp)

Add your domain under **Addresses**. Gocker tells you which DNS record to create, waits for it and gets the certificate. From then on a `git push` is all you do.

### 2. Show it to somebody before you own a domain

Your app runs on the laptop in front of you and a friend should see it. Press "Get a temporary address" under **Addresses**, or type `gocker share blog`. Cloudflare gives out a random address that ends in `trycloudflare.com`; no account, no open port, no router settings. Gocker shows it only after it has checked from the internet that it works. That can take seconds, but since December 2026 Cloudflare often needs [many minutes to switch new addresses on](https://github.com/cloudflare/cloudflared/issues/1835); Gocker waits up to an hour, also when you close the page.

Everybody who knows the address can open the app, and only this app, never the panel. It ends when you close it or when Gocker restarts, and the next one is different. This is for trying things out: Cloudflare [promises no uptime](https://developers.cloudflare.com/tunnel/get-started/quick-tunnels/), allows 200 requests at the same time and does not pass on live event streams (Server-Sent Events). Gocker uses the program `cloudflared`, about 40 MB of memory while an address is open; when the machine does not have it, Gocker fetches a fixed version from Cloudflare's GitHub page and checks it before use. On FreeBSD install it yourself with `pkg install cloudflared`.

### 3. Start your own notes, automation or blog in a minute

No code at all: pick a ready-made app, give it a name, done. Passwords are made for you, and the data survives updates.

![Ready-made apps to choose from, each with the memory it needs](docs/img/new-app.webp)

### 4. Undo a bad release

The new version is live and something is wrong? **Versions** lists the earlier ones. "Go back" switches in seconds, because the old version is still there and nothing is built again.

![The versions of an app](docs/img/versions.webp)

### 5. Let the agency change one site, and nothing else

Make a role that may manage the company website and use its repository. Invite the agency with it. They do not even see that your other apps exist.

![The role "Web agency": it can use one repository and change one app, and cannot see the others](docs/img/roles.webp)

### 6. Run five small projects on the smallest server

Gocker itself needs little, so the memory you pay for goes to your apps. **Resources** shows what each app uses, you can give each a limit, and a warning reaches you by mail, Telegram, Slack, Discord or webhook before the machine is full.

![Processor, memory, disk and network of the machine and of every app](docs/img/resources.webp)

### 7. Use the old Mac or PC at home

The same program runs on a Mac mini, a Windows PC or a FreeBSD box. The panel stays invisible to the internet; the guide sets up a tunnel that only your phone and laptop use, and only for the panel. The rest of their traffic goes its usual way.

![Private access: what a split tunnel is, and the devices that may use it](docs/img/private-access.webp)

### 8. Find out what is unsafe on a rented server

Open ports, password sign-in over SSH, missing updates, no firewall: the security check explains each finding in plain words, with the command that fixes it. Gocker never changes your machine by itself.

![The security check: one finding is open and shows the two commands that fix it](docs/img/security.webp)

### 9. Publish from GitHub Actions, only after the tests

Turn off "Publish new code by itself" and let your pipeline decide. The command follows the log and fails the job when the new version does not go live:

```yaml
- name: Publish
  env:
    GOCKER_URL: https://panel.example.com
    GOCKER_TOKEN: ${{ secrets.GOCKER_TOKEN }}
  run: gocker deploy blog --commit ${{ github.sha }}
```

Without the program, one line does it too: every app can have a secret address that publishes it when it is called, `curl -X POST "$DEPLOY_URL?commit=$GITHUB_SHA"`. Docker Hub and other registries can call it as a webhook.

This needs a panel your pipeline can reach. If yours is private, leave automatic publishing on: Gocker asks GitHub for new commits by itself.

### 10. Give a busy app its own server

Open **Servers → Add a server** and type its address, user and password. Gocker shows the fingerprint of the server before it sends anything, uses the password once to leave a key there, and installs Docker when it is missing. Then open the app, choose **Move to another machine**, and it goes there with its data. Visitors can go straight to that server, or keep coming through this one.

### 11. Move everything from your laptop to a server

You tried it out at home and it is time for a real server. Under **Settings → Panel**, choose **Move the panel to another computer**: Gocker packs the panel, your apps and their data into one encrypted file. Open that file in the new panel instead of creating an account. The old panel rests from then on; `gocker wake` brings it back if you change your mind.

### 12. Work in your own language

Everybody chooses their language in the panel: the menus, the error messages, the mails and the terminal follow. Visitors see waiting and error pages in the language of their browser.

| Deutsch | 日本語 |
|---|---|
| ![The overview page in German](docs/img/overview-de.webp) | ![The overview page in Japanese](docs/img/overview-ja.webp) |

## Install

You need Docker (or Podman) for container apps. When it is not running or not there, the panel shows a button for it: on a Mac or Windows PC it opens or installs Docker Desktop or, on a Mac, OrbStack; on a Linux server it installs Docker's own packages. Nothing is installed before you press it.

One script for every system. Run it again to update.

**Linux, macOS, FreeBSD.** With `sudo sh` it runs as a system service on ports 80 and 443. On your own computer leave out `sudo`, then it runs only for you.

```sh
curl -fsSL https://github.com/boracomet/gocker/releases/latest/download/install.sh | sudo sh
```

Already root? Leave out `sudo`. No curl? `wget -qO- <address> | sudo sh`, or on FreeBSD `fetch -qo - <address> | sh`. For another version: `… | sudo VERSION=v0.1.0 sh`. If a new version does not start, the one from before comes back by itself.

**Windows**, the same script in PowerShell as administrator. In Git Bash, also as administrator, use the first command with `| sh` at the end:

```powershell
irm https://github.com/boracomet/gocker/releases/latest/download/install.sh | iex
```

**From source** (Go 1.27):

```sh
go run ./cmd/gocker
```

Gocker prints an address with a one-time setup code. Open it and create your account. On a remote server, first run `ssh -o ExitOnForwardFailure=yes -L 7878:127.0.0.1:7878 you@server` on your own computer; later the panel guides you through a tunnel for your phone and laptop.

## In the terminal

`gocker tui` shows the panel in a terminal, with keys or the mouse, on every system. It works on the server itself and from your own computer.

![gocker tui: the same apps in a terminal](docs/img/terminal.webp)

Everything you do every day is also a command. Create a key in the panel under Settings → Devices and keys (untick "May only look" if you want to publish with it), then:

```sh
gocker login https://panel.example.com
gocker apps
gocker create shop .    # makes an app from the folder you are in; no Git repository needed
gocker deploy shop .    # sends newer code for it
gocker deploy blog      # follows the log; exit code 1 when it did not go live
gocker logs blog
gocker connect shop-db   # a database on 127.0.0.1 for DBeaver, psql and others; no port is opened to the internet
gocker rollback blog
gocker approve blog     # lets a version go live that waits for approval
gocker share blog       # a temporary address on the internet; --stop closes it
gocker env blog set API_KEY --secret
gocker access blog --password  # only for people who know it; also --from, --block, --limit
gocker maintenance blog --on   # your own page instead of the app; --off ends it
gocker scan . --online  # passwords, packages with known holes and risky Dockerfiles in a folder; works without a panel
```

`--json` prints the raw answer for scripts, `GOCKER_URL` and `GOCKER_TOKEN` replace the login in CI. `gocker help` lists everything. The terminal speaks the language of your account; `GOCKER_LANG=de` or the key `l` in `gocker tui` changes it.

On the machine itself (with `sudo`, or in PowerShell as administrator, when Gocker was installed that way):

| | |
|---|---|
| `gocker` | run in this terminal |
| `gocker service install` / `status` / `restart` / `uninstall` | run in the background and start with the machine |
| `gocker service enable` / `disable` | start with the machine, or not; also in the panel under Settings, Panel |
| `gocker setup-token` | show the first sign-in address again |
| `gocker reset-password <email>`, `gocker disable-2fa <email>` | when somebody is locked out |
| `gocker backup <file>`, `gocker restore <file>` | the panel's own data, its encryption key and the code you sent as a folder |
| `gocker firewall off` | open every port again, when your own rules shut you out |
| `gocker wake` | bring a panel back that rests because it moved to another computer, or because its standby took over |
| `gocker takeover` | on a standby: become the panel now |

An installed Gocker takes a new setting with the command that installed it: `sudo GOCKER_HTTP=:8081 gocker service install`. What you do not name stays.

| Variable | Default | |
|---|---|---|
| `GOCKER_ADDR` | `127.0.0.1:7878` | where the panel listens |
| `GOCKER_DATA` | installed for the machine: `/var/lib/gocker`, FreeBSD `/var/db/gocker`, Windows `C:\ProgramData\Gocker`; else your configuration folder | everything Gocker stores |
| `GOCKER_DB` | a file in the data folder | keep the data in PostgreSQL: `postgres://name:password@host/database`. What is in the file moves there at the next start |
| `GOCKER_HTTP`, `GOCKER_HTTPS` | installed for the machine: `:80`, `:443`; else `127.0.0.1:8080`, `off` | where apps answer; own domains need both open to the internet |
| `GOCKER_HTTPS_PORT` | `443` | the port visitors use for https, when it is another one |
| `GOCKER_FRONT` | | addresses of web servers that pass visitors on to Gocker, e.g. `127.0.0.1, 10.0.0.0/8`; only they are believed about who the visitor is |
| `GOCKER_SECRET` | a key file in the data folder | passphrase that protects stored secrets, for people who start Gocker without `service install` |
| `GOCKER_DNS` | the system's | name servers Gocker asks instead, e.g. `1.1.1.1, 9.9.9.9`, for machines without `/etc/resolv.conf` |
| `GOCKER_ALLOW_PRIVATE_GIT` | | `1` lets Gocker fetch code from a Git server in your own network |
| `GOCKER_BACKUP_PASSPHRASE` | | for `gocker restore` with an encrypted backup |

## Good to know

- Not supported: mailbox hosting (Gocker sends mail, it does not receive it).
- Several copies of an app, on one machine or on several, need an app that keeps no data in its own folders. All visitors still come in through the panel's machine, so that one has to stay on, unless a standby panel takes over. Compose projects run once.
- A standby panel holds people, settings and keys, not the data of apps: what ran only on the machine that failed waits for it to come back. Whoever is root on the standby can read the secrets of the panel. Names whose DNS you look after yourself have to be pointed to the new machine by you.
- While an app with stored data moves to another machine it stands still, and so do the apps of a computer while its panel moves.
- Apps on one panel share a private network, so an app can reach a database by its name. Do not run apps of people who must not reach each other on the same panel.
- Whoever may run apps directly on the machine (without a container) has the same power there as Gocker itself. Only owners and administrators can, unless you allow a role to.
- The protection against attacks runs in Gocker itself. An attack so large that it fills the line of your server has to be stopped before it, by Cloudflare or your provider. On servers that receive their visitors themselves, blocked addresses, attacker bans, country rules and request/password limits apply too; crowd-rush detection and browser checks run only on the panel's machine (see [Apps on other servers](docs/guide/security.md#apps-on-other-servers)).
- Backups of an app hold its storage folders. Data that an image keeps in a place of its own is only included after you add storage at that place.
- Going back to a moment works with PostgreSQL 13 or newer from the catalogue. That history stays on the panel's machine and does not go to the S3 storage; the last minute or so may be missing from it.
- The daily backup of the panel takes up to 200 MB of the code you sent as a folder or zip file, and names the apps whose code did not fit. Keep those folders, or use `gocker backup`, which takes all of it.
- How it works inside: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md). The API: [docs/API.md](docs/API.md). Settings in the code: [docs/APP-FILE.md](docs/APP-FILE.md).

## Remove Gocker

1. Delete your apps in the panel, or remove their containers: `docker rm -f $(docker ps -aq --filter label=dev.gocker.managed=true)`
2. `sudo gocker service uninstall`
3. Delete the program (`/usr/local/bin/gocker`, on Windows `C:\Program Files\Gocker`) and, if you no longer need anything in it, the data folder from the table above. It holds your settings, backups and the encryption key.

## License

Gocker is open source under the [Apache License 2.0](LICENSE): use it, change it and pass it on, for free, in a company too. The name Gocker is not part of that; call something of your own by its own name. The libraries inside keep their licenses, and every release lists them in `THIRD_PARTY_LICENSES.txt`. Found a security hole? See [SECURITY.md](SECURITY.md).

Want to help, with code or with words? [CONTRIBUTING.md](CONTRIBUTING.md) says how.

## Credits

The logos of the ready-made apps come from [selfh.st/icons](https://github.com/selfhst/icons) ([CC BY 4.0](https://creativecommons.org/licenses/by/4.0/)), unchanged. They belong to the makers of the apps and only say which app is meant; these makers have nothing to do with Gocker. The exceptions are [Pursae](https://pursae.com) and [Gockpit](https://gockpit.com), which come from the maker of Gocker, and so do their logos.

The logos of operating systems come from [Font Awesome Free](https://fontawesome.com) ([CC BY 4.0](https://creativecommons.org/licenses/by/4.0/)).

The mascot is an original drawing inspired by the Go gopher designed by Renée French ([CC BY 4.0](https://creativecommons.org/licenses/by/4.0/)). Gocker is an independent project and is not affiliated with Docker, Inc. or the Go project.
