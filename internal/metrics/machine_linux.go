package metrics

import (
	"bytes"
	"os"
	"path/filepath"
)

// fileCache is the memory ZFS uses for its file cache and gives back when programs need it. Linux does not
// count it as available, unlike the cache of other file systems.
func fileCache() uint64 {
	stats, err := os.ReadFile("/proc/spl/kstat/zfs/arcstats")
	if err != nil {
		return 0
	}
	// An LXC container sees its own memory but the cache of its host.
	if mounts, err := os.ReadFile("/proc/self/mountinfo"); err != nil || bytes.Contains(mounts, []byte(" /proc/meminfo ")) {
		return 0
	}
	return reclaimable(string(stats))
}

// isCard reports whether a network interface is a device and not something Linux built on top of one.
func isCard(name string) bool {
	_, err := os.Stat(filepath.Join("/sys/class/net", name, "device"))
	return err == nil
}
