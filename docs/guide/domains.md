---
title: Domains and visitors
short: Domains
description: Connect your own domain with a free certificate, get a temporary address without one, and decide who can open an app.
---
Everything about how visitors reach an app is in the app under **Addresses**.

## Your own domain

1. Type your domain under **Addresses**, such as `blog.example.com`.
2. Gocker shows the DNS record you need: type `A`, with the public IP address of your machine. Add it where you bought the domain.
3. Wait. Gocker looks for the record, gets a free certificate and renews it by itself.

Ports 80 and 443 of the machine have to be open to the internet. The web server is built in, so there is nothing else to install.

### An address for every new app

Say once under which name your apps open, for example `apps.example.com`. You find this in the panel under **Settings**. An app called "blog" then opens at `blog.apps.example.com`.

If you made this record by hand, it leads to the panel's machine. Apps on a server that visitors reach directly then get no address by themselves, and neither do their previews. They do when Gocker makes the DNS records itself, see below.

An app can also answer under `*.example.com`, so every customer can have a name of their own.

### Two apps under one name

A path of a name can lead to another app, such as `shop.example.com/api`. Open the app that should answer there and type the name together with the path under **Add your domain**. The name itself has to belong to an app already. The longest path that fits wins.

- **Leave the path out for the app** decides what the app sees: with it, `/api/users` arrives as `/users`. Leave it off when the app knows its path itself.
- The certificate and the DNS record of the name count for the path too.
- **Who can open it** does not: a password on the app that has the name does not protect the path. Set one on the app the path leads to as well. If that app opens with a company account, allow its own return address at the provider; the panel shows it under **Who can open it**.
- When visitors reach a server directly, both apps have to run on that server.

Programs that speak gRPC work under a domain with https. On a server that visitors reach directly, this has not been tried.

## Open a port for programs that are no web page

Game servers, databases and Git over SSH do not work through a domain alone. Under **Addresses → Ports for other programs** you open a port of the panel's machine that leads to the app. You need the right **Manage access and ports**, and Gocker asks for your password.

- **Who can use it.** Everybody who can reach the machine, unless you name addresses. Gocker asks nobody for a password there, only the app itself can. For a database, name the addresses, or better use [`gocker connect`](command-line.md), which needs no open port.
- **Firewall.** Whoever is blocked under **Firewall** or for this app, or comes from a country you closed for it, stays out here too. Somebody who is connected at that moment is cut off within a minute. The password of the app and its list of allowed addresses do not count here. If Gocker closes the ports of your machine, it lets this one through. A rule of your own for the port counts first.
- **Outside the machine.** A home router or the firewall of your cloud company has to let the port through as well. Gocker cannot see that.
- **New versions.** New connections go to the new version. Connections to the old one end with it.
- **What the app sees.** Every connection comes from Gocker, not from the address of the visitor.
- **UDP** works for apps in one container on the panel's machine. Messages over 16 KB are lost. On a machine with several addresses, an answer may leave from another address than the one that was asked, and some programs do not accept that. A port other than the app's own, or UDP, is there after you publish the app once more.
- An app on another server is reached through the panel's machine, only over TCP.

## A temporary address, without a domain

Your app runs on the laptop in front of you, and a friend should see it. Press **Get a temporary address**, or type:

```sh
gocker share blog
```

Cloudflare gives out a random address that ends in `trycloudflare.com`. You need no account, no open port and no router settings.

- Everybody who knows the address can open this app, but never the panel.
- It ends when you close it or when Gocker restarts, and the next one is different.
- Gocker shows it only after checking that it works. Sometimes Cloudflare needs many minutes for a new address.

> This is for trying things out, not for a real site. Cloudflare promises no uptime and allows 200 requests at the same time.

## Let Gocker make the DNS records

Connect the account of the company that looks after the DNS of your domain, under **Settings → Domains**. The page lists the companies Gocker knows and shows, step by step, how to make the key. Gocker can then

