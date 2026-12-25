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

Secrets, because everybody who can read the code can read them: write them in the panel, under *Variables*. Limits for memory and processor, the number of copies, addresses and who may do what are also only in the panel: somebody who can change the code should not be able to change them.

Without containers `dockerfile` has no effect. An app of several containers has a compose file, which says all of this already; there `gocker.yaml` is not read.
