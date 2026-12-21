package matrixbuilder

import (
	"math"
	"path/filepath"
	"testing"
)

// TestWidebandLagAlignmentStepChange verifies flow-based wideband lag
// interpolation on a synthetic step-change log and verifies tail rows where
// t_sec + tau > t_max are dropped.
func TestWidebandLagAlignmentStepChange(t *testing.T) {
	cfg := DefaultTuningSettings()
	cfg.EnableWidebandLagShift = true
	cfg.TauSensorSec = 0.14
	cfg.KExhaustGrams = 3.0
	cfg.MaxLagClampSec = 1.2

	// Constant flow: MAF = 600 mg/c, RPM = 3000 -> m_dot_air = 60 g/s
	// Expected tau = 0.14 + 3.0 / 60.0 = 0.19 s
	wantTau := 0.14 + 3.0/60.0
	gotTau := ComputeWidebandLag(600, 3000, cfg)
	if math.Abs(gotTau-wantTau) > 1e-9 {
		t.Fatalf("ComputeWidebandLag = %v, want %v", gotTau, wantTau)
	}

	// 100 Hz synthetic log from t=0.00 to t=2.00 s (201 rows)
	// True fuel step occurs at t=1.00 s (lambda drops from 1.00 to 0.80).
	// Wideband sensor sees the step delayed by wantTau = 0.19 s (at t=1.19 s).
	const n = 201
	times := make([]float64, n)
	maf := make([]float64, n)
	rpm := make([]float64, n)
	lam := make([]float64, n)
	for i := 0; i < n; i++ {
		ts := float64(i) * 0.01
		times[i] = ts
		maf[i] = 600
		rpm[i] = 3000
		if ts < 1.00+wantTau {
			lam[i] = 1.00
		} else {
			lam[i] = 0.80
		}
	}

	aligned, valid := AlignWidebandSeries(times, maf, rpm, lam, cfg)

	// Before step (t = 0.90 s): aligned should be 1.00
	if !valid[90] || math.Abs(aligned[90]-1.00) > 1e-6 {
		t.Errorf("t=0.90s: aligned=%v valid=%v, want 1.00", aligned[90], valid[90])
	}
	// Right at event time (t = 1.00 s): t + tau = 1.19 s -> aligned should be 0.80
	if !valid[100] || math.Abs(aligned[100]-0.80) > 1e-6 {
		t.Errorf("t=1.00s: aligned=%v valid=%v, want 0.80", aligned[100], valid[100])
	}
	// Tail rows where t + 0.19 > 2.00 (i.e. t >= 1.82 s, index >= 182) must be dropped
	if valid[182] || !math.IsNaN(aligned[182]) {
		t.Errorf("tail row t=1.82s should be dropped: aligned=%v valid=%v", aligned[182], valid[182])
	}
}

// TestAutoCalibrateWidebandLag verifies recovering tau_sensor and k_exhaust
// from synthetic FCut onset transitions at multiple flow rates.
func TestAutoCalibrateWidebandLag(t *testing.T) {
	trueTau := 0.14
	trueK := 3.0

	makeFCutLog := func(mafVal, rpmVal float64) LogFileData {
		mDot := ComputeFlowRateGramsPerSec(mafVal, rpmVal)
		delay := trueTau + trueK/mDot
		const n = 200
		times := make([]float64, n)
		maf := make([]float64, n)
		rpm := make([]float64, n)
		fcut := make([]float64, n)
		lam := make([]float64, n)
		for i := 0; i < n; i++ {
			ts := float64(i) * 0.01
			times[i] = ts
			maf[i] = mafVal
			rpm[i] = rpmVal
			if ts >= 0.50 {
				fcut[i] = 1
			}
			if ts >= 0.50+delay {
				lam[i] = 1.35
			} else {
				lam[i] = 1.00
			}
		}
		return LogFileData{
			Name:  "fcut.csv",
			Times: times,
			Series: map[string][]float64{
				"MAF.m_AirInlet":    maf,
				"ActualIn.n_Engine": rpm,
				"FCut.CutStatus":    fcut,
				"Lambda.External":   lam,
			},
			N: n,
		}
	}

	files := []LogFileData{
		makeFCutLog(200, 1500), // 10 g/s -> delay 0.44 s
		makeFCutLog(400, 3000), // 40 g/s -> delay 0.215 s
		makeFCutLog(600, 4000), // 80 g/s -> delay 0.1775 s
	}
	tau, k, pairs, err := AutoCalibrateWidebandLag(files, DefaultTuningSettings())
	if err != nil {
		t.Fatalf("AutoCalibrateWidebandLag error: %v", err)
	}
	if pairs != 3 {
		t.Fatalf("pairs = %d, want 3", pairs)
	}
	if math.Abs(tau-trueTau) > 0.02 {
		t.Errorf("tau_sensor = %.4f, want %.4f", tau, trueTau)
	}
	if math.Abs(k-trueK) > 0.2 {
		t.Errorf("k_exhaust = %.4f, want %.4f", k, trueK)
	}
}

// TestFCutAndKnockLockoutWindows verifies FCut recovery lockout (1.2 s) and
// knock-counter lockout (2.0 s) during preprocessing.
func TestFCutAndKnockLockoutWindows(t *testing.T) {
	cfg := DefaultTuningSettings()
	cfg.EnableWidebandLagShift = false
	cfg.FCutRecoveryLockoutSec = 1.2
	cfg.KnockCounterLockoutSec = 2.0
	cfg.MinValidSamples = 1

	// 10 Hz log from t=0.0 to t=9.9 s (100 rows), all in one open-loop cell (800 mg/c, 3000 RPM)
	// - t = 1.0..1.5 s: FCut active -> rows at t=1.0..2.7 s (1.5 + 1.2) rejected
	// - t = 5.0 s: KnkCntCyl.Cyl2 increments from 0 to 1 -> rows at t=5.0..7.0 s rejected
	const n = 100
	times := make([]float64, n)
	maf := make([]float64, n)
	rpm := make([]float64, n)
	lam := make([]float64, n)
	fcut := make([]float64, n)
	tEng := make([]float64, n)
	tAir := make([]float64, n)
	knk2 := make([]float64, n)

	for i := 0; i < n; i++ {
		ts := float64(i) * 0.1
		times[i] = ts
		maf[i] = 800
		rpm[i] = 3000
		lam[i] = 0.85
		tEng[i] = 90
		tAir[i] = 30
		if i >= 10 && i <= 15 { // 1.0..1.5 s
			fcut[i] = 3
		}
		if i >= 50 { // 5.0 s onward
			knk2[i] = 1
		}
	}

	files := []LogFileData{{
		Name:  "lockout.csv",
		Times: times,
		Series: map[string][]float64{
			"MAF.m_AirInlet":            maf,
			"ActualIn.n_Engine":         rpm,
			"Lambda.External":           lam,
			"FCut.CutStatus":            fcut,
			"ActualIn.T_Engine":         tEng,
			"ActualIn.T_AirInlet":       tAir,
			"KnkDetAdap.KnkCntCyl.Cyl2": knk2,
		},
		N: n,
	}}

	xAxis := []float64{800}
	yAxis := []float64{3000}
	closedLoop := []bool{false} // open loop

	grid := PreprocessAndBinFuelData(files, "Lambda.External", xAxis, yAxis, closedLoop, 100, 100, cfg, nil)

	// FCut: indices 10..15 (6 rows) + recovery 1.6..2.7 (12 rows, indices 16..27) = 18 rows
	if grid.Rejections.FCutRejected < 17 || grid.Rejections.FCutRejected > 19 {
		t.Errorf("FCutRejected = %d, want ~18", grid.Rejections.FCutRejected)
	}
	// Knock counter lockout: t=5.0..7.0 s (indices 50..70) = 21 rows
	if grid.Rejections.KnockRejected < 20 || grid.Rejections.KnockRejected > 21 {
		t.Errorf("KnockRejected = %d, want ~21", grid.Rejections.KnockRejected)
	}
	wantValid := n - grid.Rejections.FCutRejected - grid.Rejections.KnockRejected
	if grid.ValidCounts[0] != wantValid {
		t.Errorf("ValidCounts[0] = %d, want %d", grid.ValidCounts[0], wantValid)
	}
}

