package livetune

import (
	"fmt"
	"math"

	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/widgets/matrixbuilder"
)

// GearInfo describes a decoded T7 AW55-50SN In.X_ActualGear code.
type GearInfo struct {
	Code       int
	Label      string
	GearNumber int  // -1 = Reverse, 1..5 = forward gears, 0 = unknown/neutral
	Lockup     bool // true for codes 11, 12, 13
	ManLimIdx  int  // index into TorqueCal.M_ManGearLim (0..5), or -1
}

// DecodeT7AutoGear decodes In.X_ActualGear using the exact T7 5-speed
// automatic (AW55-50SN) mapping, including alternate unlocked codes.
func DecodeT7AutoGear(code int) GearInfo {
	switch code {
	case 2:
		return GearInfo{Code: code, Label: "Reverse", GearNumber: -1, Lockup: false, ManLimIdx: 0}
	case 3:
		return GearInfo{Code: code, Label: "Park / Neutral", GearNumber: 0, Lockup: false, ManLimIdx: -1}
	case 5, 21:
		return GearInfo{Code: code, Label: "Gear 1 (Unlocked)", GearNumber: 1, Lockup: false, ManLimIdx: 1}
	case 6, 22:
		return GearInfo{Code: code, Label: "Gear 2 (Unlocked)", GearNumber: 2, Lockup: false, ManLimIdx: 2}
	case 7, 27:
		return GearInfo{Code: code, Label: "Gear 3 (Unlocked/Slip)", GearNumber: 3, Lockup: false, ManLimIdx: 3}
	case 8, 28:
		return GearInfo{Code: code, Label: "Gear 4 (Unlocked/Slip)", GearNumber: 4, Lockup: false, ManLimIdx: 4}
	case 9, 29:
		return GearInfo{Code: code, Label: "Gear 5 (Unlocked/Slip)", GearNumber: 5, Lockup: false, ManLimIdx: 5}
	case 11:
		return GearInfo{Code: code, Label: "Gear 3 Lockup", GearNumber: 3, Lockup: true, ManLimIdx: 3}
	case 12:
		return GearInfo{Code: code, Label: "Gear 4 Lockup", GearNumber: 4, Lockup: true, ManLimIdx: 4}
	case 13:
		return GearInfo{Code: code, Label: "Gear 5 Lockup", GearNumber: 5, Lockup: true, ManLimIdx: 5}
	default:
		return GearInfo{Code: code, Label: fmt.Sprintf("Unknown (%d)", code), GearNumber: 0, Lockup: false, ManLimIdx: -1}
	}
}

// IsSlipTransition reports whether transitioning from prevCode to currCode is
// a mid-pull lockup drop (11->7, 12->8, 13->9, or alternate 11->27, 12->28, 13->29).
func IsSlipTransition(prevCode, currCode int) bool {
	switch prevCode {
	case 11:
		return currCode == 7 || currCode == 27
	case 12:
		return currCode == 8 || currCode == 28
	case 13:
		return currCode == 9 || currCode == 29
	default:
		return false
	}
}

// IsActiveAirDemRejected reports whether an ECMStat.ST_ActiveAirDem code should
// reject a pull sample in Live Tune.
// Accepted during pulls:
//   - 10: PedalMap
//   - 20: Normal Engine Max Torque (TorqueCal.M_EngMaxAutTab WOT curve)
//   - 50: BstKnkCal.MaxAirmassAu ceiling clamp when IgnProt.fi_Offset >= -0.5° (no knock)
// Rejected:
//   - 12: Idle
//   - 21: TCM shift torque cut / traction control
//   - 22–26, 29: Gearbox / stall / reverse / diff torque limits
//   - 41: Deceleration
//   - 50 with IgnProt.fi_Offset < -0.5°: real knock airmass cut
//   - 61, 62: Tip-in / tip-out transient
//   - 70: Fuel cut (FCut)
func IsActiveAirDemRejected(activeAirDem int, ignOffset float64, hasIgnOffset bool) bool {
	switch activeAirDem {
	case 10, 20:
		return false
	case 50:
		return hasIgnOffset && !math.IsNaN(ignOffset) && ignOffset < -0.5
	case 12, // Idle
		21, // TCM Shift Torque Cut / Traction Control
		22, // Manual Gearbox Limit
		23, // Automatic Gearbox Lim
		24, // Stall Limit
		25, // Special Mode
		26, // Reverse Limit (Auto)
		29, // Diff Prot (Automatic)
		41, // Decel
		61, // Tip-In Transient
		62, // Tip-Out Transient
		70: // Fuel Cut (FCut)
		return true
	default:
		return false
	}
}

