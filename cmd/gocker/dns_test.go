package main

import (
	"context"
	"net"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// nameServer answers every question for an IPv4 address with 192.0.2.42, or does what mode says.
func nameServer(t *testing.T, mode string) (addr string, asked *atomic.Int32) {
	t.Helper()
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	asked = new(atomic.Int32)
	go func() {
		b := make([]byte, 512)
		for {
			n, from, err := c.ReadFrom(b)
			if err != nil {
				return
			}
			asked.Add(1)
			end := 12
			for end < n && b[end] != 0 {
				end += int(b[end]) + 1
			}
			end += 5 // the last label, type and class
			if mode == "silent" || end > n {
				continue
			}
			a := append([]byte{}, b[:end]...)
			a[2], a[3] = 0x81, 0x80
			copy(a[6:12], make([]byte, 6))
			switch {
			case mode == "fails":
				a[3] |= 2
			case mode == "refuses":
				a[3] |= 5
			case b[end-3] == 1: // type A
				a[7] = 1
				a = append(a, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4, 192, 0, 2, 42)
			}
			_, _ = c.WriteTo(a, from)
		}
	}()
	return c.LocalAddr().String(), asked
}

func TestNextNameServer(t *testing.T) {
	for _, mode := range []string{"silent", "fails", "refuses"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			bad, asked := nameServer(t, mode)
			good, _ := nameServer(t, "")
			r := resolver([]string{bad, good})
			dial := r.Dial // a machine may be set to ask over TCP, which these servers do not speak
			r.Dial = func(ctx context.Context, _, addr string) (net.Conn, error) { return dial(ctx, "udp", addr) }
			ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
			defer stop()
			look := func() {
				t.Helper()
				if ips, err := r.LookupHost(ctx, "example.test."); err != nil || !slices.Contains(ips, "192.0.2.42") {
					t.Fatalf("%v %v", ips, err)
				}
			}
			look()
			before := asked.Load()
			for range 3 {
				look()
			}
			if n := asked.Load() - before; n != 0 {
				t.Errorf("the bad server was asked %d times more, although the other one answers", n)
			}
		})
	}
}
