package livetune

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/logfile"
	"github.com/roffe/txlogger/pkg/tuningpack"
)

const (
	// BaseBoostPWMRaw is the T7 2.0% minimum BPC duty cycle (0x0014 = 20 raw
	// 0.1% PWM tenths). In EU0DF25O (0x0001B5F0..0x0001B89C), setting
	// BoostCal.ST_Enable = 0 skips recalculating BoostProt.PWMCalc and outputs
	// whatever stale value sits in RAM_BoostProt.PWMCalc (clamped to 2%..98%).
	// At idle/pedal-off, BoostProt.NoiseReduction leaves PWMCalc at 0x03D4 (98%),
	// so writing BoostProt.PWMCalc = 20 immediately after ST_Enable = 0 is
	// mandatory to keep the BPC de-energized at mechanical base boost.
	BaseBoostPWMRaw = 20

	BaseBoostMinAbsMgC = 350.0
	BaseBoostMaxAbsMgC = 1200.0
)

// BaseBoostConfig controls sample filtering, AirComp.LimComp normalization,
// target RPM coverage, and P_LimTab / I_LimTab calibration margins.
type BaseBoostConfig struct {
	MinPedalPct        float64 // minimum Out.X_AccPedal (%) to count as WOT (default 95.0)
	MaxPWMPct          float64 // maximum Out.PWM_BoostCntrl (%) proving base boost (default 2.5)
	MinLoadHeadroomMgC float64 // minimum (Boost.SetValue - MAF.m_AirInlet) proving unthrottled WOT (default 15.0)
	MaxThrottleDropBar float64 // maximum (In.p_AirBefThrottle - ActualIn.p_AirInlet) (bar) proving wide-open throttle when logged (default 0.05)
	MinSpoolDelaySec   float64 // seconds after WOT onset skipped for turbo spool-up (default 0.60)
	MaxDPdtBarPerSec   float64 // max |dP/dt| (bar/s) over 200 ms lookback (default 0.35)
	MinTEngineC        float64 // minimum coolant temp (°C) (default 75.0)
	FCutLockoutSec     float64 // post-FCut recovery lockout (default 1.2)
	KnockThresholdDeg  float64 // IgnProt.fi_Offset knock threshold (default -0.5)

	MinRPMToCalibrate float64 // lowest BoostCal.n_EngSP breakpoint eligible for update (default 1640; preserves idle 450/650/850/1260)
	TargetMinRPM      float64 // lower RPM bound for auto-finish coverage tracking (default 2020)
	TargetMaxRPM      float64 // upper RPM bound for auto-finish coverage tracking (default 5440)
	MinSamplesPerBin  int     // minimum valid steady WOT samples per RPM breakpoint (default 5)
	MinCoveredBins    int     // minimum covered target RPM bins before Auto-Calibrate finishes (default 7)

	PLimOffsetMgC           float64 // offset added to normalized base boost for BoostCal.P_LimTab (default -20; cancels +2% Hysteres for smooth BPC handoff)
	ILimOffsetMgC           float64 // offset added to normalized base boost for BoostCal.I_LimTab (default -20; cancels +2% Hysteres for smooth BPC handoff)
	SmoothingPct            float64 // blend % toward measured base boost (default 100%)
	MaxStepMgC              float64 // per-calibration step clamp in mg/c (default 150)
	InterpolateInteriorGaps bool    // linearly interpolate single unhit bins strictly between hit bins (default true)

	// Auto-capture timing
	MinPullDuration time.Duration // continuous WOT time to arm pull (default 0.8s)
	PostPullSettle  time.Duration // settle time after lift-off before evaluating coverage (default 2.0s)
}

// DefaultBaseBoostConfig returns EU0DF25O-verified defaults for base-boost calibration.
func DefaultBaseBoostConfig() BaseBoostConfig {
	return BaseBoostConfig{
		MinPedalPct:             95.0,
		MaxPWMPct:               2.5,
		MinLoadHeadroomMgC:      15.0,
		MaxThrottleDropBar:      0.05,
		MinSpoolDelaySec:        0.60,
		MaxDPdtBarPerSec:        0.35,
		MinTEngineC:             75.0,
		FCutLockoutSec:          1.2,
		KnockThresholdDeg:       -0.5,
		MinRPMToCalibrate:       1640.0,
		TargetMinRPM:            2020.0,
		TargetMaxRPM:            5440.0,
		MinSamplesPerBin:        5,
		MinCoveredBins:          7,
		PLimOffsetMgC:           -20.0,
		ILimOffsetMgC:           -20.0,
		SmoothingPct:            100.0,
		MaxStepMgC:              150.0,
		InterpolateInteriorGaps: true,
		MinPullDuration:         800 * time.Millisecond,
		PostPullSettle:          2 * time.Second,
	}
}

// Normalized returns a copy of cfg with safe bounds applied.
func (c BaseBoostConfig) Normalized() BaseBoostConfig {
	def := DefaultBaseBoostConfig()
	if c.MinPedalPct <= 0 || c.MinPedalPct > 100 {
		c.MinPedalPct = def.MinPedalPct
	}
	if c.MaxPWMPct <= 0 {
		c.MaxPWMPct = def.MaxPWMPct
	}
	if c.MinLoadHeadroomMgC < 0 {
		c.MinLoadHeadroomMgC = 0
	}
	if c.MaxThrottleDropBar <= 0 {
		c.MaxThrottleDropBar = def.MaxThrottleDropBar
	}
	if c.MinSpoolDelaySec < 0 {
		c.MinSpoolDelaySec = 0
	}
	if c.MaxDPdtBarPerSec <= 0 {
		c.MaxDPdtBarPerSec = def.MaxDPdtBarPerSec
	}
	if c.MinTEngineC < 0 {
		c.MinTEngineC = def.MinTEngineC
	}
	if c.FCutLockoutSec < 0 {
		c.FCutLockoutSec = 0
	}
	if c.KnockThresholdDeg >= 0 {
		c.KnockThresholdDeg = def.KnockThresholdDeg
	}
	if c.MinRPMToCalibrate < 1000 {
		c.MinRPMToCalibrate = 1000
	}
	if c.TargetMinRPM <= 0 {
		c.TargetMinRPM = def.TargetMinRPM
	}
	if c.TargetMaxRPM < c.TargetMinRPM {
		c.TargetMaxRPM = def.TargetMaxRPM
	}
	if c.MinSamplesPerBin < 1 {
		c.MinSamplesPerBin = def.MinSamplesPerBin
	}
	if c.MinCoveredBins < 1 {
		c.MinCoveredBins = 1
	}
	if c.SmoothingPct <= 0 || c.SmoothingPct > 100 {
		c.SmoothingPct = def.SmoothingPct
	}
	if c.MaxStepMgC <= 0 {
		c.MaxStepMgC = def.MaxStepMgC
	}
	if c.MinPullDuration <= 0 {
		c.MinPullDuration = def.MinPullDuration
	}
	if c.PostPullSettle <= 0 {
		c.PostPullSettle = def.PostPullSettle
	}
	return c
}

// BaseBoostMapData holds the binary tables required to evaluate and calibrate
// BoostCal.P_LimTab and BoostCal.I_LimTab.
type BaseBoostMapData struct {
	NEngSP        []float64 // BoostCal.n_EngSP (16 RPM breakpoints)
	PLimTab       []float64 // BoostCal.P_LimTab (16 mg/c values @ 40°C / 1013 mbar)
	ILimTab       []float64 // BoostCal.I_LimTab (16 mg/c values @ 40°C / 1013 mbar)
	HysteresPct   float64   // BoostCal.Hysteres (%)
	AirLimTempSP  []float64 // AirCompCal.T_AirLimSP (°C) for fallback LimComp reconstruction
	AirLimTempTab []float64 // AirCompCal.AirLimTab (raw 1000=1.000)
}

