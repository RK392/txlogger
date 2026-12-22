package redundantair

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/tuningpack"
)

func makeSyntheticMap(scale float64) *MapData {
	xAxis := []float64{1000, 2000, 3000, 4000}
	yAxis := []float64{0.4, 0.8, 1.2, 1.6}
	vals := make([]float64, len(xAxis)*len(yAxis))
	for r, p := range yAxis {
		for c, rpm := range xAxis {
			// Smooth physically plausible VE surface (mg/c increases with pressure)
			ve := 1.0 + 0.04*math.Sin((rpm-1000)/1500.0)
			vals[r*len(xAxis)+c] = math.Round(p * 500.0 * ve * scale)
		}
	}
	return &MapData{
		BinFilename:     "synthetic.bin",
		BinSHA256:       "deadbeef0123456789abcdef",
		XAxis:           xAxis,
		YAxis:           yAxis,
		Values:          vals,
		TEngineSP:       append([]float64(nil), DefaultTEngineSP...),
		ConstTEngineTab: append([]float64(nil), DefaultConstTEngTab...),
		TAirInlSP:       append([]float64(nil), DefaultTAirInlSP...),
		ConstTAirInlTab: append([]float64(nil), DefaultConstTAirInTab...),
	}
}

func makeSteadyLog(name string, trueMap *MapData, points [][2]float64, repeats int, directLP bool, tEng, tAir float64) LogFile {
	n := len(points) * repeats
	times := make([]float64, n)
	rpm := make([]float64, n)
	maf := make([]float64, n)
	pBar := make([]float64, n)
	lpMbar := make([]float64, n)
	te := make([]float64, n)
	ta := make([]float64, n)
	pedal := make([]float64, n)
	fcut := make([]float64, n)
	trans := make([]float64, n)
	bypass := make([]float64, n)
	purge := make([]float64, n)
	fltQ := make([]float64, n)
	fltP := make([]float64, n)

	idx := 0
	t := 0.0
	for _, pt := range points {
		// Jump timestamp between distinct steady points so derivatives across points
		// aren't artificially large while each plateau settles cleanly.
		t += 1.0
		for k := 0; k < repeats; k++ {
			times[idx] = t
			t += 0.05
			rpm[idx] = pt[0]
			loadBar := pt[1]
			cEng := Lookup1D(trueMap.TEngineSP, trueMap.ConstTEngineTab, tEng)
			cAir := Lookup1D(trueMap.TAirInlSP, trueMap.ConstTAirInlTab, tAir)
			// Invert LoadPointer = p_bar * cEng * cAir / 10000 to synthesize raw p_AirInlet
			pBar[idx] = loadBar / (cEng * cAir / 10000.0)
			lpMbar[idx] = loadBar * 1000.0 // raw mbar matching MAFProt.LoadPointer (CF=1)
			maf[idx] = Lookup2D(trueMap.XAxis, trueMap.YAxis, trueMap.Values, pt[0], loadBar)
			te[idx] = tEng
			ta[idx] = tAir
			pedal[idx] = 35.0
			bypass[idx] = 1.0
			idx++
		}
	}

	series := map[string][]float64{
		"ActualIn.n_Engine":   rpm,
		"MAF.m_AirInlet":      maf,
		"ActualIn.p_AirInlet": pBar,
		"ActualIn.T_Engine":   te,
		"ActualIn.T_AirInlet": ta,
		"Out.X_AccPedal":      pedal,
		"FCut.CutStatus":      fcut,
		"Trans.ST_Active":     trans,
		"Out.CMD_Bypass":      bypass,
		"Purge.m_AirPrg":      purge,
		"Fault.Q_AirInlet":    fltQ,
		"Fault.p_AirInlet":    fltP,
	}
	if directLP {
		series["MAFProt.LoadPointer"] = lpMbar
	}
	return LogFile{Name: name, Times: times, Series: series, N: n}
}

