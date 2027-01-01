package matrixbuilder

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// LogFileData stores one log file's chronological elapsed timestamps and
// row-aligned series so preprocessing runs per-file without bleeding
// derivatives or lockouts across file boundaries.
type LogFileData struct {
	Name   string
	Times  []float64            // elapsed seconds (t_sec) from start of file
	Series map[string][]float64 // row-aligned series
	N      int
}

// ParseTimestampSec parses a numeric seconds string (supporting '.' and ','
// decimal separators) or an ISO/clock timestamp into seconds.
func ParseTimestampSec(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty timestamp")
	}
	norm := strings.ReplaceAll(s, ",", ".")
	if v, err := strconv.ParseFloat(norm, 64); err == nil {
		return v, nil
	}
	layouts := []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05.999999999-0700",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"15:04:05.999999999",
		"15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, norm); err == nil {
			return float64(t.UnixNano()) / 1e9, nil
		}
	}
	return 0, fmt.Errorf("unrecognized timestamp %q", s)
}

// NormalizeBatteryVoltage converts deci-volt battery logs (> 30) to volts.
func NormalizeBatteryVoltage(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	if v > 30.0 {
		return v / 10.0
	}
	return v
}

// ComputeFlowRateGramsPerSec computes mass air flow in g/s from T7 mg/c and RPM.
func ComputeFlowRateGramsPerSec(mafMgC, rpm float64) float64 {
	return (mafMgC * rpm) / 30000.0
}

// ComputeWidebandLag returns the transport + sensor/CAN delay tau (seconds).
func ComputeWidebandLag(mafMgC, rpm float64, cfg TuningSettings) float64 {
	mDot := ComputeFlowRateGramsPerSec(mafMgC, rpm)
	if mDot < 1.0 {
		mDot = 1.0
	}
	tau := cfg.TauSensorSec + cfg.KExhaustGrams/mDot
	if tau < 0 {
		tau = 0
	}
	if cfg.MaxLagClampSec > 0 && tau > cfg.MaxLagClampSec {
		tau = cfg.MaxLagClampSec
	}
	return tau
}

// AlignWidebandSeries computes Lambda.External_Aligned by linearly interpolating
// lambdaExt at t_sec + tau for each row. Tail rows where t_sec + tau > t_max
// are marked invalid (NaN, valid=false).
func AlignWidebandSeries(times, maf, rpm, lambdaExt []float64, cfg TuningSettings) ([]float64, []bool) {
	n := len(times)
	aligned := make([]float64, n)
	valid := make([]bool, n)
	for i := range aligned {
		aligned[i] = math.NaN()
	}
	if n == 0 || len(lambdaExt) < n {
		return aligned, valid
	}
	if !cfg.EnableWidebandLagShift {
		for i := 0; i < n; i++ {
			if !math.IsNaN(lambdaExt[i]) {
				aligned[i] = lambdaExt[i]
				valid[i] = true
			}
		}
		return aligned, valid
	}

	tMax := times[n-1]
	j := 0
	for i := 0; i < n; i++ {
		if math.IsNaN(times[i]) {
			continue
		}
		mVal := 0.0
		if i < len(maf) && !math.IsNaN(maf[i]) {
			mVal = maf[i]
		}
		rVal := 0.0
		if i < len(rpm) && !math.IsNaN(rpm[i]) {
			rVal = rpm[i]
		}
		tau := ComputeWidebandLag(mVal, rVal, cfg)
		targetT := times[i] + tau
		if targetT > tMax {
			continue // drop tail rows
		}
		if targetT < times[0] {
			continue
		}
		// Advance or rewind pointer j so times[j] <= targetT <= times[j+1]
		for j > 0 && times[j] > targetT {
			j--
		}
		for j+1 < n && times[j+1] < targetT {
			j++
		}
		if j+1 >= n {
			if !math.IsNaN(lambdaExt[n-1]) {
				aligned[i] = lambdaExt[n-1]
				valid[i] = true
			}
			continue
		}
		v0, v1 := lambdaExt[j], lambdaExt[j+1]
		if math.IsNaN(v0) || math.IsNaN(v1) {
			continue
		}
		span := times[j+1] - times[j]
		if span <= 0 {
			aligned[i] = v0
		} else {
			frac := (targetT - times[j]) / span
			aligned[i] = v0 + frac*(v1-v0)
		}
		valid[i] = true
	}
	return aligned, valid
}

