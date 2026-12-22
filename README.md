<p align="center"><img src="web/static/assets/img/gocker.svg" width="360" alt="The Gocker gopher standing on its whale"></p>

# Gocker

Put your apps online from a web panel anyone can understand. One small Go program for Linux, macOS, Windows and FreeBSD. [Türkçe](README.tr.md)

- **Your code, online by itself.** Connect GitHub, choose a repository, done. New commits go live without a gap; a version that does not start never replaces the one that works. One click goes back.
- **No Docker knowledge needed.** Gocker recognises Go, Node, Python, PHP, Ruby, Rust, Java, .NET, Deno and plain HTML. A Dockerfile works too. On systems without Docker, such as FreeBSD, apps can run directly on the machine.
- **Ready-made apps and databases** such as PostgreSQL, MySQL, Redis, WordPress and n8n.
- **Domains with free certificates**, renewed by themselves.
- **People and roles.** Give a role only the repositories and apps it should see, and choose whether it may look, use or change.
- **Private by default.** The panel only answers on the machine itself. A guided split tunnel (WireGuard) lets your own devices in and nobody else.
- **Two-step sign-in, password check, activity list, API keys.**
- **Resources, warnings and a security check** in plain words, with the command to copy for every fix.
- **Code scan** after every new version: passwords left in the code and risky Dockerfile lines. One switch also compares your packages with the public list of known holes (osv.dev).
- **Mail**: your SMTP account, a queue with retries, and a check of the DNS records mail needs.
- **Backups** of the panel and of app data, every day if you like.
- English and Turkish, light and dark.

## Install

You need Docker (or Podman) for container apps. Gocker tells you how to get it when it is missing.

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

While this repository is private, download `install.sh` from the release page, set `GITHUB_TOKEN` to a token that can read it, and run `sudo --preserve-env=GITHUB_TOKEN sh install.sh`.

**From source** (Go 1.27):

```sh
go run ./cmd/gocker
```

Gocker prints an address with a one-time setup code. Open it and create your account. On a remote server, first run `ssh -o ExitOnForwardFailure=yes -L 7878:127.0.0.1:7878 you@server` on your own computer; later the panel guides you through a tunnel for your phone and laptop.

## In the terminal

Everything you do every day also works from a terminal, on the server or on your own computer. Create a key in the panel under Settings → Devices and keys (untick "May only look" if you want to publish with it), then:

```sh
gocker login https://panel.example.com
gocker apps
gocker deploy blog      # follows the log; exit code 1 when it did not go live
gocker logs blog
gocker rollback blog
gocker env blog set API_KEY --secret
gocker tui              # everything above on one screen, with keys or the mouse
gocker scan . --online  # passwords, packages with known holes and risky Dockerfiles in a folder; works without a panel
```

`--json` prints the raw answer for scripts, `GOCKER_URL` and `GOCKER_TOKEN` replace the login in CI. `gocker help` lists everything.

On the machine itself (with `sudo`, or in PowerShell as administrator, when Gocker was installed that way):

| | |
|---|---|
| `gocker` | run in this terminal |
| `gocker service install` / `status` / `restart` / `uninstall` | run in the background and start with the machine |
| `gocker setup-token` | show the first sign-in address again |
| `gocker reset-password <email>`, `gocker disable-2fa <email>` | when somebody is locked out |
| `gocker backup <file>`, `gocker restore <file>` | the panel's own data and encryption key |

| Variable | Default | |
|---|---|---|
| `GOCKER_ADDR` | `127.0.0.1:7878` | where the panel listens |
| `GOCKER_DATA` | installed for the machine: `/var/lib/gocker`, FreeBSD `/var/db/gocker`, Windows `C:\ProgramData\Gocker`; else your configuration folder | everything Gocker stores |
| `GOCKER_HTTP`, `GOCKER_HTTPS` | installed for the machine: `:80`, `:443`; else `127.0.0.1:8080`, `off` | where apps answer; own domains need both open to the internet |
| `GOCKER_HTTPS_PORT` | `443` | the port visitors use for https, when it is another one |
| `GOCKER_FRONT` | | addresses of web servers that pass visitors on to Gocker, e.g. `127.0.0.1, 10.0.0.0/8`; only they are believed about who the visitor is |
| `GOCKER_SECRET` | a key file in the data folder | passphrase that protects stored secrets, for people who start Gocker without `service install` |

## Good to know

- One panel manages one machine. Not supported: several servers, Docker Compose projects, private image registries, Git submodules and LFS, mailbox hosting (Gocker sends mail, it does not receive it), a terminal in the browser, visitor statistics and uptime checks, Cloudflare tunnels.
- Apps on one panel share a private network, so an app can reach a database by its name. Do not run apps of people who must not reach each other on the same panel.
- Whoever may run apps directly on the machine (without a container) has the same power there as Gocker itself. Only owners and administrators can, unless you allow a role to.
- Backups of an app hold its storage folders. Data that an image keeps in a place of its own is only included after you add storage at that place.
- How it works inside: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md). The API: [docs/API.md](docs/API.md).

## Remove Gocker

1. Delete your apps in the panel, or remove their containers: `docker rm -f $(docker ps -aq --filter label=dev.gocker.managed=true)`
2. `sudo gocker service uninstall`
3. Delete the program (`/usr/local/bin/gocker`, on Windows `C:\Program Files\Gocker`) and, if you no longer need anything in it, the data folder from the table above. It holds your settings, backups and the encryption key.

## Credits

The mascot is an original drawing inspired by the Go gopher designed by Renée French ([CC BY 4.0](https://creativecommons.org/licenses/by/4.0/)). Gocker is an independent project and is not affiliated with Docker, Inc. or the Go project.
