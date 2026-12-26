package runtime

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"testing"
)

// sh runs one of the scripts for a container on this machine.
func sh(t *testing.T, script, in string, args ...string) (int, string) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil || goruntime.GOOS == "windows" {
		t.Skip("no shell here")
	}
	c := exec.Command("sh", append([]string{"-c", script, "sh"}, args...)...)
	c.Stdin = strings.NewReader(in)
	out, err := c.Output()
	var bad *exec.ExitError
	if err != nil && !errors.As(err, &bad) {
		t.Fatal(err)
	}
	return c.ProcessState.ExitCode(), strings.TrimSpace(string(out))
}

func TestPutScript(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inside, outside := filepath.Join(dir, "in side"), filepath.Join(dir, "outside")
	for _, d := range []string{inside, outside, filepath.Join(inside, "folder")} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for from, to := range map[string]string{"link": outside, "file link": filepath.Join(outside, "x")} {
		if err := os.Symlink(to, filepath.Join(inside, from)); err != nil {
			t.Skip("no links here")
		}
	}
	put := func(where, name, content string, size int, how string) int {
		code, _ := sh(t, putScript, content, where, name, ".part", strconv.Itoa(size), how, "")
		return code
	}
	const odd = "-rf $(id) `x` \"ş'* .txt"
	if code := put(inside, odd, "one", 3, "new"); code != 0 {
		t.Fatalf("a new file: %d", code)
	}
	if err := os.Chmod(filepath.Join(inside, odd), 0o640); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what, where, name, content string
		size                       int
		how                        string
		want                       int
	}{
		{"there already", inside, odd, "two", 3, "new", 5},
		{"cut off", inside, odd, "tw", 3, "replace", 7},
		{"cut off and new", inside, "fresh", "tw", 3, "new", 7},
		{"larger than the disk", inside, "fresh", "tw", 1 << 60, "new", 10},
		{"a folder has the name", inside, "folder", "two", 3, "replace", 6},
		{"a link has the name", inside, "file link", "two", 3, "replace", 6},
		{"a link to a folder has the name", inside, "link", "two", 3, "replace", 6},
		{"through a link", filepath.Join(inside, "link"), "x", "two", 3, "new", 4},
		{"no folder", filepath.Join(inside, "nothing"), "x", "two", 3, "new", 3},
	} {
		if code := put(c.where, c.name, c.content, c.size, c.how); code != c.want {
			t.Errorf("%s: %d, want %d", c.what, code, c.want)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(inside, odd)); string(b) != "one" {
		t.Errorf("the good file is %q now", b)
	}
	if code := put(inside, odd, "", 0, "replace"); code != 0 {
		t.Errorf("an empty file: %d", code)
	}
	if left, _ := filepath.Glob(filepath.Join(inside, ".part*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
	if in, _ := os.ReadDir(outside); len(in) > 0 {
		t.Errorf("something left the folder: %v", in)
	}

	if code, _ := sh(t, mkdirScript, "", inside, odd+"2", ""); code != 0 {
		t.Errorf("a folder: %d", code)
	}
	if code, _ := sh(t, mkdirScript, "", inside, "file link", ""); code != 5 {
		t.Errorf("a folder over a broken link: %d", code)
	}
	if err := os.WriteFile(filepath.Join(outside, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int{odd: 0, "link": 0, "folder": 0, "nothing": 9} {
		if code, _ := sh(t, removeScript, "", inside, name); code != want {
			t.Errorf("deleting %s: %d", name, code)
		}
	}
	if code, real := sh(t, enterScript, "", inside+"/../outside", ""); code != 4 || real != outside {
		t.Errorf("a way around: %d %s", code, real)
	}
	if _, err := os.Stat(filepath.Join(outside, "x")); err != nil {
		t.Error("deleting a link took what it leads to")
	}
}

func TestDeleteOnlyWhatMayGo(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	f.images[appImage] = ownImage(panelOf(t, d), "app_1")
	in, err := d.Start(bg, dockerSpec())
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{"/usr/bin/env": "system_folder", "/app": "system_folder", "/etc/passwd": "system_folder", "/": "system_folder"} {
		if err := d.DeleteFile(bg, in.ID, p); codeOf(err) != want {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestOutlives(t *testing.T) {
	var c container
	add := func(kind, name, at string) {
		c.Mounts = append(c.Mounts, struct {
			Type, Name, Source, Destination string
			RW                              bool
		}{Type: kind, Name: name, Destination: at})
	}
	add("volume", "gocker-app-data", "/data")
	add("tmpfs", "", "/data/cache")
	add("bind", "", "/photos/")
	add("volume", strings.Repeat("ab", 32), "/lost")
	for p, want := range map[string]bool{"/data": true, "/data/x": true, "/database": false, "/data/cache/x": false, "/photos/x": true, "/lost/x": false, "/": false} {
		if outlives(c, p) != want {
			t.Errorf("%s: %v", p, !want)
		}
	}
}
