package matrixbuilder

import (
	"math"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
)

func TestEthanolStoichAFR(t *testing.T) {
	cases := []struct {
		eth  float64
		want float64
	}{
		{-10, 14.65},
		{0, 14.65},
		{6.7, 14.27},
		{85, 9.84},
		{100, 9.84},
		{42.5, 12.245}, // halfway between 14.65 and 9.84
	}

	for _, c := range cases {
		got := EthanolStoichAFR(c.eth)
		if math.Abs(got-c.want) > 0.01 {
			t.Errorf("EthanolStoichAFR(%v) = %v, want %v", c.eth, got, c.want)
		}
	}
}

func TestGetDefaultTargetAFR(t *testing.T) {
	e0 := GetDefaultTargetAFR(0)
	if len(e0) != 18*16 {
		t.Fatalf("expected len 288, got %d", len(e0))
	}
	if e0[0] != 14.65 {
		t.Errorf("e0[0] = %v, want 14.65", e0[0])
	}
	// Row 0 (700 rpm) at 1300 load (col 17): 12.30 * (14.65 / 14.70) = 12.26
	if e0[17] != 12.26 {
		t.Errorf("e0[17] = %v, want 12.26", e0[17])
	}
	// Row 15 (6200 rpm) at 1300 load (col 17): 12.00 * (14.65 / 14.70) = 11.96
	if e0[15*18+17] != 11.96 {
		t.Errorf("e0[15*18+17] = %v, want 11.96", e0[15*18+17])
	}

	e85 := GetDefaultTargetAFR(85)
	expectedStoich := 9.84
	if math.Abs(e85[0]-expectedStoich) > 0.05 {
		t.Errorf("e85[0] = %v, want ~%v", e85[0], expectedStoich)
	}

	lambdas := GetDefaultTargetLambda()
	if len(lambdas) != 18*16 {
		t.Fatalf("expected len 288, got %d", len(lambdas))
	}
	if lambdas[0] != 1.00 {
		t.Errorf("lambdas[0] = %v, want 1.00", lambdas[0])
	}
	// Row 15 (6200 rpm) at 1300 load is 0.816 (12.00 / 14.70)
	if lambdas[15*18+17] != 0.816 {
		t.Errorf("lambdas[15*18+17] = %v, want 0.816", lambdas[15*18+17])
	}
}

func TestGetClosedLoopMask(t *testing.T) {
	xData := []float64{100, 400, 700}
	yData := []float64{1000, 5000}
	limitRpm := []float64{1000, 5000}
	limitMax := []float64{650, 350}

	mask := GetClosedLoopMask(xData, yData, limitRpm, limitMax)
	// Row 0 (1000 RPM, max 650):
	// x=100 <= 650 -> true
	// x=400 <= 650 -> true
	// x=700 <= 650 -> false
	if !mask[0] || !mask[1] || mask[2] {
		t.Errorf("row 0 mask mismatch: %v", mask[0:3])
	}

	// Row 1 (5000 RPM, max 350):
	// x=100 <= 350 -> true
	// x=400 <= 350 -> false
	// x=700 <= 350 -> false
	if !mask[3] || mask[4] || mask[5] {
		t.Errorf("row 1 mask mismatch: %v", mask[3:6])
	}

	// Test E85 higher boundary vs Petrol
	e85Mask := GetClosedLoopMask([]float64{700}, []float64{2000}, DefaultClosedLoopRpm, DefaultClosedLoopMaxLoadE85)
	normMask := GetClosedLoopMask([]float64{700}, []float64{2000}, DefaultClosedLoopRpm, DefaultClosedLoopMaxLoad)
	// At 2000 RPM: E85 max is 750 (700 <= 750 -> true), Petrol max is 650 (700 <= 650 -> false)
	if !e85Mask[0] {
		t.Errorf("expected 700 mg/c to be closed loop on E85 at 2000 RPM")
	}
	if normMask[0] {
		t.Errorf("expected 700 mg/c to be open loop on petrol at 2000 RPM")
	}
}

func TestCalculateFuelAdjustment_LambdaInt_ClosedLoopOnly(t *testing.T) {
	// 2 cells: cell 0 is closed-loop, cell 1 is open-loop
	cfg := FuelAdjustmentConfig{
		ZSeries:      "Lambda.LambdaInt",
		LearnedZ:     []float64{4.0, 4.0}, // +4% trim
		Counts:       []int{10, 10},
		CurrentFuel:  []float64{1.00, 1.00},
		TargetLambda: []float64{1.00, 0.85},
		ClosedLoop:   []bool{true, false}, // cell 0 is closed, cell 1 is open
		Smoothing:    1.0,                 // 100% smoothing (direct application)
	}

	res := CalculateFuelAdjustment(cfg)
	if res.UpdatedCells != 1 {
		t.Errorf("expected 1 cell updated, got %d", res.UpdatedCells)
	}
	// Cell 0 (closed-loop) should be updated: 1.00 * (1 + 4/100) = 1.04
	if res.NewFuel[0] != 1.04 {
		t.Errorf("cell 0 new fuel = %v, want 1.04", res.NewFuel[0])
	}
	// Difference map should show +0.04
	if res.Difference[0] != 0.04 {
		t.Errorf("cell 0 delta = %v, want 0.04", res.Difference[0])
	}
	// Cell 1 (open-loop) should remain UNTOUCHED
	if res.NewFuel[1] != 1.00 {
		t.Errorf("cell 1 new fuel = %v, want 1.00 (untouched)", res.NewFuel[1])
	}
	if res.Difference[1] != 0.00 {
		t.Errorf("cell 1 delta = %v, want 0.00", res.Difference[1])
	}
}

func TestCalculateFuelAdjustment_LambdaExternal_OpenLoopOnly(t *testing.T) {
	// 2 cells: cell 0 is closed-loop, cell 1 is open-loop
	// Target Lambda: cell 1 target is 0.80
	// Measured wideband lambda is 0.88 (+10% lean -> ratio 0.88 / 0.80 = 1.10)
	cfg := FuelAdjustmentConfig{
		ZSeries:      "Lambda.External",
		LearnedZ:     []float64{0.88, 0.88},
		Counts:       []int{15, 15},
		CurrentFuel:  []float64{1.00, 1.00},
		TargetLambda: []float64{1.00, 0.80},
		ClosedLoop:   []bool{true, false}, // cell 0 closed, cell 1 open
		Smoothing:    1.0,
	}

	res := CalculateFuelAdjustment(cfg)
	if res.UpdatedCells != 1 {
		t.Errorf("expected 1 cell updated, got %d", res.UpdatedCells)
	}
	// Cell 0 (closed-loop) must be SKIPPED because Lambda.External only updates open-loop cells
	if res.NewFuel[0] != 1.00 {
		t.Errorf("cell 0 (closed-loop) should be untouched with Lambda.External, got %v", res.NewFuel[0])
	}
	// Cell 1 (open-loop) should be updated: 1.00 * (0.88 / 0.80) = 1.10
	if res.NewFuel[1] != 1.10 {
		t.Errorf("cell 1 (open-loop) new fuel = %v, want 1.10", res.NewFuel[1])
	}
	if res.Difference[1] != 0.10 {
		t.Errorf("cell 1 delta = %v, want 0.10", res.Difference[1])
	}
}

func TestCalculateFuelAdjustment_Smoothing(t *testing.T) {
	// With +10% correction ratio and 50% smoothing, expected ratio is 1.05
	cfg := FuelAdjustmentConfig{
		ZSeries:      "Lambda.LambdaInt",
		LearnedZ:     []float64{10.0},
		Counts:       []int{5},
		CurrentFuel:  []float64{1.00},
		TargetLambda: []float64{1.00},
		ClosedLoop:   []bool{true},
		Smoothing:    0.50, // 50%
	}

	res := CalculateFuelAdjustment(cfg)
	if res.NewFuel[0] != 1.05 {
		t.Errorf("smoothed fuel = %v, want 1.05", res.NewFuel[0])
	}
	if res.Difference[0] != 0.05 {
		t.Errorf("smoothed delta = %v, want 0.05", res.Difference[0])
	}
}

func TestCalculateFuelAdjustment_UnhitCellsSkipped(t *testing.T) {
	cfg := FuelAdjustmentConfig{
		ZSeries:      "Lambda.LambdaInt",
		LearnedZ:     []float64{10.0},
		Counts:       []int{0}, // 0 hits!
		CurrentFuel:  []float64{1.00},
		TargetLambda: []float64{1.00},
		ClosedLoop:   []bool{true},
		Smoothing:    1.0,
	}

	res := CalculateFuelAdjustment(cfg)
	if res.UpdatedCells != 0 {
		t.Errorf("unhit cell was updated, wanted 0 updates")
	}
	if res.NewFuel[0] != 1.00 {
		t.Errorf("unhit cell changed to %v, want 1.00", res.NewFuel[0])
	}
}

func TestSerializeT7FuelString(t *testing.T) {
	zData := []float64{1.0, 1.25, 0.85, 1.10}
	str := SerializeT7FuelString(zData, 2, 2)
	// In T7Suite, y=0 is the top row (r=1 in txlogger), starting with '20:0:'
	if !strings.HasPrefix(str, "20:0:0.85:~") {
		t.Errorf("expected string to start with '20:0:0.85:~', got %q", str)
	}
	// Cell (1,0) - top right cell
	if !strings.Contains(str, "1:0:1.10:~") {
		t.Errorf("missing cell (1,0), got %q", str)
	}
	// Cell (0,1) - bottom left cell (r=0 in txlogger)
	if !strings.Contains(str, "0:1:1:~") {
		t.Errorf("missing cell (0,1), got %q", str)
	}
	// Cell (1,1) - bottom right cell
	if !strings.Contains(str, "1:1:1.25:~") {
		t.Errorf("missing cell (1,1), got %q", str)
	}
}

func TestTargetMapNames_EthanolSwitching(t *testing.T) {
	fa := &FuelAdjusterWidget{ethanolPct: 0, targetMapMode: "Auto"}
	fuelSym, regSym := fa.targetMapNames()
	if fuelSym != "BFuelCal.Map" || regSym != "LambdaCal.MaxLoadNormTab" {
		t.Errorf("at 0%% eth: got %s / %s, want BFuelCal.Map / LambdaCal.MaxLoadNormTab", fuelSym, regSym)
	}

	fa.ethanolPct = 50
	fuelSym, regSym = fa.targetMapNames()
	if fuelSym != "BFuelCal.Map" || regSym != "LambdaCal.MaxLoadNormTab" {
		t.Errorf("at 50%% eth: got %s / %s, want BFuelCal.Map / LambdaCal.MaxLoadNormTab", fuelSym, regSym)
	}

	fa.ethanolPct = 55
	fuelSym, regSym = fa.targetMapNames()
	if fuelSym != "BFuelCal.StartMap" || regSym != "LambdaCal.MaxLoadE85Tab" {
		t.Errorf("at 55%% eth: got %s / %s, want BFuelCal.StartMap / LambdaCal.MaxLoadE85Tab", fuelSym, regSym)
	}

	fa.ethanolPct = 85
	fuelSym, regSym = fa.targetMapNames()
	if fuelSym != "BFuelCal.StartMap" || regSym != "LambdaCal.MaxLoadE85Tab" {
		t.Errorf("at 85%% eth: got %s / %s, want BFuelCal.StartMap / LambdaCal.MaxLoadE85Tab", fuelSym, regSym)
	}

	// Explicit override to BFuelCal.Map even at 85%
	fa.targetMapMode = "BFuelCal.Map"
	fuelSym, regSym = fa.targetMapNames()
	if fuelSym != "BFuelCal.Map" || regSym != "LambdaCal.MaxLoadNormTab" {
		t.Errorf("explicit BFuelCal.Map at 85%% eth: got %s / %s, want BFuelCal.Map / LambdaCal.MaxLoadNormTab", fuelSym, regSym)
	}

	// Explicit override to BFuelCal.StartMap even at 0%
	fa.targetMapMode = "BFuelCal.StartMap"
	fa.ethanolPct = 0
	fuelSym, regSym = fa.targetMapNames()
	if fuelSym != "BFuelCal.StartMap" || regSym != "LambdaCal.MaxLoadE85Tab" {
		t.Errorf("explicit BFuelCal.StartMap at 0%% eth: got %s / %s, want BFuelCal.StartMap / LambdaCal.MaxLoadE85Tab", fuelSym, regSym)
	}
}

