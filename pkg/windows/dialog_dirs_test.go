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