func TestCalibrateRecoversTrueSurfaceDirectAndReconstructed(t *testing.T) {
	trueMap := makeSyntheticMap(1.00)
	// Start with a map uniformly 10% low
	curMap := makeSyntheticMap(0.90)

	// Off-center sub-cell coordinates to verify interpolated ratio eliminates slope bias!
	points := [][2]float64{
		{1100, 0.44}, {2100, 0.76}, {3050, 1.15}, {3950, 1.56},
		{2000, 1.24}, {3000, 0.82},
	}

	// Test both direct MAFProt.LoadPointer (mbar) and fallback reconstruction at cold IAT (10°C -> ConstT_AirInlet ~107!)
	for _, tc := range []struct {
		name     string
		directLP bool
		tAir     float64
	}{
		{"DirectLoadPointer", true, 10.0},
		{"ReconstructedColdIAT", false, 10.0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logf := makeSteadyLog("run.csv", trueMap, points, 25, tc.directLP, 90.0, tc.tAir)
			cfg := DefaultSettings()
			cfg.Smoothing = 1.0 // full single-pass recovery check
			cfg.MinSamplesPerCell = 15
			cfg.MaxStepPct = 20.0

			res, err := Calibrate(curMap, []LogFile{logf}, cfg)
			if err != nil {
				t.Fatalf("Calibrate: %v", err)
			}
			if res.UpdatedCells != len(points) {
				t.Fatalf("UpdatedCells = %d, want %d (rej=%+v)", res.UpdatedCells, len(points), res.Rejections)
			}
			if tc.directLP && res.UsedDirectLoadPtr != 1 {
				t.Errorf("expected UsedDirectLoadPtr=1, got %d", res.UsedDirectLoadPtr)
			}
			if !tc.directLP && res.UsedReconstructedLP != 1 {
				t.Errorf("expected UsedReconstructedLP=1, got %d", res.UsedReconstructedLP)
			}
			if res.AfterMetrics.MedianAbsMgC >= res.BeforeMetrics.MedianAbsMgC*0.2 {
				t.Errorf("expected large error reduction: before=%.2f after=%.2f",
					res.BeforeMetrics.MedianAbsMgC, res.AfterMetrics.MedianAbsMgC)
			}
			// Every updated cell should be within ±2 mg/c of the true surface
			for i, cd := range res.Cells {
				if !cd.Updated {
					continue
				}
				diff := math.Abs(res.NewValues[i] - trueMap.Values[i])
				if diff > 2.0 {
					t.Errorf("cell [%d,%d] got %.0f, want %.0f (diff=%.1f)", cd.Row, cd.Col, res.NewValues[i], trueMap.Values[i], diff)
				}
			}
		})
	}
}