// LoadBaseBoostMapData reads BoostCal.n_EngSP, P_LimTab, I_LimTab, Hysteres,
// and AirCompCal fallback tables from fw.
func LoadBaseBoostMapData(fw symbol.FirmwareFile) (*BaseBoostMapData, error) {
	if fw == nil {
		return nil, fmt.Errorf("no binary loaded")
	}
	nSym := fw.GetByName("BoostCal.n_EngSP")
	pSym := fw.GetByName("BoostCal.P_LimTab")
	iSym := fw.GetByName("BoostCal.I_LimTab")
	if nSym == nil || pSym == nil || iSym == nil {
		return nil, fmt.Errorf("binary missing BoostCal.n_EngSP, BoostCal.P_LimTab, or BoostCal.I_LimTab")
	}
	nAxis := nSym.Float64s()
	pTab := pSym.Float64s()
	iTab := iSym.Float64s()
	if len(nAxis) == 0 || len(nAxis) != len(pTab) || len(nAxis) != len(iTab) {
		return nil, fmt.Errorf("BoostCal limit table length mismatch (n_EngSP=%d, P_LimTab=%d, I_LimTab=%d)",
			len(nAxis), len(pTab), len(iTab))
	}
	md := &BaseBoostMapData{
		NEngSP:      slices.Clone(nAxis),
		PLimTab:     slices.Clone(pTab),
		ILimTab:     slices.Clone(iTab),
		HysteresPct: 2.0,
	}
	if hSym := fw.GetByName("BoostCal.Hysteres"); hSym != nil {
		if vals := hSym.Float64s(); len(vals) > 0 {
			md.HysteresPct = vals[0]
		}
	}
	if spSym := fw.GetByName("AirCompCal.T_AirLimSP"); spSym != nil {
		md.AirLimTempSP = slices.Clone(spSym.Float64s())
	}
	if tabSym := fw.GetByName("AirCompCal.AirLimTab"); tabSym != nil {
		md.AirLimTempTab = slices.Clone(tabSym.Float64s())
	}
	return md, nil
}

// ReconstructLimComp computes the standard T7 AirComp.LimComp factor (1000=1.000)
// from IAT (via AirCompCal.T_AirLimSP / AirLimTab) and optional ambient pressure
// (mbar, defaulting to 1013 mbar = 1.000), matching EU0DF25O 0x0000EB82..0x0000EC10.
func (m *BaseBoostMapData) ReconstructLimComp(tAirInletC float64, pAmbientMbar float64, hasPAmb bool) float64 {
	tempComp := 1000.0
	if m != nil && len(m.AirLimTempSP) > 0 && len(m.AirLimTempSP) == len(m.AirLimTempTab) && !math.IsNaN(tAirInletC) {
		tempComp = lookup1DLinear(m.AirLimTempSP, m.AirLimTempTab, tAirInletC)
	}
	presComp := 1000.0
	if hasPAmb && !math.IsNaN(pAmbientMbar) && pAmbientMbar > 500 && pAmbientMbar < 1200 {
		presComp = (pAmbientMbar * 1000.0) / 1013.0
	}
	return (tempComp * presComp) / 1000.0
}

// BaseBoostSample holds one chronological sample for base-boost calibration.
type BaseBoostSample struct {
	TimeSec  float64
	FileID   int // separates multiple offline logs so derivatives/lockouts never bleed across files
	RPM      float64
	MAF      float64 // MAF.m_AirInlet (mg/c)
	MAFBoost float64 // MAF.m_AirInletBoost (mg/c, optional fallback)
	SetValue float64 // Boost.SetValue or m_Request (mg/c)
	HasSetV  bool
	PedalOut float64 // Out.X_AccPedal (%)
	HasPedal bool
	PWMPct   float64 // Out.PWM_BoostCntrl (%)
	HasPWM   bool
	PressBar        float64 // ActualIn.p_AirInlet (bar abs)
	HasPress        bool
	PBefThrottle    float64 // In.p_AirBefThrottle (bar abs, optional unthrottled verification)
	HasPBefThrottle bool
	TEngine  float64 // ActualIn.T_Engine (°C)
	HasTEng  bool
	TAirInl  float64 // ActualIn.T_AirInlet (°C)
	HasTAir  bool
	LimComp  float64 // AirComp.LimComp (raw 1000 = 1.000)
	HasLimC  bool
	PAmbMbar float64 // In.p_AirAmbient (mbar, optional)
	HasPAmb  bool
	FCut     float64 // FCut.CutStatus
	IgnOff   float64 // IgnProt.fi_Offset (°)
	HasIgn   bool
	KnkCnt   [4]float64
	HasKnk   bool

	GearCode        int
	HasGear         bool
	ActiveAirDem    int
	HasActiveAirDem bool
	VehicleSpeed    float64
	HasVehicleSpeed bool

	STPPart    int
	HasSTPPart bool
	STIPart    int
	HasSTIPart bool
}

// BaseBoostRejectionStats records why samples were excluded during calibration.
type BaseBoostRejectionStats struct {
	TotalSamples     int
	ValidSamples     int
	HighPWM          int // Out.PWM_BoostCntrl > MaxPWMPct (BPC active, not base boost)
	LowPedalOrSpool  int // Out.X_AccPedal < MinPedalPct or within MinSpoolDelaySec
	ThrottleLimited  int // Boost.SetValue - MAF < MinLoadHeadroomMgC
	DerivRejected    int // |dP/dt| > MaxDPdtBarPerSec
	FCutRejected     int
	TempRejected     int
	KnockRejected    int
	LimiterRejected  int // ECMStat.ST_ActiveAirDem / GearGate rejected
	OutOfRPMRange    int // RPM < MinRPMToCalibrate or outside breakpoint tolerance
}

// BaseBoostBinDiag summarizes calibration statistics for one BoostCal.n_EngSP breakpoint.
type BaseBoostBinDiag struct {
	Index            int
	RPM              float64
	InTargetRange    bool
	Hits             int
	RawBaseMgC       float64 // median measured MAF.m_AirInlet (mg/c)
	MedianLimComp    float64 // median AirComp.LimComp (1000 = 1.000)
	NormBaseMgC      float64 // median MAF / (LimComp/1000) (mg/c @ 40°C, 1013 mbar)
	CurrentPLim      float64
	ProposedPLim     float64
	DeltaPLim        float64
	CurrentILim      float64
	ProposedILim     float64
	DeltaILim        float64
	Updated          bool
	Interpolated     bool
	StepClamped      bool
	PreservedLowRPM  bool
	STPPctActive     float64 // % of valid samples where ST_PPartEnable == 1 (diagnostic)
	STIPctActive     float64 // % of valid samples where ST_IPartEnable == 1 (diagnostic)
}

// BaseBoostResult holds the complete calibration output for BoostCal.P_LimTab & I_LimTab.
type BaseBoostResult struct {
	Config            BaseBoostConfig
	NEngSP            []float64
	CurrentPLimTab    []float64
	ProposedPLimTab   []float64
	CurrentILimTab    []float64
	ProposedILimTab   []float64
	Bins              []BaseBoostBinDiag
	Rejections        BaseBoostRejectionStats
	UpdatedBins       int
	MeasuredBins      int
	InterpolatedBins  int
	TargetBinsTotal   int
	TargetBinsCovered int
	UsedDirectLimComp int
	UsedReconLimComp  int
	Warnings          []string
}

// ReadyToAutoFinish reports whether enough target RPM breakpoints have been
// covered with >= MinSamplesPerBin valid steady base-boost samples.
func (r BaseBoostResult) ReadyToAutoFinish() bool {
	if r.TargetBinsTotal == 0 {
		return false
	}
	req := min(r.Config.MinCoveredBins, r.TargetBinsTotal)
	return r.TargetBinsCovered >= req
}

