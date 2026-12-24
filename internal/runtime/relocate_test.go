//go:build !windows

package runtime

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A Python app must start after the folder of the panel has moved, also into one with a space in its name, as on a Mac.
func TestRelocated(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no Python here")
	}
	root := t.TempDir()
	from, to, last := filepath.Join(root, "old"), filepath.Join(root, "Application Support", "new"), filepath.Join(root, "last")
	env := filepath.Join("releases", "app_x", "1", ".venv")
	bin := filepath.Join(from, env, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(name, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(from, env, "pyvenv.cfg"), "command = python3 -m venv "+filepath.Join(from, env)+"\n", 0o644)
	write(filepath.Join(bin, "serve"), "#!"+filepath.Join(bin, "python3")+"\n# -*- coding: utf-8 -*-\nimport sys\nprint('served', *sys.argv[1:])\n", 0o755)
	write(filepath.Join(bin, "binary"), "\x00"+from+"/x", 0o755)
	if err := os.Symlink(python, filepath.Join(bin, "python3")); err != nil {
		t.Fatal(err)
	}
	move := func(a, b string) {
		t.Helper()
		if err := errors.Join(os.MkdirAll(filepath.Dir(b), 0o755), os.Rename(a, b), Relocated(a, b)); err != nil {
			t.Fatal(err)
		}
		script := filepath.Join(b, env, "bin", "serve")
		out, err := exec.Command(script, "one", "two words").CombinedOutput()
		if string(out) != "served one two words\n" || err != nil {
			t.Fatalf("in %s: %q %v", b, out, err)
		}
		if raw, _ := os.ReadFile(filepath.Join(b, env, "pyvenv.cfg")); strings.Contains(string(raw), a+"/") {
			t.Fatalf("still the old folder: %s", raw)
		}
		if raw, _ := os.ReadFile(filepath.Join(b, env, "bin", "binary")); string(raw) != "\x00"+from+"/x" {
			t.Fatalf("a program was changed: %q", raw)
		}
	}
	move(from, to)
	move(to, last)
	move(last, from) // and back, as when the service does not come up
}
