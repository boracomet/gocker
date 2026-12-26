---
title: Good to know
short: Good to know
description: What Gocker does not do, where its limits are, and the license.
---
Every tool has limits. These are the ones of Gocker, so that you find them here and not on a bad day.

## Not supported

- **Mailboxes.** Gocker sends mail through your SMTP account, it does not receive any.
- **Several copies of a Compose project.** Compose projects run once.
- **Apps of strangers on one machine.** Apps share a private network and can reach each other, unless their project [is kept apart](first-app.md#keep-a-project-apart). Even then the containers of one machine share its kernel. For people you do not trust, use a machine of their own.

## Limits

- All visitors come in through the panel's machine unless you let them go directly to a server. That machine has to stay on, unless [a standby panel](servers.md) takes over.
- An app with stored data stands still while it moves to another machine. All apps of a computer stand still while its panel moves.
- On a server that visitors reach directly, only [a part of the protection against attacks](security.md) works.
- When visitors go directly to a server, that server counts them itself and sends the figures to the panel. They arrive up to about a minute later. [How it works](servers.md#when-visitors-go-straight-to-a-server).
- A panel that is gone cannot tell you so. Under **Sites** you can give it an address of a monitoring service, which Gocker opens every 5 minutes while all is well. That service warns you when the sign stays away.
- Backups of an app hold its storage folders, and nothing it keeps elsewhere, also not the [folders of the machine](first-app.md#folders-of-the-machine) you gave it.
- An app with a folder of the machine is started by Gocker and not by Docker, because Gocker looks first whether the right disk is there. So on a server it stays off after a restart until the panel reaches the server.
- Going back to any moment works with PostgreSQL 13 or newer from the ready-made apps.
- On FreeBSD, apps run directly on the machine, without containers. For temporary addresses install `cloudflared` yourself with `pkg install cloudflared`.

## Languages

The panel, its mails and the terminal speak English, German, Spanish, French, Portuguese, Turkish, Chinese, Japanese and Korean. Everybody chooses their own. This documentation is in English for now.

## License

Gocker is open source under the [Apache License 2.0](https://github.com/boracomet/gocker/blob/main/LICENSE). Use it, change it and pass it on, for free, in a company too. The name Gocker is not part of that; call something of your own by its own name.

## Help and contribute

- Found a mistake or missing something? [Open an issue](https://github.com/boracomet/gocker/issues).
- Want to help, with code or with words? [CONTRIBUTING.md](https://github.com/boracomet/gocker/blob/main/CONTRIBUTING.md) says how.
- Curious how it works inside? Read [the architecture](https://github.com/boracomet/gocker/blob/main/docs/ARCHITECTURE.md).