// ComputeBaseBoostCalibration evaluates samples against mapData and returns
// AirComp.LimComp-normalized BoostCal.P_LimTab and BoostCal.I_LimTab proposals.
func ComputeBaseBoostCalibration(
	mapData *BaseBoostMapData,
	samples []BaseBoostSample,
	cfg BaseBoostConfig,
	gate GearGateConfig,
) BaseBoostResult {
	cfg = cfg.Normalized()
	res := BaseBoostResult{
		Config: cfg,
	}
	if mapData == nil || len(mapData.NEngSP) == 0 {
		res.Warnings = append(res.Warnings, "No BoostCal.n_EngSP / P_LimTab / I_LimTab loaded from binary.")
		return res
	}

	n := len(mapData.NEngSP)
	res.NEngSP = slices.Clone(mapData.NEngSP)
	res.CurrentPLimTab = slices.Clone(mapData.PLimTab)
	res.ProposedPLimTab = slices.Clone(mapData.PLimTab)
	res.CurrentILimTab = slices.Clone(mapData.ILimTab)
	res.ProposedILimTab = slices.Clone(mapData.ILimTab)
	res.Bins = make([]BaseBoostBinDiag, n)

	for k := 0; k < n; k++ {
		rpm := mapData.NEngSP[k]
		inTarget := rpm >= cfg.TargetMinRPM-1e-6 && rpm <= cfg.TargetMaxRPM+1e-6 && rpm >= cfg.MinRPMToCalibrate-1e-6
		if inTarget {
			res.TargetBinsTotal++
		}
		res.Bins[k] = BaseBoostBinDiag{
			Index:           k,
			RPM:             rpm,
			InTargetRange:   inTarget,
			CurrentPLim:     mapData.PLimTab[k],
			ProposedPLim:    mapData.PLimTab[k],
			CurrentILim:     mapData.ILimTab[k],
			ProposedILim:    mapData.ILimTab[k],
			PreservedLowRPM: rpm < cfg.MinRPMToCalibrate-1e-6,
		}
	}

	if len(samples) == 0 {
		return res
	}

	binNorm := make([][]float64, n)
	binRaw := make([][]float64, n)
	binLimC := make([][]float64, n)
	binSTP := make([]int, n)
	binSTPCnt := make([]int, n)
	binSTI := make([]int, n)
	binSTICnt := make([]int, n)

	// Group samples by FileID so timestamps/derivatives/lockouts never cross file boundaries.
	type span struct{ start, end int }
	var spans []span
	for i := 0; i < len(samples); {
		j := i + 1
		for j < len(samples) && samples[j].FileID == samples[i].FileID {
			j++
		}
		spans = append(spans, span{i, j})
		i = j
	}

	const derivWinSec = 0.200

	for _, sp := range spans {
		seg := samples[sp.start:sp.end]
		lbIdx := 0
		hasWOT := false
		wotStart := 0.0
		fcutLockUntil := math.Inf(-1)
		var prevKnk [4]float64
		hasPrevKnk := false
		prevGear := 0

		for i, s := range seg {
			res.Rejections.TotalSamples++

			for lbIdx+1 < i && (s.TimeSec-seg[lbIdx+1].TimeSec) >= derivWinSec-1e-9 {
				lbIdx++
			}

			// Track FCut lockout chronologically before skipping rows.
			if s.FCut != 0 {
				if until := s.TimeSec + cfg.FCutLockoutSec; until > fcutLockUntil {
					fcutLockUntil = until
				}
			}

			// Detect knock-counter increments chronologically.
			knkInc := false
			if s.HasKnk {
				if hasPrevKnk {
					for c := 0; c < 4; c++ {
						if s.KnkCnt[c] > prevKnk[c]+1e-9 {
							knkInc = true
						}
					}
				}
				prevKnk = s.KnkCnt
				hasPrevKnk = true
			}

			// Track WOT onset (Out.X_AccPedal >= MinPedalPct).
			pedalOK := !s.HasPedal || s.PedalOut >= cfg.MinPedalPct
			if pedalOK {
				if !hasWOT {
					hasWOT = true
					wotStart = s.TimeSec
				}
			} else {
				hasWOT = false
			}

			// 1. Require base-boost PWM (<= MaxPWMPct) when Out.PWM_BoostCntrl is present.
			if s.HasPWM && s.PWMPct > cfg.MaxPWMPct {
				res.Rejections.HighPWM++
				prevGear = s.GearCode
				continue
			}

			// 2. WOT & turbo spool-up delay gate.
			if !pedalOK || (s.TimeSec-wotStart) < cfg.MinSpoolDelaySec-1e-9 {
				res.Rejections.LowPedalOrSpool++
				prevGear = s.GearCode
				continue
			}

			// 3. FCut + recovery lockout.
			if s.FCut != 0 || s.TimeSec <= fcutLockUntil {
				res.Rejections.FCutRejected++
				prevGear = s.GearCode
				continue
			}

			// 4. Coolant warmup gate.
			if s.HasTEng && !math.IsNaN(s.TEngine) && s.TEngine < cfg.MinTEngineC {
				res.Rejections.TempRejected++
				prevGear = s.GearCode
				continue
			}

			// 5. Knock gate (exclude isolated T7 knock-adaptation test pulses <= 250 ms).
			if knkInc || (s.HasIgn && !math.IsNaN(s.IgnOff) && s.IgnOff < cfg.KnockThresholdDeg && !isBaseBoostAdaptPulse(seg, i)) {
				res.Rejections.KnockRejected++
				prevGear = s.GearCode
				continue
			}

			maf := s.MAF
			if maf <= 0 {
				maf = s.MAFBoost
			}
			if maf <= 0 || s.RPM <= 0 {
				res.Rejections.OutOfRPMRange++
				prevGear = s.GearCode
				continue
			}

			// 6. ActiveAirDem / Gear slippage gate (rejects TCM shift cuts, ESP, decel, etc.).
			// Allow gear-torque limiter (61) during base-boost calibration ONLY when
			// Boost.SetValue still exceeds mechanical base boost by >= 30 mg/c and
			// throttle pressure drop (p_AirBefThrottle - p_AirInlet) proves WOT.
			allowUnthrottledAirDem61 := s.HasActiveAirDem && s.ActiveAirDem == 61 &&
				s.HasSetV && s.SetValue > 0 && (s.SetValue-maf) >= math.Max(cfg.MinLoadHeadroomMgC, 30.0) &&
				(!s.HasPBefThrottle || !s.HasPress || (s.PBefThrottle-s.PressBar) <= cfg.MaxThrottleDropBar)
			if s.HasActiveAirDem && !allowUnthrottledAirDem61 {
				if IsActiveAirDemRejected(s.ActiveAirDem, s.IgnOff, s.HasIgn) {
					res.Rejections.LimiterRejected++
					prevGear = s.GearCode
					continue
				}
			}
			if s.HasGear {
				// Reject mid-pull lockup slip (11->7, 12->8, 13->9) or Reverse/Neutral/G1.
				if IsSlipTransition(prevGear, s.GearCode) || s.GearCode == 0 || s.GearCode == 2 || s.GearCode == 3 || s.GearCode == 5 || s.GearCode == 21 {
					res.Rejections.LimiterRejected++
					prevGear = s.GearCode
					continue
				}
				// Evaluate torque ceiling when gate is configured. For base-boost
				// calibration (PWM <= 2.5%), Gear 2 (codes 6/22) is accepted when
				// below TorqueCal.M_ManGearLim[2] so high-RPM base boost can be swept
				// safely at legal speeds without requiring 3rd-gear top speed.
				if len(gate.MManGearLim) > 0 {
					if s.GearCode == 6 || s.GearCode == 22 {
						if len(gate.MManGearLim) > 2 && gate.EstimateTorqueNm(maf, s.RPM) >= gate.MManGearLim[2] {
							res.Rejections.LimiterRejected++
							prevGear = s.GearCode
							continue
						}
					} else {
						gr := gate.EvaluateSample(SampleGateInput{
							HasGearChannel:  true,
							GearCode:        s.GearCode,
							PrevGearCode:    prevGear,
							HasPedal:        s.HasPedal,
							PedalOut:        s.PedalOut,
							HasActiveAirDem: s.HasActiveAirDem && !allowUnthrottledAirDem61,
							ActiveAirDem:    s.ActiveAirDem,
							HasIgnOffset:    s.HasIgn,
							IgnOffset:       s.IgnOff,
							TargetMgC:       maf,
							RPM:             s.RPM,
						})
						if !gr.Accepted {
							res.Rejections.LimiterRejected++
							prevGear = s.GearCode
							continue
						}
					}
				}
			}
			prevGear = s.GearCode

			// 7. Unthrottled headroom check: Boost.SetValue must exceed MAF and
			// throttle pressure drop must stay minimal so the throttle plate is
			// wide open and NOT restricting airmass below base boost.
			if s.HasSetV && s.SetValue > 0 && (s.SetValue-maf) < cfg.MinLoadHeadroomMgC {
				res.Rejections.ThrottleLimited++
				continue
			}
			if s.HasPBefThrottle && s.HasPress && (s.PBefThrottle-s.PressBar) > cfg.MaxThrottleDropBar {
				res.Rejections.ThrottleLimited++
				continue
			}

			// 8. Steady-pressure gate (|dP/dt| <= MaxDPdtBarPerSec over 200 ms window).
			if s.HasPress && i > 0 && seg[lbIdx].HasPress {
				if dt := s.TimeSec - seg[lbIdx].TimeSec; dt > 0 {
					dpdt := math.Abs(s.PressBar-seg[lbIdx].PressBar) / dt
					if dpdt > cfg.MaxDPdtBarPerSec {
						res.Rejections.DerivRejected++
						continue
					}
				}
			}

			// 9. RPM breakpoint assignment (preserve idle/low-RPM < MinRPMToCalibrate).
			if s.RPM < cfg.MinRPMToCalibrate-1e-6 {
				res.Rejections.OutOfRPMRange++
				continue
			}
			k := nearestIdx(mapData.NEngSP, s.RPM)
			if mapData.NEngSP[k] < cfg.MinRPMToCalibrate-1e-6 {
				res.Rejections.OutOfRPMRange++
				continue
			}
			// Enforce half-bin RPM tolerance so extreme out-of-range samples don't bias edge bins.
			halfTol := rpmBinHalfWidth(mapData.NEngSP, k)
			if math.Abs(s.RPM-mapData.NEngSP[k]) > halfTol {
				res.Rejections.OutOfRPMRange++
				continue
			}

			// 10. Normalize by AirComp.LimComp / 1000.0 (EU0DF25O 0x0001B8F4 & 0x0001B968).
			var limComp float64
			if s.HasLimC && s.LimComp >= 500 && s.LimComp <= 1500 {
				limComp = s.LimComp
				res.UsedDirectLimComp++
			} else {
				tAir := 40.0
				if s.HasTAir && !math.IsNaN(s.TAirInl) {
					tAir = s.TAirInl
				}
				limComp = mapData.ReconstructLimComp(tAir, s.PAmbMbar, s.HasPAmb)
				res.UsedReconLimComp++
			}
			if limComp < 500 {
				limComp = 1000
			}
			normBase := maf / (limComp / 1000.0)

			binNorm[k] = append(binNorm[k], normBase)
			binRaw[k] = append(binRaw[k], maf)
			binLimC[k] = append(binLimC[k], limComp)
			if s.HasSTPPart {
				binSTPCnt[k]++
				if s.STPPart != 0 {
					binSTP[k]++
				}
			}
			if s.HasSTIPart {
				binSTICnt[k]++
				if s.STIPart != 0 {
					binSTI[k]++
				}
			}
			res.Rejections.ValidSamples++
		}
	}

	if res.UsedReconLimComp > 0 && res.UsedDirectLimComp == 0 {
		res.Warnings = append(res.Warnings,
			"AirComp.LimComp was not present; normalized using AirCompCal.AirLimTab(IAT) @ 1013 mbar. Add AirComp.LimComp to your preset for exact ambient+IAT compensation.")
	}

	// Aggregate measured bins via median.
	measured := make([]bool, n)
	measNorm := make([]float64, n)
	firstHit, lastHit := -1, -1
	for k := 0; k < n; k++ {
		hits := len(binNorm[k])
		res.Bins[k].Hits = hits
		if binSTPCnt[k] > 0 {
			res.Bins[k].STPPctActive = 100.0 * float64(binSTP[k]) / float64(binSTPCnt[k])
		}
		if binSTICnt[k] > 0 {
			res.Bins[k].STIPctActive = 100.0 * float64(binSTI[k]) / float64(binSTICnt[k])
		}
		if hits > 0 {
			res.Bins[k].RawBaseMgC = medianSlice(binRaw[k])
			res.Bins[k].MedianLimComp = medianSlice(binLimC[k])
			res.Bins[k].NormBaseMgC = medianSlice(binNorm[k])
		}
		if hits >= cfg.MinSamplesPerBin && !res.Bins[k].PreservedLowRPM {
			measured[k] = true
			measNorm[k] = res.Bins[k].NormBaseMgC
			res.MeasuredBins++
			if res.Bins[k].InTargetRange {
				res.TargetBinsCovered++
			}
			if firstHit < 0 {
				firstHit = k
			}
			lastHit = k
		}
	}

	// Optionally interpolate unhit interior RPM bins strictly between measured neighbors.
	finalNorm := slices.Clone(measNorm)
	hasFinal := slices.Clone(measured)
	if cfg.InterpolateInteriorGaps && firstHit >= 0 && lastHit > firstHit {
		for k := firstHit + 1; k < lastHit; k++ {
			if measured[k] || res.Bins[k].PreservedLowRPM {
				continue
			}
			lo := k - 1
			for lo >= firstHit && !measured[lo] {
				lo--
			}
			hi := k + 1
			for hi <= lastHit && !measured[hi] {
				hi++
			}
			if lo >= firstHit && hi <= lastHit {
				denom := mapData.NEngSP[hi] - mapData.NEngSP[lo]
				t := 0.5
				if denom > 0 {
					t = (mapData.NEngSP[k] - mapData.NEngSP[lo]) / denom
				}
				finalNorm[k] = measNorm[lo] + t*(measNorm[hi]-measNorm[lo])
				hasFinal[k] = true
				res.Bins[k].Interpolated = true
				res.Bins[k].NormBaseMgC = finalNorm[k]
				res.InterpolatedBins++
			}
		}
	}

	// Compute proposed P_LimTab and I_LimTab with smoothing, step clamp, hard
	// bounds, and invariant P_LimTab[k] <= I_LimTab[k].
	alpha := cfg.SmoothingPct / 100.0
	for k := 0; k < n; k++ {
		if !hasFinal[k] {
			continue
		}
		targetP := finalNorm[k] + cfg.PLimOffsetMgC
		targetI := finalNorm[k] + cfg.ILimOffsetMgC

		curP := mapData.PLimTab[k]
		curI := mapData.ILimTab[k]

		newP := curP + alpha*(targetP-curP)
		newI := curI + alpha*(targetI-curI)

		clamped := false
		if d := newP - curP; math.Abs(d) > cfg.MaxStepMgC {
			if d > 0 {
				newP = curP + cfg.MaxStepMgC
			} else {
				newP = curP - cfg.MaxStepMgC
			}
			clamped = true
		}
		if d := newI - curI; math.Abs(d) > cfg.MaxStepMgC {
			if d > 0 {
				newI = curI + cfg.MaxStepMgC
			} else {
				newI = curI - cfg.MaxStepMgC
			}
			clamped = true
		}

		newP = math.Round(math.Min(math.Max(newP, BaseBoostMinAbsMgC), BaseBoostMaxAbsMgC))
		newI = math.Round(math.Min(math.Max(newI, BaseBoostMinAbsMgC), BaseBoostMaxAbsMgC))
		// In Trionic 7, P-part should enable at or before I-part.
		if newP > newI {
			newP = newI
		}

		res.ProposedPLimTab[k] = newP
		res.ProposedILimTab[k] = newI
		res.Bins[k].ProposedPLim = newP
		res.Bins[k].ProposedILim = newI
		res.Bins[k].DeltaPLim = newP - curP
		res.Bins[k].DeltaILim = newI - curI
		res.Bins[k].Updated = true
		res.Bins[k].StepClamped = clamped
		res.UpdatedBins++
	}

	return res
}