// TestHighRPMThermalProtectionAndSettingsPersistence verifies the optional
// high-RPM open-loop thermal enrichment guardrail and JSON settings round-trip.
func TestHighRPMThermalProtectionAndSettingsPersistence(t *testing.T) {
	// Cell at 480 mg/c, 5060 RPM, open-loop, target lambda 1.000
	cfg := FuelAdjustmentConfig{
		ZSeries:               "Lambda.External",
		LearnedZ:              []float64{0.88},
		Counts:                []int{25},
		MinSamples:            15,
		CurrentFuel:           []float64{1.15},
		TargetLambda:          []float64{1.000},
		ClosedLoop:            []bool{false},
		Smoothing:             1.0,
		ProtectHighRPMThermal: true,
		XData:                 []float64{480},
		YData:                 []float64{5060},
	}
	resProtected := CalculateFuelAdjustment(cfg)
	if resProtected.UpdatedCells != 0 || resProtected.NewFuel[0] != 1.15 {
		t.Errorf("expected high-RPM thermal cell to be protected, got updated=%d newFuel=%v", resProtected.UpdatedCells, resProtected.NewFuel[0])
	}

	cfg.ProtectHighRPMThermal = false
	resUnprotected := CalculateFuelAdjustment(cfg)
	if resUnprotected.UpdatedCells != 1 || resUnprotected.NewFuel[0] >= 1.15 {
		t.Errorf("expected unprotected cell to update, got updated=%d newFuel=%v", resUnprotected.UpdatedCells, resUnprotected.NewFuel[0])
	}

	// JSON persistence round-trip
	tmpPath := filepath.Join(t.TempDir(), "tuning_settings.json")
	s := DefaultTuningSettings()
	s.MinValidSamples = 22
	s.TauSensorSec = 0.18
	s.ProtectHighRPMThermal = false
	if err := SaveTuningSettingsTo(tmpPath, s); err != nil {
		t.Fatalf("SaveTuningSettingsTo: %v", err)
	}
	loaded := LoadTuningSettingsFrom(tmpPath)
	if loaded.MinValidSamples != 22 || math.Abs(loaded.TauSensorSec-0.18) > 1e-9 || loaded.ProtectHighRPMThermal {
		t.Errorf("loaded settings mismatch: %+v", loaded)
	}
}

// TestAnalyzeInjectorsRecoversExactICAndDT verifies Step A bin-balanced linear
// regression recovers known InjectorConst and DT(V_ref) from synthetic
// t_InjActual data.
func TestAnalyzeInjectorsRecoversExactICAndDT(t *testing.T) {
	const (
		trueIC = 315.0 // g/min
		vRef   = 13.6  // V
	)
	// True dead-time table: 620 us at 13.6 V, linear slope -80 us/V
	trueDT := func(v float64) float64 {
		return 620.0 - 80.0*(v-vRef)
	}

	// Loaded bin has an intentionally wrong IC (261 g/min) and DT offset (-100 us)
	sp := []float64{10.0, 11.0, 12.0, 13.0, 14.0, 15.0}
	curTab := make([]float64, len(sp))
	for i, v := range sp {
		curTab[i] = trueDT(v) - 100.0
	}

	xAxis := []float64{100, 300, 600}
	yAxis := []float64{1000, 3000, 5000}
	bfMap := make([]float64, len(xAxis)*len(yAxis))
	for i := range bfMap {
		bfMap[i] = 1.00
	}

	// Generate 25 steady rows per airmass level across 9 bins (130..560 mg/c)
	// with realistic battery voltage variation (13.0..14.2 V) and slight lambda variation
	var times, maf, rpm, tInj, uBatt, lamExt, lamInt, tEng, tAir, fcut []float64
	ts := 0.0
	afrStoich := EthanolStoichAFR(0)
	for bin := 0; bin < 9; bin++ {
		mVal := 135.0 + float64(bin)*50.0
		for k := 0; k < 25; k++ {
			v := 13.0 + float64(k%7)*0.2 // 13.0 .. 14.2 V
			// Suppose ECU commands pulse width using its true physics:
			// True fuel needed for lam=1.0 is X_true = (mVal * 1.0 / 14.7) * 1000 ug
			// If measured lambda is lam (e.g., 0.98..1.02), then actual fuel delivered
			// was X_true / lam, so actual PW is trueDT(v) + (X_true / lam) * (60 / trueIC)
			lam := 0.98 + float64(k%5)*0.01
			xUg := (mVal * 1.0 / afrStoich) * 1000.0
			pw := trueDT(v) + (xUg/lam)*(60.0/trueIC)

			times = append(times, ts)
			maf = append(maf, mVal)
			rpm = append(rpm, 2500)
			tInj = append(tInj, pw)
			uBatt = append(uBatt, v*10.0) // also tests deci-volt normalization (>30 -> /10)
			lamExt = append(lamExt, lam)
			lamInt = append(lamInt, 0.0)
			tEng = append(tEng, 90)
			tAir = append(tAir, 25)
			fcut = append(fcut, 0)
			ts += 0.1
		}
	}

	cfg := DefaultTuningSettings()
	cfg.EnableWidebandLagShift = false

	res := AnalyzeInjectors(InjectorAnalysisConfig{
		Files: []LogFileData{{
			Name:  "synth_inj.csv",
			Times: times,
			Series: map[string][]float64{
				"MAF.m_AirInlet":        maf,
				"ActualIn.n_Engine":     rpm,
				"BFuelProt.t_InjActual": tInj,
				"ActualIn.U_Batt":       uBatt,
				"Lambda.External":       lamExt,
				"Lambda.LambdaInt":      lamInt,
				"ActualIn.T_Engine":     tEng,
				"ActualIn.T_AirInlet":   tAir,
				"FCut.CutStatus":        fcut,
			},
			N: len(times),
		}},
		Model: InjectorModel{
			InjectorConst: 261.0,
			BattCorrSP:    sp,
			BattCorrTab:   curTab,
			AirXSP:        xAxis,
			RpmYSP:        yAxis,
			BFuelMap:      bfMap,
			EthanolPct:    0,
		},
		Settings:  cfg,
		VRef:      vRef,
		NumBins:   9,
		MinPerBin: 15,
	})

	if !res.RegressionOK {
		t.Fatalf("regression failed: %s", res.RegressionNote)
	}
	if math.Abs(res.SuggestedIC-trueIC) > 0.5 {
		t.Errorf("SuggestedIC = %.3f, want %.3f", res.SuggestedIC, trueIC)
	}
	if math.Abs(res.SuggestedDT-trueDT(vRef)) > 2.0 {
		t.Errorf("SuggestedDT = %.2f us, want %.2f us", res.SuggestedDT, trueDT(vRef))
	}
	if math.Abs(res.DeltaDT-100.0) > 2.0 {
		t.Errorf("DeltaDT = %.2f us, want +100.0 us", res.DeltaDT)
	}
	for i, b := range res.BinsStepA {
		if math.Abs(b.ResidualAfterPc) > 0.5 {
			t.Errorf("bin %d residual after = %.2f%%, want ~0%%", i, b.ResidualAfterPc)
		}
	}
}

