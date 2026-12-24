#!/usr/bin/env python3
"""Measures what a self-hosted panel costs while nobody uses it. Linux with cgroup v2, run as root.

    measure.py NAME [--unit SYSTEMD_UNIT] [--url URL] [--settle SECONDS] [--for SECONDS] [--disk-before BYTES]
    measure.py NAME --apps FOLDER [--used-before BYTES] [...]    with apps installed, see below
    measure.py used [--settle SECONDS]                           only the memory in use on the whole machine, in bytes

Every running container and every named systemd unit counts, so run it on a machine with nothing else in Docker.
The numbers come from the kernel, the same ones for every product:

  memory  memory.current minus inactive_file of each cgroup, which is what "docker stats" shows
  pss     the memory of the programs alone (smaps_rollup), shared pages counted once
  cpu     usage_usec of cpu.stat over the whole measurement, in percent of one core

The Docker engine itself is reported apart, because every product shares it with your apps.

With --apps the containers that run exactly the images named in the compose files of FOLDER are the apps, and every other
one belongs to the panel. Panel, apps and engine are reported apart and together, and so is the memory in use on the whole machine
(MemTotal minus MemAvailable), which also has what the kernel and the rest of the system need. --used-before is that
number from before the installation.
"""
import argparse, json, os, pathlib, platform, re, statistics, subprocess, time, urllib.error, urllib.request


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


def meminfo():
    return {k: int(v.split()[0]) * 1024 for k, v in (line.split(":") for line in open("/proc/meminfo"))}


def used():
    m = meminfo()
    return m["MemTotal"] - m["MemAvailable"]


def mb(n):
    return round(n / 1024 / 1024, 1)


def machine():
    return (f"{platform.release()} {platform.machine()}, {os.cpu_count()} CPUs, "
            f"{round(os.sysconf('SC_PHYS_PAGES') * os.sysconf('SC_PAGE_SIZE') / 1024**3, 1)} GB, "
            f"Docker {sh('docker', 'version', '-f', '{{.Server.Version}}')}")


def disk(o):
    s = os.statvfs("/")
    return mb((s.f_blocks - s.f_bfree) * s.f_frsize - o.disk_before)


def with_apps(o, seen):
    """The same samples, for the panel, the apps and the engine, each for itself and together."""
    def running(what):
        return [line.split() for line in sh("docker", "inspect", "-f", what, *sh("docker", "ps", "-q").split()).splitlines()]

    # By the ID of the image: a panel may start it under another name, but it is the same one.
    named = {sh("docker", "image", "inspect", "-f", "{{.Id}}", m): m for f in sorted(pathlib.Path(o.apps).glob("*.yaml"))
             for m in re.findall(r"^\s+image: (\S+)", f.read_text(), re.M)}
    apps = {name[1:].split(".")[0]: named[image] for name, image in running("{{.Name}} {{.Image}}") if image in named}
    if "" in named or sorted(apps.values()) != sorted(named.values()):
        raise SystemExit(f"these apps should run, once each: {sorted(named.values())}; these do: {sorted(apps.values())}")
    groups = {"panel": {n: p for n, (p, _) in seen.items() if n not in apps}, "apps": {n: seen[n][0] for n in apps}}
    groups["docker_engine"] = {u: p for u in ("docker", "containerd") if (p := unit(u))}
    paths = {n: p for g in groups.values() for n, p in g.items()}
    cpu = lambda: {n: stat(p, "cpu.stat", "usage_usec") for n, p in paths.items()}

    begun = lambda: {(image, at) for image, at in running("{{.Image}} {{.State.StartedAt}}")}
    # A panel that works through SSH on its own machine also has sessions there, outside of its containers.
    ssh = "/sys/fs/cgroup/user.slice/user-0.slice"

    before, samples, cpu0, start = begun(), [], cpu(), time.time()
    while True:
        samples.append(({n: (memory(p), pss(p)) for n, p in paths.items()}, used(), pss(ssh)))
        if time.time() - start >= o.length:
            break
        time.sleep(15)
    took, cpu1 = time.time() - start, cpu()
    changed = {image for image, _ in before ^ begun()}
    if again := [named[image] for image in changed if image in named]:
        raise SystemExit(f"started again during the measurement: {again}")

    def row(names):
        middle = lambda i: mb(statistics.median(sum(s[n][i] for n in names) for s, *_ in samples))
        return {"pss_mb": middle(1), "memory_mb": middle(0),
                "memory_max_mb": mb(max(sum(s[n][0] for n in names) for s, *_ in samples)),
                "cpu_percent_of_one_core": round(sum(cpu1[n] - cpu0[n] for n in names) / 1e6 / took * 100, 2)}

    whole = statistics.median(u for _, u, _ in samples)
    info = meminfo()
    return {
        "name": o.name + ", with apps",
        "date": time.strftime("%Y-%m-%d", time.gmtime()),
        "machine": machine(),
        **{g: row(names) for g, names in groups.items()},
        "together": row(paths),
        "whole_machine_mb": {"used": mb(whole)} | ({"before": mb(o.used_before), "more_than_before": mb(whole - o.used_before)} if o.used_before else {}),
        "sessions_of_root_pss_mb": mb(statistics.median(s for _, _, s in samples)),
        "swap_mb": mb(info["SwapTotal"] - info["SwapFree"]),
        "samples": len(samples),
        "containers_that_came_or_went": len(changed),
        "parts": {g: {n: {"what": apps.get(n) or (seen[n][1] if n in seen else "systemd unit"), **row([n])} for n in sorted(names)} for g, names in groups.items()},
    }


def main():
    a = argparse.ArgumentParser()
    a.add_argument("name")
    a.add_argument("--unit", action="append", default=[])
    a.add_argument("--url")
    a.add_argument("--settle", type=int, default=600)
    a.add_argument("--for", dest="length", type=int, default=300)
    a.add_argument("--disk-before", type=int)
    a.add_argument("--apps")
    a.add_argument("--used-before", type=int)
    o = a.parse_args()

    if o.name == "used":
        time.sleep(o.settle)
        print(statistics.median_low([used() for _ in range(5) if not time.sleep(2)]))
        return

    until = time.time() + 600
    while o.url and not answers(o.url):
        if time.time() > until:
            raise SystemExit(f"{o.url} does not answer")
        time.sleep(2)
    time.sleep(o.settle)

    seen = parts(o.unit)
    if not seen:
        raise SystemExit("nothing to measure")
    if o.apps:
        out = with_apps(o, seen)
        if o.disk_before:
            out["disk_mb"] = disk(o)
        print(json.dumps(out, indent=2))
        return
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

    out = {
        "name": o.name,
        "date": time.strftime("%Y-%m-%d", time.gmtime()),
        "machine": machine(),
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
        out["disk_mb"] = disk(o)
    print(json.dumps(out, indent=2))


main()