// AutoCalibrateWidebandLag finds clean FCut onset transitions (0 -> >0) across
// loaded logs, measures the delay until Lambda.External crosses 1.20, and fits
// tau = tau_sensor + k_exhaust / m_dot_air.
func AutoCalibrateWidebandLag(files []LogFileData, cfg TuningSettings) (tauSensor, kExhaust float64, pairs int, err error) {
	return AutoCalibrateWidebandLagWithSeries(files, cfg, "")
}

// AutoCalibrateWidebandLagWithSeries is like AutoCalibrateWidebandLag but
// prefers widebandSeries when non-empty (falling back to Lambda.External,
// DisplProt.LambdaScanner, Lambda.ADScanner).
func AutoCalibrateWidebandLagWithSeries(files []LogFileData, cfg TuningSettings, widebandSeries string) (tauSensor, kExhaust float64, pairs int, err error) {
	maxSearch := cfg.MaxLagClampSec
	if maxSearch <= 0 {
		maxSearch = 1.5
	}
	var xs, ys []float64
	for _, f := range files {
		if f.N < 5 || len(f.Times) < f.N {
			continue
		}
		fcut := firstSeries(f.Series, "FCut.CutStatus")
		var lam []float64
		if widebandSeries != "" {
			lam = f.Series[widebandSeries]
		}
		if len(lam) < f.N {
			lam = firstSeries(f.Series, "Lambda.External", "DisplProt.LambdaScanner", "Lambda.ADScanner")
		}
		maf := firstSeries(f.Series, "MAF.m_AirInlet")
		rpm := firstSeries(f.Series, "ActualIn.n_Engine", "In.n_Engine")
		if len(fcut) < f.N || len(lam) < f.N || len(maf) < f.N || len(rpm) < f.N {
			continue
		}
		for i := 1; i < f.N-1; i++ {
			if math.IsNaN(fcut[i-1]) || math.IsNaN(fcut[i]) || math.IsNaN(lam[i]) {
				continue
			}
			// Clean FCut onset: previously 0 and lambda near stoich/rich (< 1.10), now > 0
			if fcut[i-1] != 0 || fcut[i] == 0 || lam[i] >= 1.10 {
				continue
			}
			if math.IsNaN(maf[i-1]) || math.IsNaN(rpm[i-1]) {
				continue
			}
			mDot := ComputeFlowRateGramsPerSec(maf[i-1], rpm[i-1])
			if mDot < 1.0 {
				continue
			}
			t0 := f.Times[i]
			// Find first crossing of Lambda.External >= 1.20 within maxSearch
			for k := i + 1; k < f.N; k++ {
				dt := f.Times[k] - t0
				if dt > maxSearch {
					break
				}
				if math.IsNaN(lam[k]) {
					continue
				}
				if lam[k] >= 1.20 {
					// Linearly refine crossing time
					crossT := f.Times[k]
					if k > i && !math.IsNaN(lam[k-1]) && lam[k-1] < 1.20 && lam[k] > lam[k-1] {
						frac := (1.20 - lam[k-1]) / (lam[k] - lam[k-1])
						crossT = f.Times[k-1] + frac*(f.Times[k]-f.Times[k-1])
					}
					delay := crossT - t0
					if delay > 0.02 && delay <= maxSearch {
						xs = append(xs, 1.0/mDot)
						ys = append(ys, delay)
					}
					break
				}
			}
		}
	}

	pairs = len(xs)
	if pairs == 0 {
		return 0, 0, 0, fmt.Errorf("no clean FCut 0->nonzero transitions with Lambda.External crossing 1.20 found")
	}
	if pairs == 1 {
		// Single point: keep default k_exhaust and solve tau_sensor
		ke := cfg.KExhaustGrams
		ts := math.Max(0.02, ys[0]-ke*xs[0])
		return ts, ke, pairs, nil
	}

	// Ordinary least squares: y = tau_sensor + k_exhaust * x
	m, b, ok := linearRegression(xs, ys)
	if !ok || m < 0 {
		// Flow range too narrow or noisy slope: estimate tau_sensor with median residual
		medY := medianFloat64(ys)
		medX := medianFloat64(xs)
		ke := cfg.KExhaustGrams
		ts := math.Max(0.02, medY-ke*medX)
		return ts, ke, pairs, nil
	}
	if b < 0.02 {
		b = 0.02
	}
	if b > maxSearch {
		b = maxSearch
	}
	if m > 20.0 {
		m = 20.0
	}
	return b, m, pairs, nil
}

