//go:build !windows

package security

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

func isAdmin() bool { return os.Geteuid() == 0 }

// onlyRootWrites reports whether nobody but root can replace a program: neither the file nor a folder
// on the way to it, also where a link leads.
func onlyRootWrites(path string) bool {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	for _, p := range []string{path, target} {
		for ; ; p = filepath.Dir(p) {
			i, err := os.Stat(p)
			if err != nil {
				return false
			}
			s, ok := i.Sys().(*syscall.Stat_t)
			if !ok || s.Uid != 0 {
				return false
			}
			// In a sticky folder people can add files but not replace those of root.
			if i.Mode().Perm()&0o022 != 0 && i.Mode()&fs.ModeSticky == 0 {
				return false
			}
			if p == filepath.Dir(p) {
				break
			}
		}
	}
	return true
}
