package livetune

import (
	"encoding/json"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/widgets"
	"github.com/roffe/txlogger/pkg/widgets/matrixbuilder"
)

var _ fyne.Widget = (*PIDAnalyzerWidget)(nil)

// PIDAnalyzerWidgetConfig bridges PIDAnalyzerWidget to the loaded binary and
// MainWindow file-dialog preferences.
type PIDAnalyzerWidgetConfig struct {
	GetFW            func() symbol.FirmwareFile
	GetBinBytes      func() []byte
	GetBinFilename   func() string
	Settings         matrixbuilder.TuningSettings
	ParentWindow     fyne.Window
	OnApplyToBin     func(pMap, iMap, dMap []float64, updateP, updateI, updateD bool) error
	OpenLogDir       func() string
	RememberLogDir   func(path string)
	ExportPatchDir   func() string
	RememberPatchDir func(path string)
	Log              func(msg string)
}

// PIDAnalyzerWidget is an offline log-based analyzer and bounded advisor for
// Trionic 7 BoostCal.PMap, BoostCal.IMap, and BoostCal.DMap.
type PIDAnalyzerWidget struct {
	widget.BaseWidget

	cfg   PIDAnalyzerWidgetConfig
	piCfg PIDAnalyzerConfig
	gate  GearGateConfig

	mu         sync.Mutex
	mapData    *PIDMapData
	samples    []PIDLogSample
	loadedLogs []string
	result     PIDAnalysisResult

	// UI widgets
	bannerBg         *canvas.Rectangle
	bannerText       *canvas.Text
	logsSummaryLbl   *widget.Label
	ovThreshEntry    *widget.Entry
	regWarnEntry     *widget.Entry
	maxStepEntry     *widget.Entry
	smoothSlider     *widget.Slider
	smoothLbl        *widget.Label
	allowDMapCheck   *widget.Check
	exclSlipCheck    *widget.Check
	exclKnockCheck   *widget.Check
	reportLbl        *widget.Label
	pullsLbl         *widget.Label
	pDiffLbl         *widget.Label
	iDiffLbl         *widget.Label
	dDiffLbl         *widget.Label
	statusLbl        *widget.Label
	applyBinBtn      *widget.Button
	exportPatchBtn   *widget.Button
	content          fyne.CanvasObject
}

// NewPIDAnalyzerWidget constructs the Boost PID Analyzer window widget.
func NewPIDAnalyzerWidget(cfg PIDAnalyzerWidgetConfig) (*PIDAnalyzerWidget, error) {
	if cfg.GetFW == nil || cfg.GetFW() == nil {
		return nil, fmt.Errorf("no binary loaded")
	}
	fw := cfg.GetFW()
	md, err := LoadPIDMapData(fw)
	if err != nil {
		return nil, err
	}
	piCfg := DefaultPIDAnalyzerConfig()
	if cfg.Settings.KnockRetardThreshold < 0 {
		piCfg.KnockThresholdDeg = cfg.Settings.KnockRetardThreshold
	}

	w := &PIDAnalyzerWidget{
		cfg:     cfg,
		piCfg:   piCfg,
		gate:    LoadGearGateFromBin(fw, cfg.Settings),
		mapData: md,
	}
	w.result = AnalyzeBoostPID(md, nil, piCfg, w.gate)
	w.ExtendBaseWidget(w)
	w.buildUI()
	w.refreshUI()
	return w, nil
}

func (w *PIDAnalyzerWidget) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(w.content)
}

// AddSamples appends pre-parsed PIDLogSamples and recalculates (also used by tests).
func (w *PIDAnalyzerWidget) AddSamples(filename string, samples []PIDLogSample) {
	w.mu.Lock()
	w.samples = append(w.samples, samples...)
	if filename != "" {
		w.loadedLogs = append(w.loadedLogs, filepath.Base(filename))
	}
	w.mu.Unlock()
	w.recalculate()
}

