---
title: Put your first app online
short: Your first app
description: Bring your code from GitHub, any Git server or a folder, or start a ready-made app or database. No Dockerfile needed.
---
Open **Apps → New app**. Gocker asks what you want to put online, and every answer below ends with a running app.

![Choosing a ready-made app; each one shows how much memory it needs](new-app.webp)

## Code from GitHub

1. Press **Connect GitHub** and confirm on GitHub. There you choose which repositories Gocker may read.
2. Pick a repository and a branch.
3. Press **Publish**.

Gocker recognises the language, builds the app, starts it and shows every step while it happens. From then on every `git push` is a new version.

The connection may only read your code. You can end it on GitHub at any time.

![A new version being built, with its live output](deploy.webp)

### GitLab, Gitea and other Git servers

GitLab, Gitea, Forgejo, GitHub Enterprise and any other Git server work too, with a token or a deploy key. Connect them under **Code**. Submodules and large files (Git LFS) come along.

## A folder on your computer

You need no Git for this. Choose **A folder on this computer** and drop the folder or a zip file into the browser. In a terminal it is one line:

```sh
gocker create blog .
```

What `.gitignore` names, `node_modules` and `.env` files are not sent.

## Languages Gocker recognises

Go, Node, Python, PHP, Ruby, Rust, Java, .NET, Deno and plain HTML. If your folder has a `Dockerfile`, Gocker uses that instead.

Does your app need its own build or start command? Write it in the panel, or keep it with the code in [gocker.yaml](gocker-yaml.md).

## Files your app writes

Every new version starts with a clean copy of your code. What the app wrote before is gone then, also an SQLite file and the pictures people uploaded, except in **folders that stay**. Name them when you make the app, one per line, for example `/data` or `/app/uploads`; later they stand under **Settings → Storage that stays**. When Gocker sees that your project uses SQLite, it tells you so.

Your code lies in `/app`. Keep the data in a folder of its own: an app whose database is `/app/db.sqlite3` should write it to `/data/db.sqlite3` instead, and `/data` is the folder that stays. Backups of an app hold these folders, see [Backups](backups.md).

To put files in there from your browser, open the app and choose **Files**: go to the folder, then **Upload files**, or drop them on the page. You can also make folders and delete what you no longer need. The page says whether a folder stays or is gone with the next version. A file only appears once it has arrived as a whole, and Gocker asks before it replaces one. It belongs to the user the app runs as; when an app starts as root, Gocker takes the owner of the folder. This works for one running container, so not for apps with several copies, and not for very small images without a shell.

## Folders of the machine

Photos, films or a network storage (NAS) often lie on the machine already. Under **Settings → Folders of this machine** an app gets such a folder: where it is on the machine, for example `/mnt/nas/photos`, its place in the app, for example `/photos`, and whether the app may only read it. Only reading is the default. Publish the app again afterwards.

Such a folder is a door from the app to the machine, so only people who look after the whole panel can open one. Everybody who manages the app can reach what is in the folder. Copies and previews of an app, `gocker.yaml`, `gocker export` and saved ready-made apps leave it out, and backups do not hold what is in it. Folders of the system, home folders as a whole, and those of Docker and Gocker are always refused.

- **Mount a network storage on the machine first**, best in `/etc/fstab`. Gocker remembers on which mounted disk or storage the folder was. When that is not there at a start, the app does not start and says why, instead of filling the empty folder below. Gocker does not notice when a different disk is mounted at the same place, or when the storage goes away while the app runs. On Windows it only sees that the folder is there.
- The app needs the right to open the files. Many images run as a user of their own, so look at the owner of the folder.
- An app that may write there runs once. Several copies on one machine can share a folder that they only read. An app with a folder does not move to another machine; take the folder away first.
- With Docker before version 25, or on a Linux older than 5.12, "only read" does not cover other disks that are mounted inside the folder. Add those one by one.
- On macOS and Windows, Docker Desktop has to share the folder: **Settings → Resources → File sharing**.
- An app that runs without a container needs none of this. It can open the folders by itself, as far as the account of Gocker may.
- When Gocker itself runs in a container, it cannot see the folders of the machine and refuses them.

## Ready-made apps and databases

Pick one, give it a name, done. There are databases such as PostgreSQL, MySQL, MariaDB, MongoDB and Valkey (Redis), and apps such as WordPress, Nextcloud, Immich, Paperless-ngx, n8n, Odoo, Jellyfin and Uptime Kuma. Passwords are made for you, and the data survives updates.

Apps that need a database or other helpers, such as WordPress, Ghost, Umami and Immich, bring them along and start as one app of several containers. These need Docker; with Podman they do not work.

