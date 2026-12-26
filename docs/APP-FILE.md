# gocker.yaml

An app that is built from your code can bring some of its settings along. Put a file named `gocker.yaml` (or `gocker.yml`) into the folder of the app: the top of the repository, or the folder you chose for the app in the panel. The file is optional, and so is every line in it.

```yaml
build: npm ci && npm run build   # how it is built
before: npm run migrate          # once in every new version, before visitors get it
start: node server.js            # how it is started
port: 3000                       # where it listens
web: true                        # false = nothing people can open, such as a worker
health: /healthz                 # a page that shows that a new version works
dockerfile: ops/Dockerfile       # build with this Dockerfile
env:                             # variables that are no secret
  LOG_LEVEL: info
  VERSION: 1.10                  # stays 1.10, quotes are not needed
volumes:                         # storage that stays: name: folder
  data: /app/data
watch:                           # other folders of the repository it is built from
  - packages/shared
```

The panel can write this file for you from what the app is set to now: *Settings → Settings in the code → Show the file*.

## What counts

- What stands in the file counts more than the panel, and the panel shows it but does not let you change it. Take a line out of the file, and with the next version the value of the panel is back.
- `watch` is for a repository with several apps: new code is published by itself only when something changed in the folder of the app, in these folders or in a file at the top. Without it Gocker decides by what the build can see.
- Variables are the exception: one in the panel wins over one with the same name in the file, also when it comes from the app's project or environment. So the file can hold a value for everybody, and one machine another one.
- Every version keeps the file it was built with. When you go back to an older version, its settings come back too.
- A mistake in the file, also a word Gocker does not know, stops the new version with the number of the line. What is online stays online.

## What does not belong there

Secrets, because everybody who can read the code can read them: write them in the panel, under *Variables*. Limits for memory and processor, the number of copies, addresses and who may do what are not read from it either: somebody who can change the code should not be able to change them. Whoever manages the panel can keep those in a file of its own, see below.

Without containers `dockerfile` has no effect. An app of several containers has a compose file, which says all of this already; there `gocker.yaml` is not read.

# A file for the whole panel

`gocker export` writes projects, apps and checks as one file. `gocker apply` compares such a file with a panel, shows the difference and changes the panel when you say yes. So the state of a panel can lie in Git, be reviewed, and be brought to a second panel. Both are commands on your computer: they use the API with your key and can do no more than the key may.

```sh
gocker export > panel.yaml         # everything you may manage
gocker export Shop > shop.yaml     # one project with its apps
gocker apply panel.yaml            # the difference, then a question
gocker apply panel.yaml --yes      # without the question, for pipelines
```

```yaml
projects:
  Shop:
    apart: true               # a network of its own
    limits:                   # for all its apps together, 0 = no limit
      memory: 4096            # megabytes
      cpu: 2                  # processor cores
      apps: 10
    env:
      REGION: eu
    environments:
      Live:
        secrets: [STRIPE_KEY]
      Test:
apps:
  shop:                       # the short name, it stays when the app gets another name
    name: The shop
    project: Shop
    environment: Live
    repo: acme/shop           # or image: nginx:1.29, or template: postgres
    branch: main
    port: 3000
    memory: 512               # megabytes, 0 = no limit
    cpu: 0.5                  # processor cores, 0 = no limit
    copies: 2
    maxcopies: 6              # up to so many when they are busy; 0 or left out in a new app = always 2
    domains:
      - shop.example.com
      - host: old.example.com
        https: false
      - host: www.example.com/shop   # only this path; the name belongs to another app
        strip: true                  # the app does not get to see the path
    access:
      password: true          # only that there is one
      blocked: [192.0.2.44]
    tasks:
      - name: Clean up
        schedule: 0 3 * * *
        command: npm run clean
    env:
      LOG_LEVEL: info
    secrets:                  # names, never values
      - DATABASE_URL
checks:
  - name: Front page
    url: https://shop.example.com
```

`build`, `before`, `start`, `port`, `web`, `health`, `dockerfile`, `volumes`, `watch` and `env` mean the same as in `gocker.yaml`. These are there too: `tag` (follow tags such as `v*`), `folder`, `auto` (new code goes live by itself), `server` and `also` (names of servers, `panel` for the panel's machine), `tags`, `noindex`, `sleep` (minutes without a visitor after which the app sleeps, 0 = never), `container: false` (directly on the machine), `compose` with `file`, `service` and `trusted`, `build-secrets` (the build gets them too) and `shared` (name: the shared variable it comes from). `access` also knows `people` (who opens it with a company account, in place of a password), `from`, `both`, `open` and `limit`.

## What apply does and does not do

- What the file does not name stays as it is, and the command tells you what that is. With `--delete` it takes away domains, tasks, variables, storage and checks that are missing in a list the file does have: without a line `domains`, no domain is touched. An app, its data, a project or an environment is never deleted this way.
- A domain moves from one app to another when both apps are in the file with their domains, and only with `--delete`. Paths of that name that lead to other apps stay. If the move is cut off halfway, they can be lost, and a second run does not bring them back: look at the addresses of those apps then.
- `limits` of a project can only be changed with a key of somebody who may change the settings of the panel. `gocker export` writes `apart` and `limits` only where they are set.
- Ports that are open for apps are not in the file. Open them in the panel, where Gocker asks for your password.
- Secrets that the panel does not have yet are asked for, before anything is changed. In a pipeline nobody can answer, so it stops there and changes nothing. A ready-made app makes up its own passwords.
- A variable that looks like a password but is not marked as a secret is written as a name only. When you apply the file, it becomes a secret and keeps its value.
- Without `--yes` a pipeline only sees the difference. The exit code is 1 when there is one, and 0 when the panel is already as the file says.
- A new app is published at once. The command does not wait for that: `gocker versions APP` tells how it went, and the next `gocker apply` names the apps that never came online. With a line `access` and no `domains`, it gets no address by itself. Changes to one that is online count after its next deployment where they need one, and the command says so.
- When something fails, it stops and says where. What was done stays, and the same command goes on from there.
- It does not move an app to another server and does not give it another repository. It says so and changes nothing.
- A ready-made app gets the version the panel comes with. Its version, or a compose file you changed, is not in the file: a database must not go back to an older one by accident.
- An app from a folder, or one with a compose file of its own, has to be on the panel first: its code is not in the file.

Not in the file: the values of secrets, the code, files you wrote for an app, stored data, who has to approve a version, the maintenance page, the protection of a site, backups, previews, whether an app is stopped, people and roles (no key may change those) and the settings of the panel itself.

Look through commands and addresses before you share the file. They stand there as people wrote them. `gocker export` warns when it sees a password or key in one.
