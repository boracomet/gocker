//go:build !windows

package runtime

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

// group is a Unix process group: its number is the ID of the first program.
type group struct {
	pid int

	mu   sync.Mutex
	gone bool // the number may belong to somebody else now
}

func shellCommand(line string) *exec.Cmd { return exec.Command("/bin/sh", "-c", line) }

func startGroup(cmd *exec.Cmd) (*group, error) {
	// A session of its own is a group of its own, and it has no terminal: a program that asks there for a password
	// fails at once instead of waiting for ever.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &group{pid: cmd.Process.Pid}, nil
}

func (g *group) leader() int { return g.pid }

func (g *group) signal(s syscall.Signal) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.gone && syscall.Kill(-g.pid, s) == nil
}

// terminate asks politely. It returns false when that is not possible.
func (g *group) terminate() bool { return g.signal(syscall.SIGTERM) }

func (g *group) kill() { g.signal(syscall.SIGKILL) }

func (g *group) alive() bool { return g.signal(0) }

// close marks the group as finished, so that no later signal can reach a stranger.
func (g *group) close() {
	g.mu.Lock()
	g.gone = true
	g.mu.Unlock()
}

func diskFull(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}

// exitCode follows the shell's custom: 128 plus the number of the signal that ended the program.
func exitCode(s *os.ProcessState) int {
	if w, ok := s.Sys().(syscall.WaitStatus); ok && w.Signaled() {
		return 128 + int(w.Signal())
	}
	return s.ExitCode()
}

// groupPIDs lists the programs of a group.
func groupPIDs(ctx context.Context, pid int) []int32 {
	all, err := process.PidsWithContext(ctx)
	if err != nil {
		return nil
	}
	var out []int32
	for _, p := range all {
		if id, err := syscall.Getpgid(int(p)); err == nil && id == pid {
			out = append(out, p)
		}
	}
	return out
}

// endLeftover stops what an earlier run of the panel left behind.
func endLeftover(l leftover, grace time.Duration) error {
	strays := findStrays(program{l.PID, l.Start}, l.Dir)
	ours := func() bool { return ownsGroup(l) } // asked again before every signal
	var err error
	if ours() {
		err = syscall.Kill(-l.PID, syscall.SIGTERM)
	}
	for _, p := range strays {
		p.ask()
	}
	for end := time.Now().Add(grace); time.Now().Before(end) && (ours() || anyAlive(strays)); {
		time.Sleep(50 * time.Millisecond)
	}
	if ours() {
		err = syscall.Kill(-l.PID, syscall.SIGKILL)
	}
	endPrograms(strays, 0)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

// ownsGroup reports whether the group with that number still is the one we started. A number is not given
// away again while its group has members, so it is enough to know the first program or, when that one has
// ended, any member by the folder it works in.
func ownsGroup(l leftover) bool {
	id, err := syscall.Getpgid(l.PID)
	if err == nil {
		return id == l.PID && ((program{l.PID, l.Start}).alive() || worksIn(int32(l.PID), l.Dir))
	}
	if syscall.Kill(-l.PID, 0) != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), lookTime)
	defer cancel()
	return slices.ContainsFunc(groupPIDs(ctx, l.PID), func(p int32) bool { return worksIn(p, l.Dir) })
}
