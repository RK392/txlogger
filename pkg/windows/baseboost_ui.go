package windows

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/tuningpack"
	"github.com/roffe/txlogger/pkg/widgets"
	"github.com/roffe/txlogger/pkg/widgets/livetune"
	"github.com/roffe/txlogger/pkg/widgets/matrixbuilder"
	"github.com/roffe/txlogger/pkg/widgets/multiwindow"
	"github.com/roffe/txlogger/pkg/widgets/settings"
)

// openBaseBoostCalibrator opens (or raises) the Base Boost Calibrator window
// for calibrating BoostCal.P_LimTab and BoostCal.I_LimTab via live SRAM
// base-boost pulls or offline CSV logs.
func (mw *MainWindow) openBaseBoostCalibrator() {
	const winTitle = "Calibrate Base Boost (P_LimTab & I_LimTab)"
	if w := mw.wm.HasWindow(winTitle); w != nil {
		mw.wm.Raise(w)
		return
	}
	if mw.fw == nil {
		mw.Error(fmt.Errorf("no binary loaded"))
		return
	}

	var origBytes []byte
	var err error
	if mw.filename != "" {
		origBytes, err = os.ReadFile(mw.filename)
	}
	if err != nil || len(origBytes) == 0 {
		if raw, ok := mw.fw.(interface{ Bytes() []byte }); ok {
			origBytes = append([]byte(nil), raw.Bytes()...)
		}
	}
	_, shadowFW, err := symbol.Load(mw.filename, append([]byte(nil), origBytes...), func(string) {})
	if err != nil {
		mw.Error(fmt.Errorf("failed to create shadow binary for Base Boost Calibrator: %w", err))
		return
	}

	// Writes are checked against the binary this window was opened with, even if
	// another one is loaded later.
	binVersion := t7BinVersion(origBytes)
	ramWriter := func() livetune.RAMWriter {
		if mw.dlc == nil {
			return nil
		}
		return ecuWriter{IClient: mw.dlc, binVersion: binVersion}
	}
	session := livetune.NewSession(mw.filename, origBytes, shadowFW, ramWriter(), mw.Log)

	var inner *multiwindow.InnerWindow
	bbw, err := livetune.NewBaseBoostWidget(livetune.BaseBoostWidgetConfig{
		Session:      session,
		Settings:     matrixbuilder.LoadTuningSettings(),
		ParentWindow: mw.Window,
		BinFilename:  mw.filename,
		IsActive: func() bool {
			wins := mw.wm.Windows()
			return inner != nil && len(wins) > 0 && wins[len(wins)-1] == inner
		},
		GetRAMWriter: ramWriter,
		OnSaveShadow: func(s *livetune.Session) {
			defaultDst := tuningpack.DefaultPatchedFilename(mw.filename, time.Now())
			widgets.SaveFileInDir(mw.openBinDir(), func(dst string) {
				mw.rememberOpenBinDir(dst)
				if err := s.SaveShadowBin(dst); err != nil {
					mw.Error(err)
					return
				}
				mw.Log("Saved Base Boost shadow binary to " + dst)
				dialog.ShowInformation("Shadow .bin Saved", "Saved flash-ready shadow binary:\n"+dst, mw)
			}, "Binary file", "bin", filepath.Base(defaultDst))
		},
		OnApplyToBin: func(pLimTab, iLimTab []float64) error {
			if mw.fw == nil {
				return fmt.Errorf("no binary loaded")
			}
			pSym := mw.fw.GetByName("BoostCal.P_LimTab")
			iSym := mw.fw.GetByName("BoostCal.I_LimTab")
			if pSym == nil || iSym == nil {
				return fmt.Errorf("binary missing BoostCal.P_LimTab or BoostCal.I_LimTab")
			}
			if err := pSym.SetData(pSym.EncodeFloat64s(pLimTab)); err != nil {
				return err
			}
			if err := iSym.SetData(iSym.EncodeFloat64s(iLimTab)); err != nil {
				return err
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
			mw.Log("Updated and saved BoostCal.P_LimTab and BoostCal.I_LimTab")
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
	})
	if err != nil {
		mw.Error(err)
		return
	}

	inner = multiwindow.NewInnerWindowWithIcon(winTitle, bbw, theme.MediaPlayIcon())
	inner.OnClose = bbw.Close
	mw.wm.Add(inner)
	mw.trackRestorer(bbw)
	inner.Resize(fyne.NewSize(1080, 740).Min(mw.wm.Size()))
}
