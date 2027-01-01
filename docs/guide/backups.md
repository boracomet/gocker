---
title: Backups
short: Backups
description: Daily backups of the panel, app data and running databases, encrypted copies in S3 storage or over WebDAV, SFTP and FTPS, and PostgreSQL back to any second.
---
Open **Backups** in the panel. **Back up now** makes backups at once: of everything, or only of what you tick. They are made one after the other, so only one app pauses at a time. **Regularly, by itself** does it from then on, once a day or every few hours.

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

## Regularly

Tick what is copied, and leave **New apps too** on: then a database that you add next month is in the backup as well. Apps that keep data and are in no such backup are named on the page, and the security check counts them.

Under **How often** you choose once a day, or every 12, 6, 3, 2 hours or every hour. With several a day, about half of the backups that are kept are the newest, and the others are one for each day before. So 24 backups made every hour cover the last twelve hours and the twelve days before.

- An app pauses for a moment each time its files are copied. Databases from the ready-made apps (PostgreSQL, MySQL, MariaDB and MongoDB) go on working.
- For a PostgreSQL database, [Back to any moment](#back-to-any-moment) is finer than any schedule and needs no pause.

When the server of an app does not answer at that hour, Gocker tries again for three hours and then tells you.

## A copy somewhere else

Backups on the same disk are lost when the disk breaks. Press **Connect a storage** and enter one of these:

- **Any storage that speaks S3.** Choose your provider in the list and Gocker fills in the address: Amazon, Cloudflare R2, Backblaze B2, Hetzner, DigitalOcean, Google, Wasabi, Scaleway, OVHcloud, Akamai, Vultr, Storj or Supabase. For another one, such as MinIO or the Garage from Gocker's own catalogue on another server, choose **Another one that speaks S3** and type its address.
- **WebDAV**, such as Nextcloud, ownCloud or a network storage. Copy the address from its settings; Gocker writes `davs://` in front of it instead of `https://`. In Nextcloud it looks like `davs://cloud.example.com/remote.php/dav/files/ada`. Make an app password there and use that one.
- **SFTP**, such as a network storage at home, a rented storage box or another server: `sftp://nas.example.com`. Sign in with a password or paste a private key, all of the file. A key must not have a passphrase, because Gocker uses it at night.
- **FTPS**, which is FTP with encryption: `ftps://ftp.example.com`. FTP without encryption shows your password to everybody on the way, so Gocker does not offer it.

Put the port behind the name when it is not the usual one, for example `sftp://nas.example.com:23`.

A computer at home often proves itself with a key or a certificate that it made itself. Gocker then shows you its fingerprint first, and later sends nothing to one with another fingerprint.

For Google, open **Cloud Storage → Settings → Interoperability** and create an HMAC key there; that is the access key and the secret key.

Copies are encrypted with a passphrase before they leave your machine.

Write the passphrase down. Without it nobody can open the copies, and neither can we.

### Several places

Press **Connect another place** to send copies to up to ten places, for example to a storage in the cloud and to the network storage at home. Under **What goes there** you choose for each of them whether the panel, all apps or only some of them go there. Each place has its own passphrase and its own number of copies, and while one cannot be reached the others go on.

### When a storage does not answer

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

### The old machine is gone

If your copies lie in a storage elsewhere, the new machine needs nothing else. Install Gocker there and open its first page. Choose **The old machine is gone, my backups are in a storage**, and enter the storage and the passphrase. Gocker shows what it finds, and one button brings back the panel and then every app with its data. You sign in with your old account.

- What comes back is as old as the newest copy of each app.
- An app whose copy cannot be read is named, and you can try it again. Its copies in the storage are kept until its data is back.
- DNS records you look after yourself have to lead to the new machine.
- Do not switch the old machine on again. Two panels would then look after the same names.

### From a file

For an encrypted backup, set its passphrase in `GOCKER_BACKUP_PASSPHRASE`. Code you sent as a folder comes back with it. The copy that Gocker makes by itself before an update leaves that code out.

The panel is then as it was on the day of the backup. It does not know a server that you opened at a company after that day, and that server goes on costing money. Look at the company's own page.

## Back to any moment

Somebody deleted the wrong rows at 14:33? Take a PostgreSQL database back to 14:32 instead of last night. Turn it on under **Back to any moment** and choose how many days to keep, up to 30.

- It works with PostgreSQL 13 or newer from the ready-made apps.
- The moment is set up in a copy first, away from the database in use.
- These moments stay on the panel's machine, and the last minute may be missing. Keep the daily backups as well.

## Real data for tests

Tests find more with real data, but real data is about real people. Open the settings of a PostgreSQL, MySQL or MariaDB database that you use for tests. Under **Data for tests**, choose the database whose last backup it shall be filled from, and write the commands that take out or replace what nobody should see:

```sql
UPDATE users SET email = 'user' || id || '@example.com', phone = NULL;
DELETE FROM api_keys;
```

The live database is not asked and not slowed down. If one of your commands fails, the test database gets back what it held before. If even that is not possible, Gocker stops it, so that nobody reads personal data by accident. With **Again after every new backup** the data is fresh every morning.

Good to know:

- Both databases must have the same name inside, as in `POSTGRES_DB` or `MYSQL_DATABASE`, because your commands work on that one. From a PostgreSQL server with several databases only this one is taken, with the names of its users. A backup of MySQL or MariaDB that holds several is refused.
- Your commands decide what is taken out. Gocker does not look for personal data by itself, so check the result once, and again when the live database gets new tables.
- While the data is loaded and your commands run, the real data is in the test database for a moment.

## Take an app with you

Gocker should never be the reason why you stay. In the settings of an app that runs in a container, press **Download as a package**. You get one .zip file with a compose file, the variables, the stored data and the images that were built here. Apps that its variables lead to, such as its database, come along.

On any computer with Docker, unpack it and follow the README inside: it is three commands, and Gocker is not needed. Apps with data stop for a moment while they are copied.

> Passwords and keys stand in the package in readable form. That is why only a person who typed the password gets it, never an API key. Domains and certificates are not in it.

## Copies of your repositories

Your code usually lies on GitHub only. Gocker can keep a second copy of it on this machine, for the day an account is locked or somebody deletes the wrong thing. This is an extension: it is off at first, and while it is off nothing of it runs.

Open **Extensions → Copies of your repositories** and turn it on. Choose all connected repositories or only some, how often, and the folder. A folder on another disk also helps when the disk of the panel breaks. Gocker needs the program `git` for this.

- Each copy holds every branch and tag with the whole history. Only what is new is downloaded, one repository after the other.
- When a branch is deleted or its history rewritten on the Git server, the copy follows, and the state before stays in it.
- When a repository is deleted there or disconnected here, its copy stays until you delete it yourself.
- **Get it back** shows the commands for this machine, and **Download** gives you everything as one file. On any computer, `git clone` works with that file as with an address.

Issues, pull requests and settings of GitHub are not part of a repository, and neither are large files kept with Git LFS. So they are not in the copy. The copies are also not in the backup of the panel, and they do not move along to another computer: Gocker makes them again there.

When Gocker stops because less than 1 GB is free, or the disk with the folder is not connected, the page says so. After three failures in a row you get [a message](messages.md).
