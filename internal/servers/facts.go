package servers

import (
	"bytes"
	"context"
	"io"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// factsScript describes a machine as key=value lines, with nothing but a plain shell.
const factsScript = `export LC_ALL=C
say() { printf '%s=%s\n' "$1" "$2"; }
say kernel "$(uname -s)"; say arch "$(uname -m)"; say user "$(id -un)"; say uid "$(id -u)"
[ -r /etc/os-release ] && say os "$(. /etc/os-release; printf '%s' "$PRETTY_NAME")"
[ "$(uname -s)" = Darwin ] && say os "macOS $(sw_vers -productVersion 2>/dev/null)"
say cores "$(getconf _NPROCESSORS_ONLN 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null)"
if [ -r /proc/meminfo ]; then
  awk '/^MemTotal:/{print "mem_total=" $2*1024} /^MemAvailable:/{print "mem_free=" $2*1024}' /proc/meminfo
  say cpu "$(head -n 1 /proc/stat)"; say load "$(cut -d' ' -f1 /proc/loadavg)"; say uptime "$(cut -d. -f1 /proc/uptime)"
else
  say mem_total "$(sysctl -n hw.memsize 2>/dev/null || sysctl -n hw.physmem 2>/dev/null)"
  say load "$(uptime | sed 's/.*averages*: *//; s/[, ].*//')"
fi
say disk "$(df -Pk / | awk 'NR==2{print $2, $3}')"
command -v docker >/dev/null 2>&1 && say docker 1
for s in /var/run/docker.sock "/run/user/$(id -u)/docker.sock" "$HOME/.docker/run/docker.sock" "$HOME/.orbstack/run/docker.sock" "$HOME/.colima/default/docker.sock" /run/podman/podman.sock "/run/user/$(id -u)/podman/podman.sock"; do
  [ -S "$s" ] || continue
  if [ -r "$s" ] && [ -w "$s" ]; then say socket "$s"; else say locked "$s"; fi
done
if [ "$(id -u)" = 0 ]; then say root 1; elif command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null; then say root 1; fi
[ -r "$HOME/.gocker/turn" ] && say turn "$(head -c 20 "$HOME/.gocker/turn")"
if command -v ip >/dev/null 2>&1; then ip -o addr show scope global 2>/dev/null | awk '{sub("/.*","",$4); print "addr=" $4}'; fi
exit 0
`

// facts is what factsScript said.
type facts struct {
	kernel, arch, os, user string
	cores                  int
	memTotal, memUsed      uint64
	memKnown               bool // memUsed is real
	diskTotal, diskUsed    uint64
	load                   float64
	uptime                 int64
	cpuBusy, cpuAll        uint64 // counters since the start of the machine
	docker, root           bool
	socket, locked         string
	addrs                  []string
	turn                   int // see core.SettingTurn
}

func (l *link) probe(ctx context.Context) (facts, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := l.run(ctx, factsScript, &limited{w: &out, left: 64 << 10}); err != nil {
		return facts{}, explain(err, l.name(), l.target())
	}
	f := parseFacts(out.String())
	var other error
	l.mu.Lock()
	mine := l.turn
	l.mu.Unlock()
	if f.turn > mine {
		other = offline("server_taken", core.Tf(
			"Another Gocker panel looks after the server %s now, because this one was moved to another computer. This panel leaves it alone.",
			"%s sunucusuna artık başka bir Gocker paneli bakıyor, çünkü bu panel başka bir bilgisayara taşındı. Bu panel sunucuya dokunmuyor.", l.name()))
	}
	l.mu.Lock()
	l.taken = other
	l.mu.Unlock()
	return f, other
}

// claim tells a server that this panel looks after it, so that the one it was moved from does not any more.
func (l *link) claim(ctx context.Context) error {
	l.mu.Lock()
	mine := l.turn
	l.mu.Unlock()
	return l.run(ctx, `umask 077; mkdir -p "$HOME/.gocker" && echo `+strconv.Itoa(mine)+` > "$HOME/.gocker/turn"`, io.Discard)
}

// behind tells that the server does not know yet that this panel took over.
func (l *link) behind(f facts) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return f.turn < l.turn
}

