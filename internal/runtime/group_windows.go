package runtime

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/shirou/gopsutil/v4/process"
	"golang.org/x/sys/windows"
)

// group is a Windows job object: every program started inside belongs to it, and all of them end
// when the panel ends, however that happens.
type group struct {
	pid uint32

	mu  sync.Mutex
	job windows.Handle // 0 once closed
}

func shellCommand(line string) *exec.Cmd {
	shell := hostEnv()["ComSpec"]
	if shell == "" {
		shell = `C:\Windows\System32\cmd.exe`
	}
	cmd := exec.Command(shell)
	// cmd.exe has its own quoting rules: with /S it takes everything between the outer quotes as it is.
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /D /S /C "` + line + `"`}
	return cmd
}

func startGroup(cmd *exec.Cmd) (*group, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	g := &group{job: job}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		g.close()
		return nil, err
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	// It starts frozen, so that it cannot create children before it belongs to the job.
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_SUSPENDED
	cmd.SysProcAttr.HideWindow = true
	if err := cmd.Start(); err != nil {
		g.close()
		return nil, err
	}
	g.pid = uint32(cmd.Process.Pid)
	if err := g.adopt(); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		g.close()
		return nil, err
	}
	return g, nil
}

func (g *group) adopt() error {
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, g.pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	if err := windows.AssignProcessToJobObject(g.job, h); err != nil {
		return err
	}
	return resume(g.pid)
}

// resume wakes the threads of a program that was started frozen.
func resume(pid uint32) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snap)
	var t windows.ThreadEntry32
	t.Size = uint32(unsafe.Sizeof(t))
	woken := false
	for err = windows.Thread32First(snap, &t); err == nil; err = windows.Thread32Next(snap, &t) {
		if t.OwnerProcessID != pid {
			continue
		}
		h, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, t.ThreadID)
		if err != nil {
			return err
		}
		_, err = windows.ResumeThread(h)
		windows.CloseHandle(h)
		if err != nil {
			return err
		}
		woken = true
	}
	if !woken {
		return err // the reason the list ended
	}
	return nil
}

func (g *group) leader() int { return int(g.pid) }

// terminate sends Ctrl+Break. That works directly only when both share a console, which a service has not.
func (g *group) terminate() bool {
	g.mu.Lock()
	open := g.job != 0
	g.mu.Unlock()
	return open && (windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, g.pid) == nil || breakFromOutside(g.pid) == nil)
}

func (g *group) alive() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.job == 0 {
		return false
	}
	// JOBOBJECT_BASIC_ACCOUNTING_INFORMATION
	var info struct {
		times                             [4]int64
		faults, total, active, terminated uint32
	}
	err := windows.QueryInformationJobObject(g.job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil)
	return err == nil && info.active > 0
}

func (g *group) kill() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.job != 0 {
		_ = windows.TerminateJobObject(g.job, 1)
	}
}

func (g *group) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.job != 0 {
		_ = windows.CloseHandle(g.job)
		g.job = 0
	}
}

func diskFull(err error) bool {
	return errors.Is(err, windows.ERROR_DISK_FULL) || errors.Is(err, windows.ERROR_HANDLE_DISK_FULL)
}

func exitCode(s *os.ProcessState) int { return s.ExitCode() }

// groupPIDs lists a program and everything below it.
func groupPIDs(ctx context.Context, pid int) []int32 {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)
	children := map[uint32][]uint32{}
	var p windows.ProcessEntry32
	p.Size = uint32(unsafe.Sizeof(p))
	for err = windows.Process32First(snap, &p); err == nil && ctx.Err() == nil; err = windows.Process32Next(snap, &p) {
		children[p.ParentProcessID] = append(children[p.ParentProcessID], p.ProcessID)
	}
	out := []int32{int32(pid)}
	seen := map[int32]bool{int32(pid): true}
	for i := 0; i < len(out); i++ { // out grows while we walk down
		for _, c := range children[uint32(out[i])] {
			if !seen[int32(c)] {
				seen[int32(c)] = true
				out = append(out, int32(c))
			}
		}
	}
	return out
}

// Nothing can leave a job object, so there are no strays.
func findStrays(program, string) []program { return nil }
func (program) ask()                       {}
func (program) kill()                      {}

// endLeftover ends a program an earlier run of the panel left behind. Its job normally did that already.
func endLeftover(l leftover, _ time.Duration) error {
	leader := program{l.PID, l.Start}
	if !leader.alive() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), killWait)
	defer cancel()
	below := groupPIDs(ctx, l.PID)
	if !leader.alive() {
		return nil
	}
	for _, p := range below {
		_ = (&process.Process{Pid: p}).KillWithContext(ctx)
	}
	return nil
}
