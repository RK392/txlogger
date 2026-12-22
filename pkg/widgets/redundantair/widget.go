// Package redundantair provides the standalone txlogger GUI window for
// calibrating Trionic 7 MAFCal.m_RedundantAirMap from one or more log files.
package redundantair

import (
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/roffe/txlogger/pkg/colors"
	ra "github.com/roffe/txlogger/pkg/redundantair"
	"github.com/roffe/txlogger/pkg/tuningpack"
	"github.com/roffe/txlogger/pkg/widgets"
	"github.com/roffe/txlogger/pkg/widgets/mapviewer"
	"github.com/roffe/txlogger/pkg/widgets/progressmodal"
)

// Updater bridges the standalone RedundantAirMap widget to the host application's
// loaded T7 binary and dialog directory preferences.
type Updater interface {
	GetMapData() (*ra.MapData, error)
	ApplyMap(zData []float64) error
	ExportPatchDir() string
	RememberPatchDir(path string)
	Log(msg string)
}

type logDirProvider interface {
	OpenLogDir() string
	RememberLogDir(path string)
}

// Widget is the standalone interactive window widget for calibrating
// MAFCal.m_RedundantAirMap. It is completely independent of FuelAdjusterWidget.
type Widget struct {
	widget.BaseWidget
	updater  Updater
	mapData  *ra.MapData
	logFiles []ra.LogFile
	settings ra.Settings
	result   *ra.Result

	// UI widgets
	logsSummaryLbl   *widget.Label
	smoothSlider     *widget.Slider
	smoothLbl        *widget.Label
	statsLbl         *widget.Label
	rejectSummaryLbl *widget.Label
	warningLbl       *widget.Label
	cellInfoLbl      *widget.Label
	statusLbl        *widget.Label
	reportLbl        *widget.Label

	currentViewer *mapviewer.MapViewer
	previewViewer *mapviewer.MapViewer
	diffViewer    *mapviewer.MapViewer
	tabs          *container.AppTabs
	content       fyne.CanvasObject
}

// NewWidget creates a standalone MAFCal.m_RedundantAirMap calibration widget.
func NewWidget(updater Updater) *Widget {
	w := &Widget{
		updater:  updater,
		settings: ra.LoadSettings(),
	}
	w.mapData = w.loadMapData()
	w.ExtendBaseWidget(w)
	w.buildUI()
	w.recalculate()
	return w
}

func (w *Widget) loadMapData() *ra.MapData {
	if w.updater != nil {
		if m, err := w.updater.GetMapData(); err == nil && m != nil {
			return m
		}
	}
	size := len(ra.DefaultNEngXSP) * len(ra.DefaultLoadYSP)
	vals := make([]float64, size)
	for r, p := range ra.DefaultLoadYSP {
		for c := range ra.DefaultNEngXSP {
			vals[r*len(ra.DefaultNEngXSP)+c] = p * 500.0
		}
	}
	return &ra.MapData{
		XAxis:           append([]float64(nil), ra.DefaultNEngXSP...),
		YAxis:           append([]float64(nil), ra.DefaultLoadYSP...),
		Values:          vals,
		TEngineSP:       append([]float64(nil), ra.DefaultTEngineSP...),
		ConstTEngineTab: append([]float64(nil), ra.DefaultConstTEngTab...),
		TAirInlSP:       append([]float64(nil), ra.DefaultTAirInlSP...),
		ConstTAirInlTab: append([]float64(nil), ra.DefaultConstTAirInTab...),
	}
}

// AddLogFiles appends parsed logs and recalculates the proposed map.
func (w *Widget) AddLogFiles(files ...ra.LogFile) {
	if len(files) == 0 {
		return
	}
	w.logFiles = append(w.logFiles, files...)
	w.refreshLogsSummary()
	w.recalculate()
}

// ClearLogs removes all loaded log files and resets previews.
func (w *Widget) ClearLogs() {
	w.logFiles = nil
	w.refreshLogsSummary()
	w.recalculate()
}

