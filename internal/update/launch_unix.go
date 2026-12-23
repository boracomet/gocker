//go:build !windows

package update

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// Way tells what runs the service.
type Way struct {
	Systemd bool
	Own     bool // the service belongs to one person
}

// Launch runs script outside of this service. systemd ends everything that a service started when it stops the
// service, so there the script becomes a unit of its own; elsewhere a session of its own is enough.
func Launch(ctx context.Context, way Way, dir string, script []byte, env []string, log string) error {
	file := filepath.Join(dir, "update.sh")
	if err := os.WriteFile(file, script, 0o600); err != nil {
		return err
	}
	line := []string{"/bin/sh", "-c", `umask 077; /bin/sh "$1" >"$2" 2>&1; echo "` + endMark + `" >>"$2"; rm -f "$1"`, "sh", file, log}
	if way.Systemd {
		args := []string{"--unit=gocker-update", "--collect", "--quiet"}
		if way.Own {
			args = append(args, "--user")
		}
		for _, e := range env {
			args = append(args, "--setenv="+e)
		}
		out, err := exec.CommandContext(ctx, "systemd-run", append(append(args, "--"), line...)...).CombinedOutput()
		if err != nil {
			return &launchError{err, string(out)}
		}
		return nil
	}
	cmd := exec.Command(line[0], line[1:]...)
	cmd.Dir = "/"
	cmd.Env = append(os.Environ(), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }() // when it ends before this program does, nothing is left behind
	return nil
}
