package sftp

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

var _ core.Disk = (*Client)(nil)

// real talks to the server program of OpenSSH, without SSH around it.
func real(t *testing.T) *Client {
	t.Helper()
	for _, p := range []string{"/usr/libexec/sftp-server", "/usr/lib/openssh/sftp-server", "/usr/lib/ssh/sftp-server", "/usr/libexec/openssh/sftp-server"} {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		cmd := exec.Command(p)
		in, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		c, err := New(t.Context(), in, out, func() {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close(); _ = cmd.Wait() })
		return c
	}
	t.Skip("no sftp-server here")
	return nil
}

func write(t *testing.T, c *Client, p string, data []byte) {
	t.Helper()
	w, err := c.Create(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(w, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestReal(t *testing.T) {
	c, ctx := real(t), t.Context()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if home, err := c.Home(ctx); err != nil || !strings.HasPrefix(home, "/") {
		t.Errorf("%q %v", home, err)
	}
	big := make([]byte, 5<<20+123)
	for i := range big {
		big[i] = byte(rand.Uint32())
	}
	for name, data := range map[string][]byte{"big": big, "empty": {}, "one": []byte("x"), "exact": big[:chunk], "ş boşluk\n'\"": []byte("hey")} {
		write(t, c, dir+"/"+name, data)
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || !bytes.Equal(got, data) {
			t.Errorf("%q arrived with %d bytes, %v", name, len(got), err)
		}
		r, err := c.Open(ctx, dir+"/"+name)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		if _ = r.Close(); err != nil || !bytes.Equal(got, data) {
			t.Errorf("%q came back with %d bytes, %v", name, len(got), err)
		}
	}
	if i, _ := os.Stat(filepath.Join(dir, "one")); i.Mode().Perm() != 0o600 {
		t.Errorf("a new file is %v", i.Mode())
	}
	if _, err := c.Create(ctx, dir+"/one"); !errors.Is(err, fs.ErrExist) {
		t.Errorf("made twice: %v", err)
	}
	if err := c.Mkdir(ctx, dir+"/sub"); err != nil {
		t.Error(err)
	}
	if err := c.Mkdir(ctx, dir+"/sub"); !errors.Is(err, fs.ErrExist) {
		t.Errorf("made twice: %v", err)
	}
	if err := c.Link(ctx, "../one", dir+"/sub/link"); err != nil {
		t.Error(err)
	}
	if to, err := c.ReadLink(ctx, dir+"/sub/link"); to != "../one" || err != nil {
		t.Errorf("%q %v", to, err)
	}
	if f, err := c.Look(ctx, dir+"/sub/link", false); f.Kind != core.FileLink || f.Name != "link" || err != nil {
		t.Errorf("%+v %v", f, err)
	}
	if f, err := c.Look(ctx, dir+"/sub/link", true); f.Kind != core.FileFile || f.Size != 1 || err != nil {
		t.Errorf("%+v %v", f, err)
	}
	if p, err := c.Real(ctx, dir+"/sub/link"); p != dir+"/one" || err != nil {
		t.Errorf("%q %v", p, err)
	}
	if _, err := c.Real(ctx, dir+"/none"); !errors.Is(err, fs.ErrNotExist) {
		t.Error(err)
	}
	at := time.Now().Add(-time.Hour).UnixMilli() / 1000 * 1000
	if err := c.Dress(ctx, dir+"/one", 0o755, at); err != nil {
		t.Error(err)
	}
	if f, err := c.Look(ctx, dir+"/one", false); f.Mode != 0o755 || f.ChangedAt != at || err != nil {
		t.Errorf("%+v %v", f, err)
	}
	if err := c.Rename(ctx, dir+"/one", dir+"/empty", false); !errors.Is(err, fs.ErrExist) {
		t.Errorf("wrote over a file: %v", err)
	}
	if err := c.Rename(ctx, dir+"/one", dir+"/empty", true); err != nil {
		t.Error(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "empty")); string(raw) != "x" {
		t.Errorf("not replaced: %q", raw)
	}
	list, more, err := c.List(ctx, dir, 100)
	names := []string{}
	for _, f := range list {
		names = append(names, f.Name)
	}
	slices.Sort(names)
	if want := []string{"big", "empty", "exact", "sub", "ş boşluk\n'\""}; !slices.Equal(names, want) || more || err != nil {
		t.Errorf("%q %v %v", names, more, err)
	}
	if list, more, err := c.List(ctx, dir, 2); len(list) != 2 || !more || err != nil {
		t.Errorf("%v %v %v", list, more, err)
	}
	if err := c.Remove(ctx, dir+"/sub"); err == nil {
		t.Error("a full folder was removed")
	}
	if err := c.Remove(ctx, dir+"/sub/link"); err != nil {
		t.Error(err)
	}
	if err := c.Remove(ctx, dir+"/sub"); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "empty")); err != nil {
		t.Error("the target of a link went with it")
	}

	if c.ext[extCopy] {
		r, _ := c.Open(ctx, dir+"/big")
		w, _ := c.Create(ctx, dir+"/twin")
		sum := int64(0)
		ok, err := w.(*writer).CopyFrom(r, int64(len(big)), func(n int64) { sum += n })
		if !ok || err != nil || w.Close() != nil || sum != int64(len(big)) {
			t.Errorf("%v %v %d", ok, err, sum)
		}
		if raw, _ := os.ReadFile(filepath.Join(dir, "twin")); !bytes.Equal(raw, big) {
			t.Error("the server copied something else")
		}
	}

	gone, stop := context.WithCancel(ctx)
	r, err := c.Open(gone, dir+"/big")
	if err != nil {
		t.Fatal(err)
	}
	stop()
	if _, err := io.ReadAll(r); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	_ = r.Close()
	if _, err := c.Home(ctx); err != nil {
		t.Errorf("one that was called off took the others along: %v", err)
	}
	_ = c.Close()
	if _, err := c.Home(ctx); err == nil {
		t.Error("answers after the end")
	}
}

// A server that gives less than it was asked for still gives the whole file, and nonsense does not hurt.
func TestOddServer(t *testing.T) {
	const text = "a file that comes in very small pieces"
	reply := func(w io.Writer, kind byte, body []byte) {
		head := binary.BigEndian.AppendUint32(nil, uint32(len(body)+1))
		_, _ = w.Write(append(append(head, kind), body...))
	}
	str := func(s string) []byte { return append(binary.BigEndian.AppendUint32(nil, uint32(len(s))), s...) }
	in, theirOut := io.Pipe()
	theirIn, out := io.Pipe()
	go func() {
		for {
			kind, b, err := packet(theirIn)
			if err != nil {
				_ = theirOut.Close()
				return
			}
			if kind == pInit {
				reply(theirOut, pVersion, []byte{0, 0, 0, 3})
				continue
			}
			id := binary.BigEndian.AppendUint32(nil, b.number())
			switch kind {
			case pOpen:
				reply(theirOut, pHandle, append(id, str("h")...))
			case pRead:
				b.text()
				if at := b.long(); at >= uint64(len(text)) {
					reply(theirOut, pStatus, append(append(id, 0, 0, 0, 1), str("end")...))
				} else {
					reply(theirOut, pData, append(id, str(text[at:min(at+5, uint64(len(text)))])...))
				}
			case pOpendir:
				reply(theirOut, pHandle, append(id, str("d")...))
			case pReaddir:
				one := append(append(append(id, 0, 0, 0, 1), str("../../.ssh/authorized_keys")...), str("")...)
				reply(theirOut, pName, append(one, 0, 0, 0, 0))
			case pRealpath:
				reply(theirOut, pName, append(id, 0, 0, 0, 1, 255, 255, 255, 255)) // a name longer than the answer
			default:
				reply(theirOut, pStatus, append(id, 0, 0, 0, 0, 0, 0, 0, 0))
			}
		}
	}()
	c, err := New(t.Context(), in, out, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := c.Open(t.Context(), "/x")
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := io.ReadAll(r); string(raw) != text || err != nil {
		t.Errorf("%q %v", raw, err)
	}
	if _, err := c.Home(t.Context()); !errors.Is(err, errAnswer) {
		t.Error(err)
	}
	if list, _, err := c.List(t.Context(), "/x", 10); !errors.Is(err, errAnswer) {
		t.Errorf("a name that leads out of its folder: %v %v", list, err)
	}
	_ = c.Close()

	if _, err := New(t.Context(), strings.NewReader("Welcome to this server!\n"), nopCloser{io.Discard}, nil); !errors.Is(err, errAnswer) {
		t.Errorf("a server that says hello first: %v", err)
	}
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }
