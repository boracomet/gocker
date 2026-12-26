package runtime

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
)

// The configuration of the front is replaced as a whole: what arrives only in part changes nothing.
func TestFrontTakesAWholeConfiguration(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("it runs in a container with Linux")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "gocker.json")
	for _, name := range []string{"wget", "caddy"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	take := func(size, in string) error {
		c := exec.Command("sh", "-c", strings.ReplaceAll(frontTake, frontConfig, file), "sh", size)
		c.Env, c.Stdin = []string{"PATH=" + dir + ":/usr/bin:/bin"}, strings.NewReader(in)
		return c.Run()
	}
	for _, x := range []struct {
		size, in, want string
		fails          bool
	}{{"5", "first and more", "first", false}, {"9", "cut", "first", true}, {"9", "", "first", true}, {"6", "second", "second", false}} {
		err := take(x.size, x.in)
		var end *exec.ExitError
		if errors.As(err, &end) && end.ExitCode() == 1 {
			t.Errorf("%+v looks as if the front had refused it", x)
		}
		got, _ := os.ReadFile(file)
		all, _ := os.ReadDir(dir)
		if (err != nil) != x.fails || string(got) != x.want || len(all) != 3 {
			t.Errorf("%+v: %q, %v, %d files", x, got, err, len(all))
		}
	}
}
