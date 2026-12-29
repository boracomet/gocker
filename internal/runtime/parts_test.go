package runtime

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func TestLines(t *testing.T) {
	long := strings.Repeat("x", maxLine)
	for _, c := range []struct {
		in   []string
		want []string
	}{
		{[]string{"a\nb", "c\r\n", "last"}, []string{"a", "bc", "last"}},
		{[]string{"\x1b[1;32mgreen\x1b[0m \x1b]0;title\x07ok\n"}, []string{"green ok"}},
		{[]string{"10%\r20%\r100%\n"}, []string{"100%"}},
		{[]string{"bad\xff\x00\x07\ttab\n"}, []string{"bad\uFFFD\ttab"}},
		{[]string{"\n\n"}, []string{"", ""}},
		{[]string{long + "y\n", "z\n"}, []string{"…", "z"}},
		{[]string{long, "\n", "z\n"}, []string{long, "z"}},
		{[]string{long, "y", "tail"}, []string{"…"}},
		{[]string{strings.Repeat("x\xff", maxLine/2) + "\n"}, []string{"…"}},
	} {
		var got []string
		w := &lineWriter{emit: func(l string) error { got = append(got, l); return nil }}
		for _, s := range c.in {
			if n, err := w.Write([]byte(s)); n != len(s) || err != nil {
				t.Fatalf("wrote %d of %d: %v", n, len(s), err)
			}
		}
		_ = w.Flush()
		if !slices.Equal(got, c.want) {
			t.Errorf("%.60q: got %.80q", c.in, got)
		}
	}
}

func TestIgnore(t *testing.T) {
	l := parseIgnore("# comment\n/dist\n*.log\n**/secret.txt\ndocs/**/draft?.md\n!keep.log\nlib/[ab]\n[broken\n\n")
	for path, want := range map[string]bool{
		"dist": true, "dist/a/b": true, "src/dist": false, "a.log": true, "keep.log": false, "src/a.log": false,
		"secret.txt": true, "x/y/secret.txt": true, "docs/a/b/draft1.md": true, "docs/draft1.md": true, "docs/draft12.md": false,
		"lib/a": true, "lib/c": false, "distant": false,
	} {
		if got := l.match(path); got != want {
			t.Errorf("%s: ignored=%v", path, got)
		}
	}
	if !l.negate {
		t.Error("exceptions were not noticed")
	}
}

func TestExtractStaysInside(t *testing.T) {
	outside := t.TempDir()
	for name, entries := range map[string][]entry{
		"parent":           {{name: "../evil", body: "x"}},
		"hidden parent":    {{name: "a/../../evil", body: "x"}},
		"absolute":         {{name: "/evil", body: "x"}},
		"hard link to out": {{name: "l", kind: tar.TypeLink, link: "../../evil"}},
	} {
		root := openRoot(t, t.TempDir())
		if err := extractTree(context.Background(), root, bytes.NewReader(makeTar(t, entries...))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if goruntime.GOOS == "windows" {
		return // links need extra rights there
	}
	dir := t.TempDir()
	err := extractTree(context.Background(), openRoot(t, dir), bytes.NewReader(makeTar(t,
		entry{name: "out", kind: tar.TypeSymlink, link: outside},
		entry{name: "up", kind: tar.TypeSymlink, link: "../.."},
		entry{name: "sub/f", body: "1"},
		entry{name: "in", kind: tar.TypeSymlink, link: "sub"},
		entry{name: "in/g", body: "2"},
		entry{name: "f2", kind: tar.TypeLink, link: "sub/f"},
	)))
	if err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"out", "up"} {
		if _, err := os.Lstat(filepath.Join(dir, gone)); err == nil {
			t.Errorf("the link %q to the outside was created", gone)
		}
	}
	for name, want := range map[string]string{"sub/f": "1", "sub/g": "2", "f2": "1"} {
		if b, _ := os.ReadFile(filepath.Join(dir, name)); string(b) != want {
			t.Errorf("%s holds %q", name, b)
		}
	}
	if left, _ := os.ReadDir(outside); len(left) != 0 {
		t.Error("something was written outside")
	}

	// A folder that is a link to the outside already must not be written through.
	dir = t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "a")); err != nil {
		t.Fatal(err)
	}
	if err := extractTree(context.Background(), openRoot(t, dir), bytes.NewReader(makeTar(t, entry{name: "a/evil", body: "x"}))); err == nil {
		t.Error("wrote through a link")
	}
}

func openRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func TestSparseFilesAreRefused(t *testing.T) {
	if !isSparse(&tar.Header{Typeflag: tar.TypeGNUSparse}) || !isSparse(&tar.Header{PAXRecords: map[string]string{"GNU.sparse.major": "1"}}) || isSparse(&tar.Header{Typeflag: tar.TypeReg}) {
		t.Error("sparse files are not recognised")
	}
}

