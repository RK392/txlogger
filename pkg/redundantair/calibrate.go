package redundantair

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/roffe/txlogger/pkg/tuningpack"
)

// RejectionStats breaks down why logged rows were dropped during preprocessing.
type RejectionStats struct {
	TotalRows        int
	ValidRows        int
	MissingReqCol    int
	EngineOffOrLow   int
	SensorFault      int
	TempRejected     int
	FCutRejected     int
	TransFlagRej     int
	BypassSettleRej  int
	PurgeRejected    int
	DerivRejected    int
	ClampedAboveLoad int
	ClampedBelowLoad int
	ClampedOutOfRPM  int
	OutOfCellTol     int
}

// CellDiag holds detailed calibration diagnostics for a single (row, col) cell.
type CellDiag struct {
	Row                int
	Col                int
	RPM                float64
	LoadBar            float64
	ValidSamples       int
	TotalAssigned      int // includes valid samples (mirrors ValidSamples for display clarity)
	CurrentVal         float64
	NewVal             float64
	Delta              float64
	DeltaPct           float64
	MedianRatio        float64 // MAF_actual / Map_predicted
	MedianMAFMgC       float64
	MedianMapPredMgC   float64
	MedianErrBeforeMgC float64
	MedianErrAfterMgC  float64
	Updated            bool
	StepClamped        bool
	MonotonicAdjusted  bool
}

// ErrorMetrics summarizes prediction accuracy across all valid logged rows.
type ErrorMetrics struct {
	SampleCount  int
	MeanErrMgC   float64
	MedianAbsMgC float64
	RMSEMgC      float64
	P95AbsMgC    float64
	MedianAbsPct float64
}

// MonotonicAdjustment records a cell adjusted to preserve physical airmass
// monotonicity along LoadYSP at fixed RPM.
type MonotonicAdjustment struct {
	Row    int
	Col    int
	RPM    float64
	Load   float64
	Before float64
	After  float64
	Reason string
}

// Result contains the calibrated MAFCal.m_RedundantAirMap surface, cell-level
// diagnostics, before/after error evaluation, and assembly-driven warnings.
type Result struct {
	Settings Settings

	OldValues  []float64
	NewValues  []float64
	Difference []float64
	HitCounts  []int
	Cells      []CellDiag

	UpdatedCells     int
	SkippedCells     int
	StepClampedCells int
	AvgAbsDeltaMgC   float64
	MaxAbsDeltaMgC   float64
	MinDeltaMgC      float64
	MaxDeltaMgC      float64

	Rejections RejectionStats

	// Input provenance & diagnostics
	UsedDirectLoadPtr     int // files that logged MAFProt.LoadPointer directly
	UsedReconstructedLP   int // files where LoadPointer was reconstructed from p_AirInlet + ConstT_*
	MaxObservedLoadBar    float64
	MaxObservedRPM        float64
	CircularDataSuspected bool
	CircularMatchPct      float64
	ImpliedPCompMbar      float64 // estimated OBDAdap.p_AirInletComp when reconstructed + m_AirFromp logged
	HasImpliedPComp       bool

	BeforeMetrics  ErrorMetrics
	AfterMetrics   ErrorMetrics
	LiveECUMetrics ErrorMetrics // MAF.m_AirFromp_AirInlet vs MAF.m_AirInlet when logged

	MonotonicAdjustments []MonotonicAdjustment
	AntiHowlMaxDeltaMgC  float64 // max |delta| in 0.80..1.10 bar BPV AntiHowl band
	NeighborCliffCount   int     // updated/unhit neighbor pairs differing > 20% at same load row

	MissingOptionalCols []string
	Warnings            []string
}

type validRowSample struct {
	rpm        float64
	loadPtrBar float64
	mafActual  float64
	ecuRedund  float64 // NaN when MAF.m_AirFromp_AirInlet absent
	cellIdx    int
}