// IsTorqueOrGearboxLimiter checks activeAirDem without ignition offset context
// (code 50 is treated as rejected unless IsActiveAirDemRejected is called with Ioff >= -0.5°).
func IsTorqueOrGearboxLimiter(activeAirDem int) bool {
	if activeAirDem == 50 {
		return true
	}
	return IsActiveAirDemRejected(activeAirDem, 0, false)
}

// GateDecision represents the result of evaluating a sample or pull.
type GateDecision string

const (
	GatePassLockup      GateDecision = "PASS (G3/G4/G5 Lockup)"
	GatePassUnlocked    GateDecision = "PASS (Unlocked / G2 Below Trq Cap)"
	GateWarnSlip        GateDecision = "WARN (Slip Detected)"
	GateHoldTorqueCap   GateDecision = "HOLD (Torque Cap / Low Gear)"
	GateHoldTorqueLim   GateDecision = "TORQUE_LIMITED"
	GateMissingChannel  GateDecision = "GEAR CHANNEL MISSING"
)

// SampleRejectReason tags individual rejected samples.
type SampleRejectReason string

const (
	RejectNone             SampleRejectReason = ""
	RejectTorqueCapSlip    SampleRejectReason = "TORQUE_CAP_SLIP_GEAR"
	RejectSlipDetected     SampleRejectReason = "SLIP_DETECTED"
	RejectTorqueLimited    SampleRejectReason = "TORQUE_LIMITED"
	RejectGearMissingUnconf SampleRejectReason = "GEAR_CHANNEL_MISSING"
	RejectReverseOrNeutral SampleRejectReason = "REVERSE_OR_NEUTRAL"
)

// GearGateConfig holds bin-driven torque tables and configurable overrides.
type GearGateConfig struct {
	// TorqueCal.M_ManGearLim: 6 words [-1, 1, 2, 3, 4, 5] in Nm
	MManGearLim []float64
	// TorqueCal.M_5GearLimTab (Nm) vs TorqueCal.n_Eng5GearSP (RPM)
	M5GearLimTab []float64
	M5GearLimRPM []float64
	// TorqueCal.M_NominalMap (Nm) vs TorqueCal.m_AirXSP (mg/c) & TorqueCal.n_EngYSP (RPM)
	MNominalMap  []float64
	MNominalAirX []float64
	MNominalRpmY []float64

	// Configurable safety margin subtracted from M_5GearLimTab (default 10 Nm)
	LockupSafetyMarginNm float64
	// Fallback mg/c -> Nm divisor when M_NominalMap is unavailable (default 3.1)
	FallbackMgCPerNm float64
	// Manual confirmation override when In.X_ActualGear is absent
	ConfirmMissingGear bool
}

// DefaultGearGateConfig returns sensible T7 automatic defaults.
func DefaultGearGateConfig() GearGateConfig {
	return GearGateConfig{
		MManGearLim:          []float64{250, 260, 320, 350, 350, 350},
		M5GearLimTab:         []float64{400, 400},
		M5GearLimRPM:         []float64{1000, 6000},
		LockupSafetyMarginNm: 10.0,
		FallbackMgCPerNm:     3.1,
	}
}

