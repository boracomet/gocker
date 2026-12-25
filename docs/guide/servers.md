---
title: Several machines
short: Servers
description: Run apps on several servers from one panel, move them with their data, share visitors among copies, and keep a standby panel.
---
One panel can look after the computer at home and all the servers you rent.

## Add a server

Open **Servers → Add a server** and type its address, the account and the password. The server needs only SSH, and Docker for containers.

- Gocker shows the fingerprint of the server before it sends anything. Compare it with the one your provider shows.
- The password is used once, to leave a key there. It is not stored.
- When Docker is missing, Gocker offers to install it. It puts no program of its own on the server.

Gocker looks at the disk, the memory and the processor of every server, and warns you before one is full, as it does for its own machine. You also hear when a server cannot be reached, or when Docker on it stopped. The limits are under **Resources**, at “Warn me when”.

## Move an app

Open the app and choose **Move to another machine**. It goes there with its data and stands still while the data is copied. The old data is kept until you delete it.

Visitors can go straight to that server, or keep coming through the panel's machine.

### When visitors go straight to a server

Gocker puts a small web server there, [Caddy](https://caddyserver.com). It goes on working while the panel is away.

- Once a month Gocker looks for a newer version, at night by the clock of the panel's machine. If it is more than a week late, for example because the panel sleeps at night or this server is new to it, it does so at any hour. The sites are away for some seconds while it changes. The certificates stay, and when the new one does not start, the old one goes on. The page of the server shows which version runs.
- If somebody removes it, the panel puts it back within a minute or so.
- It gets and renews the certificates by itself. Once a day the panel looks at them and tells you before one runs out.
- It keeps blocked addresses and closed countries out too. [Security](security.md) says what works there and what does not.

## Reach your servers from your phone and laptop

SSH, a database or an admin page on a server can be opened from your own devices without a port to the internet. Your devices go through the tunnel of the panel, and one tunnel is enough for all servers. A server can also have a tunnel of its own, which works when the panel's machine is off. How it works stands under [Private access](private-access.md).

## A server that is gone

A server was cancelled or its disk broke? Delete its apps as usual. Gocker sees that the server does not answer and asks whether to forget the app. Then you can remove the server. Bring the data back from [a backup](backups.md) into a new app.

## Data of deleted apps

When you delete an app without its data, the data stays on the disk. The owner finds it under **Resources**, to delete it or to copy it into another app.

## Several copies of an app

Under **How many copies run** an app gets more copies, and with **Run on several machines** they spread over your servers. The copies share the visitors, and when one stops, the others answer.

This is for apps that keep their data elsewhere, such as in a database. All visitors still come in through the panel's machine unless you let them go directly to a server.

## Let a strong machine build

Making a version needs much more memory than running it. Under **Where new versions are made** you can choose a strong machine for that, and a small server only gets the finished version.

## A standby panel

A second Gocker can wait for the panel's machine to fail and take over with your people, settings and keys.

1. Add the second machine under **Servers**.
2. Install Gocker on it, but do not create an account there.
3. In the first panel open **Settings → Panel** and choose **Set up a standby panel**.
4. Choose how long the silence has to last before it takes over, or that only you decide.

To make it take over now, run this on the standby:

```sh
sudo gocker takeover
```

> The standby holds the panel, not the data of your apps. An app that ran only on the failed machine waits for it to come back. Whoever is root on the standby can read the secrets of the panel.

## Move the panel to another computer

You tried Gocker at home and now you want a real server. Open **Settings → Panel → Move the panel to another computer**. Gocker packs the panel, your apps and their data into one encrypted file.

On the new computer install Gocker, choose **I am moving from another computer** and give it the file. The old panel rests from then on. If you change your mind, this wakes it up:

```sh
sudo gocker wake
```