func (l *link) setTurn(n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.turn = n
}

func (l *link) isTaken() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.taken != nil
}

func parseFacts(s string) facts {
	var f facts
	num := func(v string) uint64 { n, _ := strconv.ParseUint(strings.TrimSpace(v), 10, 64); return n }
	var free uint64
	for line := range strings.Lines(s) {
		k, v, _ := strings.Cut(strings.TrimRight(line, "\r\n"), "=")
		switch k {
		case "kernel":
			f.kernel = v
		case "arch":
			f.arch = v
		case "os":
			f.os = v
		case "user":
			f.user = v
		case "cores":
			f.cores = int(num(v))
		case "mem_total":
			f.memTotal = num(v)
		case "mem_free":
			free, f.memKnown = num(v), true
		case "load":
			f.load, _ = strconv.ParseFloat(v, 64)
		case "uptime":
			f.uptime = int64(num(v))
		case "cpu":
			for i, n := range strings.Fields(v) {
				if i == 0 || i > 8 { // the name; time of guests is already counted
					continue
				}
				f.cpuAll += num(n)
				if i != 4 && i != 5 { // idle, waiting for the disk
					f.cpuBusy += num(n)
				}
			}
		case "disk":
			if p := strings.Fields(v); len(p) == 2 {
				f.diskTotal, f.diskUsed = num(p[0])<<10, num(p[1])<<10
			}
		case "docker":
			f.docker = true
		case "socket":
			if f.socket == "" {
				f.socket = v
			}
		case "locked":
			if f.locked == "" {
				f.locked = v
			}
		case "root":
			f.root = true
		case "turn":
			f.turn = int(num(v) & 0xffffff)
		case "addr":
			if ip, err := netip.ParseAddr(v); err == nil && public(ip) {
				f.addrs = append(f.addrs, ip.String())
			}
		}
	}
	if f.memKnown && free <= f.memTotal {
		f.memUsed = f.memTotal - free
	}
	if f.os == "" {
		f.os = f.kernel
	}
	return f
}

// public tells whether an address can be reached from the internet, as far as the number shows it.
func public(ip netip.Addr) bool {
	shared := netip.MustParsePrefix("100.64.0.0/10") // of providers and of networks like Tailscale
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !shared.Contains(ip.Unmap())
}

// noEngine tells what is missing before apps can run on a server.
func (f facts) noEngine(name string) *core.Error {
	switch {
	case f.locked != "":
		return offline("server_docker_locked", core.Tf(
			"The account %s may not use Docker on the server %s yet.",
			"%s hesabının %s sunucusunda Docker'ı kullanma izni henüz yok.", f.user, name))
	case f.docker:
		return offline("server_docker_off", core.Tf("Docker is installed on the server %s, but it is not running.", "Docker %s sunucusunda kurulu ama çalışmıyor.", name))
	}
	return offline("server_no_docker", core.Tf("Docker is not installed on the server %s yet.", "%s sunucusunda Docker henüz kurulu değil.", name))
}

// prepareScript installs Docker with its own installer where it is missing, starts it and lets the account use it.
const prepareScript = `set -e
export LC_ALL=C
exec 2>&1
if [ "$(id -u)" = 0 ]; then as=; else as="sudo -n"; fi
if [ "$(uname -s)" != Linux ]; then echo "Install Docker Desktop on this system by hand."; exit 1; fi
if ! command -v docker >/dev/null 2>&1; then
  echo "Downloading Docker's installer from https://get.docker.com"
  file=$(mktemp)
  if command -v curl >/dev/null 2>&1; then curl -fsSL https://get.docker.com -o "$file"; else wget -qO "$file" https://get.docker.com; fi
  $as sh "$file"
  rm -f "$file"
fi
if command -v systemctl >/dev/null 2>&1; then $as systemctl enable --now docker; else $as service docker start || true; fi
if [ -n "$as" ] && ! id -nG | tr ' ' '\n' | grep -qx docker; then
  $as usermod -aG docker "$(id -un)"
  echo "The account $(id -un) may use Docker now."
fi
echo "Done."
`
