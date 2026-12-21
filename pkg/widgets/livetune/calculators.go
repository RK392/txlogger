package livetune

import (
	"fmt"
	"math"
	"slices"

	"github.com/roffe/txlogger/pkg/widgets/matrixbuilder"
)

// PullSample holds one timestamped snapshot captured from the live ebus stream.
type PullSample struct {
	TimeSec float64
	RPM     float64
	MAF     float64 // MAF.m_AirInlet

	// Boost signals
	MAFBoost      float64 // MAF.m_AirInletBoost
	BoostSetValue float64 // Boost.SetValue
	OutPWMBst     float64 // Out.PWM_BoostCntrl (%, CF=0.1)
	RegConValue   float64 // BoostProt.RegConValue (raw 0.1% PWM, CF=1)
	PFac          float64 // BoostProt.PFac (raw 0.1% PWM, CF=1)
	IFac          float64 // BoostProt.IFac (raw 0.1% PWM, CF=1)
	DFac          float64 // BoostProt.DFac (raw 0.1% PWM, CF=1)
	OffsetHighAlt float64 // BoostProt.OffsetHighAlt (raw 0.1% PWM, CF=1)
	OffsetTemp    float64 // BoostProt.OffsetTemp (raw 0.1% PWM, CF=1)
	PWME85Adj     float64 // BoostProt.pwm_E85adj (raw 0.1% PWM, CF=1)
	BoostAdap     float64 // BoostAdap.Adaption (raw 0.1% PWM, CF=1)

	// Pedal, pressure, temps, FCut
	PedalOut  float64 // Out.X_AccPedal
	PressBar  float64 // ActualIn.p_AirInlet
	TEngine   float64 // ActualIn.T_Engine
	TAirInlet float64 // ActualIn.T_AirInlet
	FCut      float64 // FCut.CutStatus

	// Fuel / Lambda / Knock
	LambdaInt      float64 // Lambda.LambdaInt (%)
	LambdaExternal float64 // Lambda.External
	IgnOffset      float64 // IgnProt.fi_Offset (deg)
	KnkCntCyl      [4]float64
	HasKnkCnt      bool

	// Gear & Limiter
	HasGear         bool
	GearCode        int
	HasActiveAirDem bool
	ActiveAirDem    int
}

// CheckPullKnock inspects a captured pull for knock retard (IgnProt.fi_Offset < -0.5°)
// or any cylinder knock-counter increment (KnkDetAdap.KnkCntCyl.*).
func CheckPullKnock(samples []PullSample, retardThreshold float64) (blocked bool, reason string) {
	if retardThreshold == 0 {
		retardThreshold = -0.5
	}
	var prev [4]float64
	hasPrev := false
	for _, s := range samples {
		if !math.IsNaN(s.IgnOffset) && s.IgnOffset < retardThreshold {
			return true, fmt.Sprintf("knock retard detected (IgnProt.fi_Offset = %.1f° < %.1f°)", s.IgnOffset, retardThreshold)
		}
		if s.HasKnkCnt {
			if hasPrev {
				for c := 0; c < 4; c++ {
					if s.KnkCntCyl[c] > prev[c] {
						return true, fmt.Sprintf("knock counter increment on Cyl%d (%.0f -> %.0f)", c+1, prev[c], s.KnkCntCyl[c])
					}
				}
			}
			prev = s.KnkCntCyl
			hasPrev = true
		}
	}
	return false, ""
}

// FuelProposal holds the proposed RAM_BFuelCal.Map update from a captured pull.
type FuelProposal struct {
	ProposedMap    []float64
	Deltas         []float64
	CellHits       []int
	UpdatedCells   int
	ValidSamples   int
	RejectedGear   int
	RejectedSlip   int
	RejectedTrqLim int
	KnockBlocked   bool
	KnockReason    string
	LastGatePill   GateDecision
}

