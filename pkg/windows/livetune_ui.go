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
)

// openLiveTune opens (or raises) the interactive Live Tune (Boost & Fuel) window.
func (mw *MainWindow) openLiveTune() {
	const winTitle = "Live Tune (Boost & Fuel)"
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
	// Clone into an independent shadow FirmwareFile so original_bin is never mutated.
	_, shadowFW, err := symbol.Load(mw.filename, append([]byte(nil), origBytes...), func(string) {})
	if err != nil {
		mw.Error(fmt.Errorf("failed to create shadow binary for Live Tune: %w", err))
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
	lt := livetune.NewWidget(livetune.WidgetConfig{
		Session:      session,
		Settings:     matrixbuilder.LoadTuningSettings(),
		ParentWindow: mw.Window,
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
				mw.Log("Saved Live Tune shadow binary to " + dst)
				dialog.ShowInformation("Shadow .bin Saved", "Saved flash-ready shadow binary:\n"+dst, mw)
			}, "Binary file", "bin", filepath.Base(defaultDst))
		},
	})

	inner = multiwindow.NewInnerWindowWithIcon(winTitle, lt, theme.MediaPlayIcon())
	inner.OnClose = lt.Close
	mw.wm.Add(inner)
	mw.trackRestorer(lt)
	inner.Resize(fyne.NewSize(1060, 760).Min(mw.wm.Size()))
}