func TestGatesAndLockouts(t *testing.T) {
	trueMap := makeSyntheticMap(1.00)
	curMap := makeSyntheticMap(0.90)

	// Build a single 100-row log at (2000 RPM, 0.80 bar) with deliberate dirty segments
	n := 100
	times := make([]float64, n)
	rpm := make([]float64, n)
	lp := make([]float64, n)
	pBar := make([]float64, n)
	maf := make([]float64, n)
	te := make([]float64, n)
	ta := make([]float64, n)
	pedal := make([]float64, n)
	fcut := make([]float64, n)
	trans := make([]float64, n)
	bypass := make([]float64, n)
	purge := make([]float64, n)
	fltQ := make([]float64, n)

	trueVal := Lookup2D(trueMap.XAxis, trueMap.YAxis, trueMap.Values, 2000, 0.80)
	for i := 0; i < n; i++ {
		times[i] = float64(i) * 0.1 // 10 Hz
		rpm[i] = 2000
		lp[i] = 800
		pBar[i] = 0.80
		maf[i] = trueVal
		te[i] = 90
		ta[i] = 25
		pedal[i] = 30
		bypass[i] = 1
	}

	// 1. Sensor fault (rows 0..4) with poisoned MAF
	for i := 0; i < 5; i++ {
		fltQ[i] = 1
		maf[i] = 999
	}
	// 2. Cold coolant (rows 5..9)
	for i := 5; i < 10; i++ {
		te[i] = 60
		maf[i] = 999
	}
	// 3. FCut at row 10 + 1.0s recovery lockout (rows 10..20)
	fcut[10] = 5
	for i := 10; i <= 20; i++ {
		maf[i] = 999
	}
	// 4. Trans.ST_Active at row 25 + 0.5s lockout (rows 25..30)
	trans[25] = 1
	for i := 25; i <= 30; i++ {
		maf[i] = 999
	}
	// 5. Out.CMD_Bypass toggle at row 35 + 0.5s settle lockout (rows 35..40)
	for i := 35; i < n; i++ {
		bypass[i] = 0
	}
	for i := 35; i <= 40; i++ {
		maf[i] = 999
	}
	// 6. Active EVAP purge (rows 45..50)
	for i := 45; i <= 50; i++ {
		purge[i] = 12.0
		maf[i] = trueVal - 12.0
	}
	// 7. Pressure derivative spike (row 55)
	pBar[55] = 1.20
	maf[55] = 999
	// 8. Axis-clamped high boost rows (rows 60..64: LoadPointer = 1.95 bar > max 1.60 bar)
	for i := 60; i <= 64; i++ {
		lp[i] = 1950
		pBar[i] = 1.95
		maf[i] = 1100
	}

	logf := LogFile{
		Name:  "dirty.csv",
		Times: times,
		Series: map[string][]float64{
			"ActualIn.n_Engine":   rpm,
			"MAFProt.LoadPointer": lp,
			"ActualIn.p_AirInlet": pBar,
			"MAF.m_AirInlet":      maf,
			"ActualIn.T_Engine":   te,
			"ActualIn.T_AirInlet": ta,
			"Out.X_AccPedal":      pedal,
			"FCut.CutStatus":      fcut,
			"Trans.ST_Active":     trans,
			"Out.CMD_Bypass":      bypass,
			"Purge.m_AirPrg":      purge,
			"Fault.Q_AirInlet":    fltQ,
		},
		N: n,
	}

	cfg := DefaultSettings()
	cfg.Smoothing = 1.0
	cfg.MinSamplesPerCell = 10
	cfg.MaxStepPct = 20.0

	res, err := Calibrate(curMap, []LogFile{logf}, cfg)
	if err != nil {
		t.Fatalf("Calibrate: %v", err)
	}

	if res.Rejections.SensorFault != 5 {
		t.Errorf("SensorFault = %d, want 5", res.Rejections.SensorFault)
	}
	if res.Rejections.TempRejected != 5 {
		t.Errorf("TempRejected = %d, want 5", res.Rejections.TempRejected)
	}
	if res.Rejections.FCutRejected < 10 {
		t.Errorf("FCutRejected = %d, want >= 10 (event + 1.0s recovery)", res.Rejections.FCutRejected)
	}
	if res.Rejections.TransFlagRej < 5 {
		t.Errorf("TransFlagRej = %d, want >= 5 (event + 0.5s recovery)", res.Rejections.TransFlagRej)
	}
	if res.Rejections.BypassSettleRej < 5 {
		t.Errorf("BypassSettleRej = %d, want >= 5 (BPV toggle + 0.5s settle)", res.Rejections.BypassSettleRej)
	}
	if res.Rejections.PurgeRejected != 6 {
		t.Errorf("PurgeRejected = %d, want 6", res.Rejections.PurgeRejected)
	}
	if res.Rejections.ClampedAboveLoad == 0 {
		t.Errorf("expected ClampedAboveLoad > 0")
	}
	// Verify axis clamping warning was emitted
	foundClampWarn := false
	for _, w := range res.Warnings {
		if strings.Contains(w, "AXIS CLAMPING") {
			foundClampWarn = true
		}
	}
	if !foundClampWarn {
		t.Errorf("expected AXIS CLAMPING warning, got %v", res.Warnings)
	}

	// Clean cell (row=1 0.8bar, col=1 2000rpm -> idx=5) should converge cleanly without poison!
	idx := 1*4 + 1
	if math.Abs(res.NewValues[idx]-trueMap.Values[idx]) > 2.0 {
		t.Errorf("clean cell got %.0f, want %.0f", res.NewValues[idx], trueMap.Values[idx])
	}
	// Clamped top row (row=3, col=1 -> idx=13) must remain UNTOUCHED!
	if res.Cells[3*4+1].Updated {
		t.Errorf("clamped top row should not have been updated from out-of-axis rows")
	}
}

func TestCircularDataDetectionAndMonotonicityGuardrail(t *testing.T) {
	curMap := makeSyntheticMap(1.00)
	n := 60
	times := make([]float64, n)
	rpm := make([]float64, n)
	lp := make([]float64, n)
	maf := make([]float64, n)
	ecuRed := make([]float64, n)

	// Circular log: MAF.m_AirInlet == MAF.m_AirFromp_AirInlet identically
	val := Lookup2D(curMap.XAxis, curMap.YAxis, curMap.Values, 2000, 0.80)
	for i := 0; i < n; i++ {
		times[i] = float64(i) * 0.1
		rpm[i] = 2000
		lp[i] = 800
		maf[i] = val
		ecuRed[i] = val
	}
	logf := LogFile{
		Name:  "mafless.csv",
		Times: times,
		Series: map[string][]float64{
			"ActualIn.n_Engine":       rpm,
			"MAFProt.LoadPointer":     lp,
			"MAF.m_AirInlet":          maf,
			"MAF.m_AirFromp_AirInlet": ecuRed,
		},
		N: n,
	}
	res, err := Calibrate(curMap, []LogFile{logf}, DefaultSettings())
	if err != nil {
		t.Fatalf("Calibrate: %v", err)
	}
	if !res.CircularDataSuspected {
		t.Fatalf("expected CircularDataSuspected=true, got false (matchPct=%.1f)", res.CircularMatchPct)
	}

	// Now verify pressure-axis monotonicity enforcement:
	// Force row 1 (0.8 bar) at 2000 RPM to try to drop below row 0 (0.4 bar)
	lowMap := makeSyntheticMap(1.00)
	// Make row 0 unusually close to row 1 (e.g. 380 vs 400), then feed low MAF at row 1 (300 mg/c)
	lowMap.Values[0*4+1] = 390
	lowMap.Values[1*4+1] = 400
	for i := 0; i < n; i++ {
		maf[i] = 320
		ecuRed[i] = 400
	}
	cfg := DefaultSettings()
	cfg.Smoothing = 1.0
	cfg.MaxStepPct = 30.0
	cfg.EnforceMonotonicity = true
	res2, err := Calibrate(lowMap, []LogFile{logf}, cfg)
	if err != nil {
		t.Fatalf("Calibrate mono: %v", err)
	}
	if res2.NewValues[1*4+1] < res2.NewValues[0*4+1] {
		t.Errorf("monotonicity violated: row1=%.0f < row0=%.0f", res2.NewValues[1*4+1], res2.NewValues[0*4+1])
	}
	if len(res2.MonotonicAdjustments) == 0 {
		t.Errorf("expected MonotonicAdjustments > 0")
	}
}

