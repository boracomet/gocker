package metrics

import "golang.org/x/sys/unix"

// fileCache is the memory ZFS uses for its file cache and gives back when programs need it. FreeBSD counts it as in use.
func fileCache() uint64 {
	size, err := unix.SysctlUint64("kstat.zfs.misc.arcstats.size")
	if err != nil {
		return 0 // no ZFS
	}
	least, err := unix.SysctlUint64("vfs.zfs.arc.min")
	if err != nil {
		if least, err = unix.SysctlUint64("vfs.zfs.arc_min"); err != nil { // before FreeBSD 13
			return 0
		}
	}
	return size - min(size, least)
}

func isCard(string) bool { return false }
