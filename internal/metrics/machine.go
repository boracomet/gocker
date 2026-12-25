package metrics

import (
	"context"
	"log/slog"
	"os"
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

	"github.com/boracomet/gocker/internal/lazyre"
)

// raw is one reading of the counters; rates come from the difference of two.
type raw struct {
	at                  time.Time
	busy, total         float64 // processor seconds
	cpuOK               bool
	memUsed, memTotal   uint64
	memOK               bool
	diskUsed, diskTotal uint64
	fullUsed, fullTotal uint64
	diskOK              bool
	net                 map[string]netCount
	netOK               bool
	io                  map[string]netCount // bytes read and written, by disk
	ioOK                bool
	load1               float64
	loadOK              bool
	selfCPU             float64 // processor seconds of Gocker itself
	selfMem             uint64
	selfOK              bool
}

// disk notes the disk with the data of Gocker, which comes first, and the one with the least room left in relation to
// its size: that one is the first to stop something.
func (r *raw) disk(used, total uint64, own bool) {
	if own {
		r.diskUsed, r.diskTotal, r.diskOK = used, total, true
	}
	if r.fullTotal == 0 || float64(used)/float64(total) > float64(r.fullUsed)/float64(r.fullTotal) {
		r.fullUsed, r.fullTotal = used, total
	}
}

type netCount struct{ rx, tx uint64 }

type source interface{ read(ctx context.Context) raw }

type hostSource struct {
	dirs   []string // the data of Gocker, and that of the containers, which can lie on another disk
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
		for i, dir := range h.dirs {
			if d, err := disk.UsageWithContext(ctx, dir); err == nil && d.Total >= d.Free && d.Total > 0 {
				r.disk(d.Total-d.Free, d.Total, i == 0)
			}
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
	h.part("disk traffic", func() {
		if ds, err := disk.IOCountersWithContext(ctx); err == nil && len(ds) > 0 {
			r.io, r.ioOK = map[string]netCount{}, true
			for name, d := range ds {
				if wholeDisk(name) {
					r.io[name] = netCount{d.ReadBytes, d.WriteBytes}
				}
			}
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
var stacked = lazyre.New(`^br\d+$|^[a-z0-9]+\.\d+$`)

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

// partition matches the names Linux gives to parts of a disk, whose bytes the disk itself counts too.
var partition = lazyre.New(`^((s|h|v|xv)d[a-z]+\d+|(nvme\d+n\d+|mmcblk\d+|nbd\d+)p\d+)$`)

// wholeDisk leaves out everything that is built on another disk: partitions, volumes, RAID, files used as disks.
func wholeDisk(name string) bool {
	for _, p := range []string{"loop", "ram", "zram", "dm-", "md", "sr", "fd", "cd", "pass", "drbd", "bcache"} {
		if strings.HasPrefix(name, p) {
			return false
		}
	}
	return !partition.MatchString(name)
}

// perSecond adds up what the counters gained. A new one or one that started again has no honest difference.
func perSecond(prev, cur map[string]netCount, dt float64) (in, out uint64) {
	for name, c := range cur {
		if p, ok := prev[name]; ok && c.rx >= p.rx && c.tx >= p.tx {
			in, out = in+c.rx-p.rx, out+c.tx-p.tx
		}
	}
	return uint64(float64(in) / dt), uint64(float64(out) / dt)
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
	r.FullUsed, r.FullTotal = cur.fullUsed, cur.fullTotal
	if dt := cur.at.Sub(prev.at).Seconds(); prev.netOK && cur.netOK && dt > 0 {
		r.NetRx, r.NetTx = perSecond(prev.net, cur.net, dt)
		r.NetOK = true
	}
	if dt := cur.at.Sub(prev.at).Seconds(); prev.ioOK && cur.ioOK && dt > 0 {
		r.DiskRead, r.DiskWrite = perSecond(prev.io, cur.io, dt)
		r.IOOK = true
	}
	if cur.loadOK {
		r.Load1, r.LoadOK = cur.load1, true
	}
	return r
}
