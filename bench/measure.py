#!/usr/bin/env python3
"""Measures what a self-hosted panel costs while nobody uses it. Linux with cgroup v2, run as root.

    measure.py NAME [--unit SYSTEMD_UNIT] [--url URL] [--settle SECONDS] [--for SECONDS] [--disk-before BYTES]

Every running container and every named systemd unit counts, so run it on a machine with nothing else in Docker.
The numbers come from the kernel, the same ones for every product:

  memory  memory.current minus inactive_file of each cgroup, which is what "docker stats" shows
  pss     the memory of the programs alone (smaps_rollup), shared pages counted once
  cpu     usage_usec of cpu.stat over the whole measurement, in percent of one core

The Docker engine itself is reported apart, because every product shares it with your apps.
"""
import argparse, json, os, platform, statistics, subprocess, time, urllib.error, urllib.request


def sh(*args):
    return subprocess.run(args, capture_output=True, text=True).stdout.strip()


def cgroup(pid):
    for line in open(f"/proc/{pid}/cgroup"):
        if line.startswith("0::"):
            return "/sys/fs/cgroup" + line.strip()[3:]
    raise SystemExit("this needs cgroup v2")


def unit(name):
    pid = sh("systemctl", "show", name, "-p", "MainPID", "--value")
    return cgroup(pid) if pid not in ("", "0") else None


def parts(units):
    found = {}
    for line in sh("docker", "ps", "--format", "{{.ID}} {{.Names}} {{.Image}}").splitlines():
        cid, name, image = line.split(" ", 2)
        pid = sh("docker", "inspect", "-f", "{{.State.Pid}}", cid)
        if pid not in ("", "0"):
            found[name.split(".")[0]] = (cgroup(pid), image)
    for u in units:
        if path := unit(u):
            found[u] = (path, "systemd unit")
    return found


def stat(path, file, key):
    for line in open(f"{path}/{file}"):
        k, v = line.split()
        if k == key:
            return int(v)
    return 0


def memory(path):
    return int(open(path + "/memory.current").read()) - stat(path, "memory.stat", "inactive_file")


def pss(path):
    total = 0
    for folder, _, files in os.walk(path):
        if "cgroup.procs" not in files:
            continue
        for pid in open(folder + "/cgroup.procs").read().split():
            try:
                for line in open(f"/proc/{pid}/smaps_rollup"):
                    if line.startswith("Pss:"):
                        total += int(line.split()[1]) * 1024
            except OSError:
                pass  # it ended in the meantime
    return total


def answers(url):
    try:
        with urllib.request.urlopen(url, timeout=5) as r:
            return r.status < 500
    except urllib.error.HTTPError as e:
        return e.code < 500
    except OSError:
        return False


def main():
    a = argparse.ArgumentParser()
    a.add_argument("name")
    a.add_argument("--unit", action="append", default=[])
    a.add_argument("--url")
    a.add_argument("--settle", type=int, default=600)
    a.add_argument("--for", dest="length", type=int, default=300)
    a.add_argument("--disk-before", type=int)
    o = a.parse_args()

    until = time.time() + 600
    while o.url and not answers(o.url):
        if time.time() > until:
            raise SystemExit(f"{o.url} does not answer")
        time.sleep(2)
    time.sleep(o.settle)

    seen = parts(o.unit)
    if not seen:
        raise SystemExit("nothing to measure")
    engine = [p for p in (unit("docker"), unit("containerd")) if p]
    samples, cpu0, start = [], {n: stat(p, "cpu.stat", "usage_usec") for n, (p, _) in seen.items()}, time.time()
    while True:
        samples.append({n: (memory(p), pss(p)) for n, (p, _) in seen.items()})
        if time.time() - start >= o.length:
            break
        time.sleep(15)
    took = time.time() - start
    if set(parts(o.unit)) != set(seen):
        print("note: containers came or went during the measurement:", set(parts(o.unit)) ^ set(seen), flush=True)

    mb = lambda n: round(n / 1024 / 1024, 1)
    out = {
        "name": o.name,
        "date": time.strftime("%Y-%m-%d", time.gmtime()),
        "machine": f"{platform.release()} {platform.machine()}, {os.cpu_count()} CPUs, "
        f"{round(os.sysconf('SC_PHYS_PAGES') * os.sysconf('SC_PAGE_SIZE') / 1024**3, 1)} GB, "
        f"Docker {sh('docker', 'version', '-f', '{{.Server.Version}}')}",
        "memory_mb": mb(statistics.median(sum(v[0] for v in s.values()) for s in samples)),
        "memory_max_mb": mb(max(sum(v[0] for v in s.values()) for s in samples)),
        "pss_mb": mb(statistics.median(sum(v[1] for v in s.values()) for s in samples)),
        "cpu_percent_of_one_core": round(
            sum(stat(p, "cpu.stat", "usage_usec") - cpu0[n] for n, (p, _) in seen.items()) / 1e6 / took * 100, 2),
        "docker_engine_mb": mb(sum(memory(p) for p in engine)),
        "samples": len(samples),
        "parts": {
            n: {"what": what, "memory_mb": mb(statistics.median(s[n][0] for s in samples)),
                "pss_mb": mb(statistics.median(s[n][1] for s in samples))}
            for n, (_, what) in sorted(seen.items())
        },
    }
    if o.disk_before:
        s = os.statvfs("/")
        out["disk_mb"] = mb((s.f_blocks - s.f_bfree) * s.f_frsize - o.disk_before)
    print(json.dumps(out, indent=2))


main()