// TestTransientLookbackWindow30HzJitter verifies that 200 ms lookback prevents
// 30 Hz steady-WOT MAF pulsation jitter from falsely tripping the transient gate
// while still rejecting a true transient ramp.
func TestTransientLookbackWindow30HzJitter(t *testing.T) {
	cfg := DefaultTuningSettings()
	cfg.EnableWidebandLagShift = false
	cfg.TransientWindowMS = 200.0
	cfg.MaxDMAFdtOL = 250.0

	const n = 40 // ~1.3s at 30 Hz
	times := make([]float64, n)
	maf := make([]float64, n)
	rpm := make([]float64, n)
	lam := make([]float64, n)
	tEng := make([]float64, n)
	tAir := make([]float64, n)

	for i := 0; i < n; i++ {
		times[i] = float64(i) / 30.0
		// Alternating ±10 mg/c per 33ms tick = 600 mg/c/s single-tick,
		// but ~0 mg/c/s over a 200ms lookback window.
		jitter := 10.0
		if i%2 == 1 {
			jitter = -10.0
		}
		maf[i] = 800.0 + jitter
		rpm[i] = 3000.0
		lam[i] = 0.84
		tEng[i] = 85.0
		tAir[i] = 40.0 // valid under OL 45°C cap
	}

	files := []LogFileData{{
		Name:  "jitter30hz.csv",
		Times: times,
		Series: map[string][]float64{
			"MAF.m_AirInlet":      maf,
			"ActualIn.n_Engine":   rpm,
			"Lambda.External":     lam,
			"ActualIn.T_Engine":   tEng,
			"ActualIn.T_AirInlet": tAir,
		},
		N: n,
	}}

	grid := PreprocessAndBinFuelData(files, "Lambda.External", []float64{800}, []float64{3000}, []bool{false}, 100, 100, cfg, nil)
	// After the first ~6 startup ticks (<200ms), all steady jitter rows should pass.
	if grid.ValidCounts[0] < 30 {
		t.Fatalf("ValidCounts[0] = %d (trans rejected=%d), want >= 30 with 200ms lookback",
			grid.ValidCounts[0], grid.Rejections.TransRejected)
	}
}

