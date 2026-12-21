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

	// Pedal, pressure, temps, FCut, speed
	PedalOut        float64 // Out.X_AccPedal
	PressBar        float64 // ActualIn.p_AirInlet
	TEngine         float64 // ActualIn.T_Engine
	TAirInlet       float64 // ActualIn.T_AirInlet
	FCut            float64 // FCut.CutStatus
	VehicleSpeed    float64 // In.v_Vehicle (km/h)
	HasVehicleSpeed bool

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

const (
	defaultSevereKnockThreshold = -4.0
	postKnockLeanLockoutSec     = 0.75
	steadyUnderboostMinWOTSec   = 0.8
)

// KnockAnalysis summarizes active-pull knock events after filtering out idle/park
// shift retards and isolated 1–2 tick T7 knock-reference adaptation pulses.
type KnockAnalysis struct {
	AnyKnock        bool
	Reason          string
	SevereKnock     bool
	SevereReason    string
	KnockedRow      []bool // per-sample flag for direct knocked rows and isolated adapt pulses
	PostKnockWindow []bool // per-sample flag for real knock rows and 0.75s post-knock window
}

// isActivePullSample reports whether s represents an active load pull where
// knock evaluation is meaningful (excludes parked/idle shift retards and cruise).
func isActivePullSample(s PullSample, targetMgC float64) bool {
	minMAF := 450.0
	if targetMgC-150.0 > minMAF {
		minMAF = targetMgC - 150.0
	}
	if s.MAF < minMAF {
		return false
	}
	if s.PedalOut < 20.0 {
		return false
	}
	if s.HasVehicleSpeed && s.VehicleSpeed < 15.0 {
		return false
	}
	if s.HasActiveAirDem && s.ActiveAirDem == 12 {
		return false
	}
	return true
}

// isIsolatedAdaptPulse detects T7's normal 1–2 tick -10.0° knock-reference
// adaptation pulse (KnkAdaptCal.IgnOffset = -100): a sudden drop of <= -8.0°
// that returns to >= -0.5° within <= 150 ms with zero cylinder knock counter increment.
func isIsolatedAdaptPulse(samples []PullSample, i int, knkInc []bool) bool {
	s := samples[i]
	if math.IsNaN(s.IgnOffset) || s.IgnOffset > -8.0 {
		return false
	}
	start := i
	for start > 0 && !math.IsNaN(samples[start-1].IgnOffset) && samples[start-1].IgnOffset < -0.5 {
		start--
		if samples[i].TimeSec-samples[start].TimeSec > 0.150 {
			return false
		}
	}
	if start > 0 && !math.IsNaN(samples[start-1].IgnOffset) {
		if samples[start].IgnOffset-samples[start-1].IgnOffset > -8.0 {
			return false
		}
	}
	end := i
	returned := false
	for end < len(samples) {
		if end < len(knkInc) && knkInc[end] {
			return false
		}
		if samples[end].TimeSec-samples[start].TimeSec > 0.150 {
			return false
		}
		if !math.IsNaN(samples[end].IgnOffset) && samples[end].IgnOffset >= -0.5 {
			returned = true
			break
		}
		end++
	}
	if !returned {
		return false
	}
	for k := start; k < end; k++ {
		if k < len(knkInc) && knkInc[k] {
			return false
		}
	}
	return true
}

