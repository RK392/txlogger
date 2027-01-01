//go:build windows

package update

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// installScript waits for txlogger to exit, runs the installer silently over
// the existing folder, and starts txlogger again whether or not that worked.
// Paths arrive as environment variables so they never need quoting. /D= must be
// the installer's last argument and unquoted, even when the path has spaces.
const installScript = `
Wait-Process -Id $env:TXLOGGER_UPDATE_PID -Timeout 60 -ErrorAction SilentlyContinue
$setup = $env:TXLOGGER_UPDATE_SETUP
$app = $env:TXLOGGER_UPDATE_APP
$dir = Split-Path -LiteralPath $app
$problem = ''
try {
	$p = Start-Process -FilePath $setup -ArgumentList ('/S /D=' + $dir) -Wait -PassThru -ErrorAction Stop
	if ($p.ExitCode -ne 0) { $problem = 'The installer stopped with code ' + $p.ExitCode + '.' }
} catch {
	$problem = $_.Exception.Message
}
Remove-Item -LiteralPath $setup, (Split-Path -LiteralPath $setup) -ErrorAction SilentlyContinue
Start-Process -FilePath $app -WorkingDirectory $dir
if ($problem) {
	$text = 'The txlogger update did not finish. ' + $problem + ' You can try again from Check for updates.'
	[void](New-Object -ComObject WScript.Shell).Popup($text, 0, 'txlogger', 4144)
}
`

// launchInstaller spawns a hidden background PowerShell helper that waits for
// pid to exit, installs setupExePath silently into exePath's folder, and then
// relaunches exePath. Windows prompts for elevation only if txlogger itself is
// not already running as administrator.
func launchInstaller(pid int, setupExePath, exePath string) error {
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", installScript)
	cmd.Env = append(os.Environ(),
		fmt.Sprintf("TXLOGGER_UPDATE_PID=%d", pid),
		"TXLOGGER_UPDATE_SETUP="+setupExePath,
		"TXLOGGER_UPDATE_APP="+exePath,
	)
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
