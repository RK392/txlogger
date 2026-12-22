package windows

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/roffe/txlogger/pkg/common"
	"github.com/roffe/txlogger/pkg/widgets/settings"
)

// dialogDir returns the starting directory for a file dialog button: the last
// folder chosen through that button (if it still exists on disk), or the
// button's default subfolder under the configured settings directory.
func (mw *MainWindow) dialogDir(prefKey string, defaultDir func() string) string {
	if mw.app != nil {
		if saved := strings.TrimSpace(mw.app.Preferences().String(prefKey)); saved != "" {
			cleaned := filepath.Clean(saved)
			if fi, err := os.Stat(cleaned); err == nil && fi.IsDir() {
				return cleaned
			}
		}
	}
	if defaultDir != nil {
		if d := strings.TrimSpace(defaultDir()); d != "" {
			return filepath.Clean(d)
		}
	}
	return ""
}

// rememberDialogDir records the folder containing filePath so future clicks of
// the same button reopen in that folder.
func (mw *MainWindow) rememberDialogDir(prefKey, filePath string) {
	if mw.app == nil || filePath == "" {
		return
	}
	dir := filepath.Dir(filePath)
	if dir != "" && dir != "." {
		mw.app.Preferences().SetString(prefKey, filepath.Clean(dir))
	}
}

func (mw *MainWindow) openLogDir() string {
	var def func() string
	if mw.settings != nil {
		def = mw.settings.GetLogPath
	} else {
		def = defaultLogDir
	}
	return mw.dialogDir(settings.PrefsDialogDirOpenLog, def)
}

func (mw *MainWindow) rememberOpenLogDir(filePath string) {
	mw.rememberDialogDir(settings.PrefsDialogDirOpenLog, filePath)
}

func (mw *MainWindow) openBinDir() string {
	return mw.dialogDir(settings.PrefsDialogDirOpenBin, defaultBinDir)
}

func (mw *MainWindow) rememberOpenBinDir(filePath string) {
	mw.rememberDialogDir(settings.PrefsDialogDirOpenBin, filePath)
}

func (mw *MainWindow) presetDir() string {
	return mw.dialogDir(settings.PrefsDialogDirPreset, defaultSettingsDir)
}

func (mw *MainWindow) rememberPresetDir(filePath string) {
	mw.rememberDialogDir(settings.PrefsDialogDirPreset, filePath)
}

func defaultLogDir() string {
	dir, _ := common.GetLogPath()
	return dir
}

func defaultBinDir() string {
	dir, _ := common.GetBinPath()
	return dir
}

func defaultSnapshotsDir() string {
	dir, _ := common.GetSnapshotsPath()
	return dir
}

func defaultSettingsDir() string {
	dir, _ := common.GetSettingsDir()
	return dir
}