// ComputeLiveFuelProposal computes clamped RAM_BFuelCal.Map cell updates from
// captured pull samples using closed-loop LambdaInt (<= 600 mg/c) and
// flow-aligned open-loop Lambda.External (> 600 mg/c or active target column)
// against a fixed TargetLambda table.
func ComputeLiveFuelProposal(
	samples []PullSample,
	targetMgC float64,
	xAxis, yAxis []float64,
	curMap, targetLambda []float64,
	gate GearGateConfig,
	settings matrixbuilder.TuningSettings,
	maxStepPct float64,
) FuelProposal {
	nCells := len(curMap)
	res := FuelProposal{
		ProposedMap:  slices.Clone(curMap),
		Deltas:       make([]float64, nCells),
		CellHits:     make([]int, nCells),
		LastGatePill: GateHoldTorqueCap,
	}
	if len(samples) == 0 || len(xAxis) == 0 || len(yAxis) == 0 || len(xAxis)*len(yAxis) != nCells {
		return res
	}

	if blocked, reason := CheckPullKnock(samples, settings.KnockRetardThreshold); blocked {
		res.KnockBlocked = true
		res.KnockReason = reason
		return res
	}

	// Build flow-aligned Lambda.External across the pull
	n := len(samples)
	times := make([]float64, n)
	maf := make([]float64, n)
	rpm := make([]float64, n)
	lamExt := make([]float64, n)
	for i, s := range samples {
		times[i] = s.TimeSec
		maf[i] = s.MAF
		rpm[i] = s.RPM
		lamExt[i] = s.LambdaExternal
	}
	lamAligned, lamValid := matrixbuilder.AlignWidebandSeries(times, maf, rpm, lamExt, settings)

	cols := len(xAxis)
	cellRatios := make([][]float64, nCells)
	fcutLockUntil := math.Inf(-1)
	prevGear := 0

	for i, s := range samples {
		if s.FCut != 0 {
			fcutLockUntil = s.TimeSec + settings.FCutRecoveryLockoutSec
		}
		if s.FCut != 0 || s.TimeSec <= fcutLockUntil {
			prevGear = s.GearCode
			continue
		}
		if s.TEngine > 0 && s.TEngine < settings.MinTEngine {
			prevGear = s.GearCode
			continue
		}
		if i > 0 {
			dt := s.TimeSec - samples[i-1].TimeSec
			if dt > 0 && math.Abs(s.PressBar-samples[i-1].PressBar)/dt > settings.MaxDPdtOL {
				prevGear = s.GearCode
				continue
			}
		}

		evalTarget := targetMgC
		if evalTarget <= 0 {
			evalTarget = s.MAF
		}
		gr := gate.EvaluateSample(SampleGateInput{
			HasGearChannel:  s.HasGear,
			GearCode:        s.GearCode,
			PrevGearCode:    prevGear,
			HasActiveAirDem: s.HasActiveAirDem,
			ActiveAirDem:    s.ActiveAirDem,
			TargetMgC:       evalTarget,
			RPM:             s.RPM,
		})
		prevGear = s.GearCode
		res.LastGatePill = gr.Decision
		if !gr.Accepted {
			switch gr.RejectReason {
			case RejectSlipDetected:
				res.RejectedSlip++
			case RejectTorqueLimited:
				res.RejectedTrqLim++
			default:
				res.RejectedGear++
			}
			continue
		}

		c := nearestIdx(xAxis, s.MAF)
		r := nearestIdx(yAxis, s.RPM)
		idx := r*cols + c

		var ratio float64
		if s.MAF <= 600.0 && (targetMgC <= 0 || targetMgC <= 600.0) {
			// Closed-loop steady-state LambdaInt convergence
			ratio = 1.0 + s.LambdaInt/100.0
		} else {
			// Open-loop flow-aligned wideband vs fixed TargetLambda
			if !lamValid[i] || lamAligned[i] < settings.MinLambdaExternal || lamAligned[i] > settings.MaxLambdaExternal {
				continue
			}
			tgtLam := 1.0
			if idx < len(targetLambda) && targetLambda[idx] > 0 {
				tgtLam = targetLambda[idx]
			}
			ratio = lamAligned[i] / tgtLam
		}
		if ratio > 0.5 && ratio < 1.5 {
			cellRatios[idx] = append(cellRatios[idx], ratio)
			res.ValidSamples++
		}
	}

	rawProposed := slices.Clone(curMap)
	for i, ratios := range cellRatios {
		res.CellHits[i] = len(ratios)
		if len(ratios) == 0 {
			continue
		}
		slices.Sort(ratios)
		med := ratios[len(ratios)/2]
		rawProposed[i] = curMap[i] * med
	}

	res.ProposedMap = ClampBFuelValues(curMap, rawProposed, maxStepPct)
	for i := range curMap {
		res.Deltas[i] = math.Round((res.ProposedMap[i]-curMap[i])*100) / 100
		if math.Abs(res.Deltas[i]) > 1e-6 {
			res.UpdatedCells++
		}
	}
	return res
}

