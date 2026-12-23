package listen

import "net"

// Windows gives no open port to the next program, so the panel is away for a few seconds there.

func TCP(addr string) (net.Listener, error) { return net.Listen("tcp", addr) }

func Rest() {}

func Keep() {}
