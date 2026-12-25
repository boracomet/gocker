---
title: Backups
short: Backups
description: Daily backups of the panel, app data and running databases, encrypted copies in S3 storage or over SFTP, and PostgreSQL back to any second.
---
Open **Backups** in the panel. **Back up now** makes one at once, and **Every day, by itself** does it from then on.

## What is in a backup

| Backup of | Holds |
|---|---|
| The panel | Settings, people, the list of apps with their variables, the encryption key, and the code you sent as a folder or a zip file |
| An app | Its storage folders. The app stops for a moment while they are copied |
| A database of its own | Its data, saved while the database keeps running |

A database of its own is PostgreSQL, MySQL, MariaDB or MongoDB from the ready-made apps, or an app from the official image (`postgres`, `mysql`, `mariadb`, `mongo`) whose only storage folder is that of the database. A database inside a compose project is copied together with the other folders of the project, so the whole project stops for as long as that takes.

Accounts that you made yourself inside MySQL, MariaDB or MongoDB are not in the backup of such a database. The main account comes from the variables of the app. After a restore on a new machine, make the others again.

> A panel backup you download contains the encryption key. Guard it like a password.

The daily backup takes up to 200 MB of code you sent, the smallest first, and names the apps whose code did not fit. Keep those folders yourself, or use `gocker backup panel-backup.tar.gz`, which takes all of it. Code from a repository is not in the backup, because it comes from there again.

Data that an app keeps outside its storage folders is not included. Add storage at that place first, in the app under **Settings → Storage that stays**.

## Every day

Tick what is copied each day, and leave **New apps too** on: then a database that you add next month is in the backup as well. Apps that keep data and are in no daily backup are named on the page, and the security check counts them.

When the server of an app does not answer at that hour, Gocker tries again for three hours and then tells you.

## A copy somewhere else

Backups on the same disk are lost when the disk breaks. Press **Connect a storage** and enter one of these:

- Any storage that speaks S3.
- Any computer with SFTP, such as a network storage at home, a rented storage box or another server. Write its address as `sftp://nas.example.com`, with the port behind it when it is not 22, and a user name with a password. Gocker shows the fingerprint of that computer first, and later refuses to send anything to one with another fingerprint.

Copies are encrypted with a passphrase before they leave your machine.

Write the passphrase down. Without it nobody can open the copies, and neither can we.

When the storage cannot be reached, Gocker tells you once and keeps trying as long as the backup is on your machine.

## Test them

Turn on **Try the backups once a week**. Gocker then opens the newest backup without touching anything in use, and tells you when it does not work. This reads the files on your machine, not the copies elsewhere.

For those, turn on **Open the newest copy once a month** in the settings of the storage, or press **Try it** beside a copy. Gocker downloads it, opens it with the passphrase and reads it to the end. Some storages charge for downloads, so this is off until you want it.

## Bring data back

Choose a backup in the list and press **Restore**. Gocker saves the present data first, so you can change your mind.

To bring back a whole panel on a new machine, install Gocker there, stop it and restore the file:

```sh
sudo gocker service stop
sudo gocker restore panel-backup.tar.gz
sudo gocker service start
```

For an encrypted backup, set its passphrase in `GOCKER_BACKUP_PASSPHRASE`. Code you sent as a folder comes back with it. The copy that Gocker makes by itself before an update leaves that code out.

The panel is then as it was on the day of the backup. It does not know a server that you opened at a company after that day, and that server goes on costing money. Look at the company's own page.

## Back to any moment

Somebody deleted the wrong rows at 14:33? Take a PostgreSQL database back to 14:32 instead of last night. Turn it on under **Back to any moment** and choose how many days to keep, up to 30.

- It works with PostgreSQL 13 or newer from the ready-made apps.
- The moment is set up in a copy first, away from the database in use.
- These moments stay on the panel's machine, and the last minute may be missing. Keep the daily backups as well.