// BoostProposal holds the proposed RAM_BoostCal.RegMap update and pull diagnostics.
type BoostProposal struct {
	ProposedRegMap []float64
	Deltas         []float64
	CellHits       []int
	UpdatedCells   int
	ValidSamples   int
	PeakOvershoot  float64 // max(m_AirInletBoost - Boost.SetValue) in mg/c
	SpoolErrorMgC  float64 // median(Boost.SetValue - m_AirInletBoost) while spooling
	KnockBlocked   bool
	KnockReason    string
	LastGatePill   GateDecision
}

// ComputeLiveBoostProposal computes clamped RAM_BoostCal.RegMap updates for
// valid on-target pull samples (|m_AirInletBoost - SetValue| <= 30 mg/c,
// Out.X_AccPedal > 90%, passing Gear & Knock gates).
// If foldIFrac > 0 (e.g. 0.50..0.70), it blends that fraction of steady
// BoostProt.IFac into the current RegMap cell; otherwise it uses the direct
// feedforward target Out.PWM_BoostCntrl - OffsetHighAlt - OffsetTemp - pwm_E85adj.
func ComputeLiveBoostProposal(
	samples []PullSample,
	targetMgC float64,
	setLoadXSP, rpmYSP []float64,
	curRegMap []float64,
	gate GearGateConfig,
	settings matrixbuilder.TuningSettings,
	foldIFrac float64,
	useIFacFold bool,
	maxStepPWM float64,
) BoostProposal {
	nCells := len(curRegMap)
	res := BoostProposal{
		ProposedRegMap: slices.Clone(curRegMap),
		Deltas:         make([]float64, nCells),
		CellHits:       make([]int, nCells),
		LastGatePill:   GateHoldTorqueCap,
	}
	if len(samples) == 0 || len(setLoadXSP) == 0 || len(rpmYSP) == 0 || len(setLoadXSP)*len(rpmYSP) != nCells {
		return res
	}

	if blocked, reason := CheckPullKnock(samples, settings.KnockRetardThreshold); blocked {
		res.KnockBlocked = true
		res.KnockReason = reason
		return res
	}

	cols := len(setLoadXSP)
	cellTargets := make([][]float64, nCells)
	var spoolErrs []float64
	prevGear := 0

	for _, s := range samples {
		if s.PedalOut <= 90.0 {
			prevGear = s.GearCode
			continue
		}
		evalTarget := targetMgC
		if evalTarget <= 0 {
			evalTarget = s.BoostSetValue
		}
		gr := gate.EvaluateSample(SampleGateInput{
			HasGearChannel:  s.HasGear,
			GearCode:        s.GearCode,
			PrevGearCode:    prevGear,
			HasActiveAirDem: s.HasActiveAirDem,
			ActiveAirDem:    s.ActiveAirDem,
			TargetMgC:       evalTarget,
			RPM:             s.RPM,
		})
		prevGear = s.GearCode
		res.LastGatePill = gr.Decision
		if !gr.Accepted {
			continue
		}

		overshoot := s.MAFBoost - s.BoostSetValue
		if overshoot > res.PeakOvershoot {
			res.PeakOvershoot = overshoot
		}
		if s.BoostSetValue-s.MAFBoost > 30.0 {
			spoolErrs = append(spoolErrs, s.BoostSetValue-s.MAFBoost)
			continue
		}
		if math.Abs(overshoot) > 30.0 {
			continue
		}

		c := nearestIdx(setLoadXSP, s.BoostSetValue)
		r := nearestIdx(rpmYSP, s.RPM)
		idx := r*cols + c

		var targetPWM float64
		if useIFacFold {
			frac := foldIFrac
			if frac <= 0 {
				frac = 0.60
			}
			// BoostProt.IFac is logged in raw 0.1% PWM tenths (CF=1 in EU0D),
			// whereas BoostCal.RegMap is in % PWM (CF=0.1).
			targetPWM = curRegMap[idx] + frac*(s.IFac/10.0)
		} else {
			// In EU0DF25O (0x0001B774..0x0001B796), final PWM = RegConValue +
			// pwm_E85adj + OffsetHighAlt + OffsetTemp + BoostAdap.Adaption + P + I + D,
			// all summed in 0.1% PWM tenths; Out.PWM_BoostCntrl has CF=0.1 (%).
			offsetsPct := (s.OffsetHighAlt + s.OffsetTemp + s.PWME85Adj + s.BoostAdap) / 10.0
			targetPWM = s.OutPWMBst - offsetsPct
		}
		cellTargets[idx] = append(cellTargets[idx], targetPWM)
		res.ValidSamples++
	}

	if len(spoolErrs) > 0 {
		slices.Sort(spoolErrs)
		res.SpoolErrorMgC = spoolErrs[len(spoolErrs)/2]
	}

	rawProposed := slices.Clone(curRegMap)
	for i, vals := range cellTargets {
		res.CellHits[i] = len(vals)
		if len(vals) == 0 {
			continue
		}
		slices.Sort(vals)
		rawProposed[i] = vals[len(vals)/2]
	}

	res.ProposedRegMap = ClampBoostRegMapValues(curRegMap, rawProposed, maxStepPWM)
	for i := range curRegMap {
		res.Deltas[i] = math.Round((res.ProposedRegMap[i]-curRegMap[i])*10) / 10
		if math.Abs(res.Deltas[i]) > 1e-6 {
			res.UpdatedCells++
		}
	}
	return res
}

