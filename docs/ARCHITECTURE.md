# How Gocker is built

One Go binary holds everything: the web panel, the API, the reverse proxy, the build and deploy engine, and the database (SQLite, no CGO). It runs on Linux, macOS, Windows and FreeBSD, on amd64 and arm64.

## Rules

1. **Clean room.** Gocker is an independent design. Nobody working on it reads, copies or translates the source code of haloy or any other deployment tool, and that includes API clients written for them. Public standards and official docs (Docker Engine API, GitHub REST API, RFCs, WireGuard) are fine.
2. **Few resources.** Target: under 40 MB of memory when idle, no background work faster than every 10 seconds unless somebody is watching, no polling from hidden browser tabs. No new dependency without a strong reason; the standard library comes first.
3. **Safe by default.** The panel listens on 127.0.0.1 only. Secrets are sealed in the database, never logged and never returned by the API. Apps publish their ports on 127.0.0.1 only; the proxy is the only thing that faces the internet.
4. **Plain words.** Every sentence a person can read exists in English and Turkish (`core.Text`). It says what happened and what to do next, without jargon. Turkish text uses "siz" and correct letters (ç, ğ, ı, İ, ö, ş, ü).
5. **Honest.** Show "not checked" when something was not checked. Never show an invented number.

## Pieces

| Package | Job |
|---|---|
| `internal/core` | shared types, the access model, the interfaces between modules; standard library only |
| `internal/httpx` | the guarded Gin engine: address and host checks, origin check, sign-in, errors, live streams |
| `internal/store` | SQLite, schema, shared queries |
| `internal/secret` | seals values (XChaCha20-Poly1305) |
| `internal/events` | live messages for browsers |
| `internal/auth` | first-run setup, sign-in, 2FA, password rules, sessions, people, roles, invitations, API tokens, audit list |
| `internal/runtime` | the two drivers: `docker` (Docker or Podman, through the Engine API) and `process` (no containers) |
| `internal/build` | recognises the language of a project and writes a Dockerfile for it |
| `internal/gitsrc` | GitHub accounts, repositories, checkout, webhooks, branch checks |
| `internal/deploy` | apps, deployments, rollbacks, domains, crash watching |
| `internal/catalog` | ready-made apps and databases |
| `internal/proxy` | reverse proxy with automatic certificates |
| `internal/metrics`, `internal/alerts` | machine and app usage, alert rules |
| `internal/security` | checks the machine and explains what to fix |
| `internal/mail`, `internal/notify` | outgoing mail with retries, DNS check for mail, notification channels |
| `internal/tunnel` | who may open the panel; WireGuard split tunnel wizard |
| `internal/backup` | backups of the panel and of app storage |
| `internal/scan` | looks through code for secrets, vulnerable packages and risky Dockerfiles |
| `internal/service` | installs Gocker as a system service on every platform |
| `internal/cli`, `internal/tui` | the client commands and the interactive terminal interface; both only use the public API |
| `cmd/gocker` | command line and wiring |
| `web` | the panel's pages: plain HTML, CSS and ES modules, no build step, embedded in the binary |

## How a deployment works

1. A request is queued. One deployment per app runs at a time, at most 2 builds overall (1 on machines with less than 2 GB of memory). A newer request replaces one that is still waiting.
2. The code is checked out into `<data>/work/<deployment>` and built into an artifact (an image, or a release folder for the process driver).
3. Without volumes: the new instance starts next to the old one. When it is healthy the proxy switches in one step, the old one gets 10 seconds to finish its requests and is removed. If it never becomes healthy it is removed and the old one keeps serving.
4. With volumes two copies must not write to the same data, so the old instance is stopped first. If the new one fails, the old one is started again.
5. The newest 5 artifacts of an app are kept for rollbacks.

## Access

A person has one role. A role has panel-wide capabilities (`core.Cap`) and grants (`core.Grant`): a level (`view`, `use`, `manage`) on one app or repository, or on all. A repository grant also covers the apps deployed from it. An app or repository without at least `view` answers 404, not 403, so names do not leak (exception: notification channels, which whoever has `alerts.manage` chooses). Lists contain only what the role may see. Whoever created an app manages it while their role may still create such apps. `core.Principal.LevelOn` is the only place that decides this.

Built-in roles: `owner`, `admin`, `developer`, `viewer` (seeded in `internal/store`). Only an owner may create, change or remove an owner. Nobody can hand out a capability or grant they do not have, or change their own role. The last owner cannot be removed or disabled.
