package windows

import (
	"fmt"
	"os"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
	ra "github.com/roffe/txlogger/pkg/redundantair"
	"github.com/roffe/txlogger/pkg/widgets/multiwindow"
	rawidget "github.com/roffe/txlogger/pkg/widgets/redundantair"
	"github.com/roffe/txlogger/pkg/widgets/settings"
)

type mainWindowRedundantAirUpdater struct {
	mw *MainWindow
}

func (u *mainWindowRedundantAirUpdater) GetMapData() (*ra.MapData, error) {
	if u.mw.fw == nil {
		return nil, fmt.Errorf("no binary loaded")
	}
	var rawBin []byte
	if u.mw.filename != "" {
		rawBin, _ = os.ReadFile(u.mw.filename)
	}
	return ra.LoadMapFromFirmware(u.mw.fw, u.mw.filename, rawBin)
}

func (u *mainWindowRedundantAirUpdater) ApplyMap(zData []float64) error {
	if u.mw.fw == nil {
		return fmt.Errorf("no binary loaded")
	}
	symZ := u.mw.fw.GetByName(ra.TargetSymbolName)
	if symZ == nil {
		return fmt.Errorf("symbol %s not found", ra.TargetSymbolName)
	}
	if err := symZ.SetData(symZ.EncodeFloat64s(zData)); err != nil {
		return err
	}
	if u.mw.filename != "" {
		if bak := u.mw.filename + ".bak"; !fileExists(bak) {
			if orig, err := os.ReadFile(u.mw.filename); err == nil {
				_ = os.WriteFile(bak, orig, 0o644)
			}
		}
		if err := u.mw.fw.Save(u.mw.filename); err != nil {
			return err
		}
	}
	u.mw.Log("Updated and saved " + ra.TargetSymbolName)
	return nil
}

func (u *mainWindowRedundantAirUpdater) OpenLogDir() string {
	return u.mw.openLogDir()
}

func (u *mainWindowRedundantAirUpdater) RememberLogDir(path string) {
	u.mw.rememberOpenLogDir(path)
}

func (u *mainWindowRedundantAirUpdater) ExportPatchDir() string {
	return u.mw.dialogDir(settings.PrefsDialogDirExportSnap, defaultSnapshotsDir)
}

func (u *mainWindowRedundantAirUpdater) RememberPatchDir(path string) {
	u.mw.rememberDialogDir(settings.PrefsDialogDirExportSnap, path)
}

func (u *mainWindowRedundantAirUpdater) Log(msg string) {
	u.mw.Log(msg)
}

// openRedundantAirAdjuster opens (or raises) the standalone MAFCal.m_RedundantAirMap
// calibration window.
func (mw *MainWindow) openRedundantAirAdjuster() {
	const winTitle = "Adjust MAFCal.m_RedundantAirMap"
	if w := mw.wm.HasWindow(winTitle); w != nil {
		mw.wm.Raise(w)
		return
	}
	updater := &mainWindowRedundantAirUpdater{mw: mw}
	rw := rawidget.NewWidget(updater)
	inner := multiwindow.NewInnerWindowWithIcon(winTitle, rw, theme.GridIcon())
	mw.wm.Add(inner)
	inner.Resize(fyne.NewSize(1050, 750).Min(mw.wm.Size()))
}
