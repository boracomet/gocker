package scan

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func token(seed uint64) string { return "t = gh" + "p_" + random(alnum, 36, seed) + "\n" }

func TestWalkLeavesOut(t *testing.T) {
	r := scanFiles(t, map[string]string{
		"src/a.js": token(1), "node_modules/x/b.js": token(2), "vendor/c.go": token(3), ".git/config": token(4),
		"web/dist/d.js": token(5), "logo.png": "\x89PNG\x00" + token(6), "big.sql": strings.Repeat("-- a\n", 210_000) + token(7),
	})
	if brief(r.Findings) != "critical src/a.js" || r.Files != 1 {
		t.Errorf("%d files:\n%s", r.Files, brief(r.Findings))
	}
	if len(r.Notes) != 1 || !strings.Contains(r.Notes[0].EN, "very large") || r.Truncated {
		t.Errorf("notes %v", r.Notes)
	}
}

func TestLinksAreNeverFollowed(t *testing.T) {
	outside := folderWith(t, map[string]string{"secret.txt": token(1), "go.mod": "module x\nrequire a.com/b v1.0.0"})
	dir := folderWith(t, map[string]string{"in/a.txt": "nothing"})
	for name, to := range map[string]string{
		"file.txt": filepath.Join(outside, "secret.txt"), "go.mod": filepath.Join(outside, "go.mod"), "all": outside, "loop": ".", "up": "..",
	} {
		if err := os.Symlink(to, filepath.Join(dir, name)); err != nil {
			t.Skip("this system does not let us make links:", err)
		}
	}
	r, err := Dir(context.Background(), dir, DirOptions{})
	if err != nil || r.Files != 1 || r.Packages != 0 || len(r.Findings) != 0 {
		t.Errorf("read %d files, %d packages, %d findings, err %v", r.Files, r.Packages, len(r.Findings), err)
	}
}

func TestLimitsAreReported(t *testing.T) {
	files := map[string]string{"a.txt": "a", "b.txt": "b", "c/d.txt": token(1), "c/e.txt": "e"}
	for name, c := range map[string]struct {
		files map[string]string
		set   func(*limits)
		note  string
	}{
		"files":      {files, func(l *limits) { l.files = 3 }, "larger than"},
		"bytes":      {files, func(l *limits) { l.total = 2 }, "larger than"},
		"folders":    {files, func(l *limits) { l.dirs = 1 }, "larger than"},
		"names":      {files, func(l *limits) { l.entries = 1 }, "larger than"},
		"packages":   {map[string]string{"requirements.txt": "a==1\nb==2\nc==3"}, func(l *limits) { l.packages = 2 }, "more than 2 packages"},
		"findings":   {map[string]string{"a": token(1), "b": token(2)}, func(l *limits) { l.findings = 1 }, "more findings"},
		"large list": {map[string]string{"yarn.lock": strings.Repeat("# x\n", 100)}, func(l *limits) { l.file, l.lock = 50, 100 }, "yarn.lock"},
	} {
		t.Run(name, func(t *testing.T) {
			r := scanFiles(t, c.files, func(o *options) { c.set(&o.lim) })
			all := ""
			for _, n := range r.Notes {
				all += n.EN + "\n"
			}
			if !r.Truncated || !strings.Contains(all, c.note) {
				t.Errorf("truncated %v, notes %q", r.Truncated, all)
			}
		})
	}
	if r := scanFiles(t, files, func(o *options) { o.lim.files = 4 }); r.Truncated || len(r.Notes) != 0 {
		t.Error("a project that just fits is complete")
	}
}

func TestLargeLockFileIsRead(t *testing.T) {
	r := scanFiles(t, map[string]string{"requirements.txt": strings.Repeat("# x\n", 100) + "Flask==2.0.1"}, func(o *options) { o.lim.file = 50 })
	if r.Packages != 1 || r.Truncated || r.pkgs[0].Line != 101 {
		t.Errorf("%+v", r.pkgs)
	}
}

func TestStopsWithContext(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	stop()
	if _, err := Dir(ctx, folderWith(t, map[string]string{"a": "a"}), DirOptions{}); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	var e *core.Error
	if _, err := Dir(context.Background(), filepath.Join(t.TempDir(), "missing"), DirOptions{}); !errors.As(err, &e) || e.Code != "folder_not_readable" {
		t.Errorf("got %v", err)
	}
}

// On a developer's machine .env is there and ignored by Git; that is how it should be.
// In a checkout everything is committed, whatever .gitignore says.
func TestGitignore(t *testing.T) {
	files := map[string]string{
		".git/HEAD": "ref", ".gitignore": "# local\n.env*\n!.env.shared\n/tmp/\n*.key\nlogs/**/x.txt\n",
		".env": "API_KEY=" + random(alnum, 32, 1), ".env.shared": "API_KEY=" + random(alnum, 32, 2), "a/.env": "API_KEY=" + random(alnum, 32, 3),
		"tmp/a.txt": token(1), "b/tmp/a.txt": token(2), "b/c.key": token(3), "logs/1/2/x.txt": token(4), "logs/y.txt": token(5),
		"b/.gitignore": "only-here.txt\n", "b/only-here.txt": token(6), "only-here.txt": token(7),
	}
	r, err := Dir(context.Background(), folderWith(t, files), DirOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := brief(r.Findings), "critical b/tmp/a.txt\ncritical logs/y.txt\ncritical only-here.txt\nhigh .env.shared"; got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if len(r.Notes) != 1 || !strings.Contains(r.Notes[0].EN, ".gitignore") {
		t.Errorf("notes %v", r.Notes)
	}
	if all := scanFiles(t, files); len(all.Findings) != 10 {
		t.Errorf("in a checkout:\n%s", brief(all.Findings))
	}
}

func TestNamesAreCleaned(t *testing.T) {
	if got := clean("a\x1b[2Jb\nc\u202ed", 100); strings.ContainsAny(got, "\x1b\n\u202e") {
		t.Errorf("%q", got)
	}
	if got := clean("ğğğğğğ", 3); got != "ğğ…" {
		t.Errorf("%q", got)
	}
}