// LoadGearGateFromBin populates a GearGateConfig from the loaded binary,
// applying any non-zero manual overrides from TuningSettings.
func LoadGearGateFromBin(fw symbol.FirmwareFile, settings matrixbuilder.TuningSettings) GearGateConfig {
	cfg := DefaultGearGateConfig()
	if settings.GearLockupMarginNm > 0 {
		cfg.LockupSafetyMarginNm = settings.GearLockupMarginNm
	}
	if settings.FallbackMgCPerNm > 0 {
		cfg.FallbackMgCPerNm = settings.FallbackMgCPerNm
	}
	if fw != nil {
		if s := fw.GetByName("TorqueCal.M_ManGearLim"); s != nil && len(s.Float64s()) >= 6 {
			cfg.MManGearLim = s.Float64s()[:6]
		}
		if s := fw.GetByName("TorqueCal.M_5GearLimTab"); s != nil && len(s.Float64s()) > 0 {
			cfg.M5GearLimTab = s.Float64s()
		}
		if s := fw.GetByName("TorqueCal.n_Eng5GearSP"); s != nil && len(s.Float64s()) > 0 {
			cfg.M5GearLimRPM = s.Float64s()
		}
		if s := fw.GetByName("TorqueCal.M_NominalMap"); s != nil {
			if sx, sy := fw.GetByName("TorqueCal.m_AirXSP"), fw.GetByName("TorqueCal.n_EngYSP"); sx != nil && sy != nil {
				x, y, z := sx.Float64s(), sy.Float64s(), s.Float64s()
				if len(x)*len(y) == len(z) && len(z) > 0 {
					cfg.MNominalAirX = x
					cfg.MNominalRpmY = y
					cfg.MNominalMap = z
				}
			}
		}
	}
	// Apply manual TuningSettings overrides if specified
	if len(settings.OverrideMManGearLim) == 6 {
		cfg.MManGearLim = append([]float64(nil), settings.OverrideMManGearLim...)
	}
	if settings.OverrideM5GearLimNm > 0 {
		cfg.M5GearLimTab = []float64{settings.OverrideM5GearLimNm, settings.OverrideM5GearLimNm}
		cfg.M5GearLimRPM = []float64{1000, 6000}
	}
	return cfg
}

// EstimateTorqueNm estimates torque in Nm for targetMgC at rpm using
// TorqueCal.M_NominalMap when loaded, otherwise targetMgC / FallbackMgCPerNm.
func (g GearGateConfig) EstimateTorqueNm(targetMgC, rpm float64) float64 {
	if len(g.MNominalMap) > 0 && len(g.MNominalAirX)*len(g.MNominalRpmY) == len(g.MNominalMap) {
		return matrixbuilder.Lookup2D(g.MNominalAirX, g.MNominalRpmY, g.MNominalMap, targetMgC, rpm)
	}
	div := g.FallbackMgCPerNm
	if div <= 0 {
		div = 3.1
	}
	return targetMgC / div
}

// LockupCeilingNm returns TorqueCal.M_5GearLimTab(rpm) - LockupSafetyMarginNm.
func (g GearGateConfig) LockupCeilingNm(rpm float64) float64 {
	var raw float64
	switch {
	case len(g.M5GearLimTab) == 0:
		raw = 400.0
	case len(g.M5GearLimTab) == 1 || len(g.M5GearLimRPM) != len(g.M5GearLimTab):
		raw = g.M5GearLimTab[0]
	default:
		raw = matrixbuilder.Lookup1D(g.M5GearLimRPM, g.M5GearLimTab, rpm)
	}
	margin := g.LockupSafetyMarginNm
	if margin < 0 {
		margin = 0
	}
	return math.Max(0, raw-margin)
}

// SampleGateInput contains the per-sample signals needed by EvaluateSample.
type SampleGateInput struct {
	HasGearChannel  bool
	GearCode        int
	PrevGearCode    int
	HasPedal        bool
	PedalOut        float64
	HasActiveAirDem bool
	ActiveAirDem    int
	HasIgnOffset    bool
	IgnOffset       float64
	TargetMgC       float64
	RPM             float64
}

// SampleGateResult reports acceptance, status pill, reason, and torque numbers.
type SampleGateResult struct {
	Accepted      bool
	Decision      GateDecision
	RejectReason  SampleRejectReason
	Gear          GearInfo
	EstimatedNm   float64
	TorqueCeiling float64
}

