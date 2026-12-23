package update

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

// Way tells what runs the service.
type Way struct {
	Systemd bool
	Own     bool
}

// Launch runs script outside of this service. Windows leaves programs alone that a service started.
func Launch(_ context.Context, _ Way, dir string, script []byte, env []string, log string) error {
	file := filepath.Join(dir, "update.ps1")
	if err := os.WriteFile(file, script, 0o600); err != nil {
		return err
	}
	out, err := os.Create(log)
	if err != nil {
		return err
	}
	defer out.Close()
	quoted := "'" + strings.ReplaceAll(file, "'", "''") + "'"
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command",
		"try { & "+quoted+" } catch { Write-Host $_ }; Write-Host '"+endMark+"'; Remove-Item "+quoted)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP, HideWindow: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