func TestCalculateFuelAdjustment_FlexFuelDeblend(t *testing.T) {
	// With EU0DF25O E85Cal.X_EthActMinFuel=80 (8.0%) and X_EthActMaxFuel=850 (85.0%):
	// 1. Pump gas at E = 6.7% (<= 8.0%) -> w = 0.0 (100% BFuelCal.Map, zero StartMap blend),
	//    while stoichiometric AFR still scales from 0.0% (14.27).
	if w := EthanolFuelBlendWeight(6.7, 80, 850); w != 0 {
		t.Fatalf("EthanolFuelBlendWeight(6.7%%, 80, 850) = %v, want 0", w)
	}
	if afr := EthanolStoichAFR(6.7); math.Abs(afr-14.27) > 0.01 {
		t.Fatalf("EthanolStoichAFR(6.7%%) = %.3f, want ~14.27", afr)
	}
	cfgPump := FuelAdjustmentConfig{
		ZSeries:      "Lambda.External",
		TargetSymbol: "BFuelCal.Map",
		LearnedZ:     []float64{0.8925}, // +5% lean vs 0.85
		Counts:       []int{20},
		CurrentFuel:  []float64{1.00},
		OtherFuel:    []float64{1.30}, // drastically different StartMap must NOT distort w=0
		EthanolPct:   6.7,
		TargetLambda: []float64{0.85},
		ClosedLoop:   []bool{false},
		Smoothing:    1.0,
	}
	if resPump := CalculateFuelAdjustment(cfgPump); resPump.NewFuel[0] != 1.05 {
		t.Errorf("E=6.7%% (w=0) NewFuel[0] = %v, want 1.05 (100%% BFuelCal.Map)", resPump.NewFuel[0])
	}

	// 2. At E = 15.7% -> w = (157 - 80) / (850 - 80) = 77 / 770 = 0.10:
	// BFuelCal.Map = 1.00, BFuelCal.StartMap = 1.20
	// Current blended fuel = 0.90 * 1.00 + 0.10 * 1.20 = 1.02
	// Target Lambda = 0.85, Learned Lambda = 0.8925 (+5% lean -> correctionRatio = 1.05)
	// Target blended fuel = 1.02 * 1.05 = 1.071
	// BFuelCal.Map_new = (1.071 - 0.10 * 1.20) / 0.90 = 0.951 / 0.90 = 1.05667 -> 1.06
	cfg := FuelAdjustmentConfig{
		ZSeries:      "Lambda.External",
		TargetSymbol: "BFuelCal.Map",
		LearnedZ:     []float64{0.8925},
		Counts:       []int{20},
		CurrentFuel:  []float64{1.00},
		OtherFuel:    []float64{1.20},
		EthanolPct:   15.7, // w = 0.10 under 80..850
		TargetLambda: []float64{0.85},
		ClosedLoop:   []bool{false}, // open-loop cell
		Smoothing:    1.0,
	}

	res := CalculateFuelAdjustment(cfg)
	if res.UpdatedCells != 1 {
		t.Fatalf("expected 1 cell updated, got %d", res.UpdatedCells)
	}
	if res.NewFuel[0] != 1.06 {
		t.Errorf("expected de-blended fuel = 1.06, got %v", res.NewFuel[0])
	}

	// 3. Tuning BFuelCal.StartMap at E = 77.3% -> w = (773 - 80) / 770 = 0.90:
	// Current BFuelCal.Map (OtherFuel) = 1.00, BFuelCal.StartMap (CurrentFuel) = 1.30
	// Current blended fuel = (1 - 0.90)*1.00 + 0.90*1.30 = 1.27
	// Target blended fuel = 1.27 * 1.05 = 1.3335
	// BFuelCal.StartMap_new = (1.3335 - 0.10 * 1.00) / 0.90 = 1.3705 -> 1.37
	cfgStartMap := FuelAdjustmentConfig{
		ZSeries:      "Lambda.External",
		TargetSymbol: "BFuelCal.StartMap",
		LearnedZ:     []float64{0.8925},
		Counts:       []int{20},
		CurrentFuel:  []float64{1.30},
		OtherFuel:    []float64{1.00},
		EthanolPct:   77.3, // w = 0.90 under 80..850
		TargetLambda: []float64{0.85},
		ClosedLoop:   []bool{false},
		Smoothing:    1.0,
	}
	resStartMap := CalculateFuelAdjustment(cfgStartMap)
	if resStartMap.UpdatedCells != 1 {
		t.Fatalf("expected 1 cell updated, got %d", resStartMap.UpdatedCells)
	}
	if resStartMap.NewFuel[0] != 1.37 {
		t.Errorf("expected de-blended StartMap fuel = 1.37, got %v", resStartMap.NewFuel[0])
	}

	// 4. Custom binary calibration bounds (min=100, max=800 -> E=45% gives w=0.50)
	if w := EthanolFuelBlendWeight(45.0, 100, 800); math.Abs(w-0.5) > 1e-9 {
		t.Errorf("EthanolFuelBlendWeight(45%%, 100, 800) = %v, want 0.5", w)
	}
}

func TestEU0DF25OLambdaMaxLoadBlend(t *testing.T) {
	rpm := []float64{2400, 5060}
	norm := []float64{630, 450}
	e85 := []float64{1150, 570}

	// <= 15% ethanol -> X_BlendLambda = 0 -> pure MaxLoadNormTab
	lo := BlendedClosedLoopMaxLoad(rpm, rpm, norm, e85, 6.7, DefaultLambdaBlendEthSP, DefaultLambdaBlendTab)
	if lo[0] != 630 || lo[1] != 450 {
		t.Fatalf("E=6.7%% maxLoad = %v, want [630 450]", lo)
	}

	// 65% ethanol -> X_BlendLambda = 512/1024 = 0.5 -> exact midpoint
	mid := BlendedClosedLoopMaxLoad(rpm, rpm, norm, e85, 65.0, DefaultLambdaBlendEthSP, DefaultLambdaBlendTab)
	if math.Abs(mid[0]-890) > 1e-6 || math.Abs(mid[1]-510) > 1e-6 {
		t.Fatalf("E=65%% maxLoad = %v, want [890 510]", mid)
	}

	// 85% ethanol -> X_BlendLambda = 1024/1024 = 1.0 -> pure MaxLoadE85Tab
	hi := BlendedClosedLoopMaxLoad(rpm, rpm, norm, e85, 85.0, DefaultLambdaBlendEthSP, DefaultLambdaBlendTab)
	if hi[0] != 1150 || hi[1] != 570 {
		t.Fatalf("E=85%% maxLoad = %v, want [1150 570]", hi)
	}
}

