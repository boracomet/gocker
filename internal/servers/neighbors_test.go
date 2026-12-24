package servers

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/boracomet/gocker/internal/core"
)

// far is a server of the panel, and home the panel's own machine as far sees it.
func TestMirror(t *testing.T) {
	w, far, home := newWorld(t), newSSHD(t), newSSHD(t)
	v, ctx := w.join(far), t.Context()
	id := v.row.ID
	before := HostKeyFiles
	t.Cleanup(func() { HostKeyFiles = before })
	HostKeyFiles = filepath.Join(w.dir, "host_*_key.pub") // none

	fails := func(want, host string, port int, user string) {
		t.Helper()
		_, err := w.s.Mirror(ctx, id, host, port, user)
		var e *core.Error
		if !errors.As(err, &e) || e.Code != want {
			t.Errorf("%s@%s: %v instead of %s", user, host, err, want)
		}
	}
	fails("bad_host", "-x", 22, "root")
	fails("bad_user", home.host, home.port, "a b")
	fails("mirror_away", home.host, 1, "root")
	fails("mirror_refused", home.host, home.port, "root") // the key is not there yet
	line, err := w.s.KeyCommand()
	must(t, err)
	if !strings.Contains(line, "authorized_keys") {
		t.Error(line)
	}
	must(t, os.MkdirAll(filepath.Dir(home.keys()), 0o700))
	key, err := w.s.publicKey()
	must(t, err)
	must(t, os.WriteFile(home.keys(), []byte(key+"\n"), 0o600))
	want := string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(home.key)))
	if got, err := w.s.Mirror(ctx, id, home.host, home.port, "root"); err != nil || got != want {
		t.Fatalf("%q, %v", got, err)
	}

	// This machine shows another key than the one at that address: the address leads somewhere else.
	must(t, os.WriteFile(filepath.Join(w.dir, "host_other_key.pub"), ssh.MarshalAuthorizedKey(far.key), 0o600))
	fails("mirror_elsewhere", home.host, home.port, "root")
	must(t, os.WriteFile(filepath.Join(w.dir, "host_own_key.pub"), ssh.MarshalAuthorizedKey(home.key), 0o600))
	if _, err := w.s.Mirror(ctx, id, home.host, home.port, "root"); err != nil {
		t.Error(err)
	}
	if _, err := w.s.Mirror(ctx, "srv_none", home.host, home.port, "root"); !errors.Is(err, errGone) {
		t.Error(err)
	}
	far.forbid = true
	fails("server_no_forwarding", home.host, home.port, "root")
}

func TestNeighbors(t *testing.T) {
	w, d := newWorld(t), newSSHD(t)
	v, ctx := w.join(d), t.Context()

	// Gocker over there.
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(rw, `{"ID":"engine-1"}`) }))
	defer srv.Close()
	conn, err := w.s.From(ctx, v.row.ID, srv.Listener.Addr().String())
	must(t, err)
	_, _ = io.WriteString(conn, "GET / HTTP/1.0\r\n\r\n")
	raw, _ := io.ReadAll(conn)
	_ = conn.Close()
	if !strings.Contains(string(raw), "engine-1") {
		t.Errorf("%q", raw)
	}
	if ip, err := w.s.SeenFrom(ctx, v.row.ID); err != nil || ip != "" {
		t.Errorf("an SSH server that does not tell: %q, %v", ip, err)
	}

	// The code of a new Gocker there, as its command prints it.
	bin := filepath.Join(d.home, ".local", "bin")
	must(t, os.MkdirAll(bin, 0o700))
	say := func(script string) {
		t.Helper()
		must(t, os.WriteFile(filepath.Join(bin, "gocker"), []byte("#!/bin/sh\n"+script), 0o700))
	}
	path := os.Getenv("PATH")
	t.Setenv("PATH", bin+":"+path)
	say(`[ "$1" = setup-token ] && echo "    http://gocker.localhost:7878/#/setup?token=abcd-efgh_123"`)
	if got := w.s.SetupCode(ctx, v.row.ID); got != "abcd-efgh_123" {
		t.Errorf("code %q", got)
	}
	say(`echo "The panel is already set up. Open http://gocker.localhost:7878 and sign in."`)
	if got := w.s.SetupCode(ctx, v.row.ID); got != "" {
		t.Errorf("code %q of a panel that has an account", got)
	}

	// Which Docker is it?
	dir, err := os.MkdirTemp("", "gk") // the path of a socket must be short
	must(t, err)
	defer os.RemoveAll(dir)
	l, err := net.Listen("unix", filepath.Join(dir, "d.sock"))
	must(t, err)
	engine := &http.Server{Handler: srv.Config.Handler}
	go func() { _ = engine.Serve(l) }()
	defer engine.Close()
	v.link.learned(filepath.Join(dir, "d.sock"))
	if id, err := engineID(ctx, v.link); err != nil || id != "engine-1" {
		t.Errorf("%q, %v", id, err)
	}

	// A server that somebody counts on stays in the list.
	w.s.Needed = func(context.Context, string) error {
		return core.Conflict("standby_there", core.T("Needed", "Gerekli"))
	}
	w.refused("standby_there", "DELETE", "/servers/"+v.row.ID, nil)
}
