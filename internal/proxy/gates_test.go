package proxy

import (
	"io"
	"net"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// answering is an app that says its name and then repeats all it hears until the other side has finished.
func answering(t *testing.T, name string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.WriteString(c, name+":")
				_, _ = io.Copy(c, c)
				_, _ = io.WriteString(c, ":bye")
			}()
		}
	}()
	return l.Addr().String()
}

// freePort is one that nobody has at the moment.
func freePort(t *testing.T, proto string) int {
	t.Helper()
	if proto == core.UDP {
		c, err := net.ListenPacket("udp", ":0")
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		return c.LocalAddr().(*net.UDPAddr).Port
	}
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func knock(t *testing.T, proto string, port int) net.Conn {
	t.Helper()
	c, err := net.Dial(proto, "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	return c
}

func said(t *testing.T, c net.Conn, want string) {
	t.Helper()
	b := make([]byte, len(want))
	if _, err := io.ReadFull(c, b); err != nil || string(b) != want {
		t.Fatalf("%q %v, want %q", b, err, want)
	}
}

func TestGateTCP(t *testing.T) {
	g := &guard{}
	p := New(Options{Shield: g})
	defer p.gates.close()
	one, two := answering(t, "one"), answering(t, "two")
	o := core.Opening{ID: "open_1", AppID: "app_1", AppName: "Mine", Port: freePort(t, core.TCP), Proto: core.TCP, Targets: []string{one}}
	p.Open([]core.Opening{o})
	if why := p.Trouble("open_1"); !why.IsZero() {
		t.Fatal(why.EN)
	}
	c := knock(t, "tcp", o.Port)
	said(t, c, "one:")
	_, _ = io.WriteString(c, "hello")
	said(t, c, "hello")

	o.Targets = []string{"127.0.0.1:1", two} // a new version, and a copy that does not answer
	p.Open([]core.Opening{o})
	said(t, knock(t, "tcp", o.Port), "two:")
	_, _ = io.WriteString(c, "still") // who is in stays with the old one
	_ = c.(*net.TCPConn).CloseWrite()
	if b, err := io.ReadAll(c); err != nil || string(b) != "still:bye" {
		t.Errorf("one side was done before the other: %q %v", b, err)
	}

	shut := func(why string) {
		t.Helper()
		if b, _ := io.ReadAll(knock(t, "tcp", o.Port)); len(b) != 0 {
			t.Errorf("%s: %q", why, b)
		}
	}
	in := knock(t, "tcp", o.Port)
	said(t, in, "two:")
	o.From = []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}
	p.Open([]core.Opening{o})
	if _, err := io.ReadAll(in); isTimeout(err) {
		t.Error("somebody who is not named any more stays in")
	}
	shut("not named")
	o.From = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	p.Open([]core.Opening{o})
	said(t, knock(t, "tcp", o.Port), "two:")
	in = knock(t, "tcp", o.Port)
	said(t, in, "two:")
	p.gates.open["open_1"].lookAround()
	_, _ = io.WriteString(in, "hello")
	said(t, in, "hello") // nothing is wrong with him
	g.away.Store(true)
	shut("shut out by the firewall")
	p.gates.open["open_1"].lookAround()
	if _, err := io.ReadAll(in); isTimeout(err) {
		t.Error("somebody who was shut out while he was in stays in")
	}
	g.away.Store(false)
	o.Blocked = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
	p.Open([]core.Opening{o})
	shut("blocked for the app")
	o.Blocked = nil
	o.Targets = nil
	p.Open([]core.Opening{o})
	shut("the app does not run")

	p.Open(nil)
	if c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(o.Port)); err == nil {
		_ = c.Close()
		t.Error("the port is still open")
	}
}

func isTimeout(err error) bool {
	e, ok := err.(net.Error)
	return ok && e.Timeout()
}

// A port that another program has is taken as soon as that one is gone.
func TestGateWaitsForItsPort(t *testing.T) {
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	p := New(Options{})
	p.retry = 10 * time.Millisecond
	defer p.gates.close()
	if p.CanOpen(port, core.TCP).IsZero() {
		t.Error("nobody said that the port is taken")
	}
	p.Open([]core.Opening{{ID: "open_1", Port: port, Proto: core.TCP, Targets: []string{answering(t, "app")}}})
	if p.Trouble("open_1").IsZero() {
		t.Error("nobody said that the port is not open")
	}
	_ = l.Close()
	eventually(t, "the port", func() bool { return p.Trouble("open_1").IsZero() })
	said(t, knock(t, "tcp", port), "app:")
}

func TestGateUDP(t *testing.T) {
	app := func(name string) string {
		c, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		go func() {
			b := make([]byte, 2000)
			for {
				n, from, err := c.ReadFrom(b)
				if err != nil {
					return
				}
				_, _ = c.WriteTo([]byte(name+":"+string(b[:n])), from)
			}
		}()
		return c.LocalAddr().String()
	}
	p := New(Options{})
	p.quiet = 300 * time.Millisecond
	defer p.gates.close()
	o := core.Opening{ID: "open_1", Port: freePort(t, core.UDP), Proto: core.UDP, Targets: []string{app("one")}}
	p.Open([]core.Opening{o})
	ask := func(c net.Conn, text, want string) {
		t.Helper()
		b := make([]byte, 2000)
		_, _ = io.WriteString(c, text)
		if n, err := c.Read(b); err != nil || string(b[:n]) != want {
			t.Fatalf("%q %v, want %q", b[:n], err, want)
		}
	}
	a, b := knock(t, "udp", o.Port), knock(t, "udp", o.Port)
	ask(a, "a", "one:a")
	ask(b, "b", "one:b")
	ask(a, "again", "one:again")
	o.Targets = []string{app("two")}
	p.Open([]core.Opening{o})
	eventually(t, "the end of what was said to the old version", func() bool { return p.talking("open_1") == 0 })
	ask(a, "a", "two:a")
	if p.talking("open_1") != 1 {
		t.Error("one visitor, one talk")
	}
	eventually(t, "the end of a quiet talk", func() bool { return p.talking("open_1") == 0 })
	eventually(t, "nobody to count", func() bool {
		p.gates.guests.mu.Lock()
		defer p.gates.guests.mu.Unlock()
		return p.gates.guests.n == 0
	})
}

func (p *Proxy) talking(id string) int {
	g := p.gates.open[id]
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.talks)
}
