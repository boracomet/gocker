# Gocker API v1

This is the contract between the panel's pages and the modules. Base path `/api/v1`. JSON in and out, camelCase, times are unix milliseconds (0 = never), IDs are opaque strings.

- **Sign-in**: cookie `gocker_session`, over TLS `__Host-gocker_session` (HttpOnly, SameSite=Strict, Path=/, Secure over TLS), or `Authorization: Bearer gkr_…` for API tokens. A second cookie, `gocker_known` (`__Host-gocker_known`), only tells that this browser was signed in to the account before, so that strangers' wrong passwords do not keep its person out.
- **Changes** (POST, PUT, PATCH, DELETE) from a browser need the header `X-Gocker: 1`.
- **Text** means `{"en":"…","tr":"…"}`, both ready to read. A sentence with values also has `key`, the English sentence with `{0}`, `{1}` in their places, and `args`, the values (each a string or a Text). For any other language look up `key`, or `en` when there is no `key`, in `/assets/lang/<code>.json`.
- **Errors**: `{"error":{"code":"…","message":Text,"field":"…"}}` with status 400, 401, 403, 404, 409, 429, 500 or 503. Codes that any route may answer: `two_factor_required` (403, the person must first turn on two-step sign-in), `rights_changed` (403, the person's role changed while the request was on its way), `confirm_required` (403).
- **Lists** answer `{"items":[…]}` and never `null`.
- **Live** routes are server-sent events: `event: <name>`, `data: <json>`.
- *(cap)* after a route is the capability it needs; *(view/use/manage)* the level on that app or repository. Routes marked *open* need no sign-in.
- **confirm**: routes marked *confirm* answer 403 `confirm_required` unless the person typed their password in this session within the last 10 minutes (`POST /auth/confirm`; signing in counts too). Of the API tokens only those with full rights pass (`full`, see `POST /me/tokens`); others get 403 `token_not_allowed`. No token can change people, passwords, two-step sign-in or tokens, open the terminal or see the files of the machines.
- **person**: like *confirm*, but no API token passes, also none with full rights.

## Setup and sign-in — `internal/auth`

| Route | Body → answer |
|---|---|
| `GET /setup` *open* | → `{needed: bool}` |
| `POST /setup` *open* | `{token, name, email, password, locale}` → `{user: Me}` and the session cookie. `token` is the one-time setup token printed in the terminal. 409 `already_set_up` |
| `POST /auth/password-check` *open* | `{password, email, name}` → `{score: 0-4, ok: bool, problems: [Text], tips: [Text]}` |
| `POST /auth/login` *open* | `{email, password}` → `{user: Me}` or `{twoFactor: true, ticket, app: bool, passkey: Ask \| null, elsewhere: [host]}`. 403 `only_provider` when passwords count for owners only. `app` tells whether codes from an authenticator app work, `elsewhere` lists other addresses this person has passkeys for |
| `POST /auth/login/2fa` *open* | `{ticket, code}` (6 digits or a recovery code) or `{ticket, passkey: Proof}` → `{user: Me}`; 400 `passkey_refused`, 503 `code_unreadable` when the panel's encryption key has changed (recovery codes still work) |
| `POST /auth/logout` | → `{}` |
| `POST /auth/forgot` *open* | `{email}` → `{}` always, also for unknown addresses. 503 `mail_not_configured` |
| `POST /auth/reset` *open* | `{token, password}` → `{}`; ends every session of that person, deletes their API tokens and disconnects the sign-in provider |
| `GET /auth/invite/:token` *open* | → `{email, roleName}` |
| `POST /auth/invite/:token` *open* | `{name, password, locale}` → `{user: Me}` |
| `POST /auth/confirm` | `{password}` → `{}` |
| `GET /auth/oidc` *open* | → `{name, only: bool}`; what the button for the sign-in provider says, `""` without one. `only`: just owners may still use their password |
| `POST /auth/oidc/start` *open* | → `{url}`, where the browser goes to sign in; also sets a cookie that lives for ten minutes. 404 `no_provider`, 400 `provider_failed` with the reason |
| `GET /auth/oidc/callback` *open* | the redirect URI. It only sends the browser on to `/#/oidc?…`, whose page then makes the next request |
| `POST /auth/oidc/finish` *open* | `{code, state, iss, error}` as they came → the same as `POST /auth/login`. 400 `trip_expired`, `provider_refused`, `provider_failed`; 403 `no_account`, `email_not_verified`, `account_disabled`; 409 `other_identity`, `invited_owner`. Whoever is invited or welcomed by the settings gets an account here, and the first group that fits decides the role each time |

`Me`: `{id, email, name, locale, roleId, roleName, caps: [string], hasPassword: bool, twoFactor: bool, twoFactorApp: bool, mustEnableTwoFactor: bool, createdAt}`. `caps` is `["*"]` for owner and admin. `twoFactor` is true with an authenticator app or at least one passkey, `twoFactorApp` only with the app.

Signing in with a provider is OpenID Connect with the authorization code flow, PKCE and a checked ID token. The provider stands in for the password only. Somebody it does not know yet is matched by an e-mail address the provider calls verified, and from then on by the provider's own ID for them; people without an account need an invitation, whose role they get, unless the settings welcome their domain or their group. Somebody invited as an owner has to accept the invitation itself. An owner is never matched by an address that is only `trusted`. A second step is still asked for, and sensitive changes still ask for the password, or for a new trip to the provider when there is none.

Sessions that began at the provider end after 12 hours. Taking somebody away there stops the next sign-in; API tokens go on until the account is turned off here, by hand or by the directory.

The directory of a company can do that by itself with SCIM 2.0 (RFC 7644) under `/api/v1/scim/v2`, with the key as `Authorization: Bearer …`. It knows `GET /ServiceProviderConfig`, `GET /Users` (also with `filter=userName eq "ada@example.com"`), `GET /Users/:id`, `POST /Users`, and `PUT`, `PATCH` and `DELETE /Users/:id`. `userName`, or else the primary e-mail, has to be an e-mail address. A new account gets the role of its invitation, or else that of the settings. Of later changes only `active` counts, and only when it is sent: false ends the sessions, stops the tokens and drops the open invitations of that person, true opens the account again if the directory had closed it. `DELETE` closes too, nothing is deleted. Owners answer 403. `GET /Groups` is always empty: roles come from the groups at the sign-in.

Passkeys (fingerprint, face, security key) are a second step after the password, by WebAuthn with user verification. A passkey works only at the host name it was made for; browsers refuse addresses made of numbers and, except on localhost, plain http. All binary parts are base64url text without padding. `Ask`: `{challenge, host, ids: [string]}` for `navigator.credentials.get`. `Proof`: `{id, clientData, authData, signature}`; for a new key `{id, clientData, authData, publicKey}` with the public key as SPKI (ES256 or RS256).

| Route | Body → answer |
|---|---|
| `GET /me` | → `{user: Me, version, os, arch, canCreateFrom: {git: bool, image: bool, template: bool, process: bool}}` |
| `PATCH /me` | `{name?, locale?}` → `{user: Me}` |
| `POST /me/password` | `{current, password}` → `{}`; ends the other sessions. API tokens keep working and are named in the message to the person |
| `POST /me/2fa/start` *confirm* | → `{secret, uri, qr}`; `qr` is a `data:image/svg+xml` or PNG URI |
| `POST /me/2fa/enable` *confirm* | `{code}` → `{recoveryCodes: [string]}` (10, shown once; empty when another second step was already set up, the old codes stay) |
| `POST /me/2fa/ask` | → `{ticket, app, passkey, elsewhere}` as in the answer of the sign-in, for `/me/2fa/disable` |
| `POST /me/2fa/disable` *confirm* | `{code}` or `{ticket, passkey: Proof}` → `{}`; removes the authenticator app, every passkey and the recovery codes |
| `GET /me/passkeys` | → `{items: [{id, name, host, createdAt, lastUsedAt}]}`; `name` is e.g. "Chrome · macOS" |
| `POST /me/passkeys/start` *confirm* | → `{ticket, challenge, host, user: {id, name, displayName}, ids}` for `navigator.credentials.create`; the ticket works once, for five minutes. 409 `passkey_address`, 409 `too_many_passkeys` (10) |
| `POST /me/passkeys` *confirm* | `{ticket, passkey: Proof}` → `{item, recoveryCodes: [string]}`; codes only with the first second step. 409 `passkey_known` |
| `DELETE /me/passkeys/:id` *confirm* | → `{}`; 409 `last_way` for the only second step |
| `POST /me/2fa/recovery` *confirm* | → `{recoveryCodes: [string]}` |
| `GET /me/oidc` | → `{name, connected: bool, email, createdAt, lastUsedAt, onlyWay: bool}`; `onlyWay` when it cannot be disconnected; `name` is `""` when the panel has no sign-in provider |
| `POST /me/oidc/start` *confirm*, `POST /me/oidc` | connect the own account: as `/auth/oidc/start` and `/auth/oidc/finish`, but while signed in; `state` then starts with `link.`. 409 `other_identity`, `identity_taken` |
| `DELETE /me/oidc` *confirm* | → `{}`; 409 `no_password` when it is the only way in |
| `POST /me/oidc/confirm/start`, `POST /me/oidc/confirm` | how somebody without a password (`hasPassword: false`) confirms a sensitive step: as `/auth/oidc/start` and `/auth/oidc/finish`, with a `state` that starts with `sure.`. 409 `has_password`, 400 `other_identity` |
| `GET /me/sessions` | → `{items: [{id, current: bool, ip, device, createdAt, lastSeenAt}]}`; `device` is e.g. "Safari · macOS" |
| `DELETE /me/sessions/:id`, `POST /me/sessions/end-others` | → `{}` |
| `GET /me/tokens`, `POST /me/tokens` *confirm*, `DELETE /me/tokens/:id` | create `{name, readOnly, full, days, apps?, level?}` (0 days = never expires) → `{token, item}`; item `{id, name, readOnly, full, createdAt, lastUsedAt, expiresAt, limited, apps: [{id, name}], level}`. `full` also allows what is marked *confirm*, but not accounts, keys, sign-in, the terminal, the files of the machines and copies of the whole panel; without `readOnly: false` or `full: true` a key may only look. With `apps` (1 to 20 IDs) and `level` (`view`, `use` or `manage`) the key is for these apps only: it keeps none of the capabilities of its person, sees no other app (the previews of its apps belong to them) and no repository, and never may more than its person does at that moment; 400 `bad_level` together with `full` |

People and roles *(users.manage)*

| Route | Body → answer |
|---|---|
| `GET /users` | → `{items: [{id, email, name, roleId, roleName, twoFactor, disabled, createdAt, lastLoginAt}]}` |
| `PATCH /users/:id` *confirm* | `{name?, roleId?, disabled?}` → `{}` |
| `DELETE /users/:id` *confirm* | → `{}` |
| `POST /users/:id/reset-2fa` *confirm* | → `{}` |
| `GET /invites`, `DELETE /invites/:id` | item `{id, email, roleId, roleName, createdAt, expiresAt}` |
| `POST /invites` *confirm* | `{email, roleId}` → `{link, mailed: bool}`; the link works for 7 days and is shown so it can be shared by hand |
| `GET /roles` | → `{items: [{id, name, description, builtin, caps, grants: [{kind: "app"\|"repo"\|"project"\|"environment", targetId, level}], users: n}]}`; `targetId: "*"` means every app or every repository and works only for those two kinds |
| `POST /roles` *confirm*, `PUT /roles/:id` *confirm*, `DELETE /roles/:id` | `{name, description, caps, grants}`; 409 `role_in_use` |
| `GET /roles/options` | → `{caps: [{id, name: Text, help: Text, risky: bool}], apps: [{id, name}], repos: [{id, fullName}], projects: [{id, name, environments: [{id, name}]}]}`; a project's `id` is `""` when the caller may only hand out some of its environments |
| `GET /audit?before=<id>&limit=50` *(audit.view)* | → `{items: [{id, at, userEmail, ip, action, targetKind, targetId, detail}]}` newest first; kept for a year, at most the newest 20,000 per person. `detail.name` is the target's name at that time |
| `GET /audit/file?from=&to=` *(audit.view)* | the entries of a period (milliseconds, `to` not included) as a CSV file, newest first, times in UTC. Values that a spreadsheet would take for a formula begin with `'`. 400 `bad_period` |
| `GET /settings/security`, `PUT` *confirm* *(settings.manage)* | `{requireTwoFactor: "off"\|"admins"\|"everyone", checkBreaches: bool, sessionDays: 1-90}` |
| `GET /settings/oidc` *(settings.manage)* | → `{on: bool, issuer, clientId, hasSecret: bool, name, callback, domains: [string], role, groups: [{group, role}], trusted: bool, only: bool, scim: bool, scimUrl}`; `callback` is the redirect URI to register at the provider, for the address this request came in by |
| `PUT /settings/oidc` *confirm*, `DELETE` *confirm* *(owner)* | `{issuer, clientId, clientSecret?, name, domains?, role?, groups?, trusted?, only?}`; the provider is asked first (400 `provider_failed`). `domains`: everybody with a proven address there gets an account with `role` (viewer when it was never set). `groups`: the first line that fits gives the role at every sign-in, and an account. `trusted`: its addresses are right although it does not say that it checked them. `only`: passwords count for owners only, and sessions that began with one end. Nothing of this makes, changes or closes an owner. What is missing stays while the issuer is the same. 400 `bad_domain`, `everybody` (also for `trusted`, and for `domains` where anybody can have an account, except Google), `only_owner`. A missing `clientSecret` keeps the stored one while the issuer stays the same. Another issuer or client ID, or removing it, ends all connections; another issuer also ends the key of the directory |
| `POST /settings/oidc/scim` *confirm*, `DELETE` *confirm* *(owner)* | makes the key for the directory of the company → `{key}`, shown once; an older one stops working. See below |

## Drivers — `internal/runtime`

`GET /drivers` → `{items: [DriverStatus]}` (see `core.DriverStatus`). `state` says why an engine does not answer: `"missing"`, `"stopped"`, or `""` for anything else and when it works.

`POST /drivers/clean` *(`*`)*: `{serverId?}` → `{freed}`, bytes; deletes what Docker kept from building apps.

## Docker on this computer — `internal/engine`

Everything here needs every right (`*`). Opens Docker Desktop or OrbStack, or fetches and installs one of them; on a Linux machine where Gocker runs as root, Docker's own packages from get.docker.com. The maker's signature is checked before anything is put in place, and nothing that exists is replaced. The system's own questions (password, licence) are answered on the computer itself.

| Route | Body → answer |
|---|---|
| `GET /engine` | → `{available: bool, choices: [{id, name, installed: bool, about: Text, terms: Text, termsUrl}], job: Job\|null}`; no choices where Gocker cannot do it, for example when `DOCKER_HOST` is set |
| `POST /engine/open` | `{id}` starts one that is installed → like `GET` |
| `POST /engine/install` *confirm* | `{id}` → like `GET` |
| `DELETE /engine/job` | stops a download or the waiting → `{}`; a window of the program that is open already stays |

`Job`: `{kind: "open"\|"install", id, name, running: bool, step: Text, done, total, problem: Text, output}`; `done` and `total` are bytes of the download, `output` is what the system's tools said.

## Other machines — `internal/servers`

One panel can run apps on several machines. It reaches them by SSH with a key of its own and talks to the Docker there; no program of Gocker is installed on them.

| Route | Body → answer |
|---|---|
| `GET /places` *(apps.create)* | where an app can be put → `{items: [{id, name, ready: bool, direct: bool, addrs: [string]}]}`; this machine is not listed, its ID is `""` |
| `GET /servers` *(servers.manage)* | → `{items: [Server], command, here}`: `command` lets the panel's key in, `here` counts the apps on this machine |
| `POST /servers/look` *(servers.manage)* | `{host, port?}` → `{host, port, hostKey, fingerprint}`: the server's identity, to be compared before anything is sent there |
| `POST /servers` *(servers.manage)* *confirm* | `{name?, host, port?, user, hostKey, password?, direct?}` → `{item}`; `hostKey` as `look` answered it. `password` is used once to leave the key there and never stored. `direct` (default true): visitors come to the server itself |
| `PATCH /servers/:id` *(servers.manage)* *confirm* | `{name?, host?, port?, user?, direct?}` → `{item}`; another address must show the same identity |
| `DELETE /servers/:id` *(servers.manage)* *confirm* | forgets it and takes the key out there; refused while apps run on it (409 `server_in_use`), a standby panel is there or it has a tunnel of its own (409 `own_tunnel_there`) |
| `POST /servers/:id/check` *(servers.manage)* | looks now → `{item}` |
| `POST /servers/:id/prepare` *(servers.manage)* *confirm* | installs or starts Docker there, in the background → `{item}`; `item.job` tells how it goes on. 409 `already_running` |
| `POST /servers/:id/claim` *(servers.manage)* *confirm* | this panel looks after its servers again after another one took them over → `{item}` |

`Server`: `{id, name, host, port, user, direct, addrs, createdAt, state: "new"\|"away"\|"unready"\|"ready", problem: Text, taken: bool, checked, os, arch, cores, cpu, load, uptime, memTotal, memUsed, memKnown: bool, diskTotal, diskUsed, engine, version, canPrepare: bool, front: {on, problem}, points, job: {running, ok, output}\|null, apps}`; `cpu` is percent of all cores, -1 when unknown.

## Servers at a company — `internal/rent`

Opens servers at companies that rent them out, through the account of a person there. A server costs money from the moment it exists, so no API key and no assistant can open one: it takes somebody who is signed in, saw the price and typed their password. An order is written down before the company hears of it, and it stays in the list until the company says that the server is gone.

What a company refuses comes as 409, and when it does not answer as 503 `company_away`, each with a sentence for people: among others `sold_out`, `account_limit`, `account_payment`, `key_rights` and `company_refused` with the words of the company. Programs should show the sentence and not depend on these codes.

| Route | Body → answer |
|---|---|
| `GET /rent` *(servers.manage or settings.manage)* | → `{companies: [Company], accounts: [Account], orders: [Order]}`; asks no company. Without *servers.manage* only what has to do with domains: no orders, and no accounts that so far are only for servers |
| `POST /rent/accounts` *(servers.manage or settings.manage)* *person* | `{company, name?, key: {<field>: text}, names?}` → `{item: Account, can: [Text]}`; tries the key first, which costs nothing. `names: true`: it is meant for domains, so fields with `only: "servers"` may be left out; without *servers.manage* only this. Where a company does both, the key is tried for both, and `can` says in sentences what it can do, and nothing about what nobody asked. It is kept when it can do one of the two. Otherwise it is refused with the reason that belongs to what it was meant for, such as 409 `key_rights` or 400 `no_zones` (it sees no domain). 409 `account_known` when the same key is there already |
| `PATCH /rent/accounts/:id` *(servers.manage or settings.manage)* *person* | `{name?, key?, names?}` → `{item, can: [Text]}`; another key is tried first, `names` as above. 409 `names_in_use` when DNS records were made with the account and the new key could not change them, or no longer sees their domain. A key that may not open and delete servers is refused as long as the account has one in the list. *settings.manage* alone is enough for an account that can look after domains and has no server in the list |
| `DELETE /rent/accounts/:id` *(servers.manage or settings.manage, as for PATCH)* *person* | forgets the key; 409 `account_in_use` as long as one of its servers is in the list. DNS records that were made with it stay as they are |
| `POST /rent/accounts/:id/zones` *(servers.manage or settings.manage)* | asks again which domains the account looks after → `{item}`. This is also how an account that was connected for servers begins to look after domains, once its key may |
| `PUT /rent/accounts/:id/everyone` *(settings.manage)* | `{on}`: whoever manages an app may use these domains for it → `{item}` |
| `GET /rent/accounts/:id/offers` *(servers.manage)* | → `Offers`: what can be opened right now, with the prices for this account; kept for ten minutes, `?fresh=1` asks again. An account that opened no servers when it was connected is tried once more first; 400 `key_missing` when it lacks a field that only servers need |
| `POST /rent/orders` *(servers.manage)* *person* | `{account, name, place, size, system, direct?, price: {month, hour}, currency, once}` → `{item: Order}`. `price` and `currency` are what the person saw: 409 `price_changed` when the company wants something else now. `once` is a word the page chose for this order: a second request with it answers the first order again and opens nothing |
| `POST /rent/orders/:id/retry` *(servers.manage)* *person* | goes on where a problem stopped it → `{item}` |
| `DELETE /rent/orders/:id` *(servers.manage)* *person* | `{name}`: the name of the server, typed by the person. Takes it out of the list and deletes it at the company, with everything on it → `{item}`; refused while apps run on it, and with 409 `panel_there` when the panel itself runs there by now. An order that never became a server just goes |
| `POST /rent/orders/:id/forget` *(servers.manage)* *person* | `{name}`: only takes the order out of this list, when it cannot be deleted from here. The server at the company, if there is one, stays and goes on costing money |

`Company`: `{id, name, servers: bool, names: bool, fields: [{id, label: Text, help: Text, secret: bool, long: bool, example, only}], make, rights, namesRights, steps: [{text: Text, only}], note: Text, namesNote: Text, net: bool}`: whether servers can be opened there and whether it keeps the DNS of domains, what its key consists of, the page there on which people make it (`make`), and how. `only` is `"servers"` or `"names"` for what only such a key needs, `""` for what every key needs. `rights` and `namesRights` are what a key for servers and one for domains has to ask for in the address of that page, after a `?` and joined with `&`; mostly empty. `note` is about servers, `namesNote` about domains. `net`: its prices come without tax.
`Account`: `{id, company, name, servers: bool, names: bool, zones: [string], everyone: bool, createdAt}`: `servers` tells whether its key could open servers when it was last tried, `names` whether it ever told its domains, `zones` are the domains whose DNS it keeps, `everyone` whether people who only manage an app may use them; the key never leaves the panel. The list of domains is asked for when an account is connected, when somebody wants it, and at most every six hours while something uses it.
`Offers`: `{currency, places: [{id, name, country}], sizes: [{id, name, cores, memory, disk, arch, own: bool, prices: {<place>: {month, hour}}}], systems: [{id, name}]}`; a size has no price where it cannot be had right now. Prices are decimal numbers as text, for a whole month and an hour (`""` = not known), with everything the server needs, such as its address.
`Order`: `{id, account, company, name, place: {id, name, country}, size: Size, system: {id, name}, price: {month, hour}, currency, direct: bool, state: "ordering"\|"starting"\|"meeting"\|"preparing"\|"ready"\|"leaving", problem: Text, address, server, listed: bool, createdAt, changedAt}`. `state` is the step it is at; a `problem` means that it stopped there and waits for a person. `server` is its ID under `/servers`, and `listed` whether it is there: one that was taken out of the list there still costs money here. The page asks again every few seconds as long as an order is under way.

## Git — `internal/gitsrc`

| Route | Body → answer |
|---|---|
| `GET /git/accounts` *(repos.manage)* | → `{items: [{id, provider: "github"\|"gitlab"\|"gitea"\|"ghe"\|"git", name, login, baseUrl, createdAt, lastOkAt, lastError, app: bool, installed: bool, manageUrl}]}`. `baseUrl`: of a server that is not github.com. `app`: approved on GitHub, not with a token. `installed`: the repositories were chosen. `manageUrl`: where they are chosen |
| `POST /git/github/start` *(repos.manage)* | `{organisation?}` → `{action, manifest}`. The browser sends the field `manifest` to `action` as a form (POST); the person creates a private GitHub App there that may only read the chosen code. Works for an hour and only for whoever asked. `repository_hooks: write` is added when GitHub can reach the panel |
| `POST /git/github/finish` *(repos.manage)* | `{code, state}` as GitHub sent them back to the panel's address → `{item}`; continue at `item.manageUrl`. 400 `github_start_unknown`: too old, used already, or somebody else's |
| `POST /git/github/refresh` *(repos.manage)* | `{installationId?}` → `{connected}`: asks GitHub where the apps are installed. `connected` is the account with that installation, or `""` |
| `POST /git/accounts` *(repos.manage)* | the way with a token, for scripts and for accounts from before 0.3: `{provider: "github", token, accountId?}` → `{item, warnings: [Text]}`; the token is checked with GitHub first. Warns about classic tokens with wide scopes. `accountId` gives that account a new token (400 `token_other_account` when it is somebody else's). Without it a second token of the same person is a second account, because GitHub limits fine-grained tokens to one owner; only an account whose token no longer works is renewed by itself |
| … for other servers | `{provider: "gitlab"\|"gitea"\|"ghe", baseUrl?, token}` → the same. `gitea` is also Forgejo; `baseUrl` may be left out for gitlab.com. `{provider: "git", accountId, token}` renews the key of a repository that was added by address |
| `DELETE /git/accounts/:id` *(repos.manage)* | → `{left}`: also ends the access on GitHub. `left` is the page where the person can delete the empty app, `""` for a token |
| `GET /git/accounts/:id/repos?q=&page=` *(repos.manage)* | → `{items: [{fullName, private, defaultBranch, description, pushedAt, connectedId}], nextPage}`; `connectedId` is empty for a connected repository that has no working account, so that it can be added again with this one |
| `GET /repos` | → `{items: [Repo + {level, apps: n}]}` only what the role may see |
| `PUT /git/accounts/:id/follow` *(repos.manage)* | `{on: bool}`: add repositories that appear there from now on by themselves → `{on}` |
| `POST /repos` *(repos.manage)* | `{accountId, fullName}`, `{cloneUrl}` for a public https address, `{cloneUrl, username, token}` for a private one on any Git server, or `{cloneUrl}` with an SSH address → `{item}`. With an SSH address `item.publicKey` is the deploy key to add on the Git server, and `item.ready` stays false until it was checked |
| `POST /repos/many` *(repos.manage)* | `{accountId, fullNames: [string]}` or `{accountId, all: true}` → `{added: n, failed: [{fullName, error}]}` |
| `POST /repos/:id/key` *(manage)* | a new deploy key; the old one stops working here at once → `{item}` |
| `POST /repos/:id/key/check` *(manage)* | `{trust?: bool}` tries the key → `{item}`. The first check remembers the server's identity (`item.hostKey` is its fingerprint); `trust` accepts a new one after the server was set up again |
| `GET /repos/:id` *(view)* | → `{item, webhook: {url, reachable: bool, auto: bool, help: Text}}`; `auto`: Gocker can create it by itself. With *manage*, `item.mayRead` names the private repositories that it may read as its submodules. `marks: {on, possible, problem: Text, need, allowUrl, agreeUrl}`: whether the Git server shows beside a commit how its version went; `need` is the permission of the token, `allowUrl` and `agreeUrl` are the pages on GitHub where a connection without a token gets it |
| `PATCH /repos/:id` *(manage)* | `{pollSeconds}`: 0, 30, 60, 300, 900; `{mayRead: [repoId]}`: private repositories that this one may read as its Git submodules, which takes *manage* on each one that is added (400 `repo_not_yours`); `{marks: bool}`: every version sets a commit status, `gocker/<app>` or, for previews, `gocker/<app>/preview` (409 `no_commit_marks`, `github_status_right`) → `{item}` |
| `DELETE /repos/:id` *(manage)* | 409 `repo_in_use` |
| `GET /repos/:id/branches` *(view)* | → `{items: [{name, sha}], defaultBranch}`, the main branch first |
| `GET /repos/:id/inspect?branch=&dir=` *(use)* | → `{detected: "go"\|"node"\|…\|"", label, dockerfile: bool, port, buildCmd, runCmd, notes: [Text], compose: Outline\|null}`; `Outline`: `{file, services: [{name, image, ports}], service, port, variables: [string]}`, `service` and `port` are a guess at the part that answers visitors |
| `POST /repos/:id/webhook`, `DELETE` *(manage)* | create or remove the webhook on the Git server → `{}`. `{byHand: true}` → `{url, secret}` for servers where the person adds it; the secret is shown once |
| `POST /repos/:id/check` *(use)* | check the branches now → `{moved: [{branch, sha}], deployed: n}` |

`POST /hooks/git/:repoId` (outside `/api/v1`): the webhook of GitHub, GitLab, Gitea or any server that signs the same way; checked with HMAC-SHA256, on GitLab with its secret token.

Addresses in private networks are refused unless Gocker was started with `GOCKER_ALLOW_PRIVATE_GIT=1`.

### Code that is sent

For apps without a repository: a folder or a packed file from somebody's own computer.

| Route | |
|---|---|
| `POST /uploads?name=&appId=&asIs=` *(apps.create; with `appId`, manage on that app)* | the file as the request's body: `.zip`, `.tar` or `.tar.gz`, up to 1 GB and 200,000 files → `{item: {id, name, size, files, createdAt}, found: Detected\|null, problem: Text, notes: [Text], env}`. `found` is what `GET /repos/:id/inspect` answers; it is null with `problem` when the code was not recognised. Folders around the code are dropped. Left out are `.git`, `node_modules` and the like, `.env` files and what `.gitignore` names; `asIs=1` says that `.gitignore` was followed already. `env` is the text of the `.env` file at the top: it only goes back to the sender and is not stored. An app that runs directly on the machine also needs *host.run*. 400 `upload_unknown_kind`, `upload_damaged`, `upload_locked`, `upload_unknown_method`, `upload_empty`, `upload_too_big`, `upload_unsafe_file` (a link or name that leads out of the folder), `upload_stopped`; 409 `code_not_sent` when the app gets its code from somewhere else; 503 `disk_full` |
| `GET /uploads/:id/inspect?dir=` *(whoever sent it)* | looks at another folder of it → `{found, problem}` |

What was sent waits a day for its app and is then removed; at most 20 per person wait. An app keeps only its newest code, to publish it again with other settings.

## Apps — `internal/deploy`

`core.App` has `fromFile: [string]`: the settings the live version takes from [gocker.yaml](APP-FILE.md) in its code, by the names they have in `PATCH`, and `env` and `volumes`. `watch: [string]` are folders and files of the repository the app is built from besides `rootDir`; a push that changes nothing in all of these ends as a deployment with the status `skipped`, and so does a commit with `[skip ci]`. Of these only the newest is kept.
`environmentId` and `projectId` say which project the app is in, `""` for none.
`preview: {of, number, title, url}` belongs to a preview of a pull request; `of` is the app it was made from, `""` for every other app.
`AppView` = `core.App` + `{level, in: "Project / Environment"\|"", url, localUrl, state, health: Text, repoName, code: {name, size, files, createdAt}|null, guarded: bool, paused: bool, domains: [Domain], current: Deployment|null, latest: Deployment|null, share: Share|null, trial: Trial|null, waiting: Waiting|null, copiesUp, machines: [Machine], serverName, unchecked: bool, news: {newer: bool, checkedAt, offer}|null}`. `news` is there for apps from an image: `newer` says that the registry has new content under the same name, `checkedAt` when it last answered (0 = never), and `offer` names the image a ready-made app comes with today when that is a later version than the one it has. `null` for apps from code, for compose apps and for an image named by its checksum.
`guarded`: a password or certain addresses are needed to open it. `paused`: visitors see the maintenance page.
`waiting`: a version that is built but not live yet, `{deployment, until, mayApprove: bool, own: bool}`. Its `deployment.status` is `waiting`, and `deployment.waitsFor` says for what: `approval`, or `freeze`, which ends by itself. `until` is when versions go live again, 0 when they do now. `own`: you asked for it, so somebody else has to agree.
`copies` is how many times the app should run on each of its machines, `copiesUp` how many of all of them work right now. An app with stored data and a compose app run once (400 `copies_not_possible`); one without a port may run several times when it can share its work, as programs that take tasks from a queue do. `copiesMax` more than `copies` makes the number follow the load, 0 is always `copies`. `load` is then `{now, cpu, memory, changed, why: Text, state: Text}`, else `null`: `now` is how many should run, `cpu` and `memory` are percent of the limits (without a processor limit: of the machine's processor), -1 when not measured or without a limit, `changed` when the number changed last and `why` the reason, 0 and empty when it did not since Gocker started. `alsoOn: [server id]` are the machines where it runs besides its own, `"panel"` for the panel's; `machines` is `[]` for an app on one machine, else `{serverId, name: Text, up, away: bool}` for each, its own first (`away`: it does not answer). `serverId` and `serverName` are the machine, `""` for this one; `unchecked` when that machine does not answer, so that `state` is only what was known last.
`Trial` is a second version that runs beside the live one: `{version: Deployment, percent, from: [address or network], key, startedAt, running: bool}`; `key` is `""` for people who only *view*. A visitor of `<url>/?gocker-try=<key>` gets that version, `?gocker-try=off` leads back.
`state`: `running`, `stopped`, `deploying`, `crashed`, `failed` (never went live), `new`. `url` is the best address to open: the first active domain, else `localUrl`; both are `""` for apps without a web page.
`Share`: `{status, url, problem: Text, since}`, the temporary address from Cloudflare; null when nobody asked for one. `status`: `preparing` (fetching the program), `connecting` (it does not work yet, or not at the moment; Cloudflare may need many minutes for a new address, and it fails after an hour), `open`, `failed` (`problem` says why).

| Route | Body → answer |
|---|---|
| `GET /apps` | → `{items: [AppView]}` |
| `POST /apps` *(apps.create, and `use` on the repository)* | `{name, slug?, source, driver?, serverId?, repoId?, branch?, tagPattern?, rootDir?, watch?: [string], buildMethod?, dockerfile?, buildCmd?, runCmd?, beforeCmd?, image?, templateId?, port?, web?, healthPath?, autoDeploy?, memoryMb?, cpuMilli?, environmentId?, address?, env?: [EnvVar], volumes?: [Volume], compose?: {file, service, trusted, text, project}}` → `{item, deployment}`; deploys at once. `slug` is the short name it must get (400 `bad_slug`, 409 `name_taken` when another app has it); without it one is made from `name`, with a number behind it when it is taken. `tagPattern`, such as `v*`, makes the app follow new Git tags in place of the branch; the highest version number wins, and a deployment of a tag has `refs/tags/<name>` as its `branch` (400 `bad_tag_pattern`). `address: false` leaves out the domain that new apps get by themselves (`PUT /address`). `source: "upload"` takes `uploadId` from `POST /uploads` in place of `repoId` and `branch`; 409 `upload_gone` when it was used or removed. `driver: "process"` needs *host.run*. `beforeCmd` runs once inside every new version before it starts, for example a database migration; when it fails or takes longer than an hour, the version does not go live (not for `driver: "compose"`, and not when an app goes back to an earlier version or moves). `driver: "compose"` runs several containers: `file` and `service` choose the compose file of a repository and the part that answers visitors, `text` is the file itself with `source: "compose"`, `project` takes over one that runs already. `trusted` lets it use the machine itself and needs *host.run*. An `image` called `gocker/…` is refused: those are the images built here for other apps |
| `GET /apps/:id` *(view)* | → `{item: AppView, volumes: [Volume], connection: [{label: Text, value, secret: bool}], bring: [{title: Text, command}], canTry: bool, you}`; `bring` holds the commands that put a dump or a folder from elsewhere into it, for people who manage it; `canTry` tells whether a new version can start beside the live one, `you` is the caller's own address, `""` when it is the machine itself; `connection` is for databases (host, user, address inside the network). Secret values only with *manage* and not for read-only keys, otherwise `""` |
| `PATCH /apps/:id` *(manage)* | the changeable fields of `POST`, `environmentId` (`""` takes the app out of its project; both need *manage* on that environment, 409 `would_lose_access` when the caller would no longer manage the app), `tags: [string]` (at most 10), `copies: 1–10`, `copiesMax: 0–10` (0 or at least `copies`; only on one machine), `alsoOn: [server id or "panel"]` (at most 20 machines in all; adding one needs *apps.create*; 400 `copies_not_possible` for an app that stores data or has several containers, `other_processor` when a version built here cannot run there, `same_machine`, `no_server`) and `noIndex: bool` (the proxy adds `X-Robots-Tag: noindex, nofollow`) → `{item, needsDeploy: bool}`. `autoDeploy` publishes new code by itself; for an app from an image it publishes a newer image, once a night, after a backup when the app stores data (off unless asked for; 400 `pinned_image` for a name with a checksum, `no_main_version` for a database whose tag names no main version). Such a version has the trigger `image`. For an app with `driver: "process"`, `branch`, `tagPattern`, `rootDir` and the commands also need *host.run*. 400 `in_compose_file` for limits, commands and the like of an app with `driver: "compose"`, whose compose file says them. 409 `in_app_file` for a setting that `fromFile` names |
| `GET /apps/:id/file` *(manage)* | a [gocker.yaml](APP-FILE.md) that says what the app is set to now → `{text, hidden: [names of variables that are secret, shared or from the project and therefore left out]}`; 409 `no_code` for an app without code of its own and for a compose app |
| `DELETE /apps/:id?data=1` *(manage)* *confirm* | → `{later: [Text]}`. `data=1` also deletes its stored data, on machines where it ran before too. `later` names the machines that do not answer now: what is left there goes as soon as they do. 503 `driver_unavailable` when the machine of the app does not answer; for an app on a server that is gone for good, `force=1` forgets it all the same |
| `GET /kept` *(`*`)* | the data of deleted apps → `{items: [{appId, app, serverId, server: Text, at, size, parts: [string]}], away: [Text]}`: `app` is its name (`""` = nobody remembers), `at` when it was deleted (0 = not known), `size` in bytes (-1 = not known), `parts` the names of its storage; `away` are the machines that did not answer |
| `DELETE /kept/:appId?server=` *(`*`)* *confirm* | deletes it for good. 404 for the data of an app that is in the panel |
| `POST /kept/:appId/use` *(`*`)* *confirm* | `{serverId, to: app id}` copies it into the storage of another app, in place of what that has. The kept data stays. 409 `stop_first` while that app runs, `no_such_storage` when it has no storage of the same name |
| `GET /apps/:id/env` *(manage)*, `PUT` *(manage)* | `{items: [EnvVar]}`, when read also `fromFile: [EnvVar]`, the variables that the live version has from gocker.yaml; one of `items` with the same key wins, and `given: [EnvVar]`, the variables from its project and environment, which win over `fromFile` and lose to `items`; and as long as the app never went live `reaches: [{key, app}]`, its variables that contain the name of another app; secret values are `""` when read, and `null` in PUT keeps the old value. `build: true` on a secret passes it to the build of a container too, as a BuildKit secret that leaves no trace in the image; without the field the stored choice stays. 409 `secrets_need_buildkit` in the deployment when Docker has no buildx. Without `items` 400 `missing_items`; `[]` removes everything. PUT answers `{needsDeploy: bool}`. For an app with `driver: "process"` PUT also needs *host.run*: a variable such as `NODE_OPTIONS` can start any program on the machine. `shared` names the shared variable that gives value and secrecy: only people with *settings.manage* may choose one (403 `share_right`); missing in PUT, it stays as long as the value does not change |
| `POST /apps/:id/copy` *(manage, apps.create, and `use` on the repository)* | `{name, environmentId?, branch?}` → `{item}`: a second app with the same settings, variables, config files, code and password, and one copy. It gets no domain of the first one (only its own under the name in `PUT /address`), no scheduled tasks, no stored data, `noIndex: true`, and does not start by itself. 409 `cannot_copy` for a compose project that Gocker took over |
| `GET /apps/:id/previews`, `PUT` *(manage, and apps.create to change)* | a copy of the app for every open pull request into its branch → `{item: {on, most, values: [{key, same: bool}], files: [path], left: [{key, why: "secret"\|"leads", app}], leftFiles: [path], items: [AppView], waiting, foreign, problem: Text, checkedAt, refused: Text, address: bool, straight: bool, loose: bool}}`; `straight` = previews get no address, because visitors go straight to the server of this app and the record for new apps leads to the panel's machine; `loose` = the machine does not keep previews away from the other apps completely. PUT takes `{on, most: 1–20, values: [{key, value\|null, same}], files}`; `value: null` keeps the old one, and values are never sent back. `left` are the variables a preview does not get by itself: secrets, and those that lead to another app (`app` is its name). `same: true` gives it the app's own value, `value` one for previews only; the same with `files` for secret config files. `waiting` requests have no place yet, `foreign` ones come from a fork and get no preview. `on: false` deletes the previews with their data, and so does the end of a request. `refused` says why an app cannot have any: 409 `no_previews`, `is_preview`, `no_change_requests` |
| `GET /variables` *(settings.manage)* | shared variables → `{items: [{key, value ("" for a secret), secret, updatedAt, source, readAt, problem: Text, used: how many apps, apps: [{id, name}]}]}` |
| `PUT /variables/:key` *(settings.manage)* | `{value, secret}` adds or changes one → `{item}`; `value: null` keeps the old one. Apps get the new value with their next version |
| the same with `source: "path#field"` | the value stays in the vault, e.g. `secret/blog#password`; it is always secret. It is read now and again for every version that starts; when that fails the last value counts and `problem` says why. `source: ""` ends it. 409 `no_vault`, 400 `vault_denied`, `vault_missing`, `vault_away` |
| `DELETE /variables/:key` *(settings.manage)* | 409 `in_use` while an app uses it |
| `GET /vault` *(settings.manage)* | HashiCorp Vault or OpenBao → `{connected, address, namespace, problem: Text, runsOutAt, renewable}`; never the token |
| `PUT /vault` *(settings.manage)* *confirm* | `{address, namespace?, token}`; `token: ""` keeps the old one as long as the address stays. It is tried before it is saved. Gocker makes a renewable token last longer once an hour, and sooner when it would run out before |
| `DELETE /vault` *(settings.manage)* *confirm* | 409 `in_use` while a shared variable has a source |
| `PUT /apps/:id/folders` *(\*)* *confirm* | folders of the machine that the app gets: `{items: [{folder, path, readOnly}]}` (`readOnly` true unless said otherwise) → `{items, needsDeploy: bool}`; never with a key. `GET /apps/:id` has them as `folders`. 400 `bad_folder`, `folder_closed` (the system's, Docker's and Gocker's own, and what lies above them), `system_folder`; 409 `folder_missing`, `folder_copies` (may write, and the app runs several times), `folder_spread` (the app runs on several machines), `folder_not_needed` (no container), `in_compose_file`, `folder_preview`, `folder_not_visible`; 503 `folder_silent`. A start answers 409 `folder_changed` when another disk is there than when the folder was saved; saving again accepts it. An app with a folder does not move: 409 `folder_spread` |
| `PUT /apps/:id/volumes` *(manage)* | `{items: [Volume]}` → `{items, needsDeploy: bool}`; without `items` 400 `missing_items`; 409 `in_app_file` when they come from gocker.yaml; 400 `code_folder` for the folder that holds the code itself; needs *host.run* too for `driver: "process"` |
| `GET /apps/:id/configs` *(manage)*, `PUT` *(manage)* | files people wrote for the app → `{items: [{path, content, secret: bool}]}`. `path` is a full path in the container, or begins in the folder the app runs in; without a container only the second kind works. Hidden ones have `content: ""` when read, and `null` in a `PUT` keeps the old content. `PUT` replaces the list → `{needsDeploy: bool}`; at most 20 files of 256 KB, text only; 400 `bad_file_path`, `system_file`, `file_in_storage`, `double_file`, `missing_content`, `bad_content`, `missing_items`; 409 `in_compose_file`; needs *host.run* too for `driver: "process"`. Every new version, its command before the start and the trial of a backup get them |
| `POST /apps/:id/deploy` *(use)* | `{commitSha?, uploadId?, trial?: bool, inFreeze?: bool}` → `{deployment}`; `commitSha` is the full number, 40 or 64 characters. `uploadId` is newer code from `POST /uploads?appId=`: it takes the place of the older one and needs *manage*. 409 `upload_gone`, `code_not_sent`; the deployment fails with `code_missing` when the code is not on this machine any more. `trial` starts the version beside the live one (status `trial`); 409 with the reason when the app cannot do that, e.g. because it stores data, runs on another machine or is made of several containers. While a version is on trial, every new one takes its place and keeps its link, share and addresses, also without `trial`. In a time without versions a person gets 409 `frozen`; with *manage*, `inFreeze: true` publishes anyway. New code that came by itself is built and waits |
| `POST /apps/:id/run` *(manage)* *confirm* | `{command}`, one line for a shell: runs it once in a new container of the live version, with its variables, files and storage, and removes the container. The answer is a live route: `log` `{line}`, without the app's secrets, and at the end `exit` `{code, problem: Text}`; `problem` says why it could not run or was ended. It ends when the caller hangs up, and when the app is moved or deleted or its data is backed up or restored. An app with `driver: "process"` runs it in the folder of the live version and needs *host.run*. 400 `no_command`; 409 `not_deployed`, `deploying`, `app_held`, `too_many_commands` (8 in all), `no_single_container` for a compose app |
| `PATCH /apps/:id/trial` *(use)* | `{percent?: 0–100, from?: [address or network]}` → `{trial: Trial}`: who gets the version on trial, besides people with the link. Where an app needs an approval, more visitors than before need it too: 403 `needs_approval` or `own_version`, 409 `frozen` (`inFreeze` as above). The same holds for `trial/open` |
| `POST /apps/:id/trial/open` *(use)* | → `{deployment}`: it takes the place of the live one at once, without starting anything anew. 409 while a newer version is being built or when it does not answer |
| `DELETE /apps/:id/trial` *(use)* | → `{deployment}`: everybody gets the live version again, the other one ends as `canceled` |
| `POST /compose/read` *(apps.create)* | `{text}` → `Outline`; reads a compose file without starting anything |
| `POST /command/read` *(apps.create)* | `{command}` → what a pasted `docker run` command asks for: `{name, image, port, env, volumes, memoryMb, cpuMilli, compose, notes}`, without starting anything. `compose` is empty when an app from an image can do all of it; otherwise it holds the same as a compose file |
| `GET /compose/found?serverId=` *(host.run)* | projects that somebody started with `docker compose` → `{items}` |
| `POST /movein/look` *(settings.manage, apps.create)* | `{panel, url, key}`, `panel` is `coolify` or `dokploy` → `{items:[{id, kind, name, project, environment, source, from, repoId, variables, volumes, files, tasks, domains, notes, blocked, here, near}], notes}`. It only reads there. The key is used for this one request and written nowhere, and no value of a variable is in the answer. `blocked` says why something cannot come along, `here` that an app with this name is in the same project already. `near` is `{id, name: Text, copies: bool}` when the item runs on a machine Gocker reaches, `id: ""` for the panel's own one, otherwise `null`; `copies` says that Gocker can copy its data. It is only looked for when the person has *host.run* |
| `POST /movein/bring` *(settings.manage, apps.create)* | `{panel, url, key, items:[{id, repoId}]}`; `repoId` when the code comes from a repository → `{items:[{id, name, kind, appId, domains, notes, steps:[{title, command}], copies, error}]}`. Databases start at once; everything else waits with `desired: stopped` until it is published, because its data has to come first. Projects and environments with the same names are used, others are made. Variables, compose texts and scheduled tasks that named another of these apps name its new one here. Scheduled tasks come along switched on or off as they were; one that does not fit here is named in `notes`. `steps` are commands that bring the data along; they hold no passwords. `copies` says that Gocker can copy the data by itself, see below. What goes wrong with one item is in its `error` and does not keep the others back. 503 `move_slow` when the old machine took too long; then nothing was made |
| `GET /movein/data` *(settings.manage, apps.create, host.run)* | what the apps from another machine have stored there, and how far copying it is → `{items:[{appId, name, kind, server: Text, status, error, asks, at, pieces:[{kind, engine, from:[string], to, status, error, size, done, at}]}]}`. `kind` of a piece is `database` or `files`. `status` of an item is `waiting`, `queued`, `copying`, `done`, `partly` or `failed`, of a piece `waiting`, `copying`, `done`, `later` (its `error` says what has to happen first) or `failed`. `size` is what it takes on the disk over there, `null` while nobody knows; `done` are the bytes that came. `asks` says that copying takes the place of something the app may have written itself |
| `POST /movein/data/look` *(settings.manage, apps.create, host.run)* | `{items:[appId]}` measures the data over there → as above. Needs *manage* on every app, like the next three |
| `POST /movein/data/copy` *(settings.manage, apps.create, host.run)* | `{items:[appId], replace?: bool, again?: bool}` copies what is still missing, one app after the other, while everything on the old machine goes on → as above. `replace: true` agrees that it takes the place of what the apps have stored here, `again: true` agrees too and copies once more what came already. Without that 409 `copy_again` when `asks` is true; for an item that is `done` only `again` helps. 409 `data_busy` when one of them is being copied or waits for its turn; then none begins. An app that is published while it waits, without `replace` or `again`, ends as `failed` and `asks`. An app stands still here while its files are replaced and starts again only when all of them came |
| `POST /movein/data/stop`, `/forget` *(settings.manage, apps.create, host.run)* | `{items:[appId]}` → as above. `stop` ends the copying, `forget` takes apps off the list and deletes nothing; 409 `data_busy` |
| `GET /takeover` *(settings.manage, apps.create, host.run)* | another panel on this machine, and how far its conversion is → `{found:[{panel, version, problem}], state}`. `state` is `null` when nothing was started: `{panel, phase, startedAt, finishedAt, downFrom, downTo, error, partly, items:[{id, kind, name, project, appId, status, error, domains:[{host, https, ok}], notes}], commands:[{title, command}], keep:[string]}`. `phase` is `preparing`, `asking` (some apps could not be prepared), `switching`, `live`, `done`, `returning`, `returned` or `failed`. `partly` says that not everything of the old panel started again. `commands` remove the old panel; only people run them. `keep` lists what lies in the folder of the old panel and is still used, or was not copied: then no command deletes that folder. The stream `GET /events` sends every change as `takeover` |
| `POST /takeover/look` *(settings.manage, apps.create, host.run)* | `{panel, url?, key?}` → `{items, notes, space:{needed, free}, problem}`; the items are those of `movein/look` with `size` in bytes `idle`, whether nothing of it runs there, and `reaches`, what an app may do with the machine itself. Without `key` Gocker makes a key in the old panel for this moment and deletes it again; 409 `takeover_key` while an earlier one is still being taken back |
| `POST /takeover/start` *(settings.manage, apps.create, host.run, confirm)* | `{panel, url?, key?, items:[{id, trust, repoId?}]}` → `state`. Prepares everything while the old apps run, then switches by itself; it stops at `asking` when an app could not be prepared. 409 `takeover_busy`, `takeover_space`, and as with `look` `needs_key` when a person has to give the key, or `takeover_key`; 400 `needs_trust` |
| `POST /takeover/go` *(settings.manage, apps.create, host.run)* | → `state`. Leaves out what could not be prepared and goes on. 409 `takeover_phase` when it is not the time for that, also for the three below |
| `POST /takeover/back` *(settings.manage, apps.create, host.run, confirm)* | → `state`. Starts the old panel and its apps again as they were, at any time until the old panel is removed |
| `POST /takeover/done` *(settings.manage, apps.create, host.run)* | → `state`. Says that all is well |
| `POST /takeover/forget` *(settings.manage, apps.create, host.run, confirm)* | → `state`. Deletes the apps made here, after everything is back |
| `GET /apps/:id/compose` *(manage)*, `PUT` *(manage)* | `{text}`; PUT answers `{needsDeploy: bool}`. Not for read-only keys, because the file can hold passwords; 409 `in_repository` when it lies there |
| `GET /apps/:id/services` *(view)* | the containers of a compose app → `{items: [{service, image, state: "running"\|"restarting"\|"done"\|"stopped", exitCode, restarts, startedAt, ports}]}` |
| `POST /apps/:id/move` *(manage, apps.create)* | `{serverId}` moves the app with its data to another machine → `{deployment}`. With stored data it stands still meanwhile; the copy is compared before the app starts there |
| `GET /apps/:id/left` *(manage)*, `DELETE` *(manage)* *confirm* | data that stayed on machines where the app ran before → `{items: [{serverId, name: Text, at}]}` |
| `POST /apps/:id/rollback` *(use)* | `{deploymentId}` → `{deployment}` |
| `GET /apps/:id/targets` *(manage)* | the apps in which a version of this one can go live as it is: same repository and folder, in one container, no preview, and *manage* on them → `{items: [{id, name, slug, differs: [names]}]}`. `differs` names variables that a build can see and that have another value there |
| `POST /apps/:id/promote` *(manage)* | `{deploymentId, trial?, inFreeze?}` puts a version of another app live in this one without building it again, with the variables of this one → `{deployment}` with `trigger: "promote"`. Takes *manage* on the other app too, because its variables may have been written into the version. It waits for approval like new code. The program is copied when the apps run on different machines. 409 `not_promotable`, `version_gone`; `other_processor` comes with the deployment |
| `POST /apps/:id/restart`, `/stop`, `/start` *(use)* | → `{}` |
| `GET /apps/:id/deployments?limit=30` *(view)* | → `{items: [Deployment + {createdByName, canRollback}]}` |
| `GET /deployments?limit=20` | newest over all visible apps → `{items: [Deployment + {appName, createdByName}]}` |
| `GET /deployments/:id` *(view)* | → `{item, log: string}` (last 256 KB) |
| `GET /deployments/:id/stream` *(view)* | live: `log` `{line}`, `status` `Deployment`, `end` `{}`; starts with the lines so far |
| `POST /deployments/:id/cancel` *(use)* | → `{}`; also for a version that waits |
| `POST /deployments/:id/approve` *(manage)* | `{now?: bool}` → `{deployment}`: agrees to a version that waits. It goes live, or waits for the end of the time without versions; `now` does not wait for that. What was built is used, nothing is built again. 409 `not_waiting`, 409 `deploying` while another version is on its way, 403 `own_version` when two people are needed |
| `GET /apps/:id/logs?tail=300` *(view)* | live: `log` `{line}`; `copy=2` shows the second copy, `server=` with the id of a server or `panel` the copies there, `service=` one part of a compose app, `version=trial` is the output of the version on trial. 409 `copy_not_running` when that copy does not run or its machine does not answer |
| `GET /apps/:id/logs/search?q=&from=&to=&limit=1000` *(view)* | what the app and its earlier versions wrote → `{items: [{at, version, line}], more: bool, missing: bool}`, the oldest first. `q` is a part of the line, capital letters do not matter; `from` and `to` are times in ms; `limit` is at most 5000, and an answer holds at most 4 MB of text. The newest lines win, `more` says that older ones fit too, `missing` that an engine or a file could not be read, or not within a minute. `version` is the number of the deployment, 0 when it is not known. Of everything that runs the last 10,000 lines are looked through, of removed versions what was kept: the end of each, at most 2 MB of text, and 5 MB on the disk for one app |
| `GET /apps/:id/traffic?range=1h\|24h\|7d\|30d&since=` *(view)* | visits, by `internal/traffic` → `{stepSeconds, points: [Visits], total: Visits, versions: [Visits + {deployment}], paths: [Visits + {path}], aside}`; `aside` is the name of the server to which visitors go without passing the panel, who are not counted, or `""`; `Visits`: `{at, requests, refused (400–499), failed (500 and more), bytes, p50, p95, p99}`, the last three in milliseconds. `versions` holds the visits of versions while two of them ran side by side, `since` (ms) counts only those from then on. A request the live version had to answer because the one on trial did not counts as failed for the latter. `paths` holds the slowest pages of the last hours. No addresses of visitors are kept |
| `GET /events` | live for the whole panel: `status` `{appId, state, deployment}`, only visible apps; `state: "deleted"` when one is gone |
| `GET /apps/:id/domains`, `POST` *(manage)* `{host, path?, strip?, https?, service?, port?, via?, replace?}`, `DELETE /apps/:id/domains/:domainId` *(manage)* | `via: "record"` makes the DNS record at the company that looks after the domain, `"tunnel"` leads the name through the permanent tunnel, which only domains at Cloudflare can have (409 `no_tunnel`); 400 `domain_not_connected`, 403 `no_domains` and `domain_not_shared` when the domain is not there for this person; `replace` allows what the name leads to now to be overwritten (409 `record_exists` without it), which only people with *settings.manage* may: others get 403 `record_not_yours`. `service` and `port` choose the part of a compose app. Any name under which the panel itself is opened answers 409 `domain_taken`. A host such as `*.example.com` stands for every name with one more part, for example one per customer; a name that an app has of its own wins, and the names of the panel are never covered. With https its domain has to be at a connected account, 409 `star_needs_dns` otherwise. Visitors of such a name always arrive at the panel's machine, also when the app runs on another one. With `path` (or `host` as `shop.example.com/api`) only what lies below that path of a name leads here; the longest path wins, and with `strip` the app does not see it but gets it as `X-Forwarded-Prefix`. The name has to belong to an app the person may manage already, whose certificate counts for the path too. Who may open the path is decided by the guard of the app it leads to, not by that of the name. 400 `bad_path`, 409 `path_without_name`, `path_taken`, `path_elsewhere` (both apps have to run on the same machine when visitors go there directly), `too_many_paths`, 403 `name_of_another`. `GET` tells in `paths` what leads away from the names of this app: `[{id, host, path, appId, appName}]`, the last two empty for an app the person may not see |
| `GET /apps/:id/ports` *(view)* | ports of the panel's machine that lead to the app, for programs that do not speak HTTP → `{items: [Port], addresses: [string], database: bool, mayOpen: bool}`; `Port`: `{id, appId, port, proto: "tcp"\|"udp", service, inside, from: [cidr], createdBy, createdAt, open: bool, problem: Text, who: Text}`. `inside` 0 is the app's own port. `from` is empty for people without *manage*, `who` then says that only certain addresses may use it. `open` says that Gocker listens and the app runs, not whether a firewall outside lets people through |
| `POST /apps/:id/ports` *(manage and network.manage)* *confirm* | `{port, proto?, inside?, service?, from?}` → `{item: Port}`. Without `from` everybody can use it. A port of a container other than its own, or UDP, is there after the next deployment; `problem` says so. 400 `bad_port`, `bad_proto`, `bad_address`, `everybody`, `no_such_service`; 409 `port_taken`, `port_not_free`, `too_many_ports` (20 per app), `udp_elsewhere`, `udp_compose`, `port_without_container` |
| `DELETE /apps/:id/ports/:portId` *(manage)* | closes it and ends every connection through it |
| `POST /apps/:id/domains/ip` *(manage)* | `{address?}` gives the app a name that holds an IP address, e.g. `blog.203-0-113-7.sslip.io` → `{item, url}`; from then on a domain like others. Without `address` the public IPv4 address of the machine is used; 400 `address_unknown` when Gocker cannot see one, `bad_address` |
| `POST /apps/:id/domains/:domainId/check` *(use)* | → `{ok: bool, message: Text, found: [string], expected: [string]}` looks the name up in DNS and tries for a certificate again soon |
| `GET /apps/:id/guard`, `PATCH` *(manage)* | who may open the app → `{item: {password: bool, people: [string], from: [string], both: bool, blocked: [string], open: [string], perMinute, address, server, user, company, world: bool, back: [url]}}`. `PATCH` takes the same fields, with `password` as text (6 to 72 bytes, `""` takes it away); what is not sent stays. `from` alone: only these addresses or networks. With a password they need none, or also need it when `both` is true. `people` asks for an account at the sign-in provider instead of a password: `ada@example.com`, `@example.com`, the name of a group, or `*` for everybody there (not when `world` says that anybody can have an account; there `@example.com` only works with Google, for the accounts a company gave out); choosing one of the two takes the other away. `company` is the name of the provider and `back` holds the redirect URIs it has to allow for this app. The app gets `X-Forwarded-User` and `X-Forwarded-Email`. `blocked` never get in, `open` pages (`/health`, `/hooks/*`) need nothing, `perMinute` is the limit for one visitor (0 or 10 to 100000). `address` is the address the question came from, empty on the machine itself; `server` is set when visitors come directly to another server: there `perMinute` is stored but does not work and the browser also asks for the name `user`. 400 `bad_password`, `bad_person`, `one_of_two`, `bad_address`, `everybody`, `bad_page`, `everything`, `bad_limit`, `too_many`; 409 `no_provider`, and `visitors_elsewhere` on a server that visitors reach directly |
| `GET /apps/:id/notice`, `PATCH` *(manage)* | the maintenance page → `{item: {on: bool, title, text, from: [string], address, server}}`. `PATCH` takes `on`, `title` (up to 100 characters), `text` (up to 1000, plain text with line breaks) and `from`; what is not sent stays. While `on` is true, visitors get the page with status 503 and the app keeps running; those from the addresses in `from` still reach it. Empty texts mean the ready-made ones. What is written also takes the place of the ready-made page of an app that is stopped or does not answer. 400 `too_long`, `bad_text`, `bad_address`, `everybody`, `too_many` |
| `GET /apps/:id/release`, `PATCH` *(manage)* | who lets new versions go live, and when none does → `{item: {approval, days: [0–6], from, to, first, last, until, clock}}`. `approval`: `""` nobody has to agree; `"one"` somebody with *manage*, and what they publish themselves does not wait; `"two"` somebody with *manage* who did not ask for the version; a version from a push was asked for by nobody Gocker knows. Leaving `"two"` needs the right over the whole panel (403 `needs_admin`) and *confirm*. `days` (0 = Sunday) with `from` and `to` as `"18:00"` are times of every week in which nothing goes live; without times the whole day, and an end before the start means the next day. `first` and `last` as `"2026-12-24"` are such days once, both included. Everything is on the clock of the panel's machine, shown in `clock`; `until` is the end of such a time that is running, else 0. What is not sent stays |
| `GET /apps/:id/connect` *(manage, not for read-only keys)* | the way to the port of an app for a program elsewhere, as `gocker connect` uses it. Without `Upgrade: websocket` it only tells whether it would work → `{port}`. With it, a WebSocket whose binary messages are the bytes of one TCP connection, in both directions; it ends when either side hangs up, or within 25 seconds after the person has lost the right. An empty message carries nothing, it only keeps the connection awake. Of an app made of several containers it reaches the main service. 409 `no_port`, `not_running`, `too_many_connections` (48 per person, 200 in all) |
| `POST /apps/:id/share` *(manage)* | asks for a temporary address on `trycloudflare.com` → `{share: Share}` at once; `GET /apps/:id` and `status` in `GET /events` tell how it goes on. Asking again keeps an address that is open and starts over after `failed`. 409 `not_web`, `not_deployed`, `too_many_shares` (at most 10) |
| `DELETE /apps/:id/share` *(manage)* | closes it → `{}`. It also ends with the app, with its web page and when Gocker stops |
| `GET /catalog` | → `{items: [Template]}`, first those saved here, then the owner's list, then those that come with Gocker. Template: `{id, from, name, category: "app"\|"database", description: Text, icon, web: bool, memoryMb, fields: [{key, label: Text, help: Text, secret: bool, generated: bool, default, lines: bool}]}`; `lines`: the value may have several lines; `from` is `""` (comes with Gocker), `"own"` or `"list"`. An app from a saved one has the `templateId` of the app that comes with Gocker when that one goes back to it; any other from a saved one or a list gets `source` `"image"` or `"compose"`. One of several containers becomes a compose app: `POST /apps` then refuses `memoryMb`, `cpuMilli` (400 `in_compose_file`) and `volumes` (400 `own_storage`), and answers 503 `needs_docker` where the machine uses Podman |
| `POST /catalog` *(settings.manage, and manage on the app)* | saves an app as a ready-made one: `{appId, name, description?, ask?: [key], make?: [key]}` → `{item: Template}`. `ask` names variables that people fill in for every new app, `make` those that get a new random value; all others stay as they are. Secret and shared ones are never copied: they are asked for unless they are in `make`. Data, domains and rules do not come along. 409 `not_a_recipe` for an app made of code, `recipe_trusted` when it may use the machine itself, `recipe_files` when it has config files of its own |
| `DELETE /catalog/:id` *(settings.manage)* | removes one that was saved here → `{}`; apps made from it stay |
| `GET /catalog/list` *(settings.manage)*, `PUT /catalog/list` *(owner)* *confirm*, `POST /catalog/list/read` *(settings.manage)* | the [list of ready-made apps](guide/first-app.md#a-list-of-your-own) → `{url, readAt, triedAt, problem: Text or null, problems: [Text]}`. PUT `{url}` reads it at once and changes nothing when that fails (400 `bad_url`, `list_unreachable`, `list_too_long`, `bad_list`); `""` removes the list and its apps. `problem` is why the last reading failed, and the apps from before stay then; `problems` names single apps that were left out. `read` reads it now. Otherwise that happens with `GET /catalog`, at most once an hour. An API key needs all rights to choose the address |
| `GET /builds`, `PUT /builds` *(servers.manage)* | `{on}`: the machine that makes versions out of code: `""` where each app runs, `"panel"` this machine, or the id of a server. The finished version is copied to the machine of the app. An app whose machine has another kind of processor, and one of several containers, is made where it runs. A chosen server that was removed counts as `""` |
| `GET /address` *(apps.create)*, `PUT /address` *(settings.manage)* | `{host, via, zones: [string], tunnels: [string]}` (`tunnels`: those of the connected domains that the permanent tunnel can serve): with the host `apps.example.com` every new app with a web page, and every copy, gets the domain `<slug>.apps.example.com`; `""` = none. PUT `{host, via?, existing?}` → `{host, via, added: [string], check?}`. `via` is `"record"` or `"tunnel"` as for a domain, one record per app; `""` relies on a record for `*.apps.example.com` made by hand, and `check` tells whether it leads here. `existing` also names the apps that have no domain yet; `added` lists them, and `left` names the apps that got none because visitors go straight to their server while the record made by hand leads to this machine. The tunnel wants the domain itself, 400 `tunnel_one_level`; a name outside the connected domains answers 400 `domain_not_connected`. When Gocker makes the DNS records all these names share one certificate |
| `GET /proxy` *(settings.manage)*, `PUT /proxy` *(settings.manage)* | `{http, https, httpProblem: Text, httpsProblem: Text, email, publicIps: [string], certificates: [{host, expiresAt, error, nextTry, own}]}`; `nextTry` says when Gocker asks for a certificate that failed again, 0 while nothing is wrong or a try is due; `own`: people brought the certificate along; the problems say why a port could not be opened and are empty when all is well; PUT `{email}` |
| `GET /certificates` *(settings.manage)* | certificates people brought along, by `internal/certs` → `{items: [{id, names: [string], issuer, startsAt, endsAt, createdAt, problem: Text, note: Text}], authority: {url, keyId, root}}`; `url` is `""` for Let's Encrypt. Keys are never returned |
| `POST /certificates` *(settings.manage)* *confirm* | `{certificate, key}` as PEM text, the chain in any order; the key may also stand in `certificate` → `{item}`. It is used at once for every name in it and takes the place of one with exactly the same names. 400 `bad_certificate`, `bad_key`, `key_locked` (protected with a password), `key_mismatch`, `no_names`, `certificate_ended`, `certificate_early`; 409 `too_many_certificates` (200) |
| `DELETE /certificates/:id` *(settings.manage)* *confirm* | → `{}`; Gocker then gets one by itself for these names |
| `PUT /certificates/authority` *(settings.manage)* *confirm* | `{url, keyId, key, root}` → `{authority}`: who gives out all other certificates, by its ACME directory (RFC 8555); `url: ""` goes back to Let's Encrypt. `keyId` and `key` are for External Account Binding, `key: null` keeps the one from before for the same address and ID. `root` is a certificate as PEM that the address of the authority is checked with, too. It signs up there before anything is kept: 503 `account_key_needed`, `account_key_refused`, `authority_not_trusted`, `authority_unreachable`, `not_an_authority`, `authority_refused`; 400 `bad_address`, `missing_key`, `missing_key_id`, `bad_account_key`, `bad_certificate` |
| `GET /redirects` *(settings.manage)*, `POST`, `DELETE /redirects/:id` | names that only lead somewhere else: `{host, target, https?, keepPath?, permanent?}`, all three true when left out; at most 200. Items also have `problem: Text` of the certificate |

### Projects

A project keeps apps together that belong together, each of its environments (Live, Test, …) with its own variables. An app gets, from strong to weak: its own variables, those of its environment, those of the project, those of its `gocker.yaml`. Projects order things and carry rights; they do not separate networks.

| Route | Body → answer |
|---|---|
| `GET /projects` | → `{items: [{id, name, createdAt, level, environments: [{id, projectId, name, level, used: n, apps: [{id, name, level}]}]}]}`: projects with rights on them, and those that hold an app the caller may see. `used` counts all apps, `apps` lists the visible ones |
| `POST /projects` *(settings.manage)* | `{name, environments: [name]}` → `{item}`; at most 200 projects with 1 to 10 environments. 400 `bad_name`, `too_many_environments`; 409 `name_taken`, `too_many_projects` |
| `PATCH /projects/:id`, `PATCH /environments/:id` *(manage on it)* | `{name}` |
| `POST /projects/:id/environments` *(manage on the project)* | `{name}` |
| `DELETE /projects/:id`, `DELETE /environments/:id` *(manage on the project)* | 409 `in_use` while apps are in it, `last_environment` |
| `GET /projects/:id/env`, `GET /environments/:id/env` *(manage on it)* | → `{items: [EnvVar]}`, for an environment also `given`, those of its project; secret values are `""` |
| `PUT` on both *(manage on it)* | `{items: [EnvVar]}`, `null` keeps a secret; at most 100 → `{apps: [{id, name, level}]}`, the apps that run and have to be published again to get the new values. Needs *host.run* too when an app with `driver: "process"` is in it, and so does moving such an app |

## Private images — `internal/registry`

All *(settings.manage)*. `GET /registries` → `{items: [{id, host, username, createdAt}]}`; `PUT /registries` *confirm* `{host, username, password}` tries the sign-in and keeps it, one per address; `DELETE /registries/:id` *confirm*. A password is never returned and only sent to its own registry. A sign-in is for the whole panel: everybody who may create apps, or change the code or the image of one, can use every image it opens. Use a token that may only read what is needed.

## Cloudflare — `internal/cloudflare`

All *(settings.manage)*.

| Route | Body → answer |
|---|---|
| `GET /cloudflare` | → `{connected: bool, zones: [{name, account, tunnel: "off"\|"connecting"\|"open"\|"failed", problem: Text}], everyone: bool, panel: {name, address, on, secure}, problem?: Text}` |
| `PUT /cloudflare` *confirm* | `{token}`, made at Cloudflare with Zone:Read, DNS:Edit and Cloudflare Tunnel:Edit; checked before it is kept. 400 `no_zones` |
| `DELETE /cloudflare` *confirm* | forgets it and closes the tunnel; DNS records stay |
| `PUT /cloudflare/everyone` | `{on}`: whoever manages an app may use these domains |
| `PUT /cloudflare/panel` *(`*`)* *confirm* | `{on, replace}`: the panel's private name leads to its private address, with a real certificate |

## Terminal — `internal/terminal`

| Route | Body → answer |
|---|---|
| `GET /terminal` *(`*`)*, `PUT` *(`*`)* *confirm* | `{machine: bool, user, everything: bool}`: may the command line of this machine be opened, and whose it is. Off until somebody turns it on |
| `POST /terminal/tickets` *confirm* | `{appId}` with *manage* on the app, `{appId, service}` for a part of a compose app, `{server}` for another machine or `{}` for this one (both `*`) → `{ticket}`, good once and for a moment |
| `GET /terminal/ws` | WebSocket. The first message is `{ticket, rows, cols}` as text; then binary messages are what is typed and shown, a text message `{rows, cols}` is a new size. Before it closes, the server sends `{end, code}`. Ends after 30 minutes without anything happening, and when the person's rights change. What is shown first is a greeting of the panel with a short summary of the machine or the app, except on a Windows machine |

## Logs elsewhere — `internal/drain`

All *(settings.manage)*. Every new line of an app's log goes to a service; secret values are replaced first.

| Route | Body → answer |
|---|---|
| `GET /log-targets` | → `{items: [{id, name, kind, address, apps: [id], audit: bool, enabled, createdAt, hasSecret, unseen: bool, state: {sentAt, sent, lost, failing, error}\|null}], all: bool}`; no `apps` = all of them. `all`: you see every app, so you may send the logs of all. `unseen`: it gets logs of apps you may not see; their IDs are left out |
| `POST /log-targets`, `PUT /log-targets/:id` *confirm* | `{name, kind: "loki"\|"http"\|"syslog", address, secret?, apps, audit, enabled}` → `{id}`; a changed address or kind needs the secret again. `audit` also sends the activity list and needs *audit.view*. You can only send logs of apps you see: 403 `needs_all_apps` for all apps without *view* on every app, or when you change or turn on a place that gets logs of others. Such a place you can only pause (`enabled: false` with the same `kind` and `address`; the rest stays) or delete |
| `DELETE /log-targets/:id` *confirm* | lines are no longer sent; what arrived there stays |
| `POST /log-targets/:id/test` | sends one line now; 502 `not_delivered` with what the other side said |

Lines of apps wait in memory, at most 5,000 per place. Entries of the activity list wait in the database: each one is sent, in order, until the place takes it. Only an entry that is refused alone, while the place takes one behind it, is left out and counted in `lost`. The entries come as app `gocker`, service `audit`, and the line is JSON: `{id, who, ip, action, targetKind, targetId, detail}`. A place that takes nothing for half an hour is reported through the channels.

## Monitoring — `internal/metrics`, `internal/alerts`

| Route | Body → answer |
|---|---|
| `GET /system` *(monitoring.view)* | → `{hostname, os, platform, arch, cpuModel, cores, memoryTotal, diskTotal, diskPath, fullUsed, fullTotal, uptimeSeconds, gockerMemory, gockerCpu, now: Sample}`; `fullUsed` and `fullTotal` are about the fullest disk, which is another one when Docker has its own |
| `GET /metrics?range=1h\|24h\|7d\|30d&app=<id>` *(monitoring.view; with `app`: view on it)* | → `{stepSeconds, memoryTotal, diskTotal, points: [Sample]}`; with `app`, `memoryTotal` and `diskTotal` are 0 for people without *monitoring.view* |
| `GET /metrics/apps` | → `{items: [{appId, name, cpuPercent, memoryBytes, memoryLimit, netRx, netTx, diskRead, diskWrite, noTraffic: bool}]}` only visible apps; `netRx` to `diskWrite` are bytes per second since the look before, `noTraffic` = nobody counts them, because the app runs without a container |
| `GET /metrics/prometheus` *(monitoring.view)* | the text format of Prometheus, for other monitoring programs: `gocker_machine_*`, `gocker_self_*`, `gocker_app_*` (label `app` is the slug; only visible apps) and, with *alerts.manage*, `gocker_check_*`. Counters begin again when Gocker does. What was not measured is missing |
| `GET /metrics/stream` *(monitoring.view)* | live: `sample` `Sample` every 2 seconds, sampled only while somebody watches |
| `GET /alerts` *(monitoring.view)* | → `{rules: [{id, metric, threshold, forSeconds, appId, enabled, firing: bool, value, servers: [{id, name, firing: bool, value}]}], history: [{ruleId, metric, appId, server, value, startedAt, resolvedAt}]}`. A rule without `appId` watches every machine of the panel for itself: `firing` and `value` are about the panel's, `servers` about the others. `value` is `null` when it was not measured. `server` is a name, `""` for the panel's machine |
| `POST /alerts`, `PUT /alerts/:id`, `DELETE /alerts/:id` *(alerts.manage)* | `{metric: "cpu"\|"memory"\|"disk"\|"load"\|"errors"\|"slow", threshold, forSeconds, appId?, enabled}`; percent, `load` per core, `slow` in milliseconds (95 of 100 answers). `disk` and `load` are only about machines, `errors` (500 and more) and `slow` only about one app. 400 `visitors_elsewhere` for the last two when all visitors go straight to a server, where nobody counts them |

`Sample`: `{at, cpu (0-100 of the whole machine), memUsed, diskUsed, netRx, netTx, diskRead, diskWrite (bytes per second), load1}`; for apps `cpu` is 100 per core and `diskUsed`, `load1` are 0. `diskRead` and `diskWrite` count whole disks, and stay 0 where the system or the engine does not count them. `load1` is 0 on Windows.

## Checks of addresses — `internal/uptime`

All *(alerts.manage)*. Gocker opens an address regularly and tells people through the channels when it stops answering, answers wrongly or its certificate ends soon. A site of this panel that asks for a password or shows its maintenance page counts as reachable. When an address in the internet does not answer, Gocker knocks at 1.1.1.1, 8.8.8.8 and 9.9.9.9 (a connection, no data). When those are silent too, it is the panel's own line: the look counts neither way, and one message follows when the line is back. That is only done where at least one of the three was seen to answer.

| Route | Body → answer |
|---|---|
| `GET /checks` | → `{items: [{id, name, url, method, every, timeout, expect, keyword, fails, enabled, status, since, failed, error, lastAt, lastMs, certUntil, createdAt, up}]}`; `up` is percent of the last 24 hours, -1 without any |
| `POST /checks`, `PUT /checks/:id`, `DELETE /checks/:id` | `{name, url, method: "GET"\|"HEAD", every: 30–3600 seconds, timeout: 1–30, expect: 0 or 200–599, keyword, fails: 1–10, enabled}`; `expect: 0` accepts everything that is not an error |
| `POST /checks/:id/run` | looks now → `{ok: bool, error, ms}` |
| `GET /checks/:id/history?range=1h\|24h\|7d\|30d` | → `{stepSeconds, points: [{at, total, bad, ms}], up, incidents: [{id, startedAt, endedAt, error}]}` |
| `GET /heartbeat` | the sign of life for a monitoring service elsewhere → `{host, lastAt, problem}`; `host` is `""` while it is off. The rest of the address is kept sealed and never returned |
| `PUT /heartbeat` | `{url}`, `""` = off → the same, after trying it once. From then on Gocker opens the address every 5 minutes, but only while the database can be written and the web server for the apps listens |
| `GET /status-page`, `PUT` *(alerts.manage and settings.manage)* | the public status page, off at first → `{item: {on, host, title, message, messageAt, items: [{id, name}]}, url, problem: Text}`. `items` are checks in the order of the page, at most 50, each with the name visitors read. `url` is `""` while the page has no https yet, and `problem` may say why; it begins with `http:` when https is switched off. PUT takes `{on, host, title, message, items}` and answers with `dns: {ok, message: Text}` as well while the page is on. 409 `domain_taken` for a name that an app, a redirect or the panel uses, 400 `no_items`, `no_check`, `bad_item_name` |

The page itself is `GET /` under `host`, through the web server for the apps. It shows the names, the state, how many looks of the last 90 days worked, the outages in that time (at most the 50 newest) and the message; no address, no reason of an outage, no script and no file from elsewhere. It is made at most every 30 seconds, and only while somebody opens it. Addresses that are shut out of the apps do not see it either.

## Security check — `internal/security`

| Route | Body → answer |
|---|---|
| `GET /security` *(security.view)* | → `{score: 0-100, checkedAt, items: [Check], servers: [{id, name, checkedAt, why: Text}]}`. What was found is kept for 10 minutes, for other servers for an hour. A server with `checkedAt` 0 was not checked, `why` says why not, and it does not count in `score` |
| `POST /security/run` *(security.view)* | runs again → the same |
| `POST /security/:id/ignore`, `DELETE` *(settings.manage)* | → `{}` |

`Check`: `{id, group: "panel"|"machine"|"network"|"apps" or the ID of a server, status: "ok"|"warn"|"bad"|"unknown"|"ignored", title: Text, why: Text, fix: Text, commands: [{label: Text, command}], link}`. Gocker never changes the machine itself; it shows the command to copy. `link` is a panel path. On other servers Gocker looks at sign-in over SSH, open ports, updates and the keys a cloud company hands out there; the `id` ends with `@` and the ID of the server.

## Mail and notifications — `internal/mail`, `internal/notify`

| Route | Body → answer |
|---|---|
| `GET /mail/settings` *(mail.manage)*, `PUT` *(`*`)* *confirm* | whoever chooses the mail server also receives every password link, so only owners and admins may change it.  `{host, port, security: "starttls"\|"tls"\|"none", username, password, fromName, fromAddress}`; the password is never returned: `hasPassword: bool`, and `null` keeps it |
| `GET /mail/presets` *(mail.manage)* | → `{items: [{id, name, host, port, security, help: Text, url}]}` |
| `POST /mail/test` *(mail.manage)* | `{to}` → `{ok, message: Text, detail}`; sends at once; 429 after 20 per person and hour |
| `GET /mail/outbox?status=&limit=50` *(mail.manage)* | → `{items: [{id, to, subject, status: "queued"\|"sent"\|"failed", attempts, nextAt, lastError, createdAt, sentAt}], counts: {queued, sent, failed}}`; `subject` is a general sentence for roles without *view* on all apps |
| `POST /mail/outbox/:id/retry`, `DELETE /mail/outbox/:id` *(mail.manage)* | |
| `GET /mail/dns?domain=&selector=` *(mail.manage)* | `selector` is optional, for the DKIM key (400 `bad_selector`) → `{items: [{id: "mx"\|"spf"\|"dkim"\|"dmarc", status: "ok"\|"warn"\|"bad"\|"unknown", found: [string], title: Text, explain: Text, suggestion: {type, name, value}\|null}]}` |
| `GET /channels` *(alerts.manage)* | → `{items: [{id, kind: "mail"\|"webhook"\|"slack"\|"discord"\|"telegram"\|"teams"\|"mattermost"\|"ntfy"\|"gotify"\|"pushover"\|"pagerduty", name, target, inside, events, enabled, lastError}], events: [{id, name: Text}]}`; `target` is masked; `lastError` of a mail channel also reports problems of the outbox. Messages name every app, also apps this role cannot see, so give *alerts.manage* only to people who may know all apps |
| `POST /channels`, `PUT /channels/:id`, `DELETE /channels/:id` *(alerts.manage)* | `{kind, name, config: {to?, url?, secret?, botToken?, chatId?, token?, user?, inside?}, events, enabled}`; what is left out of `config` stays, but a new `url` needs its `token` again. `url` of ntfy ends with the topic; of PagerDuty it is empty or `https://events.eu.pagerduty.com`. `inside: true` lets `webhook`, `mattermost`, `ntfy` and `gotify` reach private addresses, there also over http: only for owners, not with a normal key, and only they change such a channel (403 `owner_only`). `secret` (webhook, 16 to 200 characters) is never returned. 403 `needs_all_apps` when an event other than `security.signin` is chosen without *view* on all apps |
| `POST /channels/:id/test` *(alerts.manage)* | → `{ok, message: Text}`; one per channel in 10 seconds (429) |
| `GET /messages?limit=50` *(alerts.manage)* | the last messages, also those no channel wanted, at most 500 → `{items: [{id, event, severity: "info"\|"warning"\|"critical", title, message, appId, link, at, channels, waits: [name], lost: [name]}]}`; `channels` is how many wanted it, `waits` names those that did not get it yet, `lost` those that never will. `link` is a panel path. Without *view* on all apps only `security.signin` and `panel.update` |

A webhook channel sends `{id, event, severity, title, message, appId, link, at, panel}`. `X-Gocker-Signature: sha256=<hex>` is the HMAC-SHA256 of the exact body with the channel's secret. `id` and `at` are the same in every attempt, so ignore an `id` you have already seen. A message that does not arrive is tried again for 24 hours, so it can come that long after `at`; answers from 400 to 499, except 408 and 429, end that after a minute.

## Scheduled tasks — `internal/tasks`

All need *manage* on the app. The commands run with `/bin/sh -c` inside its running container; apps with `driver: "process"` have none (409 `no_container`). Times are those of the machine's clock. A task that was due while Gocker or the machine was off starts when that is less than ten minutes ago; right after a start it waits up to five minutes for its app to come up. What was missed for longer is listed as one run with `status: "skipped"` at the time it was due. A run is left out while the one before it still runs.

| Route | Body → answer |
|---|---|
| `GET /apps/:id/tasks` | → `{items: [Task], possible: bool, time: "15:04 MST"}`; Task: `{id, name, command, service, schedule, timeout, enabled, createdAt, nextAt, last: Run\|null}` |
| `POST /apps/:id/tasks`, `PUT /apps/:id/tasks/:task` | `{name?, command, service?, schedule, timeout?: seconds, enabled?}` → `{item: Task}`; `service` chooses one in an app of several containers, `""` is the one that answers the visitors (400 `no_part` when there is none, `no_such_service`); `schedule` has the five fields of cron, or `@hourly`, `@daily`, `@weekly`, `@monthly`, `@yearly`. 400 `bad_schedule`, `never`; 409 `too_many_tasks` (50 per app) |
| `DELETE /apps/:id/tasks/:task` | also ends a run that is under way |
| `POST /apps/:id/tasks/:task/run`, `…/stop` | `run` answers `{run: id}` at once; 409 `task_running` |
| `GET /apps/:id/tasks/:task/runs` | → `{item: Task, runs: [Run]}`, the newest 30; Run: `{id, status: "running"\|"ok"\|"failed"\|"timeout"\|"stopped"\|"skipped"\|"interrupted", byHand, code, problem: Text, startedAt, endedAt}` |
| `GET /apps/:id/tasks/:task/runs/:run` | → `{run: Run, output}`; the last 64 KB, without the app's secrets |

## New versions — `internal/update`

Everything here needs every right (`*`).

| Route | Body → answer |
|---|---|
| `GET /update` | → `{version, auto: bool, possible: bool, why: Text, checkedAt, problem: Text, newer: bool, latest: {version, publishedAt, notes, page} \| null, step, part: 0–1, failed: Text, busy: Text, last: {from, to, ok} \| null}`. `why` says why this Gocker cannot replace itself, `busy` what an update by itself waits for: an app on its way, a command somebody runs in an app, a backup, a scheduled task, an open temporary address, a terminal. `step` is `""`, `"download"`, `"save"` or `"restart"` |
| `PUT /update` *confirm* | `{auto: bool}`: install new versions without asking → the same answer |
| `POST /update/check` | asks GitHub → the same answer |
| `POST /update/install` *confirm* | begins; then the panel stops and comes back. 409 `update_read_only`, `update_container`, `update_running`, `update_nothing` |

The download is checked and tried before anything changes, and the data is copied. When the new version does not come up, the old one returns with its data.

## Starting with the computer — `internal/startup`

All *(`*`)*. A panel that a service of the system runs can start with the machine or not; one that somebody opened in a terminal becomes such a service first.

| | |
|---|---|
| `GET /startup` | → `{system, possible: bool, why: Text, command, start, service: bool, on: bool, signIn: bool, linger, program, data, ask: bool, busy: Text, problem: Text, settling: bool}`. `why` says why the panel cannot change it here and `command` what to type instead. `start` opens it by hand when it did not start with the machine. `service`: the system runs this panel. `signIn`: it opens when its owner signs in, not before; `linger` is the command that changes that on Linux. `program` and `data` are where those go when they lie in a folder that does not last. `ask`: nobody has decided yet. `problem`: why the last move into the background did not work |
| `PUT /startup` *confirm* | `{on: bool}` → the same answer. With `settling` the panel ends right after it, moves into the background and answers again in a few seconds under the same address; when it cannot, it goes on in the terminal as before and `problem` says why. Off changes nothing about the panel that runs now. 409 `startup_impossible` |

## Files of an app — `internal/files`

Both need *manage* on the app and *confirm*, and a running container (409 `no_container`, `not_running`). In an app of several containers `&service=` chooses one, left out it is the one that answers the visitors; one that may use the machine itself also needs *host.run*.

| Route | Body → answer |
|---|---|
| `GET /apps/:id/files?path=/` | → `{path, items: [{name, kind: "folder"\|"file"\|"link"\|"other", size, changedAt}], more: bool, kept: [path]}`; at most 2000 entries, `kept` are the folders that outlive a version. 400 `not_a_folder`; 409 `no_shell` when the image has no programs for it |
| `POST /apps/:id/files/content?path=&name=&conflict=` | adds one file, the request's body, to the folder `path` → `{path, kept: bool}`; `kept: false` = gone with the next version. `Content-Length` is needed (411 `no_length`). 409 `exists` unless `conflict=replace`, `not_a_file` (a folder or link has this name), `linked_folder` (the folder is a link: use where it leads), `no_space`, `read_only`, `has_copies` (the app runs several times), `no_shell`; 400 `upload_broken`. Nothing changes unless the whole file arrived |
| `POST /apps/:id/files/folders?path=` | `{name}` → `{path, kept}`; the same errors |
| `DELETE /apps/:id/files?path=` | deletes a file, or a folder with everything in it; of a link only the link. 409 `storage_folder` for storage itself and what holds it, `system_folder` for the container's own |
| `GET /apps/:id/files/content?path=` | the file, or a folder as `.tar`; links are followed. 400 `no_file`, `not_a_file` |

## Files of the machines — `internal/files`, `internal/sftp`

All *(`*`)*, and only for somebody who is signed in: tokens get 403 `token_not_allowed`. `place` is the id of a server, or empty for this machine. Paths are whole and written with `/`, on Windows too (`/C:/Users`). The files of this machine are off until somebody turns them on (409 `files_off`); the panel's data folder stays closed (409 `panel_folder`). Servers are reached over SFTP, with the panel's key (503 `server_no_files` when their SSH does not offer it).

Nothing is deleted for good: what is deleted or replaced goes to `.gocker-trash` in the home folder of the account on that machine.

| Route | Body → answer |
|---|---|
| `GET /files/machine`, `PUT` *confirm* | `{machine: bool, user, everything: bool}`: may the files of this machine be opened, and as whom |
| `GET /files?place=&path=` | → `{path, home, trash, items: [{name, kind, size, changedAt}], more: bool}`; at most 5000 entries. No path is the home folder, `~trash` the trash. 400 `not_a_folder` |
| `GET /files/content?place=&path=` *confirm* | one file as it is; a folder, or several `path`, as `.zip` without links |
| `POST /files/content?place=&dir=&name=&conflict=` *confirm* | the file as the request's body; `name` may have folders in it → `{path, skipped: bool}`. 409 `exists` |
| `POST /files/folders` *confirm* | `{place, path, name}` → `{path}` |
| `POST /files/rename` *confirm* | `{place, path, name}` |
| `POST /files/trash` *confirm* | `{place, paths}` → `{count}`. 409 `kept` for the folders at the top of a system and the home folder, `no_trash` when it is on another disk |
| `DELETE /files/trash?place=` *confirm* | Deletes for good what is in the trash of one machine → `{}` |
| `GET /files/transfers` | → `{items: [{id, from, to, names, count, dir, move, state: "running"\|"done"\|"failed"\|"canceled", error: Text, files, filesDone, bytes, bytesDone, left, skipped, startedAt, finishedAt}]}`; `left` are devices and the like, which cannot be copied |
| `POST /files/transfers` *confirm* | `{from, paths, to, dir, move, conflict}` → `{id}`, or `{taken: [name]}` when names are there already and `conflict` is empty. At most four at once. It ends when the person who began it signs out or loses the right |
| `DELETE /files/transfers/:id` | stops it, or takes it off the list when it is over |

`conflict` is `replace`, `both` (the new one gets a number) or `skip`. Something arrives under the name `.gocker-part-…` and gets its own when all of it is there. A move takes the original away only after that.

## AI assistants — `internal/mcp`

`POST /mcp` speaks the Model Context Protocol (JSON-RPC 2.0, one message per request, no sessions) and needs an API token: `Authorization: Bearer gkr_…`. Every tool is a request to the routes in this document with that token, so a read-only token can only look. The passwords of databases and the values of secret variables are never returned, and no tool of its own deletes an app. `panel_request` sends any other request of this document and `panel_guide` returns parts of this document; what needs *confirm* works only with a token with full rights. Assistants that start a program instead use `gocker mcp`, which passes the messages on with the sign-in of `gocker login`.

## Private access — `internal/tunnel`

| Route | Body → answer |
|---|---|
| `GET /access` *(network.manage)* | → `{mode: "local"\|"tunnel"\|"public", allow: [cidr], hosts: [string], panelHost, listen: string, yourIp, publicIps: [string], problem: Text}`; `problem` is empty when all is well |
| `PUT /access` *(network.manage)* *confirm* | `{mode, allow, hosts, panelHost}`. Changing `mode`, `hosts` or `panelHost` needs `*` (403 otherwise), because the links in invitation and password mails point there; `allow` alone needs only *network.manage*. Answers like GET. More refusals: 400 `panel_host_required`, `bad_allow` (public ranges wider than /16 or /32 for IPv6, more than 64), 409 `two_factor_required`, `name_in_use` (the domain of an app). Refused with 409 `would_lock_you_out` when the caller's own address would no longer be let in, when the panel would not listen where the caller comes from, or when a remote caller changes the public name without another way in; `public` needs `panelHost` and 2FA on the caller's account |
| `GET /tunnel` *(network.manage)* | before the setup `enabled` is false and `endpoint`, `port` and `network` are suggestions; `steps` holds only what is still missing → `{enabled, serverAddress, network, endpoint, port, publicKey, status: {installed: bool, running: bool, message: Text}, peers: [{id, name, address, servers: bool, createdAt, lastHandshake}], steps: [Step], servers: bool}`; `lastHandshake` is 0 when never or not known; `servers` says of a device that it may use the doors, and of the tunnel that they are switched on |
| `POST /tunnel` *(network.manage)* *confirm* | `{endpoint, port?, network?}` prepares the server side → same as GET. Without `network` the first free one of 10.77.0.0/24 to 10.99.0.0/24 is taken; 409 `network_has_devices` when it would change while devices exist. The first setup and every change of `endpoint` or `network` need `*` (403 otherwise). 400 `port_in_use`. After a change of `endpoint` or `port`, `steps` also says what to do on existing devices |
| `GET /tunnel/server-config?os=` *(network.manage)* *confirm* | → `{config, path, steps: [Step]}` |
| `POST /tunnel/peers` *(network.manage)* *confirm* | `{name, os: "macos"\|"windows"\|"linux"\|"freebsd"\|"ios"\|"android", servers?: bool}` (`servers` needs `*` and a person, not a key: 403 otherwise) → `{item, config, qr, fileName, steps: [Step]}`; the config holds the device's private key and is shown once |
| `DELETE /tunnel/peers/:id` *(network.manage)* | → `{steps: [Step]}` |
| `PATCH /tunnel/peers/:id` (`*`) *person* | `{servers}` → `{item, steps}`; `steps` names what to change on a device from before the doors. Taking the right away ends its connections at once |
| `GET /tunnel/servers` (`*`) | → `{on, ready, problem: Text, network, allowed, steps: [Step], items: [{id, name, address, user, online, doors: [Door], own: Own\|null}], apps: [{id, name, port}], devices: [{id, name, servers, old, renew}]}`. `renew` says that a device needs a new code before it can use every tunnel that servers have of their own. The item with `id: ""` is this machine; `address` is empty when no place was left. `allowed` is the line AllowedIPs of the devices, empty when the tunnel is not set up or has no room |
| `PUT /tunnel/servers` (`*`) *person* | `{on, devices?: [peerId]}` → same as GET. With `devices` exactly these may use the doors; without it nothing changes for them. 409 `tunnel_not_set_up`, `tunnel_too_small` |
| `POST /tunnel/doors` (`*`) *person* | `{serverId, kind: "ssh"\|"port"\|"app", host?, target?, appId?, name?, web?}` → `{item: Door, note: Text}`; `note` says when it leads nowhere at the moment. `host` is seen from that machine, 127.0.0.1 without it. Refused: 400 `bad_kind`, `bad_target`, `bad_host`, `bad_name`, `no_server`, `door_to_panel`; 409 `no_port` (the app listens on none), `too_many_servers` (29), `too_many_doors` (100) |
| `DELETE /tunnel/doors/:id` (`*`) | → `{}`; its connections end at once |
| `POST /tunnel/servers/:id/own` (`*`) *person* | `{endpoint?, port?}` gives a server a tunnel of its own, or sets it up again with another address or port → `{item: Own, command, link}`. Where the panel is an administrator the work goes on in the background and `command` is empty; elsewhere a person runs `command` there, and `link` is the terminal of the server. 409 `own_tunnel_linux`, `already_running`, `too_many_servers`, `tunnel_not_set_up`, `tunnel_too_small`; 503 `server_away` |
| `DELETE /tunnel/servers/:id/own` (`*`) *person* | → `{command, note: Text}`; `command` is empty when the panel ended it there, otherwise somebody has to run it on the server |
| `POST /tunnel/peers/:id/renew` (`*`) *person* | `{os}` gives a device a new key and a new address → same as `POST /tunnel/peers`. Name and right stay. `qr` is empty when the settings are too long for a code, here and there |
| `GET /tunnel/guide?method=wireguard\|ssh\|tailscale&os=` *(network.manage)* | → `{title: Text, intro: Text, steps: [Step]}` |

`Step`: `{title: Text, body: Text, commands: [{label: Text, command, os}], link}`. "Split tunnel" = `AllowedIPs` holds only the panel's address and the addresses of the servers in the tunnel, so the rest of the device's traffic does not go through the server.

`Own`: `{on, address, endpoint, port, ssh, state: ""\|"working"\|"running"\|"outdated"\|"unknown"\|"failed", problem: Text, output, command}`. While `on` is false `endpoint` and `port` are suggestions. `ssh` is the port of the SSH server there. `outdated`: the server does not know the newest devices, so a removed one can still connect. `unknown`: the panel could not ask, or nobody ran `command` yet.

`Door`: `{id, kind, name, appId, host, target, address, port, web, state: "open"\|"waiting"\|"busy", problem: Text, lastAt, lastDevice}`. `address` and `port` are where devices in the tunnel connect; they never change. `problem` of an open door is what the last try met. `lastAt` is 0 when nobody came through since Gocker started.

## Firewall — `internal/shield`

All routes need *(network.manage)*. Attackers are stopped in the proxy on every system; rules for ports need Linux, the program `nft` and a Gocker that runs as root.

| Route | Body → answer |
|---|---|
| `GET /firewall` | → `{settings: {auto, strength: "calm"\|"normal"\|"strict", countries: Countries, always: [address], apps: {appId: Rule}}, bans: [Ban], banned, attacks: [{id, appId, app, startedAt, endedAt, peak, asked, passed, verdict: "attack"\|"visitors"\|""}], countries: {at, failed, codes}, day, month, you: {address, country}, behindCloudflare, elsewhere: [{id, name, on, problem: Text, watching, blind: Text, left, open: [appId]}]}`. `day` and `month` count what was stopped: requests as `banned`, `fast`, `country`, `check`, packets as `wall.banned`, `wall.closed`, `wall.flood`. `elsewhere`: the servers that receive their visitors themselves; `on` = bans and countries apply there, otherwise `problem` says why not; `watching` = new attackers are noticed there, otherwise `blind` may say why not; `left` bans did not fit; for the apps in `open` the countries are too many networks, so they are open to everybody there. An attack with `endedAt` 0 goes on; `asked` addresses had their browser checked, `passed` showed a real one |
| `PUT /firewall/settings` | `{auto, strength, countries: {mode: "off"\|"block"\|"only", list: ["TR"]}, always}` → the settings. The list of countries is downloaded when it is needed for the first time and then every day |
| `PUT /firewall/apps/:id` | `{countries: Countries \| null, check: "auto"\|"always"\|"never"}` for one app; `null` = the same countries as for all. `check` is when visitors' browsers have to solve a small riddle: during an attack, always, never |
| `POST /firewall/bans` | `{address, hours, note}` → Ban; an address or a network, `hours` 0 = for good. 400 `own_address`, `too_wide` |
| `DELETE /firewall/bans/<address>` | → `{}`; the address as in `bans`, a network with its slash |
| `POST /firewall/countries/update` | downloads the list of countries now. 502 `countries_not_fetched` |
| `GET /firewall/ports` | → `{wall: Wall, possible, problem?: Text, missing?, until, now, presets: [{id, name: Text, help: Text, wall: Wall}], programs: [{name, port}], opened: [{port, proto, from: [cidr], app}]}`. `opened`: ports that people opened for apps; the rules let them through unless a rule of `wall` says otherwise. `missing`: the program `nft` is not installed. `until` > 0: new rules are on trial until then |
| `PUT /firewall/ports` *confirm* | Wall → `{until, now}`. The rules hold at once, but are taken back at `until` unless they are confirmed; `on: false` holds for good. 409 `wall_failed`, `wall_no_nft`, `wall_no_rights`, `wall_not_possible` |
| `POST /firewall/ports/keep` | the new rules stay. 409 `wall_no_trial` |

`Ban`: `{address, country, reason: "probe"\|"flood"\|"login"\|"misses"\|"hand", appId, since, until, times, hits, note}`. `Wall`: `{on, rest: "closed"\|"open", lan, ping, flood, keys, rules: [{ports: "80,443" or "8000-8010", proto: "tcp"\|"udp", allow, from: [address], countries: [code], note}]}`; the first rule that fits counts, and a rule without `from` and `countries` is for everybody. `keys` keeps containers away from the addresses where cloud companies hand out the keys and start scripts of a machine; the presets have it on, rules saved before it existed stay without.

## Backups — `internal/backup`

| Route | Body → answer |
|---|---|
| `GET /backups` *(backups.manage)* | lists app backups only for apps the person may *manage*, panel backups only for `*` → `{items: [{id, kind: "panel"\|"app", appId, appName, file, size, sha256, status: "running"\|"done"\|"failed", error, createdAt, tried: {at, ok: bool, bad: bool, text}\|null}], apps: [{id, name}] (with storage, and theirs to *manage*), left: [{id, name}], schedule: {panel: bool, apps: [id], all: bool, skip?: [id], hour: 0-23, keep: 1-60, try: bool}, planned: bool, folder}`. `file` is its name in `folder`. `schedule.apps` are all apps that are copied every day, with `all` also those that came later; `left` are the ones that ran, keep data and are not. `planned`: somebody has set the schedule. `tried` tells how it went when somebody, or the schedule, last opened that backup; `bad` means that the backup does not work, and neither `ok` nor `bad` that it could not be tried |
| `POST /backups` *(backups.manage)* | `{kind, appId?}` → `{item}`; runs in the background. `kind: "panel"` needs `*`: it holds every secret of the panel and its key, and up to 200 MB of the code that people sent; `error` of the finished item names the apps whose code is not in it. `gocker backup <file>` takes all of it |
| `PUT /backups/schedule` *(backups.manage)* | the schedule. With `try` it opens the newest backup of every target once a week, like `POST /backups/:id/try`; left out it stays as it was. With `all` it takes every app with stored data, also one that is added later, except those in `skip` and the copies for change requests; left out, `all` and `skip` stay as they were, and an app named in `apps` leaves `skip`. An app whose server or Docker does not answer is tried again for three hours, then it gets a failed entry and people get the message `backup.failed`. `panel`, `all`, `hour`, `keep` and `try` can only be changed by `*` (others send them back as they are, else 403), and `apps` and `skip` only gain or lose apps the person may *manage* |
| `GET /backups/:id/download` *(backups.manage)* *confirm* | the file; *person* when it is a copy of the whole panel |
| `POST /backups/:id/restore` *(backups.manage)* *confirm* | `{appId?}` → `{}`; app backups only: stops the app, puts its storage back, starts it, in the background (the item shows `running` meanwhile). `appId` puts it into another app that has storage with the same names, for example after the first one was deleted; needs *manage* there too. Panel backups are restored with `gocker restore <file>` |
| `POST /backups/:id/try` *(backups.manage)* | opens the backup without touching anything in use, in the background (the item shows `running` meanwhile) → `{}`. The file is compared with its checksum and read to the end. The database of a panel backup is opened beside the real one. What a database wrote out goes into a copy of its app that has no network and is deleted afterwards. The result is in `tried`; when it is not good, people get the message `backup.failed` |
| `POST /backups/upload?appId=` *(backups.manage, manage on the app)* *confirm* | the file as the request's body (`application/octet-stream`), an app backup from this or another Gocker → `{item}`: checked, then listed as a backup of that app, so it can be restored |
| `DELETE /backups/:id` *(backups.manage)* *confirm* | → `{}` |

Every route with an ID also needs *manage* on that backup's app, or `*` for a panel backup; otherwise it answers 404. Backups of a deleted app belong to `*`. `error` is a sentence in the person's language and can also be a note on a finished backup. Refusals are 409 with a code such as `backup_busy`, `no_storage`, `no_space`, `volume_missing`, `backup_damaged`.

### Back to a moment

For PostgreSQL from the catalogue, version 13 or newer. All *(backups.manage)*, and *manage* on the app; otherwise 404.

| Route | Body → answer |
|---|---|
| `GET /backups/moments` | → `{items: [{id, name, on: bool, days, size, spans: [{from, until}], problem}]}`: every PostgreSQL of the catalogue that the person may manage. One can go back to any time in `spans`; it is empty until the first full copy is complete |
| `PUT /backups/moments/:app` | `{days: 1-30}` turns it on, or changes how far back → `{item}`. 409 `start_first`, `old_postgres`, `wal_level`, `tablespaces`, `follows_another`, `not_postgres` |
| `DELETE /backups/moments/:app` *confirm* | turns it off and deletes what was stored for it; backups stay |
| `POST /backups/moments/:app` | `{at, back?: bool}` sets the moment up in a copy and makes a backup of it, in the background → `{item}`. With `back` *(confirm)* that backup is put back at once, the same way as `POST /backups/:id/restore`. 400 `no_such_moment` |

### Copies elsewhere

All *(`*`)*, because the panel's own backup goes there with every secret in it. Copies are encrypted with a passphrase before they leave the machine.

| Route | Body → answer |
|---|---|
| `GET /backups/remote` | → `{on: bool, settings?: {endpoint, hostKey, region, bucket, folder, accessKey, apps: bool, keep, try: bool}, copies: [{id, kind, appName, size, status: "waiting"\|"done", error, createdAt, nextAt, here: bool, tried: {at, ok, bad, text}\|null}]}`; `here`: the file is on this machine too. A copy waits as long as its file is here and is tried again at least every six hours; while the storage takes nothing, all wait together. With `try` the newest copy of every target is read from the storage once a month; `tried` tells how that went |
| `PUT /backups/remote` *person* | the settings with `secret` and `passphrase` (`""` = as it is); any storage that speaks S3, or a folder on another computer over SFTP: `endpoint` is then `sftp://host[:port]`, `accessKey` the user, `secret` the password, and `hostKey` the fingerprint that the person has compared; `region` and `bucket` stay empty. Reading, writing and deleting are tried first. 400 `host_key_needed`, `storage_changed` |
| `POST /backups/remote/look` | `{endpoint}` → `{hostKey}`: how a computer at `sftp://…` proves itself. No password is sent |
| `DELETE /backups/remote` *confirm* | forgets the storage; the copies there stay |
| `POST /backups/remote/scan` | looks for copies of another or an earlier panel → `{found: n}` |
| `POST /backups/remote/copies/:id/fetch` *confirm*, `…/retry`, `…/try`, `DELETE …` *confirm* | bring one back to this machine, send it again now, read it there to its end without keeping it (the result is in `tried`), delete it there |

### Moving the panel to another computer

| Route | Body → answer |
|---|---|
| `GET /backups/move` *(`*`)* | → `{step, apps: [name], stay: [name], far: n, possible: bool, app?, part?, of?, since?, size?, problem?, arrival?}`; `step` is `""`, `"stop"`, `"data"`, `"pack"` or `"ready"`. `stay` cannot come along, `far` run on other servers and go on all the time |
| `POST /backups/move` *(`*`)* *person* | `{passphrase}` (12 characters or more) stops the apps of this computer and packs everything into one encrypted file |
| `GET /backups/move/file` *(`*`)* *person* | the file, once `step` is `"ready"` |
| `DELETE /backups/move` *(`*`)* | calls it off; the apps start again |
| `POST /backups/move/rest` *(`*`)* *person* | puts this panel to rest: it looks after nothing until `gocker wake` |
| `GET /backups/standby` *(`*`)* | → `{on, possible, server?, after?, host?, port?, user?, contact?, copied?, size?, version?, problem?}`; `after` are minutes, 0 = only by hand |
| `GET /backups/standby/look?server=` *(`*`)* | → `{command, host}`: lets the panel in on its own machine, and the address of that one as the server sees it. Without `server` only the command |
| `POST /backups/standby` *(`*`)* *person* | `{server, token?, host, port?, user?, after?}` makes the Gocker on a server the standby. `token` is its setup code; without it the panel asks there itself |
| `PUT /backups/standby` *(`*`)* *person* | `{after}` |
| `DELETE /backups/standby` *(`*`)* *person* | lets it go; 409 `standby_silent` when it does not answer, `?force=1` does it anyway |
| `POST /backups/move/arrival`, `DELETE /backups/move/arrival` *(`*`)* | on the new computer: try the apps again that did not start, or take the note off the page |
| `GET /setup/move` *open* | → `{possible: bool, waiting: bytes, problem?: Text}`; only while the panel has no owner |
| `POST /setup/move` *open* | the file as the request's body, with the setup code in `X-Setup-Token` |
| `POST /setup/move/open` *open* | `{token, passphrase}` → `{from, apps: n}`; then the panel starts again with everything in it |
| `POST /setup/standby` *open* | another panel makes this Gocker its standby, with the setup code of this one; only while the panel has no owner |
| `POST /standby/news`, `POST /standby/end` *open* | between a panel and its standby, with the secret of the two: the sign of life, and letting it go. A standby answers also `POST /standby/copy` and `PUT /standby/file/:sum`, and 503 with a page for people to everything else. A panel that was replaced hears 409 `replaced` |

## Security scan — `internal/scan`

Looks through an app's source code for secrets that were committed, packages with known vulnerabilities and risky Dockerfile lines, and into the images the live version runs from for packages of their system with known vulnerabilities. An app that has neither code nor an image (`driver: "process"` with a ready-made artifact) answers `status: "unsupported"`.

| Route | |
|---|---|
| `GET /apps/:id/scan` *(use)* | → `{status: "never"\|"running"\|"done"\|"failed"\|"unsupported", error: Text, commitSha, online: bool, startedAt, finishedAt, files, packages, images: [Image], counts: Counts, notes: [Text], truncated: bool, findings: [Finding]}`; at most 1000 findings, the most serious first, and `truncated` when there were more; `notes` say honestly what was not looked at (limits, osv.dev not reachable); while a scan runs, the older findings stay visible |
| `POST /apps/:id/scan` *(use)* | starts one in the background → `{}`; also `{}` when one is already running; 409 `scan_unsupported` without code and without a published image, 429 `scan_queue_full` |
| `POST /apps/:id/scan/ignore` *(manage)* | `{key, ignored: bool}` → `{}` |
| `GET /scans` | → `{items: [{appId, appName, status, finishedAt, counts: Counts}]}` for apps the role may *use* |
| `GET /scan/settings`, `PUT` *(settings.manage)* | `{online: bool, afterDeploy: bool}`; default `{false, true}` |

`Counts`: `{critical, high, medium, low}` without ignored findings. `Finding`: `{key, kind: "secret"\|"package"\|"dockerfile"\|"image", severity: "critical"\|"high"\|"medium"\|"low", title: Text, detail: Text, fix: Text, file, line, package, version, fixedIn, advisory, link, ignored: bool}`; `key` stays the same between scans. A secret's value is never stored or returned, only its kind and place. `online` asks osv.dev about package names and versions (never code); it is off until the owner turns it on.

`Image`: `{file, name, service, system, packages, unfixed: Counts, over: bool, note: Text}`. `file` is the same as in the findings of this image, `name` is `""` when Gocker built it, `service` is set for apps of several containers. Only holes that have a fix are findings; the others are counted in `unfixed` and become findings on the day a fix exists. `over` means that nobody repairs this system any more, which is a finding of its own. `note` says why packages were not compared. A message is sent for new urgent findings in an image, and for urgent and serious ones in the code.

## Health

`GET /healthz` *open*, outside `/api/v1`: `ok`. Served by `cmd/gocker`.