// InjectorModel holds optional calibration tables from the loaded .bin used for
// base pulse-width prediction and injector analysis.
type InjectorModel struct {
	InjectorConst float64   // g/min
	BattCorrSP    []float64 // V
	BattCorrTab   []float64 // us
	AirXSP        []float64 // mg/c
	RpmYSP        []float64 // RPM
	BFuelMap      []float64 // Petrol VE factor BFuelCal.Map (row-major: r*cols + c)
	E85FuelMap    []float64 // Optional E85 VE factor BFuelCal.StartMap (row-major: r*cols + c)
	EthanolPct    float64
	EthActMinFuel float64 // E85Cal.X_EthActMinFuel (0.1% units; 0 => DefaultEthActMinFuel = 80)
	EthActMaxFuel float64 // E85Cal.X_EthActMaxFuel (0.1% units; 0 => DefaultEthActMaxFuel = 850)
	AFRE00        float64 // E85Cal.AFR_E00 / 100 (0 => DefaultAFRE00 = 14.65)
	AFRE85        float64 // E85Cal.AFR_E85 / 100 (0 => DefaultAFRE85 = 9.84)
}

// StoichAFR returns the T7 stoichiometric AFR for this model's EthanolPct and
// binary AFR_E00 / AFR_E85 calibration.
func (m *InjectorModel) StoichAFR() float64 {
	if m == nil {
		return EthanolStoichAFR(0)
	}
	return EthanolStoichAFRWithCal(m.EthanolPct, m.AFRE00, m.AFRE85)
}

// Valid reports whether the model has all data needed to predict base PW.
func (m *InjectorModel) Valid() bool {
	return m != nil &&
		m.InjectorConst > 0 &&
		len(m.BattCorrSP) > 0 &&
		len(m.BattCorrSP) == len(m.BattCorrTab) &&
		len(m.AirXSP) > 0 &&
		len(m.RpmYSP) > 0 &&
		len(m.BFuelMap) == len(m.AirXSP)*len(m.RpmYSP)
}

// DeadTime returns interpolated injector dead time DT(V) in microseconds.
func (m *InjectorModel) DeadTime(volts float64) float64 {
	return Lookup1D(m.BattCorrSP, m.BattCorrTab, NormalizeBatteryVoltage(volts))
}

// BlendedBFuel returns the effective T7 base fuel factor at (mafMgC, rpm),
// blending BFuelCal.Map and BFuelCal.StartMap with EthanolFuelBlendWeight
// (EU0DF25O 0x0003BE8C..0x0003EE52) when E85FuelMap is loaded.
func (m *InjectorModel) BlendedBFuel(mafMgC, rpm float64) float64 {
	bf := Lookup2D(m.AirXSP, m.RpmYSP, m.BFuelMap, mafMgC, rpm)
	if len(m.E85FuelMap) == len(m.BFuelMap) && len(m.E85FuelMap) > 0 {
		w := EthanolFuelBlendWeight(m.EthanolPct, m.EthActMinFuel, m.EthActMaxFuel)
		if w > 0 {
			e85 := Lookup2D(m.AirXSP, m.RpmYSP, m.E85FuelMap, mafMgC, rpm)
			bf = bf + w*(e85-bf)
		}
	}
	return bf
}

// PredictedBasePW computes expected base pulse width in microseconds:
// DT(V) + (MAF * BF / AFR_stoich) * 1000 * (60 / IC).
func (m *InjectorModel) PredictedBasePW(mafMgC, rpm, volts float64) float64 {
	return m.PredictedBasePWWithMulAdapt(mafMgC, rpm, volts, 1.0)
}

