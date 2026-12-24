---
title: Configuration
short: Configuration
description: Where Gocker keeps its data, the environment variables it reads, how to use PostgreSQL, and the commands for the service.
---
You can run Gocker without changing anything here. Most settings are in the panel; these are the ones the program reads when it starts.

## Environment variables

| Variable | Default | What it does |
|---|---|---|
| `GOCKER_ADDR` | `127.0.0.1:7878` | Where the panel listens |
| `GOCKER_DATA` | See below | The folder with everything Gocker stores |
| `GOCKER_DB` | A file in the data folder | Keeps the data in PostgreSQL: `postgres://name:password@host/database` |
| `GOCKER_HTTP`, `GOCKER_HTTPS` | `:80`, `:443` as a service; else `127.0.0.1:8080`, `off` | Where your apps answer |
| `GOCKER_HTTPS_PORT` | `443` | The port visitors use for https, when it is another one |
| `GOCKER_FRONT` | Empty | Addresses of web servers that pass visitors on to Gocker, such as `127.0.0.1, 10.0.0.0/8` |
| `GOCKER_SECRET` | A key file in the data folder | A passphrase that protects stored secrets |
| `GOCKER_ALLOW_PRIVATE_GIT` | Empty | `1` lets Gocker fetch code from a Git server in your own network |
| `GOCKER_BACKUP_PASSPHRASE` | Empty | For `gocker restore` with an encrypted backup |

## The data folder

| System | Installed for the machine |
|---|---|
| Linux, macOS | `/var/lib/gocker` |
| FreeBSD | `/var/db/gocker` |
| Windows | `C:\ProgramData\Gocker` |

When Gocker runs only for you, it uses your own configuration folder instead.

## SQLite or PostgreSQL

The panel's own data sits in one SQLite file. To use PostgreSQL, set `GOCKER_DB` and start Gocker again. What is in the file moves there at that start.

## The service

| Command | What it does |
|---|---|
| `gocker service install` | Runs in the background and starts with the machine |
| `gocker service status` | Shows whether it runs |
| `gocker service restart` | Starts it again |
| `gocker service enable`, `disable` | Starts with the machine, or not |
| `gocker service uninstall` | Removes the service, not the data |

Use `sudo`, or PowerShell as administrator, when Gocker was installed for the machine.

## When somebody is locked out

| Command | What it does |
|---|---|
| `gocker setup-token` | Shows the first sign-in address again |
| `gocker reset-password <email>` | Gives somebody a new password |
| `gocker disable-2fa <email>` | Turns off two-step sign-in for somebody |
| `gocker firewall off` | Opens every port again |

## Logs and measurements

Under **Settings → Logs and numbers** Gocker sends the logs of your apps and the activity list to Loki or syslog, and Prometheus can read its measurements.