func rpmBinHalfWidth(axis []float64, idx int) float64 {
	n := len(axis)
	if n <= 1 {
		return 250.0
	}
	var loSpan, hiSpan float64
	if idx == 0 {
		loSpan = axis[1] - axis[0]
		hiSpan = loSpan
	} else if idx == n-1 {
		loSpan = axis[n-1] - axis[n-2]
		hiSpan = loSpan
	} else {
		loSpan = axis[idx] - axis[idx-1]
		hiSpan = axis[idx+1] - axis[idx]
	}
	return 0.55 * math.Max(loSpan, hiSpan)
}

func medianSlice(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := slices.Clone(vals)
	slices.Sort(cp)
	m := len(cp) / 2
	if len(cp)%2 == 1 {
		return cp[m]
	}
	return 0.5 * (cp[m-1] + cp[m])
}

func lookup1DLinear(xs, ys []float64, x float64) float64 {
	n := len(xs)
	if n == 0 {
		return 1000.0
	}
	if n == 1 || x <= xs[0] {
		return ys[0]
	}
	if x >= xs[n-1] {
		return ys[n-1]
	}
	for i := 0; i < n-1; i++ {
		if x >= xs[i] && x <= xs[i+1] {
			dx := xs[i+1] - xs[i]
			if dx <= 0 {
				return ys[i]
			}
			t := (x - xs[i]) / dx
			return ys[i] + t*(ys[i+1]-ys[i])
		}
	}
	return ys[n-1]
}

