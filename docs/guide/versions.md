---
title: Versions, previews and going back
short: Versions
description: How new versions go live without a gap, how to go back in seconds, try a version with a few visitors, ask for approval and preview pull requests.
---
Every change to your code becomes a version with a number. Visitors move to a new version only after it answers. If it does not start, the one that works stays online.

## Go back

Open the app, choose **Versions** and press **Go back** next to the version you want. This takes seconds, because the old version is still there and nothing is built again.

```sh
gocker versions blog
gocker rollback blog 12
```

Without a number, `gocker rollback` takes the newest earlier version.

![The versions of an app](versions.webp)

> Going back changes the code, not the data. If a version has changed your database, bring the data back from [a backup](backups.md).

## Publish by hand

New code goes live by itself. To decide yourself, open **Settings** of the app and turn off **Publish new code by itself**. Then press **Publish newest code** when you are ready, or let [your pipeline](command-line.md) do it.

## Only publish releases

Some teams mark a finished version with a Git tag such as `v1.4.0`. Write `v*` under **Only new Git tags**, when you create the app or later in its **Settings**, and the app follows these tags in place of the branch. A new tag goes live by itself; commits without one do nothing.

The highest version number counts, so a correction of an older line, such as `v1.3.9` after `v1.4.0`, does not replace the newer one. Trial versions such as `v2.0.0-rc1` are left out, unless the pattern names them: `v*-rc*`. Deleting a tag takes nothing offline.

When you turn it on later, nothing is published yet. Press **Publish newest code** to get the newest tag that is there already.

## Tell Gocker when a version works

Gocker waits until the app answers on its port. An app can also have a page that says whether everything is fine, such as `/healthz`. Write it under **Settings → Health page**, and a version only goes live when that page works.

Some apps prepare a lot when they start. If one runs but does not answer after 90 seconds, Gocker says so in the log of the version and waits up to 10 minutes. Cancel it there if the port is wrong. An app that keeps data, or has several containers, is offline during that time: the version before it had to make room.

If Gocker itself is restarted while it makes a version of new code, it makes that version again by itself.

## Show a new version to a few visitors first

Press **Try the newest version first?** on the app. The new version then runs beside the live one, and you choose:

- only people with a link see it,
- certain IP addresses always see it, for example your office,
- or a share of all visitors gets it.

The panel compares requests, errors and answer times of both. Then open it for everybody or take it back. This is for web apps on the panel's own machine that keep no data in their own folders.

## Ask somebody first

Under **Settings → Approval and quiet times** you decide what has to happen before a version goes live:

- **Nobody** has to agree. This is the default.
- **Somebody who manages the app** agrees to new code.
- **Always a second person:** nobody approves a version they asked for themselves.

You can also keep evenings, weekends or holidays quiet. New code is built during that time and goes live at the end. Going back is always possible.

## A preview for every pull request

Gocker can give every open pull request its own app with its own address. It follows the branch, and when the request is closed, the preview is deleted with its data. This works with GitHub, GitLab and Gitea.

Turn it on in the app under **Settings → Previews**. Secrets and the way to your live database stay out unless you allow them, and pull requests from forks get no preview.

## Show on GitHub or GitLab how it went

People who review a pull request need no account in your panel. Open the repository under **Code** and turn on **Marks on commits**. Your Git server then shows beside every commit whether its version is on its way, live or failed, with a link to the app. A rule for a branch can wait for the mark: it is called `gocker/shop` for the app *shop*, and `gocker/shop/preview` for its previews.

GitHub asks for one more permission the first time; the panel leads you there. A token for GitLab needs `api`, one for Gitea `write:repository`. Everybody who can see the repository also sees the addresses of its previews.

## A copy for tests

**Make a copy** gives you a second app with the same settings. Change whatever you like there; the first one stays as it is.

## Put live what you tested

When the test app uses the same repository, its version can go live as it is. Open the test app, choose **Versions** and press **Put live in another app** next to the version. Nothing is built again, so visitors get exactly what you tried. The live app keeps its own variables, addresses and data, and its rules for approval count here too. You need the right to manage both apps.

```sh
gocker promote shop-test shop
```

Turn off **Publish new code by itself** in the live app, or new code gets there on its own way.

> Tools for web pages often write addresses into the pages while they are built, for example variables that begin with `VITE_` or `NEXT_PUBLIC_`. These stay as they were in the test app. Gocker names the variables that differ before you confirm.
