package proxy

import (
	"net"
	"os"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func TestYieldLeavesThePortAndTakesItBack(t *testing.T) {
	addr := func() string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().String()
	}()
	p := New(Options{HTTPAddr: addr, HTTPSAddr: "off"})
	p.retry = time.Hour // only being told makes it try again
	p.Apply([]core.Route{route("a", backend(t, says("app")), plain("a.localhost"))})
	stop := start(t, p)
	eventually(t, "the port to open", p.Listening)

	p.Yield(true)
	var other net.Listener
	eventually(t, "the port to be free for the other web server", func() bool {
		l, err := net.Listen("tcp", addr)
		other = l
		return err == nil
	})
	eventually(t, "the reason", func() bool { return p.Status().HTTP.Problem.EN == textYields.EN })
	if p.Listening() {
		t.Error("it says that it listens")
	}

	p.Yield(false) // still taken: it waits, and tries again when somebody says so
	eventually(t, "the other reason", func() bool { s := p.Status().HTTP.Problem; return s.EN != textYields.EN && !s.IsZero() })
	_ = other.Close()
	p.Yield(false)
	eventually(t, "the port to open again", p.Listening)

	p.Yield(true)
	eventually(t, "the port to be left again", func() bool { return p.Status().HTTP.Problem.EN == textYields.EN })
	stop() // also ends while somebody else has the port
}

func TestTakeCertsKeepsOnlyWhatHelps(t *testing.T) {
	p := New(Options{HTTPAddr: "off", HTTPSAddr: "off", CertDir: t.TempDir()})
	now := time.Now()
	good, late := pair(t, "shop.example.com", now.Add(-time.Hour), now.Add(life)), pair(t, "late.example.com", now.Add(-time.Hour), now.Add(time.Hour))
	certify(t, p, "own.example.com")
	own, err := os.ReadFile(p.certs.files.path("own.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	n, err := p.TakeCerts(map[string][]byte{
		"shop.example.com": good, "late.example.com": late, "other.example.com": good, "broken.example.com": []byte("no"),
		"own.example.com": pair(t, "own.example.com", now.Add(-time.Hour), now.Add(life)),
	})
	if err != nil || n != 1 {
		t.Fatalf("took %d, %v; want 1", n, err)
	}
	if p.certs.files.cert("shop.example.com", now) == nil {
		t.Error("the certificate is not there")
	}
	if p.certs.files.cert("late.example.com", now) != nil || p.certs.files.cert("other.example.com", now) != nil {
		t.Error("it took one that does not help")
	}
	if still, _ := os.ReadFile(p.certs.files.path("own.example.com")); string(still) != string(own) {
		t.Error("it replaced one of its own")
	}
}
