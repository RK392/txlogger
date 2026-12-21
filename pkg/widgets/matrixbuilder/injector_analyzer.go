package matrixbuilder

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// SymbolAccessor is an optional interface implemented by FuelUpdater providers
// that can read and write arbitrary calibration symbols (such as InjCorrCal.*).
type SymbolAccessor interface {
	GetSymbolFloat64s(symbolName string) ([]float64, error)
	UpdateSymbolFloat64s(symbolName string, data []float64) error
}

// Default T7 injector dead-time breakpoints (V) and typical values (us).
var (
	DefaultBattCorrSP  = []float64{5.0, 6.0, 7.0, 8.0, 9.0, 10.0, 11.0, 12.0, 13.0, 14.0, 15.0}
	DefaultBattCorrTab = []float64{2500, 1950, 1550, 1250, 1030, 870, 750, 650, 570, 500, 440}
)

// InjectorBinStat holds per-airmass-bin regression diagnostics for Step A.
type InjectorBinStat struct {
	LowMAF           float64
	HighMAF          float64
	Count            int
	MedianX          float64
	MedianY          float64
	ResidualBeforePc float64
	ResidualAfterPc  float64
}

// VoltageBinStat holds per-voltage-bin diagnostics for Step B.
type VoltageBinStat struct {
	LowV             float64
	HighV            float64
	CenterV          float64
	Count            int
	MedianMAF        float64 // mg/c (used to detect idle-load vs voltage confounding)
	MedianLambdaInt  float64 // %
	SuggestedDeltaDT float64 // us
}

// InjectorAnalysisConfig configures the injector regression and voltage-slope check.
type InjectorAnalysisConfig struct {
	Files          []LogFileData
	Model          InjectorModel
	Settings       TuningSettings
	WidebandSeries string  // optional preferred wideband column (defaults to Lambda.External)
	VRef           float64 // default 13.6 V
	NumBins        int     // default 9 (8-10 bins across 115-580 mg/c)
	MinPerBin      int     // default 15
}

// InjectorAnalysisResult holds Step A and Step B outputs.
type InjectorAnalysisResult struct {
	ValidRowsStepA int
	BinsStepA      []InjectorBinStat

	CurrentIC        float64
	SuggestedIC      float64
	CurrentDTAtVRef  float64
	SuggestedDT      float64
	DeltaDT          float64
	RMSBeforePct     float64
	RMSAfterPct      float64
	LowPWBeforePct   float64
	LowPWAfterPct    float64
	RegressionOK     bool
	ApplyRecommended bool
	Warning          string
	RegressionNote   string

	ValidRowsStepB     int
	VoltageBins        []VoltageBinStat
	VoltageSlopeUsPerV float64
	VoltageSlopeUsed   bool
	VoltageSlopeNote   string
	UpdatedBattCorrTab []float64
}