// Calibrate evaluates one or more chronological logs against m and returns the
// calibrated MAFCal.m_RedundantAirMap together with full diagnostics.
func Calibrate(m *MapData, logs []LogFile, cfg Settings) (*Result, error) {
	if m == nil {
		return nil, fmt.Errorf("map data is required")
	}
	cols, rows := m.Cols(), m.Rows()
	size := cols * rows
	if cols == 0 || rows == 0 || len(m.Values) != size {
		return nil, fmt.Errorf("invalid map dimensions %dx%d (values=%d)", rows, cols, len(m.Values))
	}
	cfg = cfg.Normalized()
	m.ensureTempTables()

	res := &Result{
		Settings:   cfg,
		OldValues:  append([]float64(nil), m.Values...),
		NewValues:  append([]float64(nil), m.Values...),
		Difference: make([]float64, size),
		HitCounts:  make([]int, size),
		Cells:      make([]CellDiag, size),
	}
	for r := 0; r < rows; r++ {
		for c := 0; c < cols; c++ {
			idx := r*cols + c
			res.Cells[idx] = CellDiag{
				Row:        r,
				Col:        c,
				RPM:        m.XAxis[c],
				LoadBar:    m.YAxis[r],
				CurrentVal: m.Values[idx],
				NewVal:     m.Values[idx],
			}
		}
	}

	if m.MAFDisabled {
		res.Warnings = append(res.Warnings,
			"CRITICAL: Loaded binary has MyrtilosCal.MAF_Disabled != 0 — ECU forces MAF.m_AirInlet = MAF.m_AirFromp_AirInlet (circular). Do not calibrate from logs captured while MAF_Disabled is active.")
	}

	if len(logs) == 0 {
		res.SkippedCells = size
		return res, nil
	}

	cellRatios := make([][]float64, size)
	cellMAFs := make([][]float64, size)
	cellPreds := make([][]float64, size)
	cellErrs := make([][]float64, size)

	var validSamples []validRowSample
	var pCompEstimates []float64
	circularMatches := 0
	circularEvaluated := 0

	missingOpt := make(map[string]bool)
	minLoad := m.YAxis[0]
	maxLoad := m.YAxis[rows-1]
	minAxisRPM := m.XAxis[0]
	maxAxisRPM := m.XAxis[cols-1]
	winSec := cfg.TransientWindowMS / 1000.0
	if winSec < 0.05 {
		winSec = 0.05
	}

	for _, f := range logs {
		if f.N == 0 {
			continue
		}
		res.Rejections.TotalRows += f.N

		times := f.Times
		if len(times) < f.N {
			times = make([]float64, f.N)
			for i := range times {
				times[i] = float64(i) * 0.1
			}
		}

		rpmCol := firstSeries(f.Series, "In.n_Engine", "ActualIn.n_Engine")
		mafCol := firstSeries(f.Series, "MAF.m_AirInlet")
		lpCol := firstSeries(f.Series, "MAFProt.LoadPointer")
		pInCol := firstSeries(f.Series, "In.p_AirInlet")
		pActCol := firstSeries(f.Series, "ActualIn.p_AirInlet")
		tEngCol := firstSeries(f.Series, "In.T_Engine", "ActualIn.T_Engine")
		tAirCol := firstSeries(f.Series, "In.T_AirInlet", "ActualIn.T_AirInlet")
		pedalCol := firstSeries(f.Series, "Out.X_AccPedal", "ActualIn.X_AccPedal")
		fcutCol := firstSeries(f.Series, "FCut.CutStatus")
		transCol := firstSeries(f.Series, "Trans.ST_Active")
		bypassCol := firstSeries(f.Series, "Out.CMD_Bypass")
		purgeCol := firstSeries(f.Series, "Purge.m_AirPrg")
		fltQCol := firstSeries(f.Series, "Fault.Q_AirInlet")
		fltPCol := firstSeries(f.Series, "Fault.p_AirInlet")
		ecuRedCol := firstSeries(f.Series, "MAF.m_AirFromp_AirInlet")

		if len(rpmCol) < f.N || len(mafCol) < f.N {
			res.Rejections.MissingReqCol += f.N
			if len(rpmCol) < f.N {
				missingOpt["ActualIn.n_Engine"] = true
			}
			if len(mafCol) < f.N {
				missingOpt["MAF.m_AirInlet"] = true
			}
			continue
		}

		hasDirectLP := len(lpCol) >= f.N
		pForLP := pInCol
		usedActualPForLP := false
		if len(pForLP) < f.N {
			pForLP = pActCol
			usedActualPForLP = len(pActCol) >= f.N
		}
		if !hasDirectLP && len(pForLP) < f.N {
			res.Rejections.MissingReqCol += f.N
			missingOpt["MAFProt.LoadPointer / ActualIn.p_AirInlet"] = true
			continue
		}
		if hasDirectLP {
			res.UsedDirectLoadPtr++
		} else {
			res.UsedReconstructedLP++
			missingOpt["MAFProt.LoadPointer (reconstructed)"] = true
		}

		if len(tEngCol) < f.N {
			missingOpt["ActualIn.T_Engine"] = true
		}
		if len(tAirCol) < f.N {
			missingOpt["ActualIn.T_AirInlet"] = true
		}
		if len(pedalCol) < f.N {
			missingOpt["Out.X_AccPedal"] = true
		}
		if len(fcutCol) < f.N {
			missingOpt["FCut.CutStatus"] = true
		}
		if len(transCol) < f.N {
			missingOpt["Trans.ST_Active"] = true
		}
		if len(bypassCol) < f.N {
			missingOpt["Out.CMD_Bypass"] = true
		}
		if len(purgeCol) < f.N {
			missingOpt["Purge.m_AirPrg"] = true
		}
		if len(fltQCol) < f.N {
			missingOpt["Fault.Q_AirInlet"] = true
		}
		if len(fltPCol) < f.N {
			missingOpt["Fault.p_AirInlet"] = true
		}

		// Choose pressure series for |dP/dt| derivative gate.
		pForDeriv := pActCol
		if len(pForDeriv) < f.N {
			pForDeriv = pInCol
		}
		if len(pForDeriv) < f.N {
			pForDeriv = lpCol
		}

		fcutLockUntil := math.Inf(-1)
		transLockUntil := math.Inf(-1)
		bypassLockUntil := math.Inf(-1)
		var prevBypass float64
		hasPrevBypass := false
		lbIdx := 0

		for i := 0; i < f.N; i++ {
			t := times[i]
			for lbIdx+1 < i && t-times[lbIdx+1] >= winSec-1e-6 {
				lbIdx++
			}

			// Track lockouts chronologically BEFORE skipping any row.
			if len(fcutCol) >= f.N && !math.IsNaN(fcutCol[i]) && fcutCol[i] != 0 {
				if until := t + cfg.FCutRecoverySec; until > fcutLockUntil {
					fcutLockUntil = until
				}
			}
			if cfg.ExcludeTransFlag && len(transCol) >= f.N && !math.IsNaN(transCol[i]) && transCol[i] != 0 {
				if until := t + cfg.TransRecoverySec; until > transLockUntil {
					transLockUntil = until
				}
			}
			if cfg.BypassSettleSec > 0 && len(bypassCol) >= f.N && !math.IsNaN(bypassCol[i]) {
				if hasPrevBypass && bypassCol[i] != prevBypass {
					if until := t + cfg.BypassSettleSec; until > bypassLockUntil {
						bypassLockUntil = until
					}
				}
				prevBypass = bypassCol[i]
				hasPrevBypass = true
			}

			rpm := rpmCol[i]
			mafVal := mafCol[i]
			if math.IsNaN(rpm) || math.IsNaN(mafVal) {
				res.Rejections.MissingReqCol++
				continue
			}

			// Compute LoadPointer (bar) either directly from MAFProt.LoadPointer
			// or via exact T7 ConstT_Engine * ConstT_AirInlet reconstruction.
			var loadPtrBar float64
			if hasDirectLP {
				lp := lpCol[i]
				if math.IsNaN(lp) {
					res.Rejections.MissingReqCol++
					continue
				}
				loadPtrBar = NormalizeLoadBar(lp)
			} else {
				pRaw := pForLP[i]
				if math.IsNaN(pRaw) {
					res.Rejections.MissingReqCol++
					continue
				}
				pBar := NormalizeLoadBar(pRaw)
				te := math.NaN()
				if len(tEngCol) >= f.N {
					te = tEngCol[i]
				}
				ta := math.NaN()
				if len(tAirCol) >= f.N {
					ta = tAirCol[i]
				}
				loadPtrBar = m.ComputeLoadPointerBar(pBar, te, ta)
			}

			if loadPtrBar > res.MaxObservedLoadBar {
				res.MaxObservedLoadBar = loadPtrBar
			}
			if rpm > res.MaxObservedRPM {
				res.MaxObservedRPM = rpm
			}

			// 1. Engine running & basic plausibility
			if rpm < cfg.MinRPM || mafVal <= 20.0 || loadPtrBar <= 0.05 {
				res.Rejections.EngineOffOrLow++
				continue
			}

			// 2. Sensor fault flags (EU0DF25O 0x00017EC8 / 0x000178F2)
			if cfg.ExcludeSensorFlt {
				if (len(fltQCol) >= f.N && !math.IsNaN(fltQCol[i]) && fltQCol[i] != 0) ||
					(len(fltPCol) >= f.N && !math.IsNaN(fltPCol[i]) && fltPCol[i] != 0) {
					res.Rejections.SensorFault++
					continue
				}
			}

			// 3. Temperature & warmup gates
			if len(tEngCol) >= f.N && !math.IsNaN(tEngCol[i]) && tEngCol[i] < cfg.MinTEngine {
				res.Rejections.TempRejected++
				continue
			}
			if len(tAirCol) >= f.N && !math.IsNaN(tAirCol[i]) {
				if tAirCol[i] < cfg.MinTAirInlet || tAirCol[i] > cfg.MaxTAirInlet {
					res.Rejections.TempRejected++
					continue
				}
			}

			// 4. Fuel-cut lockout
			if (len(fcutCol) >= f.N && !math.IsNaN(fcutCol[i]) && fcutCol[i] != 0) || t <= fcutLockUntil {
				res.Rejections.FCutRejected++
				continue
			}

			// 5. T7 Trans.ST_Active lockout (matches Saab MAF_AutoMap 0x00017390)
			if cfg.ExcludeTransFlag && ((len(transCol) >= f.N && !math.IsNaN(transCol[i]) && transCol[i] != 0) || t <= transLockUntil) {
				res.Rejections.TransFlagRej++
				continue
			}

			// 6. Bypass valve transition settling lockout (matches QAirDiag 0x0001EA84)
			if cfg.BypassSettleSec > 0 && t <= bypassLockUntil {
				res.Rejections.BypassSettleRej++
				continue
			}

			// 7. EVAP purge gate / compensation (EU0DF25O 0x0003E612)
			mafAdj := mafVal
			if len(purgeCol) >= f.N && !math.IsNaN(purgeCol[i]) && purgeCol[i] > cfg.MaxPurgeMgC {
				switch cfg.PurgeMode {
				case PurgeExclude:
					res.Rejections.PurgeRejected++
					continue
				case PurgeCompensate:
					// Under vacuum (< 1.0 bar), unmetered EVAP purge air enters the intake
					// manifold downstream of the MAF, so true cylinder airmass is MAF + Purge.
					if loadPtrBar < 1.0 {
						mafAdj = mafVal + purgeCol[i]
					}
				}
			}

			// 8. Steady-state derivative gates over lookback window
			if i > 0 {
				j := lbIdx
				dt := t - times[j]
				if dt > 0 {
					if !math.IsNaN(mafCol[j]) && math.Abs(mafVal-mafCol[j])/dt > cfg.MaxDMAFdt {
						res.Rejections.DerivRejected++
						continue
					}
					if len(pForDeriv) >= f.N && !math.IsNaN(pForDeriv[i]) && !math.IsNaN(pForDeriv[j]) {
						pi := NormalizeLoadBar(pForDeriv[i])
						pj := NormalizeLoadBar(pForDeriv[j])
						if math.Abs(pi-pj)/dt > cfg.MaxDPdt {
							res.Rejections.DerivRejected++
							continue
						}
					}
					if len(pedalCol) >= f.N && !math.IsNaN(pedalCol[i]) && !math.IsNaN(pedalCol[j]) {
						if math.Abs(pedalCol[i]-pedalCol[j])/dt > cfg.MaxDPedaldt {
							res.Rejections.DerivRejected++
							continue
						}
					}
					if !math.IsNaN(rpmCol[j]) && math.Abs(rpm-rpmCol[j])/dt > cfg.MaxDRPMdt {
						res.Rejections.DerivRejected++
						continue
					}
				}
			}

			// 9. Axis-clamping checks (EU0DF25O 0x000506CE clamps to [axis[0], axis[last]])
			if loadPtrBar > maxLoad+cfg.AxisClampMargin {
				res.Rejections.ClampedAboveLoad++
				if cfg.ExcludeClamped {
					continue
				}
			} else if loadPtrBar < minLoad-cfg.AxisClampMargin {
				res.Rejections.ClampedBelowLoad++
				if cfg.ExcludeClamped {
					continue
				}
			}
			if rpm > maxAxisRPM+100.0 || rpm < minAxisRPM-50.0 {
				res.Rejections.ClampedOutOfRPM++
				if cfg.ExcludeClamped {
					continue
				}
			}

			// 10. Assign to nearest cell within configured tolerance
			colIdx, okX := nearestAxisIndex(m.XAxis, rpm, cfg.CellXTolerancePct)
			rowIdx, okY := nearestAxisIndex(m.YAxis, loadPtrBar, cfg.CellYTolerancePct)
			if !okX || !okY {
				res.Rejections.OutOfCellTol++
				continue
			}

			predMap := Lookup2D(m.XAxis, m.YAxis, m.Values, rpm, loadPtrBar)
			if predMap <= 1.0 {
				res.Rejections.EngineOffOrLow++
				continue
			}

			cellIdx := rowIdx*cols + colIdx
			ratio := mafAdj / predMap
			cellRatios[cellIdx] = append(cellRatios[cellIdx], ratio)
			cellMAFs[cellIdx] = append(cellMAFs[cellIdx], mafAdj)
			cellPreds[cellIdx] = append(cellPreds[cellIdx], predMap)
			cellErrs[cellIdx] = append(cellErrs[cellIdx], mafAdj-predMap)

			ecuRed := math.NaN()
			if len(ecuRedCol) >= f.N && !math.IsNaN(ecuRedCol[i]) && ecuRedCol[i] > 0 {
				ecuRed = ecuRedCol[i]
				circularEvaluated++
				if math.Abs(mafVal-ecuRed) <= 1.0 {
					circularMatches++
				}
				// Estimate implied OBDAdap.p_AirInletComp when reconstructing from ActualIn.p_AirInlet.
				if !hasDirectLP && usedActualPForLP && loadPtrBar > minLoad+0.05 && loadPtrBar < maxLoad-0.05 {
					pHi := Lookup2D(m.XAxis, m.YAxis, m.Values, rpm, loadPtrBar+0.02)
					pLo := Lookup2D(m.XAxis, m.YAxis, m.Values, rpm, loadPtrBar-0.02)
					dMdP := (pHi - pLo) / 40.0 // mg/c per mbar
					if dMdP > 0.1 {
						// In.p_AirInlet = ActualIn.p_AirInlet - p_AirInletComp =>
						// pred(ActualIn) - ecuRed ≈ dM/dP * p_AirInletComp
						pCompEstimates = append(pCompEstimates, (predMap-ecuRed)/dMdP)
					}
				}
			}

			validSamples = append(validSamples, validRowSample{
				rpm:        rpm,
				loadPtrBar: loadPtrBar,
				mafActual:  mafAdj,
				ecuRedund:  ecuRed,
				cellIdx:    cellIdx,
			})
			res.Rejections.ValidRows++
		}
	}

	// Sort missing optional column list
	for col := range missingOpt {
		res.MissingOptionalCols = append(res.MissingOptionalCols, col)
	}
	slices.Sort(res.MissingOptionalCols)

	// Circularity check
	if circularEvaluated >= 50 {
		pct := 100.0 * float64(circularMatches) / float64(circularEvaluated)
		res.CircularMatchPct = pct
		if pct >= 95.0 {
			res.CircularDataSuspected = true
			res.Warnings = append(res.Warnings, fmt.Sprintf(
				"CIRCULAR DATA WARNING: %.1f%% of valid rows (%d/%d) have MAF.m_AirInlet == MAF.m_AirFromp_AirInlet (±1 mg/c). MAF fault, bypass fault, or MyrtilosCal.MAF_Disabled fallback was likely active!",
				pct, circularMatches, circularEvaluated))
		}
	}

	// Implied OBDAdap.p_AirInletComp diagnostic
	if len(pCompEstimates) >= 30 {
		res.ImpliedPCompMbar = medianFloat64(pCompEstimates)
		res.HasImpliedPComp = true
		if math.Abs(res.ImpliedPCompMbar) >= 5.0 {
			res.Warnings = append(res.Warnings, fmt.Sprintf(
				"LoadPointer was reconstructed from ActualIn.p_AirInlet; comparison against logged MAF.m_AirFromp_AirInlet implies OBDAdap.p_AirInletComp ≈ %+.1f mbar. For exact calibration, log MAFProt.LoadPointer using the Tune RedundantAir preset.",
				res.ImpliedPCompMbar))
		}
	}

	if res.Rejections.ClampedAboveLoad > 0 {
		res.Warnings = append(res.Warnings, fmt.Sprintf(
			"AXIS CLAMPING: %d steady rows exceeded MAFCal.LoadYSP max (%.2f bar; peak observed LoadPointer = %.3f bar). Consider rescaling MAFCal.LoadYSP before calibrating high-boost rows.",
			res.Rejections.ClampedAboveLoad, maxLoad, res.MaxObservedLoadBar))
	}
	if res.Rejections.ClampedOutOfRPM > 0 {
		res.Warnings = append(res.Warnings, fmt.Sprintf(
			"RPM CLAMPING: %d steady rows fell outside MAFCal.n_EngXSP [%.0f..%.0f RPM] (peak %.0f RPM) and were excluded from boundary cells.",
			res.Rejections.ClampedOutOfRPM, minAxisRPM, maxAxisRPM, res.MaxObservedRPM))
	}
	if res.UsedReconstructedLP > 0 && res.UsedDirectLoadPtr == 0 && !res.HasImpliedPComp {
		res.Warnings = append(res.Warnings,
			"MAFProt.LoadPointer was absent in log(s); LoadPointer was reconstructed using MAFCal.ConstT_EngineTab & ConstT_AirInlTab (OBDAdap.p_AirInletComp offset is unmeasured).")
	}

	// Aggregate per cell and compute proposed updates
	useMean := cfg.AggregationMethod == "Mean"
	maxStepFrac := cfg.MaxStepPct / 100.0
	for i := 0; i < size; i++ {
		n := len(cellRatios[i])
		res.HitCounts[i] = n
		cd := &res.Cells[i]
		cd.ValidSamples = n
		cd.TotalAssigned = n
		if n > 0 {
			cd.MedianRatio = aggregateFloat64(cellRatios[i], useMean)
			cd.MedianMAFMgC = aggregateFloat64(cellMAFs[i], useMean)
			cd.MedianMapPredMgC = aggregateFloat64(cellPreds[i], useMean)
			cd.MedianErrBeforeMgC = aggregateFloat64(cellErrs[i], useMean)
		}
		if n < cfg.MinSamplesPerCell {
			res.SkippedCells++
			continue
		}

		smoothedRatio := 1.0 + (cd.MedianRatio-1.0)*cfg.Smoothing
		if smoothedRatio > 1.0+maxStepFrac {
			smoothedRatio = 1.0 + maxStepFrac
			cd.StepClamped = true
			res.StepClampedCells++
		} else if smoothedRatio < 1.0-maxStepFrac {
			smoothedRatio = 1.0 - maxStepFrac
			cd.StepClamped = true
			res.StepClampedCells++
		}

		proposed := math.Round(cd.CurrentVal * smoothedRatio)
		if proposed < cfg.MinCellMgC {
			proposed = cfg.MinCellMgC
		} else if proposed > cfg.MaxCellMgC {
			proposed = cfg.MaxCellMgC
		}
		res.NewValues[i] = proposed
		cd.NewVal = proposed
		cd.Updated = true
	}

	// Post-update guardrail: pressure-axis monotonicity at fixed RPM
	if cfg.EnforceMonotonicity {
		enforcePressureMonotonicity(m, res)
	}

	// Finalize cell deltas & summary stats
	firstDelta := true
	var sumAbsDelta float64
	for i := 0; i < size; i++ {
		cd := &res.Cells[i]
		cd.NewVal = res.NewValues[i]
		cd.Delta = cd.NewVal - cd.CurrentVal
		res.Difference[i] = cd.Delta
		if cd.CurrentVal > 0 {
			cd.DeltaPct = 100.0 * cd.Delta / cd.CurrentVal
		}
		if cd.Updated {
			res.UpdatedCells++
			absD := math.Abs(cd.Delta)
			sumAbsDelta += absD
			if absD > res.MaxAbsDeltaMgC {
				res.MaxAbsDeltaMgC = absD
			}
			if firstDelta {
				res.MinDeltaMgC = cd.Delta
				res.MaxDeltaMgC = cd.Delta
				firstDelta = false
			} else {
				if cd.Delta < res.MinDeltaMgC {
					res.MinDeltaMgC = cd.Delta
				}
				if cd.Delta > res.MaxDeltaMgC {
					res.MaxDeltaMgC = cd.Delta
				}
			}
			if cd.LoadBar >= 0.79 && cd.LoadBar <= 1.11 && absD > res.AntiHowlMaxDeltaMgC {
				res.AntiHowlMaxDeltaMgC = absD
			}
		}
	}
	if res.UpdatedCells > 0 {
		res.AvgAbsDeltaMgC = sumAbsDelta / float64(res.UpdatedCells)
	}

	// Check for sharp cliffs between updated cells and unhit horizontal neighbors
	for r := 0; r < rows; r++ {
		for c := 0; c < cols-1; c++ {
			a := res.Cells[r*cols+c]
			b := res.Cells[r*cols+c+1]
			if a.Updated == b.Updated {
				continue
			}
			avg := 0.5 * (a.NewVal + b.NewVal)
			if avg > 0 && math.Abs(a.NewVal-b.NewVal)/avg > 0.20 {
				res.NeighborCliffCount++
			}
		}
	}
	if res.NeighborCliffCount > 0 {
		res.Warnings = append(res.Warnings, fmt.Sprintf(
			"SURFACE CONTINUITY: %d updated/unhit neighbor cell pair(s) differ by > 20%% along the same load row. Review unhit high-RPM/high-load cells before relying on MAFless or limp-home fallback.",
			res.NeighborCliffCount))
	}
	if len(res.MonotonicAdjustments) > 0 {
		res.Warnings = append(res.Warnings, fmt.Sprintf(
			"MONOTONICITY GUARDRAIL: Adjusted %d cell(s) to preserve non-decreasing airmass along MAFCal.LoadYSP.",
			len(res.MonotonicAdjustments)))
	}

	// Evaluate Before vs After error across all valid samples (and per-cell post-update residual)
	if len(validSamples) > 0 {
		beforeErrs := make([]float64, 0, len(validSamples))
		beforePcts := make([]float64, 0, len(validSamples))
		afterErrs := make([]float64, 0, len(validSamples))
		afterPcts := make([]float64, 0, len(validSamples))
		liveErrs := make([]float64, 0, len(validSamples))
		livePcts := make([]float64, 0, len(validSamples))
		cellAfterErrs := make([][]float64, size)

		for _, s := range validSamples {
			predOld := Lookup2D(m.XAxis, m.YAxis, res.OldValues, s.rpm, s.loadPtrBar)
			predNew := Lookup2D(m.XAxis, m.YAxis, res.NewValues, s.rpm, s.loadPtrBar)
			eo := s.mafActual - predOld
			en := s.mafActual - predNew
			beforeErrs = append(beforeErrs, eo)
			afterErrs = append(afterErrs, en)
			if s.mafActual > 0 {
				beforePcts = append(beforePcts, math.Abs(eo)/s.mafActual*100.0)
				afterPcts = append(afterPcts, math.Abs(en)/s.mafActual*100.0)
			}
			cellAfterErrs[s.cellIdx] = append(cellAfterErrs[s.cellIdx], en)
			if !math.IsNaN(s.ecuRedund) {
				el := s.mafActual - s.ecuRedund
				liveErrs = append(liveErrs, el)
				if s.mafActual > 0 {
					livePcts = append(livePcts, math.Abs(el)/s.mafActual*100.0)
				}
			}
		}

		res.BeforeMetrics = computeErrorMetrics(beforeErrs, beforePcts)
		res.AfterMetrics = computeErrorMetrics(afterErrs, afterPcts)
		if len(liveErrs) > 0 {
			res.LiveECUMetrics = computeErrorMetrics(liveErrs, livePcts)
		}
		for i := 0; i < size; i++ {
			if len(cellAfterErrs[i]) > 0 {
				res.Cells[i].MedianErrAfterMgC = aggregateFloat64(cellAfterErrs[i], useMean)
			}
		}
	}

	return res, nil
}