// PredictedBasePWWithMulAdapt computes expected base pulse width in microseconds
// including Trionic 7's multiplicative fuel adaptation factor (applied to
// m_FuelActual / t_InjBasic before adding BattCorrTab dead time).
func (m *InjectorModel) PredictedBasePWWithMulAdapt(mafMgC, rpm, volts, mulFuelFactor float64) float64 {
	if mulFuelFactor <= 0 {
		mulFuelFactor = 1.0
	}
	bf := m.BlendedBFuel(mafMgC, rpm)
	afrStoich := m.StoichAFR()
	dt := m.DeadTime(volts)
	fuelUg := (mafMgC * bf / afrStoich) * 1000.0 * mulFuelFactor
	return dt + fuelUg*(60.0/m.InjectorConst)
}

// MulFuelAdaptFactor converts logged Trionic 7 multiplicative fuel adaptation
// into a fuel multiplier (1.0 = no trim).
// In EU0DF25O ecusymbol definitions:
//   - AdpFuelAdap.MulFuelAdapt has CF=1.0 (raw 0.01% units, e.g. 500 => +5.00% => 1.05).
//   - AdpFuelProt.MulFuelAdapt has CF=0.01 (% units, e.g. 5.00 => +5.00% => 1.05).
func MulFuelAdaptFactor(adapVal, protVal float64, hasAdap, hasProt bool) float64 {
	if hasAdap && !math.IsNaN(adapVal) && !math.IsInf(adapVal, 0) {
		return 1.0 + adapVal/10000.0
	}
	if hasProt && !math.IsNaN(protVal) && !math.IsInf(protVal, 0) {
		return 1.0 + protVal/100.0
	}
	return 1.0
}

// ExtractEthanolPctFromLogs extracts the median ethanol percentage (0.0..85.0%)
// from E85.X_EthanolActual across loaded logs. Trionic 7 logs E85.X_EthanolActual
// in tenths of a percent (0..850, e.g. 67 => 6.7%).
func ExtractEthanolPctFromLogs(files []LogFileData) (float64, bool) {
	var vals []float64
	for _, f := range files {
		eth := firstSeries(f.Series, "E85.X_EthanolActual")
		if len(eth) == 0 {
			continue
		}
		for _, raw := range eth {
			if math.IsNaN(raw) || math.IsInf(raw, 0) || raw < 0 {
				continue
			}
			pct := raw / 10.0
			if pct < 0 {
				pct = 0
			} else if pct > 85.0 {
				pct = 85.0
			}
			vals = append(vals, pct)
		}
	}
	if len(vals) == 0 {
		return 0, false
	}
	med := medianFloat64(vals)
	return math.Round(med*10) / 10, true
}

// lookbackIndex returns the nearest earlier index j < i with
// times[i] - times[j] >= windowSec, advancing from prev in O(1) amortized time.
// At the start of a log where times[i] - times[0] < windowSec, it falls back
// cleanly to index 0. When windowSec <= 0 it returns i-1.
func lookbackIndex(times []float64, i, prev int, windowSec float64) int {
	if i <= 0 {
		return 0
	}
	if windowSec <= 0 {
		return i - 1
	}
	j := prev
	if j < 0 {
		j = 0
	}
	if j >= i {
		j = i - 1
	}
	for j+1 < i && (times[i]-times[j+1]) >= windowSec {
		j++
	}
	return j
}

// Lookup2D performs clamped bilinear interpolation on a row-major 2D map.
func Lookup2D(xs, ys, z []float64, x, y float64) float64 {
	nx, ny := len(xs), len(ys)
	if nx == 0 || ny == 0 || len(z) != nx*ny {
		return 0
	}
	c0, c1, fx := bracket1D(xs, x)
	r0, r1, fy := bracket1D(ys, y)
	z00 := z[r0*nx+c0]
	z10 := z[r0*nx+c1]
	z01 := z[r1*nx+c0]
	z11 := z[r1*nx+c1]
	top := z00 + fx*(z10-z00)
	bot := z01 + fx*(z11-z01)
	return top + fy*(bot-top)
}

// Bracket1D returns the breakpoints on either side of v and how far v is from the
// first to the second (0..1), clamped to the axis ends like Lookup2D.
func Bracket1D(axis []float64, v float64) (i0, i1 int, frac float64) {
	return bracket1D(axis, v)
}

func bracket1D(axis []float64, v float64) (i0, i1 int, frac float64) {
	n := len(axis)
	if n <= 1 || v <= axis[0] {
		return 0, 0, 0
	}
	if v >= axis[n-1] {
		return n - 1, n - 1, 0
	}
	for i := 0; i < n-1; i++ {
		if v >= axis[i] && v <= axis[i+1] {
			span := axis[i+1] - axis[i]
			if span == 0 {
				return i, i, 0
			}
			return i, i + 1, (v - axis[i]) / span
		}
	}
	return n - 1, n - 1, 0
}

