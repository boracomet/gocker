//go:build !windows

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

const lookTime = 5 * time.Second // for reading the list of programs

func (p program) ask()  { p.signal(syscall.SIGTERM) }
func (p program) kill() { p.signal(syscall.SIGKILL) }

func (p program) signal(s syscall.Signal) {
	if p.alive() {
		_ = syscall.Kill(p.pid, s)
	}
}

// findStrays lists programs that belong to an app but left its group, because they started a session of their
// own: those below the first program, and orphans that work in the folder home. "" means no such folder.
func findStrays(leader program, home string) []program {
	ctx, cancel := context.WithTimeout(context.Background(), lookTime)
	defer cancel()
	all, err := process.PidsWithContext(ctx)
	if err != nil {
		return nil
	}
	parents, children := map[int32]int32{}, map[int32][]int32{}
	for _, p := range all {
		if up, err := (&process.Process{Pid: p}).PpidWithContext(ctx); err == nil {
			parents[p] = up
			children[up] = append(children[up], p)
		}
	}
	var list []int32
	if leader.alive() {
		list = append(list, int32(leader.pid))
	}
	if home != "" {
		reapers := map[int32]bool{1: true} // who takes over orphans: init, and systemd for each person
		for p, up := range parents {
			reaper, known := reapers[up]
			if !known {
				name, _ := (&process.Process{Pid: up}).NameWithContext(ctx)
				reaper = name == "systemd"
				reapers[up] = reaper
			}
			// The parent may have ended while the list was being read: then its child is an orphan by now.
			if !reaper {
				reaper = int(up) == leader.pid && up > 0 || syscall.Kill(int(up), 0) == syscall.ESRCH
			}
			if reaper && worksIn(p, home) {
				list = append(list, p)
			}
		}
	}
	var out []program
	seen := map[int32]bool{int32(leader.pid): true, int32(os.Getpid()): true, 1: true}
	for i := 0; i < len(list); i++ { // list grows while we walk down
		p := list[i]
		if i == 0 && int(p) == leader.pid {
			list = append(list, children[p]...)
			continue
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		list = append(list, children[p]...)
		if id, err := syscall.Getpgid(int(p)); err != nil || id == leader.pid {
			continue // a signal to the group reaches it
		}
		if start, err := systemStart(int(p)); err == nil {
			out = append(out, program{int(p), start})
		}
	}
	return out
}

// worksIn reports whether a program's current folder is dir or below it.
func worksIn(pid int32, dir string) bool {
	cwd, err := (&process.Process{Pid: pid}).Cwd()
	if err != nil || cwd == "" || dir == "" {
		return false
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil { // the system reports the real path
		dir = real
	}
	rel, err := filepath.Rel(dir, cwd)
	return err == nil && filepath.IsLocal(rel)
}

// sendBreak is needed on Windows only.
func sendBreak(string) error { return syscall.ENOTSUP }
