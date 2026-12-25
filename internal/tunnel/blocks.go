package tunnel

import (
	"net/netip"
	"slices"
	"strings"
)

// The last 64 addresses of the tunnel's network belong to machines and not to devices: 32 for doors, and before them
// 32 for servers with a tunnel of their own. They are set aside from the beginning, so that a server that comes later
// needs no new settings anywhere.
const (
	blockBits  = 27
	maxPlaces  = 30 // this machine and 29 servers
	doorsShift = 20000
	doorsFrom  = doorsShift + 1 // a door never uses a lower port: those need rights, and other programs live there
	maxPort    = 65535
)

// doorsBlock holds one address for every machine. ok is false when the network is too small for it.
func doorsBlock(network netip.Prefix) (block netip.Prefix, ok bool) { return lastBlock(network, 32) }

// ownBlock is for servers with a tunnel of their own.
func ownBlock(network netip.Prefix) (block netip.Prefix, ok bool) { return lastBlock(network, 64) }

// lastBlock is the block of 32 addresses that begins so many before the end of the network.
func lastBlock(network netip.Prefix, before int) (netip.Prefix, bool) {
	if !network.IsValid() || !network.Addr().Is4() || network.Bits() > 25 {
		return netip.Prefix{}, false
	}
	size := 1 << (32 - network.Bits())
	return netip.PrefixFrom(plus(network.Masked().Addr(), size-before), blockBits), true
}

func plus(a netip.Addr, n int) netip.Addr {
	b := a.As4()
	v := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
	v += uint32(n)
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
}

// inBlocks reports whether an address belongs to a machine behind the doors.
func inBlocks(network netip.Prefix, ip netip.Addr) bool {
	doors, _ := doorsBlock(network)
	own, _ := ownBlock(network)
	return doors.Contains(ip) || own.Contains(ip)
}

// placeAddr is not valid without a block.
func placeAddr(block netip.Prefix, place int) netip.Addr {
	if !block.IsValid() {
		return netip.Addr{}
	}
	return plus(block.Addr(), place)
}

func blockAddrs(block netip.Prefix) []netip.Addr {
	out := make([]netip.Addr, maxPlaces)
	for i := range out {
		out[i] = placeAddr(block, i+1)
	}
	return out
}

// roomForDoors returns the block unless a device from before sits in one of the two.
func roomForDoors(network netip.Prefix, devices []netip.Addr) (netip.Prefix, bool) {
	block, ok := doorsBlock(network)
	if !ok || slices.ContainsFunc(devices, func(ip netip.Addr) bool { return inBlocks(network, ip) }) {
		return netip.Prefix{}, false
	}
	return block, true
}

// doorPort is the number a port has inside the tunnel. A program that holds the port on all addresses of this machine,
// as SSH does with 22, would otherwise be in the way.
func doorPort(target int) int {
	if target > maxPort-doorsShift {
		return target
	}
	return target + doorsShift
}

// allowedIPs is what a device sends through the tunnel.
func allowedIPs(network netip.Prefix, doors netip.Prefix) string {
	all := []string{serverAddr(network).String() + "/32"}
	if doors.IsValid() {
		all = append(all, doors.String())
	}
	return strings.Join(all, ", ")
}
