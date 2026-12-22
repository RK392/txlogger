package redundantair

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/roffe/txlogger/pkg/common"
)

const settingsFilename = "redundantair_settings.json"

// PurgeHandling controls how rows with active EVAP purge (Purge.m_AirPrg > 0)
// are handled. Under vacuum, unmetered purge air enters downstream of the HFM-5
// MAF (EU0DF25O 0x0003E612), biasing MAF.m_AirInlet low relative to manifold
// pressure.
const (
	PurgeExclude    = "Exclude"
	PurgeCompensate = "Compensate"
	PurgeIgnore     = "Ignore"
)

// Settings holds persistent gating, aggregation, and safety guardrail settings
// for calibrating MAFCal.m_RedundantAirMap.
type Settings struct {
	// Engine & Temperature Gates
	MinRPM       float64 `json:"min_rpm"`
	MinTEngine   float64 `json:"min_t_engine"`
	MinTAirInlet float64 `json:"min_t_air_inlet"`
	MaxTAirInlet float64 `json:"max_t_air_inlet"`

	// Steady-State Derivative Gates (evaluated over TransientWindowMS)
	TransientWindowMS float64 `json:"transient_window_ms"`
	MaxDPdt           float64 `json:"max_dp_dt"`
	MaxDMAFdt         float64 `json:"max_dmaf_dt"`
	MaxDPedaldt       float64 `json:"max_dpedal_dt"`
	MaxDRPMdt         float64 `json:"max_drpm_dt"`

	// ECU State Lockouts (grounded in EU0DF25O disassembly)
	FCutRecoverySec   float64 `json:"fcut_recovery_sec"`
	ExcludeTransFlag  bool    `json:"exclude_trans_flag"`
	TransRecoverySec  float64 `json:"trans_recovery_sec"`
	BypassSettleSec   float64 `json:"bypass_settle_sec"`
	PurgeMode         string  `json:"purge_mode"` // PurgeExclude, PurgeCompensate, PurgeIgnore
	MaxPurgeMgC       float64 `json:"max_purge_mgc"`
	ExcludeSensorFlt  bool    `json:"exclude_sensor_faults"`
	ExcludeClamped    bool    `json:"exclude_clamped_axis"`
	AxisClampMargin   float64 `json:"axis_clamp_margin_bar"`

	// Aggregation, Smoothing & Safety Guardrails
	AggregationMethod   string  `json:"aggregation_method"` // "Median" or "Mean"
	MinSamplesPerCell   int     `json:"min_samples_per_cell"`
	CellXTolerancePct   float64 `json:"cell_x_tolerance_pct"`
	CellYTolerancePct   float64 `json:"cell_y_tolerance_pct"`
	Smoothing           float64 `json:"smoothing"`          // 0.0 .. 1.0
	MaxStepPct          float64 `json:"max_step_pct"`       // per-pass relative clamp (e.g. 15%)
	MinCellMgC          float64 `json:"min_cell_mgc"`       // absolute floor
	MaxCellMgC          float64 `json:"max_cell_mgc"`       // absolute ceiling
	EnforceMonotonicity bool    `json:"enforce_monotonicity"`
}

// DefaultSettings returns the assembly-grounded default calibration settings.
func DefaultSettings() Settings {
	return Settings{
		MinRPM:              600.0,
		MinTEngine:          80.0,
		MinTAirInlet:        -20.0,
		MaxTAirInlet:        65.0,
		TransientWindowMS:   200.0,
		MaxDPdt:             0.25,
		MaxDMAFdt:           200.0,
		MaxDPedaldt:         20.0,
		MaxDRPMdt:           1200.0,
		FCutRecoverySec:     1.0,
		ExcludeTransFlag:    true,
		TransRecoverySec:    0.5,
		BypassSettleSec:     0.5, // Matches QAirDiagCal.bypassSteady = 500 ms (0x0001EAC0)
		PurgeMode:           PurgeExclude,
		MaxPurgeMgC:         0.5,
		ExcludeSensorFlt:    true,
		ExcludeClamped:      true,
		AxisClampMargin:     0.02,
		AggregationMethod:   "Median",
		MinSamplesPerCell:   15,
		CellXTolerancePct:   100.0,
		CellYTolerancePct:   100.0,
		Smoothing:           0.50,
		MaxStepPct:          15.0,
		MinCellMgC:          20.0,
		MaxCellMgC:          2500.0,
		EnforceMonotonicity: true,
	}
}

