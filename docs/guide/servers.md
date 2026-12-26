---
title: Several machines
short: Servers
description: Run apps on several servers from one panel, open a server at a company, move them with their data, share visitors among copies, and keep a standby panel.
---
One panel can look after the computer at home and all the servers you rent.

## Add a server

Open **Servers → Add a server** and type its address, the account and the password. The server needs only SSH, and Docker for containers.

- Gocker shows the fingerprint of the server before it sends anything. Compare it with the one your provider shows.
- The password is used once, to leave a key there. It is not stored.
- When Docker is missing, Gocker offers to install it. It puts no program of its own on the server.

## Open a new server at a company

You need no server yet, only an account at a company that rents them out. Under **Servers → Open a new server** Gocker orders one there and sets it up. It works with Akamai (Linode), Amazon EC2 and Lightsail, DigitalOcean, Exoscale, Gcore, Google Cloud, Hetzner, IONOS, Microsoft Azure, Oracle Cloud, OVHcloud, Scaleway, UpCloud and Vultr.

1. Choose the company. The page shows step by step how to make a key there. It is kept encrypted on the panel's machine.
2. Choose a place and a size. The prices come from the company for your account.
3. Look at everything once more, with the price for a month, and confirm. If the price has changed in the meantime, Gocker asks again.

Gocker waits until the server answers, checks that it is the one you ordered, installs Docker and puts it into your list. You can close the page meanwhile.

> The company sends you the bill, not Gocker. A server costs money until you delete it, also while it is switched off.

To delete it, open the server in the list and choose to delete it at the company. Everything on it is gone for good then, so move its apps or back them up first. Gocker deletes what it ordered. Snapshots, extra disks and reserved addresses that you added at the company stay there and may go on costing money. Look at the company's own page afterwards. **Only take it out of Gocker** leaves the server running, and the bill too.

This part was built from the documentation of the companies and tested against copies of their interfaces, not with real accounts. Begin with a small server.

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
- It counts the visits of each app: how many, how fast, how many went wrong, never who. The page **Visits** and the warnings about errors and slow answers use these figures. They arrive about every 10 seconds while somebody visits, and otherwise once a minute. The page says up to when they are complete.
- While the panel is away the server goes on counting and keeps the figures for about two days. The panel fetches them when it is back, without the single pages. What is older, and the time in which nobody counted, stands in the curves as a gap and never as zero.
- When the web server there is restarted, the visits of the last 10 seconds can be lost, or of the last minute while the panel is away. More than 3,000 requests in one second are not all counted.

## Reach your servers from your phone and laptop

SSH, a database or an admin page on a server can be opened from your own devices without a port to the internet. Your devices go through the tunnel of the panel, and one tunnel is enough for all servers. A server can also have a tunnel of its own, which works when the panel's machine is off. How it works stands under [Private access](private-access.md).

## A server that is gone

A server was cancelled or its disk broke? Delete its apps as usual. Gocker sees that the server does not answer and asks whether to forget the app. Then you can remove the server. Bring the data back from [a backup](backups.md) into a new app.

## Data of deleted apps

When you delete an app without its data, the data stays on the disk. The owner finds it under **Resources**, to delete it or to copy it into another app.

## Several copies of an app

Under **How many copies run** an app gets more copies, and with **Run on several machines** they spread over your servers. The copies share the visitors, and when one stops, the others answer.

A background worker without a page can run several times too. It must be able to share its work, as programs that take tasks from a queue do. Otherwise every copy does the same work again.

### Copies by load

With a number under **Up to, when they are busy**, Gocker itself decides how many copies run between the two numbers.

- It adds a copy when the app uses more than 75% of its processor or memory limit for 2 to 3 minutes. Without a processor limit, one core of the machine counts for each copy. When the app already uses most of the machine's processor, no copy is added, because it would not help.
- It takes a copy away after 10 quiet minutes, when the others would still stay below 50%. The copy gets no new visitors and has 10 seconds to finish its requests.
- It changes one copy at a time, and none during a new version, a trial, a move or a backup.
- When the machine does not have enough free memory for one more copy, none is added and the activity list says so.

The page of the app shows how many run and why. This works for apps on one machine.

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