// RejectionCounts tracks why rows were excluded during preprocessing.
type RejectionCounts struct {
	TotalRows     int
	ValidRows     int
	TempRejected  int
	TransRejected int
	FCutRejected  int
	KnockRejected int
	BasePWRejected int
	RangeRejected int
	LagTailDropped int
	TolRejected   int
}

// PreprocessedFuelGrid holds gated, lag-aligned, binned cell statistics.
type PreprocessedFuelGrid struct {
	Values           []float64 // aggregated Z value per cell (Median or Mean)
	CorrectionRatios []float64 // aggregated per-sample Lambda / Lookup2D(TargetLambda, MAF, RPM) ratio per OL cell
	ValidCounts      []int     // valid samples per cell
	TotalCounts      []int     // total samples landing in cell before gating
	RawLambda        []float64 // aggregated raw Lambda.External per cell (if available)
	AlignedLambda    []float64 // aggregated aligned Lambda.External per cell (if available)
	Rejections       RejectionCounts
	MissingColumns   []string
}

// PreprocessAndBinFuelData runs per-file chronological preprocessing (lag
// alignment, derivative gates, FCut/knock lockouts, temperature & base-PW
// gates) and aggregates valid samples per map cell.
func PreprocessAndBinFuelData(
	files []LogFileData,
	zSeries string,
	xAxis, yAxis []float64,
	closedLoopMask []bool,
	xTol, yTol float64,
	cfg TuningSettings,
	inj *InjectorModel,
) PreprocessedFuelGrid {
	return PreprocessAndBinFuelDataWithTarget(files, zSeries, xAxis, yAxis, closedLoopMask, xTol, yTol, cfg, inj, nil)
}