// enforcePressureMonotonicity ensures that at every fixed RPM column, updated
// cells never violate non-decreasing airmass with increasing LoadYSP pressure.
func enforcePressureMonotonicity(m *MapData, res *Result) {
	cols, rows := m.Cols(), m.Rows()
	for c := 0; c < cols; c++ {
		// Forward pass: ensure updated cell [r,c] >= [r-1,c]
		for r := 1; r < rows; r++ {
			if m.YAxis[r] <= m.YAxis[r-1] {
				continue
			}
			idx := r*cols + c
			prevIdx := (r-1)*cols + c
			if res.Cells[idx].Updated && res.NewValues[idx] < res.NewValues[prevIdx] {
				before := res.NewValues[idx]
				res.NewValues[idx] = res.NewValues[prevIdx]
				res.Cells[idx].MonotonicAdjusted = true
				res.MonotonicAdjustments = append(res.MonotonicAdjustments, MonotonicAdjustment{
					Row: r, Col: c, RPM: m.XAxis[c], Load: m.YAxis[r],
					Before: before, After: res.NewValues[idx],
					Reason: fmt.Sprintf("raised to >= lower-pressure row %.2f bar (%.0f mg/c)", m.YAxis[r-1], res.NewValues[prevIdx]),
				})
			}
		}
		// Backward pass: ensure updated cell [r,c] <= unhit upper row [r+1,c]
		for r := rows - 2; r >= 0; r-- {
			if m.YAxis[r+1] <= m.YAxis[r] {
				continue
			}
			idx := r*cols + c
			nextIdx := (r+1)*cols + c
			if res.Cells[idx].Updated && res.NewValues[idx] > res.NewValues[nextIdx] {
				before := res.NewValues[idx]
				res.NewValues[idx] = res.NewValues[nextIdx]
				res.Cells[idx].MonotonicAdjusted = true
				res.MonotonicAdjustments = append(res.MonotonicAdjustments, MonotonicAdjustment{
					Row: r, Col: c, RPM: m.XAxis[c], Load: m.YAxis[r],
					Before: before, After: res.NewValues[idx],
					Reason: fmt.Sprintf("capped to <= higher-pressure row %.2f bar (%.0f mg/c)", m.YAxis[r+1], res.NewValues[nextIdx]),
				})
			}
		}
	}
}