func TestAutoTargetLambdaForAxesAndBinTarget(t *testing.T) {
	xAxis := []float64{600, 660, 720, 780, 840, 900, 1050, 1400}
	yAxis := []float64{700, 2400, 3920, 5060, 6200}
	maxLoad := []float64{630, 630, 630, 450, 330}

	got := AutoTargetLambdaForAxesWithMaxLoad(xAxis, yAxis, maxLoad)

	// Anchor rows for 660..1400 mg/c
	wantAnchors := [][]float64{
		{1.000, 0.915, 0.900, 0.885, 0.865, 0.845, 0.815, 0.790}, // 700 RPM (600 <= 630 -> CL)
		{1.000, 0.910, 0.890, 0.870, 0.850, 0.830, 0.800, 0.780}, // 2400 RPM (600 <= 630 -> CL)
		{1.000, 0.900, 0.880, 0.860, 0.840, 0.820, 0.790, 0.770}, // 3920 RPM (600 <= 630 -> CL)
		{0.896, 0.870, 0.850, 0.830, 0.815, 0.800, 0.780, 0.760}, // 5060 RPM (600 > 450 -> tapered: 0.960 - (150/210)*0.090 = 0.896)
		{0.862, 0.840, 0.820, 0.810, 0.800, 0.790, 0.770, 0.750}, // 6200 RPM (600 > 330 -> tapered: 0.960 - (270/330)*0.120 = 0.862)
	}
	for r, wantRow := range wantAnchors {
		for c, want := range wantRow {
			idx := r*len(xAxis) + c
			if math.Abs(got[idx]-want) > 1e-6 {
				t.Errorf("AutoTargetLambda[%.0f RPM, %.0f mg/c] = %.3f, want %.3f", yAxis[r], xAxis[c], got[idx], want)
			}
		}
	}

	// Verify 1050 mg/c Target AFR taper at Stoich = 14.27 (6.7% ethanol)
	stoich := EthanolStoichAFR(6.7)
	wantAFR1050 := map[int]float64{
		1: 11.42, // 2400 RPM: 0.800 * 14.27 = 11.42
		2: 11.27, // 3920 RPM: 0.790 * 14.27 = 11.27
		3: 11.13, // 5060 RPM: 0.780 * 14.27 = 11.13
		4: 10.99, // 6200 RPM: 0.770 * 14.27 = 10.99
	}
	for r, wantAFR := range wantAFR1050 {
		gotAFR := math.Round(got[r*len(xAxis)+6]*stoich*100) / 100
		if math.Abs(gotAFR-wantAFR) > 0.01 {
			t.Errorf("1050 mg/c @ %.0f RPM Target AFR = %.2f, want %.2f", yAxis[r], gotAFR, wantAFR)
		}
	}

	// Verify high-RPM open-loop taper below 660 mg/c (5440-6200 RPM x 360-600 mg/c)
	hiAir := []float64{300, 360, 420, 480, 540, 600, 660}
	hiRpm := []float64{5440, 5820, 6200}
	hiMax := []float64{330, 330, 330}
	hiGot := AutoTargetLambdaForAxesWithMaxLoad(hiAir, hiRpm, hiMax)
	for r, rpm := range hiRpm {
		// 300 mg/c <= 330 -> closed loop 1.000
		if hiGot[r*len(hiAir)+0] != 1.000 {
			t.Errorf("%.0f RPM @ 300 mg/c = %.3f, want 1.000", rpm, hiGot[r*len(hiAir)+0])
		}
		// Strictly monotonically richer from 360 -> 660 mg/c and never 1.000
		prev := 1.000
		for c := 1; c < len(hiAir); c++ {
			v := hiGot[r*len(hiAir)+c]
			if v >= prev {
				t.Errorf("%.0f RPM @ %.0f mg/c = %.3f not strictly richer than previous %.3f", rpm, hiAir[c], v, prev)
			}
			prev = v
		}
	}
	// Check 6200 RPM @ 360 mg/c (~13.54 AFR) and @ 600 mg/c (~12.30 AFR)
	afr6200_360 := math.Round(hiGot[2*len(hiAir)+1]*stoich*100) / 100
	afr6200_600 := math.Round(hiGot[2*len(hiAir)+5]*stoich*100) / 100
	if math.Abs(afr6200_360-13.54) > 0.02 {
		t.Errorf("6200 RPM @ 360 mg/c AFR = %.2f, want ~13.54", afr6200_360)
	}
	if math.Abs(afr6200_600-12.30) > 0.02 {
		t.Errorf("6200 RPM @ 600 mg/c AFR = %.2f, want ~12.30", afr6200_600)
	}

	// Verify mask-only wrapper also produces the 2D table
	mask := []bool{true, false, false, false, false, false, false, false}
	gotMask := AutoTargetLambdaForAxes(xAxis, []float64{2400}, mask)
	for c, want := range wantAnchors[1] {
		if math.Abs(gotMask[c]-want) > 1e-6 {
			t.Errorf("AutoTargetLambdaForAxes(2400 RPM)[%d] = %.3f, want %.3f", c, gotMask[c], want)
		}
	}

	binTgt := BinTargetLambda([]float64{1.00, 1.09, 1.15, 1.20, 1.25, 1.25, 1.25, 1.30}, mask)
	if binTgt[0] != 1.000 {
		t.Errorf("closed-loop BinTargetLambda[0] = %.3f, want 1.000", binTgt[0])
	}
	if math.Abs(binTgt[1]-math.Round((1.0/1.09)*1000)/1000) > 1e-6 {
		t.Errorf("open-loop BinTargetLambda[1] = %.3f, want %.3f", binTgt[1], math.Round((1.0/1.09)*1000)/1000)
	}
}

func TestDefaultTuningSettings_DPdtAndSmoothing(t *testing.T) {
	def := DefaultTuningSettings()
	if def.TransientWindowMS != 200.0 {
		t.Errorf("default TransientWindowMS = %v, want 200.0", def.TransientWindowMS)
	}
	if def.MaxDPdtOL != 0.35 {
		t.Errorf("default MaxDPdtOL = %v, want 0.35", def.MaxDPdtOL)
	}
	if def.MaxDPdtCL != 0.35 {
		t.Errorf("default MaxDPdtCL = %v, want 0.35", def.MaxDPdtCL)
	}
	if def.CellXTolerancePct != 100.0 || def.CellYTolerancePct != 100.0 {
		t.Errorf("default cell tolerances = (%v, %v), want (100, 100)", def.CellXTolerancePct, def.CellYTolerancePct)
	}
}

func TestCalculateFuelAdjustment_BothCLAndOL(t *testing.T) {
	// Cell 0 is closed-loop (+4% LambdaInt -> 1.04)
	// Cell 1 is open-loop (target 0.80, measured 0.88 -> 1.10)
	// Cell 2 is closed-loop with insufficient samples (skipped)
	cfg := FuelAdjustmentConfig{
		UpdateBoth:   true,
		LearnedCL:    []float64{4.0, 9.0, 5.0},
		CountsCL:     []int{20, 20, 2},
		LearnedOL:    []float64{0.95, 0.88, 0.90},
		CountsOL:     []int{20, 10, 10},
		MinSamplesCL: 15,
		MinSamplesOL: 5,
		CurrentFuel:  []float64{1.00, 1.00, 1.00},
		TargetLambda: []float64{1.00, 0.80, 1.00},
		ClosedLoop:   []bool{true, false, true},
		Smoothing:    1.0,
	}

	res := CalculateFuelAdjustment(cfg)
	if res.UpdatedCells != 2 || res.UpdatedCL != 1 || res.UpdatedOL != 1 {
		t.Fatalf("updated = %d (CL=%d, OL=%d), want 2 (CL=1, OL=1)", res.UpdatedCells, res.UpdatedCL, res.UpdatedOL)
	}
	if res.NewFuel[0] != 1.04 {
		t.Errorf("CL cell 0 new fuel = %v, want 1.04", res.NewFuel[0])
	}
	if res.NewFuel[1] != 1.10 {
		t.Errorf("OL cell 1 new fuel = %v, want 1.10", res.NewFuel[1])
	}
	if res.NewFuel[2] != 1.00 {
		t.Errorf("under-sampled CL cell 2 new fuel = %v, want 1.00", res.NewFuel[2])
	}
}

func TestIsOpenLoopSeries_WidebandColumns(t *testing.T) {
	if !IsOpenLoopSeries("Lambda.External") {
		t.Error("expected Lambda.External to be open-loop")
	}
	if !IsOpenLoopSeries("DisplProt.LambdaScanner") {
		t.Error("expected DisplProt.LambdaScanner to be open-loop")
	}
	if !IsOpenLoopSeries("Lambda.ADScanner") {
		t.Error("expected Lambda.ADScanner to be open-loop")
	}
	if IsOpenLoopSeries("Lambda.LambdaInt") {
		t.Error("Lambda.LambdaInt must not be treated as open-loop")
	}
}

