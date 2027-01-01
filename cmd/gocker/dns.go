package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"runtime"
	"strings"
	"time"
)

// parseDNSAddrs splits a comma-separated GOCKER_DNS list (such as
// "1.1.1.1,8.8.8.8:53,2606:4700:4700::1111,[2001:4860:4860::8888]:53")
// into host:port entries.
func parseDNSAddrs(raw string) ([]string, error) {
	var addrs []string
	for _, part := range strings.Split(raw, ",") {
		s := strings.TrimSpace(part)
		if s == "" {
			continue
		}
		if ap, err := netip.ParseAddrPort(s); err == nil {
			addrs = append(addrs, ap.String())
			continue
		}
		if a, err := netip.ParseAddr(s); err == nil {
			addrs = append(addrs, net.JoinHostPort(a.String(), "53"))
			continue
		}
		return nil, errors.New("GOCKER_DNS: use IP addresses separated by commas, such as 1.1.1.1,8.8.8.8")
	}
	return addrs, nil
}

// customResolver returns a pure-Go resolver that tries each addr in order,
// failing over both when dialing fails and when a server drops or fails a query.
func customResolver(addrs []string) *net.Resolver {
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			var last error
			for i, addr := range addrs {
				conn, err := d.DialContext(ctx, network, addr)
				if err != nil {
					last = err
					continue
				}
				if i == len(addrs)-1 {
					return conn, nil
				}
				fc := &dnsFailoverConn{
					ctx:     ctx,
					network: network,
					addrs:   addrs,
					idx:     i,
					conn:    conn,
				}
				// net.Resolver checks for net.PacketConn to decide between UDP
				// datagrams and length-prefixed TCP DNS framing.
				if strings.HasPrefix(network, "udp") {
					return &dnsPacketFailoverConn{fc}, nil
				}
				return fc, nil
			}
			return nil, last
		},
	}
}

// dnsFailoverConn wraps a DNS net.Conn so that if the current server fails or
// times out before sending a response, the saved query is replayed to the next
// configured server without exceeding the caller's deadline.
type dnsFailoverConn struct {
	ctx           context.Context
	network       string
	addrs         []string
	idx           int
	conn          net.Conn
	query         []byte
	deadline      time.Time
	readDeadline  time.Time
	writeDeadline time.Time
	gotData       bool
}

func (c *dnsFailoverConn) effectiveReadDeadline() time.Time {
	d := c.readDeadline
	if !c.deadline.IsZero() && (d.IsZero() || c.deadline.Before(d)) {
		d = c.deadline
	}
	if ctxD, ok := c.ctx.Deadline(); ok && (d.IsZero() || ctxD.Before(d)) {
		d = ctxD
	}
	return d
}

func (c *dnsFailoverConn) attemptReadDeadline(overall time.Time, hasNext bool) time.Time {
	if !hasNext {
		return overall
	}
	now := time.Now()
	remaining := len(c.addrs) - c.idx
	if overall.IsZero() {
		return now.Add(2 * time.Second)
	}
	left := overall.Sub(now)
	if left <= 0 {
		return overall
	}
	slice := left / time.Duration(remaining)
	if slice < 250*time.Millisecond {
		slice = min(left, 250*time.Millisecond)
	}
	return now.Add(slice)
}

func (c *dnsFailoverConn) nextServer() bool {
	var d net.Dialer
	for c.idx+1 < len(c.addrs) {
		c.idx++
		if c.conn != nil {
			_ = c.conn.Close()
			c.conn = nil
		}
		conn, err := d.DialContext(c.ctx, c.network, c.addrs[c.idx])
		if err != nil {
			continue
		}
		c.conn = conn
		if !c.deadline.IsZero() {
			_ = c.conn.SetDeadline(c.deadline)
		}
		if !c.writeDeadline.IsZero() {
			_ = c.conn.SetWriteDeadline(c.writeDeadline)
		}
		if len(c.query) > 0 {
			if _, err := c.conn.Write(c.query); err != nil {
				continue
			}
		}
		return true
	}
	return false
}

func (c *dnsFailoverConn) Write(p []byte) (int, error) {
	c.query = append(c.query[:0], p...)
	c.gotData = false
	for {
		n, err := c.conn.Write(p)
		if err == nil {
			return n, nil
		}
		if !c.nextServer() {
			return n, err
		}
		return len(p), nil
	}
}

func (c *dnsFailoverConn) Read(b []byte) (int, error) {
	overall := c.effectiveReadDeadline()
	for {
		hasNext := !c.gotData && c.idx+1 < len(c.addrs)
		if !hasNext {
			_ = c.conn.SetReadDeadline(overall)
			n, err := c.conn.Read(b)
			if n > 0 {
				c.gotData = true
			}
			return n, err
		}
		attempt := c.attemptReadDeadline(overall, true)
		_ = c.conn.SetReadDeadline(attempt)
		n, err := c.conn.Read(b)
		if err == nil {
			c.gotData = true
			return n, nil
		}
		if !overall.IsZero() && !time.Now().Before(overall) {
			return n, err
		}
		if c.ctx.Err() != nil {
			return n, err
		}
		if !c.nextServer() {
			return n, err
		}
	}
}

func (c *dnsFailoverConn) Close() error {
	if c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

func (c *dnsFailoverConn) LocalAddr() net.Addr  { return c.conn.LocalAddr() }
func (c *dnsFailoverConn) RemoteAddr() net.Addr { return c.conn.RemoteAddr() }

func (c *dnsFailoverConn) SetDeadline(t time.Time) error {
	c.deadline = t
	return c.conn.SetDeadline(t)
}

func (c *dnsFailoverConn) SetReadDeadline(t time.Time) error {
	c.readDeadline = t
	return c.conn.SetReadDeadline(t)
}

func (c *dnsFailoverConn) SetWriteDeadline(t time.Time) error {
	c.writeDeadline = t
	return c.conn.SetWriteDeadline(t)
}

// dnsPacketFailoverConn implements net.PacketConn for UDP DNS sockets so
// net.Resolver uses datagram framing instead of 2-byte TCP length prefixes.
type dnsPacketFailoverConn struct{ *dnsFailoverConn }

func (c *dnsPacketFailoverConn) ReadFrom(p []byte) (int, net.Addr, error) {
	n, err := c.Read(p)
	return n, c.RemoteAddr(), err
}

func (c *dnsPacketFailoverConn) WriteTo(p []byte, _ net.Addr) (int, error) {
	return c.Write(p)
}

// configureDNS applies GOCKER_DNS when set, and on Linux warns once when
// /etc/resolv.conf is missing (such as on stock Android) so outbound lookup
// failures are easy to diagnose.
func configureDNS() error {
	raw := strings.TrimSpace(os.Getenv("GOCKER_DNS"))
	if raw != "" {
		addrs, err := parseDNSAddrs(raw)
		if err != nil {
			return err
		}
		if len(addrs) > 0 {
			net.DefaultResolver = customResolver(addrs)
			slog.Info("using DNS servers from GOCKER_DNS", "servers", strings.Join(addrs, ","))
			return nil
		}
	}
	if runtime.GOOS == "linux" && !exists("/etc/resolv.conf") {
		slog.Warn("no /etc/resolv.conf found; DNS lookups may fail on [::1]:53. Set GOCKER_DNS=1.1.1.1,8.8.8.8 if this device has no system resolver")
	}
	return nil
}
