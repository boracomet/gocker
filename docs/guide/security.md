---
title: Security check, firewall and scan
short: Security
description: Find out what is unsafe on your server, shut attackers out, and look for leaked passwords and known holes in your code.
---
Three pages keep an eye on your machine, your visitors and your code.

## Security check

Open **Security check**. Gocker looks for open ports, password sign-in over SSH, missing updates and more, and explains each finding in plain words. For every fix there is a command to copy.

Gocker never changes your machine by itself.

![The security check: one finding is open and shows the two commands that fix it](security.webp)

## Firewall

The page **Firewall** has three parts.

**Attacks.** Gocker learns how many visitors are normal for each site. Whoever looks for holes, guesses passwords or sends far too many requests is shut out for a while, longer each time. This is on from the start, and you yourself are never blocked while you are signed in.

**Countries.** Close a site for some countries, or open it only to some. When you close countries, a map shows them, and a click on a country closes or opens it. Visitors with a VPN can get around this. The panel itself stays reachable from everywhere.

**Ports.** On Linux, Gocker can close the ports nobody needs. New rules are tried for one minute first. If you do not confirm them, the earlier ones come back, so you cannot lock yourself out. Should it happen anyway, run this on the machine:

```sh
sudo gocker firewall off
```

> An attack so large that it fills the line of your server has to be stopped before it, by Cloudflare or your provider. The protection does not yet cover apps on other servers.

## Security scan

After every new version Gocker looks for passwords left in the code and for risky lines in a Dockerfile. One switch also compares the packages in your code and your images with the public list of known holes at osv.dev. Only names and versions are sent, never your code.

You can scan any folder without a panel, for example in a pipeline:

```sh
gocker scan . --online
```

The exit code is 1 when something serious was found.

## Secrets

- Write passwords and keys under **Variables** and mark them as secret. They are stored encrypted and never shown again.
- A company can leave its secrets in HashiCorp Vault or OpenBao. Gocker reads them again for every new version.

## Report a security hole

Please do not open a public issue. [SECURITY.md](https://github.com/boracomet/gocker/blob/main/SECURITY.md) says how to report it privately.
