//go:build linux || darwin || freebsd

package backup

import (
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"testing"
)

func TestWriteOwnTurn(t *testing.T) {
	for _, kind := range []string{"missing directory", "missing file", "regular", "wrong owner", "linked file", "linked directory", "hard link"} {
		t.Run(kind, func(t *testing.T) {
			u := &user.User{HomeDir: t.TempDir(), Uid: strconv.Itoa(os.Geteuid())}
			dir := filepath.Join(u.HomeDir, ".gocker")
			name := filepath.Join(dir, "turn")
			if kind == "missing directory" {
				must(t, writeOwnTurn(u, 8))
				if _, err := os.Lstat(dir); !os.IsNotExist(err) {
					t.Fatalf("missing directory was created or could not be checked: %v", err)
				}
				return
			}
			outside := t.TempDir()
			target := filepath.Join(outside, "turn")
			const original = "100000\n"
			if kind == "linked directory" {
				must(t, os.Symlink(outside, dir))
			} else {
				must(t, os.Mkdir(dir, 0o700))
			}

			switch kind {
			case "missing file":
				must(t, writeOwnTurn(u, 8))
				if _, err := os.Lstat(name); !os.IsNotExist(err) {
					t.Fatalf("missing file was created or could not be checked: %v", err)
				}
				return
			case "regular", "wrong owner":
				target = name
			}
			must(t, os.WriteFile(target, []byte(original), 0o600))
			switch kind {
			case "wrong owner":
				u.Uid = strconv.FormatUint(uint64(uint32(os.Geteuid())^1), 10)
			case "linked file":
				must(t, os.Symlink(target, name))
			case "hard link":
				must(t, os.Link(target, name))
			}

			want := original
			err := writeOwnTurn(u, 8)
			if kind == "regular" {
				must(t, err)
				want = "8\n"
			} else if err == nil {
				t.Fatal("unsafe epoch file was accepted")
			}
			got, err := os.ReadFile(target)
			must(t, err)
			if string(got) != want {
				t.Errorf("file contains %q, want %q", got, want)
			}
		})
	}
}
