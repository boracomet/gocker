package update

import (
	"crypto/rand"
	"errors"
	"os"
	"os/exec"

	"golang.org/x/sys/windows/svc"

	"github.com/boracomet/gocker/internal/service"
)

// replace moves the running program aside, which Windows allows, and puts file in its place.
func replace(file, exe string) error {
	old := beside(exe, "old")
	if err := clear(old); err != nil {
		return err
	}
	if err := service.Rename(exe, old); err != nil {
		return err
	}
	if err := service.Rename(file, exe); err != nil {
		return errors.Join(err, service.Rename(old, exe))
	}
	return nil
}

// clear makes a name free. A program that still runs cannot be deleted, only moved: a later start throws it away.
func clear(name string) error {
	if err := os.Remove(name); err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return service.Rename(name, name+"-"+rand.Text())
}

func putBack(old, exe string) error {
	bad := beside(exe, "bad")
	if err := clear(bad); err != nil {
		return err
	}
	if err := service.Rename(exe, bad); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := service.Rename(old, exe); err != nil {
		return errors.Join(err, service.Rename(bad, exe))
	}
	return nil
}

func sameOwner(string, string) error { return nil } // the folder decides

// restart ends a service with an error, so that Windows starts it again, now as the other program. In a terminal
// this program stays and waits for the other one, because the terminal would not wait for a stranger.
func restart(exe string) error {
	if is, err := svc.IsWindowsService(); err != nil || is {
		os.Exit(1)
	}
	c := exec.Command(exe, os.Args[1:]...)
	c.Stdin, c.Stdout, c.Stderr, c.Env = os.Stdin, os.Stdout, os.Stderr, os.Environ()
	if err := c.Start(); err != nil {
		return err
	}
	_ = c.Wait()
	os.Exit(c.ProcessState.ExitCode())
	return nil
}