// AnalyzeInjectors runs Step A (bin-balanced linear regression for IC & DT@V_ref)
// and Step B (steady mid-load voltage-slope check for BattCorrTab).
func AnalyzeInjectors(cfg InjectorAnalysisConfig) InjectorAnalysisResult {
	res := InjectorAnalysisResult{
		CurrentIC: cfg.Model.InjectorConst,
	}
	vRef := cfg.VRef
	if vRef <= 0 {
		vRef = 13.6
	}
	numBins := cfg.NumBins
	if numBins < 8 || numBins > 10 {
		numBins = 9
	}
	minPerBin := cfg.MinPerBin
	if minPerBin <= 0 {
		minPerBin = 15
	}

	if !cfg.Model.Valid() {
		res.RegressionNote = "Injector model incomplete (need InjectorConst, BattCorrSP, BattCorrTab, and BFuelCal.Map)"
		return res
	}

	dtRef := cfg.Model.DeadTime(vRef)
	res.CurrentDTAtVRef = dtRef
	afrStoich := cfg.Model.StoichAFR()

	const (
		minMAF = 115.0
		maxMAF = 580.0
	)
	binWidth := (maxMAF - minMAF) / float64(numBins)
	binXs := make([][]float64, numBins)
	binYs := make([][]float64, numBins)

	// Step B voltage bins: 12.8 to 14.4 V in 0.2 V steps (8 bins)
	const (
		vMin  = 12.8
		vMax  = 14.4
		vStep = 0.2
	)
	numVBins := int(math.Round((vMax - vMin) / vStep))
	vLamInt := make([][]float64, numVBins)
	vDeltaDT := make([][]float64, numVBins)
	vMAF := make([][]float64, numVBins)

	for _, f := range cfg.Files {
		if f.N == 0 {
			continue
		}
		times := f.Times
		if len(times) < f.N {
			times = make([]float64, f.N)
			for i := range times {
				times[i] = float64(i) * 0.1
			}
		}

		maf := firstSeries(f.Series, "MAF.m_AirInlet")
		rpm := firstSeries(f.Series, "ActualIn.n_Engine", "In.n_Engine")
		tInj := firstSeries(f.Series, "BFuelProt.t_InjActual")
		uBatt := firstSeries(f.Series, "ActualIn.U_Batt", "In.U_Battery")
		var lamExt []float64
		if cfg.WidebandSeries != "" {
			lamExt = f.Series[cfg.WidebandSeries]
		}
		if len(lamExt) < f.N {
			lamExt = firstSeries(f.Series, "Lambda.External", "DisplProt.LambdaScanner", "Lambda.ADScanner")
		}
		lamInt := firstSeries(f.Series, "Lambda.LambdaInt")
		tEng := firstSeries(f.Series, "ActualIn.T_Engine")
		tAir := firstSeries(f.Series, "ActualIn.T_AirInlet")
		press := firstSeries(f.Series, "ActualIn.p_AirInlet", "In.p_AirInlet", "ECMStat.p_Diff")
		fcut := firstSeries(f.Series, "FCut.CutStatus")
		lamStatus := firstSeries(f.Series, "Lambda.Status")

		if len(maf) < f.N || len(rpm) < f.N || len(tInj) < f.N || len(uBatt) < f.N {
			continue
		}

		var lamAligned []float64
		var lamValid []bool
		if len(lamExt) >= f.N {
			lamAligned, lamValid = AlignWidebandSeries(times, maf, rpm, lamExt, cfg.Settings)
		}

		fcutLockUntil := math.Inf(-1)
		windowSec := cfg.Settings.TransientWindowMS / 1000.0
		lbIdx := 0
		for i := 0; i < f.N; i++ {
			t := times[i]
			lbIdx = lookbackIndex(times, i, lbIdx, windowSec)
			inFCut := false
			if len(fcut) >= f.N && !math.IsNaN(fcut[i]) && fcut[i] != 0 {
				inFCut = true
			}
			if len(lamStatus) >= f.N && !math.IsNaN(lamStatus[i]) && lamStatus[i] == 10 {
				inFCut = true
			}
			if !math.IsNaN(tInj[i]) && tInj[i] <= 0 {
				inFCut = true
			}
			if inFCut {
				fcutLockUntil = t + cfg.Settings.FCutRecoveryLockoutSec
			}
			if inFCut || t <= fcutLockUntil {
				continue
			}

			// Require active closed-loop regulation (Lambda.Status == 0) when logged.
			if len(lamStatus) >= f.N && !math.IsNaN(lamStatus[i]) && int(math.Round(lamStatus[i])) != 0 {
				continue
			}

			// Temperature gates
			if len(tEng) >= f.N && !math.IsNaN(tEng[i]) && tEng[i] < cfg.Settings.MinTEngine {
				continue
			}
			if cfg.Settings.EnableMaxTAirInletCL && len(tAir) >= f.N && !math.IsNaN(tAir[i]) && tAir[i] > cfg.Settings.MaxTAirInletCL {
				continue
			}

			// Steady |dP/dt| over configurable lookback window (using MaxDPdtCL)
			if i > 0 && len(press) >= f.N && !math.IsNaN(press[i]) && !math.IsNaN(press[lbIdx]) {
				dt := t - times[lbIdx]
				maxDP := cfg.Settings.MaxDPdtCL
				if maxDP <= 0 {
					maxDP = 0.35
				}
				if dt > 0 && math.Abs(press[i]-press[lbIdx])/dt > maxDP {
					continue
				}
			}

			mVal, rVal, pwVal, vRaw := maf[i], rpm[i], tInj[i], uBatt[i]
			if math.IsNaN(mVal) || math.IsNaN(rVal) || math.IsNaN(pwVal) || math.IsNaN(vRaw) || pwVal <= 0 {
				continue
			}
			volts := NormalizeBatteryVoltage(vRaw)
			dtV := cfg.Model.DeadTime(volts)

			// Step A: steady closed-loop airmass 115-580 mg/c and Lambda.External in 0.92-1.08
			if len(lamAligned) >= f.N && lamValid[i] && mVal >= minMAF && mVal <= maxMAF {
				lam := lamAligned[i]
				if lam >= 0.92 && lam <= 1.08 {
					bf := cfg.Model.BlendedBFuel(mVal, rVal)
					x := (mVal * bf / afrStoich) * 1000.0
					y := dtRef + (pwVal-dtV)*lam
					bIdx := int((mVal - minMAF) / binWidth)
					if bIdx >= numBins {
						bIdx = numBins - 1
					}
					if bIdx >= 0 && bIdx < numBins {
						binXs[bIdx] = append(binXs[bIdx], x)
						binYs[bIdx] = append(binYs[bIdx], y)
						res.ValidRowsStepA++
					}
				}
			}

			// Step B: steady mid-load 120-260 mg/c, U_Batt in 12.8-14.4 V
			if len(lamInt) >= f.N && !math.IsNaN(lamInt[i]) && mVal >= 120.0 && mVal <= 260.0 && volts >= vMin && volts < vMax {
				if len(lamAligned) < f.N || !lamValid[i] || (lamAligned[i] >= 0.92 && lamAligned[i] <= 1.08) {
					vi := int((volts - vMin) / vStep)
					if vi >= 0 && vi < numVBins {
						vLamInt[vi] = append(vLamInt[vi], lamInt[i])
						vMAF[vi] = append(vMAF[vi], mVal)
						// Suggested dead-time delta in us from closed-loop trim %
						pwEff := math.Max(pwVal-dtV, 0)
						vDeltaDT[vi] = append(vDeltaDT[vi], pwEff*(lamInt[i]/100.0))
						res.ValidRowsStepB++
					}
				}
			}
		}
	}

	// Build Step A bin medians and run sqrt(n)-weighted regression Y = m*X + b
	// so multi-load bins stay balanced without letting small high-leverage tail
	// bins hijack the slope and dead-time intercept.
	var regX, regY, regW []float64
	res.BinsStepA = make([]InjectorBinStat, 0, numBins)
	for b := 0; b < numBins; b++ {
		st := InjectorBinStat{
			LowMAF:  minMAF + float64(b)*binWidth,
			HighMAF: minMAF + float64(b+1)*binWidth,
			Count:   len(binXs[b]),
		}
		if st.Count >= minPerBin {
			st.MedianX = medianFloat64(binXs[b])
			st.MedianY = medianFloat64(binYs[b])
			regX = append(regX, st.MedianX)
			regY = append(regY, st.MedianY)
			regW = append(regW, math.Sqrt(float64(st.Count)))
		}
		res.BinsStepA = append(res.BinsStepA, st)
	}

	if len(regX) >= 2 {
		m, b, ok := weightedLinearRegression(regX, regY, regW)
		if ok && m > 0 {
			res.SuggestedIC = 60.0 / m
			res.SuggestedDT = b
			res.DeltaDT = b - dtRef
			res.RegressionOK = true
			res.RegressionNote = fmt.Sprintf("Weighted fit across %d valid bins (%d rows)", len(regX), res.ValidRowsStepA)

			// Compute per-bin residual % before vs after and weighted RMS diagnostics
			curSlope := 60.0 / cfg.Model.InjectorConst
			var sumW, sumSqBef, sumSqAft float64
			var lowW, lowSqBef, lowSqAft float64
			validSeen := 0
			for i := range res.BinsStepA {
				st := &res.BinsStepA[i]
				if st.Count < minPerBin || st.MedianY == 0 {
					continue
				}
				predBefore := dtRef + curSlope*st.MedianX
				predAfter := b + m*st.MedianX
				st.ResidualBeforePc = ((st.MedianY - predBefore) / st.MedianY) * 100.0
				st.ResidualAfterPc = ((st.MedianY - predAfter) / st.MedianY) * 100.0
				w := math.Sqrt(float64(st.Count))
				sumW += w
				sumSqBef += w * st.ResidualBeforePc * st.ResidualBeforePc
				sumSqAft += w * st.ResidualAfterPc * st.ResidualAfterPc
				if validSeen < 2 {
					lowW += w
					lowSqBef += w * st.ResidualBeforePc * st.ResidualBeforePc
					lowSqAft += w * st.ResidualAfterPc * st.ResidualAfterPc
				}
				validSeen++
			}
			if sumW > 0 {
				res.RMSBeforePct = math.Sqrt(sumSqBef / sumW)
				res.RMSAfterPct = math.Sqrt(sumSqAft / sumW)
			}
			if lowW > 0 {
				res.LowPWBeforePct = math.Sqrt(lowSqBef / lowW)
				res.LowPWAfterPct = math.Sqrt(lowSqAft / lowW)
			}

			// Guardrails: only recommend applying when current injector calibration
			// actually has a meaningful systematic error (>= 2% weighted RMS) AND
			// the new fit clearly reduces error without worsening low-PW bins.
			switch {
			case res.RMSBeforePct < 2.0:
				res.ApplyRecommended = false
				res.Warning = fmt.Sprintf("Current IC & BattCorrTab are already within ±2%% (weighted RMS %.2f%%) — keep current injector data and tune BFuelCal.Map instead", res.RMSBeforePct)
			case res.LowPWAfterPct > res.LowPWBeforePct+0.35 && res.LowPWAfterPct > 1.0:
				res.ApplyRecommended = false
				res.Warning = fmt.Sprintf("Fit worsened low-PW bins (%.2f%% -> %.2f%% RMS) — do not apply; tune BFuelCal.Map instead", res.LowPWBeforePct, res.LowPWAfterPct)
			case res.RMSAfterPct >= res.RMSBeforePct*0.85:
				res.ApplyRecommended = false
				res.Warning = fmt.Sprintf("Fit did not meaningfully improve residuals (RMS %.2f%% -> %.2f%%) — error is likely BFuelCal.Map/MAF nonlinearity rather than IC/DT", res.RMSBeforePct, res.RMSAfterPct)
			default:
				res.ApplyRecommended = true
			}
		} else {
			res.RegressionNote = "Regression failed (non-positive slope)"
		}
	} else {
		res.RegressionNote = fmt.Sprintf("Need at least 2 bins with >= %d rows each (found %d)", minPerBin, len(regX))
	}

	// Build Step B voltage bins
	res.VoltageBins = make([]VoltageBinStat, 0, numVBins)
	var vBinCenters, vBinDeltas, vBinWeights []float64
	vObsMin := math.Inf(1)
	vObsMax := math.Inf(-1)
	mafMin := math.Inf(1)
	mafMax := math.Inf(-1)
	for vi := 0; vi < numVBins; vi++ {
		lo := vMin + float64(vi)*vStep
		hi := lo + vStep
		center := (lo + hi) / 2.0
		st := VoltageBinStat{
			LowV:    math.Round(lo*10) / 10,
			HighV:   math.Round(hi*10) / 10,
			CenterV: math.Round(center*100) / 100,
			Count:   len(vLamInt[vi]),
		}
		if st.Count > 0 {
			st.MedianMAF = medianFloat64(vMAF[vi])
			st.MedianLambdaInt = medianFloat64(vLamInt[vi])
			st.SuggestedDeltaDT = medianFloat64(vDeltaDT[vi])
			if st.Count >= minPerBin {
				vBinCenters = append(vBinCenters, st.CenterV)
				vBinDeltas = append(vBinDeltas, st.SuggestedDeltaDT)
				vBinWeights = append(vBinWeights, math.Sqrt(float64(st.Count)))
				if st.LowV < vObsMin {
					vObsMin = st.LowV
				}
				if st.HighV > vObsMax {
					vObsMax = st.HighV
				}
				if st.MedianMAF < mafMin {
					mafMin = st.MedianMAF
				}
				if st.MedianMAF > mafMax {
					mafMax = st.MedianMAF
				}
			}
		}
		res.VoltageBins = append(res.VoltageBins, st)
	}

	// Evaluate Step B voltage slope with strict confounding and range guards:
	// - Require >= 2 valid bins spanning >= 0.6 V.
	// - Reject if median MAF shifts > 25 mg/c across voltage bins (idle-load confounding).
	// - Never extrapolate linear slope outside the observed voltage band [vObsMin-0.2, vObsMax+0.2].
	var vSlope float64
	switch {
	case len(vBinCenters) < 2:
		res.VoltageSlopeNote = fmt.Sprintf("Voltage slope not applied (need >= 2 bins with >= %d rows)", minPerBin)
	case (vObsMax - vObsMin) < 0.6-1e-9:
		res.VoltageSlopeNote = fmt.Sprintf("Voltage slope not applied (observed span %.1f–%.1f V < 0.6 V)", vObsMin, vObsMax)
	case (mafMax - mafMin) > 25.0:
		res.VoltageSlopeNote = fmt.Sprintf("Voltage slope skipped: median MAF shifted %.0f mg/c (%.0f–%.0f mg/c) across voltage bins — hold constant load/RPM while toggling electrical loads to measure dead-time slope",
			mafMax-mafMin, mafMin, mafMax)
	default:
		if slope, _, ok := weightedLinearRegression(vBinCenters, vBinDeltas, vBinWeights); ok {
			vSlope = slope
			res.VoltageSlopeUsPerV = slope
			res.VoltageSlopeUsed = true
			res.VoltageSlopeNote = fmt.Sprintf("Applied weighted voltage slope (%+.1f us/V) strictly inside observed %.1f–%.1f V band (cranking voltages untouched)",
				slope, vObsMin, vObsMax)
		} else {
			res.VoltageSlopeNote = "Voltage slope regression unavailable"
		}
	}

	// Build UpdatedBattCorrTab by shifting by Step A DeltaDT and applying the
	// validated Step B voltage slope ONLY inside the observed U_Batt window
	// (never extrapolating linearly down to low cranking voltages).
	res.UpdatedBattCorrTab = make([]float64, len(cfg.Model.BattCorrTab))
	for i, cur := range cfg.Model.BattCorrTab {
		adj := cur
		if res.RegressionOK {
			adj += res.DeltaDT
		}
		if res.VoltageSlopeUsed && i < len(cfg.Model.BattCorrSP) {
			spV := cfg.Model.BattCorrSP[i]
			if spV >= vObsMin-0.2 && spV <= vObsMax+0.2 {
				adj += vSlope * (spV - vRef)
			}
		}
		if adj < 0 {
			adj = 0
		}
		res.UpdatedBattCorrTab[i] = math.Round(adj)
	}

	return res
}