func (w *Widget) buildUI() {
	addLogsBtn := widget.NewButtonWithIcon("Add Log(s)...", theme.FolderOpenIcon(), func() {
		w.openLogDialog()
	})
	addLogsBtn.Importance = widget.HighImportance

	clearLogsBtn := widget.NewButtonWithIcon("Clear", theme.ContentClearIcon(), func() {
		w.ClearLogs()
		w.statusLbl.SetText("Cleared loaded logs")
	})

	reloadBinBtn := widget.NewButtonWithIcon("Reload Bin", theme.ViewRefreshIcon(), func() {
		w.mapData = w.loadMapData()
		w.syncViewerAxes()
		w.recalculate()
		w.statusLbl.SetText("Reloaded MAFCal.m_RedundantAirMap from active binary")
	})

	w.logsSummaryLbl = widget.NewLabel("")
	w.logsSummaryLbl.Truncation = fyne.TextTruncateEllipsis
	w.refreshLogsSummary()

	w.smoothSlider = widget.NewSlider(0, 100)
	w.smoothSlider.Step = 5
	w.smoothSlider.Value = w.settings.Smoothing * 100.0
	w.smoothLbl = widget.NewLabel(fmt.Sprintf("%.0f%%", w.settings.Smoothing*100.0))
	w.smoothSlider.OnChanged = func(v float64) {
		w.settings.Smoothing = v / 100.0
		w.smoothLbl.SetText(fmt.Sprintf("%.0f%%", v))
		w.recalculate()
	}

	settingsBtn := widget.NewButtonWithIcon("Settings", theme.SettingsIcon(), func() {
		ShowSettingsDialog(w.parentWindow(), w.settings, func(updated ra.Settings) {
			w.settings = updated
			w.smoothSlider.SetValue(updated.Smoothing * 100.0)
			w.smoothLbl.SetText(fmt.Sprintf("%.0f%%", updated.Smoothing*100.0))
			w.recalculate()
			w.statusLbl.SetText("Saved RedundantAirMap calibration settings and recalculated")
		})
	})

	w.statsLbl = widget.NewLabel("")
	w.rejectSummaryLbl = widget.NewLabel("")
	w.rejectSummaryLbl.Wrapping = fyne.TextWrapWord
	w.warningLbl = widget.NewLabel("")
	w.warningLbl.Wrapping = fyne.TextWrapWord
	w.warningLbl.Importance = widget.WarningImportance
	w.warningLbl.Hide()

	w.cellInfoLbl = widget.NewLabel("Click a cell to inspect Valid n, Median Ratio, and Before vs. After error")
	w.statusLbl = widget.NewLabel("Ready — load one or more logs (ideally recorded with the Tune RedundantAir preset)")

	smoothBar := container.NewBorder(nil, nil, widget.NewLabel("Smoothing:"), w.smoothLbl, w.smoothSlider)
	row1 := container.NewBorder(nil, nil,
		container.NewHBox(addLogsBtn, clearLogsBtn, reloadBinBtn),
		nil,
		w.logsSummaryLbl,
	)
	row2 := container.NewHBox(
		settingsBtn,
		container.NewGridWrap(fyne.NewSize(260, 36), smoothBar),
		layout.NewSpacer(),
		w.statsLbl,
	)

	topControls := container.NewVBox(
		row1,
		row2,
		w.rejectSummaryLbl,
		w.warningLbl,
		w.cellInfoLbl,
	)

	// Map viewers (X = RPM n_EngXSP, Y = LoadPointer bar LoadYSP, Z = Airmass mg/c)
	w.buildViewers()

	// Tab 4: Monospace Diagnostics & Hit Counts report
	w.reportLbl = widget.NewLabel("")
	w.reportLbl.TextStyle = fyne.TextStyle{Monospace: true}
	copyReportBtn := widget.NewButtonWithIcon("Copy Diagnostic Report", theme.ContentCopyIcon(), func() {
		w.copyToClipboard(w.reportLbl.Text, "Copied diagnostic report to clipboard")
	})
	diagTab := container.NewBorder(
		container.NewHBox(layout.NewSpacer(), copyReportBtn),
		nil, nil, nil,
		container.NewScroll(w.reportLbl),
	)

	w.tabs = container.NewAppTabs(
		container.NewTabItemWithIcon("Current Map", theme.DocumentIcon(), w.currentViewer),
		container.NewTabItemWithIcon("Preview "+ra.TargetSymbolName, theme.GridIcon(), w.previewViewer),
		container.NewTabItemWithIcon("Δ Difference (New - Current)", theme.ViewRefreshIcon(), w.diffViewer),
		container.NewTabItemWithIcon("Diagnostics & Hit Counts", theme.InfoIcon(), diagTab),
	)
	w.tabs.SelectIndex(1)

	exportPatchBtn := widget.NewButtonWithIcon("Export Patch JSON...", theme.DownloadIcon(), func() {
		w.exportPatchDialog()
	})
	copyT7Btn := widget.NewButtonWithIcon("Copy T7Suite String", theme.ContentCopyIcon(), func() {
		if w.result == nil {
			return
		}
		str := ra.FormatT7SuiteString(w.result.NewValues, w.mapData.Cols(), w.mapData.Rows())
		w.copyToClipboard(str, "Copied "+ra.TargetSymbolName+" to clipboard (txlogger/T7Suite format)")
	})
	applyBtn := widget.NewButtonWithIcon("Apply to "+ra.TargetSymbolName, theme.DocumentSaveIcon(), func() {
		w.applyToMap()
	})
	applyBtn.Importance = widget.HighImportance

	bottomBar := container.NewBorder(nil, nil,
		w.statusLbl,
		container.NewHBox(exportPatchBtn, copyT7Btn, applyBtn),
	)

	w.content = container.NewBorder(topControls, bottomBar, nil, nil, w.tabs)
}