// AnalyzePullKnock inspects active pull samples for knock retard or cylinder
// knock counter increments, ignoring idle/park retards and isolated 1–2 tick
// T7 -10.0° knock-reference adaptation pulses.
func AnalyzePullKnock(samples []PullSample, targetMgC, retardThreshold, severeThreshold float64) KnockAnalysis {
	if retardThreshold == 0 {
		retardThreshold = -0.5
	}
	if severeThreshold == 0 {
		severeThreshold = defaultSevereKnockThreshold
	}
	n := len(samples)
	out := KnockAnalysis{
		KnockedRow:      make([]bool, n),
		PostKnockWindow: make([]bool, n),
	}
	if n == 0 {
		return out
	}

	knkInc := make([]bool, n)
	knkCylMsg := make([]string, n)
	var prev [4]float64
	hasPrev := false
	for i, s := range samples {
		if s.HasKnkCnt {
			if hasPrev {
				for c := 0; c < 4; c++ {
					if s.KnkCntCyl[c] > prev[c] {
						knkInc[i] = true
						knkCylMsg[i] = fmt.Sprintf("knock counter increment on Cyl%d (%.0f -> %.0f)", c+1, prev[c], s.KnkCntCyl[c])
						break
					}
				}
			}
			prev = s.KnkCntCyl
			hasPrev = true
		}
	}

	knockWindowUntil := math.Inf(-1)
	for i, s := range samples {
		realKnock := false
		if isActivePullSample(s, targetMgC) {
			if knkInc[i] {
				realKnock = true
				out.KnockedRow[i] = true
				if !out.AnyKnock {
					out.AnyKnock = true
					out.Reason = knkCylMsg[i]
				}
			}
			if !math.IsNaN(s.IgnOffset) && s.IgnOffset < retardThreshold {
				if isIsolatedAdaptPulse(samples, i, knkInc) {
					out.KnockedRow[i] = true
				} else {
					realKnock = true
					out.KnockedRow[i] = true
					if !out.AnyKnock {
						out.AnyKnock = true
						out.Reason = fmt.Sprintf("knock retard detected (IgnProt.fi_Offset = %.1f° < %.1f°)", s.IgnOffset, retardThreshold)
					}
					if s.IgnOffset < severeThreshold && !out.SevereKnock {
						out.SevereKnock = true
						out.SevereReason = fmt.Sprintf("severe knock retard during pull (IgnProt.fi_Offset = %.1f° < %.1f°)", s.IgnOffset, severeThreshold)
					}
				}
			}
		}
		if realKnock {
			if until := s.TimeSec + postKnockLeanLockoutSec; until > knockWindowUntil {
				knockWindowUntil = until
			}
		}
		if s.TimeSec <= knockWindowUntil {
			out.PostKnockWindow[i] = true
		}
	}
	return out
}

// CheckPullKnock inspects active pull samples for knock retard (IgnProt.fi_Offset < threshold)
// or any cylinder knock-counter increment (KnkDetAdap.KnkCntCyl.*).
func CheckPullKnock(samples []PullSample, retardThreshold float64) (blocked bool, reason string) {
	ka := AnalyzePullKnock(samples, 0, retardThreshold, defaultSevereKnockThreshold)
	return ka.AnyKnock, ka.Reason
}

