package servers

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/boracomet/gocker/internal/core"
)

// echo sends back what it gets, and says goodbye when the other side is done.
func echo(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(c, c); _, _ = io.WriteString(c, " bye"); _ = c.Close() }()
		}
	}()
	return l.Addr().String()
}

func code(err error) string {
	var e *core.Error
	if errors.As(err, &e) && e.Message.EN != "" && e.Message.TR != "" {
		return e.Code
	}
	return ""
}

func TestReach(t *testing.T) {
	w, d := newWorld(t), newSSHD(t)
	v, ctx, at := w.join(d), t.Context(), echo(t)
	id := v.row.ID
	if ids := w.s.IDs(); len(ids) != 1 || ids[0] != id || w.s.User(id) != "root" || w.s.User("srv_none") != "" {
		t.Errorf("%v %q", ids, w.s.User(id))
	}
	talk := func() {
		t.Helper()
		c, err := w.s.Reach(ctx, id, at)
		must(t, err)
		defer c.Close()
		_, _ = io.WriteString(c, "hello")
		must(t, c.(interface{ CloseWrite() error }).CloseWrite())
		if raw, _ := io.ReadAll(c); string(raw) != "hello bye" {
			t.Errorf("%q", raw)
		}
	}
	talk()

	free, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	_ = free.Close()
	if _, err := w.s.Reach(ctx, id, free.Addr().String()); code(err) != "server_port_silent" {
		t.Errorf("a closed port: %v", err)
	}
	if _, err := w.s.Reach(ctx, "srv_none", at); !errors.Is(err, errGone) {
		t.Error(err)
	}
	d.forbid = true
	if _, err := w.s.Reach(ctx, id, at); code(err) != "server_no_forwarding" {
		t.Errorf("no forwarding there: %v", err)
	}
	d.forbid = false

	// The connection is made again when somebody needs it.
	c, err := v.link.connect(ctx)
	must(t, err)
	d.drop()
	_ = c.Wait()
	for v.link.current() == c {
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(time.Millisecond)
	}
	talk()

	v.link.mu.Lock()
	v.link.taken = offline("server_taken", core.T("x", "x"))
	v.link.mu.Unlock()
	if _, err := w.s.Reach(ctx, id, at); code(err) != "server_taken" {
		t.Errorf("a server of another panel: %v", err)
	}
	if _, err := w.s.SSH(ctx, id); code(err) != "server_taken" {
		t.Errorf("SSH of a server of another panel: %v", err)
	}
}

func (l *link) current() *ssh.Client {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.client
}

func TestSSHDoor(t *testing.T) {
	w, d, other := newWorld(t), newSSHD(t), newSSHD(t)
	v, ctx := w.join(d), t.Context()
	who := func() string {
		t.Helper()
		conn, err := w.s.SSH(ctx, v.row.ID)
		must(t, err)
		defer conn.Close()
		var key ssh.PublicKey
		_, _ = greet(ctx, conn, target{}, func(_ string, _ net.Addr, k ssh.PublicKey) error { key = k; return errSeen }, hostKeyKinds)
		if key == nil {
			t.Fatal("no SSH server answered")
		}
		return ssh.FingerprintSHA256(key)
	}
	// A server that does not tell: the port the panel uses.
	if got := who(); got != ssh.FingerprintSHA256(d.key) {
		t.Error("another server answered")
	}
	// Behind a router the server knows itself at another address and port.
	d.seen = "203.0.113.9 50000 " + other.host + " " + strconv.Itoa(other.port)
	if got := who(); got != ssh.FingerprintSHA256(d.key) {
		t.Error("what was learned is not remembered")
	}
	v.link.reset(v.link.target())
	if got := who(); got != ssh.FingerprintSHA256(other.key) {
		t.Error("the address the server knows itself at is not used")
	}
	for _, strange := range []string{"a b c d", "1.2.3.4 1 127.0.0.1 99999", "1.2.3.4 1 $(reboot) 22", strings.Repeat("9 ", 300)} {
		d.seen = strange
		v.link.reset(v.link.target())
		if got := who(); got != ssh.FingerprintSHA256(d.key) {
			t.Errorf("%q", strange)
		}
	}
	short, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := w.s.SSH(short, v.row.ID); err == nil {
		t.Error("nobody waits any more")
	}
}

func TestScript(t *testing.T) {
	w, d := newWorld(t), newSSHD(t)
	v, ctx := w.join(d), t.Context()
	id := v.row.ID
	var out strings.Builder
	must(t, w.s.Script(ctx, id, "sh <<'END'\nread -r nothing\necho \"$(id -u) in\"\nEND\necho after", &out))
	if !strings.HasSuffix(out.String(), "after\n") {
		t.Errorf("%q", out.String())
	}
	var failed *ssh.ExitError
	if err := w.s.Script(ctx, id, "exit 4", io.Discard); !errors.As(err, &failed) || failed.ExitStatus() != 4 {
		t.Errorf("a script that fails: %v", err)
	}
	if err := w.s.Script(ctx, "srv_none", "exit 0", io.Discard); !errors.Is(err, errGone) {
		t.Error(err)
	}
	v.link.mu.Lock()
	v.link.taken = offline("server_taken", core.T("x", "x"))
	v.link.mu.Unlock()
	out.Reset()
	if err := w.s.Script(ctx, id, "echo ran", &out); code(err) != "server_taken" || out.Len() > 0 {
		t.Errorf("a server of another panel: %v %q", err, out.String())
	}
}

func TestHost(t *testing.T) {
	w, d := newWorld(t), newSSHD(t)
	v := w.join(d)
	for _, c := range []struct {
		host  string
		addrs []string
		want  string
	}{
		{"203.0.113.9", []string{"203.0.113.4"}, "203.0.113.9"}, {"10.0.0.4", []string{"203.0.113.4"}, "203.0.113.4"},
		{"10.0.0.4", nil, "10.0.0.4"}, {"a.example.com", []string{"203.0.113.4"}, "a.example.com"},
	} {
		v.mu.Lock()
		v.row.Host, v.row.Addrs, v.facts = c.host, c.addrs, facts{kernel: "Linux", root: true}
		v.mu.Unlock()
		if got, port := w.s.Host(v.row.ID); got != c.want || port != d.port {
			t.Errorf("%+v: %s", c, got)
		}
	}
	if system, root := w.s.Account(v.row.ID); system != "Linux" || !root {
		t.Error(system, root)
	}
}