func (w *Widget) buildViewers() {
	n := len(w.mapData.Values)
	curCfg := &mapviewer.Config{
		Name:           "Current MAFCal.m_RedundantAirMap",
		XData:          append([]float64(nil), w.mapData.XAxis...),
		YData:          append([]float64(nil), w.mapData.YAxis...),
		ZData:          append([]float64(nil), w.mapData.Values...),
		XPrecision:     0,
		YPrecision:     2,
		ZPrecision:     0,
		XLabel:         "Engine Speed (RPM)",
		YLabel:         "LoadPointer (bar)",
		ZLabel:         "Airmass (mg/c)",
		Editable:       false,
		ColorblindMode: colors.ModeNormal,
		OnSelectCell:   w.onSelectCell,
	}
	w.currentViewer, _ = mapviewer.New(curCfg)

	prevCfg := &mapviewer.Config{
		Name:           "Preview MAFCal.m_RedundantAirMap",
		XData:          append([]float64(nil), w.mapData.XAxis...),
		YData:          append([]float64(nil), w.mapData.YAxis...),
		ZData:          make([]float64, n),
		XPrecision:     0,
		YPrecision:     2,
		ZPrecision:     0,
		XLabel:         "Engine Speed (RPM)",
		YLabel:         "LoadPointer (bar)",
		ZLabel:         "Airmass (mg/c)",
		Editable:       false,
		ColorblindMode: colors.ModeNormal,
		OnSelectCell:   w.onSelectCell,
	}
	w.previewViewer, _ = mapviewer.New(prevCfg)

	diffCfg := &mapviewer.Config{
		Name:           "Δ Difference (New - Current)",
		XData:          append([]float64(nil), w.mapData.XAxis...),
		YData:          append([]float64(nil), w.mapData.YAxis...),
		ZData:          make([]float64, n),
		XPrecision:     0,
		YPrecision:     2,
		ZPrecision:     0,
		XLabel:         "Engine Speed (RPM)",
		YLabel:         "LoadPointer (bar)",
		ZLabel:         "Δ Airmass (mg/c)",
		Editable:       false,
		ColorblindMode: colors.ModeNormal,
		OnSelectCell:   w.onSelectCell,
	}
	w.diffViewer, _ = mapviewer.New(diffCfg)
}

