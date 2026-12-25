---
title: Backups
short: Backups
description: Daily backups of the panel, app data and running databases, encrypted copies in S3 storage, and PostgreSQL back to any second.
---
Open **Backups** in the panel. **Back up now** makes one at once, and **Every day, by itself** does it from then on.

## What is in a backup

| Backup of | Holds |
|---|---|
| The panel | Settings, people, the list of apps with their variables, the encryption key, and the code you sent as a folder or a zip file |
| An app | Its storage folders |
| A database | Its data, saved while the database keeps running |

> A panel backup you download contains the encryption key. Guard it like a password.

The daily backup takes up to 200 MB of code you sent, the smallest first, and names the apps whose code did not fit. Keep those folders yourself, or use `gocker backup panel-backup.tar.gz`, which takes all of it. Code from a repository is not in the backup, because it comes from there again.

Data that an app keeps outside its storage folders is not included. Add storage at that place first, in the app under **Settings → Storage that stays**.

## A copy somewhere else

Backups on the same disk are lost when the disk breaks. Press **Connect a storage** and enter any storage that speaks S3. Copies are encrypted with a passphrase before they leave your machine.

Write the passphrase down. Without it nobody can open the copies, and neither can we.

## Test them

Turn on **Try the backups once a week**. Gocker then opens the newest backup without touching anything in use, and tells you when it does not work.

## Bring data back

Choose a backup in the list and press **Restore**. Gocker saves the present data first, so you can change your mind.

To bring back a whole panel on a new machine, install Gocker there, stop it and restore the file:

```sh
sudo gocker service stop
sudo gocker restore panel-backup.tar.gz
sudo gocker service start
```

For an encrypted backup, set its passphrase in `GOCKER_BACKUP_PASSPHRASE`. Code you sent as a folder comes back with it. The copy that Gocker makes by itself before an update leaves that code out.

## Back to any moment

Somebody deleted the wrong rows at 14:33? Take a PostgreSQL database back to 14:32 instead of last night. Turn it on under **Back to any moment** and choose how many days to keep, up to 30.

- It works with PostgreSQL 13 or newer from the ready-made apps.
- The moment is set up in a copy first, away from the database in use.
- These moments stay on the panel's machine, and the last minute may be missing. Keep the daily backups as well.