// FuelProposal holds the proposed RAM_BFuelCal.Map update from a captured pull.
type FuelProposal struct {
	ProposedMap        []float64
	Deltas             []float64
	CellHits           []int
	UpdatedCells       int
	ValidSamples       int
	RejectedGear       int
	RejectedSlip       int
	RejectedTrqLim     int
	KnockDetected      bool
	KnockBlocked       bool
	KnockReason        string
	KnockWarning       string
	LeanDeltasFiltered int
	LastGatePill       GateDecision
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

	ka := AnalyzePullKnock(samples, targetMgC, settings.KnockRetardThreshold, defaultSevereKnockThreshold)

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
	cellKnocked := make([]bool, nCells)
	fcutLockUntil := math.Inf(-1)
	prevGear := 0
	windowSec := settings.TransientWindowMS / 1000.0
	lbIdx := 0

	for i, s := range samples {
		if i > 0 {
			if windowSec <= 0 {
				lbIdx = i - 1
			} else {
				for lbIdx+1 < i && (s.TimeSec-samples[lbIdx+1].TimeSec) >= windowSec-1e-9 {
					lbIdx++
				}
			}
		}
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
			dt := s.TimeSec - samples[lbIdx].TimeSec
			if dt > 0 && math.Abs(s.PressBar-samples[lbIdx].PressBar)/dt > settings.MaxDPdtOL {
				prevGear = s.GearCode
				continue
			}
		}

		evalMAF := s.MAF
		if evalMAF <= 0 {
			evalMAF = targetMgC
		}
		// Mark any cell hit during the 0.75s post-knock window as knocked even if
		// the knocking row itself triggered ActiveAirDem=50 knock pullback.
		if ka.PostKnockWindow[i] && s.MAF > 0 && s.RPM > 0 {
			c0 := nearestIdx(xAxis, s.MAF)
			r0 := nearestIdx(yAxis, s.RPM)
			cellKnocked[r0*cols+c0] = true
		}

		gr := gate.EvaluateSample(SampleGateInput{
			HasGearChannel:  s.HasGear,
			GearCode:        s.GearCode,
			PrevGearCode:    prevGear,
			HasPedal:        true,
			PedalOut:        s.PedalOut,
			HasActiveAirDem: s.HasActiveAirDem,
			ActiveAirDem:    s.ActiveAirDem,
			HasIgnOffset:    !math.IsNaN(s.IgnOffset),
			IgnOffset:       s.IgnOffset,
			TargetMgC:       evalMAF,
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

		// When targeting an open-loop column (> 600 mg/c), only include active
		// open-loop pull samples so cruise/idle cells (<= 600 mg/c) are untouched,
		// while still capturing the full WOT sweep across 660..targetMgC.
		if targetMgC > 600.0 {
			if s.MAF <= 600.0 || s.PedalOut < 20.0 ||
				(s.HasVehicleSpeed && s.VehicleSpeed < 15.0) ||
				(s.HasActiveAirDem && s.ActiveAirDem == 12) {
				continue
			}
		}

		c := nearestIdx(xAxis, s.MAF)
		r := nearestIdx(yAxis, s.RPM)
		idx := r*cols + c

		// When targeting an open-loop column (> 600 mg/c), skip closed-loop cells
		// (target lambda ~1.000) so open-loop wideband pulls only adjust open-loop cells.
		if targetMgC > 600.0 && idx < len(targetLambda) && targetLambda[idx] >= 0.995 {
			continue
		}

		// Skip isolated 1-tick T7 knock-reference adaptation pulses (not real knock).
		if ka.KnockedRow[i] && !ka.PostKnockWindow[i] {
			continue
		}
		inPostKnock := ka.PostKnockWindow[i]
		if inPostKnock {
			cellKnocked[idx] = true
		}

		var ratio float64
		if s.MAF <= 600.0 && (targetMgC <= 0 || targetMgC <= 600.0) {
			// Closed-loop steady-state LambdaInt convergence
			ratio = 1.0 + s.LambdaInt/100.0
			if inPostKnock && ratio < 1.0 {
				continue
			}
		} else {
			// Open-loop flow-aligned wideband vs bilinearly interpolated TargetLambda at (MAF, RPM)
			if !lamValid[i] || lamAligned[i] < settings.MinLambdaExternal || lamAligned[i] > settings.MaxLambdaExternal {
				continue
			}
			tgtLam := 1.0
			if len(targetLambda) == nCells {
				if v := matrixbuilder.Lookup2D(xAxis, yAxis, targetLambda, s.MAF, s.RPM); v > 0 {
					tgtLam = v
				}
			} else if idx < len(targetLambda) && targetLambda[idx] > 0 {
				tgtLam = targetLambda[idx]
			}
			// Inside the 0.75s post-knock window, exclude rich readings
			// (Lambda.External < TargetLambda) so KnkFuelCal enrichment cannot
			// falsely lean out the cell, while still allowing genuinely lean
			// readings (Lambda.External > TargetLambda) to enrich the cell.
			if inPostKnock && lamAligned[i] < tgtLam {
				continue
			}
			ratio = lamAligned[i] / tgtLam
		}
		if ratio > 0.5 && ratio < 1.5 {
			cellRatios[idx] = append(cellRatios[idx], ratio)
			res.ValidSamples++
		}
	}

	minHits := settings.MinValidSamplesOL
	if minHits < 1 {
		minHits = 1
	}
	if len(samples) < minHits {
		minHits = 1
	}

	rawProposed := slices.Clone(curMap)
	for i, ratios := range cellRatios {
		res.CellHits[i] = len(ratios)
		if len(ratios) < minHits {
			continue
		}
		slices.Sort(ratios)
		med := ratios[len(ratios)/2]
		rawProposed[i] = curMap[i] * med
	}

	res.ProposedMap = ClampBFuelValues(curMap, rawProposed, maxStepPct)
	for i := range curMap {
		d := math.Round((res.ProposedMap[i]-curMap[i])*100) / 100
		// On knocked cells, strip any lean-out (delta < 0) rather than rejecting
		// the entire upload, so positive enrichments (delta > 0) can still apply.
		if ka.AnyKnock && cellKnocked[i] && d < 0 {
			res.ProposedMap[i] = curMap[i]
			res.Deltas[i] = 0
			res.LeanDeltasFiltered++
			continue
		}
		res.Deltas[i] = d
		if math.Abs(d) > 1e-6 {
			res.UpdatedCells++
		}
	}

	// Hardened Fuel-mode knock policy:
	// - Never hard-block valid enrichment (delta > 0), even on severe knock (< -4.0°).
	// - Strip per-cell lean-outs (delta < 0) on knocked cells above.
	// - Flag KnockDetected + KnockWarning so Auto-Tune holds the current column
	//   until a subsequent pull completes knock-free.
	if ka.AnyKnock {
		res.KnockDetected = true
		reason := ka.Reason
		if ka.SevereKnock {
			reason = ka.SevereReason
		}
		res.KnockReason = reason
		res.KnockWarning = fmt.Sprintf("Knock during pull (%s) — lean-outs filtered (%d); enrichment allowed, hold column", reason, res.LeanDeltasFiltered)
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
	KnockDetected  bool
	KnockBlocked   bool
	KnockReason    string
	KnockWarning   string
	LastGatePill   GateDecision
}

// ComputeLiveBoostProposal computes clamped RAM_BoostCal.RegMap updates for
// valid on-target and steady-state underboost pull samples (Out.X_AccPedal > 90%,
// passing Gear & Knock gates). Spool-up is separated from steady-state underboost
// using |dP/dt| <= MaxDPdtOL (200 ms window) and >= 0.8 s after WOT onset.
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

	ka := AnalyzePullKnock(samples, targetMgC, settings.KnockRetardThreshold, defaultSevereKnockThreshold)

	cols := len(setLoadXSP)
	cellTargets := make([][]float64, nCells)
	var spoolErrs []float64
	prevGear := 0

	windowSec := settings.TransientWindowMS / 1000.0
	if windowSec <= 0 {
		windowSec = 0.200
	}
	maxDPdt := settings.MaxDPdtOL
	if maxDPdt <= 0 {
		maxDPdt = 0.35
	}
	lbIdx := 0
	hasWOTOnset := false
	wotOnsetSec := 0.0

	for i, s := range samples {
		if i > 0 {
			for lbIdx+1 < i && (s.TimeSec-samples[lbIdx+1].TimeSec) >= windowSec-1e-9 {
				lbIdx++
			}
		}
		if s.PedalOut <= 90.0 {
			hasWOTOnset = false
			prevGear = s.GearCode
			continue
		}
		if !hasWOTOnset {
			hasWOTOnset = true
			wotOnsetSec = s.TimeSec
		}

		evalMAF := s.MAF
		if evalMAF <= 0 {
			evalMAF = s.BoostSetValue
		}
		if evalMAF <= 0 {
			evalMAF = targetMgC
		}
		gr := gate.EvaluateSample(SampleGateInput{
			HasGearChannel:  s.HasGear,
			GearCode:        s.GearCode,
			PrevGearCode:    prevGear,
			HasPedal:        true,
			PedalOut:        s.PedalOut,
			HasActiveAirDem: s.HasActiveAirDem,
			ActiveAirDem:    s.ActiveAirDem,
			HasIgnOffset:    !math.IsNaN(s.IgnOffset),
			IgnOffset:       s.IgnOffset,
			TargetMgC:       evalMAF,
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
		underboost := s.BoostSetValue - s.MAFBoost
		if underboost > 30.0 {
			// Separate spool-up from steady-state underboost using |dP/dt| <= 0.35 bar/s
			// (200 ms lookback window) and >= 0.8 s after WOT onset.
			dpdt := 0.0
			if i > 0 {
				if dt := s.TimeSec - samples[lbIdx].TimeSec; dt > 0 {
					dpdt = math.Abs(s.PressBar-samples[lbIdx].PressBar) / dt
				}
			}
			wotElapsed := s.TimeSec - wotOnsetSec
			if wotElapsed < steadyUnderboostMinWOTSec || dpdt > maxDPdt {
				spoolErrs = append(spoolErrs, underboost)
				continue
			}
		} else if overshoot > 30.0 {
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
		d := math.Round((res.ProposedRegMap[i]-curRegMap[i])*10) / 10
		// On a knocked pull, never allow BoostCal.RegMap PWM increases (delta > 0).
		if ka.AnyKnock && d > 0 {
			res.ProposedRegMap[i] = curRegMap[i]
			res.Deltas[i] = 0
			continue
		}
		res.Deltas[i] = d
		if math.Abs(d) > 1e-6 {
			res.UpdatedCells++
		}
	}

	if ka.AnyKnock {
		res.KnockDetected = true
		res.KnockBlocked = true
		res.KnockReason = ka.Reason
		res.KnockWarning = fmt.Sprintf("Knock during pull (%s) — PWM increases blocked, hold column", ka.Reason)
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