// PreprocessAndBinFuelDataWithTarget is like PreprocessAndBinFuelData, and when
// targetLambda is provided for an open-loop wideband series it computes each
// sample's correction ratio against the bilinearly interpolated target lambda
// at that sample's exact (MAF, RPM) before aggregating per cell.
func PreprocessAndBinFuelDataWithTarget(
	files []LogFileData,
	zSeries string,
	xAxis, yAxis []float64,
	closedLoopMask []bool,
	xTol, yTol float64,
	cfg TuningSettings,
	inj *InjectorModel,
	targetLambda []float64,
) PreprocessedFuelGrid {
	cols, rows := len(xAxis), len(yAxis)
	size := cols * rows
	out := PreprocessedFuelGrid{
		Values:           make([]float64, size),
		CorrectionRatios: make([]float64, size),
		ValidCounts:      make([]int, size),
		TotalCounts:      make([]int, size),
		RawLambda:        make([]float64, size),
		AlignedLambda:    make([]float64, size),
	}
	if size == 0 || len(files) == 0 {
		return out
	}

	isCLSeries := IsClosedLoopSeries(zSeries)
	isOLSeries := IsOpenLoopSeries(zSeries)
	useInterpTarget := isOLSeries && len(targetLambda) == size

	cellVals := make([][]float64, size)
	cellRatios := make([][]float64, size)
	cellRawLam := make([][]float64, size)
	cellAlLam := make([][]float64, size)

	missingSet := make(map[string]bool)

	for _, f := range files {
		if f.N == 0 {
			continue
		}
		times := f.Times
		if len(times) < f.N {
			// Fallback synthetic 10 Hz clock if timestamps are absent
			times = make([]float64, f.N)
			for i := range times {
				times[i] = float64(i) * 0.1
			}
		}

		maf := firstSeries(f.Series, "MAF.m_AirInlet")
		rpm := firstSeries(f.Series, "ActualIn.n_Engine", "In.n_Engine")
		if len(maf) < f.N || len(rpm) < f.N {
			continue
		}

		zArr := f.Series[zSeries]
		if len(zArr) < f.N && isOLSeries && zSeries == "" {
			zArr = firstSeries(f.Series, "Lambda.External", "DisplProt.LambdaScanner", "Lambda.ADScanner")
		}
		if len(zArr) < f.N {
			continue
		}

		tEng := firstSeries(f.Series, "ActualIn.T_Engine")
		tAir := firstSeries(f.Series, "ActualIn.T_AirInlet")
		press := firstSeries(f.Series, "ActualIn.p_AirInlet", "In.p_AirInlet", "ECMStat.p_Diff")
		pedal := firstSeries(f.Series, "Out.X_AccPedal", "In.X_AccPedal")
		fcut := firstSeries(f.Series, "FCut.CutStatus")
		lamStatus := firstSeries(f.Series, "Lambda.Status")
		tInj := firstSeries(f.Series, "BFuelProt.t_InjActual")
		ignOff := firstSeries(f.Series, "IgnProt.fi_Offset")
		uBatt := firstSeries(f.Series, "ActualIn.U_Batt", "In.U_Battery")
		mulAdaptAdap := f.Series["AdpFuelAdap.MulFuelAdapt"]
		mulAdaptProt := f.Series["AdpFuelProt.MulFuelAdapt"]
		var lamExt []float64
		if isOLSeries {
			lamExt = zArr
		} else {
			lamExt = firstSeries(f.Series, "Lambda.External", "DisplProt.LambdaScanner", "Lambda.ADScanner")
		}

		knkCyl := make([][]float64, 0, 4)
		for _, name := range []string{
			"KnkDetAdap.KnkCntCyl.Cyl1",
			"KnkDetAdap.KnkCntCyl.Cyl2",
			"KnkDetAdap.KnkCntCyl.Cyl3",
			"KnkDetAdap.KnkCntCyl.Cyl4",
		} {
			if arr := f.Series[name]; len(arr) >= f.N {
				knkCyl = append(knkCyl, arr)
			}
		}

		if len(ignOff) < f.N {
			missingSet["IgnProt.fi_Offset"] = true
		}
		if len(knkCyl) == 0 {
			missingSet["KnkDetAdap.KnkCntCyl.*"] = true
		}

		var lamAligned []float64
		var lamValid []bool
		if len(lamExt) >= f.N {
			lamAligned, lamValid = AlignWidebandSeries(times, maf, rpm, lamExt, cfg)
		}

		// Precompute lockout masks in chronological order for this file.
		fcutLockUntil := math.Inf(-1)
		knkLockUntil := math.Inf(-1)
		postKnockLockUntil := math.Inf(-1)
		const postKnockLockoutSec = 0.75
		prevKnk := make([]float64, len(knkCyl))
		for k := range prevKnk {
			prevKnk[k] = math.NaN()
		}

		windowSec := cfg.TransientWindowMS / 1000.0
		lbIdx := 0

		for i := 0; i < f.N; i++ {
			t := times[i]
			lbIdx = lookbackIndex(times, i, lbIdx, windowSec)

			hasLamStatus := len(lamStatus) >= f.N && !math.IsNaN(lamStatus[i])
			lamStat := 0
			if hasLamStatus {
				lamStat = int(math.Round(lamStatus[i]))
			}

			// Update FCut lockout state
			inFCut := false
			if len(fcut) >= f.N && !math.IsNaN(fcut[i]) && fcut[i] != 0 {
				inFCut = true
			}
			if hasLamStatus && lamStat == 10 {
				inFCut = true
			}
			if len(tInj) >= f.N && !math.IsNaN(tInj[i]) && tInj[i] <= 0 {
				inFCut = true
			}
			if inFCut {
				fcutLockUntil = t + cfg.FCutRecoveryLockoutSec
			}

			// Update knock counter lockout state
			for k, arr := range knkCyl {
				v := arr[i]
				if !math.IsNaN(v) {
					if !math.IsNaN(prevKnk[k]) && v > prevKnk[k] {
						knkLockUntil = t + cfg.KnockCounterLockoutSec
					}
					prevKnk[k] = v
				}
			}

			// Update 0.75 s post-knock lockout on Lambda.Status==4 (KnkFuel) or
			// active knock retard (handles multiplexed IgnProt.fi_Offset and WOT
			// Lambda.Status=3 overriding Lambda.Status=4).
			if hasLamStatus && lamStat == 4 {
				if until := t + postKnockLockoutSec; until > postKnockLockUntil {
					postKnockLockUntil = until
				}
			}
			if cfg.ExcludeKnockRetardOL && len(ignOff) >= f.N && !math.IsNaN(ignOff[i]) && ignOff[i] < cfg.KnockRetardThreshold {
				if until := t + postKnockLockoutSec; until > postKnockLockUntil {
					postKnockLockUntil = until
				}
			}

			xv, yv := maf[i], rpm[i]
			if math.IsNaN(xv) || math.IsNaN(yv) {
				continue
			}
			out.Rejections.TotalRows++

			c := nearestIndex(xAxis, xv)
			r := nearestIndex(yAxis, yv)
			if (xTol > 0 && xTol < 100 && !withinTolerance(xAxis, c, xv, xTol)) ||
				(yTol > 0 && yTol < 100 && !withinTolerance(yAxis, r, yv, yTol)) {
				out.Rejections.TolRejected++
				continue
			}
			idx := r*cols + c
			out.TotalCounts[idx]++

			isCL := false
			if idx < len(closedLoopMask) {
				isCL = closedLoopMask[idx]
			}
			// Determine Z sample (use aligned Lambda.External for OL series when enabled)
			zv := zArr[i]
			if isOLSeries && len(lamAligned) >= f.N {
				if !lamValid[i] {
					out.Rejections.LagTailDropped++
					continue
				}
				zv = lamAligned[i]
			}
			if math.IsNaN(zv) {
				out.Rejections.RangeRejected++
				continue
			}

			// 1. FCut & recovery lockout
			if inFCut || t <= fcutLockUntil {
				out.Rejections.FCutRejected++
				continue
			}

			// 1b. EU0DF25O Lambda.Status gates (0x00040196..0x0004027A):
			// 4 = KnkFuel enrichment, 8 = Trans.ST_Active transient, 42 = Myrtilos.ExtraFuelFactor.
			// Closed-loop Lambda.LambdaInt requires Lambda.Status == 0 (active closed-loop regulation);
			// wideband tuning in the CL area is allowed even when closed-loop is disabled (e.g. ST_Enable=0).
			if hasLamStatus {
				switch lamStat {
				case 4:
					out.Rejections.KnockRejected++
					continue
				case 8:
					out.Rejections.TransRejected++
					continue
				case 42:
					out.Rejections.BasePWRejected++
					continue
				default:
					if isCLSeries && lamStat != 0 {
						out.Rejections.RangeRejected++
						continue
					}
				}
			}

			// 2. Temperature & warmup gates
			if len(tEng) >= f.N && !math.IsNaN(tEng[i]) && tEng[i] < cfg.MinTEngine {
				out.Rejections.TempRejected++
				continue
			}
			if len(tAir) >= f.N && !math.IsNaN(tAir[i]) {
				if isCL && cfg.EnableMaxTAirInletCL && tAir[i] > cfg.MaxTAirInletCL {
					out.Rejections.TempRejected++
					continue
				}
				if !isCL && tAir[i] > cfg.MaxTAirInletOL {
					out.Rejections.TempRejected++
					continue
				}
			}

			// 3. Valid Lambda.External range
			if len(lamAligned) >= f.N && lamValid[i] {
				lv := lamAligned[i]
				if lv < cfg.MinLambdaExternal || lv > cfg.MaxLambdaExternal {
					out.Rejections.RangeRejected++
					continue
				}
			} else if isOLSeries {
				if zv < cfg.MinLambdaExternal || zv > cfg.MaxLambdaExternal {
					out.Rejections.RangeRejected++
					continue
				}
			}

			// 4. Transient rate-of-change gates (over configurable lookback window)
			if i > 0 {
				j := lbIdx
				dt := t - times[j]
				if dt > 0 {
					maxDMAF := cfg.MaxDMAFdtOL
					maxDP := cfg.MaxDPdtOL
					if isCL || isCLSeries {
						maxDMAF = cfg.MaxDMAFdtCL
						maxDP = cfg.MaxDPdtCL
					}
					if !math.IsNaN(maf[j]) && math.Abs(xv-maf[j])/dt > maxDMAF {
						out.Rejections.TransRejected++
						continue
					}
					if len(press) >= f.N && !math.IsNaN(press[i]) && !math.IsNaN(press[j]) {
						if math.Abs(press[i]-press[j])/dt > maxDP {
							out.Rejections.TransRejected++
							continue
						}
					}
					if len(pedal) >= f.N && !math.IsNaN(pedal[i]) && !math.IsNaN(pedal[j]) {
						if math.Abs(pedal[i]-pedal[j])/dt > cfg.MaxDPedaldt {
							out.Rejections.TransRejected++
							continue
						}
					}
				}
			}

			// 5. Open-loop knock retard, 0.75s post-knock lockout, knock counter lockout, and base-PW deviation (±%)
			if !isCL {
				if cfg.ExcludeKnockRetardOL && ((len(ignOff) >= f.N && !math.IsNaN(ignOff[i]) && ignOff[i] < cfg.KnockRetardThreshold) || t <= postKnockLockUntil) {
					out.Rejections.KnockRejected++
					continue
				}
				if len(knkCyl) > 0 && t <= knkLockUntil {
					out.Rejections.KnockRejected++
					continue
				}
				if inj.Valid() && cfg.MaxBasePWDeviationPct > 0 && len(tInj) >= f.N && !math.IsNaN(tInj[i]) && len(uBatt) >= f.N && !math.IsNaN(uBatt[i]) {
					hasAdap := len(mulAdaptAdap) >= f.N
					hasProt := len(mulAdaptProt) >= f.N
					var adapVal, protVal float64
					if hasAdap {
						adapVal = mulAdaptAdap[i]
					}
					if hasProt {
						protVal = mulAdaptProt[i]
					}
					mulFactor := MulFuelAdaptFactor(adapVal, protVal, hasAdap, hasProt)
					pred := inj.PredictedBasePWWithMulAdapt(xv, yv, uBatt[i], mulFactor)
					if pred > 0 && math.Abs(tInj[i]-pred)/pred > cfg.MaxBasePWDeviationPct/100.0 {
						out.Rejections.BasePWRejected++
						continue
					}
				}
			}

			cellVals[idx] = append(cellVals[idx], zv)
			if useInterpTarget && zv > 0 {
				var tgtLam float64
				if isCL {
					tgtLam = targetLambda[idx]
				} else {
					tgtLam = Lookup2D(xAxis, yAxis, targetLambda, xv, yv)
				}
				if tgtLam > 0 {
					cellRatios[idx] = append(cellRatios[idx], zv/tgtLam)
				}
			}
			if len(lamExt) >= f.N && !math.IsNaN(lamExt[i]) {
				cellRawLam[idx] = append(cellRawLam[idx], lamExt[i])
			}
			if len(lamAligned) >= f.N && lamValid[i] {
				cellAlLam[idx] = append(cellAlLam[idx], lamAligned[i])
			}
			out.Rejections.ValidRows++
		}
	}

	useMean := cfg.AggregationMethod == "Mean"
	for i := 0; i < size; i++ {
		out.ValidCounts[i] = len(cellVals[i])
		if len(cellVals[i]) > 0 {
			out.Values[i] = aggregateFloat64(cellVals[i], useMean)
		}
		if len(cellRatios[i]) > 0 {
			out.CorrectionRatios[i] = aggregateFloat64(cellRatios[i], useMean)
		}
		if len(cellRawLam[i]) > 0 {
			out.RawLambda[i] = aggregateFloat64(cellRawLam[i], useMean)
		}
		if len(cellAlLam[i]) > 0 {
			out.AlignedLambda[i] = aggregateFloat64(cellAlLam[i], useMean)
		}
	}

	for col := range missingSet {
		out.MissingColumns = append(out.MissingColumns, col)
	}
	slices.Sort(out.MissingColumns)
	return out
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
	return (cp[mid-1] + cp[mid]) / 2.0
}

// linearRegression fits y = m*x + b via ordinary least squares.
func linearRegression(xs, ys []float64) (m, b float64, ok bool) {
	n := len(xs)
	if n < 2 || len(ys) != n {
		return 0, 0, false
	}
	var sumX, sumY, sumXX, sumXY float64
	for i := 0; i < n; i++ {
		sumX += xs[i]
		sumY += ys[i]
		sumXX += xs[i] * xs[i]
		sumXY += xs[i] * ys[i]
	}
	nf := float64(n)
	denom := nf*sumXX - sumX*sumX
	if math.Abs(denom) < 1e-12 {
		return 0, 0, false
	}
	m = (nf*sumXY - sumX*sumY) / denom
	b = (sumY - m*sumX) / nf
	return m, b, true
}