func TestMultiLogIsolationAndPatchRoundTrip(t *testing.T) {
	// Verify that derivatives/lockouts never bleed across log file boundaries,
	// and verify BuildPatch produces a valid tuningpack patch.
	trueMap := makeSyntheticMap(1.00)
	curMap := makeSyntheticMap(0.92)
	log1 := makeSteadyLog("log1.csv", trueMap, [][2]float64{{1000, 0.4}, {2000, 0.8}}, 25, true, 90, 25)
	log2 := makeSteadyLog("log2.csv", trueMap, [][2]float64{{3000, 1.2}, {4000, 1.6}}, 25, true, 90, 25)

	// Put FCut at the very end of log1; it must NOT lock out the start of log2!
	log1.Series["FCut.CutStatus"][log1.N-1] = 5

	cfg := DefaultSettings()
	cfg.Smoothing = 0.5
	cfg.MinSamplesPerCell = 15

	res, err := Calibrate(curMap, []LogFile{log1, log2}, cfg)
	if err != nil {
		t.Fatalf("Calibrate: %v", err)
	}
	if res.UpdatedCells != 4 {
		t.Fatalf("UpdatedCells = %d, want 4 across 2 logs", res.UpdatedCells)
	}
	if res.Rejections.FCutRejected != 1 {
		t.Errorf("FCutRejected = %d, want 1 (must not bleed into log2)", res.Rejections.FCutRejected)
	}

	patch, err := BuildPatch(curMap, res, "")
	if err != nil {
		t.Fatalf("BuildPatch: %v", err)
	}
	if len(patch.Changes) != 1 || patch.Changes[0].Symbol != TargetSymbolName {
		t.Fatalf("unexpected patch changes: %+v", patch.Changes)
	}
	if patch.TargetBinSHA256 != curMap.BinSHA256 {
		t.Errorf("patch SHA256 = %q, want %q", patch.TargetBinSHA256, curMap.BinSHA256)
	}
	parsedStr, err := tuningpack.ParseTxloggerString(patch.Changes[0].TxloggerString, curMap.Cols(), curMap.Rows())
	if err != nil {
		t.Fatalf("ParseTxloggerString: %v", err)
	}
	for i := range parsedStr {
		if math.Abs(parsedStr[i]-res.NewValues[i]) > 1e-6 {
			t.Fatalf("txlogger_string mismatch at %d: got %g want %g", i, parsedStr[i], res.NewValues[i])
		}
	}

	// Write & re-read patch via tuningpack to confirm full compatibility
	tmp := t.TempDir()
	patchPath := filepath.Join(tmp, "test_patch.json")
	if err := tuningpack.WriteTuningPatch(patchPath, patch); err != nil {
		t.Fatalf("WriteTuningPatch: %v", err)
	}
	reread, err := tuningpack.ReadTuningPatch(patchPath)
	if err != nil {
		t.Fatalf("ReadTuningPatch: %v", err)
	}
	if len(reread.Changes) != 1 || reread.Changes[0].Symbol != TargetSymbolName {
		t.Fatalf("reread patch mismatch: %+v", reread)
	}

	// Verify report formatting includes key sections
	rep := FormatReport(curMap, res)
	for _, want := range []string{"Cell Hit Counts", "Proposed Δ", "Before (Current Bin)", "After  (Calibrated)"} {
		if !strings.Contains(rep, want) {
			t.Errorf("report missing %q", want)
		}
	}
}