// BuildPatch constructs a tuningpack.TuningPatch JSON structure for
// MAFCal.m_RedundantAirMap compatible with txlogger's Import Patch workflow.
func BuildPatch(m *MapData, res *Result, description string) (*tuningpack.TuningPatch, error) {
	if m == nil || res == nil {
		return nil, fmt.Errorf("map data and calibration result are required")
	}
	cols, rows := m.Cols(), m.Rows()
	if len(res.NewValues) != cols*rows {
		return nil, fmt.Errorf("dimension mismatch: %d values vs %dx%d", len(res.NewValues), rows, cols)
	}
	grid := make([][]float64, rows)
	changed := 0
	for r := 0; r < rows; r++ {
		row := make([]float64, cols)
		for c := 0; c < cols; c++ {
			idx := r*cols + c
			row[c] = res.NewValues[idx]
			if math.Abs(res.NewValues[idx]-res.OldValues[idx]) > 1e-9 {
				changed++
			}
		}
		grid[r] = row
	}
	rawVals, err := json.Marshal(grid)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(description) == "" {
		description = fmt.Sprintf("Calibrated %s (%d/%d cells modified, valid rows: %d)",
			TargetSymbolName, changed, cols*rows, res.Rejections.ValidRows)
	}
	reason := fmt.Sprintf(
		"Calibrated from %d valid steady-state rows (smoothing %.0f%%, %s agg, min_n=%d). Modified %d/%d cells; median |err| %.1f -> %.1f mg/c (RMSE %.1f -> %.1f mg/c).",
		res.Rejections.ValidRows,
		res.Settings.Smoothing*100,
		res.Settings.AggregationMethod,
		res.Settings.MinSamplesPerCell,
		changed,
		cols*rows,
		res.BeforeMetrics.MedianAbsMgC,
		res.AfterMetrics.MedianAbsMgC,
		res.BeforeMetrics.RMSEMgC,
		res.AfterMetrics.RMSEMgC,
	)
	return &tuningpack.TuningPatch{
		TargetBinSHA256: m.BinSHA256,
		Description:     description,
		Changes: []tuningpack.PatchChange{
			{
				Symbol:         TargetSymbolName,
				Reason:         reason,
				Values:         rawVals,
				TxloggerString: FormatT7SuiteString(res.NewValues, cols, rows),
			},
		},
	}, nil
}