func TestPreprocess_SelectedWidebandSeriesLambdaScanner(t *testing.T) {
	// Log has BOTH Lambda.External (0.90) and DisplProt.LambdaScanner (0.82).
	// Selecting DisplProt.LambdaScanner must bin 0.82, not Lambda.External.
	n := 20
	times := make([]float64, n)
	maf := make([]float64, n)
	rpm := make([]float64, n)
	tEng := make([]float64, n)
	tAir := make([]float64, n)
	lamExt := make([]float64, n)
	lamScan := make([]float64, n)
	for i := 0; i < n; i++ {
		times[i] = float64(i) * 0.1
		maf[i] = 900
		rpm[i] = 3920
		tEng[i] = 85
		tAir[i] = 30
		lamExt[i] = 0.90
		lamScan[i] = 0.82
	}
	lf := LogFileData{
		Name:  "scanner_test.csv",
		Times: times,
		N:     n,
		Series: map[string][]float64{
			"MAF.m_AirInlet":          maf,
			"ActualIn.n_Engine":       rpm,
			"ActualIn.T_Engine":       tEng,
			"ActualIn.T_AirInlet":     tAir,
			"Lambda.External":         lamExt,
			"DisplProt.LambdaScanner": lamScan,
		},
	}

	cfg := DefaultTuningSettings()
	cfg.EnableWidebandLagShift = false
	cfg.MinValidSamplesOL = 5

	prepScan := PreprocessAndBinFuelData([]LogFileData{lf}, "DisplProt.LambdaScanner", []float64{900}, []float64{3920}, []bool{false}, 100, 100, cfg, nil)
	if prepScan.ValidCounts[0] != n {
		t.Fatalf("expected %d valid samples for DisplProt.LambdaScanner, got %d", n, prepScan.ValidCounts[0])
	}
	if math.Abs(prepScan.Values[0]-0.82) > 1e-6 {
		t.Errorf("DisplProt.LambdaScanner binned value = %.3f, want 0.820", prepScan.Values[0])
	}

	prepExt := PreprocessAndBinFuelData([]LogFileData{lf}, "Lambda.External", []float64{900}, []float64{3920}, []bool{false}, 100, 100, cfg, nil)
	if math.Abs(prepExt.Values[0]-0.90) > 1e-6 {
		t.Errorf("Lambda.External binned value = %.3f, want 0.900", prepExt.Values[0])
	}
}

func TestFuelAdjusterStandalone_MultiLogBothCLAndOL(t *testing.T) {
	test.NewTempApp(t)

	fa := NewFuelAdjusterWidget(nil, nil)
	if fa.sourceMode != sourceModeBoth {
		t.Fatalf("default sourceMode = %q, want %q", fa.sourceMode, sourceModeBoth)
	}
	if fa.widebandSeries != defaultWidebandSeries {
		t.Fatalf("default widebandSeries = %q, want %q", fa.widebandSeries, defaultWidebandSeries)
	}

	fa.settings.EnableWidebandLagShift = false
	fa.settings.MinValidSamplesCL = 5
	fa.settings.MinValidSamplesOL = 5
	fa.smoothing = 1.0

	// Log 1: Closed-loop cruise at 2400 RPM, 300 mg/c with +6% LambdaInt
	makeLog := func(name string, n int, rpmVal, mafVal, lamIntVal, lamExtVal, lamScanVal, ethVal float64) LogFileData {
		times := make([]float64, n)
		rpm := make([]float64, n)
		maf := make([]float64, n)
		tEng := make([]float64, n)
		tAir := make([]float64, n)
		lamInt := make([]float64, n)
		lamExt := make([]float64, n)
		lamScan := make([]float64, n)
		eth := make([]float64, n)
		for i := 0; i < n; i++ {
			times[i] = float64(i) * 0.1
			rpm[i] = rpmVal
			maf[i] = mafVal
			tEng[i] = 86
			tAir[i] = 28
			lamInt[i] = lamIntVal
			lamExt[i] = lamExtVal
			lamScan[i] = lamScanVal
			eth[i] = ethVal
		}
		return LogFileData{
			Name:  name,
			Times: times,
			N:     n,
			Series: map[string][]float64{
				"ActualIn.n_Engine":       rpm,
				"MAF.m_AirInlet":          maf,
				"ActualIn.T_Engine":       tEng,
				"ActualIn.T_AirInlet":     tAir,
				"Lambda.LambdaInt":        lamInt,
				"Lambda.External":         lamExt,
				"DisplProt.LambdaScanner": lamScan,
				"E85.X_EthanolActual":     eth,
			},
		}
	}

	// Row 5 = 2400 RPM, Col 5 = 300 mg/c (closed-loop)
	// Row 9 = 3920 RPM, Col 15 = 900 mg/c (open-loop, target lambda = 0.820)
	log1 := makeLog("cruise.csv", 10, 2400, 300, 6.0, 1.00, 1.00, 67)
	log2 := makeLog("pull.csv", 10, 3920, 900, 0.0, 0.902, 0.820, 67)
	fa.AddLogFiles(log1, log2)

	if !fa.hasAutoEthanol || math.Abs(fa.ethanolPct-6.7) > 0.1 {
		t.Errorf("auto ethanol = %.1f (has=%v), want 6.7", fa.ethanolPct, fa.hasAutoEthanol)
	}
	if fa.result.UpdatedCL != 1 || fa.result.UpdatedOL != 1 || fa.result.UpdatedCells != 2 {
		t.Fatalf("updated = %d (CL=%d, OL=%d), want 2 (CL=1, OL=1)",
			fa.result.UpdatedCells, fa.result.UpdatedCL, fa.result.UpdatedOL)
	}

	cols := len(fa.xAxis)
	clIdx := 5*cols + 5
	olIdx := 9*cols + 15
	// With auto-detected E=6.7% (<= E85Cal.X_EthActMinFuel=8.0%), EU0DF25O blend weight w = 0.0
	// (100% BFuelCal.Map): CL (+6%) -> 1.06, OL (+10%) -> 1.10.
	if fa.result.NewFuel[clIdx] != 1.06 {
		t.Errorf("CL cell [2400 RPM, 300 mg/c] = %.2f, want 1.06", fa.result.NewFuel[clIdx])
	}
	// OL at 3920 RPM, 900 mg/c: target lambda = 0.820, Lambda.External = 0.902 (+10%):
	if fa.result.NewFuel[olIdx] != 1.10 {
		t.Errorf("OL cell [3920 RPM, 900 mg/c] (Lambda.External) = %.2f, want 1.10", fa.result.NewFuel[olIdx])
	}

	// Switch wideband column to DisplProt.LambdaScanner (0.820 == target 0.820 -> ratio 1.00 -> newFuel = 1.00)
	fa.widebandSelect.SetSelected("DisplProt.LambdaScanner")
	if fa.result.NewFuel[olIdx] != 1.00 {
		t.Errorf("OL cell [3920 RPM, 900 mg/c] (LambdaScanner) = %.2f, want 1.00", fa.result.NewFuel[olIdx])
	}

	// Clear logs cleanly resets updates
	fa.ClearLogs()
	if fa.result.UpdatedCells != 0 {
		t.Errorf("after ClearLogs UpdatedCells = %d, want 0", fa.result.UpdatedCells)
	}
}

