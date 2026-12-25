package backup

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/s3"
)

// nas is a computer with SSH and the server program of OpenSSH for files, which begins in dir.
type nas struct {
	dir, addr, print string
	asked            atomic.Int32 // so often somebody sent a password
	key              atomic.Pointer[ssh.Signer]
}

func (n *nas) newKey(t *testing.T) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	key, err := ssh.NewSignerFromKey(private)
	must(t, err)
	n.key.Store(&key)
	n.print = ssh.FingerprintSHA256(key.PublicKey())
}

func startNAS(t *testing.T) *nas {
	t.Helper()
	program := ""
	for _, p := range []string{"/usr/libexec/sftp-server", "/usr/lib/openssh/sftp-server", "/usr/lib/ssh/sftp-server", "/usr/libexec/openssh/sftp-server"} {
		if exists(p) {
			program = p
			break
		}
	}
	if program == "" {
		t.Skip("no sftp-server here")
	}
	n := &nas{dir: t.TempDir()}
	n.newKey(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { _ = l.Close() })
	n.addr = l.Addr().String()
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go n.serve(conn, program)
		}
	}()
	return n
}

func (n *nas) serve(conn net.Conn, program string) {
	defer conn.Close()
	conf := &ssh.ServerConfig{PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
		n.asked.Add(1)
		if c.User() != "backup" || string(pass) != "secret" {
			return nil, errors.New("no")
		}
		return nil, nil
	}}
	conf.AddHostKey(*n.key.Load())
	_, chans, reqs, err := ssh.NewServerConn(conn, conf)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for ch := range chans {
		se, in, err := ch.Accept()
		if err != nil {
			return
		}
		for r := range in {
			_ = r.Reply(r.Type == "subsystem", nil)
			if r.Type == "subsystem" {
				cmd := exec.Command(program)
				cmd.Dir, cmd.Stdin, cmd.Stdout = n.dir, se, se
				_ = cmd.Run()
				_ = se.Close()
			}
		}
	}
}

func TestBox(t *testing.T) {
	n, ctx := startNAS(t), t.Context()
	b := &box{addr: n.addr, user: "backup", password: "secret", hostKey: n.print}
	data := make([]byte, 300_000)
	_, _ = rand.Read(data)
	part := func(off, n int64) io.Reader { return bytes.NewReader(data[off : off+n]) }
	for range 2 { // the second one takes the place of the first
		must(t, b.Put(ctx, "a/b/file.enc", int64(len(data)), part))
	}
	must(t, b.Put(ctx, "top.enc", 3, part))
	if size, err := b.Size(ctx, "a/b/file.enc"); err != nil || size != int64(len(data)) {
		t.Errorf("%d, %v", size, err)
	}
	r, _, err := b.Get(ctx, "a/b/file.enc")
	must(t, err)
	got, err := io.ReadAll(r)
	if err = errors.Join(err, r.Close()); err != nil || !bytes.Equal(got, data) {
		t.Errorf("%d bytes came back, %v", len(got), err)
	}
	if left, _ := os.ReadDir(filepath.Join(n.dir, "a", "b")); len(left) != 1 {
		t.Errorf("%v", left)
	}
	for prefix, want := range map[string]string{"a/b/": "a/b/file.enc", "": "top.enc", "nowhere/": ""} {
		all, err := b.List(ctx, prefix, 10)
		if err != nil || (len(all) == 1) != (want != "") || want != "" && all[0].Key != want {
			t.Errorf("%q: %+v, %v", prefix, all, err)
		}
	}
	must(t, os.WriteFile(filepath.Join(n.dir, "a", "b", "file.enc"+unfinishedEnd), []byte("half"), 0o600))
	b.Tidy(ctx, "a/b/file.enc")
	if left, _ := os.ReadDir(filepath.Join(n.dir, "a", "b")); len(left) != 1 || left[0].Name() != "file.enc" {
		t.Errorf("half a copy stays: %v", left)
	}
	for range 2 {
		must(t, b.Delete(ctx, "a/b/file.enc"))
	}
	if _, _, err := b.Get(ctx, "a/b/file.enc"); s3.Code(err) != "NoSuchKey" {
		t.Errorf("a deleted file: %v", err)
	}

	wrong := *b
	wrong.password = "other"
	if _, err := wrong.Size(ctx, "top.enc"); !errors.Is(err, errBoxLogin) && !hasCode(err, errBoxLogin.Code) {
		t.Errorf("a wrong password: %v", err)
	}
	// Whoever is in between hears no password.
	before := n.asked.Load()
	n.newKey(t)
	if _, err := b.Size(ctx, "top.enc"); !hasCode(err, errOtherKey.Code) || n.asked.Load() != before {
		t.Errorf("another key: %v", err)
	}
}

func TestCopiesOverSFTP(t *testing.T) {
	n := startNAS(t)
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a.txt": "very secret words"}})
	var seen struct{ HostKey string }
	w.ok("POST", "/backups/remote/look", `{"endpoint":"sftp://`+n.addr+`"}`, &seen)
	if seen.HostKey != n.print || n.asked.Load() != 0 {
		t.Fatalf("it shows %q, asked %d times", seen.HostKey, n.asked.Load())
	}
	settings := func(more string) string {
		return `{"endpoint":"sftp://` + n.addr + `","folder":"gocker/one","accessKey":"backup","apps":true,"keep":2,"passphrase":"` + storagePass + `"` + more + `}`
	}
	for more, want := range map[string]string{
		`,"secret":"secret"`:                            "host_key_needed",
		`,"secret":"secret","hostKey":"SHA256:other"`:   "storage_changed",
		`,"secret":"wrong","hostKey":"` + n.print + `"`: "storage_keys",
		`,"hostKey":"` + n.print + `"`:                  "bad_secret",
	} {
		if status, code, _, _ := w.call("owner", "PUT", "/backups/remote", settings(more), true); status < 400 || code != want {
			t.Errorf("%s: %d %s", more, status, code)
		}
	}
	w.ok("PUT", "/backups/remote", settings(`,"secret":"secret","hostKey":"`+n.print+`"`), nil)
	w.s.launch(w.s.send)
	made := w.make(`{"kind":"app","appId":"app_a"}`)
	w.copies(allSent(1))
	names, err := os.ReadDir(filepath.Join(n.dir, "gocker", "one"))
	if err != nil || len(names) != 1 || !strings.HasSuffix(names[0].Name(), ".tar.gz.enc") {
		t.Fatalf("%v, %v", names, err)
	}

	// Everything here is lost, and the copy is found again and comes back.
	before := w.download(made.ID)
	w.ok("DELETE", "/backups/"+made.ID, "", nil)
	_, err = w.st.DB.Exec(`DELETE FROM remote_copies`)
	must(t, err)
	w.ok("POST", "/backups/remote/scan", "", nil)
	w.ok("POST", "/backups/remote/copies/"+made.ID+"/fetch", "", nil)
	if back := w.fetched(made.ID); back.Status != statusDone || w.download(made.ID) != before {
		t.Errorf("%+v", back)
	}
}
