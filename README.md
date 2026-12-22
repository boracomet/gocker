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
- **Code scan**: finds passwords left in the code, packages with known holes and risky Dockerfile lines, after every new version.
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

**Windows**, the same script in PowerShell as administrator (or in Git Bash with the command above):

```powershell
irm https://github.com/boracomet/gocker/releases/latest/download/install.sh | iex
```

While this repository is private, download the script from the release page and set `GITHUB_TOKEN` to a token that can read it.

**From source** (Go 1.27):

```sh
go run ./cmd/gocker
```

Gocker prints an address with a one-time setup code. Open it and create your account. On a remote server, first run `ssh -L 7878:127.0.0.1:7878 you@server` on your own computer; later the panel guides you through a tunnel for your phone and laptop.

## In the terminal

Everything you do every day also works from a terminal, on the server or on your own computer. Create a key in the panel under Settings → Sessions and keys, then:

```sh
gocker login https://panel.example.com
gocker apps
gocker deploy blog      # follows the log; exit code 1 when it did not go live
gocker logs blog
gocker rollback blog
gocker env blog set API_KEY --secret
gocker scan .           # passwords, vulnerable packages and risky Dockerfiles in a folder; works without a panel
```

`--json` prints the raw answer for scripts, `GOCKER_URL` and `GOCKER_TOKEN` replace the login in CI. `gocker help` lists everything.

On the machine itself:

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
| `GOCKER_DATA` | `/var/lib/gocker` as root, else your configuration folder | everything Gocker stores |
| `GOCKER_HTTP`, `GOCKER_HTTPS` | `:80`, `:443` as root, else `127.0.0.1:8080`, `off` | where apps answer |
| `GOCKER_SECRET` | a key file in the data folder | passphrase that protects stored secrets |

## Good to know

- One panel manages one machine. Docker Compose projects, several servers, mailbox hosting and Git submodules are not supported.
- Apps on one panel share a private network, so an app can reach a database by its name. Do not run apps of people who must not reach each other on the same panel.
- Whoever may run apps directly on the machine (without a container) has the same power there as Gocker itself. Only owners and administrators can, unless you allow a role to.
- How it works inside: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md). The API: [docs/API.md](docs/API.md).

## Credits

The mascot is an original drawing inspired by the Go gopher designed by Renée French ([CC BY 4.0](https://creativecommons.org/licenses/by/4.0/)). Gocker is an independent project and is not affiliated with Docker, Inc. or the Go project.