// EvaluateSample applies all Gear, Slippage, and Torque-Limit Gate rules to one sample.
func (g GearGateConfig) EvaluateSample(in SampleGateInput) SampleGateResult {
	estNm := g.EstimateTorqueNm(in.TargetMgC, in.RPM)

	// Secondary limiter check: reject unexpected ECMStat.ST_ActiveAirDem limiters
	// (12 idle, 21 TCM, 41 decel, 50 with Ioff < -0.5° knock cut, 61/62 tip-in/out, 70 FCut),
	// while accepting 10 (PedalMap), 20 (normal WOT Engine Max Torque), and clamped 50 (Ioff >= -0.5°).
	if in.HasActiveAirDem && IsActiveAirDemRejected(in.ActiveAirDem, in.IgnOffset, in.HasIgnOffset) {
		return SampleGateResult{
			Accepted:     false,
			Decision:     GateHoldTorqueLim,
			RejectReason: RejectTorqueLimited,
			Gear:         DecodeT7AutoGear(in.GearCode),
			EstimatedNm:  estNm,
		}
	}

	// Missing In.X_ActualGear channel warning & manual confirmation gate
	if !in.HasGearChannel {
		if !g.ConfirmMissingGear {
			return SampleGateResult{
				Accepted:     false,
				Decision:     GateMissingChannel,
				RejectReason: RejectGearMissingUnconf,
				EstimatedNm:  estNm,
			}
		}
		return SampleGateResult{
			Accepted:    true,
			Decision:    GateMissingChannel,
			EstimatedNm: estNm,
		}
	}

	gear := DecodeT7AutoGear(in.GearCode)

	// Mid-pull lockup slip transition (11->7, 12->8, 13->9) under active throttle
	// (Out.X_AccPedal > 50%); ignore normal AW55-50 lockup release on lift-off/tail capture.
	if IsSlipTransition(in.PrevGearCode, in.GearCode) && (!in.HasPedal || in.PedalOut > 50.0) {
		return SampleGateResult{
			Accepted:     false,
			Decision:     GateWarnSlip,
			RejectReason: RejectSlipDetected,
			Gear:         gear,
			EstimatedNm:  estNm,
		}
	}

	// Reverse / Neutral / Unknown / Gear 1
	if gear.GearNumber <= 0 {
		return SampleGateResult{
			Accepted:     false,
			Decision:     GateHoldTorqueCap,
			RejectReason: RejectReverseOrNeutral,
			Gear:         gear,
			EstimatedNm:  estNm,
		}
	}

	// Lockup gears (11, 12, 13): valid up to M_5GearLimTab - safety margin
	if gear.Lockup {
		ceiling := g.LockupCeilingNm(in.RPM)
		if estNm <= ceiling {
			return SampleGateResult{
				Accepted:      true,
				Decision:      GatePassLockup,
				Gear:          gear,
				EstimatedNm:   estNm,
				TorqueCeiling: ceiling,
			}
		}
		return SampleGateResult{
			Accepted:      false,
			Decision:      GateHoldTorqueCap,
			RejectReason:  RejectTorqueCapSlip,
			Gear:          gear,
			EstimatedNm:   estNm,
			TorqueCeiling: ceiling,
		}
	}

	// Unlocked gears (5/21, 6/22, 7/27, 8/28, 9/29):
	// Gears 1 and 2 (codes 5/21, 6/22) are held as low-gear hold; gears 3–5
	// (codes 7/27, 8/28, 9/29) are valid when strictly below TorqueCal.M_ManGearLim.
	var capNm float64
	if gear.ManLimIdx >= 0 && gear.ManLimIdx < len(g.MManGearLim) {
		capNm = g.MManGearLim[gear.ManLimIdx]
	}
	if gear.GearNumber < 3 {
		return SampleGateResult{
			Accepted:      false,
			Decision:      GateHoldTorqueCap,
			RejectReason:  RejectTorqueCapSlip,
			Gear:          gear,
			EstimatedNm:   estNm,
			TorqueCeiling: capNm,
		}
	}
	if estNm < capNm {
		return SampleGateResult{
			Accepted:      true,
			Decision:      GatePassUnlocked,
			Gear:          gear,
			EstimatedNm:   estNm,
			TorqueCeiling: capNm,
		}
	}
	return SampleGateResult{
		Accepted:      false,
		Decision:      GateHoldTorqueCap,
		RejectReason:  RejectTorqueCapSlip,
		Gear:          gear,
		EstimatedNm:   estNm,
		TorqueCeiling: capNm,
	}
}
