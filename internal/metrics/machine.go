package metrics

import (
	"context"
	"log/slog"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/process"
)

// raw is one reading of the counters; rates come from the difference of two.
type raw struct {
	at                  time.Time
	busy, total         float64 // processor seconds
	cpuOK               bool
	memUsed, memTotal   uint64
	memOK               bool
	diskUsed, diskTotal uint64
	diskOK              bool
	net                 map[string]netCount
	netOK               bool
	load1               float64
	loadOK              bool
	selfCPU             float64 // processor seconds of Gocker itself
	selfMem             uint64
	selfOK              bool
}

type netCount struct{ rx, tx uint64 }

type source interface{ read(ctx context.Context) raw }

type hostSource struct {
	dir    string
	self   *process.Process
	broken map[string]bool // parts that panicked once; it is logged only then
}

// part measures one thing. A panic in there, for example over a file in /proc that is empty inside a container,
// would end the panel, the proxy and the apps; this way only that figure is missing.
func (h *hostSource) part(name string, measure func()) {
	defer func() {
		if v := recover(); v != nil && !h.broken[name] {
			if h.broken == nil {
				h.broken = map[string]bool{}
			}
			h.broken[name] = true
			slog.Error("panic while measuring the machine", "part", name, "err", v)
		}
	}()
	measure()
}

func (h *hostSource) read(ctx context.Context) raw {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	r := raw{at: time.Now()}
	h.part("cpu", func() {
		if t, err := cpu.TimesWithContext(ctx, false); err == nil && len(t) == 1 {
			c := t[0]
			// Guest time is already part of user time.
			r.total = c.User + c.System + c.Idle + c.Nice + c.Iowait + c.Irq + c.Softirq + c.Steal
			r.busy, r.cpuOK = r.total-c.Idle-c.Iowait, true
		}
	})
	// Total minus available: buffers and cache are handed out on demand, so they are not "used".
	h.part("memory", func() {
		if m, err := mem.VirtualMemoryWithContext(ctx); err == nil && m.Total >= m.Available && m.Total > 0 {
			used := m.Total - m.Available
			r.memUsed, r.memTotal, r.memOK = used-min(used, fileCache()), m.Total, true
		}
	})
	// Used is everything that is no longer free to write, which is what "almost full" means.
	h.part("disk", func() {
		if d, err := disk.UsageWithContext(ctx, h.dir); err == nil && d.Total >= d.Free && d.Total > 0 {
			r.diskUsed, r.diskTotal, r.diskOK = d.Total-d.Free, d.Total, true
		}
	})
	h.part("network", func() {
		if ifs, err := net.IOCountersWithContext(ctx, true); err == nil {
			all := map[string]netCount{}
			for _, i := range ifs {
				all[i.Name] = netCount{i.BytesRecv, i.BytesSent}
			}
			r.net, r.netOK = cards(all, isCard), true
		}
	})
	if runtime.GOOS != "windows" {
		h.part("load", func() {
			if l, err := load.AvgWithContext(ctx); err == nil {
				r.load1, r.loadOK = l.Load1, true
			}
		})
	}
	h.part("gocker", func() {
		if h.self == nil {
			h.self, _ = process.NewProcessWithContext(ctx, int32(os.Getpid()))
		}
		if h.self != nil {
			if m, err := h.self.MemoryInfoWithContext(ctx); err == nil {
				r.selfMem = m.RSS
			}
			if t, err := h.self.TimesWithContext(ctx); err == nil {
				r.selfCPU, r.selfOK = t.User+t.System, true
			}
		}
	})
	return r
}

// reclaimable reads the statistics of the ZFS cache: everything above its minimum can be given back.
func reclaimable(stats string) uint64 {
	v := map[string]uint64{}
	for line := range strings.Lines(stats) {
		if f := strings.Fields(line); len(f) == 3 && (f[0] == "size" || f[0] == "c_min") { // name, type, value
			v[f[0]], _ = strconv.ParseUint(f[2], 10, 64)
		}
	}
	return v["size"] - min(v["size"], v["c_min"])
}

// cards keeps the interfaces whose traffic counts. Everything built on a card (bonds, VLANs, bridges) carries the
// same bytes again. Where the system names no device, as in containers, the names decide.
func cards(all map[string]netCount, isCard func(string) bool) map[string]netCount {
	devices, named := map[string]netCount{}, map[string]netCount{}
	for name, c := range all {
		if isCard(name) {
			devices[name] = c
		}
		if realInterface(name) {
			named[name] = c
		}
	}
	if len(devices) > 0 {
		return devices
	}
	return named
}

// virtualPrefixes are interfaces whose traffic either never leaves the machine or is already
// counted on a real card: bridges, container pairs, tunnels, bundles of cards.
var virtualPrefixes = []string{
	"lo", "docker", "veth", "br-", "virbr", "vmbr", "lxdbr", "incusbr", "cni", "flannel", "cali", "podman", "tun", "tap", "wg", "utun", "tailscale", "zt",
	"awdl", "llw", "anpi", "ap1", "bridge", "gif", "stf", "vmnet", "vboxnet", "vethernet", "isatap", "teredo", "epair", "pflog", "pfsync", "enc",
	"bond", "team", "lagg", "vlan", "vxlan", "dummy", "ifb", "macvlan", "macvtap", "sit", "ip6tnl", "gre",
}

// stacked matches a bridge such as br0 and a VLAN such as eth0.100.
var stacked = regexp.MustCompile(`^br\d+$|^[a-z0-9]+\.\d+$`)

func realInterface(name string) bool {
	n := strings.ToLower(name)
	if strings.HasPrefix(n, "local area connection*") || strings.Contains(n, "loopback") || stacked.MatchString(n) {
		return false
	}
	for _, p := range virtualPrefixes {
		if strings.HasPrefix(n, p) {
			// Windows calls real cards "Local Area Connection"; "lo" alone must not match them.
			if p == "lo" && n != "lo" && !strings.HasPrefix(n, "lo0") {
				continue
			}
			return false
		}
	}
	return true
}

// compute turns two readings into a sample.
func compute(prev, cur raw) Reading {
	r := Reading{Sample: Sample{At: cur.at.UnixMilli()}, Cores: runtime.NumCPU()}
	if prev.cpuOK && cur.cpuOK && cur.total > prev.total {
		r.CPU, r.CPUOK = min(100, max(0, (cur.busy-prev.busy)/(cur.total-prev.total)*100)), true
	}
	if cur.memOK {
		r.MemUsed, r.MemTotal, r.MemOK = cur.memUsed, cur.memTotal, true
	}
	if cur.diskOK {
		r.DiskUsed, r.DiskTotal, r.DiskOK = cur.diskUsed, cur.diskTotal, true
	}
	if dt := cur.at.Sub(prev.at).Seconds(); prev.netOK && cur.netOK && dt > 0 {
		var rx, tx uint64
		for name, c := range cur.net {
			p, ok := prev.net[name]
			// A new interface or a counter that started again has no honest difference.
			if !ok || c.rx < p.rx || c.tx < p.tx {
				continue
			}
			rx, tx = rx+c.rx-p.rx, tx+c.tx-p.tx
		}
		r.NetRx, r.NetTx, r.NetOK = uint64(float64(rx)/dt), uint64(float64(tx)/dt), true
	}
	if cur.loadOK {
		r.Load1, r.LoadOK = cur.load1, true
	}
	return r
}