func (w *PIDAnalyzerWidget) buildUI() {
	// Status banner (dark-theme matching BaseBoostWidget & LiveTune)
	w.bannerBg = canvas.NewRectangle(color.RGBA{34, 42, 56, 255})
	w.bannerBg.CornerRadius = 6
	w.bannerBg.SetMinSize(fyne.NewSize(0, 36))
	w.bannerText = canvas.NewText("Load one or more Tune Boost CSV logs to analyze overshoot, hunting, and RegMap readiness.", color.RGBA{225, 232, 245, 255})
	w.bannerText.TextStyle = fyne.TextStyle{Bold: true}
	w.bannerText.TextSize = 13
	banner := container.NewStack(w.bannerBg, container.NewPadded(w.bannerText))

	// Top log controls
	addLogsBtn := widget.NewButtonWithIcon("Add Log(s)...", theme.FolderOpenIcon(), w.openLogDialog)
	addLogsBtn.Importance = widget.HighImportance

	clearBtn := widget.NewButtonWithIcon("Clear", theme.ContentClearIcon(), func() {
		w.mu.Lock()
		w.samples = nil
		w.loadedLogs = nil
		w.mu.Unlock()
		w.recalculate()
		w.setStatus("Cleared loaded logs.")
	})

	reloadBinBtn := widget.NewButtonWithIcon("Reload Bin", theme.ViewRefreshIcon(), func() {
		if w.cfg.GetFW == nil || w.cfg.GetFW() == nil {
			return
		}
		fw := w.cfg.GetFW()
		md, err := LoadPIDMapData(fw)
		if err != nil {
			if w.cfg.ParentWindow != nil {
				dialog.ShowError(err, w.cfg.ParentWindow)
			}
			return
		}
		w.mu.Lock()
		w.mapData = md
		w.gate = LoadGearGateFromBin(fw, w.cfg.Settings)
		w.mu.Unlock()
		w.recalculate()
		w.setStatus("Reloaded BoostCal.PMap / IMap / DMap from active binary.")
	})

	w.logsSummaryLbl = widget.NewLabel("No logs loaded")
	w.logsSummaryLbl.Truncation = fyne.TextTruncateEllipsis

	topBar := container.NewBorder(nil, nil,
		container.NewHBox(addLogsBtn, clearBtn, reloadBinBtn),
		nil,
		w.logsSummaryLbl,
	)

	// Parameter controls
	w.ovThreshEntry = widget.NewEntry()
	w.ovThreshEntry.SetText(fmt.Sprintf("%.0f", w.piCfg.OvershootThreshMgC))
	w.ovThreshEntry.OnSubmitted = func(string) { w.applyEntriesAndRecalc() }

	w.regWarnEntry = widget.NewEntry()
	w.regWarnEntry.SetText(fmt.Sprintf("%.1f", w.piCfg.MaxRegMapIFacWarnPct))
	w.regWarnEntry.OnSubmitted = func(string) { w.applyEntriesAndRecalc() }

	w.maxStepEntry = widget.NewEntry()
	w.maxStepEntry.SetText(fmt.Sprintf("%.0f", w.piCfg.MaxStepPct))
	w.maxStepEntry.OnSubmitted = func(string) { w.applyEntriesAndRecalc() }

	w.smoothSlider = widget.NewSlider(10, 100)
	w.smoothSlider.Step = 5
	w.smoothSlider.Value = w.piCfg.Smoothing * 100
	w.smoothLbl = widget.NewLabel(fmt.Sprintf("%.0f%%", w.piCfg.Smoothing*100))
	w.smoothSlider.OnChanged = func(v float64) {
		w.mu.Lock()
		w.piCfg.Smoothing = v / 100.0
		w.mu.Unlock()
		w.smoothLbl.SetText(fmt.Sprintf("%.0f%%", v))
		w.recalculate()
	}

	w.allowDMapCheck = widget.NewCheck("Allow DMap Braking (>=3000 RPM)", func(on bool) {
		w.mu.Lock()
		w.piCfg.AllowDMapBraking = on
		w.mu.Unlock()
		w.recalculate()
	})
	w.allowDMapCheck.Checked = w.piCfg.AllowDMapBraking

	w.exclSlipCheck = widget.NewCheck("Exclude Slip / Limiter Pulls", func(on bool) {
		w.mu.Lock()
		w.piCfg.ExcludeSlipOrLimited = on
		w.mu.Unlock()
		w.recalculate()
	})
	w.exclSlipCheck.Checked = w.piCfg.ExcludeSlipOrLimited

	w.exclKnockCheck = widget.NewCheck("Exclude Knocked Pulls", func(on bool) {
		w.mu.Lock()
		w.piCfg.ExcludeKnockedPulls = on
		w.mu.Unlock()
		w.recalculate()
	})
	w.exclKnockCheck.Checked = w.piCfg.ExcludeKnockedPulls

	recalcBtn := widget.NewButtonWithIcon("Recalculate", theme.ViewRefreshIcon(), w.applyEntriesAndRecalc)

	entryBox := func(label string, e *widget.Entry, minW float32) fyne.CanvasObject {
		bg := canvas.NewRectangle(color.Transparent)
		bg.SetMinSize(fyne.NewSize(minW, 0))
		return container.NewHBox(widget.NewLabel(label), container.NewStack(bg, e))
	}

	paramRow1 := container.NewBorder(
		nil, nil,
		container.NewHBox(
			entryBox("Overshoot > (mg/c):", w.ovThreshEntry, 58),
			entryBox("RegMap IFac Warn (%):", w.regWarnEntry, 54),
			entryBox("Max Step (%):", w.maxStepEntry, 52),
			widget.NewLabel("Smoothing:"),
		),
		container.NewHBox(w.smoothLbl, recalcBtn),
		w.smoothSlider,
	)
	paramRow2 := container.NewHBox(w.allowDMapCheck, w.exclSlipCheck, w.exclKnockCheck)

	// Tabbed monospace views
	makeMonoScroll := func() (*widget.Label, fyne.CanvasObject) {
		lbl := widget.NewLabel("")
		lbl.TextStyle = fyne.TextStyle{Monospace: true}
		lbl.Wrapping = fyne.TextWrapOff
		return lbl, container.NewScroll(lbl)
	}
	var reportScroll, pullsScroll, pScroll, iScroll, dScroll fyne.CanvasObject
	w.reportLbl, reportScroll = makeMonoScroll()
	w.pullsLbl, pullsScroll = makeMonoScroll()
	w.pDiffLbl, pScroll = makeMonoScroll()
	w.iDiffLbl, iScroll = makeMonoScroll()
	w.dDiffLbl, dScroll = makeMonoScroll()

	tabs := container.NewAppTabs(
		container.NewTabItemWithIcon("Diagnostic Report", theme.DocumentIcon(), reportScroll),
		container.NewTabItemWithIcon("Pull Events", theme.ListIcon(), pullsScroll),
		container.NewTabItemWithIcon("PMap Diff", theme.GridIcon(), pScroll),
		container.NewTabItemWithIcon("IMap Diff", theme.GridIcon(), iScroll),
		container.NewTabItemWithIcon("DMap Diff", theme.GridIcon(), dScroll),
	)

	// Bottom bar
	w.statusLbl = widget.NewLabel("Ready — add Tune Boost logs taken after BoostCal.RegMap is dialed in.")
	w.statusLbl.Truncation = fyne.TextTruncateEllipsis

	w.exportPatchBtn = widget.NewButtonWithIcon("Export Patch (JSON)", theme.DocumentSaveIcon(), w.exportPatchJSON)
	w.applyBinBtn = widget.NewButtonWithIcon("Apply to Loaded Bin", theme.ConfirmIcon(), w.applyToLoadedBin)
	w.applyBinBtn.Importance = widget.HighImportance

	bottomBar := container.NewBorder(nil, nil, nil,
		container.NewHBox(w.exportPatchBtn, w.applyBinBtn),
		w.statusLbl,
	)

	header := container.NewVBox(
		banner,
		topBar,
		paramRow1,
		paramRow2,
		widget.NewSeparator(),
	)
	w.content = container.NewBorder(header, bottomBar, nil, nil, tabs)
}

