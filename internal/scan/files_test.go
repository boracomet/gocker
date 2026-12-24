package scan

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFilesForSending(t *testing.T) {
	top := t.TempDir()
	put := func(names ...string) {
		t.Helper()
		for _, n := range names {
			name, text, _ := strings.Cut(n, "=")
			p := filepath.Join(top, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	list := func(dir string) string {
		t.Helper()
		got, err := Files(context.Background(), filepath.Join(top, filepath.FromSlash(dir)), func(base string) bool { return base == ".git" || base == "node_modules" })
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(got, " ")
	}
	put(".gitignore=*.log\n/dist/\nweb/out/\n", "main.go=x", "a.log=x", "dist/kept.js=x", "dist/other.js=x", "node_modules/x.js=x",
		"build/app.js=x", "web/index.html=x", "web/b.log=x", "web/out/page.html=x", "web/.gitignore=!b.log\n", "web/vendor/v.js=x")
	const all = ".gitignore build/app.js main.go web/.gitignore web/b.log web/index.html web/vendor/v.js"
	if got := list("."); got != all { // without Git .gitignore counts all the same
		t.Errorf("no repository:\n%s", got)
	}
	if got := list("dist"); got != "kept.js other.js" {
		t.Errorf("dist: %s", got)
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git here")
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "main.go"}, {"add", "-f", "dist/kept.js"}} {
		if out, err := exec.Command("git", append([]string{"-C", top}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	if got := list("."); got != ".gitignore build/app.js dist/kept.js main.go web/.gitignore web/b.log web/index.html web/vendor/v.js" {
		t.Errorf("Git has one of the ignored files:\n%s", got)
	}
	// Below the top of the repository its rules still count, except for a folder that was named although it is ignored.
	put("web/c.log=x")
	if got := list("web"); got != ".gitignore b.log index.html vendor/v.js" {
		t.Errorf("web: %s", got)
	}
	if got := list("web/out"); got != "page.html" {
		t.Errorf("web/out: %s", got)
	}
	if err := os.Symlink("main.go", filepath.Join(top, "link")); err == nil && !strings.Contains(list("."), " link ") {
		t.Error("the link is missing")
	}
	if _, err := Files(context.Background(), filepath.Join(top, "none"), func(string) bool { return false }); err == nil {
		t.Error("a folder that is not there")
	}
}
