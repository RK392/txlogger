package windows

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/roffe/txlogger/pkg/common"
)

// dialogDir returns the starting directory for a file dialog button: the last
// folder chosen through that button (if it still exists on disk), or the
// button's default subfolder under the configured settings directory.
func (mw *MainWindow) dialogDir(prefKey string, defaultDir func() string) string {
	if mw.app != nil {
		if saved := strings.TrimSpace(mw.app.Preferences().String(prefKey)); saved != "" {
			if fi, err := os.Stat(saved); err == nil && fi.IsDir() {
				return saved
			}
		}
	}
	if defaultDir != nil {
		return defaultDir()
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
		mw.app.Preferences().SetString(prefKey, dir)
	}
}

func defaultBinDir() string {
	dir, _ := common.GetBinPath()
	return dir
}

func defaultSnapshotsDir() string {
	dir, _ := common.GetSnapshotsPath()
	return dir
}