func TestRealBinPatchRoundTripIfAvailable(t *testing.T) {
	binPath := filepath.Join("..", "..", "local_txlogger", "bins",
		"EU0DF25O_55P_Test_2026-V3-E85-ST1-FP-NEW4_V3.3E0_Ramp_Boost_ADC_Idle_patched_patched_20261222_032228.bin")
	if _, err := os.Stat(binPath); err != nil {
		t.Skip("local EU0DF25O binary not present")
	}

	mapData, fw, rawBin, err := LoadMapFromBinFile(binPath)
	if err != nil {
		t.Fatalf("LoadMapFromBinFile: %v", err)
	}
	if mapData.Cols() != 16 || mapData.Rows() != 16 {
		t.Fatalf("unexpected dimensions %dx%d", mapData.Rows(), mapData.Cols())
	}

	// Build a synthetic log perturbing 2 cells by +5%
	trueMap := mapData.Clone()
	for i := range trueMap.Values {
		trueMap.Values[i] = math.Round(trueMap.Values[i] * 1.05)
	}
	logf := makeSteadyLog("synth_eu0d.csv", trueMap, [][2]float64{{2400, 0.80}, {3160, 1.20}}, 25, true, 90, 25)
	res, err := Calibrate(mapData, []LogFile{logf}, DefaultSettings())
	if err != nil {
		t.Fatalf("Calibrate: %v", err)
	}
	if res.UpdatedCells != 2 {
		t.Fatalf("UpdatedCells = %d, want 2", res.UpdatedCells)
	}

	patch, err := BuildPatch(mapData, res, "Unit test real-bin round-trip")
	if err != nil {
		t.Fatalf("BuildPatch: %v", err)
	}
	val := tuningpack.ValidatePatch(symbol.ECU_T7, fw, rawBin, patch)
	if len(val.Errors) > 0 || val.SHA256Mismatch || len(val.Changes) != 1 {
		t.Fatalf("ValidatePatch failed: errors=%v mismatch=%v changes=%d", val.Errors, val.SHA256Mismatch, len(val.Changes))
	}

	outBin := filepath.Join(t.TempDir(), "patched_redundant.bin")
	applied, err := tuningpack.ApplyValidatedChanges(fw, val.Changes, outBin)
	if err != nil {
		t.Fatalf("ApplyValidatedChanges: %v", err)
	}
	if applied != 1 {
		t.Fatalf("applied = %d, want 1", applied)
	}

	// Reload patched binary and confirm exact bytes updated cleanly
	reloaded, _, _, err := LoadMapFromBinFile(outBin)
	if err != nil {
		t.Fatalf("reload patched bin: %v", err)
	}
	for i := range reloaded.Values {
		if math.Abs(reloaded.Values[i]-res.NewValues[i]) > 1e-6 {
			t.Fatalf("reloaded cell %d = %g, want %g", i, reloaded.Values[i], res.NewValues[i])
		}
	}
}

func TestPresetFileDecodesCleanly(t *testing.T) {
	presetPath := filepath.Join("..", "..", "presets", "T7_RedundantAirMap.txp")
	raw, err := os.ReadFile(presetPath)
	if err != nil {
		t.Fatalf("read preset %s: %v", presetPath, err)
	}
	var syms []*symbol.Symbol
	if err := json.Unmarshal(raw, &syms); err != nil {
		t.Fatalf("unmarshal preset: %v", err)
	}
	if len(syms) != 14 {
		t.Fatalf("preset symbol count = %d, want 14", len(syms))
	}
	totalBytes := 0
	found := make(map[string]bool, len(syms))
	for _, s := range syms {
		if s.Name == "" || s.Length <= 0 {
			t.Errorf("invalid symbol entry: %+v", s)
		}
		found[s.Name] = true
		totalBytes += int(s.Length)
	}
	for _, req := range []string{
		"ActualIn.n_Engine",
		"MAFProt.LoadPointer",
		"MAF.m_AirInlet",
		"MAF.m_AirFromp_AirInlet",
		"ActualIn.p_AirInlet",
		"ActualIn.T_Engine",
		"ActualIn.T_AirInlet",
		"Out.X_AccPedal",
		"FCut.CutStatus",
		"Trans.ST_Active",
		"Out.CMD_Bypass",
		"Purge.m_AirPrg",
		"Fault.Q_AirInlet",
		"Fault.p_AirInlet",
	} {
		if !found[req] {
			t.Errorf("preset missing expected symbol %q", req)
		}
	}
	if totalBytes != 23 {
		t.Errorf("preset total polled bytes = %d, want 23", totalBytes)
	}
}