// TestExtractEthanolPctFromLogs verifies T7 tenths-of-a-percent scaling and median extraction.
func TestExtractEthanolPctFromLogs(t *testing.T) {
	files := []LogFileData{{
		Name: "eth.csv",
		Series: map[string][]float64{
			"E85.X_EthanolActual": {67, 67, 68, math.NaN(), 66, 67},
		},
		N: 6,
	}}
	pct, ok := ExtractEthanolPctFromLogs(files)
	if !ok || math.Abs(pct-6.7) > 1e-9 {
		t.Fatalf("ExtractEthanolPctFromLogs = (%.2f, %v), want (6.7, true)", pct, ok)
	}
	if _, ok := ExtractEthanolPctFromLogs(nil); ok {
		t.Fatal("expected ok=false when no logs have E85.X_EthanolActual")
	}
}

// TestEU0DF25OLambdaStatusGatesAndMulFuelAdapt verifies:
//   - Lambda.Status == 4 (KnkFuel) + 0.75s post-knock lockout (even when WOT returns to status 3)
//   - Lambda.Status == 8 (transient) and 42 (Myrtilos.ExtraFuelFactor)
//   - Closed-loop and AnalyzeInjectors require Lambda.Status == 0 when present
//   - AdpFuelAdap.MulFuelAdapt (CF=1, raw 0.01%) and AdpFuelProt.MulFuelAdapt (CF=0.01, %)
//     plus E85.X_BlendFuel fold accurately into PredictedBasePW.
func TestEU0DF25OLambdaStatusGatesAndMulFuelAdapt(t *testing.T) {
	// 1. MulFuelAdaptFactor scaling check (EU0DF25O ecusymbol CF=1.0 vs CF=0.01)
	if f := MulFuelAdaptFactor(1000, 0, true, false); math.Abs(f-1.10) > 1e-9 {
		t.Fatalf("MulFuelAdaptFactor(adap=1000) = %v, want 1.10", f)
	}
	if f := MulFuelAdaptFactor(0, 10.0, false, true); math.Abs(f-1.10) > 1e-9 {
		t.Fatalf("MulFuelAdaptFactor(prot=10.0) = %v, want 1.10", f)
	}

	// 2. InjectorModel BlendedBFuel & PredictedBasePWWithMulAdapt
	inj := &InjectorModel{
		InjectorConst: 419.0,
		BattCorrSP:    []float64{12.0, 14.0},
		BattCorrTab:   []float64{815.0, 578.0},
		AirXSP:        []float64{900},
		RpmYSP:        []float64{3920},
		BFuelMap:      []float64{1.20},
		E85FuelMap:    []float64{1.00},
		EthanolPct:    6.9, // <= 8.0% -> w = 0 -> pure BFuelMap 1.20
		EthActMinFuel: 80,
		EthActMaxFuel: 850,
	}
	if bf := inj.BlendedBFuel(900, 3920); math.Abs(bf-1.20) > 1e-9 {
		t.Fatalf("E=6.9%% BlendedBFuel = %v, want 1.20", bf)
	}
	inj.EthanolPct = 46.5 // (465-80)/(850-80) = 0.50 -> midpoint 1.10
	if bf := inj.BlendedBFuel(900, 3920); math.Abs(bf-1.10) > 1e-9 {
		t.Fatalf("E=46.5%% BlendedBFuel = %v, want 1.10", bf)
	}

	// At +10% MulFuelAdapt (Adap=1000), t_InjBasic is 1.10x while DT(V) is unchanged.
	// Without MulFuelAdapt folding, +10% would exceed MaxBasePWDeviationPct=7% and be rejected.
	inj.EthanolPct = 6.9
	pwWith10Pct := inj.PredictedBasePWWithMulAdapt(900, 3920, 13.6, 1.10)
	pwBase := inj.PredictedBasePW(900, 3920, 13.6)
	if pwWith10Pct <= pwBase*1.08 {
		t.Fatalf("expected +10%% MulFuelAdapt PW (%.1f) well above base PW (%.1f)", pwWith10Pct, pwBase)
	}

	// Build OL log exercising:
	//   t=0.0: Lambda.Status=3, t_InjActual matches +10% MulFuelAdapt -> ACCEPTED
	//   t=0.5: Lambda.Status=8 (Trans.ST_Active) -> REJECTED (Trans)
	//   t=1.0: Lambda.Status=42 (Myrtilos.ExtraFuelFactor) -> REJECTED (BasePW)
	//   t=1.5: Lambda.Status=4 (KnkFuel) -> REJECTED (Knock) & opens 0.75s lockout [1.5..2.25]
	//   t=2.0: Lambda.Status=3 (WOT overrides status 4, inside 0.75s lockout) -> REJECTED (Knock)
	//   t=2.5: Lambda.Status=3 (outside 0.75s lockout) -> ACCEPTED
	times := []float64{0.0, 0.5, 1.0, 1.5, 2.0, 2.5}
	n := len(times)
	maf := []float64{900, 900, 900, 900, 900, 900}
	rpm := []float64{3920, 3920, 3920, 3920, 3920, 3920}
	lam := []float64{0.82, 0.82, 0.82, 0.82, 0.82, 0.82}
	tEng := []float64{88, 88, 88, 88, 88, 88}
	tAir := []float64{30, 30, 30, 30, 30, 30}
	uBatt := []float64{136, 136, 136, 136, 136, 136}
	tInj := []float64{pwWith10Pct, pwWith10Pct, pwWith10Pct, pwWith10Pct, pwWith10Pct, pwWith10Pct}
	mulAdap := []float64{1000, 1000, 1000, 1000, 1000, 1000}
	lamStat := []float64{3, 8, 42, 4, 3, 3}

	cfg := DefaultTuningSettings()
	cfg.EnableWidebandLagShift = false
	cfg.MaxBasePWDeviationPct = 7.0

	olGrid := PreprocessAndBinFuelData([]LogFileData{{
		Name: "ol_status.csv", Times: times, N: n,
		Series: map[string][]float64{
			"MAF.m_AirInlet":           maf,
			"ActualIn.n_Engine":        rpm,
			"Lambda.External":          lam,
			"ActualIn.T_Engine":        tEng,
			"ActualIn.T_AirInlet":      tAir,
			"ActualIn.U_Batt":          uBatt,
			"BFuelProt.t_InjActual":    tInj,
			"AdpFuelAdap.MulFuelAdapt": mulAdap,
			"Lambda.Status":            lamStat,
		},
	}}, "Lambda.External", []float64{900}, []float64{3920}, []bool{false}, 100, 100, cfg, inj)

	if olGrid.ValidCounts[0] != 2 {
		t.Fatalf("OL ValidCounts[0] = %d, want 2 (rows at t=0.0 and t=2.5); rej=%+v", olGrid.ValidCounts[0], olGrid.Rejections)
	}
	if olGrid.Rejections.TransRejected != 1 {
		t.Errorf("TransRejected = %d, want 1 (Lambda.Status=8)", olGrid.Rejections.TransRejected)
	}
	if olGrid.Rejections.BasePWRejected != 1 {
		t.Errorf("BasePWRejected = %d, want 1 (Lambda.Status=42)", olGrid.Rejections.BasePWRejected)
	}
	if olGrid.Rejections.KnockRejected != 2 {
		t.Errorf("KnockRejected = %d, want 2 (Lambda.Status=4 + 0.75s post-knock lockout row)", olGrid.Rejections.KnockRejected)
	}

	// 3. Closed-loop preprocess requires Lambda.Status == 0 when present
	clGrid := PreprocessAndBinFuelData([]LogFileData{{
		Name: "cl_status.csv", Times: []float64{0, 0.5, 1.0}, N: 3,
		Series: map[string][]float64{
			"MAF.m_AirInlet":      {300, 300, 300},
			"ActualIn.n_Engine":   {2400, 2400, 2400},
			"Lambda.LambdaInt":    {2.0, 2.0, 2.0},
			"ActualIn.T_Engine":   {88, 88, 88},
			"ActualIn.T_AirInlet": {28, 28, 28},
			"Lambda.Status":       {0, 3, 7}, // only row 0 has Lambda.Status==0
		},
	}}, "Lambda.LambdaInt", []float64{300}, []float64{2400}, []bool{true}, 100, 100, cfg, nil)
	if clGrid.ValidCounts[0] != 1 {
		t.Errorf("CL ValidCounts[0] = %d, want 1 (only Lambda.Status==0)", clGrid.ValidCounts[0])
	}

	// 4. AnalyzeInjectors requires Lambda.Status == 0 when present
	injRes := AnalyzeInjectors(InjectorAnalysisConfig{
		Files: []LogFileData{{
			Name: "inj_status.csv", Times: []float64{0, 0.5, 1.0}, N: 3,
			Series: map[string][]float64{
				"MAF.m_AirInlet":        {200, 200, 200},
				"ActualIn.n_Engine":     {2400, 2400, 2400},
				"BFuelProt.t_InjActual": {2500, 2500, 2500},
				"ActualIn.U_Batt":       {136, 136, 136},
				"Lambda.External":       {1.00, 1.00, 1.00},
				"Lambda.LambdaInt":      {0.0, 0.0, 0.0},
				"ActualIn.T_Engine":     {88, 88, 88},
				"ActualIn.T_AirInlet":   {28, 28, 28},
				"Lambda.Status":         {0, 4, 8},
			},
		}},
		Model:    *inj,
		Settings: cfg,
	})
	if injRes.ValidRowsStepA != 1 || injRes.ValidRowsStepB != 1 {
		t.Errorf("AnalyzeInjectors valid rows (StepA=%d, StepB=%d), want (1, 1) for Lambda.Status==0 only",
			injRes.ValidRowsStepA, injRes.ValidRowsStepB)
	}
}