func TestAdjustFuelInterpolatesOpenLoopTargetLambda(t *testing.T) {
	xAxis := []float64{1050, 1400}
	yAxis := []float64{3920}
	mask := []bool{false, false}
	curFuel := []float64{1.20, 1.20}
	tgtLam := []float64{0.790, 0.770}
	interpTgt := 0.790 + ((1280.0-1050.0)/(1400.0-1050.0))*(0.770-0.790)

	makeOL := func(lam float64) LogFileData {
		n := 10
		times := make([]float64, n)
		maf := make([]float64, n)
		rpm := make([]float64, n)
		tEng := make([]float64, n)
		tAir := make([]float64, n)
		ext := make([]float64, n)
		for i := 0; i < n; i++ {
			times[i] = float64(i) * 0.1
			maf[i] = 1280
			rpm[i] = 3920
			tEng[i] = 85
			tAir[i] = 28
			ext[i] = lam
		}
		return LogFileData{
			Name: "ol_interp.csv", Times: times, N: n,
			Series: map[string][]float64{
				"MAF.m_AirInlet":      maf,
				"ActualIn.n_Engine":   rpm,
				"ActualIn.T_Engine":   tEng,
				"ActualIn.T_AirInlet": tAir,
				"Lambda.External":     ext,
			},
		}
	}

	cfg := DefaultTuningSettings()
	cfg.EnableWidebandLagShift = false
	cfg.MinValidSamplesOL = 5

	// On-target at 1280 mg/c -> ratio == 1.000 -> delta == 0.00
	prepOK := PreprocessAndBinFuelDataWithTarget([]LogFileData{makeOL(interpTgt)}, "Lambda.External", xAxis, yAxis, mask, 100, 100, cfg, nil, tgtLam)
	if math.Abs(prepOK.CorrectionRatios[1]-1.0) > 1e-6 {
		t.Fatalf("on-target CorrectionRatios[1] = %.6f, want 1.000000", prepOK.CorrectionRatios[1])
	}
	resOK := CalculateFuelAdjustment(FuelAdjustmentConfig{
		ZSeries:      "Lambda.External",
		OLIsRatio:    true,
		LearnedZ:     prepOK.CorrectionRatios,
		Counts:       prepOK.ValidCounts,
		MinSamplesOL: 5,
		CurrentFuel:  curFuel,
		TargetLambda: tgtLam,
		ClosedLoop:   mask,
		Smoothing:    1.0,
	})
	if resOK.Difference[1] != 0 {
		t.Errorf("on-target 1280 mg/c delta = %+.2f, want 0.00", resOK.Difference[1])
	}

	// +5% lean relative to interpolated target -> ratio == 1.05 -> 1.20 * 1.05 = 1.26
	prepLean := PreprocessAndBinFuelDataWithTarget([]LogFileData{makeOL(interpTgt * 1.05)}, "Lambda.External", xAxis, yAxis, mask, 100, 100, cfg, nil, tgtLam)
	resLean := CalculateFuelAdjustment(FuelAdjustmentConfig{
		ZSeries:      "Lambda.External",
		OLIsRatio:    true,
		LearnedZ:     prepLean.CorrectionRatios,
		Counts:       prepLean.ValidCounts,
		MinSamplesOL: 5,
		CurrentFuel:  curFuel,
		TargetLambda: tgtLam,
		ClosedLoop:   mask,
		Smoothing:    1.0,
	})
	if resLean.NewFuel[1] != 1.26 {
		t.Errorf("+5%% lean 1280 mg/c NewFuel[1] = %.2f, want 1.26", resLean.NewFuel[1])
	}
}

func TestAutoTargetLambdaForAxesWithEthanol_PetrolVsE85AndBlend(t *testing.T) {
	xAxis := []float64{600, 660, 720, 780, 840, 900, 1050, 1400}
	yAxis := []float64{700, 2400, 3920, 5060, 6200}
	maxLoadNorm := []float64{630, 630, 630, 450, 330}
	maxLoadE85 := []float64{1150, 1150, 870, 570, 390}

	petrol := AutoTargetLambdaForAxesWithEthanol(xAxis, yAxis, maxLoadNorm, 0.0)
	legacy := AutoTargetLambdaForAxesWithMaxLoad(xAxis, yAxis, maxLoadNorm)
	for i := range petrol {
		if petrol[i] != legacy[i] {
			t.Fatalf("petrol[%d] = %.3f, legacy = %.3f", i, petrol[i], legacy[i])
		}
	}

	e85 := AutoTargetLambdaForAxesWithEthanol(xAxis, yAxis, maxLoadE85, 1.0)
	cols := len(xAxis)
	// At 2400 RPM (r=1), MaxLoadE85 = 1150 -> 600..1050 are closed-loop (1.000), 1400 is E85 open-loop (0.825)
	for c := 0; c <= 6; c++ {
		if e85[1*cols+c] != 1.000 {
			t.Errorf("E85 2400 RPM x %.0f mg/c = %.3f, want 1.000 (CL)", xAxis[c], e85[1*cols+c])
		}
	}
	if math.Abs(e85[1*cols+7]-0.825) > 1e-6 {
		t.Errorf("E85 2400 RPM x 1400 = %.3f, want 0.825", e85[1*cols+7])
	}
	// At 3920 RPM (r=2), MaxLoadE85 = 870 -> 900=0.870, 1050=0.845, 1400=0.815
	if math.Abs(e85[2*cols+5]-0.870) > 1e-6 || math.Abs(e85[2*cols+6]-0.845) > 1e-6 || math.Abs(e85[2*cols+7]-0.815) > 1e-6 {
		t.Errorf("E85 3920 RPM (900/1050/1400) = (%.3f, %.3f, %.3f), want (0.870, 0.845, 0.815)",
			e85[2*cols+5], e85[2*cols+6], e85[2*cols+7])
	}
	// At 6200 RPM (r=4), 1050=0.820, 1400=0.795 (leaner than petrol 0.770/0.750)
	if math.Abs(e85[4*cols+6]-0.820) > 1e-6 || math.Abs(e85[4*cols+7]-0.795) > 1e-6 {
		t.Errorf("E85 6200 RPM (1050/1400) = (%.3f, %.3f), want (0.820, 0.795)",
			e85[4*cols+6], e85[4*cols+7])
	}

	// Mid-blend w=0.50 at 6200 RPM x 1400 -> midpoint of 0.750 and 0.795 = 0.773
	mid := AutoTargetLambdaForAxesWithEthanol(xAxis, yAxis, maxLoadNorm, 0.5)
	wantMid := math.Round(((0.750+0.795)/2.0)*1000) / 1000
	if math.Abs(mid[4*cols+7]-wantMid) > 1e-6 {
		t.Errorf("mid-blend 6200 RPM x 1400 = %.3f, want %.3f", mid[4*cols+7], wantMid)
	}
}

