package matrixbuilder

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/roffe/txlogger/pkg/common"
)

const tuningSettingsFilename = "tuning_settings.json"

// TuningSettings holds persistent gating, lag-alignment, and aggregation
// parameters for fuel map and injector analysis.
type TuningSettings struct {
	// Temperature & Warmup Gates
	MinTEngine           float64 `json:"min_t_engine"`
	EnableMaxTAirInletCL bool    `json:"enable_max_t_air_inlet_cl"`
	MaxTAirInletCL       float64 `json:"max_t_air_inlet_cl"`
	MaxTAirInletOL       float64 `json:"max_t_air_inlet_ol"`
	MinLambdaExternal    float64 `json:"min_lambda_external"`
	MaxLambdaExternal    float64 `json:"max_lambda_external"`

	// Transient Rate-of-Change Gates
	TransientWindowMS float64 `json:"transient_window_ms"`
	MaxDMAFdtOL       float64 `json:"max_dmaf_dt_ol"`
	MaxDMAFdtCL       float64 `json:"max_dmaf_dt_cl"`
	MaxDPdtOL         float64 `json:"max_dp_dt_ol"`
	MaxDPdtCL         float64 `json:"max_dp_dt_cl"`
	MaxDPedaldt       float64 `json:"max_dpedal_dt"`

	// Fuel-Cut & Knock-Enrichment Lockouts
	FCutRecoveryLockoutSec float64 `json:"fcut_recovery_lockout_sec"`
	ExcludeKnockRetardOL   bool    `json:"exclude_knock_retard_ol"`
	KnockRetardThreshold   float64 `json:"knock_retard_threshold"`
	KnockCounterLockoutSec float64 `json:"knock_counter_lockout_sec"`
	MaxBasePWDeviationPct  float64 `json:"max_base_pw_deviation_pct"`

	// Wideband Transport-Lag Compensation
	EnableWidebandLagShift bool    `json:"enable_wideband_lag_shift"`
	TauSensorSec           float64 `json:"tau_sensor_sec"`
	KExhaustGrams          float64 `json:"k_exhaust_grams"`
	MaxLagClampSec         float64 `json:"max_lag_clamp_sec"`

	// Cell Aggregation & Safety Guardrails
	AggregationMethod     string  `json:"aggregation_method"` // "Median" or "Mean"
	MinValidSamples       int     `json:"min_valid_samples,omitempty"`
	MinValidSamplesCL     int     `json:"min_valid_samples_cl"`
	MinValidSamplesOL     int     `json:"min_valid_samples_ol"`
	CellXTolerancePct     float64 `json:"cell_x_tolerance_pct,omitempty"`
	CellYTolerancePct     float64 `json:"cell_y_tolerance_pct,omitempty"`
	ProtectHighRPMThermal bool    `json:"protect_high_rpm_thermal"`

	// Live Tune Gear & Torque Gate Overrides
	GearLockupMarginNm  float64   `json:"gear_lockup_margin_nm,omitempty"`
	FallbackMgCPerNm    float64   `json:"fallback_mgc_per_nm,omitempty"`
	OverrideMManGearLim []float64 `json:"override_m_man_gear_lim,omitempty"`
	OverrideM5GearLimNm float64   `json:"override_m_5_gear_lim_nm,omitempty"`
}

// DefaultTuningSettings returns the recommended default tuning settings.
func DefaultTuningSettings() TuningSettings {
	return TuningSettings{
		MinTEngine:             78.0,
		EnableMaxTAirInletCL:   true,
		MaxTAirInletCL:         35.0,
		MaxTAirInletOL:         45.0,
		MinLambdaExternal:      0.65,
		MaxLambdaExternal:      1.30,
		TransientWindowMS:      200.0,
		MaxDMAFdtOL:            250.0,
		MaxDMAFdtCL:            150.0,
		MaxDPdtOL:              0.35,
		MaxDPdtCL:              0.35,
		MaxDPedaldt:            15.0,
		FCutRecoveryLockoutSec: 1.2,
		ExcludeKnockRetardOL:   true,
		KnockRetardThreshold:   -0.5,
		KnockCounterLockoutSec: 2.0,
		MaxBasePWDeviationPct:  7.0,
		EnableWidebandLagShift: true,
		TauSensorSec:           0.14,
		KExhaustGrams:          3.0,
		MaxLagClampSec:         1.2,
		AggregationMethod:      "Median",
		MinValidSamples:        15,
		MinValidSamplesCL:      15,
		MinValidSamplesOL:      5,
		CellXTolerancePct:      100.0,
		CellYTolerancePct:      100.0,
		ProtectHighRPMThermal:  true,
		GearLockupMarginNm:     10.0,
		FallbackMgCPerNm:       3.1,
	}
}

