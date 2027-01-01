---
title: Install Gocker
short: Install
description: One command installs Gocker on Linux, macOS, FreeBSD and Windows. How to open the panel for the first time, update it and remove it.
---
One command installs Gocker, and the same command updates it later. It takes a minute, and you need no account anywhere.

## Linux, macOS and FreeBSD

```sh
curl -fsSL https://github.com/boracomet/gocker/releases/latest/download/install.sh | sudo sh
```

With `sudo sh` Gocker runs as a system service and answers on ports 80 and 443. On your own computer leave out `sudo`, then it runs only for you.

- Already signed in as root? Leave out `sudo`.
- No `curl`? Use `wget -qO- <address> | sudo sh`, or on FreeBSD `fetch -qo - <address> | sh`.
- You want a certain version? End the line with `| sudo VERSION=v0.2.0 sh`.

## Windows

Open PowerShell as administrator and paste this:

```powershell
irm https://github.com/boracomet/gocker/releases/latest/download/install.sh | iex
```

## Open the panel for the first time

1. Gocker prints an address with a one-time setup code. Open it in your browser.
2. Create the owner account: your name, your e-mail and a password. Nothing is sent anywhere.
3. Choose what you want to put online first. [Your first app](first-app.md) shows the way.

Did the address scroll away? This shows it again:

```sh
sudo gocker setup-token
```

### On a rented server

The panel only answers on the server itself, so nobody on the internet can reach it. To open it from your own computer, run this there and keep the window open:

```sh
ssh -o ExitOnForwardFailure=yes -L 7878:127.0.0.1:7878 you@your-server
```

Then open the address that Gocker printed.

**Is port 7878 in use on your own computer**, for example because Gocker runs there too? Take another one on your side, and write `17878` instead of `7878` in the printed address:

```sh
ssh -o ExitOnForwardFailure=yes -L 17878:127.0.0.1:7878 you@your-server
```

**Only a phone at hand?** Use an SSH app that offers local port forwarding. Set local port `7878`, remote host `127.0.0.1` and remote port `7878`, connect, leave the app open and open the printed address in the browser of the phone.

Later, [a private tunnel](private-access.md) lets your phone and your laptop in without this command.

## What it needs

- **Memory:** about 47 MB for Gocker itself. Your apps and Docker come on top. See [the measurements](benchmark.md).
- **Docker or Podman** for apps in containers. When it is missing, the panel shows a button for it. Nothing is installed before you press it.
- **Without Docker**, for example on FreeBSD, apps can run directly on the machine.
- **Ports 80 and 443** open to the internet, if you want to use your own domain with a certificate.
- **A processor** of the kind x86-64 or ARM64. That covers rented servers, the Raspberry Pi with a 64-bit system, and Macs.

### On an old phone

The program for Linux on ARM64 also runs on an Android phone, without root rights and without Docker. Somebody tried it on a Samsung Galaxy A71 with Android 13, started over `adb`: the panel answered within milliseconds, and Gocker took about 42 MB of memory.

- Android is no complete Linux. There is no Docker, and no service that starts Gocker after a restart.
- Start it with `GOCKER_DNS=1.1.1.1,9.9.9.9`. Android has no `/etc/resolv.conf`, so without this Gocker finds no names on the internet. If certificates are not accepted, add `SSL_CERT_DIR=/system/etc/security/cacerts`.
- For apps in containers, put a real Linux on the phone, for example postmarketOS. Nobody has told us yet how that goes.
- A phone that is always plugged in needs air. Old batteries can swell, so limit charging to about 80% if the phone can do that.

It is good for trying things out at home, not for the sites of other people.

## Check what you download

The installer compares every file with its checksum by itself. Since version 0.7.14 you can also see for yourself that a file was built from the public code by GitHub, and by nobody else. With [GitHub's command line](https://cli.github.com) it takes one line:

```sh
gh attestation verify gocker-linux-amd64 -R boracomet/gocker
```

Each release also has `gocker.spdx.json`. It lists every library that is inside the programs, in the SPDX format that security scanners read.

## Update

Run the same command as the first time again, with `sudo` if you used it then and without it if you did not. Or let Gocker install its own new versions. You find the switch in the panel under **Settings → Panel**.

If a new version does not start, the one from before comes back by itself, together with its data.

## Remove Gocker

1. Delete your apps in the panel, or remove their containers:

```sh
docker rm -f $(docker ps -aq --filter label=dev.gocker.managed=true)
```

2. Remove the service:

```sh
sudo gocker service uninstall
```

3. Delete the program: `/usr/local/bin/gocker`, on Windows `C:\Program Files\Gocker`.

> The data folder stays. It holds your settings, your backups and the encryption key. Delete it only when you no longer need anything in it. [Configuration](configuration.md) says where it is.

## Build it from source

You need Go 1.27.

```sh
git clone https://github.com/boracomet/gocker
cd gocker
go run ./cmd/gocker
```
