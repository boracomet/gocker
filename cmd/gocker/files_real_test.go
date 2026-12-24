package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRealFiles carries files between this machine and a real one with its own SSH server, and freezes that one in the
// middle of a big file. GOCKER_FILES_TEST names the container that is the other machine; root has the password
// GOCKER_SERVER_PASSWORD there.
func TestRealFiles(t *testing.T) {
	far := os.Getenv("GOCKER_FILES_TEST")
	if far == "" {
		t.Skip("needs GOCKER_FILES_TEST")
	}
	docker := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	there := func(script string) string {
		t.Helper()
		out, err := docker("exec", far, "sh", "-c", script)
		if err != nil {
			t.Fatal(script, out, err)
		}
		return out
	}
	ip, err := docker("inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", far)
	if err != nil {
		t.Fatal(ip, err)
	}
	here, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", here)
	_, b := startGocker(t)
	var look struct{ HostKey string }
	b.call("POST", "/servers/look", m{"host": ip}, &look, 200)
	var server struct{ Item struct{ ID, State string } }
	b.call("POST", "/servers", m{"name": "Far", "host": ip, "user": "root", "hostKey": look.HostKey, "password": os.Getenv("GOCKER_SERVER_PASSWORD"), "direct": false}, &server, 200)
	id := server.Item.ID
	eventually(t, "the other machine to be ready", time.Minute, func() bool {
		b.call("POST", "/servers/"+id+"/check", m{}, &server, 200)
		return server.Item.State == "ready"
	})
	b.call("GET", "/files", nil, nil, 409) // off until somebody turns it on
	b.call("PUT", "/files/machine", m{"machine": true}, nil, 200)

	type item struct {
		ID, State string
		Error     m
		BytesDone int64
	}
	find := func(id string) (one item) {
		t.Helper()
		var list struct{ Items []item }
		b.call("GET", "/files/transfers", nil, &list, 200)
		for _, i := range list.Items {
			if i.ID == id {
				return i
			}
		}
		t.Fatal("the transfer is not on the list")
		return
	}
	begin := func(in m) string {
		t.Helper()
		var a struct {
			ID    string
			Taken []string
		}
		b.call("POST", "/files/transfers", in, &a, 200)
		if a.ID == "" {
			t.Fatal("it did not begin: ", a.Taken)
		}
		return a.ID
	}
	carry := func(in m) {
		t.Helper()
		id := begin(in)
		var last item
		eventually(t, "the files to arrive", 2*time.Minute, func() bool { last = find(id); return last.State != "running" })
		if last.State != "done" {
			t.Fatal(last)
		}
	}

	// A folder with everything that makes trouble: a big file, an empty one, names with spaces and other letters, a link.
	big := make([]byte, 40<<20)
	r := rand.New(rand.NewPCG(1, 2))
	for i := range big {
		big[i] = byte(r.Uint32())
	}
	site := filepath.Join(here, "site")
	odd := "ünlü dosya 'a' \"b\" $c.txt"
	for name, raw := range map[string][]byte{"deep/er/big": big, "empty": nil, odd: []byte("odd")} {
		p := filepath.Join(site, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, raw, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("deep/er/big", filepath.Join(site, "link")); err != nil {
		t.Fatal(err)
	}
	sum := fmt.Sprintf("%x", sha256.Sum256(big))
	there("rm -rf /root/in /root/.gocker-trash && mkdir -p /root/in")
	carry(m{"from": "", "paths": []string{site}, "to": id, "dir": "/root/in"})
	if got := there("cd /root/in/site && sha256sum < deep/er/big && readlink link && stat -c '%a %s' empty deep/er/big && ls -A | wc -l"); !strings.HasPrefix(got, sum) || !strings.HasSuffix(strings.Join(strings.Fields(got)[2:], " "), "deep/er/big 640 0 640 41943040 4") {
		t.Errorf("over there: %s", got)
	}

	// Within that machine, back again, and the same name twice.
	carry(m{"from": id, "paths": []string{"/root/in/site"}, "to": id, "dir": "/root/in", "conflict": "both"})
	back := filepath.Join(here, "back")
	if err := os.Mkdir(back, 0o755); err != nil {
		t.Fatal(err)
	}
	carry(m{"from": id, "paths": []string{"/root/in/site"}, "to": "", "dir": back, "move": true})
	if raw, err := os.ReadFile(filepath.Join(back, "site", "deep", "er", "big")); err != nil || !bytes.Equal(raw, big) {
		t.Errorf("%d bytes came back, %v", len(raw), err)
	}
	if raw, err := os.ReadFile(filepath.Join(back, "site", odd)); err != nil || string(raw) != "odd" {
		t.Error(string(raw), err)
	}
	left := there("ls -A /root/in")
	if left == "" || strings.Contains(left, "\n") {
		t.Errorf("only the second copy should be left, there is: %s", left)
	}

	// Looking, sending, fetching and deleting over there. What was deleted is in the trash.
	var seen struct {
		Path  string
		Items []struct{ Name, Kind string }
	}
	in := path.Join("/root/in", left)
	b.call("GET", "/files?"+url.Values{"place": {id}, "path": {in}}.Encode(), nil, &seen, 200)
	if seen.Path != in || len(seen.Items) != 4 {
		t.Errorf("%+v", seen)
	}
	b.call("POST", "/files/content?"+url.Values{"place": {id}, "dir": {in}, "name": {"new/note.json"}}.Encode(), m{"a": 1}, nil, 200)
	var note m
	b.call("GET", "/files/content?"+url.Values{"place": {id}, "path": {in + "/new/note.json"}}.Encode(), nil, &note, 200)
	if fmt.Sprint(note) != "map[a:1]" {
		t.Error(note)
	}
	b.call("POST", "/files/trash", m{"place": id, "paths": []string{in}}, nil, 200)
	if got := there("ls -A /root/in | wc -l; find /root/.gocker-trash -name note.json | wc -l"); strings.Join(strings.Fields(got), " ") != "0 1" {
		t.Error(got)
	}

	// The machine freezes in the middle of a big file. The transfer has to end with a reason, and nothing half may
	// stand there under the real name.
	huge := filepath.Join(here, "huge")
	f, err := os.Create(huge)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(20 << 30); err != nil {
		t.Fatal(err)
	}
	f.Close()
	run := begin(m{"from": "", "paths": []string{huge}, "to": id, "dir": "/root/in"})
	eventually(t, "the big file to be on its way", time.Minute, func() bool { return find(run).BytesDone > 50<<20 })
	if out, err := docker("pause", far); err != nil {
		t.Fatal(out, err)
	}
	var end item
	func() {
		defer func() {
			if out, err := docker("unpause", far); err != nil {
				t.Error(out, err)
			}
		}()
		eventually(t, "the transfer to give up", 3*time.Minute, func() bool { end = find(run); return end.State != "running" })
	}()
	if end.State != "failed" || len(end.Error) == 0 {
		t.Errorf("%+v", end)
	}
	if got := there("ls /root/in | wc -l"); got != "0" {
		t.Errorf("half a file has its real name: %s", there("ls -lA /root/in"))
	}

	// It goes on as soon as the machine is back.
	eventually(t, "the machine to be back", 2*time.Minute, func() bool {
		res := b.send("GET", "/files?"+url.Values{"place": {id}, "path": {"/root/in"}}.Encode(), nil)
		res.Body.Close()
		return res.StatusCode == 200
	})
	carry(m{"from": "", "paths": []string{filepath.Join(site, "empty")}, "to": id, "dir": "/root/in"})
	eventually(t, "the half file to be taken away", 3*time.Minute, func() bool { return there("ls -A /root/in | wc -l") == "1" })
	there("rm -rf /root/in /root/.gocker-trash")
	b.call("DELETE", "/servers/"+id, nil, nil, 200)
}