func tuningSettingsPath() (string, error) {
	dir, err := common.GetMatrixBuilderPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, tuningSettingsFilename), nil
}

// LoadTuningSettings loads persisted settings from the default config directory,
// falling back to DefaultTuningSettings when the file does not exist.
func LoadTuningSettings() TuningSettings {
	p, err := tuningSettingsPath()
	if err != nil {
		return DefaultTuningSettings()
	}
	return LoadTuningSettingsFrom(p)
}

// LoadTuningSettingsFrom loads settings from path, merging onto defaults.
func LoadTuningSettingsFrom(path string) TuningSettings {
	s := DefaultTuningSettings()
	raw, err := os.ReadFile(path)
	if err != nil {
		return s
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return DefaultTuningSettings()
	}
	if s.AggregationMethod != "Mean" && s.AggregationMethod != "Median" {
		s.AggregationMethod = "Median"
	}
	if s.MinValidSamples < 1 {
		s.MinValidSamples = 1
	}
	if s.MinValidSamplesCL < 1 {
		s.MinValidSamplesCL = s.MinValidSamples
	}
	if s.MinValidSamplesOL < 1 {
		s.MinValidSamplesOL = DefaultTuningSettings().MinValidSamplesOL
	}
	if s.TransientWindowMS < 0 {
		s.TransientWindowMS = 0
	}
	if s.CellXTolerancePct < 1 || s.CellXTolerancePct > 100 {
		s.CellXTolerancePct = DefaultTuningSettings().CellXTolerancePct
	}
	if s.CellYTolerancePct < 1 || s.CellYTolerancePct > 100 {
		s.CellYTolerancePct = DefaultTuningSettings().CellYTolerancePct
	}
	return s
}

// SaveTuningSettings persists settings to the default config directory.
func SaveTuningSettings(s TuningSettings) error {
	p, err := tuningSettingsPath()
	if err != nil {
		return err
	}
	return SaveTuningSettingsTo(p, s)
}

// SaveTuningSettingsTo writes settings as formatted JSON to path.
func SaveTuningSettingsTo(path string, s TuningSettings) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o644)
}

