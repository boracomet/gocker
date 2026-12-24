# Helping with Gocker

You do not have to write code. A clear report, a better sentence or a word that sounds wrong in your language helps as much. Write in English or Turkish.

**Something does not work?** Open an [issue](https://github.com/boracomet/gocker/issues/new/choose) with the version (`gocker version`), the system, and what you did. Leave out passwords, keys and the addresses of real servers. For a security hole read [SECURITY.md](SECURITY.md) instead.

**An idea?** Tell us first what you wanted to do and where you got stuck. Please ask before you write something large, so that your work is not in vain.

## Changing the code

You need Go 1.27 and nothing else. The pages are plain JavaScript and CSS without a build step.

```sh
go run ./cmd/gocker      # starts the panel and prints its address
gofmt -l .               # must print nothing
go vet ./...
go test ./...
```

Tests that need Docker, another machine or the internet are skipped unless you ask for them; GitHub runs them for every change. [ARCHITECTURE.md](docs/ARCHITECTURE.md) says how the parts fit together, [API.md](docs/API.md) describes every route.

What we look for in a change:

- **One thing at a time**, with a test that fails without it.
- **Few resources.** No new library when a few lines do, and nothing that works in the background while nobody needs it.
- **Words anyone understands.** Every sentence people see is written in English and Turkish side by side in the code. `go test ./internal/lang` says which of the other languages miss it.
- **All systems.** Linux, macOS, Windows and FreeBSD; if something cannot work on one of them, the panel says so in plain words.

Gocker is under the [Apache License 2.0](LICENSE). What you send in comes under the same license.
