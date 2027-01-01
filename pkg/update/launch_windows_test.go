//go:build windows

package update

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// launchInstaller waits for txlogger to exit, installs silently into the
// existing folder (spaces and quotes included), relaunches txlogger and removes
// the downloaded installer. Batch files stand in for both programs.
func TestLaunchInstallerWaitsInstallsAndRelaunches(t *testing.T) {
	root := t.TempDir()
	appDir := filepath.Join(root, "Program Files (x86)", "it's txlogger")
	setupDir := filepath.Join(root, "txlogger-setup-1")
	for _, d := range []string{appDir, setupDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	installed := filepath.Join(root, "installed.txt")
	relaunched := filepath.Join(appDir, "relaunched.txt")
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("@echo off\r\n"+body+"\r\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	setup := filepath.Join(setupDir, "setup.cmd")
	app := filepath.Join(appDir, "txlogger.cmd")
	write(setup, `echo %*>"`+installed+`"`)
	// A relative path: proves the working directory is the install folder.
	write(app, `if exist "`+installed+`" echo ok>relaunched.txt`+"\r\nexit")

	running := exec.Command("ping", "-n", "3", "127.0.0.1")
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	if err := launchInstaller(running.Process.Pid, setup, app); err != nil {
		t.Fatal(err)
	}
	_ = running.Wait()
	exited := time.Now()

	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(relaunched); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("txlogger was not relaunched after the installer ran")
		}
		time.Sleep(50 * time.Millisecond)
	}

	args, err := os.ReadFile(installed)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(args)), "/S /D="+appDir; got != want {
		t.Errorf("installer arguments = %q, want %q", got, want)
	}
	if fi, err := os.Stat(installed); err != nil || fi.ModTime().Before(exited.Add(-50*time.Millisecond)) {
		t.Errorf("installer ran before txlogger exited (%v, %v)", fi, err)
	}
	if _, err := os.Stat(setupDir); !os.IsNotExist(err) {
		t.Errorf("installer folder left behind: %v", err)
	}
}