// FormatT7SuiteString serializes values in txlogger / T7Suite clipboard format.
func FormatT7SuiteString(values []float64, cols, rows int) string {
	return tuningpack.SerializeTxloggerString(values, cols, rows)
}

// FormatReport renders a human-readable diagnostic report showing sample counts,
// rejection breakdown, before/after accuracy, warnings, cell hit counts, and deltas.
func FormatReport(m *MapData, res *Result) string {
	if m == nil || res == nil {
		return "No calibration result available."
	}
	var sb strings.Builder
	cols, rows := m.Cols(), m.Rows()
	rej := res.Rejections

	sb.WriteString("========================================================================\n")
	sb.WriteString("  Trionic 7 MAFCal.m_RedundantAirMap Calibration Report\n")
	sb.WriteString("========================================================================\n")
	if m.BinFilename != "" {
		sb.WriteString(fmt.Sprintf("Binary       : %s", m.BinFilename))
		if len(m.BinSHA256) >= 12 {
			sb.WriteString(fmt.Sprintf(" (SHA256: %s)", m.BinSHA256[:12]))
		}
		sb.WriteString("\n")
	}
	sb.WriteString(fmt.Sprintf("Map Axes     : %d RPM cols [%.0f..%.0f] x %d Load rows [%.2f..%.2f bar]\n",
		cols, m.XAxis[0], m.XAxis[cols-1], rows, m.YAxis[0], m.YAxis[rows-1]))
	sb.WriteString(fmt.Sprintf("LoadPointer  : Direct MAFProt.LoadPointer=%d file(s), Reconstructed=%d file(s)\n",
		res.UsedDirectLoadPtr, res.UsedReconstructedLP))
	sb.WriteString(fmt.Sprintf("Settings     : Agg=%s | MinN=%d | Smooth=%.0f%% | MaxStep=±%.0f%% | Purge=%s | Mono=%v\n",
		res.Settings.AggregationMethod, res.Settings.MinSamplesPerCell,
		res.Settings.Smoothing*100, res.Settings.MaxStepPct, res.Settings.PurgeMode, res.Settings.EnforceMonotonicity))
	sb.WriteString(fmt.Sprintf("Rows         : Valid %d / %d (%.1f%%)\n",
		rej.ValidRows, rej.TotalRows, pctOf(rej.ValidRows, rej.TotalRows)))
	sb.WriteString(fmt.Sprintf("Rejections   : LowRPM/MAF=%d, Fault=%d, Temp=%d, FCut=%d, TransFlag=%d, BPV=%d, Purge=%d, Deriv=%d\n",
		rej.EngineOffOrLow, rej.SensorFault, rej.TempRejected, rej.FCutRejected,
		rej.TransFlagRej, rej.BypassSettleRej, rej.PurgeRejected, rej.DerivRejected))
	sb.WriteString(fmt.Sprintf("Bounds/Clamp : AboveMaxLoad=%d (peak %.3f bar), BelowMinLoad=%d, OutOfRPM=%d (peak %.0f), OutOfTol=%d\n",
		rej.ClampedAboveLoad, res.MaxObservedLoadBar, rej.ClampedBelowLoad,
		rej.ClampedOutOfRPM, res.MaxObservedRPM, rej.OutOfCellTol))
	sb.WriteString(fmt.Sprintf("Cells        : Updated=%d / %d | Skipped=%d | StepClamped=%d | Avg|Δ|=%.1f mg/c | Range=[%+.0f, %+.0f] mg/c\n",
		res.UpdatedCells, cols*rows, res.SkippedCells, res.StepClampedCells,
		res.AvgAbsDeltaMgC, res.MinDeltaMgC, res.MaxDeltaMgC))
	sb.WriteString(fmt.Sprintf("Safety Band  : Anti-Howl BPV (0.8-1.1 bar) max |Δ| = %.0f mg/c | Monotonic adj = %d | Neighbor cliffs (>20%%) = %d\n",
		res.AntiHowlMaxDeltaMgC, len(res.MonotonicAdjustments), res.NeighborCliffCount))

	if res.BeforeMetrics.SampleCount > 0 {
		sb.WriteString("\n--- Accuracy vs. Ground-Truth MAF.m_AirInlet (All Valid Rows) ---\n")
		sb.WriteString(fmt.Sprintf("Before (Current Bin) : median |err| = %5.1f mg/c (%.2f%%) | RMSE = %5.1f mg/c | P95 = %5.1f mg/c | bias = %+.1f mg/c\n",
			res.BeforeMetrics.MedianAbsMgC, res.BeforeMetrics.MedianAbsPct,
			res.BeforeMetrics.RMSEMgC, res.BeforeMetrics.P95AbsMgC, res.BeforeMetrics.MeanErrMgC))
		sb.WriteString(fmt.Sprintf("After  (Calibrated)  : median |err| = %5.1f mg/c (%.2f%%) | RMSE = %5.1f mg/c | P95 = %5.1f mg/c | bias = %+.1f mg/c\n",
			res.AfterMetrics.MedianAbsMgC, res.AfterMetrics.MedianAbsPct,
			res.AfterMetrics.RMSEMgC, res.AfterMetrics.P95AbsMgC, res.AfterMetrics.MeanErrMgC))
		if res.LiveECUMetrics.SampleCount > 0 {
			sb.WriteString(fmt.Sprintf("Live ECU m_AirFromp  : median |err| = %5.1f mg/c (%.2f%%) | RMSE = %5.1f mg/c | P95 = %5.1f mg/c | bias = %+.1f mg/c (n=%d)\n",
				res.LiveECUMetrics.MedianAbsMgC, res.LiveECUMetrics.MedianAbsPct,
				res.LiveECUMetrics.RMSEMgC, res.LiveECUMetrics.P95AbsMgC, res.LiveECUMetrics.MeanErrMgC, res.LiveECUMetrics.SampleCount))
		}
	}

	if res.HasImpliedPComp {
		sb.WriteString(fmt.Sprintf("Implied OBDAdap.p_AirInletComp: %+.1f mbar (estimated from ActualIn.p_AirInlet vs logged MAF.m_AirFromp_AirInlet)\n", res.ImpliedPCompMbar))
	}
	if len(res.MissingOptionalCols) > 0 {
		sb.WriteString("Absent optional cols : " + strings.Join(res.MissingOptionalCols, ", ") + "\n")
	}
	if len(res.Warnings) > 0 {
		sb.WriteString("\n--- Warnings & Guardrails ---\n")
		for _, w := range res.Warnings {
			sb.WriteString("  [!] " + w + "\n")
		}
	}

	// Hit count matrix (top row = highest LoadYSP, matching T7Suite / txlogger viewer)
	sb.WriteString("\n--- Cell Hit Counts (Valid Steady Samples; Rows = LoadYSP bar, Cols = n_EngXSP RPM) ---\n")
	writeGridHeader(&sb, m.XAxis)
	for r := rows - 1; r >= 0; r-- {
		sb.WriteString(fmt.Sprintf("%5.2f |", m.YAxis[r]))
		for c := 0; c < cols; c++ {
			n := res.HitCounts[r*cols+c]
			if n == 0 {
				sb.WriteString("     .")
			} else {
				sb.WriteString(fmt.Sprintf("%6d", n))
			}
		}
		sb.WriteString("\n")
	}

	// Delta matrix
	sb.WriteString("\n--- Proposed Δ (New - Current, mg/c; '*' = step-clamped, 'M' = monotonicity-adjusted) ---\n")
	writeGridHeader(&sb, m.XAxis)
	for r := rows - 1; r >= 0; r-- {
		sb.WriteString(fmt.Sprintf("%5.2f |", m.YAxis[r]))
		for c := 0; c < cols; c++ {
			cd := res.Cells[r*cols+c]
			if !cd.Updated {
				sb.WriteString("     .")
				continue
			}
			tag := ""
			if cd.MonotonicAdjusted {
				tag = "M"
			} else if cd.StepClamped {
				tag = "*"
			}
			sb.WriteString(fmt.Sprintf("%+5.0f%s", cd.Delta, fmtTagPad(tag)))
		}
		sb.WriteString("\n")
	}

	return sb.String()
}

