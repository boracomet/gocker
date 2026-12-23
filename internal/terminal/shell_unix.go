//go:build !windows

package terminal

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"

	"github.com/boracomet/gocker/internal/core"
)

// whoami is the account programs of the terminal run under, and whether it may do everything.
func whoami() (string, bool) {
	name := ""
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	return name, os.Geteuid() == 0
}

func shellPath() string {
	for _, p := range []string{os.Getenv("SHELL"), "bash", "zsh", "sh"} {
		if p == "" || filepath.Base(p) == "nologin" || filepath.Base(p) == "false" {
			continue
		}
		if found, err := exec.LookPath(p); err == nil {
			return found
		}
	}
	return "/bin/sh"
}

// shellEnv leaves out our own variables: some hold passwords.
func shellEnv(shell string) []string {
	env := []string{"TERM=xterm-256color", "SHELL=" + shell}
	for _, k := range []string{"HOME", "USER", "LOGNAME", "PATH", "LANG", "LC_ALL", "LC_CTYPE", "TZ", "TMPDIR", "XDG_RUNTIME_DIR"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// resize does not use the function of the library: that one takes the number of the file out of our hands, and by the
// time it is used it may belong to another file.
func resize(tty *os.File, s core.TermSize) {
	if c, err := tty.SyscallConn(); err == nil {
		_ = c.Control(func(fd uintptr) {
			_ = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(s.Rows), Col: uint16(s.Cols)})
		})
	}
}

// polled opens the terminal a second time in a way that lets Close end a waiting Read, and closes the first. Otherwise
// one program left in the background would keep the terminal, and us, waiting for good.
func polled(raw *os.File) (*os.File, error) {
	defer raw.Close()
	fd, err := unix.FcntlInt(raw.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), "terminal"), nil
}

func machineShell(ctx context.Context, s core.ExecSpec) (int, error) {
	shell := shellPath()
	cmd := exec.Command(shell, "-l")
	cmd.Env = shellEnv(shell)
	if home, err := os.UserHomeDir(); err == nil {
		cmd.Dir = home
	}
	raw, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: uint16(s.Size.Rows), Cols: uint16(s.Size.Cols)})
	if err != nil {
		return -1, err
	}
	tty, err := polled(raw)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return -1, err
	}
	defer tty.Close()
	ended := make(chan struct{})
	// When the page is gone the programs get the usual signal for that, and shortly after no choice.
	stop := context.AfterFunc(ctx, func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGHUP)
		select {
		case <-ended:
		case <-time.After(2 * time.Second):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		_ = tty.Close()
	})
	defer stop()
	go func() { _, _ = io.Copy(tty, s.Stdin) }()
	go func() {
		for {
			select {
			case <-ended:
				return
			case size := <-s.Resize:
				resize(tty, size)
			}
		}
	}()
	copied := make(chan struct{})
	go func() { defer close(copied); _, _ = io.Copy(s.Stdout, tty) }() // ends with an error of its own on every system
	err = cmd.Wait()
	close(ended)
	select { // a program that was sent to the background may keep the terminal open
	case <-copied:
	case <-time.After(500 * time.Millisecond):
	}
	if ctx.Err() != nil {
		return -1, context.Cause(ctx)
	}
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
		return exit.ExitCode(), nil
	}
	return 0, err
}