func (w *Widget) syncViewerAxes() {
	if w.mapData == nil {
		return
	}
	w.buildViewers()
	if w.tabs != nil && len(w.tabs.Items) >= 3 {
		w.tabs.Items[0].Content = w.currentViewer
		w.tabs.Items[1].Content = w.previewViewer
		w.tabs.Items[2].Content = w.diffViewer
		w.tabs.Refresh()
	}
}

func (w *Widget) recalculate() {
	if w.mapData == nil {
		return
	}
	res, err := ra.Calibrate(w.mapData, w.logFiles, w.settings)
	if err != nil {
		w.statusLbl.SetText("Calibration error: " + err.Error())
		return
	}
	w.result = res

	updatedMask := make([]bool, len(res.Cells))
	for i, cd := range res.Cells {
		updatedMask[i] = cd.Updated
	}

	if w.currentViewer != nil {
		w.currentViewer.SetRegionBorder(updatedMask)
		_ = w.currentViewer.SetZData(res.OldValues)
		w.currentViewer.Refresh()
	}
	if w.previewViewer != nil {
		w.previewViewer.SetRegionBorder(updatedMask)
		_ = w.previewViewer.SetZData(res.NewValues)
		w.previewViewer.Refresh()
	}
	if w.diffViewer != nil {
		w.diffViewer.SetRegionBorder(updatedMask)
		_ = w.diffViewer.SetZData(res.Difference)
		w.diffViewer.Refresh()
	}
	if w.reportLbl != nil {
		w.reportLbl.SetText(ra.FormatReport(w.mapData, res))
	}

	if len(w.logFiles) == 0 {
		w.rejectSummaryLbl.SetText("Load one or more log files using \"Add Log(s)...\" to compute MAFCal.m_RedundantAirMap adjustments")
	} else {
		rej := res.Rejections
		accNote := "Before/After: n/a"
		if res.BeforeMetrics.SampleCount > 0 {
			accNote = fmt.Sprintf("Med |Err|: %.1f -> %.1f mg/c (RMSE: %.1f -> %.1f)",
				res.BeforeMetrics.MedianAbsMgC, res.AfterMetrics.MedianAbsMgC,
				res.BeforeMetrics.RMSEMgC, res.AfterMetrics.RMSEMgC)
		}
		lpSrc := "Direct LoadPointer"
		if res.UsedReconstructedLP > 0 && res.UsedDirectLoadPtr == 0 {
			lpSrc = "Reconstructed LoadPointer"
		} else if res.UsedReconstructedLP > 0 && res.UsedDirectLoadPtr > 0 {
			lpSrc = "Mixed LoadPointer"
		}
		w.rejectSummaryLbl.SetText(fmt.Sprintf(
			"Valid: %d/%d | Rej -> Deriv:%d, FCut:%d, Trans:%d, BPV:%d, Purge:%d, Temp:%d, Clamped:%d | %s | %s (%s)",
			rej.ValidRows, rej.TotalRows,
			rej.DerivRejected, rej.FCutRejected, rej.TransFlagRej, rej.BypassSettleRej,
			rej.PurgeRejected, rej.TempRejected,
			rej.ClampedAboveLoad+rej.ClampedBelowLoad+rej.ClampedOutOfRPM,
			accNote, lpSrc, w.settings.AggregationMethod,
		))
	}

	w.statsLbl.SetText(fmt.Sprintf("%s | Updated: %d | Skipped: %d | Avg |Δ|: %.1f mg/c",
		ra.TargetSymbolName, res.UpdatedCells, res.SkippedCells, res.AvgAbsDeltaMgC))

	if len(res.Warnings) > 0 {
		w.warningLbl.SetText("⚠ " + strings.Join(res.Warnings, " | "))
		w.warningLbl.Show()
	} else {
		w.warningLbl.SetText("")
		w.warningLbl.Hide()
	}
}