func fmtTagPad(tag string) string {
	if tag == "" {
		return " "
	}
	return tag
}

func writeGridHeader(sb *strings.Builder, xAxis []float64) {
	sb.WriteString(" bar  |")
	for _, x := range xAxis {
		sb.WriteString(fmt.Sprintf("%6.0f", x))
	}
	sb.WriteString("\n------+")
	for range xAxis {
		sb.WriteString("------")
	}
	sb.WriteString("\n")
}

func nearestAxisIndex(axis []float64, v, tolPct float64) (int, bool) {
	n := len(axis)
	if n == 0 {
		return 0, false
	}
	if n == 1 {
		return 0, true
	}
	bestIdx := 0
	bestDist := math.Abs(v - axis[0])
	for i := 1; i < n; i++ {
		if d := math.Abs(v - axis[i]); d < bestDist {
			bestDist = d
			bestIdx = i
		}
	}
	if tolPct >= 100.0 {
		return bestIdx, true
	}
	frac := tolPct / 100.0
	var halfSpan float64
	switch {
	case v < axis[bestIdx] && bestIdx > 0:
		halfSpan = 0.5 * (axis[bestIdx] - axis[bestIdx-1])
	case v > axis[bestIdx] && bestIdx < n-1:
		halfSpan = 0.5 * (axis[bestIdx+1] - axis[bestIdx])
	case bestIdx == 0:
		halfSpan = 0.5 * (axis[1] - axis[0])
	default:
		halfSpan = 0.5 * (axis[n-1] - axis[n-2])
	}
	return bestIdx, bestDist <= halfSpan*frac+1e-9
}

