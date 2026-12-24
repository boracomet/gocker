---
title: Private access and people
short: Access and people
description: Keep the panel off the internet with a WireGuard tunnel, sign in with two steps, and give everybody only the apps they need.
---
After the installation the panel only answers on the machine itself. You decide who else gets in.

## Your phone and laptop, through a tunnel

Open **Private access** and choose **My devices, through a tunnel**. The guide prepares all settings for WireGuard, a free and well-tested program. You copy a few commands.

1. Install WireGuard on your phone or laptop.
2. Press **Add a device** and give it a name.
3. Scan the code with your phone, or download the file for your computer.

It is a split tunnel: only the way to the panel goes through it. The rest of your traffic goes its usual way.

![Private access: what a split tunnel is, and the devices that may use it](private-access.webp)

### Other ways in

- **Only this machine:** the safest. From elsewhere you connect over SSH.
- **The whole internet:** with a domain, https and two-step sign-in. A tunnel is safer and just as easy to use.

## Two-step sign-in

Turn it on under **Settings → My account**, with your fingerprint, your face, a security key or an authenticator app. Keep the recovery codes in a safe place.

Did somebody lose their phone? Run this on the machine:

```sh
sudo gocker disable-2fa name@example.com
```

Teams can also sign in with their company account, through OpenID Connect.

## People and roles

Under **People and roles** you invite people and decide what each of them sees. For every repository, app and project a role says one of these: **Cannot see**, **Can see**, **Can use** or **Can change**.

An agency that looks after one website gets a role for exactly that. It does not even see that your other apps exist.

![The role "Web agency": it can use one repository and change one app, and cannot see the others](roles.webp)

Invitations work once, for seven days. **Activity** shows who did what.

## Keys for programs

Under **Settings → Devices and keys** you make API keys, for example for [the command line](command-line.md). A key can be limited to a few apps, and to looking, publishing or changing.

## Keep in mind

- Apps on one panel share a private network. Do not run apps of people who must not reach each other on the same panel.
- Whoever may run apps directly on the machine, without a container, has the same power there as Gocker itself. Only owners and administrators can, unless you allow a role to.