// weightedLinearRegression fits y = m*x + b via weighted least squares.
func weightedLinearRegression(xs, ys, ws []float64) (m, b float64, ok bool) {
	n := len(xs)
	if n < 2 || len(ys) != n || len(ws) != n {
		return 0, 0, false
	}
	var sumW, sumWX, sumWY, sumWXX, sumWXY float64
	for i := 0; i < n; i++ {
		w := ws[i]
		if w <= 0 {
			continue
		}
		sumW += w
		sumWX += w * xs[i]
		sumWY += w * ys[i]
		sumWXX += w * xs[i] * xs[i]
		sumWXY += w * xs[i] * ys[i]
	}
	if sumW <= 0 {
		return 0, 0, false
	}
	denom := sumW*sumWXX - sumWX*sumWX
	if math.Abs(denom) < 1e-12 {
		return 0, 0, false
	}
	m = (sumW*sumWXY - sumWX*sumWY) / denom
	b = (sumWY - m*sumWX) / sumW
	return m, b, true
}

// SerializeTxlogger1DString formats a 1D table into txlogger's native
// "20:0:v0:~1:0:v1:~..." clipboard string format.
func SerializeTxlogger1DString(vals []float64) string {
	return SerializeT7FuelString(vals, len(vals), 1)
}

// ParseTxloggerMapString parses either txlogger's "x:y:val:~" format or a
// plain comma/whitespace-separated list of numbers into a flat float64 slice.
func ParseTxloggerMapString(s string) ([]float64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, fmt.Errorf("empty map string")
	}
	if strings.Contains(s, "~") && strings.Contains(s, ":") {
		parts := strings.Split(s, "~")
		var out []float64
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			fields := strings.Split(p, ":")
			if len(fields) < 3 {
				continue
			}
			v, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(fields[2]), ",", "."), 64)
			if err != nil {
				return nil, fmt.Errorf("invalid value %q in map string", fields[2])
			}
			out = append(out, v)
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("no values parsed from map string")
		}
		return out, nil
	}
	// Fallback: comma/semicolon/whitespace separated numbers
	repl := strings.NewReplacer(",", " ", ";", " ", "\t", " ", "\n", " ", "\r", " ")
	tokens := strings.Fields(repl.Replace(s))
	out := make([]float64, 0, len(tokens))
	for _, tok := range tokens {
		v, err := strconv.ParseFloat(tok, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid number %q", tok)
		}
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no values parsed")
	}
	return out, nil
}