func (w *PIDAnalyzerWidget) applyEntriesAndRecalc() {
	w.mu.Lock()
	if v, err := strconv.ParseFloat(strings.TrimSpace(w.ovThreshEntry.Text), 64); err == nil && v > 0 {
		w.piCfg.OvershootThreshMgC = v
	}
	if v, err := strconv.ParseFloat(strings.TrimSpace(w.regWarnEntry.Text), 64); err == nil && v > 0 {
		w.piCfg.MaxRegMapIFacWarnPct = v
	}
	if v, err := strconv.ParseFloat(strings.TrimSpace(w.maxStepEntry.Text), 64); err == nil && v > 0 && v <= 100 {
		w.piCfg.MaxStepPct = v
	}
	w.mu.Unlock()
	w.recalculate()
}

func (w *PIDAnalyzerWidget) recalculate() {
	w.mu.Lock()
	md := w.mapData
	samples := slices.Clone(w.samples)
	cfg := w.piCfg
	gate := w.gate
	w.mu.Unlock()

	res := AnalyzeBoostPID(md, samples, cfg, gate)
	w.mu.Lock()
	w.result = res
	w.mu.Unlock()
	w.refreshUI()
}

func (w *PIDAnalyzerWidget) refreshUI() {
	if w.reportLbl == nil || w.bannerBg == nil || w.bannerText == nil {
		return
	}
	w.mu.Lock()
	res := w.result
	logs := slices.Clone(w.loadedLogs)
	nSamples := len(w.samples)
	w.mu.Unlock()

	// Update logs summary
	if len(logs) == 0 {
		w.logsSummaryLbl.SetText("No logs loaded")
	} else {
		shown := strings.Join(logs, ", ")
		if len(logs) > 2 {
			shown = fmt.Sprintf("%s, %s (+%d more)", logs[0], logs[1], len(logs)-2)
		}
		w.logsSummaryLbl.SetText(fmt.Sprintf("%d log(s) (%d rows): %s", len(logs), nSamples, shown))
	}

	// Banner styling & message
	hasRegWarn := false
	for _, r := range res.Rows {
		if r.RegMapWarn {
			hasRegWarn = true
			break
		}
	}
	switch {
	case nSamples == 0:
		w.bannerBg.FillColor = color.RGBA{34, 42, 56, 255}
		w.bannerText.Text = "Load one or more Tune Boost CSV logs to analyze overshoot, hunting, and RegMap readiness."
	case res.ValidPulls == 0:
		w.bannerBg.FillColor = color.RGBA{110, 72, 24, 255}
		w.bannerText.Text = fmt.Sprintf("No valid WOT boost pulls found across %d rows (%d excluded). Check MinPedal / SetValue / Gear gates.", nSamples, res.ExcludedPulls)
	case hasRegWarn:
		w.bannerBg.FillColor = color.RGBA{130, 82, 20, 255}
		w.bannerText.Text = fmt.Sprintf("REGMAP WARNING: %d valid pull(s) analyzed — high steady IFac detected (dial BoostCal.RegMap first) | Proposed: P=%d, I=%d, D=%d cell(s)",
			res.ValidPulls, res.UpdatedPCells, res.UpdatedICells, res.UpdatedDCells)
	case res.TotalUpdatedCells() == 0:
		w.bannerBg.FillColor = color.RGBA{26, 92, 54, 255}
		w.bannerText.Text = fmt.Sprintf("CLEAN: %d valid pull(s) analyzed — Boost PID tracking cleanly (0 cell adjustments needed).", res.ValidPulls)
	default:
		w.bannerBg.FillColor = color.RGBA{28, 76, 128, 255}
		w.bannerText.Text = fmt.Sprintf("ANALYZED %d VALID PULL(S): Proposed PMap=%d, IMap=%d, DMap=%d cell(s) (review diffs before exporting/applying).",
			res.ValidPulls, res.UpdatedPCells, res.UpdatedICells, res.UpdatedDCells)
	}
	w.bannerBg.Refresh()
	w.bannerText.Refresh()

	// Tabbed outputs
	w.reportLbl.SetText(FormatPIDReport(res))
	w.pullsLbl.SetText(FormatPIDPullsTable(res))
	w.pDiffLbl.SetText(FormatPIDMapDiff("BoostCal.PMap", res.PIDXSP, res.PIDYSP, res.CurrentPMap, res.ProposedPMap, res.DeltaPMap))
	w.iDiffLbl.SetText(FormatPIDMapDiff("BoostCal.IMap", res.PIDXSP, res.PIDYSP, res.CurrentIMap, res.ProposedIMap, res.DeltaIMap))
	w.dDiffLbl.SetText(FormatPIDMapDiff("BoostCal.DMap", res.PIDXSP, res.PIDYSP, res.CurrentDMap, res.ProposedDMap, res.DeltaDMap))

	if res.TotalUpdatedCells() > 0 {
		w.exportPatchBtn.Enable()
		w.applyBinBtn.Enable()
	} else {
		w.exportPatchBtn.Disable()
		w.applyBinBtn.Disable()
	}
}

