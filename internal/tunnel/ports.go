package tunnel

import "net"

// udpTaken reports whether another program already uses a UDP address. Only a clear "in use" counts: a port
// that needs more rights than Gocker has may still be free for WireGuard.
func udpTaken(addr string) bool {
	for _, network := range []string{"udp4", "udp6"} {
		c, err := net.ListenPacket(network, addr)
		if err == nil {
			_ = c.Close()
		} else if portBusy(err) {
			return true
		}
	}
	return false
}

// freePort is the usual port, or the next one nobody uses.
func (s *Service) freePort() int {
	for port := defaultPort; port < defaultPort+50; port++ {
		if !s.udpTaken(port) {
			return port
		}
	}
	return defaultPort
}
