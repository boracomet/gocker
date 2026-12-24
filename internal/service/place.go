package service

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Passing reports whether a path lies in a folder that the system empties by itself.
func Passing(path string) bool {
	folders := []string{os.TempDir()}
	if runtime.GOOS == "windows" {
		folders = append(folders, filepath.Join(os.Getenv("SystemRoot"), "Temp"))
	} else {
		folders = append(folders, "/tmp", "/var/tmp", "/private/tmp", "/private/var/folders", "/dev/shm", "/run")
	}
	return within(path, folders)
}

// Untidy is Passing for a program. People also clear the folders in which a download arrives, and macOS asks before a
// program in the background may look into them. What runs for the whole machine may lie in nobody's home: whoever can
// write there would become its administrator, and Fedora does not even start it.
func Untidy(path, home string, whole bool) bool {
	var folders []string
	if home != "" {
		folders = append(folders, filepath.Join(home, "Downloads"), filepath.Join(home, "Desktop"))
	}
	if whole {
		folders = append(folders, home)
		if runtime.GOOS != "windows" {
			folders = append(folders, "/root", "/home", "/Users", "/usr/home")
		}
	}
	return Passing(path) || within(path, folders)
}

func within(path string, folders []string) bool {
	at := resolved(path)
	for _, f := range folders {
		if f == "" || f == string(filepath.Separator) { // a service may have no home, or / as one
			continue
		}
		if rel, err := filepath.Rel(resolved(f), at); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// resolved follows links as far as the path exists.
func resolved(path string) string {
	path = filepath.Clean(path)
	if r, err := filepath.EvalSymlinks(path); err == nil {
		return r
	}
	if up := filepath.Dir(path); up != path {
		return filepath.Join(resolved(up), filepath.Base(path))
	}
	return path
}

// ProgramPlace is where the installer puts the program, too.
func ProgramPlace(home string, whole bool) string {
	switch {
	case runtime.GOOS == "windows":
		return filepath.Join(os.Getenv("ProgramFiles"), "Gocker", "gocker.exe")
	case whole:
		return "/usr/local/bin/gocker"
	}
	return filepath.Join(home, ".local", "bin", "gocker")
}

// Move brings a folder to another place and returns what brings it back. to must not exist. Between two disks the
// first folder stays, as a copy.
func Move(from, to string) (back func() error, err error) {
	if _, err := os.Lstat(to); !errors.Is(err, fs.ErrNotExist) {
		return nil, errors.Join(fs.ErrExist, err)
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return nil, err
	}
	first := os.Rename(from, to)
	if first == nil {
		return func() error { return os.Rename(to, from) }, nil
	}
	if runtime.GOOS == "windows" {
		return nil, first
	}
	part := to + ".part"
	if err := os.RemoveAll(part); err != nil {
		return nil, err
	}
	if out, err := exec.Command("cp", "-Rp", from, part).CombinedOutput(); err != nil {
		return nil, errors.Join(first, err, errors.New(strings.TrimSpace(string(out))), os.RemoveAll(part))
	}
	if err := os.Rename(part, to); err != nil {
		return nil, errors.Join(err, os.RemoveAll(part))
	}
	return func() error { return os.RemoveAll(to) }, nil
}
