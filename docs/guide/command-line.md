---
title: The command line
short: Command line
description: Publish, read logs and go back from your terminal, use the whole panel with gocker tui, and deploy from GitHub Actions.
---
Everything you do every day is also a command. The program is the same one that runs the panel, so install Gocker on your own computer as well.

## Sign in

1. In the panel open **Settings → Devices and keys** and press **New key**. Choose there what the key may do; to publish it needs more than looking.
2. Sign in and paste the key when you are asked:

```sh
gocker login https://panel.example.com
```

Without an address you sign in to the panel on this machine.

## Every day

| Command | What it does |
|---|---|
| `gocker status` | The machine, your apps, open warnings and the security score |
| `gocker apps` | Lists your apps |
| `gocker create shop .` | Makes an app from the folder you are in |
| `gocker deploy blog` | Puts the newest code online and follows the log |
| `gocker logs blog` | Shows what an app writes, live |
| `gocker versions blog` | Lists the versions |
| `gocker rollback blog` | Goes back to the version before |
| `gocker approve blog` | Lets a version go live that waits for approval |
| `gocker env blog set API_KEY --secret` | Asks for a value and stores it as a secret |
| `gocker share blog` | Gives the app a temporary address |
| `gocker access blog --password` | Only people who know the password get in |
| `gocker maintenance blog --on` | Shows your own page instead of the app |
| `gocker restart blog` | Stops an app and starts it again |

`gocker help <command>` explains each one with an example. Add `--json` to get the raw answer for scripts.

## The whole panel in a terminal

```sh
gocker tui
```

It works with keys or the mouse, on the server itself and from your own computer.

![gocker tui: the same apps in a terminal](terminal.webp)

## Reach a database from your computer

```sh
gocker connect shop-db
```

This opens an address on your computer, such as `127.0.0.1:5432`, for DBeaver, TablePlus or psql. No port is opened to the internet, and it ends when you press Ctrl+C.

## Publish from GitHub Actions

Turn off **Publish new code by itself** in the app, and let your pipeline decide after the tests. The step fails when the new version does not go live.

```yaml
- name: Publish
  env:
    GOCKER_URL: https://panel.example.com
    GOCKER_TOKEN: ${{ secrets.GOCKER_TOKEN }}
  run: gocker deploy blog --commit ${{ github.sha }}
```

The runner needs the `gocker` program, and your pipeline has to reach the panel. If your panel is private, leave automatic publishing on: Gocker asks GitHub for new commits by itself.

## The API

The panel and the command line use the same HTTP API as your own programs can. [The API reference](https://github.com/boracomet/gocker/blob/main/docs/API.md) lists every address.