// ShowTuningSettingsDialog opens the persistent tuning settings modal.
func ShowTuningSettingsDialog(
	parent fyne.Window,
	current TuningSettings,
	onSave func(TuningSettings),
	onAutoCalibrate func() (tauSensor, kExhaust float64, pairs int, err error),
) {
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

	fmtFloat := func(v float64, prec int) string {
		return strconv.FormatFloat(v, 'f', prec, 64)
	}
	newFloatEntry := func(v float64, prec int) *widget.Entry {
		e := widget.NewEntry()
		e.SetText(fmtFloat(v, prec))
		return e
	}
	parseFloat := func(e *widget.Entry, fallback float64) float64 {
		t := strings.ReplaceAll(strings.TrimSpace(e.Text), ",", ".")
		if v, err := strconv.ParseFloat(t, 64); err == nil {
			return v
		}
		return fallback
	}
	parseInt := func(e *widget.Entry, fallback int) int {
		if v, err := strconv.Atoi(strings.TrimSpace(e.Text)); err == nil && v >= 1 {
			return v
		}
		return fallback
	}

	// Temperature & Warmup Gates
	minTEng := newFloatEntry(current.MinTEngine, 1)
	enableMaxIATCL := widget.NewCheck("Enable Max T_AirInlet (Closed-Loop)", nil)
	enableMaxIATCL.SetChecked(current.EnableMaxTAirInletCL)
	maxIATCL := newFloatEntry(current.MaxTAirInletCL, 1)
	maxIATOL := newFloatEntry(current.MaxTAirInletOL, 1)
	minLam := newFloatEntry(current.MinLambdaExternal, 2)
	maxLam := newFloatEntry(current.MaxLambdaExternal, 2)

	// Transient Rate-of-Change Gates
	transWindow := newFloatEntry(current.TransientWindowMS, 0)
	maxDMAFOL := newFloatEntry(current.MaxDMAFdtOL, 1)
	maxDMAFCL := newFloatEntry(current.MaxDMAFdtCL, 1)
	maxDPOL := newFloatEntry(current.MaxDPdtOL, 2)
	maxDPCL := newFloatEntry(current.MaxDPdtCL, 2)
	maxDPedal := newFloatEntry(current.MaxDPedaldt, 1)

	// Fuel-Cut & Knock-Enrichment Lockouts
	fcutLock := newFloatEntry(current.FCutRecoveryLockoutSec, 2)
	excludeKnkRet := widget.NewCheck("Exclude Knock Retard (Open-Loop)", nil)
	excludeKnkRet.SetChecked(current.ExcludeKnockRetardOL)
	knkRetThresh := newFloatEntry(current.KnockRetardThreshold, 2)
	knkCntLock := newFloatEntry(current.KnockCounterLockoutSec, 2)
	maxPWDev := newFloatEntry(current.MaxBasePWDeviationPct, 1)

	// Wideband Transport-Lag Compensation
	enableLag := widget.NewCheck("Enable Wideband Lag Shift", nil)
	enableLag.SetChecked(current.EnableWidebandLagShift)
	tauSensor := newFloatEntry(current.TauSensorSec, 3)
	kExhaust := newFloatEntry(current.KExhaustGrams, 2)
	maxLag := newFloatEntry(current.MaxLagClampSec, 2)
	calStatus := widget.NewLabel("")

	autoCalBtn := widget.NewButtonWithIcon("Auto-Calibrate Lag", theme.SearchReplaceIcon(), func() {
		if onAutoCalibrate == nil {
			calStatus.SetText("No loaded logs available for calibration")
			return
		}
		ts, ke, pairs, err := onAutoCalibrate()
		if err != nil {
			calStatus.SetText("Calibration failed: " + err.Error())
			return
		}
		tauSensor.SetText(fmtFloat(ts, 3))
		kExhaust.SetText(fmtFloat(ke, 2))
		calStatus.SetText(fmt.Sprintf("Fitted from %d FCut transitions: tau=%.3fs, k=%.2fg", pairs, ts, ke))
	})

	// Cell Aggregation & Safety Guardrails
	aggSelect := widget.NewSelect([]string{"Median", "Mean"}, nil)
	if current.AggregationMethod == "Mean" {
		aggSelect.SetSelected("Mean")
	} else {
		aggSelect.SetSelected("Median")
	}
	minSamplesCL := widget.NewEntry()
	minSamplesCL.SetText(strconv.Itoa(current.MinValidSamplesCL))
	minSamplesOL := widget.NewEntry()
	minSamplesOL.SetText(strconv.Itoa(current.MinValidSamplesOL))
	cellXTol := newFloatEntry(current.CellXTolerancePct, 0)
	cellYTol := newFloatEntry(current.CellYTolerancePct, 0)
	protectThermal := widget.NewCheck("Protect High-RPM Open-Loop Thermal Enrichment (360-600 mg/c, >4300 RPM)", nil)
	protectThermal.SetChecked(current.ProtectHighRPMThermal)

	applyToFields := func(s TuningSettings) {
		minTEng.SetText(fmtFloat(s.MinTEngine, 1))
		enableMaxIATCL.SetChecked(s.EnableMaxTAirInletCL)
		maxIATCL.SetText(fmtFloat(s.MaxTAirInletCL, 1))
		maxIATOL.SetText(fmtFloat(s.MaxTAirInletOL, 1))
		minLam.SetText(fmtFloat(s.MinLambdaExternal, 2))
		maxLam.SetText(fmtFloat(s.MaxLambdaExternal, 2))
		transWindow.SetText(fmtFloat(s.TransientWindowMS, 0))
		maxDMAFOL.SetText(fmtFloat(s.MaxDMAFdtOL, 1))
		maxDMAFCL.SetText(fmtFloat(s.MaxDMAFdtCL, 1))
		maxDPOL.SetText(fmtFloat(s.MaxDPdtOL, 2))
		maxDPCL.SetText(fmtFloat(s.MaxDPdtCL, 2))
		maxDPedal.SetText(fmtFloat(s.MaxDPedaldt, 1))
		fcutLock.SetText(fmtFloat(s.FCutRecoveryLockoutSec, 2))
		excludeKnkRet.SetChecked(s.ExcludeKnockRetardOL)
		knkRetThresh.SetText(fmtFloat(s.KnockRetardThreshold, 2))
		knkCntLock.SetText(fmtFloat(s.KnockCounterLockoutSec, 2))
		maxPWDev.SetText(fmtFloat(s.MaxBasePWDeviationPct, 1))
		enableLag.SetChecked(s.EnableWidebandLagShift)
		tauSensor.SetText(fmtFloat(s.TauSensorSec, 3))
		kExhaust.SetText(fmtFloat(s.KExhaustGrams, 2))
		maxLag.SetText(fmtFloat(s.MaxLagClampSec, 2))
		aggSelect.SetSelected(s.AggregationMethod)
		minSamplesCL.SetText(strconv.Itoa(s.MinValidSamplesCL))
		minSamplesOL.SetText(strconv.Itoa(s.MinValidSamplesOL))
		cellXTol.SetText(fmtFloat(s.CellXTolerancePct, 0))
		cellYTol.SetText(fmtFloat(s.CellYTolerancePct, 0))
		protectThermal.SetChecked(s.ProtectHighRPMThermal)
	}

	readFromFields := func() TuningSettings {
		def := DefaultTuningSettings()
		agg := aggSelect.Selected
		if agg != "Mean" {
			agg = "Median"
		}
		minCL := parseInt(minSamplesCL, def.MinValidSamplesCL)
		minOL := parseInt(minSamplesOL, def.MinValidSamplesOL)
		return TuningSettings{
			MinTEngine:             parseFloat(minTEng, def.MinTEngine),
			EnableMaxTAirInletCL:   enableMaxIATCL.Checked,
			MaxTAirInletCL:         parseFloat(maxIATCL, def.MaxTAirInletCL),
			MaxTAirInletOL:         parseFloat(maxIATOL, def.MaxTAirInletOL),
			MinLambdaExternal:      parseFloat(minLam, def.MinLambdaExternal),
			MaxLambdaExternal:      parseFloat(maxLam, def.MaxLambdaExternal),
			TransientWindowMS:      parseFloat(transWindow, def.TransientWindowMS),
			MaxDMAFdtOL:            parseFloat(maxDMAFOL, def.MaxDMAFdtOL),
			MaxDMAFdtCL:            parseFloat(maxDMAFCL, def.MaxDMAFdtCL),
			MaxDPdtOL:              parseFloat(maxDPOL, def.MaxDPdtOL),
			MaxDPdtCL:              parseFloat(maxDPCL, def.MaxDPdtCL),
			MaxDPedaldt:            parseFloat(maxDPedal, def.MaxDPedaldt),
			FCutRecoveryLockoutSec: parseFloat(fcutLock, def.FCutRecoveryLockoutSec),
			ExcludeKnockRetardOL:   excludeKnkRet.Checked,
			KnockRetardThreshold:   parseFloat(knkRetThresh, def.KnockRetardThreshold),
			KnockCounterLockoutSec: parseFloat(knkCntLock, def.KnockCounterLockoutSec),
			MaxBasePWDeviationPct:  parseFloat(maxPWDev, def.MaxBasePWDeviationPct),
			EnableWidebandLagShift: enableLag.Checked,
			TauSensorSec:           parseFloat(tauSensor, def.TauSensorSec),
			KExhaustGrams:          parseFloat(kExhaust, def.KExhaustGrams),
			MaxLagClampSec:         parseFloat(maxLag, def.MaxLagClampSec),
			AggregationMethod:      agg,
			MinValidSamples:        minCL,
			MinValidSamplesCL:      minCL,
			MinValidSamplesOL:      minOL,
			CellXTolerancePct:      toleranceOrDefault(parseFloat(cellXTol, def.CellXTolerancePct)),
			CellYTolerancePct:      toleranceOrDefault(parseFloat(cellYTol, def.CellYTolerancePct)),
			ProtectHighRPMThermal:  protectThermal.Checked,
		}
	}

	section := func(title string, items ...fyne.CanvasObject) fyne.CanvasObject {
		hdr := widget.NewLabelWithStyle(title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		return container.NewVBox(append([]fyne.CanvasObject{hdr}, items...)...)
	}

	tempForm := widget.NewForm(
		widget.NewFormItem("Min T_Engine (°C)", minTEng),
		widget.NewFormItem("Max T_AirInlet CL (°C)", maxIATCL),
		widget.NewFormItem("Max T_AirInlet OL (°C)", maxIATOL),
		widget.NewFormItem("Valid Lambda.External Min", minLam),
		widget.NewFormItem("Valid Lambda.External Max", maxLam),
	)

	transForm := widget.NewForm(
		widget.NewFormItem("Transient Window (ms)", transWindow),
		widget.NewFormItem("Max |dMAF/dt| OL (mg/c/s)", maxDMAFOL),
		widget.NewFormItem("Max |dMAF/dt| CL (mg/c/s)", maxDMAFCL),
		widget.NewFormItem("Max |dP/dt| OL (bar/s)", maxDPOL),
		widget.NewFormItem("Max |dP/dt| CL (bar/s)", maxDPCL),
		widget.NewFormItem("Max |dPedal/dt| (%/s)", maxDPedal),
	)

	lockForm := widget.NewForm(
		widget.NewFormItem("FCut Recovery Lockout (s)", fcutLock),
		widget.NewFormItem("Knock Retard Threshold (°)", knkRetThresh),
		widget.NewFormItem("Knock Counter Lockout (s)", knkCntLock),
		widget.NewFormItem("Max Base PW Deviation (%)", maxPWDev),
	)

	lagForm := widget.NewForm(
		widget.NewFormItem("Sensor + CAN Latency (tau_sensor, s)", tauSensor),
		widget.NewFormItem("Exhaust Volume Constant (k_exhaust, g)", kExhaust),
		widget.NewFormItem("Max Lag Clamp (s)", maxLag),
	)

	aggForm := widget.NewForm(
		widget.NewFormItem("Aggregation Method", aggSelect),
		widget.NewFormItem("Min Samples per Cell (Closed-Loop)", minSamplesCL),
		widget.NewFormItem("Min Samples per Cell (Open-Loop)", minSamplesOL),
		widget.NewFormItem("Cell Binning Tolerance X (%)", cellXTol),
		widget.NewFormItem("Cell Binning Tolerance Y (%)", cellYTol),
	)

	resetBtn := widget.NewButtonWithIcon("Reset to Defaults", theme.ViewRefreshIcon(), func() {
		applyToFields(DefaultTuningSettings())
		calStatus.SetText("Reset all settings to defaults (click Save to apply)")
	})

	body := container.NewVScroll(container.NewVBox(
		section("Temperature & Warmup Gates", enableMaxIATCL, tempForm),
		widget.NewSeparator(),
		section("Transient Rate-of-Change Gates", transForm),
		widget.NewSeparator(),
		section("Fuel-Cut & Knock-Enrichment Lockouts", excludeKnkRet, lockForm),
		widget.NewSeparator(),
		section("Wideband Transport-Lag Compensation", enableLag, lagForm, container.NewHBox(autoCalBtn, calStatus)),
		widget.NewSeparator(),
		section("Cell Aggregation & Safety Guardrails", aggForm, protectThermal),
		widget.NewSeparator(),
		resetBtn,
	))

	d := dialog.NewCustomConfirm("Tuning Settings", "Save", "Cancel", body, func(ok bool) {
		if !ok {
			return
		}
		updated := readFromFields()
		_ = SaveTuningSettings(updated)
		if onSave != nil {
			onSave(updated)
		}
	}, parent)
	d.Resize(fyne.NewSize(660, 680))
	d.Show()
}
