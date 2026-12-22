package windows

import (
	"os"
	"path/filepath"
	"testing"

	"fyne.io/fyne/v2/test"
	"github.com/roffe/txlogger/pkg/common"
	"github.com/roffe/txlogger/pkg/widgets/settings"
)

func TestDialogDirsDefaultAndStickyPerButton(t *testing.T) {
	settingsRoot := filepath.Join(t.TempDir(), "txlogger")
	common.SetSettingsDir(settingsRoot)
	t.Cleanup(func() { common.SetSettingsDir("") })

	a := test.NewApp()
	mw := &MainWindow{app: a}

	wantBins := filepath.Join(settingsRoot, "bins")
	wantSnaps := filepath.Join(settingsRoot, "snapshots")

	if got := mw.dialogDir(settings.PrefsDialogDirOpenBin, defaultBinDir); got != wantBins {
		t.Fatalf("initial openBin dir = %q, want %q", got, wantBins)
	}
	if got := mw.dialogDir(settings.PrefsDialogDirCompareBin, defaultBinDir); got != wantBins {
		t.Fatalf("initial compareBin dir = %q, want %q", got, wantBins)
	}
	if got := mw.dialogDir(settings.PrefsDialogDirExportSnap, defaultSnapshotsDir); got != wantSnaps {
		t.Fatalf("initial exportSnap dir = %q, want %q", got, wantSnaps)
	}
	if got := mw.dialogDir(settings.PrefsDialogDirImportSnap, defaultSnapshotsDir); got != wantSnaps {
		t.Fatalf("initial importSnap dir = %q, want %q", got, wantSnaps)
	}

	// Opening a log in a custom folder does not affect bin or compare buttons.
	customLogDir := t.TempDir()
	mw.rememberDialogDir(settings.PrefsDialogDirOpenLog, filepath.Join(customLogDir, "pull.t7l"))

	if got := mw.dialogDir(settings.PrefsDialogDirOpenLog, func() string { return filepath.Join(settingsRoot, "logs") }); got != customLogDir {
		t.Fatalf("openLog dir = %q, want %q", got, customLogDir)
	}
	if got := mw.dialogDir(settings.PrefsDialogDirOpenBin, defaultBinDir); got != wantBins {
		t.Fatalf("openBin dir after openLog = %q, want %q", got, wantBins)
	}

	// Open binary and compare symbols remember their own folders independently.
	customBinDir := t.TempDir()
	mw.rememberDialogDir(settings.PrefsDialogDirOpenBin, filepath.Join(customBinDir, "car.bin"))

	if got := mw.dialogDir(settings.PrefsDialogDirOpenBin, defaultBinDir); got != customBinDir {
		t.Fatalf("openBin dir = %q, want %q", got, customBinDir)
	}
	if got := mw.dialogDir(settings.PrefsDialogDirCompareBin, defaultBinDir); got != wantBins {
		t.Fatalf("compareBin dir = %q, want %q", got, wantBins)
	}

	// If a remembered directory is removed, fall back to the default subfolder.
	goneDir := filepath.Join(t.TempDir(), "deleted")
	if err := os.MkdirAll(goneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mw.rememberDialogDir(settings.PrefsDialogDirImportSnap, filepath.Join(goneDir, "patch.json"))
	if err := os.RemoveAll(goneDir); err != nil {
		t.Fatal(err)
	}
	if got := mw.dialogDir(settings.PrefsDialogDirImportSnap, defaultSnapshotsDir); got != wantSnaps {
		t.Fatalf("importSnap dir after removal = %q, want %q", got, wantSnaps)
	}
}

func TestToolDialogDirHelpersStayIsolated(t *testing.T) {
	settingsRoot := filepath.Join(t.TempDir(), "txlogger")
	common.SetSettingsDir(settingsRoot)
	t.Cleanup(func() { common.SetSettingsDir("") })

	a := test.NewApp()
	mw := &MainWindow{app: a}

	wantLogs := filepath.Join(settingsRoot, "logs")
	wantBins := filepath.Join(settingsRoot, "bins")
	wantSnaps := filepath.Join(settingsRoot, "snapshots")

	fuelUpdater := &mainWindowFuelUpdater{mw: mw}
	redAirUpdater := &mainWindowRedundantAirUpdater{mw: mw}

	// Tool log pickers default to logs/ even after opening bins or exporting patches.
	otherSnapDir := t.TempDir()
	otherBinDir := t.TempDir()
	mw.rememberDialogDir(settings.PrefsDialogDirExportSnap, filepath.Join(otherSnapDir, "patch.json"))
	mw.rememberOpenBinDir(filepath.Join(otherBinDir, "tune.bin"))

	if got := mw.openLogDir(); got != wantLogs {
		t.Fatalf("mw.openLogDir() = %q, want %q", got, wantLogs)
	}
	if got := fuelUpdater.OpenLogDir(); got != wantLogs {
		t.Fatalf("fuelUpdater.OpenLogDir() = %q, want %q", got, wantLogs)
	}
	if got := redAirUpdater.OpenLogDir(); got != wantLogs {
		t.Fatalf("redAirUpdater.OpenLogDir() = %q, want %q", got, wantLogs)
	}
	if got := redAirUpdater.ExportPatchDir(); got != otherSnapDir {
		t.Fatalf("redAirUpdater.ExportPatchDir() = %q, want %q", got, otherSnapDir)
	}

	// Picking a log in any tool updates the shared log dir without affecting bins, compare, AS2, snapshots, or presets.
	customLogDir := t.TempDir()
	redAirUpdater.RememberLogDir(filepath.Join(customLogDir, "pull.csv"))
	if got := fuelUpdater.OpenLogDir(); got != customLogDir {
		t.Fatalf("fuelUpdater.OpenLogDir() after remember = %q, want %q", got, customLogDir)
	}
	if got := mw.openBinDir(); got != otherBinDir {
		t.Fatalf("mw.openBinDir() = %q, want %q", got, otherBinDir)
	}
	if got := mw.dialogDir(settings.PrefsDialogDirCompareBin, defaultBinDir); got != wantBins {
		t.Fatalf("compareBin dir = %q, want %q", got, wantBins)
	}
	if got := mw.dialogDir(settings.PrefsDialogDirOpenAS2, defaultBinDir); got != wantBins {
		t.Fatalf("openAS2 dir = %q, want %q", got, wantBins)
	}
	if got := mw.presetDir(); got != settingsRoot {
		t.Fatalf("presetDir() = %q, want %q", got, settingsRoot)
	}
	if got := mw.dialogDir(settings.PrefsDialogDirImportSnap, defaultSnapshotsDir); got != wantSnaps {
		t.Fatalf("importSnap dir = %q, want %q", got, wantSnaps)
	}
}