To put an existing dump into a database, open the app: **Bring your data along** shows the command for its kind. For the files of another app, such as an uploads folder, look under **Settings → Storage that stays**. The commands run on the machine of the app, next to your file. An administrator can upload the file under **Files** and run the command under **Terminal**, all in the panel.

### Save an app as a ready-made one

Is an app set up the way you like it? Under **Settings → As a ready-made app**, an administrator can offer it to everybody on the panel. It then stands under **New app → A ready-made app**, or under **A database** if it is one.

The image or compose file, the settings and the folders come along. Data, domains and secret values do not. For each variable you choose: the same value in every new app, ask for it every time, or make a new random one. Passwords written into the compose file itself do come along, so move them into variables first.

This works for apps from an image, a compose file or the list of ready-made apps, but not for those made from code, those with config files of their own, or those that may use the machine itself.

### A list of your own

An owner can enter the address of a list under **New app → A ready-made app**, at the bottom. It is a file at an `https://` address that everybody can open, for example in a public repository. Everybody who may create apps here can start what is in it, so only enter a list you trust. Apps from a list never get access to the machine itself.

```yaml
apps:
  - id: notes                 # small letters, digits and -
    name: Notes
    description: Notes for the whole team.
    image: ghcr.io/example/notes:3
    port: 8080
    health: /healthz          # may be left out
    memory: 256               # what it needs in MB, only shown
    volumes:
      data: /app/data         # a name and the folder in the container
    variables:
      - {name: LIMIT, value: 50}                 # always the same
      - {name: TITLE, value: Notes, ask: true}   # may be changed
      - {name: ADMIN_PASSWORD, make: true}       # a random one for every app
      - {name: LICENSE_KEY, secret: true}        # has to be filled in

  - id: shop
    name: Shop
    description: {en: Our shop, tr: Mağazamız}
    service: web              # the part that answers visitors
    port: 80
    compose: |
      services:
        web:
          image: ghcr.io/example/shop:1
          environment:
            DB_PASSWORD: ${DB_PASSWORD}
        db:
          image: postgres:18-alpine
          environment:
            POSTGRES_PASSWORD: ${DB_PASSWORD}
          volumes: [db:/var/lib/postgresql]
      volumes:
        db:
    variables:
      - {name: DB_PASSWORD, make: true}
```

An app can also have `command`, `before` (a command that runs before a new version goes live), `icon` and `minutes` (how long its first start may take). A variable can have a `label` and a `help` sentence, and `lines: true` when its value has several lines, such as a key file. A list may hold 500 apps and 2 MB.

Gocker reads the list when somebody opens the page, at most once an hour. If the address does not answer, the apps from the last time stay. An app with a mistake is left out, and the page says why. Apps that are already running are not changed by the list.

## One app reaches another

Apps in containers on one panel share a private network. An app answers there under its short name and its port. The page of the app shows the whole address with a button to copy it, for example `http://shop-api:3000` for an API or `postgresql://...@shop-db:5432/shop` for a database.

Write that address into a variable of the other app, such as `API_URL`. Then it needs no public address, and between two apps on one server the traffic never leaves it. On different servers of the panel, Gocker makes the way between them.

## Docker Compose, an image or a docker run command

- **A compose file:** paste it or take it from a repository. Projects that already run on the machine can be taken over; their files and data stay where they are.
- **A container image**, such as `nginx:1.29`, also from a private registry. Sign in to it under **Settings → Private images**.
- **A `docker run` command:** paste it, and Gocker fills in the form for you.

> Docker Hub and other registries limit how much you may download without an account. When that happens, Gocker says so. A sign-in under **Settings → Private images** helps.

## Look into an app

Open an app, and its tabs show what happens inside:

- **Live output:** what the app writes, as it happens. **Search earlier output** below it finds words in a time you choose, also in what earlier versions wrote.
- **Terminal:** a command line inside the container.
- **Files:** look at the files in the container and download them. Gocker marks the folders that outlive a new version.
- **Tasks:** commands that run every few minutes, every day or on your own schedule, such as a nightly report. If Gocker or the machine is off at that moment, a task that is less than ten minutes late still runs. A later one is listed as left out.

In a project with several containers you choose the service first.

When a version is replaced, Gocker keeps the end of what it wrote: up to 2 MB of text for each version and 5 MB on the disk for each app. The oldest goes first, and secret values are hidden. With the app its output is deleted too. To keep everything for longer, send it to a log service under **Settings → Logs and numbers**.

## Next steps

- Give the app [your own domain](domains.md).
- Learn how to [go back to an earlier version](versions.md).
- Turn on [backups](backups.md) before the app holds something you would miss.