func firstSeries(m map[string][]float64, names ...string) []float64 {
	for _, n := range names {
		if arr, ok := m[n]; ok && len(arr) > 0 {
			return arr
		}
	}
	return nil
}

func aggregateFloat64(vals []float64, useMean bool) float64 {
	if len(vals) == 0 {
		return 0
	}
	if useMean {
		var s float64
		for _, v := range vals {
			s += v
		}
		return s / float64(len(vals))
	}
	return medianFloat64(vals)
}

func medianFloat64(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := slices.Clone(vals)
	slices.Sort(cp)
	mid := len(cp) / 2
	if len(cp)%2 == 1 {
		return cp[mid]
	}
	return 0.5 * (cp[mid-1] + cp[mid])
}

func computeErrorMetrics(errs, absPcts []float64) ErrorMetrics {
	n := len(errs)
	if n == 0 {
		return ErrorMetrics{}
	}
	var sum, sumSq float64
	absErrs := make([]float64, n)
	for i, e := range errs {
		sum += e
		sumSq += e * e
		absErrs[i] = math.Abs(e)
	}
	slices.Sort(absErrs)
	p95Idx := int(math.Floor(0.95 * float64(n-1)))
	if p95Idx < 0 {
		p95Idx = 0
	}
	return ErrorMetrics{
		SampleCount:  n,
		MeanErrMgC:   sum / float64(n),
		MedianAbsMgC: medianFloat64(absErrs),
		RMSEMgC:      math.Sqrt(sumSq / float64(n)),
		P95AbsMgC:    absErrs[p95Idx],
		MedianAbsPct: medianFloat64(absPcts),
	}
}

func pctOf(part, total int) float64 {
	if total <= 0 {
		return 0
	}
	return 100.0 * float64(part) / float64(total)
}
