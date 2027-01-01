package main

import (
	"context"
	"log/slog"
	"net"
	"runtime"
	"sync/atomic"
	"time"
)

// patience is how long one name server may take. Go asks four times in all, so there is time for the next one.
const patience = 2 * time.Second

// resolver asks the name servers in addrs instead of those of the system. It stays with the one that answers: Go asks
// again by itself after a failure, and then the next one has its turn.
func resolver(addrs []string) *net.Resolver {
	var turn atomic.Uint32
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		now := turn.Load()
		next := func() { turn.CompareAndSwap(now, now+1) } // two questions that fail together move on by one
		d := net.Dialer{Timeout: patience}
		c, err := d.DialContext(ctx, network, addrs[int(now)%len(addrs)])
		if err != nil {
			next()
			return nil, err
		}
		if u, ok := c.(*net.UDPConn); ok {
			return question{u, next}, nil
		}
		return c, nil
	}}
}

// question is one that was sent to a name server.
type question struct {
	*net.UDPConn
	next func()
}

func (q question) SetDeadline(t time.Time) error {
	if soon := time.Now().Add(patience); soon.Before(t) {
		t = soon
	}
	return q.UDPConn.SetDeadline(t)
}

func (q question) Read(b []byte) (int, error) {
	n, err := q.UDPConn.Read(b)
	// The low half of the fourth byte says how it went: 2 is a server that failed, 5 one that refuses to answer.
	if err != nil || n > 3 && (b[3]&15 == 2 || b[3]&15 == 5) {
		q.next()
	}
	return n, err
}

// useDNS applies GOCKER_DNS. Android has no /etc/resolv.conf, and without one Go asks a name server on the machine
// itself, where none is.
func useDNS(addrs []string) {
	if len(addrs) > 0 {
		net.DefaultResolver = resolver(addrs)
		slog.Info("names are looked up at the servers in GOCKER_DNS", "servers", addrs)
	} else if runtime.GOOS == "linux" && !exists("/etc/resolv.conf") {
		slog.Warn("this machine has no /etc/resolv.conf, so Gocker may not find names on the internet; name the servers to ask, for example GOCKER_DNS=1.1.1.1,9.9.9.9")
	}
}