func (w *PIDAnalyzerWidget) openLogDialog() {
	dir := ""
	if w.cfg.OpenLogDir != nil {
		dir = w.cfg.OpenLogDir()
	}
	widgets.SelectFilesInDir(dir, func(readers []fyne.URIReadCloser) {
		if len(readers) == 0 {
			return
		}
		if w.cfg.RememberLogDir != nil {
			w.cfg.RememberLogDir(readers[0].URI().Path())
		}
		w.mu.Lock()
		nextFileID := len(w.loadedLogs) + 1
		w.mu.Unlock()

		var added []PIDLogSample
		var addedNames []string
		for _, rc := range readers {
			name := rc.URI().Name()
			rows, err := LoadPIDSamplesFromReader(name, rc, nextFileID)
			_ = rc.Close()
			if err != nil {
				w.setStatus(fmt.Sprintf("Failed to parse %s: %v", name, err))
				continue
			}
			nextFileID++
			added = append(added, rows...)
			addedNames = append(addedNames, name)
		}
		if len(added) == 0 {
			return
		}
		w.mu.Lock()
		w.samples = append(w.samples, added...)
		w.loadedLogs = append(w.loadedLogs, addedNames...)
		w.mu.Unlock()
		w.recalculate()
		w.setStatus(fmt.Sprintf("Loaded %d log(s) (%d rows).", len(addedNames), len(added)))
	}, "Log files", "csv", "t7l", "bpl")
}