func (w *Widget) onSelectCell(idx int) {
	if w.result == nil || idx < 0 || idx >= len(w.result.Cells) {
		return
	}
	cd := w.result.Cells[idx]
	status := "SKIPPED (n < min)"
	if cd.Updated {
		status = "UPDATED"
		if cd.MonotonicAdjusted {
			status += " [Monotonicity Adjusted]"
		} else if cd.StepClamped {
			status += " [Step Clamped]"
		}
	}
	if cd.ValidSamples == 0 {
		w.cellInfoLbl.SetText(fmt.Sprintf(
			"Cell [%.2f bar, %.0f RPM] | Valid n: 0 | Current: %.0f mg/c | %s",
			cd.LoadBar, cd.RPM, cd.CurrentVal, status,
		))
		return
	}
	w.cellInfoLbl.SetText(fmt.Sprintf(
		"Cell [%.2f bar, %.0f RPM] | Valid n: %d | %.0f -> %.0f mg/c (%+.0f / %+.1f%%) | Ratio: %.3f | Med Err: %+.1f -> %+.1f mg/c | %s",
		cd.LoadBar, cd.RPM, cd.ValidSamples,
		cd.CurrentVal, cd.NewVal, cd.Delta, cd.DeltaPct,
		cd.MedianRatio, cd.MedianErrBeforeMgC, cd.MedianErrAfterMgC, status,
	))
}

func (w *Widget) refreshLogsSummary() {
	if w.logsSummaryLbl == nil {
		return
	}
	if len(w.logFiles) == 0 {
		w.logsSummaryLbl.SetText("No logs loaded — click \"Add Log(s)...\" to load one or more .csv/.t7l/.bpl logs")
		return
	}
	totalRows := 0
	names := make([]string, 0, len(w.logFiles))
	for _, f := range w.logFiles {
		totalRows += f.N
		if f.Name != "" {
			names = append(names, f.Name)
		}
	}
	w.logsSummaryLbl.SetText(fmt.Sprintf("%d log(s) loaded (%d rows): %s", len(w.logFiles), totalRows, strings.Join(names, ", ")))
}

func (w *Widget) openLogDialog() {
	dir := ""
	if p, ok := w.updater.(logDirProvider); ok {
		dir = p.OpenLogDir()
	}
	widgets.SelectFilesInDir(dir, func(readers []fyne.URIReadCloser) {
		if len(readers) > 0 {
			if p, ok := w.updater.(logDirProvider); ok {
				p.RememberLogDir(readers[0].URI().Path())
			}
		}
		var c fyne.Canvas
		if app := fyne.CurrentApp(); app != nil && app.Driver() != nil {
			c = app.Driver().CanvasForObject(w)
			if c == nil {
				if wins := app.Driver().AllWindows(); len(wins) > 0 {
					c = wins[0].Canvas()
				}
			}
		}
		var pm *progressmodal.ProgressModal
		if c != nil {
			pm = progressmodal.New(c, fmt.Sprintf("Parsing %d log file(s)...", len(readers)))
			pm.Show()
		}

		go func() {
			var parsed []ra.LogFile
			failed := 0
			for _, r := range readers {
				name := r.URI().Name()
				lf, err := ra.LoadLogReader(name, r)
				r.Close()
				if err != nil {
					log.Println("redundantair:", err)
					failed++
					continue
				}
				parsed = append(parsed, lf)
			}
			fyne.Do(func() {
				if pm != nil {
					pm.Hide()
				}
				if len(parsed) > 0 {
					w.AddLogFiles(parsed...)
				}
				if failed > 0 {
					w.statusLbl.SetText(fmt.Sprintf("Loaded %d log(s), %d failed", len(parsed), failed))
				} else if len(parsed) > 0 {
					w.statusLbl.SetText(fmt.Sprintf("Loaded %d log(s) (%d total loaded)", len(parsed), len(w.logFiles)))
				}
			})
		}()
	}, "Log file", "csv", "t7l", "t5l", "t8l", "bpl")
}

