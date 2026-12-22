package runtime

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

var attachConsole = windows.NewLazySystemDLL("kernel32.dll").NewProc("AttachConsole")

// breakFromOutside sends Ctrl+Break to an app that has a console of its own, as every app of a Windows service
// has. A program can be attached to one console only, so a short-lived helper does it and the panel stays as it is.
func breakFromOutside(pid uint32) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, breakCommand, strconv.Itoa(int(pid)))
	cmd.Env = envList(hostEnv())
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS, HideWindow: true}
	return cmd.Run()
}

// sendBreak runs inside the helper.
func sendBreak(arg string) error {
	pid, err := strconv.ParseUint(arg, 10, 32)
	if err != nil || pid == 0 { // 0 would mean everybody on the console
		return windows.ERROR_INVALID_PARAMETER
	}
	if ok, _, err := attachConsole.Call(uintptr(pid)); ok == 0 {
		return err
	}
	return windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(pid))
}