func (w *PIDAnalyzerWidget) exportPatchJSON() {
	w.mu.Lock()
	res := w.result
	w.mu.Unlock()
	if res.TotalUpdatedCells() == 0 {
		return
	}
	var fw symbol.FirmwareFile
	if w.cfg.GetFW != nil {
		fw = w.cfg.GetFW()
	}
	binName := "t7"
	if w.cfg.GetBinFilename != nil && w.cfg.GetBinFilename() != "" {
		binName = w.cfg.GetBinFilename()
	}
	var binBytes []byte
	if w.cfg.GetBinBytes != nil {
		binBytes = w.cfg.GetBinBytes()
	}
	patch, err := BuildPIDAnalyzerPatch(fw, binName, binBytes, res)
	if err != nil {
		if w.cfg.ParentWindow != nil {
			dialog.ShowError(err, w.cfg.ParentWindow)
		}
		return
	}
	base := strings.TrimSuffix(filepath.Base(binName), filepath.Ext(binName))
	if base == "" {
		base = "t7"
	}
	defaultName := fmt.Sprintf("patch_%s_BoostPID_%s.json", base, time.Now().Format("20060102_150405"))
	dir := ""
	if w.cfg.ExportPatchDir != nil {
		dir = w.cfg.ExportPatchDir()
	}
	widgets.SaveFileInDir(dir, func(dst string) {
		if w.cfg.RememberPatchDir != nil {
			w.cfg.RememberPatchDir(dst)
		}
		raw, err := json.MarshalIndent(patch, "", "  ")
		if err != nil {
			w.setStatus("Marshal patch failed: " + err.Error())
			return
		}
		if err := os.WriteFile(dst, raw, 0o644); err != nil {
			w.setStatus("Write patch failed: " + err.Error())
			return
		}
		w.setStatus("Exported Boost PID patch to " + filepath.Base(dst))
		if w.cfg.Log != nil {
			w.cfg.Log("Exported Boost PID patch to " + dst)
		}
		if w.cfg.ParentWindow != nil {
			dialog.ShowInformation("Patch Exported", "Saved Boost PID tuning patch:\n"+dst, w.cfg.ParentWindow)
		}
	}, "JSON patch", "json", defaultName)
}

func (w *PIDAnalyzerWidget) applyToLoadedBin() {
	w.mu.Lock()
	res := w.result
	w.mu.Unlock()
	if res.TotalUpdatedCells() == 0 || w.cfg.OnApplyToBin == nil {
		return
	}
	msg := fmt.Sprintf("Apply proposed Boost PID changes to the loaded binary?\n\nBoostCal.PMap: %d cell(s)\nBoostCal.IMap: %d cell(s)\nBoostCal.DMap: %d cell(s)",
		res.UpdatedPCells, res.UpdatedICells, res.UpdatedDCells)
	doApply := func() {
		err := w.cfg.OnApplyToBin(
			res.ProposedPMap, res.ProposedIMap, res.ProposedDMap,
			res.UpdatedPCells > 0, res.UpdatedICells > 0, res.UpdatedDCells > 0,
		)
		if err != nil {
			if w.cfg.ParentWindow != nil {
				dialog.ShowError(err, w.cfg.ParentWindow)
			}
			w.setStatus("Apply failed: " + err.Error())
			return
		}
		if w.cfg.GetFW != nil && w.cfg.GetFW() != nil {
			if md, err := LoadPIDMapData(w.cfg.GetFW()); err == nil {
				w.mu.Lock()
				w.mapData = md
				w.mu.Unlock()
			}
		}
		w.recalculate()
		w.setStatus(fmt.Sprintf("Applied Boost PID updates (P=%d, I=%d, D=%d cells) to loaded binary.",
			res.UpdatedPCells, res.UpdatedICells, res.UpdatedDCells))
	}
	if w.cfg.ParentWindow != nil {
		dialog.ShowConfirm("Apply Boost PID Updates", msg, func(ok bool) {
			if ok {
				doApply()
			}
		}, w.cfg.ParentWindow)
	} else {
		doApply()
	}
}

func (w *PIDAnalyzerWidget) setStatus(msg string) {
	if w.statusLbl != nil {
		w.statusLbl.SetText(msg)
	}
}
