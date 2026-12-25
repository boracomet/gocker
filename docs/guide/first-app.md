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

## Ready-made apps and databases

Pick one, give it a name, done. There are databases such as PostgreSQL, MySQL, MariaDB, MongoDB and Valkey (Redis), and apps such as WordPress, n8n, Nextcloud, Gitea and Uptime Kuma. Passwords are made for you, and the data survives updates.

To put an existing dump into a database, open the app: **Bring your data along** shows the command for its kind. For the files of another app, such as an uploads folder, look under **Settings → Storage that stays**. The commands run on the machine of the app, next to your file. An administrator can upload the file under **Files** and run the command under **Terminal**, all in the panel.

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
