//go:build windows

package update

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// launchInstaller starts txlogger_setup.exe via Windows ShellExecute (cmd start)
// so UAC elevation prompts automatically without leaving a console window open.
func launchInstaller(setupExePath string) error {
	cmd := exec.Command("cmd.exe", "/c", "start", "", setupExePath)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Start()
}

// scheduleRelaunch spawns a hidden background PowerShell helper that waits for
// pid to exit (freeing the single-instance IPC socket) and launches exePath.
func scheduleRelaunch(pid int, exePath string) error {
	esc := func(s string) string {
		return strings.ReplaceAll(s, "'", "''")
	}
	script := fmt.Sprintf(
		"Wait-Process -Id %d -ErrorAction SilentlyContinue; Start-Process -FilePath '%s' -WorkingDirectory '%s'",
		pid, esc(exePath), esc(filepath.Dir(exePath)),
	)
	cmd := exec.Command("powershell.exe", "-NoProfile", "-WindowStyle", "Hidden", "-Command", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Start()
}
