package runtime

import (
	"errors"
	"net"
	"strconv"
	"time"
)

// freePort returns want when nobody uses it, else any free port.
func freePort(want int) (int, error) {
	for range 10 {
		l, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(want))
		if err == nil {
			port := l.Addr().(*net.TCPAddr).Port
			l.Close()
			if !answers(port) {
				return port, nil
			}
		} else if want == 0 {
			return 0, err
		}
		want = 0
	}
	return 0, errors.New("no free port")
}

// answers reports whether somebody listens on a port. Some systems let two programs have the same port when one
// of them listens on all addresses or on IPv6 only, so being able to listen there proves nothing.
func answers(port int) bool {
	for _, host := range []string{"127.0.0.1", "::1"} {
		c, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 250*time.Millisecond)
		if err == nil {
			c.Close()
			return true
		}
	}
	return false
}
