# What the panel itself costs

A panel runs all day, also when nobody looks at it. This compares what Gocker, Dokploy and Coolify need in that time: first empty, then [with WordPress, n8n and Uptime Kuma installed](#with-three-apps-installed). The empty panels were measured on 22 December 2026 with Gocker 0.1. [What Gocker needs today](#gocker-today) is from 24 and 25 December, and the measurement with apps from 24 December.

## Linux with Docker

Two fresh machines per product: GitHub's `ubuntu-24.04` runners with 2 processors, 7.7 GB of memory, kernel 7.0.0-1020-azure and Docker 28.0.4. All containers and images were removed first. Gocker was measured again the same evening on the same kind of machine, after seven more languages were added; the table shows that run (the first one gave 32.5 and 32.6 MB).

| | Gocker | | Dokploy v0.31.13 | | Coolify 4.7.13 | |
|---|---:|---:|---:|---:|---:|---:|
| Machine | 1 | 2 | 1 | 2 | 1 | 2 |
| Memory of all processes, PSS (MB) | 33.3 | 33.2 | 352.2 | 354.9 | 649.3 | 649.2 |
| Memory as `docker stats` counts it (MB) | 10.5 | 10.5 | 193.6 | 195.6 | 475.5 | 474.6 |
| Highest sample of that (MB) | 10.8 | 10.8 | 197.1 | 197.8 | 481.7 | 481.9 |
| Processor, percent of one core | 0.02 | 0.02 | 0.18 | 0.20 | 6.70 | 5.26 |
| Disk after the installation (MB) | 33.5 | 33.5 | 2159 | 2159 | 1841 | 1806 |
| The Docker engine at the same time (MB) | 142 | 141 | 367 | 364 | 302 | 300 |

1 MB is 1,048,576 bytes here. What was running, with the PSS of the first machine:

- **Gocker**: one program, 33.3 MB. The web server for your apps and the database are part of it.
- **Dokploy**: `dokploy` 181 MB, `traefik` 112 MB, `postgres` 59 MB.
- **Coolify**: `coolify` 460 MB, `traefik` 114 MB, `postgres` 49 MB, `sentinel` 14 MB, `redis` 12 MB, an error page server 1 MB.

### Gocker today

Servers, moving, Compose, Git servers, checks, PostgreSQL and much more came after version 0.1, and they cost something. Gocker alone was measured again on 24 December 2026 (commit 44a1bbb, which became 0.3.0), on 25 December (commit fc0c7da, shortly before 0.4) and on 26 December (commit cff33a0, shortly before 0.5), the same way on two fresh machines each:

| | 0.1 | 0.3 | | 0.4 | | 0.5 | |
|---|---:|---:|---:|---:|---:|---:|---:|
| Machine | 1 | 1 | 2 | 1 | 2 | 1 | 2 |
| Memory of all processes, PSS (MB) | 33.3 | 41.6 | 41.7 | 45.0 | 45.1 | 45.6 | 45.2 |
| Memory as `docker stats` counts it (MB) | 10.5 | 12.3 | 12.3 | 12.8 | 13.2 | 13.0 | 13.3 |
| Highest sample of that (MB) | 10.8 | 12.7 | 12.5 | 13.3 | 13.5 | 13.5 | 13.4 |
| Processor, percent of one core | 0.02 | 0.05 | 0.05 | 0.06 | 0.04 | 0.05 | 0.05 |
| Disk after the installation (MB) | 33.5 | 48.5 | 46.4 | 51.1 | 49.1 | 49.9 | 49.9 |
| The Docker engine at the same time (MB) | 142 | 143 | 142 | 142 | 141 | 143 | 143 |

The 3 MB more in 0.4 are mostly the larger program itself: `docker stats`, which leaves out most of a program's own code, hardly changed. 0.5 needs about as much as 0.4. On 24 December GitHub gave larger machines, with 4 processors and 15 GB of memory instead of 2 and 7.7 GB. The size of the machine hardly matters: later that day all three were measured empty once more on such larger machines. Dokploy needed 350.6 and 355.0 MB (PSS) and Coolify 650.0 and 650.6 MB, as on the smaller ones, and Gocker 41.9 and 41.6 MB.

### Two ways to count memory

- **PSS** adds up what the processes hold, including the program code they have loaded; memory that several processes share is counted once. This is the number in the chart. It is the less flattering one for Gocker.
- **`docker stats`** leaves out files that were read but not used lately, among them most of a program's own code. People see this number most often, so it is here too.

### How

1. Install with the command from the product's own documentation: [Dokploy](https://docs.dokploy.com/docs/core/installation), [Coolify](https://coolify.io/docs/start-with-self-hosted), Gocker with `scripts/install.sh`.
2. Wait until the panel answers, then ten minutes more.
3. For five minutes, read the numbers of the kernel every 15 seconds for every container and for the Gocker service. The table shows the middle value (median).

The script is [bench/measure.py](../bench/measure.py), the whole run is [.github/workflows/bench.yml](../.github/workflows/bench.yml). Repeat it with Actions → Benchmark → Run workflow.

## With three apps installed

People install a panel to run apps. So the same three popular apps were installed in each product, and everything was measured together on 24 December 2026. There were two fresh machines per product again, all six of the same kind: 4 processors, 15.6 GB of memory, kernel 7.0.0-1020-azure and Docker 28.0.4. They are larger than the machines of the first table.

| | Gocker 0.3.1 | | Dokploy v0.31.13 | | Coolify 4.7.13 | |
|---|---:|---:|---:|---:|---:|---:|
| Machine | 1 | 2 | 1 | 2 | 1 | 2 |
| The panel itself, PSS (MB) | 45.0 | 45.0 | 404.1 | 403.5 | 662.4 | 660.0 |
| The apps, PSS (MB) | 828.0 | 828.8 | 821.8 | 820.6 | 824.7 | 824.1 |
| The Docker engine, PSS (MB) | 159.7 | 160.6 | 184.4 | 184.7 | 208.8 | 208.8 |
| **Together, PSS (MB)** | 1032.9 | 1034.3 | 1410.5 | 1409.0 | 1697.5 | 1696.7 |
| In use on the whole machine (MB) | 1764.9 | 1780.3 | 2037.3 | 2037.2 | 2289.5 | 2285.1 |
| The panel as `docker stats` counts it (MB) | 14.2 | 14.3 | 249.5 | 248.9 | 489.7 | 488.0 |
| The apps as `docker stats` counts them (MB) | 693.5 | 698.1 | 693.4 | 691.8 | 693.7 | 691.4 |
| Processor, the panel, percent of one core | 0.06 | 0.10 | 0.18 | 0.17 | 7.77 | 6.20 |
| Processor, the Docker engine, percent of one core | 0.14 | 0.25 | 0.59 | 0.55 | 8.08 | 6.51 |

- **The apps** need the same everywhere, 821 to 829 MB. This is the check that the comparison is fair: the difference between the products comes from the panel and the engine. In all three the apps need more than the panel.
- **Together** is the middle value of the sums, so it can be up to 2 MB away from the sum of the three lines above it.
- **In use on the whole machine** is what the kernel reports (`MemTotal` minus `MemAvailable`). It also has the system and GitHub's own programs: these machines used 850 to 872 MB before anything was installed, and those of Gocker, where it was built first, 967 and 976 MB. Parts of program files that the kernel can drop and read again do not count here, so the products are closer together than with PSS.
- **The Docker engine** does not show up in `docker stats`. Counted the same way it had 600 and 667 MB (Gocker), 844 and 845 MB (Dokploy), 784 and 785 MB (Coolify). That is far more than its programs hold, because files that the kernel keeps for it count there, too. The PSS says more here.

### What was installed

- WordPress 7.2.0 with MariaDB 11.8.10, n8n 2.50.20 with SQLite, and Uptime Kuma 2.5.13 with SQLite. These are four containers, each of them once, without a memory limit.
- Every product got the same Compose files, with the same images: [wordpress.yaml](../bench/apps/wordpress.yaml), [n8n.yaml](../bench/apps/n8n.yaml) and [uptime-kuma.yaml](../bench/apps/uptime-kuma.yaml). All three products also offer these apps in lists of their own, but those are not the same set: Dokploy starts WordPress with MySQL and names an older n8n, and the n8n of Coolify brings a second container. The versions here are the newest of the series that the list of Gocker names, written out in full.
- Everything else kept its default settings. Every app had a name of its own and answered over HTTP through the web server of the product.
- Nobody took the first steps in the apps. There was no finished WordPress site, no workflow in n8n and nothing to watch in Uptime Kuma, and there were no visitors.
- Gocker was built from commit 169ad7d. That is 0.3.1 without its last fix, which is about converting a server.

### How to repeat it

Actions → Benchmark → Run workflow, with the switch for the apps on. The steps are the same as above: install the product with its own command, make the first account and the apps through its API, wait until every app answers, then ten minutes of rest and five minutes of samples every 15 seconds. The table shows the middle value (median). GitHub keeps the log of [the run in the table](https://github.com/boracomet/gocker/actions/runs/51632740241) for some months.

On a Linux machine of your own that you can throw away afterwards, install one of the products and then run this. For Gocker:

```
sudo python3 bench/fill.py gocker
sudo python3 bench/measure.py gocker --unit gocker --apps bench/apps
```

For the others write `dokploy` or `coolify` instead of `gocker` and leave out `--unit gocker`. Coolify needs its first account from its installer, with `ROOT_USERNAME`, `ROOT_USER_EMAIL` and `ROOT_USER_PASSWORD`.

## macOS

Measured with Gocker alone, on a Mac with an Apple M2 Pro and macOS 27.0.1, after ten minutes of rest, 20 samples within five minutes:

| | Gocker |
|---|---:|
| Memory as Activity Monitor shows it, "footprint" (MB) | 18 |
| Resident memory, with the program file it has read (MB) | 36 |
| Processor, percent of one core | under 0.1 |

Docker was not connected during this measurement. macOS counts differently from Linux: compare the resident memory with the PSS above, not the footprint.

Dokploy and Coolify are made for Linux servers. On a Mac they would need a Linux virtual machine, so there is no fair number to put next to this one.

## What this does not say

- All of this is rest: nobody visited the apps, nothing was built, and nobody was looking at the panel. Visitors, builds and logs add memory in each product.
- The first two tables show empty panels, without an account and without apps. Gocker also loads one more file, under 1 MB of memory, for each language besides English and Turkish that somebody uses.
- Coolify works through SSH on its own machine. These sessions held 9 MB (PSS) on top while the apps were installed. They are not in the table.
- The Docker engine is needed for container apps by all three. It is listed apart because it also works for your apps.
- Idle memory is one reason to choose a panel, not the only one. Look at what each of them can do for you as well.
- Their documentation asks for a machine with at least 2 GB of memory ([Dokploy](https://docs.dokploy.com/docs/core/manual-installation), [Coolify](https://coolify.io/docs/start-with-self-hosted)). That includes room for builds and apps, so do not compare it with the numbers above.
- We wrote Gocker, so do not take our word for it: run it yourself.
