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
| `gocker status` | Your machines, your apps, open warnings and the security score |
| `gocker apps` | Lists your apps |
| `gocker create shop .` | Makes an app from the folder you are in |
| `gocker create shop . --dir apps/web` | The same for one app of a project that holds several |
| `gocker create shop-db --template postgres` | Makes a database or another ready-made app |
| `gocker deploy blog` | Puts the newest code online and follows the log |
| `gocker logs blog` | Shows what an app writes, live |
| `gocker versions blog` | Lists the versions |
| `gocker rollback blog` | Goes back to the version before |
| `gocker promote shop-test shop` | Puts the version you tried in one app live in another |
| `gocker approve blog` | Lets a version go live that waits for approval |
| `gocker run blog npm run migrate` | Runs a command once, beside the live version |
| `gocker domain blog www.example.com` | Adds a domain; without the name it lists them |
| `gocker env blog set API_KEY --secret` | Asks for a value and stores it as a secret |
| `gocker share blog` | Gives the app a temporary address |
| `gocker access blog --password` | Only people who know the password get in |
| `gocker maintenance blog --on` | Shows your own page instead of the app |
| `gocker restart blog` | Stops an app and starts it again |
| `gocker export > panel.yaml` | Writes the state of the panel as a file |
| `gocker apply panel.yaml` | Shows the difference to such a file, then changes the panel |

`gocker help <command>` explains each one with an example. Add `--json` to get the raw answer for scripts.

With several servers, `gocker create shop . --on berlin` chooses where the app runs. `--memory`, `--cpu` and `--storage` set its limits and the folders that are kept.

An app with several containers writes one log together. `gocker logs shop --service worker` shows one of them, and `--copy 2` another copy of an app that runs several times.

## Run a command once

```sh
gocker run blog npm run migrate
```

The command runs in a fresh container of the live version, with its variables and storage. Visitors do not notice it, and the container is gone afterwards. You see what it writes, and `gocker` ends with the same exit code, so a script can stop when it failed.

Put the line in quotes when it holds signs such as `&&` or `$NAME`. The command cannot ask questions, and it ends when you press Ctrl+C or the connection breaks. Gocker also stops it before the app is deleted or moved, or its stored data is backed up or restored, so do not start a long one shortly before a backup. For an app with several containers use the terminal on its page.

You need the right to change the app and a key with full control, because such a command can read everything the app can.

To run something before every new version, set **Command before a new version** in the app's settings instead.

## Try a version first

```sh
gocker deploy blog --trial
gocker trial blog --percent 10
gocker trial blog --open
```

The first command starts the new version beside the live one and only people with its link get it. The second gives it to a tenth of your visitors, and the third to everybody. `gocker trial blog --end` takes it back.

## What an app knows about itself

Every version gets its number in `GOCKER_VERSION` and, when it comes from Git, its commit in `GOCKER_COMMIT`. A preview also gets the number of its pull request in `GOCKER_REQUEST`. A variable of your own with the same name wins. Apps with a compose file do not get them.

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

## Keep the panel in Git

```sh
gocker export > panel.yaml
gocker apply panel.yaml
```

The first command writes projects, apps, limits, domains, tasks, variables and checks into one file. Of secrets it has only the names. The second one compares the file with the panel, shows the difference and asks before it changes anything. Use it to review changes in Git, or to set up a second panel the same way.

In a pipeline add `--yes`. Without it nothing is changed, and the step fails when the panel differs from the file. What the file does not name stays; `--delete` takes away domains, tasks, variables, storage and checks that are missing in it, never an app or its data.

[Everything the file can say](https://github.com/boracomet/gocker/blob/main/docs/APP-FILE.md#a-file-for-the-whole-panel)

## The API

The panel and the command line use the same HTTP API as your own programs can. [The API reference](https://github.com/boracomet/gocker/blob/main/docs/API.md) lists every address.