// InjectorAnalyzerWidget is the UI tab for Step A (IC & DT regression) and
// Step B (BattCorrTab voltage-slope check).
type InjectorAnalyzerWidget struct {
	widget.BaseWidget

	mb          *MatrixBuilder
	updater     FuelUpdater
	getLogs     func() []LogFileData
	getWideband func() string
	getEthanol  func() float64
	getSetting  func() TuningSettings

	icEntry       *widget.Entry
	vRefEntry     *widget.Entry
	battSPEntry   *widget.Entry
	battTabEntry  *widget.Entry
	summaryLabel  *widget.Label
	stepAText     *widget.Label
	stepBText     *widget.Label
	statusLabel   *widget.Label
	lastResult    InjectorAnalysisResult
	lastBattSP    []float64
	lastBattTab   []float64
	content       fyne.CanvasObject
}

// NewInjectorAnalyzerWidget builds the Analyze Injectors tab widget.
func NewInjectorAnalyzerWidget(
	mb *MatrixBuilder,
	updater FuelUpdater,
	getEthanol func() float64,
	getSetting func() TuningSettings,
) *InjectorAnalyzerWidget {
	w := &InjectorAnalyzerWidget{
		mb:         mb,
		updater:    updater,
		getEthanol: getEthanol,
		getSetting: getSetting,
	}
	w.ExtendBaseWidget(w)
	w.buildUI()
	w.LoadFromBin()
	w.Recalculate()
	return w
}