// isBaseBoostAdaptPulse detects T7's isolated <= -8° single-combustion
// knock-adaptation pulse (<= 250 ms with zero KnkCntCyl increment).
func isBaseBoostAdaptPulse(samples []BaseBoostSample, idx int) bool {
	s := samples[idx]
	if !s.HasIgn || s.IgnOff > -8.0 {
		return false
	}
	startIdx := idx
	for startIdx > 0 && samples[startIdx-1].HasIgn && samples[startIdx-1].IgnOff < -0.5 {
		startIdx--
	}
	endIdx := idx
	for endIdx+1 < len(samples) && samples[endIdx+1].HasIgn && samples[endIdx+1].IgnOff < -0.5 {
		endIdx++
	}
	if samples[endIdx].TimeSec-samples[startIdx].TimeSec > 0.250 {
		return false
	}
	if startIdx > 0 && samples[endIdx].HasKnk && samples[startIdx-1].HasKnk {
		for c := 0; c < 4; c++ {
			if samples[endIdx].KnkCnt[c] > samples[startIdx-1].KnkCnt[c]+1e-9 {
				return false
			}
		}
	}
	return true
}

// BaseBoostLock safely engages and restores T7 base-boost mode in live SRAM
// without ever mutating shadow_bin.
//
// EU0DF25O (0x0001B5F0..0x0001B89C):
//   - Setting BoostCal.ST_Enable = 0 skips recalculation of BoostProt.PWMCalc
//     and continuously outputs the stale RAM_BoostProt.PWMCalc (which at idle
//     is 0x03D4 = 98.0% due to BoostProt.NoiseReduction!).
//   - Engage() therefore:
//       1. Sets BoostCal.EnableBoostAdap = 0 (freezes adaptation)
//       2. Sets BoostCal.ST_Enable = 0
//       3. IMMEDIATELY sets BoostProt.PWMCalc = 20 (0x0014 = 2.0% PWM -> BPC unenergized)
//       4. Clears BoostProt.ST_PWM2Perc = 0 so 0x0001B8B0 keeps updating ST_IPartEnable
//       5. Verifies BoostCal.ST_Enable == 0 and BoostProt.PWMCalc == 20 via SRAM readback;
//          if step 3 fails, immediately attempts rollback of BoostCal.ST_Enable = 1!
type BaseBoostLock struct {
	opMu    sync.Mutex // serializes Engage / Restore SRAM sequences
	mu      sync.Mutex // guards origSTEnable / origAdapEn snapshots only (never held across SRAM I/O)
	session *Session

	engaged      atomic.Bool // lock-free so TOPIC_FRAME and UI never deadlock with Engage/Restore
	touched      atomic.Bool // SRAM may hold lock values, even if Engage failed partway
	origSTEnable []byte
	origAdapEn   []byte
	origSTVal    float64
	origAdapVal  float64
	hasOrigAdap  bool
}

// NewBaseBoostLock creates a BaseBoostLock bound to session.
func NewBaseBoostLock(session *Session) *BaseBoostLock {
	return &BaseBoostLock{session: session, origSTVal: 1, origAdapVal: 1}
}

// RestoredStatusSummary reports the exact original BoostCal.ST_Enable and
// BoostCal.EnableBoostAdap values snapshotted from flash and restored to SRAM.
func (l *BaseBoostLock) RestoredStatusSummary() string {
	l.mu.Lock()
	stVal := l.origSTVal
	adapVal := l.origAdapVal
	hasAdap := l.hasOrigAdap
	l.mu.Unlock()
	if hasAdap {
		return fmt.Sprintf("BoostCal.ST_Enable=%.0f verified, BoostCal.EnableBoostAdap=%.0f restored", stVal, adapVal)
	}
	return fmt.Sprintf("BoostCal.ST_Enable=%.0f verified", stVal)
}

// IsEngaged reports whether base-boost SRAM lock is currently active.
// Lock-free so it is safe to call from the live logger's TOPIC_FRAME goroutine
// while Engage or Restore is waiting on SRAM I/O.
func (l *BaseBoostLock) IsEngaged() bool {
	return l.engaged.Load()
}

// NeedsRestore reports whether SRAM may hold any lock value: while the lock is
// engaged or engaging, and after an Engage or Restore that failed partway.
func (l *BaseBoostLock) NeedsRestore() bool {
	return l.touched.Load()
}