func (w *Widget) exportPatchDialog() {
	if w.result == nil || w.mapData == nil {
		w.statusLbl.SetText("Nothing to export")
		return
	}
	patch, err := ra.BuildPatch(w.mapData, w.result, "")
	if err != nil {
		w.statusLbl.SetText("Patch build error: " + err.Error())
		return
	}
	stem := "redundant_air"
	if w.mapData.BinFilename != "" {
		stem = strings.TrimSuffix(filepath.Base(w.mapData.BinFilename), filepath.Ext(w.mapData.BinFilename))
	}
	defaultName := fmt.Sprintf("patch_%s_RedundantAir_%s.json", stem, time.Now().Format("20060102_150405"))
	dir := ""
	if w.updater != nil {
		dir = w.updater.ExportPatchDir()
	}
	widgets.SaveFileInDir(dir, func(dst string) {
		if w.updater != nil {
			w.updater.RememberPatchDir(dst)
		}
		if err := tuningpack.WriteTuningPatch(dst, patch); err != nil {
			w.statusLbl.SetText("Export error: " + err.Error())
			return
		}
		msg := fmt.Sprintf("Exported tuningpack patch (%d updated cells) to %s", w.result.UpdatedCells, dst)
		w.statusLbl.SetText(msg)
		if w.updater != nil {
			w.updater.Log(msg)
		}
	}, "Tuning Patch JSON", "json", defaultName)
}

func (w *Widget) applyToMap() {
	if w.updater == nil || w.result == nil {
		w.statusLbl.SetText("No active ECU binary connection to update " + ra.TargetSymbolName)
		return
	}
	if w.result.CircularDataSuspected || (w.mapData != nil && w.mapData.MAFDisabled) {
		if parent := w.parentWindow(); parent != nil {
			dialog.ShowConfirm(
				"Circular / MAF-Disabled Data Detected",
				"The loaded binary or log indicates MAF fallback / circular data (MAF.m_AirInlet == MAF.m_AirFromp_AirInlet). Apply anyway?",
				func(ok bool) {
					if ok {
						w.doApply()
					}
				},
				parent,
			)
			return
		}
	}
	w.doApply()
}

func (w *Widget) doApply() {
	if err := w.updater.ApplyMap(w.result.NewValues); err != nil {
		w.statusLbl.SetText("Error updating " + ra.TargetSymbolName + ": " + err.Error())
		return
	}
	w.mapData = w.loadMapData()
	w.recalculate()
	w.statusLbl.SetText(fmt.Sprintf("Successfully applied %d updated cells to %s!", w.result.UpdatedCells, ra.TargetSymbolName))
}

func (w *Widget) copyToClipboard(text, successMsg string) {
	if app := fyne.CurrentApp(); app != nil && app.Driver() != nil {
		if wins := app.Driver().AllWindows(); len(wins) > 0 {
			wins[0].Clipboard().SetContent(text)
			w.statusLbl.SetText(successMsg)
			return
		}
	}
	w.statusLbl.SetText("Failed to access system clipboard")
}

func (w *Widget) parentWindow() fyne.Window {
	if app := fyne.CurrentApp(); app != nil && app.Driver() != nil {
		if wins := app.Driver().AllWindows(); len(wins) > 0 {
			return wins[0]
		}
	}
	return nil
}

// CreateRenderer implements fyne.Widget.
func (w *Widget) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(w.content)
}
