package settings

import (
	"os"
	"path/filepath"
	"testing"

	"fyne.io/fyne/v2/test"
	"github.com/roffe/txlogger/pkg/common"
	"github.com/roffe/txlogger/pkg/debug"
)

func TestSettingsDirChangeAndReset(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Cleanup(func() {
		common.SetSettingsDir("")
		debug.Close()
	})

	a := test.NewApp()
	sw := New(&Config{
		Logger:          func(string) {},
		SelectedEcuFunc: func() string { return "T7" },
	})
	test.NewWindow(sw)

	wantDefault := filepath.Join(home, "txlogger")
	if got := sw.GetSettingsDir(); got != wantDefault {
		t.Fatalf("initial GetSettingsDir() = %q, want %q", got, wantDefault)
	}
	if sw.settingsDir.Text != wantDefault {
		t.Fatalf("initial settingsDir label = %q, want %q", sw.settingsDir.Text, wantDefault)
	}

	// Switch to a custom settings folder (e.g. OneDrive\Documents\txlogger).
	custom := filepath.Join(t.TempDir(), "OneDrive", "Documents", "txlogger")
	sw.applySettingsDir(custom)

	if got := a.Preferences().String(PrefsSettingsDir); got != custom {
		t.Fatalf("preference %q = %q, want %q", PrefsSettingsDir, got, custom)
	}
	if got := sw.GetSettingsDir(); got != custom {
		t.Fatalf("GetSettingsDir() = %q, want %q", got, custom)
	}
	if sw.settingsDir.Text != custom {
		t.Fatalf("settingsDir label = %q, want %q", sw.settingsDir.Text, custom)
	}
	wantCustomLogs := filepath.Join(custom, "logs")
	if sw.logPath.Text != wantCustomLogs {
		t.Fatalf("logPath label = %q, want %q", sw.logPath.Text, wantCustomLogs)
	}
	if fi, err := os.Stat(filepath.Join(custom, "layouts")); err != nil || !fi.IsDir() {
		t.Fatalf("layouts subdir not created under %q: %v", custom, err)
	}
	if fi, err := os.Stat(filepath.Join(custom, "snapshots")); err != nil || !fi.IsDir() {
		t.Fatalf("snapshots subdir not created under %q: %v", custom, err)
	}

	// Dialog dirs pointing inside the old settings folder are cleared on switch,
	// while custom dirs outside the settings folder are preserved.
	outsideDir := filepath.Join(t.TempDir(), "external-bins")
	a.Preferences().SetString(PrefsDialogDirOpenBin, filepath.Join(custom, "bins"))
	a.Preferences().SetString(PrefsDialogDirOpenAS2, filepath.Join(custom, "bins"))
	a.Preferences().SetString(PrefsDialogDirPreset, custom)
	a.Preferences().SetString(PrefsDialogDirCompareBin, outsideDir)

	// A custom log folder override is preserved when changing settings folder.
	customLogs := filepath.Join(t.TempDir(), "my-logs")
	prefLogPath.set(customLogs)
	sw.logPath.SetText(customLogs)

	// Resetting settings folder restores the default while keeping the custom log folder.
	sw.applySettingsDir("")
	if got := a.Preferences().String(PrefsSettingsDir); got != "" {
		t.Fatalf("preference after reset = %q, want empty", got)
	}
	if got := sw.GetSettingsDir(); got != wantDefault {
		t.Fatalf("GetSettingsDir() after reset = %q, want %q", got, wantDefault)
	}
	if sw.settingsDir.Text != wantDefault {
		t.Fatalf("settingsDir label after reset = %q, want %q", sw.settingsDir.Text, wantDefault)
	}
	if sw.logPath.Text != customLogs {
		t.Fatalf("custom logPath = %q, want %q preserved", sw.logPath.Text, customLogs)
	}
	if got := a.Preferences().String(PrefsDialogDirOpenBin); got != "" {
		t.Fatalf("PrefsDialogDirOpenBin = %q, want cleared after settings dir change", got)
	}
	if got := a.Preferences().String(PrefsDialogDirOpenAS2); got != "" {
		t.Fatalf("PrefsDialogDirOpenAS2 = %q, want cleared after settings dir change", got)
	}
	if got := a.Preferences().String(PrefsDialogDirPreset); got != "" {
		t.Fatalf("PrefsDialogDirPreset = %q, want cleared after settings dir change", got)
	}
	if got := a.Preferences().String(PrefsDialogDirCompareBin); got != outsideDir {
		t.Fatalf("PrefsDialogDirCompareBin = %q, want %q preserved", got, outsideDir)
	}

	// Changing the log folder clears PrefsDialogDirOpenLog only when it pointed inside the old log folder.
	a.Preferences().SetString(PrefsDialogDirOpenLog, customLogs)
	sw.clearOpenLogDialogDirIfWithin(customLogs)
	if got := a.Preferences().String(PrefsDialogDirOpenLog); got != "" {
		t.Fatalf("PrefsDialogDirOpenLog = %q, want cleared after log folder change", got)
	}
	a.Preferences().SetString(PrefsDialogDirOpenLog, outsideDir)
	sw.clearOpenLogDialogDirIfWithin(customLogs)
	if got := a.Preferences().String(PrefsDialogDirOpenLog); got != outsideDir {
		t.Fatalf("PrefsDialogDirOpenLog = %q, want %q preserved when outside old log folder", got, outsideDir)
	}
}