// SetBoostAdaptationFrozen freezes (freeze=true: BoostCal.EnableBoostAdap=0,
// BoostAdap.Adaption=0) or restores (freeze=false: EnableBoostAdap=1) T7 boost
// adaptation in SRAM via UploadSymbolWithRetry.
func SetBoostAdaptationFrozen(session *Session, freeze bool) error {
	if session == nil || session.ShadowFW() == nil {
		return fmt.Errorf("no live tune session loaded")
	}
	enableVal := 1.0
	if freeze {
		enableVal = 0.0
	}
	if sym := session.ShadowFW().GetByName("BoostCal.EnableBoostAdap"); sym != nil {
		if err := session.UploadSymbolWithRetry("BoostCal.EnableBoostAdap", sym.EncodeFloat64s([]float64{enableVal}), DefaultMaxRetries, DefaultRetryDelaysMS); err != nil {
			return err
		}
	}
	if freeze {
		if sym := session.ShadowFW().GetByName("BoostAdap.Adaption"); sym != nil {
			zeros := make([]float64, len(sym.Float64s()))
			if err := session.UploadSymbolWithRetry("BoostAdap.Adaption", sym.EncodeFloat64s(zeros), DefaultMaxRetries, DefaultRetryDelaysMS); err != nil {
				return err
			}
		}
	}
	return nil
}

// NudgePIDMap applies a manual delta to a single cell of BoostCal.PMap,
// BoostCal.IMap, or BoostCal.DMap in SRAM via UploadSymbolWithRetry.
func NudgePIDMap(session *Session, symbolName string, cellIdx int, delta float64) error {
	if session == nil || session.ShadowFW() == nil {
		return fmt.Errorf("no live tune session loaded")
	}
	sym := session.ShadowFW().GetByName(symbolName)
	if sym == nil {
		return fmt.Errorf("symbol %s not found", symbolName)
	}
	vals := sym.Float64s()
	if cellIdx < 0 || cellIdx >= len(vals) {
		return fmt.Errorf("cell index %d out of range [0, %d)", cellIdx, len(vals))
	}
	vals[cellIdx] += delta
	return session.UploadSymbolWithRetry(symbolName, sym.EncodeFloat64s(vals), DefaultMaxRetries, DefaultRetryDelaysMS)
}

func nearestIdx(axis []float64, v float64) int {
	if len(axis) <= 1 {
		return 0
	}
	best := 0
	bestDist := math.Abs(v - axis[0])
	for i := 1; i < len(axis); i++ {
		if d := math.Abs(v - axis[i]); d < bestDist {
			bestDist = d
			best = i
		}
	}
	return best
}