// Engage locks the ECU into base-boost mode (2.0% PWM) via verified SRAM
// writes. If any step fails, normal boost is restored before it returns.
func (l *BaseBoostLock) Engage() error {
	l.opMu.Lock()
	defer l.opMu.Unlock()
	if l.session == nil || l.session.ShadowFW() == nil {
		return fmt.Errorf("no binary loaded for base-boost lock")
	}
	fw := l.session.ShadowFW()
	stSym := fw.GetByName("BoostCal.ST_Enable")
	pwmSym := fw.GetByName("BoostProt.PWMCalc")
	if stSym == nil || pwmSym == nil {
		return fmt.Errorf("binary missing BoostCal.ST_Enable or BoostProt.PWMCalc")
	}

	adapSym := fw.GetByName("BoostCal.EnableBoostAdap")
	l.mu.Lock()
	if l.origSTEnable == nil {
		orig := slices.Clone(stSym.Bytes())
		if len(orig) != int(stSym.Length) {
			orig = stSym.EncodeFloat64s([]float64{1})
			l.origSTVal = 1
		} else if vals := stSym.Float64s(); len(vals) > 0 {
			l.origSTVal = vals[0]
		} else {
			l.origSTVal = 1
		}
		l.origSTEnable = orig
	}
	if adapSym != nil && l.origAdapEn == nil {
		orig := slices.Clone(adapSym.Bytes())
		if len(orig) != int(adapSym.Length) {
			orig = adapSym.EncodeFloat64s([]float64{1})
			l.origAdapVal = 1
		} else if vals := adapSym.Float64s(); len(vals) > 0 {
			l.origAdapVal = vals[0]
		} else {
			l.origAdapVal = 1
		}
		l.hasOrigAdap = true
		l.origAdapEn = orig
	}
	l.mu.Unlock()

	// Mark SRAM as touched before the first write: a write that fails may still
	// have reached the ECU.
	before := l.touched.Swap(true)
	fail := func(err error) error {
		if notSent(err) && !before {
			l.touched.Store(false)
			return err
		}
		if rerr := l.restoreLocked(); rerr != nil {
			return fmt.Errorf("%w (normal boost could NOT be restored: %v)", err, rerr)
		}
		return fmt.Errorf("%w (normal boost restored)", err)
	}

	// 1. Freeze boost adaptation while on wastegate spring pressure.
	if adapSym != nil {
		zeroAdap := adapSym.EncodeFloat64s([]float64{0})
		if err := l.session.WriteRuntimeSRAMWithRetry("BoostCal.EnableBoostAdap", zeroAdap, DefaultMaxRetries, DefaultRetryDelaysMS, false); err != nil {
			return fail(fmt.Errorf("freeze BoostCal.EnableBoostAdap failed: %w", err))
		}
		before = true
	}

	// 2. Disable BoostCal.ST_Enable so 0x0001B5E0 jumps to 0x0001B882.
	zeroST := stSym.EncodeFloat64s([]float64{0})
	if err := l.session.WriteRuntimeSRAMWithRetry("BoostCal.ST_Enable", zeroST, DefaultMaxRetries, DefaultRetryDelaysMS, false); err != nil {
		return fail(fmt.Errorf("disable BoostCal.ST_Enable failed: %w", err))
	}
	before = true

	// 3. CRITICAL: Immediately force BoostProt.PWMCalc = 20 (2.0% PWM) so
	// stale 98% NoiseReduction PWM is NEVER sent to the BPC!
	pwm20 := pwmSym.EncodeFloat64s([]float64{BaseBoostPWMRaw})
	if err := l.session.WriteRuntimeSRAMWithRetry("BoostProt.PWMCalc", pwm20, DefaultMaxRetries, DefaultRetryDelaysMS, false); err != nil {
		return fail(fmt.Errorf("CRITICAL: failed to set BoostProt.PWMCalc=20 after ST_Enable=0: %w", err))
	}

	// 4. Clear stale ST_PWM2Perc (often 1 when armed while stationary) so
	// BoostProt.ST_IPartEnable continues updating normally during the pull.
	if p2Sym := fw.GetByName("BoostProt.ST_PWM2Perc"); p2Sym != nil {
		_ = l.session.WriteRuntimeSRAMWithRetry("BoostProt.ST_PWM2Perc", p2Sym.EncodeFloat64s([]float64{0}), DefaultMaxRetries, DefaultRetryDelaysMS, false)
	}

	// 5. Verify both ST_Enable == 0 and PWMCalc == 20 via SRAM readback.
	if err := l.session.VerifySRAMBytes("BoostCal.ST_Enable", zeroST); err != nil {
		return fail(fmt.Errorf("verify BoostCal.ST_Enable=0 failed: %w", err))
	}
	if err := l.session.VerifySRAMBytes("BoostProt.PWMCalc", pwm20); err != nil {
		// Re-write once before aborting (covers rare race between step 2 & 3).
		if werr := l.session.WriteRuntimeSRAMWithRetry("BoostProt.PWMCalc", pwm20, DefaultMaxRetries, DefaultRetryDelaysMS, true); werr == nil {
			err = l.session.VerifySRAMBytes("BoostProt.PWMCalc", pwm20)
		}
		if err != nil {
			return fail(fmt.Errorf("CRITICAL: verify BoostProt.PWMCalc=20 failed: %w", err))
		}
	}

	l.engaged.Store(true)
	return nil
}

// ReassertBasePWM re-writes BoostProt.PWMCalc = 20 (2.0% PWM) if live telemetry
// shows Out.PWM_BoostCntrl > 2.5% while engaged.
func (l *BaseBoostLock) ReassertBasePWM() error {
	if !l.engaged.Load() || l.session == nil || l.session.ShadowFW() == nil {
		return nil
	}
	pwmSym := l.session.ShadowFW().GetByName("BoostProt.PWMCalc")
	if pwmSym == nil {
		return nil
	}
	return l.session.WriteRuntimeSRAMWithRetry("BoostProt.PWMCalc", pwmSym.EncodeFloat64s([]float64{BaseBoostPWMRaw}), 1, DefaultRetryDelaysMS, true)
}

// Restore re-enables BoostCal.ST_Enable and BoostCal.EnableBoostAdap in SRAM
// using their original flash bytes. Safe to call even when disarmed, and a
// no-op when NeedsRestore is false. It waits for an Engage in progress.
func (l *BaseBoostLock) Restore() error {
	l.opMu.Lock()
	defer l.opMu.Unlock()
	return l.restoreLocked()
}