func TestFuelAdjusterEthanolSlider_UpdatesTargetLambdaImmediately(t *testing.T) {
	test.NewTempApp(t)

	fa := NewFuelAdjusterWidget(nil, nil)
	cols := len(fa.xAxis)
	// Locate 2400 RPM (r=5), 6200 RPM (r=15), 900 mg/c (c=15), 1400 mg/c (c=17) in Default axes
	idxOf := func(s []float64, want float64) int {
		for i, v := range s {
			if math.Abs(v-want) < 0.5 {
				return i
			}
		}
		t.Fatalf("value %g not found in axis %v", want, s)
		return -1
	}
	r2400 := idxOf(fa.yAxis, 2400)
	r6200 := idxOf(fa.yAxis, 6200)
	c720 := idxOf(fa.xAxis, 720)
	c900 := idxOf(fa.xAxis, 900)
	c1050 := idxOf(fa.xAxis, 1050)
	cTop := len(fa.xAxis) - 1 // 1300 mg/c in DefaultAirXSP

	// At 0% ethanol (petrol, DefaultClosedLoopMaxLoad=650 @ 2400):
	// 2400x720 is OL 0.890, 2400x900 is OL 0.830, 6200x1050 is 0.770, 6200x1300 is 0.756
	if math.Abs(fa.targetLambda[r2400*cols+c720]-0.890) > 1e-6 {
		t.Fatalf("E0 2400x720 targetLambda = %.3f, want 0.890", fa.targetLambda[r2400*cols+c720])
	}
	if math.Abs(fa.targetLambda[r2400*cols+c900]-0.830) > 1e-6 {
		t.Fatalf("E0 2400x900 targetLambda = %.3f, want 0.830", fa.targetLambda[r2400*cols+c900])
	}
	if math.Abs(fa.targetLambda[r6200*cols+c1050]-0.770) > 1e-6 {
		t.Fatalf("E0 6200x1050 targetLambda = %.3f, want 0.770", fa.targetLambda[r6200*cols+c1050])
	}
	if math.Abs(fa.targetLambda[r6200*cols+cTop]-0.756) > 1e-6 {
		t.Fatalf("E0 6200x1300 targetLambda = %.3f, want 0.756", fa.targetLambda[r6200*cols+cTop])
	}

	// Drag ethanol slider to 85% WITHOUT pressing Reset Target:
	// DefaultClosedLoopMaxLoadE85=750 @ 2400 -> 2400x720 flips to CL (1.000),
	// while 2400x900, 6200x1050, and 6200x1300 shift immediately to the E85 curve.
	fa.ethSlider.SetValue(85.0)
	if fa.targetLambda[r2400*cols+c720] != 1.000 {
		t.Errorf("after dragging slider to E85, 2400x720 targetLambda = %.3f, want 1.000 (CL)", fa.targetLambda[r2400*cols+c720])
	}
	if math.Abs(fa.targetLambda[r2400*cols+c900]-0.880) > 1e-6 {
		t.Errorf("after dragging slider to E85, 2400x900 targetLambda = %.3f, want 0.880 (E85 OL)", fa.targetLambda[r2400*cols+c900])
	}
	if math.Abs(fa.targetLambda[r6200*cols+c1050]-0.820) > 1e-6 {
		t.Errorf("after dragging slider to E85, 6200x1050 targetLambda = %.3f, want 0.820", fa.targetLambda[r6200*cols+c1050])
	}
	if math.Abs(fa.targetLambda[r6200*cols+cTop]-0.802) > 1e-6 {
		t.Errorf("after dragging slider to E85, 6200x1300 targetLambda = %.3f, want 0.802", fa.targetLambda[r6200*cols+cTop])
	}

	// Drag back to 6.7% (below E8 X_EthActMinFuel=80): must return to 100% petrol curve
	fa.ethSlider.SetValue(6.7)
	if math.Abs(fa.targetLambda[r2400*cols+c720]-0.890) > 1e-6 {
		t.Errorf("after dragging slider to E6.7, 2400x720 targetLambda = %.3f, want 0.890", fa.targetLambda[r2400*cols+c720])
	}
	if math.Abs(fa.targetLambda[r2400*cols+c900]-0.830) > 1e-6 {
		t.Errorf("after dragging slider to E6.7, 2400x900 targetLambda = %.3f, want 0.830", fa.targetLambda[r2400*cols+c900])
	}
	if math.Abs(fa.targetLambda[r6200*cols+c1050]-0.770) > 1e-6 {
		t.Errorf("after dragging slider to E6.7, 6200x1050 targetLambda = %.3f, want 0.770", fa.targetLambda[r6200*cols+c1050])
	}

	// Switching Target Map dropdown explicitly to BFuelCal.StartMap (E85) selects E85 curve
	fa.targetMapSelect.SetSelected("BFuelCal.StartMap (E85)")
	if math.Abs(fa.targetLambda[r6200*cols+c1050]-0.820) > 1e-6 {
		t.Errorf("selecting BFuelCal.StartMap (E85) gave 6200x1050 = %.3f, want 0.820", fa.targetLambda[r6200*cols+c1050])
	}
	fa.targetMapSelect.SetSelected("Auto")

	// Manual cell edit is preserved across slider drags until reset
	fa.targetLambda[r6200*cols+c1050] = 0.777
	fa.targetCustomEdited = true
	fa.ethSlider.SetValue(85.0)
	if math.Abs(fa.targetLambda[r6200*cols+c1050]-0.777) > 1e-6 {
		t.Errorf("custom edited cell overwritten on slider drag: got %.3f, want 0.777", fa.targetLambda[r6200*cols+c1050])
	}
}

func TestTargetMapEdit_SingleMultiAndFullSyncNoPanic(t *testing.T) {
	test.NewTempApp(t)

	fa := NewFuelAdjusterWidget(nil, nil)
	stoich := fa.stoichAFR() // 14.65 at E0

	// 1. Single non-zero cell edit via applyTargetCellUpdates (exact MapViewer partialSync payload: len==1 at idx=100)
	fa.applyTargetCellUpdates(100, []float64{12.50})
	if !fa.targetCustomEdited {
		t.Fatal("expected targetCustomEdited=true after single cell edit")
	}
	wantLam := 12.50 / stoich
	if math.Abs(fa.targetLambda[100]-wantLam) > 1e-6 {
		t.Errorf("cell 100 targetLambda = %.5f, want %.5f", fa.targetLambda[100], wantLam)
	}

	// 2. Contiguous multi-cell block edit in Target Lambda mode
	fa.modeSelect.SetSelected("Target Lambda")
	fa.applyTargetCellUpdates(150, []float64{0.81, 0.80, 0.79})
	for off, want := range []float64{0.81, 0.80, 0.79} {
		if math.Abs(fa.targetLambda[150+off]-want) > 1e-6 {
			t.Errorf("cell %d targetLambda = %.4f, want %.4f", 150+off, fa.targetLambda[150+off], want)
		}
	}

	// 3. End-to-end MapViewer keyboard edit (arrow right/up to a non-zero cell, type "0.84", press Enter)
	fa.targetViewer.TypedKey(&fyne.KeyEvent{Name: fyne.KeyRight})
	fa.targetViewer.TypedKey(&fyne.KeyEvent{Name: fyne.KeyUp})
	for _, k := range []fyne.KeyName{"0", ".", "8", "4"} {
		fa.targetViewer.TypedKey(&fyne.KeyEvent{Name: k})
	}
	fa.targetViewer.TypedKey(&fyne.KeyEvent{Name: fyne.KeyReturn})
	// Row 1, Col 1 -> idx = 1*18 + 1 = 19
	if math.Abs(fa.targetLambda[19]-0.84) > 1e-6 {
		t.Errorf("MapViewer keyboard edit cell 19 targetLambda = %.4f, want 0.84", fa.targetLambda[19])
	}

	// 4. Full-sync edit (>60% / >127 cells path via SaveECUFunc) must not nil-panic
	full := make([]float64, len(fa.targetLambda))
	for i := range full {
		full[i] = 0.88
	}
	fa.applyTargetCellUpdates(0, full)
	if math.Abs(fa.targetLambda[len(fa.targetLambda)-1]-0.88) > 1e-6 {
		t.Errorf("full-sync last cell targetLambda = %.4f, want 0.88", fa.targetLambda[len(fa.targetLambda)-1])
	}
}