- create the DNS record when you give an app a domain, and remove it again,
- change the record when the app moves to a machine with another address,
- get certificates for names with a star, such as `*.example.com`.

Gocker only changes and deletes records it made itself. If a name already leads somewhere else, it asks you first. Only people who may change the settings can replace such a record.

You can connect several accounts. A name goes to the account with the longest domain that fits. If two have the same domain, the one you connected first is used, and Cloudflare before all others.

Some of these companies also rent out servers. One key can do both, or only one of the two: a switch beside the steps shows what it needs for both. When you connect it, Gocker tells you what the key can do. An account whose key may only open servers looks after no domain, and neither does one you connected before Gocker could do both. Give its key the right to change DNS, if it has not got it, and press **Look again** under **Settings → Domains**.

For every account you choose whether everybody who manages an app may use its domains, or only people who may change the settings. When you disconnect an account, its records stay as they are.

> Some companies show a new record only after many minutes. A certificate for a name with a star waits for that, up to 20 minutes, and is tried again later by itself.

### More with Cloudflare

If your domains are at Cloudflare, Gocker can also

- open a permanent tunnel, so apps at home are online without an open port,
- get a certificate for a panel nobody can reach from the internet.

## A certificate of your own

Normally you do nothing: Gocker gets free certificates from Let's Encrypt and renews them. If your company gives you its own certificate, or a name cannot be checked from the internet, add it under **Settings → Panel → Your own certificates**. Paste the certificate, with its whole chain, and the private key.

- It is used at once for every name in it, also for names with a star such as `*.example.com`.
- The key is kept encrypted and is never shown again. A server that receives its visitors itself gets a copy, because it cannot answer without it.
- Gocker cannot renew it. It warns you a month before the end, in the last week, and when it has ended. After that it tries to get one by itself.
- To renew it, add the new one. It takes the place of the old one when it has the same names.

## Another certificate authority

Under **Settings → Panel → Who gives out the certificates** you can enter the ACME directory of another authority, for example the one of your company. If it gave you an account key (often called EAB, with a key ID and an HMAC key), enter that too. Gocker signs up there before it saves anything, so you see at once whether it works. Certificates that work stay until they have to be renewed.

> A server that receives its visitors itself signs up there on its own. Many authorities accept an account key only once and refuse it, so such a server goes on with Let's Encrypt when that happens. If you entered a root certificate, it always does. Let's Encrypt puts every name it gives a certificate for on a public list.

The backup of the panel holds the certificates you added yourself, but not the account at the authority. When you move the panel to another machine, Gocker signs up again. If the authority took your account key only once, make a new one there and enter it in the settings.

## Decide who can open an app

Under **Who can open it** you choose between everybody, people who know a password, people with an account of your company, and certain addresses. Your code does not change.

```sh
gocker access blog --password
gocker access blog --people @example.com
gocker access blog --from 198.51.100.7
gocker access blog --limit 300
```

For company accounts an owner first connects the provider, see [Sign in with the company account](private-access.md#sign-in-with-the-company-account). You then write single people, everybody at `@example.com`, or a group. The page shows one address for each address of the app; add them to the redirect URIs at the provider, or it will not send people back. Visitors need no account in Gocker. Your app reads who they are from the headers `X-Forwarded-User` and `X-Forwarded-Email`. We ask again after 12 hours. A preview of a branch asks for the account too, so its address has to be allowed at the provider as well. Temporary addresses do not work with this, and neither do servers that visitors reach directly.

The last line allows one visitor 300 requests per minute. A server that visitors reach directly counts every few seconds and begins again with each minute, so a few more requests get through there before the limit takes effect. Pages that other services have to call, such as `/hooks/pay`, can stay open to everybody.

## A maintenance page

While you work on an app, visitors can read a page in your own words. The app keeps running behind it, and addresses you name still get in.

```sh
gocker maintenance blog --on
gocker maintenance blog --off
```