// restoreLocked does the work of Restore; opMu must be held.
func (l *BaseBoostLock) restoreLocked() error {
	if !l.touched.Load() {
		return nil
	}
	if l.session == nil || l.session.ShadowFW() == nil {
		l.engaged.Store(false)
		l.touched.Store(false)
		return nil
	}
	fw := l.session.ShadowFW()
	l.mu.Lock()
	origST := slices.Clone(l.origSTEnable)
	origAdap := slices.Clone(l.origAdapEn)
	l.mu.Unlock()
	var errs []string

	if stSym := fw.GetByName("BoostCal.ST_Enable"); stSym != nil {
		restoreST := origST
		if len(restoreST) != int(stSym.Length) {
			restoreST = stSym.EncodeFloat64s([]float64{1})
		}
		if err := l.session.WriteRuntimeSRAMWithRetry("BoostCal.ST_Enable", restoreST, DefaultMaxRetries, DefaultRetryDelaysMS, true); err != nil {
			errs = append(errs, err.Error())
		} else if err := l.session.VerifySRAMBytes("BoostCal.ST_Enable", restoreST); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if adapSym := fw.GetByName("BoostCal.EnableBoostAdap"); adapSym != nil {
		restoreAdap := origAdap
		if len(restoreAdap) != int(adapSym.Length) {
			restoreAdap = adapSym.EncodeFloat64s([]float64{1})
		}
		if err := l.session.WriteRuntimeSRAMWithRetry("BoostCal.EnableBoostAdap", restoreAdap, DefaultMaxRetries, DefaultRetryDelaysMS, true); err != nil {
			errs = append(errs, err.Error())
		} else if err := l.session.VerifySRAMBytes("BoostCal.EnableBoostAdap", restoreAdap); err != nil {
			errs = append(errs, err.Error())
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("restore normal boost failed: %s", strings.Join(errs, "; "))
	}
	l.engaged.Store(false)
	l.touched.Store(false)
	return nil
}

// BaseBoostAutoPhase enumerates the automatic base-boost session lifecycle.
type BaseBoostAutoPhase string

const (
	BaseBoostIdle        BaseBoostAutoPhase = "IDLE"
	BaseBoostWaitingPull BaseBoostAutoPhase = "WAITING_PULL"
	BaseBoostPullActive  BaseBoostAutoPhase = "PULL_ACTIVE"
	BaseBoostSettling    BaseBoostAutoPhase = "SETTLING"
	BaseBoostUploading   BaseBoostAutoPhase = "UPLOADING"
	BaseBoostComplete    BaseBoostAutoPhase = "COMPLETE"
)

// BaseBoostAutoEvent is returned by BaseBoostAutoController.OnSample when a
// pull completes settling and should be evaluated (and potentially finished).
type BaseBoostAutoEvent struct {
	Generation uint64
	PullNumber int
	Samples    []BaseBoostSample // cumulative samples across all pulls in this run
}

// BaseBoostAutoController runs the hands-free base-boost pull accumulator:
//   - Watches Out.X_AccPedal >= MinPedalPct for >= MinPullDuration.
//   - Buffers samples across 1 or more pulls (with a rolling 1 s pre-buffer for
//     derivative lookback and knock-counter deltas).
//   - Emits a BaseBoostAutoEvent after PostPullSettle so the caller evaluates
//     RPM coverage, updates the table, and automatically uploads P_LimTab &
//     I_LimTab + restores ST_Enable = 1 once ReadyToAutoFinish() is true.
type BaseBoostAutoController struct {
	cfg        BaseBoostConfig
	phase      BaseBoostAutoPhase
	generation uint64
	pullCount  int

	preBuf     []bbStamped
	cumulative []BaseBoostSample
	origin     time.Time
	wotStart   time.Time
	settleAt   time.Time
	inWOT      bool
}

type bbStamped struct {
	at     time.Time
	sample BaseBoostSample
}

// NewBaseBoostAutoController creates an idle BaseBoostAutoController.
func NewBaseBoostAutoController(cfg BaseBoostConfig) *BaseBoostAutoController {
	return &BaseBoostAutoController{
		cfg:   cfg.Normalized(),
		phase: BaseBoostIdle,
	}
}

// Start resets cumulative buffers and arms pull detection.
func (a *BaseBoostAutoController) Start(cfg BaseBoostConfig) uint64 {
	a.cfg = cfg.Normalized()
	a.generation++
	a.pullCount = 0
	a.phase = BaseBoostWaitingPull
	a.preBuf = a.preBuf[:0]
	a.cumulative = a.cumulative[:0]
	a.origin = time.Time{}
	a.inWOT = false
	return a.generation
}

// Stop aborts the session and invalidates any in-flight event.
func (a *BaseBoostAutoController) Stop() {
	a.generation++
	a.phase = BaseBoostIdle
	a.inWOT = false
}

// MarkComplete marks the session finished after P_LimTab/I_LimTab upload and
// ST_Enable=1 restore succeed.
func (a *BaseBoostAutoController) MarkComplete(gen uint64) {
	if gen == a.generation {
		a.phase = BaseBoostComplete
		a.inWOT = false
	}
}

// ResumeWaiting returns to WAITING_PULL when coverage is not yet complete.
func (a *BaseBoostAutoController) ResumeWaiting(gen uint64) {
	if gen == a.generation && a.phase == BaseBoostUploading {
		a.phase = BaseBoostWaitingPull
		a.inWOT = false
	}
}

// Active reports whether the controller is actively listening for pulls.
func (a *BaseBoostAutoController) Active() bool {
	return a.phase == BaseBoostWaitingPull || a.phase == BaseBoostPullActive || a.phase == BaseBoostSettling || a.phase == BaseBoostUploading
}

// Phase returns the current BaseBoostAutoPhase.
func (a *BaseBoostAutoController) Phase() BaseBoostAutoPhase {
	return a.phase
}

// Generation returns the active session generation ID.
func (a *BaseBoostAutoController) Generation() uint64 {
	return a.generation
}

// CumulativeSamples returns a snapshot of all samples recorded in the current run.
func (a *BaseBoostAutoController) CumulativeSamples() []BaseBoostSample {
	return slices.Clone(a.cumulative)
}

// OnSample advances the state machine on each incoming telemetry frame.
func (a *BaseBoostAutoController) OnSample(s BaseBoostSample, now time.Time) *BaseBoostAutoEvent {
	if !a.Active() || a.phase == BaseBoostUploading {
		return nil
	}
	if a.origin.IsZero() {
		a.origin = now
	}
	s.TimeSec = now.Sub(a.origin).Seconds()
	s.FileID = a.pullCount

	isWOT := s.HasPedal && s.PedalOut >= a.cfg.MinPedalPct

	switch a.phase {
	case BaseBoostWaitingPull:
		// Maintain 1.0 s pre-buffer for |dP/dt| and knock-delta lookback.
		a.preBuf = append(a.preBuf, bbStamped{at: now, sample: s})
		cut := now.Add(-1 * time.Second)
		trim := 0
		for trim < len(a.preBuf) && a.preBuf[trim].at.Before(cut) {
			trim++
		}
		if trim > 0 {
			a.preBuf = a.preBuf[trim:]
		}
		if isWOT {
			if !a.inWOT {
				a.inWOT = true
				a.wotStart = now
			}
			if now.Sub(a.wotStart) >= a.cfg.MinPullDuration {
				a.pullCount++
				for _, ps := range a.preBuf {
					cp := ps.sample
					cp.FileID = a.pullCount
					a.cumulative = append(a.cumulative, cp)
				}
				a.preBuf = a.preBuf[:0]
				a.phase = BaseBoostPullActive
			}
		} else {
			a.inWOT = false
		}

	case BaseBoostPullActive:
		a.cumulative = append(a.cumulative, s)
		if !isWOT {
			a.settleAt = now
			a.phase = BaseBoostSettling
		}

	case BaseBoostSettling:
		a.cumulative = append(a.cumulative, s)
		if isWOT {
			// Driver went back WOT before settle expired: stay in pull.
			a.phase = BaseBoostPullActive
			return nil
		}
		if now.Sub(a.settleAt) >= a.cfg.PostPullSettle {
			a.phase = BaseBoostUploading
			return &BaseBoostAutoEvent{
				Generation: a.generation,
				PullNumber: a.pullCount,
				Samples:    slices.Clone(a.cumulative),
			}
		}
	}
	return nil
}

// LoadBaseBoostSamplesFromReader loads a txlogger CSV/T7L/BPL log stream into
// chronological BaseBoostSample rows tagged with fileID.
func LoadBaseBoostSamplesFromReader(name string, r io.Reader, fileID int) ([]BaseBoostSample, error) {
	lf, err := logfile.Open(name, r)
	if err != nil {
		return nil, err
	}
	defer lf.Close()

	n := lf.Len()
	out := make([]BaseBoostSample, 0, n)
	var t0 float64
	hasT0 := false

	getFirst := func(rec logfile.Record, names ...string) (float64, bool) {
		for _, k := range names {
			if v, ok := rec.Value(k); ok && !math.IsNaN(v) {
				return v, true
			}
		}
		return 0, false
	}

	for i := 0; i < n; i++ {
		rec := lf.RecordAt(i)
		ts := float64(rec.Time.UnixMilli()) / 1000.0
		if !hasT0 {
			t0 = ts
			hasT0 = true
		}
		s := BaseBoostSample{
			TimeSec: ts - t0,
			FileID:  fileID,
		}
		s.RPM, _ = getFirst(rec, "ActualIn.n_Engine", "In.n_Engine")
		s.MAF, _ = getFirst(rec, "MAF.m_AirInlet")
		s.MAFBoost, _ = getFirst(rec, "MAF.m_AirInletBoost")
		s.SetValue, s.HasSetV = getFirst(rec, "Boost.SetValue", "m_Request", "AirMassMast.m_Request")
		s.PedalOut, s.HasPedal = getFirst(rec, "Out.X_AccPedal", "ActualIn.X_AccPedal")
		s.PWMPct, s.HasPWM = getFirst(rec, "Out.PWM_BoostCntrl")
		s.PressBar, s.HasPress = getFirst(rec, "ActualIn.p_AirInlet", "In.p_AirInlet")
		s.PBefThrottle, s.HasPBefThrottle = getFirst(rec, "In.p_AirBefThrottle", "ActualIn.p_AirBefThrottle")
		s.TEngine, s.HasTEng = getFirst(rec, "ActualIn.T_Engine", "In.T_Engine")
		s.TAirInl, s.HasTAir = getFirst(rec, "ActualIn.T_AirInlet", "In.T_AirInlet")
		s.LimComp, s.HasLimC = getFirst(rec, "AirComp.LimComp")
		s.PAmbMbar, s.HasPAmb = getFirst(rec, "In.p_AirAmbient", "ActualIn.p_AirAmbient")
		if s.HasPAmb && s.PAmbMbar > 0 && s.PAmbMbar < 5.0 {
			// Convert bar to mbar if logged with CF=0.001.
			s.PAmbMbar *= 1000.0
		}
		s.FCut, _ = getFirst(rec, "FCut.CutStatus")
		s.IgnOff, s.HasIgn = getFirst(rec, "IgnProt.fi_Offset")
		if v, ok := getFirst(rec, "In.X_ActualGear"); ok {
			s.GearCode = int(math.Round(v))
			s.HasGear = true
		}
		if v, ok := getFirst(rec, "ECMStat.ST_ActiveAirDem"); ok {
			s.ActiveAirDem = int(math.Round(v))
			s.HasActiveAirDem = true
		}
		s.VehicleSpeed, s.HasVehicleSpeed = getFirst(rec, "In.v_Vehicle")
		if v, ok := getFirst(rec, "BoostProt.ST_PPartEnable"); ok {
			s.STPPart = int(math.Round(v))
			s.HasSTPPart = true
		}
		if v, ok := getFirst(rec, "BoostProt.ST_IPartEnable"); ok {
			s.STIPart = int(math.Round(v))
			s.HasSTIPart = true
		}
		for c, col := range []string{
			"KnkDetAdap.KnkCntCyl.Cyl1",
			"KnkDetAdap.KnkCntCyl.Cyl2",
			"KnkDetAdap.KnkCntCyl.Cyl3",
			"KnkDetAdap.KnkCntCyl.Cyl4",
		} {
			if v, ok := rec.Value(col); ok && !math.IsNaN(v) {
				s.KnkCnt[c] = v
				s.HasKnk = true
			}
		}
		out = append(out, s)
	}
	return out, nil
}

// BuildBaseBoostPatch builds a txlogger Tuning Pack JSON patch containing the
// calibrated BoostCal.P_LimTab and BoostCal.I_LimTab tables.
func BuildBaseBoostPatch(fw symbol.FirmwareFile, binFilename string, binBytes []byte, res BaseBoostResult) (*tuningpack.TuningPatch, error) {
	if fw == nil {
		return nil, fmt.Errorf("no binary loaded")
	}
	if res.UpdatedBins == 0 {
		return nil, fmt.Errorf("no RPM breakpoints were updated")
	}
	pSym := fw.GetByName("BoostCal.P_LimTab")
	iSym := fw.GetByName("BoostCal.I_LimTab")
	if pSym == nil || iSym == nil {
		return nil, fmt.Errorf("binary missing BoostCal.P_LimTab or BoostCal.I_LimTab")
	}
	var binHash string
	if len(binBytes) > 0 {
		binHash = tuningpack.SHA256Hex(binBytes)
	}
	reason := fmt.Sprintf(
		"Calibrated base boost across %d RPM breakpoints (%d measured, %d interpolated, %d valid WOT samples @ PWM<=%.1f%%, normalized by AirComp.LimComp; offsets P=%+.0f / I=%+.0f mg/c)",
		res.UpdatedBins, res.MeasuredBins, res.InterpolatedBins, res.Rejections.ValidSamples,
		res.Config.MaxPWMPct, res.Config.PLimOffsetMgC, res.Config.ILimOffsetMgC,
	)
	pRaw, err := json.Marshal(res.ProposedPLimTab)
	if err != nil {
		return nil, err
	}
	iRaw, err := json.Marshal(res.ProposedILimTab)
	if err != nil {
		return nil, err
	}
	return &tuningpack.TuningPatch{
		TargetBinSHA256: binHash,
		Description:     fmt.Sprintf("Base Boost Calibration (BoostCal.P_LimTab & BoostCal.I_LimTab) for %s", filepath.Base(binFilename)),
		Changes: []tuningpack.PatchChange{
			{
				Symbol:         "BoostCal.P_LimTab",
				Reason:         reason,
				Values:         pRaw,
				TxloggerString: tuningpack.SerializeTxloggerString(res.ProposedPLimTab, len(res.ProposedPLimTab), 1),
			},
			{
				Symbol:         "BoostCal.I_LimTab",
				Reason:         reason,
				Values:         iRaw,
				TxloggerString: tuningpack.SerializeTxloggerString(res.ProposedILimTab, len(res.ProposedILimTab), 1),
			},
		},
	}, nil
}

// FormatBaseBoostReport renders a concise monospace table of all 16 RPM
// breakpoints and rejection diagnostics.
func FormatBaseBoostReport(res BaseBoostResult) string {
	var sb strings.Builder
	sb.WriteString("  RPM  | Hits | RawBase | LimComp | NormBase |  Cur P -> New P (  dP ) |  Cur I -> New I (  dI ) | Status\n")
	sb.WriteString("-------+------+---------+---------+----------+-------------------------+-------------------------+----------------\n")
	for _, b := range res.Bins {
		rawS, limS, normS := "   -   ", "   -   ", "   -    "
		if b.Hits > 0 {
			rawS = fmt.Sprintf("%7.0f", b.RawBaseMgC)
			limS = fmt.Sprintf("%7.0f", b.MedianLimComp)
			normS = fmt.Sprintf("%8.0f", b.NormBaseMgC)
		} else if b.Interpolated {
			normS = fmt.Sprintf("%8.0f", b.NormBaseMgC)
		}
		status := "unhit"
		switch {
		case b.PreservedLowRPM:
			status = "idle-keep"
		case b.Updated && b.Interpolated:
			status = "INTERP"
		case b.Updated && b.StepClamped:
			status = "OK (clamped)"
		case b.Updated:
			status = "OK"
		case b.InTargetRange && b.Hits > 0:
			status = fmt.Sprintf("need %d more", res.Config.MinSamplesPerBin-b.Hits)
		case b.InTargetRange:
			status = "TARGET"
		}
		sb.WriteString(fmt.Sprintf(
			" %5.0f | %4d | %s | %s | %s | %6.0f -> %5.0f (%+5.0f) | %6.0f -> %5.0f (%+5.0f) | %s\n",
			b.RPM, b.Hits, rawS, limS, normS,
			b.CurrentPLim, b.ProposedPLim, b.DeltaPLim,
			b.CurrentILim, b.ProposedILim, b.DeltaILim,
			status,
		))
	}
	rj := res.Rejections
	sb.WriteString(fmt.Sprintf(
		"\nSamples: Valid=%d / Total=%d | Rejected -> HighPWM=%d, Pedal/Spool=%d, ThrotLim=%d, dP/dt=%d, FCut=%d, Temp=%d, Knock=%d, Limiter=%d, RPM=%d\n",
		rj.ValidSamples, rj.TotalSamples, rj.HighPWM, rj.LowPedalOrSpool, rj.ThrottleLimited,
		rj.DerivRejected, rj.FCutRejected, rj.TempRejected, rj.KnockRejected, rj.LimiterRejected, rj.OutOfRPMRange,
	))
	if res.UsedDirectLimComp > 0 || res.UsedReconLimComp > 0 {
		sb.WriteString(fmt.Sprintf("AirComp.LimComp source: direct=%d, reconstructed(IAT)=%d\n",
			res.UsedDirectLimComp, res.UsedReconLimComp))
	}
	for _, w := range res.Warnings {
		sb.WriteString("WARNING: ")
		sb.WriteString(w)
		sb.WriteByte('\n')
	}
	return sb.String()
}
