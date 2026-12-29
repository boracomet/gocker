package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/boracomet/gocker/internal/backup"
	"github.com/boracomet/gocker/internal/config"
	"github.com/boracomet/gocker/internal/servers"
)

// box is a machine with an SSH server. Its scripts run in a home folder of their own, and nobody gets to a Docker
// through it. Gocker "at the usual address" is the one at panel.
type box struct {
	home, host, panel, standby string
	port                       int
}

func newBox(t *testing.T, panel, standby string) *box {
	t.Helper()
	_, private, _ := ed25519.GenerateKey(rand.Reader)
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	b := &box{home: t.TempDir(), host: "127.0.0.1", port: l.Addr().(*net.TCPAddr).Port, panel: panel, standby: standby}
	conf := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		raw, _ := os.ReadFile(filepath.Join(b.home, ".ssh", "authorized_keys"))
		if !strings.Contains(string(raw), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))) {
			return nil, errors.New("no")
		}
		return nil, nil
	}}
	conf.AddHostKey(signer)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go b.serve(c, conf)
		}
	}()
	return b
}

func (b *box) serve(c net.Conn, conf *ssh.ServerConfig) {
	defer c.Close()
	_, chans, reqs, err := ssh.NewServerConn(c, conf)
	if err != nil {
		return
	}
	go func() {
		for r := range reqs {
			_ = r.Reply(false, nil)
		}
	}()
	for n := range chans {
		switch n.ChannelType() {
		case "session":
			go b.session(n)
		case "direct-tcpip":
			go b.forward(n)
		default:
			_ = n.Reject(ssh.ConnectionFailed, "not here")
		}
	}
}

func (b *box) forward(n ssh.NewChannel) {
	raw := n.ExtraData()
	size := binary.BigEndian.Uint32(raw)
	to := net.JoinHostPort(string(raw[4:4+size]), strconv.Itoa(int(binary.BigEndian.Uint32(raw[4+size:]))))
	if to == "127.0.0.1:7878" {
		to = b.panel
	} else if to == backup.StandbyAddr && b.standby != "" {
		to = b.standby
	}
	far, err := net.Dial("tcp", to)
	if err != nil {
		_ = n.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	defer far.Close()
	ch, reqs, err := n.Accept()
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	go func() { _, _ = io.Copy(far, ch); _ = far.(*net.TCPConn).CloseWrite() }()
	_, _ = io.Copy(ch, far)
	_ = ch.Close()
}

func (b *box) session(n ssh.NewChannel) {
	ch, reqs, err := n.Accept()
	if err != nil {
		return
	}
	for r := range reqs {
		_ = r.Reply(r.Type == "exec", nil)
		if r.Type != "exec" {
			continue
		}
		cmd := exec.Command("sh", "-c", string(r.Payload[4:]))
		cmd.Env = []string{"HOME=" + b.home, "PATH=" + os.Getenv("PATH")}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = ch, ch, ch.Stderr()
		code := uint32(0)
		if cmd.Run() != nil {
			code = 1
		}
		_, _ = ch.SendRequest("exit-status", false, binary.BigEndian.AppendUint32(nil, code))
		_ = ch.Close()
	}
}

// Two whole programs: one is the panel, the other one stands by on its server and takes over.
func TestStandbyTakesOver(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the SSH server of this test needs a shell")
	}
	t.Setenv("DOCKER_HOST", "unix:///nonexistent/docker.sock")
	t.Setenv("PATH", "/usr/bin:/bin:/usr/sbin:/sbin")
	keys := servers.HostKeyFiles
	servers.HostKeyFiles = filepath.Join(t.TempDir(), "none")
	t.Cleanup(func() { servers.HostKeyFiles = keys })

	old, b := startGocker(t)
	next := config.Config{DataDir: t.TempDir(), PanelAddr: freeAddr(t), StandbyListen: freeAddr(t), HTTPAddr: freeAddr(t), HTTPSAddr: "off"}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, next) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	}()
	eventually(t, "the second Gocker", 20*time.Second, func() bool { return healthcheck(ctx, next) == nil })
	there, here := newBox(t, next.PanelAddr, next.StandbyListen), newBox(t, old.PanelAddr, "")

	letIn := func(at *box, line string) {
		t.Helper()
		cmd := exec.Command("sh", "-c", line)
		cmd.Env = []string{"HOME=" + at.home, "PATH=" + os.Getenv("PATH")}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	var list struct {
		Command string
		Items   []struct {
			ID, Name, Host string
			Port           int
			State          string
		}
	}
	b.call("GET", "/servers", nil, &list, 200)
	letIn(there, list.Command)
	var seen struct{ HostKey string }
	b.call("POST", "/servers/look", m{"host": there.host, "port": there.port}, &seen, 200)
	var added struct{ Item struct{ ID string } }
	b.call("POST", "/servers", m{"name": "second", "host": there.host, "port": there.port, "user": "root", "hostKey": seen.HostKey}, &added, 200)

	s, end, err := people(next)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := s.SetupToken(ctx)
	end()
	if err != nil {
		t.Fatal(err)
	}
	in := m{"server": added.Item.ID, "token": token, "host": here.host, "port": here.port, "user": "root", "after": 0}
	b.call("POST", "/backups/standby", in, nil, 400) // this machine does not let the panel in yet
	var look struct{ Command string }
	b.call("GET", "/backups/standby/look?server="+added.Item.ID, nil, &look, 200)
	letIn(here, look.Command)
	b.call("POST", "/backups/standby", in, nil, 200)
	eventually(t, "the first copy", 40*time.Second, func() bool {
		var v struct{ Copied int64 }
		b.call("GET", "/backups/standby", nil, &v, 200)
		return v.Copied > 0
	})
	b.call("DELETE", "/servers/"+added.Item.ID, nil, nil, 409)

	if err := takeOver(next); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the panel on the second machine", 40*time.Second, func() bool {
		res, err := http.Get("http://" + next.PanelAddr + "/")
		if err != nil {
			return false
		}
		_ = res.Body.Close()
		return res.StatusCode == http.StatusOK
	})
	n := newBrowser(t, next.PanelAddr)
	n.call("POST", "/auth/login", m{"email": "owner@example.com", "password": e2ePassword}, nil, 200)
	eventually(t, "the old machine as a server of the new panel", 40*time.Second, func() bool {
		n.call("GET", "/servers", nil, &list, 200)
		return len(list.Items) == 1 && list.Items[0].Port == here.port && list.Items[0].State == "unready"
	})
	var moved struct {
		Arrival *struct{ Standby, Done bool }
	}
	n.call("GET", "/backups/move", nil, &moved, 200)
	if moved.Arrival == nil || !moved.Arrival.Standby {
		t.Error("the new panel does not say what happened")
	}
	eventually(t, "the old panel to rest", 60*time.Second, func() bool {
		res, err := http.Get("http://" + old.PanelAddr + "/")
		if err != nil {
			return false
		}
		_ = res.Body.Close()
		return res.StatusCode == http.StatusServiceUnavailable
	})
}
