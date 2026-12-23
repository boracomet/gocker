//go:build !windows

package listen

import (
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// The second program answers somebody who knocked while no program was listening.
func TestThePortGoesOver(t *testing.T) {
	if addr := os.Getenv("LISTEN_TEST_ADDR"); addr != "" {
		l, err := TCP(addr)
		if err != nil {
			t.Fatal(err)
		}
		c, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(c, "the next one; its children see: "+os.Getenv(variable))
		_ = c.Close()
		return
	}
	first, err := TCP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := first.Addr().String()
	Keep()
	_ = first.Close()
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal("nobody waits at the port any more:", err)
	}
	defer c.Close()

	env := Env()
	if len(env) != 1 || !strings.HasSuffix(env[0], "=127.0.0.1:0") {
		t.Fatal(env)
	}
	next := exec.Command(os.Args[0], "-test.run=TestThePortGoesOver")
	next.ExtraFiles = []*os.File{kept["127.0.0.1:0"]} // number 3 there; an exec would keep the number
	next.Env = append(os.Environ(), "LISTEN_TEST_ADDR="+addr, variable+"=3="+addr)
	if out, err := next.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if b, err := io.ReadAll(c); err != nil || string(b) != "the next one; its children see: " {
		t.Fatalf("%q %v", b, err)
	}
}

func TestAdopt(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if got := adopt("x=:80,1=:81,=,2"); len(got) != 0 {
		t.Error(got)
	}
	handed = map[string]*os.File{":80": r}
	Rest()
	if len(handed) != 0 {
		t.Error(handed)
	}
	if _, err := r.Stat(); err == nil {
		t.Error("the unused port stays open")
	}
}
