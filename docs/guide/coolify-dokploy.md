---
title: Move from Coolify or Dokploy
short: From Coolify or Dokploy
description: Convert a whole Coolify or Dokploy server into a Gocker server with its apps, databases, data, addresses and certificates. One click brings everything back.
---
Gocker can take over a server that runs Coolify or Dokploy, with everything on it. Nothing old is deleted, and one click brings the old panel back.

## Convert the whole server

This works when the old panel runs on the same machine. You need Gocker 0.3.1 or newer.

1. [Install Gocker](install.md) beside the old panel. It leaves ports 80 and 443 alone while the old panel uses them.
2. In the panel choose **New app → Bring them over → Convert this server**.
3. Press **Show my apps**. Gocker makes itself a key in the old panel, reads your apps there and measures their data.
4. Look at the list. Everything comes along unless you take the tick away. Gocker says what cannot come and why.
5. Start. Gocker asks for your password first.

### What happens then

| Step | Your sites |
|---|---|
| Everything is prepared here | Stay online |
| The old apps stop, their data is copied, the new ones start | Are away for a moment |
| Every address is checked the way a visitor would open it | Are back, with the same addresses and passwords |

With five small apps and 50 MB of data the sites were away for 10 seconds coming from Coolify 4.7.13, and for 16 seconds coming from Dokploy 0.31.13. More data takes longer. The page shows how long it was.

Apps go on with the very version that ran before, so nothing has to be built first.

Scheduled tasks come along since Gocker 0.3.2, with their command, time and service. They follow the clock of the machine Gocker runs on. One that does not fit here is named with its time, so that you can add it yourself.

### Before you start

- The data is copied, so the disk needs room for a second copy, and 1 GB has to stay free. Gocker checks this first.
- Containers you started by hand stay where they are. If visitors reached them through the old panel's web server, their addresses stop working. Gocker names them before it starts.
- A private repository has to be connected under **Code** before its next version.

### Bring everything back

Press **Bring everything back**, and the old panel and its apps start again as they were. What was written since the switch, such as new orders or comments, stays in Gocker and does not go back.

### When you are sure

Wait a few days and make [a backup](backups.md). Then say that all is well, and Gocker shows the commands that delete the old panel. It never runs them itself, and it leaves out folders and storage that something still uses.

## Bring apps one by one

Is the old panel on another machine? Choose **New app → Bring them over**, type the address of the old panel and an API key from there. Gocker only reads, and the key is not stored.

You then choose the apps. Variables, domains and scheduled tasks come along. Everything in the old panel keeps running until you switch it off yourself.

### Let Gocker copy the data

Add the old machine under **Servers** first, then look at its apps. Gocker finds their containers there and copies the data when you press **Copy the data**. Nothing of the old apps is changed or stopped. To read stored files, Gocker starts a small helper container there that can only read, and removes it right after.

| What is stored there | How it comes |
|---|---|
| PostgreSQL, MySQL, MariaDB, MongoDB | The old database writes its data out while it runs, the new one reads it |
| Files of an app | Copied while the old app runs. The app here stands still meanwhile |
| Redis and Valkey made in the old panel | Not copied. They begin empty |
| Another database inside an app, such as Redis or ClickHouse | Only after you stopped it on the old machine. A copy of a running one could be damaged |

An app with several containers gets its files first. Its databases come after you published the app here, because the new database has to run for that.

Files that change at the very moment they are copied can arrive damaged, above all an SQLite database. Stop such an app on the old machine before the last copy.

**Shortly before you change the DNS records, copy once more.** What the old apps wrote in between comes along then. This replaces what the apps have stored here, so Gocker asks first. It also asks before a first copy when you published the apps here already, and stops to ask when you publish them while the copy still waits. You find it again under **New app → Bring them over**.

When a copy breaks off, the page says so, and whether the data here may be incomplete. Copy again then. The same holds when Gocker was restarted in between.

This needs the right to run things on the machines themselves, which administrators have.

### Copy it yourself

When the old machine is not in the list of servers, you get the commands to copy the data by hand.

> Scheduled tasks run here as soon as the app does. Switch them off in the old panel then, or they run twice.
