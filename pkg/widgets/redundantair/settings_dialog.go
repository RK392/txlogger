package redundantair

import (
	"fmt"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	ra "github.com/roffe/txlogger/pkg/redundantair"
)

// ShowSettingsDialog opens a grouped modal dialog for configuring
// MAFCal.m_RedundantAirMap calibration gates and guardrails, persisting to JSON
// and invoking onSaved immediately on confirm.
func ShowSettingsDialog(parent fyne.Window, current ra.Settings, onSaved func(ra.Settings)) {
	if parent == nil {
		if app := fyne.CurrentApp(); app != nil && app.Driver() != nil {
			if wins := app.Driver().AllWindows(); len(wins) > 0 {
				parent = wins[0]
			}
		}
	}
	if parent == nil {
		return
	}

	cfg := current.Normalized()

	numEntry := func(v float64, prec int) *widget.Entry {
		e := widget.NewEntry()
		e.SetText(strconv.FormatFloat(v, 'f', prec, 64))
		return e
	}
	intEntry := func(v int) *widget.Entry {
		e := widget.NewEntry()
		e.SetText(strconv.Itoa(v))
		return e
	}

	// Group 1: Engine & Temperature Gates
	minRPMEntry := numEntry(cfg.MinRPM, 0)
	minTEngEntry := numEntry(cfg.MinTEngine, 0)
	minTAirEntry := numEntry(cfg.MinTAirInlet, 0)
	maxTAirEntry := numEntry(cfg.MaxTAirInlet, 0)

	// Group 2: Steady-State Derivative Gates
	winMSEntry := numEntry(cfg.TransientWindowMS, 0)
	maxDPdtEntry := numEntry(cfg.MaxDPdt, 2)
	maxDMAFdtEntry := numEntry(cfg.MaxDMAFdt, 0)
	maxDPedEntry := numEntry(cfg.MaxDPedaldt, 0)
	maxDRPMEntry := numEntry(cfg.MaxDRPMdt, 0)

	// Group 3: ECU State Lockouts & EVAP Purge
	fcutLockEntry := numEntry(cfg.FCutRecoverySec, 2)
	transFlagCheck := widget.NewCheck("Exclude rows when Trans.ST_Active != 0 (T7 transient flag)", nil)
	transFlagCheck.SetChecked(cfg.ExcludeTransFlag)
	transLockEntry := numEntry(cfg.TransRecoverySec, 2)
	bypassSettleEntry := numEntry(cfg.BypassSettleSec, 2)
	purgeSelect := widget.NewSelect([]string{ra.PurgeExclude, ra.PurgeCompensate, ra.PurgeIgnore}, nil)
	purgeSelect.SetSelected(cfg.PurgeMode)
	maxPurgeEntry := numEntry(cfg.MaxPurgeMgC, 1)
	sensorFltCheck := widget.NewCheck("Exclude rows with Fault.Q_AirInlet or Fault.p_AirInlet != 0", nil)
	sensorFltCheck.SetChecked(cfg.ExcludeSensorFlt)
	clampedCheck := widget.NewCheck("Exclude out-of-axis clamped rows (LoadYSP / n_EngXSP)", nil)
	clampedCheck.SetChecked(cfg.ExcludeClamped)
	clampMarginEntry := numEntry(cfg.AxisClampMargin, 3)

	// Group 4: Aggregation & Safety Guardrails
	aggSelect := widget.NewSelect([]string{"Median", "Mean"}, nil)
	aggSelect.SetSelected(cfg.AggregationMethod)
	minSampEntry := intEntry(cfg.MinSamplesPerCell)
	tolXEntry := numEntry(cfg.CellXTolerancePct, 0)
	tolYEntry := numEntry(cfg.CellYTolerancePct, 0)
	maxStepEntry := numEntry(cfg.MaxStepPct, 1)
	minMgCEntry := numEntry(cfg.MinCellMgC, 0)
	maxMgCEntry := numEntry(cfg.MaxCellMgC, 0)
	monoCheck := widget.NewCheck("Enforce pressure-axis monotonicity along MAFCal.LoadYSP", nil)
	monoCheck.SetChecked(cfg.EnforceMonotonicity)

	applyToFields := func(s ra.Settings) {
		minRPMEntry.SetText(strconv.FormatFloat(s.MinRPM, 'f', 0, 64))
		minTEngEntry.SetText(strconv.FormatFloat(s.MinTEngine, 'f', 0, 64))
		minTAirEntry.SetText(strconv.FormatFloat(s.MinTAirInlet, 'f', 0, 64))
		maxTAirEntry.SetText(strconv.FormatFloat(s.MaxTAirInlet, 'f', 0, 64))
		winMSEntry.SetText(strconv.FormatFloat(s.TransientWindowMS, 'f', 0, 64))
		maxDPdtEntry.SetText(strconv.FormatFloat(s.MaxDPdt, 'f', 2, 64))
		maxDMAFdtEntry.SetText(strconv.FormatFloat(s.MaxDMAFdt, 'f', 0, 64))
		maxDPedEntry.SetText(strconv.FormatFloat(s.MaxDPedaldt, 'f', 0, 64))
		maxDRPMEntry.SetText(strconv.FormatFloat(s.MaxDRPMdt, 'f', 0, 64))
		fcutLockEntry.SetText(strconv.FormatFloat(s.FCutRecoverySec, 'f', 2, 64))
		transFlagCheck.SetChecked(s.ExcludeTransFlag)
		transLockEntry.SetText(strconv.FormatFloat(s.TransRecoverySec, 'f', 2, 64))
		bypassSettleEntry.SetText(strconv.FormatFloat(s.BypassSettleSec, 'f', 2, 64))
		purgeSelect.SetSelected(s.PurgeMode)
		maxPurgeEntry.SetText(strconv.FormatFloat(s.MaxPurgeMgC, 'f', 1, 64))
		sensorFltCheck.SetChecked(s.ExcludeSensorFlt)
		clampedCheck.SetChecked(s.ExcludeClamped)
		clampMarginEntry.SetText(strconv.FormatFloat(s.AxisClampMargin, 'f', 3, 64))
		aggSelect.SetSelected(s.AggregationMethod)
		minSampEntry.SetText(strconv.Itoa(s.MinSamplesPerCell))
		tolXEntry.SetText(strconv.FormatFloat(s.CellXTolerancePct, 'f', 0, 64))
		tolYEntry.SetText(strconv.FormatFloat(s.CellYTolerancePct, 'f', 0, 64))
		maxStepEntry.SetText(strconv.FormatFloat(s.MaxStepPct, 'f', 1, 64))
		minMgCEntry.SetText(strconv.FormatFloat(s.MinCellMgC, 'f', 0, 64))
		maxMgCEntry.SetText(strconv.FormatFloat(s.MaxCellMgC, 'f', 0, 64))
		monoCheck.SetChecked(s.EnforceMonotonicity)
	}

	parseFloat := func(e *widget.Entry, fallback float64) float64 {
		v, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(e.Text), ",", "."), 64)
		if err != nil {
			return fallback
		}
		return v
	}
	parseInt := func(e *widget.Entry, fallback int) int {
		v, err := strconv.Atoi(strings.TrimSpace(e.Text))
		if err != nil {
			return fallback
		}
		return v
	}

	readFromFields := func() ra.Settings {
		out := cfg
		out.MinRPM = parseFloat(minRPMEntry, cfg.MinRPM)
		out.MinTEngine = parseFloat(minTEngEntry, cfg.MinTEngine)
		out.MinTAirInlet = parseFloat(minTAirEntry, cfg.MinTAirInlet)
		out.MaxTAirInlet = parseFloat(maxTAirEntry, cfg.MaxTAirInlet)
		out.TransientWindowMS = parseFloat(winMSEntry, cfg.TransientWindowMS)
		out.MaxDPdt = parseFloat(maxDPdtEntry, cfg.MaxDPdt)
		out.MaxDMAFdt = parseFloat(maxDMAFdtEntry, cfg.MaxDMAFdt)
		out.MaxDPedaldt = parseFloat(maxDPedEntry, cfg.MaxDPedaldt)
		out.MaxDRPMdt = parseFloat(maxDRPMEntry, cfg.MaxDRPMdt)
		out.FCutRecoverySec = parseFloat(fcutLockEntry, cfg.FCutRecoverySec)
		out.ExcludeTransFlag = transFlagCheck.Checked
		out.TransRecoverySec = parseFloat(transLockEntry, cfg.TransRecoverySec)
		out.BypassSettleSec = parseFloat(bypassSettleEntry, cfg.BypassSettleSec)
		out.PurgeMode = purgeSelect.Selected
		out.MaxPurgeMgC = parseFloat(maxPurgeEntry, cfg.MaxPurgeMgC)
		out.ExcludeSensorFlt = sensorFltCheck.Checked
		out.ExcludeClamped = clampedCheck.Checked
		out.AxisClampMargin = parseFloat(clampMarginEntry, cfg.AxisClampMargin)
		out.AggregationMethod = aggSelect.Selected
		out.MinSamplesPerCell = parseInt(minSampEntry, cfg.MinSamplesPerCell)
		out.CellXTolerancePct = parseFloat(tolXEntry, cfg.CellXTolerancePct)
		out.CellYTolerancePct = parseFloat(tolYEntry, cfg.CellYTolerancePct)
		out.MaxStepPct = parseFloat(maxStepEntry, cfg.MaxStepPct)
		out.MinCellMgC = parseFloat(minMgCEntry, cfg.MinCellMgC)
		out.MaxCellMgC = parseFloat(maxMgCEntry, cfg.MaxCellMgC)
		out.EnforceMonotonicity = monoCheck.Checked
		return out.Normalized()
	}

	statusLbl := widget.NewLabel("")
	resetBtn := widget.NewButtonWithIcon("Reset to Defaults", theme.ViewRefreshIcon(), func() {
		applyToFields(ra.DefaultSettings())
		statusLbl.SetText("Reset fields to defaults (click Save to apply)")
	})

	sectionTitle := func(title string) *widget.Label {
		return widget.NewLabelWithStyle(title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	}

	formContent := container.NewVBox(
		sectionTitle("Engine & Temperature Gates"),
		widget.NewForm(
			widget.NewFormItem("Min Engine Speed (RPM)", minRPMEntry),
			widget.NewFormItem("Min T_Engine (°C)", minTEngEntry),
			widget.NewFormItem("Min T_AirInlet (°C)", minTAirEntry),
			widget.NewFormItem("Max T_AirInlet (°C)", maxTAirEntry),
		),
		widget.NewSeparator(),
		sectionTitle("Steady-State Derivative Gates"),
		widget.NewForm(
			widget.NewFormItem("Lookback Window (ms)", winMSEntry),
			widget.NewFormItem("Max |dP/dt| (bar/s)", maxDPdtEntry),
			widget.NewFormItem("Max |dMAF/dt| (mg/c/s)", maxDMAFdtEntry),
			widget.NewFormItem("Max |dPedal/dt| (%/s)", maxDPedEntry),
			widget.NewFormItem("Max |dRPM/dt| (RPM/s)", maxDRPMEntry),
		),
		widget.NewSeparator(),
		sectionTitle("ECU State Lockouts & EVAP Purge (EU0DF25O)"),
		transFlagCheck,
		sensorFltCheck,
		clampedCheck,
		widget.NewForm(
			widget.NewFormItem("FCut Recovery Lockout (s)", fcutLockEntry),
			widget.NewFormItem("Trans.ST_Active Lockout (s)", transLockEntry),
			widget.NewFormItem("BPV Transition Settle (s)", bypassSettleEntry),
			widget.NewFormItem("EVAP Purge Handling", purgeSelect),
			widget.NewFormItem("Active Purge Threshold (mg/c)", maxPurgeEntry),
			widget.NewFormItem("Axis Clamp Margin (bar)", clampMarginEntry),
		),
		widget.NewSeparator(),
		sectionTitle("Aggregation & Safety Guardrails"),
		monoCheck,
		widget.NewForm(
			widget.NewFormItem("Aggregation Method", aggSelect),
			widget.NewFormItem("Min Valid Samples / Cell", minSampEntry),
			widget.NewFormItem("Cell X Tolerance (% half-span)", tolXEntry),
			widget.NewFormItem("Cell Y Tolerance (% half-span)", tolYEntry),
			widget.NewFormItem("Max Per-Pass Step Clamp (%)", maxStepEntry),
			widget.NewFormItem("Min Cell Value (mg/c)", minMgCEntry),
			widget.NewFormItem("Max Cell Value (mg/c)", maxMgCEntry),
		),
		widget.NewSeparator(),
		container.NewHBox(resetBtn, statusLbl),
	)

	scroll := container.NewVScroll(formContent)
	scroll.SetMinSize(fyne.NewSize(560, 520))

	d := dialog.NewCustomConfirm("RedundantAirMap Calibration Settings", "Save", "Cancel", scroll, func(ok bool) {
		if !ok {
			return
		}
		updated := readFromFields()
		if err := ra.SaveSettings(updated); err != nil {
			dialog.ShowError(fmt.Errorf("failed to save settings: %w", err), parent)
		}
		if onSaved != nil {
			onSaved(updated)
		}
	}, parent)
	d.Resize(fyne.NewSize(620, 640))
	d.Show()
}