// SetLogProvider configures a log source function used instead of MatrixBuilder.
func (w *InjectorAnalyzerWidget) SetLogProvider(fn func() []LogFileData) {
	w.getLogs = fn
}

// SetWidebandProvider configures the preferred wideband column name.
func (w *InjectorAnalyzerWidget) SetWidebandProvider(fn func() string) {
	w.getWideband = fn
}

func (w *InjectorAnalyzerWidget) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(w.content)
}

func (w *InjectorAnalyzerWidget) buildUI() {
	w.icEntry = widget.NewEntry()
	w.icEntry.SetText("261")
	w.vRefEntry = widget.NewEntry()
	w.vRefEntry.SetText("13.6")

	w.battSPEntry = widget.NewEntry()
	w.battSPEntry.SetText(formatFloatSlice(DefaultBattCorrSP, 1))
	w.battTabEntry = widget.NewEntry()
	w.battTabEntry.SetText(formatFloatSlice(DefaultBattCorrTab, 0))

	loadBinBtn := widget.NewButtonWithIcon("Reload from Bin", theme.ViewRefreshIcon(), func() {
		w.LoadFromBin()
		w.Recalculate()
	})
	analyzeBtn := widget.NewButtonWithIcon("Run Analysis", theme.MediaPlayIcon(), func() {
		w.Recalculate()
	})
	analyzeBtn.Importance = widget.HighImportance

	copyBattBtn := widget.NewButtonWithIcon("Copy Updated BattCorrTab (txlogger string)", theme.ContentCopyIcon(), func() {
		if len(w.lastResult.UpdatedBattCorrTab) == 0 {
			w.statusLabel.SetText("Run analysis first to generate Updated BattCorrTab")
			return
		}
		str := SerializeTxlogger1DString(w.lastResult.UpdatedBattCorrTab)
		if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
			app.Clipboard().SetContent(str)
			w.statusLabel.SetText("Copied updated BattCorrTab (txlogger string) to clipboard")
		} else {
			w.statusLabel.SetText("Clipboard unavailable")
		}
	})

	applyBinBtn := widget.NewButtonWithIcon("Apply to Loaded Bin", theme.DocumentSaveIcon(), func() {
		w.applyToBin()
	})
	applyBinBtn.Importance = widget.HighImportance

	w.summaryLabel = widget.NewLabelWithStyle("Load logs and click Run Analysis", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	w.summaryLabel.Wrapping = fyne.TextWrapWord

	w.stepAText = widget.NewLabel("")
	w.stepAText.TextStyle = fyne.TextStyle{Monospace: true}
	w.stepBText = widget.NewLabel("")
	w.stepBText.TextStyle = fyne.TextStyle{Monospace: true}
	w.statusLabel = widget.NewLabel("")

	inputsForm := container.NewVBox(
		container.NewGridWithColumns(4,
			container.NewBorder(nil, nil, widget.NewLabel("InjectorConst (g/min):"), nil, w.icEntry),
			container.NewBorder(nil, nil, widget.NewLabel("V_ref (V):"), nil, w.vRefEntry),
			loadBinBtn,
			analyzeBtn,
		),
		container.NewBorder(nil, nil, widget.NewLabel("BattCorrSP (V or txlogger str):"), nil, w.battSPEntry),
		container.NewBorder(nil, nil, widget.NewLabel("BattCorrTab (us or txlogger str):"), nil, w.battTabEntry),
		widget.NewSeparator(),
		w.summaryLabel,
	)

	resultsArea := container.NewVScroll(container.NewVBox(
		widget.NewLabelWithStyle("Step A — Bin-Balanced Linear Regression (InjectorConst & DT @ V_ref)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		w.stepAText,
		widget.NewSeparator(),
		widget.NewLabelWithStyle("Step B — Voltage-Slope Check (BattCorrTab Ramp, 120–260 mg/c)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		w.stepBText,
	))

	bottomBar := container.NewBorder(nil, nil,
		w.statusLabel,
		container.NewHBox(copyBattBtn, applyBinBtn),
	)

	w.content = container.NewBorder(inputsForm, bottomBar, nil, nil, resultsArea)
}

// LoadFromBin auto-loads InjCorrCal.InjectorConst, BattCorrSP, and BattCorrTab
// from the loaded binary when available.
func (w *InjectorAnalyzerWidget) LoadFromBin() {
	acc, ok := w.updater.(SymbolAccessor)
	if !ok || acc == nil {
		return
	}
	if vals, err := acc.GetSymbolFloat64s("InjCorrCal.InjectorConst"); err == nil && len(vals) > 0 && vals[0] > 0 {
		w.icEntry.SetText(strconv.FormatFloat(vals[0], 'f', 0, 64))
	}
	if vals, err := acc.GetSymbolFloat64s("InjCorrCal.BattCorrSP"); err == nil && len(vals) > 0 {
		w.battSPEntry.SetText(formatFloatSlice(vals, 1))
	}
	if vals, err := acc.GetSymbolFloat64s("InjCorrCal.BattCorrTab"); err == nil && len(vals) > 0 {
		w.battTabEntry.SetText(formatFloatSlice(vals, 0))
	}
}

// Recalculate runs Step A and Step B using current inputs, settings, and loaded logs.
func (w *InjectorAnalyzerWidget) Recalculate() {
	ic, err := strconv.ParseFloat(strings.TrimSpace(w.icEntry.Text), 64)
	if err != nil || ic <= 0 {
		w.summaryLabel.SetText("Invalid InjectorConst value")
		return
	}
	vRef, err := strconv.ParseFloat(strings.TrimSpace(w.vRefEntry.Text), 64)
	if err != nil || vRef <= 0 {
		vRef = 13.6
	}
	sp, err := ParseTxloggerMapString(w.battSPEntry.Text)
	if err != nil {
		w.summaryLabel.SetText("Invalid BattCorrSP: " + err.Error())
		return
	}
	tab, err := ParseTxloggerMapString(w.battTabEntry.Text)
	if err != nil {
		w.summaryLabel.SetText("Invalid BattCorrTab: " + err.Error())
		return
	}
	if len(sp) != len(tab) {
		w.summaryLabel.SetText(fmt.Sprintf("BattCorrSP length (%d) != BattCorrTab length (%d)", len(sp), len(tab)))
		return
	}
	w.lastBattSP = sp
	w.lastBattTab = tab

	var xData, yData, bfMap, e85Map []float64
	if w.updater != nil {
		if x, y, z, err := w.updater.GetFuelMap("BFuelCal.Map"); err == nil && len(z) == len(x)*len(y) {
			xData, yData, bfMap = x, y, z
		}
		if _, _, ez, err := w.updater.GetFuelMap("BFuelCal.StartMap"); err == nil && len(ez) == len(xData)*len(yData) {
			e85Map = ez
		}
	}
	if len(bfMap) == 0 {
		xData, yData = DefaultAirXSP, DefaultRpmYSP
		bfMap = make([]float64, len(xData)*len(yData))
		for i := range bfMap {
			bfMap[i] = 1.0
		}
	}

	eth := 0.0
	if w.getEthanol != nil {
		eth = w.getEthanol()
	}
	settings := DefaultTuningSettings()
	if w.getSetting != nil {
		settings = w.getSetting()
	}

	var files []LogFileData
	if w.getLogs != nil {
		files = w.getLogs()
	} else if w.mb != nil {
		files = w.mb.LogFiles()
	}
	wbSeries := ""
	if w.getWideband != nil {
		wbSeries = w.getWideband()
	}

	afrE00, afrE85 := loadE85AFRCalibration(w.updater)
	ethMinFuel, ethMaxFuel := LoadE85FuelBlendCalibration(w.updater)
	res := AnalyzeInjectors(InjectorAnalysisConfig{
		Files:          files,
		WidebandSeries: wbSeries,
		Model: InjectorModel{
			InjectorConst: ic,
			BattCorrSP:    sp,
			BattCorrTab:   tab,
			AirXSP:        xData,
			RpmYSP:        yData,
			BFuelMap:      bfMap,
			E85FuelMap:    e85Map,
			EthanolPct:    eth,
			EthActMinFuel: ethMinFuel,
			EthActMaxFuel: ethMaxFuel,
			AFRE00:        afrE00,
			AFRE85:        afrE85,
		},
		Settings:  settings,
		VRef:      vRef,
		NumBins:   9,
		MinPerBin: 15,
	})
	w.lastResult = res

	if res.RegressionOK {
		summary := fmt.Sprintf(
			"InjectorConst: %.1f -> %.1f g/min | DT @ %.1fV: %.0f -> %.0f us (Delta DT: %+.0f us) | RMS: %.2f%% -> %.2f%% (Low-PW: %.2f%% -> %.2f%%) | %s",
			res.CurrentIC, res.SuggestedIC, vRef, res.CurrentDTAtVRef, res.SuggestedDT, res.DeltaDT,
			res.RMSBeforePct, res.RMSAfterPct, res.LowPWBeforePct, res.LowPWAfterPct, res.RegressionNote,
		)
		if res.Warning != "" {
			summary += "\n⚠ " + res.Warning
		}
		w.summaryLabel.SetText(summary)
	} else {
		w.summaryLabel.SetText(fmt.Sprintf(
			"Current IC: %.1f g/min | DT @ %.1fV: %.0f us | %s",
			res.CurrentIC, vRef, res.CurrentDTAtVRef, res.RegressionNote,
		))
	}

	var sbA strings.Builder
	sbA.WriteString(fmt.Sprintf("%-15s %6s %10s %10s %12s %12s\n", "MAF Bin (mg/c)", "n", "Med X(ug)", "Med Y(us)", "Resid Before", "Resid After"))
	for _, b := range res.BinsStepA {
		if b.Count == 0 {
			sbA.WriteString(fmt.Sprintf("%5.0f - %-7.0f %6d %10s %10s %12s %12s\n", b.LowMAF, b.HighMAF, 0, "-", "-", "-", "-"))
			continue
		}
		sbA.WriteString(fmt.Sprintf("%5.0f - %-7.0f %6d %10.0f %10.0f %+11.2f%% %+11.2f%%\n",
			b.LowMAF, b.HighMAF, b.Count, b.MedianX, b.MedianY, b.ResidualBeforePc, b.ResidualAfterPc))
	}
	w.stepAText.SetText(sbA.String())

	var sbB strings.Builder
	sbB.WriteString(fmt.Sprintf("%-13s %6s %10s %16s %18s\n", "U_Batt (V)", "n", "Med MAF", "Med LambdaInt %", "Suggested dDT (us)"))
	for _, vb := range res.VoltageBins {
		if vb.Count == 0 {
			sbB.WriteString(fmt.Sprintf("%4.1f - %-6.1f %6d %10s %16s %18s\n", vb.LowV, vb.HighV, 0, "-", "-", "-"))
			continue
		}
		sbB.WriteString(fmt.Sprintf("%4.1f - %-6.1f %6d %10.0f %+15.2f%% %+17.1f\n",
			vb.LowV, vb.HighV, vb.Count, vb.MedianMAF, vb.MedianLambdaInt, vb.SuggestedDeltaDT))
	}
	if res.VoltageSlopeNote != "" {
		sbB.WriteString("\n")
		sbB.WriteString(res.VoltageSlopeNote)
	}
	if len(res.UpdatedBattCorrTab) > 0 {
		sbB.WriteString("\nUpdated BattCorrTab (us): ")
		sbB.WriteString(formatFloatSlice(res.UpdatedBattCorrTab, 0))
	}
	w.stepBText.SetText(sbB.String())
}

func (w *InjectorAnalyzerWidget) applyToBin() {
	acc, ok := w.updater.(SymbolAccessor)
	if !ok || acc == nil {
		w.statusLabel.SetText("No active ECU binary loaded")
		return
	}
	if !w.lastResult.RegressionOK {
		w.statusLabel.SetText("Cannot apply: regression did not produce a valid fit")
		return
	}
	doApply := func() {
		newIC := math.Round(w.lastResult.SuggestedIC)
		if err := acc.UpdateSymbolFloat64s("InjCorrCal.InjectorConst", []float64{newIC}); err != nil {
			w.statusLabel.SetText("Error updating InjectorConst: " + err.Error())
			return
		}
		if len(w.lastResult.UpdatedBattCorrTab) > 0 {
			if err := acc.UpdateSymbolFloat64s("InjCorrCal.BattCorrTab", w.lastResult.UpdatedBattCorrTab); err != nil {
				w.statusLabel.SetText("Error updating BattCorrTab: " + err.Error())
				return
			}
		}
		w.icEntry.SetText(strconv.FormatFloat(newIC, 'f', 0, 64))
		w.battTabEntry.SetText(formatFloatSlice(w.lastResult.UpdatedBattCorrTab, 0))
		w.statusLabel.SetText(fmt.Sprintf("Applied InjectorConst=%.0f and updated BattCorrTab to loaded binary", newIC))
	}

	if !w.lastResult.ApplyRecommended && w.lastResult.Warning != "" {
		if app := fyne.CurrentApp(); app != nil && app.Driver() != nil {
			if wins := app.Driver().AllWindows(); len(wins) > 0 {
				dialog.ShowConfirm(
					"Apply Not Recommended",
					w.lastResult.Warning+"\n\nApply these InjectorConst / BattCorrTab changes anyway?",
					func(yes bool) {
						if yes {
							doApply()
						}
					},
					wins[0],
				)
				return
			}
		}
	}
	doApply()
}

func formatFloatSlice(vals []float64, prec int) string {
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = strconv.FormatFloat(v, 'f', prec, 64)
	}
	return strings.Join(parts, ", ")
}
