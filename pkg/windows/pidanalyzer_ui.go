package windows

import (
	"fmt"
	"os"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/widgets/livetune"
	"github.com/roffe/txlogger/pkg/widgets/matrixbuilder"
	"github.com/roffe/txlogger/pkg/widgets/multiwindow"
	"github.com/roffe/txlogger/pkg/widgets/settings"
)

// openBoostPIDAnalyzer opens (or raises) the offline log-based Boost PID
// Analyzer window for BoostCal.PMap, BoostCal.IMap, and BoostCal.DMap.
func (mw *MainWindow) openBoostPIDAnalyzer() {
	const winTitle = "Analyze Boost PID (PMap / IMap / DMap)"
	if w := mw.wm.HasWindow(winTitle); w != nil {
		mw.wm.Raise(w)
		return
	}
	if mw.fw == nil {
		mw.Error(fmt.Errorf("no binary loaded"))
		return
	}

	pw, err := livetune.NewPIDAnalyzerWidget(livetune.PIDAnalyzerWidgetConfig{
		GetFW: func() symbol.FirmwareFile {
			return mw.fw
		},
		GetBinFilename: func() string {
			return mw.filename
		},
		GetBinBytes: func() []byte {
			if mw.filename != "" {
				if raw, err := os.ReadFile(mw.filename); err == nil && len(raw) > 0 {
					return raw
				}
			}
			if raw, ok := mw.fw.(interface{ Bytes() []byte }); ok {
				return append([]byte(nil), raw.Bytes()...)
			}
			return nil
		},
		Settings:     matrixbuilder.LoadTuningSettings(),
		ParentWindow: mw.Window,
		OnApplyToBin: func(pMap, iMap, dMap []float64, updateP, updateI, updateD bool) error {
			if mw.fw == nil {
				return fmt.Errorf("no binary loaded")
			}
			var updated []string
			applyOne := func(name string, vals []float64, enabled bool) error {
				if !enabled {
					return nil
				}
				sym := mw.fw.GetByName(name)
				if sym == nil {
					return fmt.Errorf("binary missing %s", name)
				}
				if err := sym.SetData(sym.EncodeFloat64s(vals)); err != nil {
					return err
				}
				updated = append(updated, name)
				return nil
			}
			if err := applyOne("BoostCal.PMap", pMap, updateP); err != nil {
				return err
			}
			if err := applyOne("BoostCal.IMap", iMap, updateI); err != nil {
				return err
			}
			if err := applyOne("BoostCal.DMap", dMap, updateD); err != nil {
				return err
			}
			if len(updated) == 0 {
				return nil
			}
			if mw.filename != "" {
				if bak := mw.filename + ".bak"; !fileExists(bak) {
					if orig, err := os.ReadFile(mw.filename); err == nil {
						_ = os.WriteFile(bak, orig, 0o644)
					}
				}
				if err := mw.fw.Save(mw.filename); err != nil {
					return err
				}
			}
			mw.refreshOpenMapViewers(symbol.ECU_T7, "BoostCal.PIDXSP", "BoostCal.PIDYSP", updated)
			mw.Log("Updated and saved " + strings.Join(updated, ", "))
			return nil
		},
		OpenLogDir:     mw.openLogDir,
		RememberLogDir: mw.rememberOpenLogDir,
		ExportPatchDir: func() string {
			return mw.dialogDir(settings.PrefsDialogDirExportSnap, defaultSnapshotsDir)
		},
		RememberPatchDir: func(path string) {
			mw.rememberDialogDir(settings.PrefsDialogDirExportSnap, path)
		},
		Log: mw.Log,
	})
	if err != nil {
		mw.Error(err)
		return
	}

	inner := multiwindow.NewInnerWindowWithIcon(winTitle, pw, theme.SearchIcon())
	mw.wm.Add(inner)
	inner.Resize(fyne.NewSize(1080, 740).Min(mw.wm.Size()))
}