func TestCalculateFuelAdjustment_WidebandAllUpdatesCLAndOL(t *testing.T) {
	cfg := FuelAdjustmentConfig{
		ZSeries:      "Lambda.External",
		WidebandAll:  true,
		OLIsRatio:    false,
		LearnedZ:     []float64{1.05, 0.88, 1.05},
		Counts:       []int{20, 10, 5}, // cell 2 is CL with < MinSamplesCL (15) -> skipped
		MinSamplesCL: 15,
		MinSamplesOL: 5,
		CurrentFuel:  []float64{1.00, 1.00, 1.00},
		TargetLambda: []float64{1.00, 0.80, 1.00},
		ClosedLoop:   []bool{true, false, true},
		Smoothing:    1.0,
	}

	res := CalculateFuelAdjustment(cfg)
	if res.UpdatedCells != 2 || res.UpdatedCL != 1 || res.UpdatedOL != 1 {
		t.Fatalf("WidebandAll updated = %d (CL=%d, OL=%d), want 2 (CL=1, OL=1)", res.UpdatedCells, res.UpdatedCL, res.UpdatedOL)
	}
	if res.NewFuel[0] != 1.05 {
		t.Errorf("CL cell 0 NewFuel = %.2f, want 1.05", res.NewFuel[0])
	}
	if res.NewFuel[1] != 1.10 {
		t.Errorf("OL cell 1 NewFuel = %.2f, want 1.10", res.NewFuel[1])
	}
	if res.NewFuel[2] != 1.00 {
		t.Errorf("under-sampled CL cell 2 NewFuel = %.2f, want 1.00", res.NewFuel[2])
	}
}

func TestFuelAdjusterWidebandAllMode_EndToEnd(t *testing.T) {
	test.NewTempApp(t)

	fa := NewFuelAdjusterWidget(nil, nil)
	fa.settings.EnableWidebandLagShift = false
	fa.settings.MinValidSamplesCL = 5
	fa.settings.MinValidSamplesOL = 5
	fa.smoothing = 1.0

	// Build a single log with:
	//  - 6 steady rows in CL area (2400 RPM, 300 mg/c): Lambda.External=1.05, Lambda.Status=5 (CL disabled), LambdaInt=0
	//  - 6 steady rows at CL boundary (2400 RPM, 610 mg/c -> nearest col 600 mg/c): Lambda.External=1.00, Lambda.Status=5
	//    (must use CL target 1.000 rather than bleeding adjacent 660 mg/c OL target!)
	//  - 6 steady rows in OL area (3920 RPM, 900 mg/c): Lambda.External=0.902 (+10% lean vs 0.820 target), Lambda.Status=1
	n := 18
	times := make([]float64, n)
	rpm := make([]float64, n)
	maf := make([]float64, n)
	tEng := make([]float64, n)
	tAir := make([]float64, n)
	lamExt := make([]float64, n)
	lamInt := make([]float64, n)
	lamStat := make([]float64, n)
	for i := 0; i < n; i++ {
		times[i] = float64(i) * 0.5
		tEng[i] = 86
		tAir[i] = 26
		switch {
		case i < 6:
			rpm[i], maf[i], lamExt[i], lamStat[i] = 2400, 300, 1.05, 5
		case i < 12:
			rpm[i], maf[i], lamExt[i], lamStat[i] = 2400, 610, 1.00, 5
		default:
			rpm[i], maf[i], lamExt[i], lamStat[i] = 3920, 900, 0.902, 1
		}
	}

	fa.AddLogFiles(LogFileData{
		Name:  "wideband_all.csv",
		Times: times,
		N:     n,
		Series: map[string][]float64{
			"ActualIn.n_Engine":   rpm,
			"MAF.m_AirInlet":      maf,
			"ActualIn.T_Engine":   tEng,
			"ActualIn.T_AirInlet": tAir,
			"Lambda.External":     lamExt,
			"Lambda.LambdaInt":    lamInt,
			"Lambda.Status":       lamStat,
		},
	})

	// Switch to Wideband (CL + OL) mode
	fa.sourceSelect.SetSelected(sourceModeWidebandAll)

	if fa.result.UpdatedCL != 2 || fa.result.UpdatedOL != 1 {
		t.Fatalf("Wideband (CL + OL) updated CL=%d OL=%d, want CL=2 OL=1", fa.result.UpdatedCL, fa.result.UpdatedOL)
	}
	cols := len(fa.xAxis)
	idxOf := func(s []float64, want float64) int {
		for i, v := range s {
			if math.Abs(v-want) < 0.5 {
				return i
			}
		}
		t.Fatalf("value %g not found", want)
		return -1
	}
	r2400 := idxOf(fa.yAxis, 2400)
	r3920 := idxOf(fa.yAxis, 3920)
	c300 := idxOf(fa.xAxis, 300)
	c600 := idxOf(fa.xAxis, 600)
	c900 := idxOf(fa.xAxis, 900)

	if fa.newFuel[r2400*cols+c300] != 1.05 {
		t.Errorf("CL cell 2400x300 NewFuel = %.2f, want 1.05", fa.newFuel[r2400*cols+c300])
	}
	// CL boundary cell (610 mg/c -> col 600) at Lambda=1.00 must stay 1.00 (no OL bleed from 660 mg/c)
	if fa.newFuel[r2400*cols+c600] != 1.00 {
		t.Errorf("CL boundary cell 2400x600 NewFuel = %.2f, want 1.00", fa.newFuel[r2400*cols+c600])
	}
	if fa.newFuel[r3920*cols+c900] != 1.10 {
		t.Errorf("OL cell 3920x900 NewFuel = %.2f, want 1.10", fa.newFuel[r3920*cols+c900])
	}

	// Switching back to Both (CL + OL) ignores Lambda.Status=5 in CL (requires Lambda.Status==0 for LambdaInt)
	fa.sourceSelect.SetSelected(sourceModeBoth)
	if fa.result.UpdatedCL != 0 || fa.result.UpdatedOL != 1 {
		t.Errorf("Both (CL + OL) with Lambda.Status=5 updated CL=%d OL=%d, want CL=0 OL=1", fa.result.UpdatedCL, fa.result.UpdatedOL)
	}
}