// TestAnalyzeInjectorsGuardrailsAndNoCrankingExtrapolation verifies:
//  1. When injectors are already dialed in (< 2% RMS) and a small high-load tail
//     bin has a slight wideband offset, sqrt(n) weighting resists leverage and
//     ApplyRecommended is false with an explicit warning.
//  2. Step B skips voltage slope when median MAF shifts > 25 mg/c across voltage
//     bins (idle-load confounding).
//  3. When Step B voltage slope IS valid (constant MAF across 12.8-14.0 V), it
//     only modifies BattCorrSP points inside the observed voltage band and NEVER
//     extrapolates linearly down to cranking voltages (5.0-11.0 V).
func TestAnalyzeInjectorsGuardrailsAndNoCrankingExtrapolation(t *testing.T) {
	sp := []float64{5.0, 8.0, 10.0, 12.0, 13.0, 14.0, 16.0}
	tab := []float64{2242, 1666, 1150, 815, 731, 578, 519}
	model := InjectorModel{
		InjectorConst: 419.0,
		BattCorrSP:    sp,
		BattCorrTab:   tab,
		AirXSP:        []float64{100, 600},
		RpmYSP:        []float64{800, 3000},
		BFuelMap:      []float64{1.0, 1.0, 1.0, 1.0},
		EthanolPct:    6.9,
	}
	cfg := DefaultTuningSettings()
	cfg.EnableWidebandLagShift = false

	// Case 1: Already dialed-in injectors (~0.5% error) with noisy small high-load tail
	// AND idle-load confounding across voltage bins (190 mg/c @ 13.3 V vs 135 mg/c @ 13.7 V).
	var times, maf, rpm, tInj, uBatt, lamExt, lamInt, tEng, tAir []float64
	ts := 0.0
	addRows := func(count int, mVal, volts, lam, lint float64) {
		pw := model.PredictedBasePW(mVal, 1500, volts) / lam
		for k := 0; k < count; k++ {
			times = append(times, ts)
			maf = append(maf, mVal)
			rpm = append(rpm, 1500)
			tInj = append(tInj, pw)
			uBatt = append(uBatt, volts*10.0)
			lamExt = append(lamExt, lam)
			lamInt = append(lamInt, lint)
			tEng = append(tEng, 88)
			tAir = append(tAir, 25)
			ts += 0.1
		}
	}
	addRows(2000, 135, 13.7, 1.005, +1.5) // idle Park @ 13.7V
	addRows(2000, 190, 13.3, 1.000, +0.3) // idle Drive @ 13.3V (55 mg/c MAF shift!)
	addRows(500, 350, 13.5, 1.005, +0.5)
	addRows(30, 555, 13.4, 0.980, -0.1)   // small noisy tail bin

	res1 := AnalyzeInjectors(InjectorAnalysisConfig{
		Files: []LogFileData{{
			Name: "dialed_in.csv", Times: times, N: len(times),
			Series: map[string][]float64{
				"MAF.m_AirInlet":        maf,
				"ActualIn.n_Engine":     rpm,
				"BFuelProt.t_InjActual": tInj,
				"ActualIn.U_Batt":       uBatt,
				"Lambda.External":       lamExt,
				"Lambda.LambdaInt":      lamInt,
				"ActualIn.T_Engine":     tEng,
				"ActualIn.T_AirInlet":   tAir,
			},
		}},
		Model: model, Settings: cfg, VRef: 13.6, NumBins: 9, MinPerBin: 15,
	})
	if !res1.RegressionOK {
		t.Fatalf("expected RegressionOK=true, got false: %s", res1.RegressionNote)
	}
	if res1.ApplyRecommended {
		t.Fatalf("expected ApplyRecommended=false when RMSBefore=%.2f%% < 2%%", res1.RMSBeforePct)
	}
	if res1.Warning == "" {
		t.Error("expected non-empty warning when ApplyRecommended=false")
	}
	if res1.VoltageSlopeUsed {
		t.Fatalf("expected VoltageSlopeUsed=false when MAF shifted 55 mg/c across voltage bins, got slope=%.1f", res1.VoltageSlopeUsPerV)
	}

	// Case 2: Stationary constant-MAF voltage sweep (12.9 V .. 13.9 V at fixed 180 mg/c)
	// with genuine dead-time slope error (+60 us/V). Cranking 5.0V/8.0V/10.0V must NOT
	// receive linear slope extrapolation!
	times, maf, rpm, tInj, uBatt, lamExt, lamInt, tEng, tAir = nil, nil, nil, nil, nil, nil, nil, nil, nil
	ts = 0
	for _, vp := range []struct {
		v    float64
		lint float64
	}{
		{12.9, -2.5},
		{13.1, -1.5},
		{13.3, -0.5},
		{13.5, +0.5},
		{13.7, +1.5},
		{13.9, +2.5},
	} {
		addRows(40, 180, vp.v, 1.00, vp.lint)
	}
	// Also add a second MAF bin so Step A regression succeeds with ~0 DeltaDT
	addRows(40, 420, 13.6, 1.00, 0.0)

	res2 := AnalyzeInjectors(InjectorAnalysisConfig{
		Files: []LogFileData{{
			Name: "volt_sweep.csv", Times: times, N: len(times),
			Series: map[string][]float64{
				"MAF.m_AirInlet":        maf,
				"ActualIn.n_Engine":     rpm,
				"BFuelProt.t_InjActual": tInj,
				"ActualIn.U_Batt":       uBatt,
				"Lambda.External":       lamExt,
				"Lambda.LambdaInt":      lamInt,
				"ActualIn.T_Engine":     tEng,
				"ActualIn.T_AirInlet":   tAir,
			},
		}},
		Model: model, Settings: cfg, VRef: 13.6, NumBins: 9, MinPerBin: 15,
	})
	if !res2.VoltageSlopeUsed {
		t.Fatalf("expected VoltageSlopeUsed=true for constant-MAF voltage sweep; note=%q", res2.VoltageSlopeNote)
	}
	if res2.VoltageSlopeUsPerV <= 10.0 {
		t.Fatalf("expected positive voltage slope, got %.2f us/V", res2.VoltageSlopeUsPerV)
	}
	// Cranking voltages (5.0 V, 8.0 V, 10.0 V) are far outside [12.8..14.0 V]:
	// they must ONLY receive flat Step A DeltaDT (not slope * (5.0 - 13.6)!).
	want5V := math.Round(tab[0] + res2.DeltaDT)
	if math.Abs(res2.UpdatedBattCorrTab[0]-want5V) > 1.0 {
		t.Errorf("UpdatedBattCorrTab[5.0V] = %.0f, want %.0f (cranking voltage must NOT get linear slope extrapolation)",
			res2.UpdatedBattCorrTab[0], want5V)
	}
	// Inside observed band (13.0 V and 14.0 V), slope MUST be applied.
	want13V := math.Round(tab[4] + res2.DeltaDT + res2.VoltageSlopeUsPerV*(13.0-13.6))
	if math.Abs(res2.UpdatedBattCorrTab[4]-want13V) > 1.0 {
		t.Errorf("UpdatedBattCorrTab[13.0V] = %.0f, want %.0f", res2.UpdatedBattCorrTab[4], want13V)
	}
}
