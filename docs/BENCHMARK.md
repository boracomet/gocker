# What the panel itself costs

A panel runs all day, also when nobody looks at it. This compares what Gocker, Dokploy and Coolify need in that time. Measured on 22 December 2026 with Gocker 0.1; [what Gocker needs today](#gocker-today) is below, measured on 24 December.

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

Servers, moving, Compose, Git servers, checks, PostgreSQL and much more came after version 0.1, and they cost something. Gocker alone was measured again on 24 December 2026 (commit 44a1bbb, which became 0.3.0), the same way on two fresh machines:

| | 0.1 | 0.3 | |
|---|---:|---:|---:|
| Machine | 1 | 1 | 2 |
| Memory of all processes, PSS (MB) | 33.3 | 41.6 | 41.7 |
| Memory as `docker stats` counts it (MB) | 10.5 | 12.3 | 12.3 |
| Highest sample of that (MB) | 10.8 | 12.7 | 12.5 |
| Processor, percent of one core | 0.02 | 0.05 | 0.05 |
| Disk after the installation (MB) | 33.5 | 48.5 | 46.4 |
| The Docker engine at the same time (MB) | 142 | 143 | 142 |

GitHub gave larger machines this time, with 4 processors and 15 GB of memory instead of 2 and 7.7 GB, so a part of the difference may come from there. Dokploy and Coolify were not measured again; their numbers above are from 22 December.

### Two ways to count memory

- **PSS** adds up what the processes hold, including the program code they have loaded; memory that several processes share is counted once. This is the number in the chart. It is the less flattering one for Gocker.
- **`docker stats`** leaves out files that were read but not used lately, among them most of a program's own code. People see this number most often, so it is here too.

### How

1. Install with the command from the product's own documentation: [Dokploy](https://docs.dokploy.com/docs/core/installation), [Coolify](https://coolify.io/docs/start-with-self-hosted), Gocker with `scripts/install.sh`.
2. Wait until the panel answers, then ten minutes more.
3. For five minutes, read the numbers of the kernel every 15 seconds for every container and for the Gocker service. The table shows the middle value (median).

The script is [bench/measure.py](../bench/measure.py), the whole run is [.github/workflows/bench.yml](../.github/workflows/bench.yml). Repeat it with Actions → Benchmark → Run workflow.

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

- The panels were empty: no account, no apps. Apps, builds and logs add memory to each of them. Gocker also loads one more file, under 1 MB of memory, for each language besides English and Turkish that somebody uses.
- The Docker engine is needed for container apps by all three. It is listed apart because it also works for your apps.
- Idle memory is one reason to choose a panel, not the only one. Look at what each of them can do for you as well.
- Their documentation asks for a machine with at least 2 GB of memory ([Dokploy](https://docs.dokploy.com/docs/core/manual-installation), [Coolify](https://coolify.io/docs/start-with-self-hosted)). That includes room for builds and apps, so do not compare it with the numbers above.
- We wrote Gocker, so do not take our word for it: run it yourself.