// Normalized fills zero/invalid values with safe defaults.
func (s Settings) Normalized() Settings {
	def := DefaultSettings()
	if s.MinRPM <= 0 {
		s.MinRPM = def.MinRPM
	}
	if s.TransientWindowMS <= 0 {
		s.TransientWindowMS = def.TransientWindowMS
	}
	if s.MaxDPdt <= 0 {
		s.MaxDPdt = def.MaxDPdt
	}
	if s.MaxDMAFdt <= 0 {
		s.MaxDMAFdt = def.MaxDMAFdt
	}
	if s.MaxDPedaldt <= 0 {
		s.MaxDPedaldt = def.MaxDPedaldt
	}
	if s.MaxDRPMdt <= 0 {
		s.MaxDRPMdt = def.MaxDRPMdt
	}
	if s.FCutRecoverySec < 0 {
		s.FCutRecoverySec = 0
	}
	if s.TransRecoverySec < 0 {
		s.TransRecoverySec = 0
	}
	if s.BypassSettleSec < 0 {
		s.BypassSettleSec = 0
	}
	switch s.PurgeMode {
	case PurgeExclude, PurgeCompensate, PurgeIgnore:
	default:
		s.PurgeMode = def.PurgeMode
	}
	if s.MaxPurgeMgC < 0 {
		s.MaxPurgeMgC = def.MaxPurgeMgC
	}
	if s.AxisClampMargin < 0 {
		s.AxisClampMargin = def.AxisClampMargin
	}
	if s.AggregationMethod != "Mean" && s.AggregationMethod != "Median" {
		s.AggregationMethod = "Median"
	}
	if s.MinSamplesPerCell <= 0 {
		s.MinSamplesPerCell = def.MinSamplesPerCell
	}
	if s.CellXTolerancePct <= 0 || s.CellXTolerancePct > 100 {
		s.CellXTolerancePct = 100.0
	}
	if s.CellYTolerancePct <= 0 || s.CellYTolerancePct > 100 {
		s.CellYTolerancePct = 100.0
	}
	if s.Smoothing < 0 {
		s.Smoothing = 0
	} else if s.Smoothing > 1 {
		s.Smoothing = 1
	}
	if s.MaxStepPct <= 0 {
		s.MaxStepPct = def.MaxStepPct
	}
	if s.MinCellMgC <= 0 {
		s.MinCellMgC = def.MinCellMgC
	}
	if s.MaxCellMgC <= s.MinCellMgC {
		s.MaxCellMgC = def.MaxCellMgC
	}
	// TBLSN.W in EU0DF25O 0x000506CE interprets Z cells as signed 16-bit words.
	if s.MaxCellMgC > 32767 {
		s.MaxCellMgC = 32767
	}
	return s
}

func settingsFilePath() (string, error) {
	dir, err := common.GetSettingsDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, settingsFilename), nil
}

// LoadSettings loads persistent RedundantAirMap calibration settings from disk,
// falling back to DefaultSettings if missing or unreadable.
func LoadSettings() Settings {
	def := DefaultSettings()
	p, err := settingsFilePath()
	if err != nil {
		return def
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return def
	}
	cfg := def
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return def
	}
	return cfg.Normalized()
}

// SaveSettings persists settings as indented JSON alongside txlogger app config.
func SaveSettings(s Settings) error {
	p, err := settingsFilePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s.Normalized(), "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, raw, 0o644)
}
