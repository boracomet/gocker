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

### A button for your README

With **Deploy on Gocker** in a README, others put your project online with a few clicks. [Make the button here](https://gocker.org/deploy/) and copy one line into your README. Whoever presses it types the address of their own panel, looks at the repository and answers the same questions as above. Nothing is fetched before they agree, and new code of a repository that came this way goes online by itself only if they switch that on.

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
- Do not give an app the right to write in a folder that holds the folder of another app. It could put a link in its place that leads elsewhere.
- The app needs the right to open the files. Many images run as a user of their own, so look at the owner of the folder.
- An app that may write there runs once. Several copies on one machine can share a folder that they only read. An app with a folder does not move to another machine; take the folder away first.
- With Docker before version 25, or on a Linux older than 5.12, "only read" does not cover other disks that are mounted inside the folder. Add those one by one.
- On macOS and Windows, Docker Desktop has to share the folder: **Settings → Resources → File sharing**.
- An app that runs without a container needs none of this. It can open the folders by itself, as far as the account of Gocker may.
- When Gocker itself runs in a container, it cannot see the folders of the machine and refuses them.

## Ready-made apps and databases

Pick one, give it a name, done. There are databases such as PostgreSQL, MySQL, MariaDB, MongoDB and Valkey (Redis), and apps such as WordPress, Nextcloud, Immich, Paperless-ngx, n8n, Odoo, Jellyfin and Uptime Kuma. Passwords are made for you, and the data survives updates.

Meilisearch and Typesense give your own website a search box. The page of the app shows the address for your other apps and the main key. That key opens everything, so it belongs only into apps that run on your server. For searches straight from the browser, let the search engine make a key that can only search, and give the app a domain.

Apps that need a database or other helpers, such as WordPress, Ghost, Umami and Immich, bring them along and start as one app of several containers. These need Docker; with Podman they do not work.

To put an existing dump into a database, open the app: **Bring your data along** shows the command for its kind. For the files of another app, such as an uploads folder, look under **Settings → Storage that stays**. The commands run on the machine of the app, next to your file. An administrator can upload the file under **Files** and run the command under **Terminal**, all in the panel.

### Find a ready-made app

Under **New app → A ready-made app**, click on what you need: **Websites (CMS)**, **Media**, **Files and photos**, **Monitoring** and so on. Or type into the search field. It also understands the names of the big services: “Google Photos” finds Immich, “Trello” finds Kanboard and Vikunja, and a typing mistake does no harm. A few well-known apps stand out at the beginning, others with every visit. Under the name of each app you find the website of its makers.

Most of these apps are made by others, and Gocker downloads them from their makers when you start one. Two come from the maker of Gocker: Pursae, which is marked as **Recommended by the maker**, and Gockpit, a hosting panel that is still a **beta**. Gockpit needs an empty server of its own, so its page shows how to install it there. Is one missing? Start it from its image or its compose file, or [open an issue](https://github.com/boracomet/gocker/issues).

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

Apps in containers on one panel share a private network, unless their project is kept apart. An app answers there under its short name and its port. The page of the app shows the whole address with a button to copy it, for example `http://shop-api:3000` for an API or `postgresql://...@shop-db:5432/shop` for a database. For an image of your own without a port in its settings, it shows the name, and you add the port the program listens on.

Write that address into a variable of the other app, such as `API_URL`. Then it needs no public address, and between two apps on one server the traffic never leaves it. On different servers of the panel, Gocker makes the way between them.

### What an app gets from its project

Under **Projects**, every project has a page of its own with its apps, its environments and its variables. A variable that is written there reaches the apps of the project. One of the environment counts more than one of the project, and one of the app itself counts more than both.

An app gets all of them until you choose. In a new app, and later under **Variables** in the app, turn off **All variables of its project** and tick only what it needs: a mail worker does not have to know the key for payments. What is added to the project later does not reach such an app until you tick it there. Processes and previews of the app follow its choice.

### Write a value once for several projects

Mail server, payments, storage: the same keys are often needed in several projects. Write them once as a package of variables:

1. Open **Settings → Shared variables** and choose **Add** under **Packages of variables**.
2. Give it a name such as "Mail server" and paste your `.env` file, or type the variables.
3. Tick every project, environment or single app that gets it, as many as you like, and save.

When a password changes, you change it there once. Gocker then lists the running apps that need the new value and publishes them again if you want; until then they keep the old one.

You can also connect a package, or take it away, in the variables of a project or an app. A value that is written there itself counts more than the one in the package, so a single project can still use another mail address.

Every app that gets a package sees all its values, so make one for each service instead of one big one. Connecting one takes the right to manage the settings of the panel. An app that only takes chosen variables of its project also chooses among those of the packages there.

### Keep a project apart

On the page of a project (**Projects**) you can turn on **Keep this project apart**. Its apps then have a network of their own: they reach each other as before, under the same short names, but not the apps of other projects, and those do not reach them. It is off until you turn it on.

- Visitors, health checks, tasks, the terminal, backups, temporary addresses and `gocker connect` go on working. An app can still open the public address of another one, like any visitor.
- Running apps change their network without a restart. Connections that are open at that moment break, and a page may not answer for a few seconds. In rare cases Docker loses the port of an app; then Gocker starts that app again.
- A server that is away follows when it is back. The page says what is still waiting.
- Previews of such a project have a network of their own as well, apart from its apps.
- Apps without a container run on the machine itself and cannot be kept apart. With Docker Desktop, and for compose apps with Podman, networks are not separated completely; the page says so.
- Docker has a limited number of address ranges for networks. When none is left, the switch stays off, the page says so, and the apps run on where they are.
- Containers of one machine still share its kernel. This keeps projects from each other's databases, but it does not replace a machine of its own for people you do not trust.

### Limits for a project

Whoever may change the settings of the panel can give a project limits on its page under **Projects**: so much memory, so much processor and so many apps, for all of its apps together. The page shows what is used and what is allowed.

- What counts is what the settings of the apps allow, not what they use at the moment. Every copy counts, on every machine, and so do stopped apps, previews and a version on trial. While a new version takes over, the old one still runs beside it for a short time; that is not counted.
- With a limit for memory or processor, every app of the project needs a limit of its own. Whatever would go above the limit of the project is refused, and the message says how much is left.
- Apps with several containers or without a container do not fit into such a project, because Gocker cannot count what they take.
- Apps that are there already go on running when you set a lower limit. The page says that the project is above it.

## Docker Compose, an image or a docker run command

- **A compose file:** paste it or take it from a repository. Projects that already run on the machine can be taken over; their files and data stay where they are.
  Such a project can get its code from a repository afterwards. Open its settings and choose **Publishing → Link a repository**. From then on each new version lays the files of the repository into the folder of the project, by itself if you like.
  - Your `.env` and everything that only the machine has stay. Before anything is linked, Gocker shows which files are different. When one is replaced, the old one is kept in the folder `.gocker` there.
  - If the first version does not start, the folder gets its old files back.
  - You can unlink the repository again. The files stay in the folder and are the machine's own from then on, also for older versions.
  - Such a project may use the machine itself, so whoever can change the code in the repository can do anything on the machine.
- **A container image**, such as `nginx:1.29`, also from a private registry. Sign in to it under **Settings → Private images**. Under **Folders that stay** you name what has to survive the next version, such as `data:/app/data`.
- **A `docker run` command:** paste it, and Gocker fills in the form for you.

> Docker Hub and other registries limit how much you may download without an account. When that happens, Gocker says so. A sign-in under **Settings → Private images** helps.

### Several sign-ins for one registry

Two organizations at the same registry often need two tokens. Write behind the address what a sign-in is for: `ghcr.io/my-company` counts for all images below that name, `ghcr.io/my-company/shop` only for that one, and `ghcr.io` for everything else there. Gocker picks the one that fits the name of an image best.

A build can carry only one sign-in for each registry. The images named in `FROM` may still come from several organizations: Gocker downloads them beforehand, each with its own sign-in. A private image that is only named in `COPY --from` has to belong to the same organization as the first `FROM` image of that registry.

## Only pages, without a program

A site of finished pages, such as plain HTML or what Vite and Astro build, needs no program of its own. When you choose **Directly on this machine** for it, or `--no-container` on the command line, Gocker serves the files itself. In our measurement ten such sites took no noticeable memory; before, each had a program of 11 MB. In a container each site has its own small nginx, which can also run on your other servers.

## Look into an app

Open an app, and its tabs show what happens inside:

- **Live output:** what the app writes, as it happens. **Search earlier output** below it finds words in a time you choose, also in what earlier versions wrote.
- **Terminal:** a command line inside the container.
- **Files:** look at the files in the container and download them. Gocker marks the folders that outlive a new version.
- **Tasks:** commands that run every few minutes, every day or on your own schedule, such as a nightly report. If Gocker or the machine is off at that moment, a task that is less than ten minutes late still runs. A later one is listed as left out.

In a project with several containers you choose the service first.

When a version is replaced, Gocker keeps the end of what it wrote: up to 2 MB of text for each version and 5 MB on the disk for each app. The oldest goes first, and secret values are hidden. With the app its output is deleted too. To keep everything for longer, send it to a log service under **Settings → Logs and numbers**.

To look for a text in the output of all your apps at once, open **Logs** and then **What the apps write**. You only see apps your role lets you view.

## Several processes from the same code

Many apps are more than a web page: a queue worker, a clock that starts jobs, a mail sender. They come from the same code and differ only in their command. Open the settings of the app and choose **Processes → Add a process**. Give it a name and a start command, such as `node worker.js`.

- **Always the same version.** Gocker builds the version once and starts the processes with it. The app goes live only when all of them work with the new version. If one does not start, everything stays with the version from before. Going back takes them along too.
- **Its own size.** A process has its own copies, limits, output and terminal, and you can stop and start it alone. Stopping or deleting the app takes its processes along.
- **The same variables and files.** It gets those of the app. A variable you add to the process counts only there.
- **On another machine, if you like.** A process can move to one of [your servers](servers.md) or run on several, like any app. When the app itself moves, its processes stay where they are.

Not shared are the folders that the app keeps: a process has its own. So let them meet in a database or a queue. A copy for tests and previews of pull requests come without the processes, and `gocker export` leaves them out. A Compose project has its own services, so it needs none of this.

## Let an app sleep

An app that is only visited now and then does not have to take memory all day. In its settings, choose a time under **Let it sleep when nobody visits**; 30 minutes suits most apps. When nobody came for that long, Gocker stops the app and the panel shows it as *Sleeping*. Its data stays.

The next visitor wakes it. Gocker holds the request for a few seconds while the app starts. If that takes longer, a browser sees a small page that opens the app by itself as soon as it is ready. A program gets the answer 503 and is told to come back in a few seconds. A request that sends something, such as a form, is passed on once or not at all, never twice.

- Search engines and bots count as visitors too, so an app that is known in the internet may sleep less than you expect.
- Only visitors through its address wake it. Another app that reaches it directly inside the private network does not, so leave it awake if others need it. Databases and workers cannot sleep.
- While it sleeps, nothing in it works in the background. Scheduled tasks, the terminal, the file view, `gocker connect` and a new version wake it. Open connections and running tasks keep it awake.
- Gocker's own checks do not wake it and do not call it down.
- It cannot sleep with several copies, on several machines, with an open port, or on a server that receives its visitors itself.

Previews of pull requests sleep after 30 minutes from the start. You can change that in the settings of a preview.

## Next steps

- Give the app [your own domain](domains.md).
- Learn how to [go back to an earlier version](versions.md).
- Turn on [backups](backups.md) before the app holds something you would miss.
