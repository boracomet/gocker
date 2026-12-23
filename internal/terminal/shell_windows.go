package terminal

import (
	"context"
	"io"
	"os"
	"os/exec"
	"os/user"
	"sync"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/boracomet/gocker/internal/core"
)

func whoami() (string, bool) {
	name := ""
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	return name, windows.GetCurrentProcessToken().IsElevated()
}

func shellPath() (string, error) {
	for _, p := range []string{"pwsh.exe", "powershell.exe", "cmd.exe"} {
		if found, err := exec.LookPath(p); err == nil {
			return found, nil
		}
	}
	return "", exec.ErrNotFound
}

// shellEnv is a block of "KEY=value" as Windows wants it, without our own variables: some hold passwords.
func shellEnv() []uint16 {
	var out []uint16
	for _, k := range []string{"ALLUSERSPROFILE", "APPDATA", "COMPUTERNAME", "ComSpec", "HOMEDRIVE", "HOMEPATH", "LOCALAPPDATA", "NUMBER_OF_PROCESSORS", "OS", "PATHEXT",
		"PROCESSOR_ARCHITECTURE", "PSModulePath", "Path", "ProgramData", "ProgramFiles", "ProgramFiles(x86)", "PUBLIC", "SystemDrive", "SystemRoot", "TEMP", "TMP", "USERDOMAIN", "USERNAME", "USERPROFILE", "windir"} {
		if v := os.Getenv(k); v != "" {
			out = append(append(out, utf16.Encode([]rune(k+"="+v))...), 0)
		}
	}
	return append(out, 0)
}

func coord(s core.TermSize) windows.Coord { return windows.Coord{X: int16(s.Cols), Y: int16(s.Rows)} }

// machineShell runs PowerShell in a pseudo console, which Windows has since version 10 (1809).
func machineShell(ctx context.Context, s core.ExecSpec) (int, error) {
	shell, err := shellPath()
	if err != nil {
		return -1, err
	}
	var inRead, inWrite, outRead, outWrite windows.Handle
	if err := windows.CreatePipe(&inRead, &inWrite, nil, 0); err != nil {
		return -1, err
	}
	stdin := os.NewFile(uintptr(inWrite), "stdin")
	defer stdin.Close()
	if err := windows.CreatePipe(&outRead, &outWrite, nil, 0); err != nil {
		_ = windows.CloseHandle(inRead)
		return -1, err
	}
	stdout := os.NewFile(uintptr(outRead), "stdout")
	defer stdout.Close()
	var console windows.Handle
	err = windows.CreatePseudoConsole(coord(s.Size), inRead, outWrite, 0, &console)
	_ = windows.CloseHandle(inRead) // the console has its own now
	_ = windows.CloseHandle(outWrite)
	if err != nil {
		return -1, err
	}
	shut := sync.OnceFunc(func() { windows.ClosePseudoConsole(console) }) // ends everything that runs in it
	defer shut()

	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return -1, err
	}
	defer attrs.Delete()
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&console)), unsafe.Sizeof(console)); err != nil {
		return -1, err
	}
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES // none, so that it does not use ours
	line, err := windows.UTF16PtrFromString(`"` + shell + `"`)
	if err != nil {
		return -1, err
	}
	var dir *uint16
	if home, err := os.UserHomeDir(); err == nil {
		dir, _ = windows.UTF16PtrFromString(home)
	}
	env := shellEnv()
	var pi windows.ProcessInformation
	if err := windows.CreateProcess(nil, line, nil, nil, false, windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT, &env[0], dir, &si.StartupInfo, &pi); err != nil {
		return -1, err
	}
	_ = windows.CloseHandle(pi.Thread)
	defer windows.CloseHandle(pi.Process)

	ended := make(chan struct{})
	defer close(ended)
	stop := context.AfterFunc(ctx, func() { _ = windows.TerminateProcess(pi.Process, 1); shut() })
	defer stop()
	go func() { _, _ = io.Copy(stdin, s.Stdin) }()
	go func() {
		for {
			select {
			case <-ended:
				return
			case size := <-s.Resize:
				_ = windows.ResizePseudoConsole(console, coord(size))
			}
		}
	}()
	copied := make(chan struct{})
	go func() { defer close(copied); _, _ = io.Copy(s.Stdout, stdout) }()
	if _, err := windows.WaitForSingleObject(pi.Process, windows.INFINITE); err != nil {
		return -1, err
	}
	var code uint32
	err = windows.GetExitCodeProcess(pi.Process, &code)
	shut() // only then the output ends
	<-copied
	if ctx.Err() != nil {
		return -1, context.Cause(ctx)
	}
	return int(code), err
}
