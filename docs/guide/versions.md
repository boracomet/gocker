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

## Several apps in one repository

Give each app its folder under **Settings → Folder**, for example `apps/web`. New code is then published by itself only for the apps it changes. The others say **Not needed** in their list of versions, and nothing is built or restarted for them. Only the newest of these entries stays, so that the list keeps the versions you can go back to.

An app of a JavaScript workspace, or one with a compose file, can use the whole repository. So Gocker publishes it for every change until you name the folders it needs, for example `packages/shared`, under **Settings → Folders this app is built from**. Files at the top, such as the lock file, always count.

A commit with `[skip ci]` in its first line is not published by itself either. **Publish newest code** always makes a new version.

## Newer images

An app from an image or a ready-made app keeps exactly the content it was published with. Once a night Gocker asks the registry whether something newer stands behind the same name, for example a repaired `postgres:18`. It downloads nothing for that. When there is something, you see it on the app and get one message. Press **Publish the newer image** when it suits you.

To leave that to Gocker, turn on **Publish newer images by itself** in the settings of the app. It is off at first. An app that stores data is backed up before, and without a backup nothing is changed. Then it is a version like every other: approval and quiet times count, and when it does not work, the old one stays. Gocker does not try the same image twice, also when it could not be downloaded; you get a message then and can press the button later. When you go back to the version before, Gocker leaves it at that until the next image.

A name like `latest` can also bring a new main version. A database cannot open its old data with that, so Gocker renews one by itself only when its image names the main version, like `postgres:18`. When a ready-made app comes with a later version in a new Gocker, the app offers it; you decide.

Gocker does not ask about apps with a compose file, images with a checksum in their name and apps that are stopped. When a registry does not answer, it asks again the next night.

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
- **Always a second person:** nobody approves a version they asked for themselves. Everybody who manages the app can switch this on. Only an owner or an administrator can switch it off, with their password.

When code comes from a push, Gocker does not know who sent it. It shows the author of the newest commit beside the button, but it does not stop that person from approving. If nobody may do both, protect the branch on your Git server, so that code only gets there after somebody else looked at it.

You can also keep evenings, weekends or holidays quiet. New code is built during that time and goes live at the end. Going back is always possible.

## A preview for every pull request

Gocker can give every open pull request its own app with its own address. It follows the branch, and when the request is closed, the preview is deleted with its data. This works with GitHub, GitLab and Gitea.

Turn it on in the app under **Settings → Previews**. Secrets and the way to your live database stay out unless you allow them, and pull requests from forks get no preview.

## Show on GitHub or GitLab how it went

People who review a pull request need no account in your panel. Open the repository under **Code** and turn on **Marks on commits**. Your Git server then shows beside every commit whether its version is on its way, live or failed, with a link to the app. A rule for a branch can wait for the mark: it is called `gocker/shop` for the app *shop*, and `gocker/shop/preview` for its previews. A pull request that gets no preview, such as one from a fork, gets no mark either. So let a rule wait for `gocker/shop/preview` only when every request there gets a preview, or it waits forever.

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