func TestLogFile(t *testing.T) {
	l, err := newLogFile(filepath.Join(t.TempDir(), "a.log"), 40)
	if err != nil {
		t.Fatal(err)
	}
	read := func(n int) string {
		t.Helper()
		r, err := l.reader(context.Background(), n, false, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		b, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := read(5); got != "" {
		t.Errorf("empty log gave %q", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	follow, err := l.reader(ctx, 1, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	var want strings.Builder
	buf := make([]byte, 7) // smaller than a line, so reading crosses the switch of files
	var got bytes.Buffer
	for i := range 20 {
		line := "line " + string(rune('a'+i)) + " 123\n" // 11 bytes: three fit into a file
		want.WriteString(line)
		_, _ = l.Write([]byte(line))
		for got.Len() < want.Len() {
			n, err := follow.Read(buf)
			if err != nil {
				t.Fatal(err)
			}
			got.Write(buf[:n])
		}
	}
	if got.String() != want.String() {
		t.Errorf("following gave\n%s", got.String())
	}
	if got := read(2); got != "line s 123\nline t 123\n" {
		t.Errorf("last two lines: %q", got)
	}
	if got := read(4); got != "line q 123\nline r 123\nline s 123\nline t 123\n" {
		t.Errorf("last four lines across two files: %q", got)
	}
	if got := read(1000); strings.Count(got, "\n") != 5 {
		t.Errorf("everything that is kept: %q", got)
	}

	ended := make(chan error, 1)
	go func() { _, err := follow.Read(buf); ended <- err }()
	cancel()
	select {
	case err := <-ended:
		if err != io.EOF {
			t.Errorf("ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("following did not end with its context")
	}
	other, _ := l.reader(context.Background(), 1000, true, 0)
	_, _ = io.CopyN(io.Discard, other, 55)
	go func() { _, err := other.Read(buf); ended <- err }()
	l.remove()
	if err := <-ended; err != io.EOF {
		t.Errorf("a removed log ended with %v", err)
	}
}

// TestStampedLog: every line has its time in the file, and people who watch do not see it.
func TestStampedLog(t *testing.T) {
	l, err := newLogFile(filepath.Join(t.TempDir(), "a.log"), 100)
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	begin := time.Now().Add(-time.Second)
	follow, err := l.reader(context.Background(), 0, true, len(stampForm))
	if err != nil {
		t.Fatal(err)
	}
	defer follow.Close()
	lines := []string{"one\n", "\n", "three with more words\n", "four\n", "five\n"} // more than one file
	for _, line := range lines {
		if n, err := (stamper{l}).Write([]byte(line)); n != len(line) || err != nil {
			t.Fatal(n, err)
		}
		got := make([]byte, len(line))
		for i := range got { // the smallest pieces a reader can ask for
			if _, err := io.ReadFull(follow, got[i:i+1]); err != nil {
				t.Fatal(err)
			}
		}
		if string(got) != line {
			t.Errorf("followed %q, want %q", got, line)
		}
	}
	read := func(cut int) string {
		r, err := l.reader(context.Background(), 2, false, cut)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		b, _ := io.ReadAll(r)
		return string(b)
	}
	if got := read(len(stampForm)); got != "four\nfive\n" {
		t.Errorf("%q", got)
	}
	n := 0
	readStamped(strings.NewReader(read(0)), func(s stampedLine) bool {
		n++
		if s.at.Before(begin) || s.at.After(time.Now().Add(time.Second)) || s.text != []string{"four", "five"}[n-1] {
			t.Errorf("%+v", s)
		}
		return true
	})
	if n != 2 {
		t.Errorf("%d lines", n)
	}
}

func TestCheckSpec(t *testing.T) {
	good := core.InstanceSpec{App: core.App{ID: "app_1", Slug: "blog", Port: 80}, DeploymentID: "dep_1",
		Env: []core.EnvVar{{Key: "A_B"}}, Volumes: []core.Volume{{Name: "data", Path: "/data"}, {Name: "more", Path: "/var/lib/x"}}}
	if err := checkSpec(good); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*core.InstanceSpec){
		"slug with a path":  func(s *core.InstanceSpec) { s.App.Slug = "../x" },
		"app id":            func(s *core.InstanceSpec) { s.App.ID = "a/b" },
		"port":              func(s *core.InstanceSpec) { s.App.Port = 70000 },
		"variable":          func(s *core.InstanceSpec) { s.Env = []core.EnvVar{{Key: "A=B"}} },
		"volume name":       func(s *core.InstanceSpec) { s.Volumes[0].Name = "../etc" },
		"relative mount":    func(s *core.InstanceSpec) { s.Volumes[0].Path = "data" },
		"mount leaves":      func(s *core.InstanceSpec) { s.Volumes[0].Path = "/data/../etc" },
		"whole container":   func(s *core.InstanceSpec) { s.Volumes[0].Path = "/" },
		"system folder":     func(s *core.InstanceSpec) { s.Volumes[0].Path = "/proc/x" },
		"mount options":     func(s *core.InstanceSpec) { s.Volumes[0].Path = "/a:/b" },
		"same folder twice": func(s *core.InstanceSpec) { s.Volumes[1].Path = "/data" },
	} {
		s := good
		s.Volumes = slices.Clone(good.Volumes)
		change(&s)
		if checkSpec(s) == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
