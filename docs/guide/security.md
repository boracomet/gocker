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

**Your other servers** have a part of their own below. There Gocker looks at what it can read over SSH: open ports, sign-in with passwords, waiting and automatic updates, and the keys of the cloud company. It does not look at the firewall, the disk and the clock there. A server that is away, or that does not run Linux, is named as not checked and does not count in the number at the top. Gocker asks the servers when somebody opens this page or the start page, at most once an hour. **Check again** asks right away.

### The keys of a cloud machine

At many cloud companies a machine can ask an address inside itself, 169.254.169.254, for its own keys and its start script. An app with a hole, or the code of a preview, could do that too. Gocker closes this address for containers:

- on the panel's machine, when you choose one of the three presets under **Firewall → Ports**. If you had chosen one before version 0.4, choose it again or turn on **Keep apps away from the keys of this machine** under **More**. The switch is also there for the rare app that needs the role of the machine, for example to reach storage at AWS.
- on servers that Gocker opens for you at a company, when it prepares them.
- on all others, the security check shows the command.

This holds for apps in containers of their own. An app that runs without Docker, or in the network of the machine, is part of the machine and can still ask.

## Firewall

The page **Firewall** has three parts.

**Attacks.** Gocker learns how many visitors are normal for each site. Whoever looks for holes, guesses passwords or sends far too many requests is shut out for a while, longer each time. This is on from the start, and you yourself are never blocked while you are signed in.

**Countries.** Close a site for some countries, or open it only to some. When you close countries, a map shows them, and a click on a country closes or opens it. Visitors with a VPN can get around this. The panel itself stays reachable from everywhere.

**Ports.** On Linux, Gocker can close the ports nobody needs. New rules are tried for one minute first. If you do not confirm them, the earlier ones come back, so you cannot lock yourself out. Should it happen anyway, run this on the machine:

```sh
sudo gocker firewall off
```

A port that somebody [opened for an app](domains.md#open-a-port-for-programs-that-are-no-web-page) is let through and stands in the list of rules. Your own rules count before it.

> An attack so large that it fills the line of your server has to be stopped before it, by Cloudflare or your provider.

### Apps on other servers

Visitors who come through the panel's machine are protected like all others, wherever the app runs, and so are those who come through a Cloudflare tunnel or a temporary address. A server that [receives its visitors itself](servers.md) has a small web server of its own there. This is what it can do:

| | Panel's machine | Server with visitors of its own |
|---|---|---|
| Blocked addresses stay out | yes | yes, a few seconds later; up to 10,000 at once |
| Whoever looks for holes, guesses passwords or floods a site is blocked | yes | yes, everywhere at once |
| Countries | yes | yes, up to 50,000 networks for each server |
| A rush of visitors is told from an attack, and browsers are checked | yes | no |
| Requests per minute from one visitor | yes | yes, some seconds late |
| After 10 wrong passwords only one more try each minute | yes | yes, some seconds late |
| Visitors who are too fast get a page that says so | yes | only with a limit of requests per minute; otherwise they are blocked when they go on |

- A few countries fit easily. Very large ones, or many at once, can have more networks than fit. The site then stays open there, and the page **Firewall** names it.
- The limit of requests per minute counts there from one full minute to the next, and every 2 to 5 seconds. Until then a few more requests get through, for a fast program some hundreds or more. Whoever is over the limit gets a page that says so until the minute ends. It works without the panel too.
- Wrong passwords for a protected site are counted in the same way. Whoever is out of tries gets no further there, not even with the right password.
- Neither of the two counts for visitors who come through Cloudflare or from a local network, because many people share these addresses, nor for the internet connection of the panel.
- To notice attackers and count visits, the web server there writes the visits into memory, empties that every few seconds, and keeps nothing longer than about two minutes: where the visitor comes from, the address of the page with everything behind its question mark, time and result, but no cookies and no passwords people sign in with. The panel reads at most about 300 of these lines in a second. During a flood the rest is left out, so somebody with few requests may be missed until it is over.
- When Docker on that server hides where visitors come from, nobody can be blocked there. This happens with Docker without root rights and often with visitors over IPv6.
- When the protection cannot be set up, the sites go on without it, and the page says so.
- Visitors who come through Cloudflare's proxy are not blocked on such a server: the web server sees the addresses of Cloudflare instead of theirs.
- Nobody is blocked for what he does there when he comes from the same internet connection as the panel. Otherwise your own visits from home could shut out the panel, which looks from there whether your sites work.
- While the panel is away, blocks of single addresses still end on time. A whole network that you blocked for some hours stays out until the panel is back.

## Security scan

After every new version Gocker looks for passwords left in the code and for risky lines in a Dockerfile. One switch also compares the packages in your code and your images with the public list of known holes at osv.dev. Only names and versions are sent, never your code.

You can scan any folder without a panel, for example in a pipeline:

```sh
gocker scan . --online
```

The exit code is 1 when something serious was found.

## Secrets

- Write passwords and keys under **Variables** and mark them as secret. They are stored encrypted and never shown again.
- A company can leave its secrets where they are: in HashiCorp Vault, OpenBao, AWS Secrets Manager, Azure Key Vault, Doppler, Google Secret Manager or Infisical. Connect the store under **Settings → Shared variables**. The form names the steps to a key that may only read, and **Try it** says what is wrong with it. Then give a shared variable the name of a secret there instead of a value.
- Gocker reads these secrets again for every new version. When the store does not answer, the last value counts and the panel says so.
- One store can be connected at a time. Key vaults of Azure must have an address that ends in `vault.azure.net`, and the regions of Amazon in China are not supported. An Infisical of your own must be new enough to know version 4 of its secrets API.
- The five stores besides HashiCorp Vault and OpenBao were built from the public documentation of these companies and tested against stand-ins. Nobody has tried them with a real account yet. Please tell us if something does not fit.

## Report a security hole

Please do not open a public issue. [SECURITY.md](https://github.com/boracomet/gocker/blob/main/SECURITY.md) says how to report it privately.
