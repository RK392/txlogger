package livetune

import (
	"encoding/json"
	"strings"
	"testing"

	"fyne.io/fyne/v2/test"
	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/tuningpack"
)

func makePIDMockFW() *fakeLiveFW {
	col := symbol.NewCollection()
	add := func(name string, addr uint32, typ uint8, cf float64, vals []float64) {
		s := &symbol.Symbol{Name: name, Address: addr, Type: typ, Correctionfactor: cf}
		enc := s.EncodeFloat64s(vals)
		s.Length = uint16(len(enc))
		_ = s.SetData(enc)
		col.Add(s)
	}
	add("BoostCal.PIDXSP", 0x00F06066, symbol.SIGNED|symbol.KONST, 1.0, DefaultPIDXSP)
	add("BoostCal.PIDYSP", 0x00F06074, symbol.KONST, 1.0, DefaultPIDYSP)
	// ST1_TD04 / NEW4-like aggressive PMap, softer high-RPM IMap, and all-zero DMap.
	pMap := []float64{
		100, 50, 25, 0, 25, 100, 100,
		100, 50, 25, 0, 25, 100, 100,
		100, 50, 25, 0, 25, 50, 100,
		100, 50, 25, 0, 25, 50, 100,
		100, 50, 25, 0, 25, 50, 100,
		100, 50, 25, 0, 25, 50, 100,
		100, 50, 25, 0, 25, 50, 100,
	}
	iMap := []float64{
		5, 15, 10, 5, 0, 0, 0,
		5, 15, 30, 5, 1, 0, 0,
		20, 35, 30, 5, 15, 1, 0,
		20, 35, 30, 5, 15, 8, 3,
		20, 35, 30, 5, 15, 15, 5,
		5, 15, 10, 5, 10, 15, 5,
		5, 15, 10, 5, 10, 15, 5,
	}
	dMap := make([]float64, 49)
	add("BoostCal.PMap", 0x00F06082, symbol.SIGNED|symbol.KONST, 1.0, pMap)
	add("BoostCal.IMap", 0x00F060E4, symbol.SIGNED|symbol.KONST, 1.0, iMap)
	add("BoostCal.DMap", 0x00F06146, symbol.SIGNED|symbol.KONST, 1.0, dMap)
	add("BoostCal.FilterFactor", 0x00F062F0, symbol.KONST, 1.0, []float64{10})
	add("BoostCal.IFacMax", 0x00F06064, symbol.KONST, 1.0, []float64{350})
	add("BoostCal.EnableBoostAdap", 0x00F0629B, symbol.CHAR|symbol.KONST, 1.0, []float64{0})
	return &fakeLiveFW{Collection: col}
}

func makeCleanPullSample(tSec, rpm, setVal, mAir, iFacTenths float64) PIDLogSample {
	return PIDLogSample{
		TimeSec:      tSec,
		FileID:       1,
		Filename:     "synth_boost.csv",
		RPM:          rpm,
		MAFBoost:     mAir,
		SetValue:     setVal,
		HasSetV:      true,
		PedalOut:     100,
		HasPedal:     true,
		PWMPct:       55,
		HasPWM:       true,
		PFac:         (setVal - mAir) * 0.5,
		HasPFac:      true,
		IFac:         iFacTenths,
		HasIFac:      true,
		DFac:         0,
		HasDFac:      true,
		TEngine:      88,
		HasTEng:      true,
		GearCode:     11, // Gear 3 lockup
		HasGear:      true,
		ActiveAirDem: 50,
		HasActiveAirDem: true,
		STPPart:      1,
		HasSTPPart:   true,
		STIPart:      1,
		HasSTIPart:   true,
	}
}

func TestAnalyzeBoostPIDOvershootTrimsPAndSeedsDMap(t *testing.T) {
	fw := makePIDMockFW()
	md, err := LoadPIDMapData(fw)
	if err != nil {
		t.Fatalf("LoadPIDMapData: %v", err)
	}

	// Build a 1.8 s WOT pull around 4000 RPM targeting 1200 mg/c that rises
	// rapidly, overshoots to 1290 mg/c (+90 mg/c), lingers > +30 mg/c for 0.65 s,
	// then settles cleanly with small IFac (+0.5% PWM).
	var samples []PIDLogSample
	mAirSeq := []float64{
		950, 1010, 1080, 1150, 1210, // rapid approach (0.0 .. 0.4s)
		1260, 1290, 1280, 1265, 1255, 1245, 1235, // lingering overshoot (0.5 .. 1.1s, dur=0.6s > 0.55s)
		1215, 1205, 1200, 1198, 1202, 1200, // settled
	}
	for i, mAir := range mAirSeq {
		tSec := float64(i) * 0.10
		rpm := 3850 + float64(i)*15 // centered on 4000 RPM row (row 4)
		samples = append(samples, makeCleanPullSample(tSec, rpm, 1200, mAir, 5.0))
	}

	cfg := DefaultPIDAnalyzerConfig()
	res := AnalyzeBoostPID(md, samples, cfg, DefaultGearGateConfig())
	if res.ValidPulls != 1 {
		t.Fatalf("ValidPulls = %d, want 1 (pulls=%+v)", res.ValidPulls, res.Pulls)
	}
	p := res.Pulls[0]
	if p.Classification != "OVERSHOOT" {
		t.Errorf("pull classification = %q, want OVERSHOOT", p.Classification)
	}
	if p.PeakOvershootMgC < 85 {
		t.Errorf("PeakOvershootMgC = %.1f, want ~90", p.PeakOvershootMgC)
	}
	if p.OvershootDurSec < 0.55 {
		t.Errorf("OvershootDurSec = %.2f, want >= 0.55", p.OvershootDurSec)
	}

	// Row 4 = 4000 RPM, cols: 0=-200, 1=-100, 2=-50, 3=0, 4=+30, 5=+100, 6=+200.
	row4 := 4 * 7
	// Zero column of PMap must stay 0.
	if res.ProposedPMap[row4+3] != 0 {
		t.Errorf("PMap[4000, 0] = %.0f, want 0", res.ProposedPMap[row4+3])
	}
	// Positive PMap (+30, +100, +200) must be trimmed down.
	for _, c := range []int{4, 5, 6} {
		if res.DeltaPMap[row4+c] >= 0 {
			t.Errorf("PMap[4000, col %d] delta = %+.0f, want < 0", c, res.DeltaPMap[row4+c])
		}
	}
	// Slow recovery (>0.55s) should boost negative-side unwind (-50, -100).
	if res.DeltaPMap[row4+2] <= 0 || res.DeltaIMap[row4+2] <= 0 {
		t.Errorf("expected negative -50 P/I recovery boost, got dP=%+.0f dI=%+.0f",
			res.DeltaPMap[row4+2], res.DeltaIMap[row4+2])
	}
	// DMap at 4000 RPM should be seeded > 0 on +30/+100/+200 with Aero shape (+100 > +30 > +200)
	// and strictly 0 on <= 0 columns.
	for c := 0; c <= 3; c++ {
		if res.ProposedDMap[row4+c] != 0 {
			t.Errorf("DMap[4000, col %d] = %.0f, want 0 (LoadDiff <= 0)", c, res.ProposedDMap[row4+c])
		}
	}
	if res.ProposedDMap[row4+5] <= res.ProposedDMap[row4+4] || res.ProposedDMap[row4+4] <= res.ProposedDMap[row4+6] || res.ProposedDMap[row4+6] <= 0 {
		t.Errorf("DMap[4000, +30/+100/+200] = [%.0f, %.0f, %.0f], expected Aero-shaped positive brake (+100 > +30 > +200 > 0)",
			res.ProposedDMap[row4+4], res.ProposedDMap[row4+5], res.ProposedDMap[row4+6])
	}

	// Disabling AllowDMapBraking must keep DMap untouched.
	cfgNoD := cfg
	cfgNoD.AllowDMapBraking = false
	resNoD := AnalyzeBoostPID(md, samples, cfgNoD, DefaultGearGateConfig())
	if resNoD.UpdatedDCells != 0 {
		t.Errorf("UpdatedDCells = %d with AllowDMapBraking=false, want 0", resNoD.UpdatedDCells)
	}
}

func TestAnalyzeBoostPIDHuntingSoftensPAndI(t *testing.T) {
	fw := makePIDMockFW()
	md, _ := LoadPIDMapData(fw)

	// Oscillate around 1100 mg/c at 3000 RPM (row 3): 1145 <-> 1055 (peak-to-peak 90 mg/c, 3 crossings).
	mAirSeq := []float64{
		950, 1050, 1100,
		1145, 1110, 1055, 1095, 1140, 1105, 1060, 1100, 1135, 1070,
	}
	var samples []PIDLogSample
	for i, mAir := range mAirSeq {
		samples = append(samples, makeCleanPullSample(float64(i)*0.10, 3000, 1100, mAir, 10.0))
	}

	res := AnalyzeBoostPID(md, samples, DefaultPIDAnalyzerConfig(), DefaultGearGateConfig())
	if res.ValidPulls != 1 || !res.Pulls[0].Hunting || res.Pulls[0].Classification != "HUNTING" {
		t.Fatalf("expected HUNTING pull, got %+v", res.Pulls)
	}
	row3 := 3 * 7
	// Near-target PMap (-100, -50, +30, +100) and IMap should soften.
	for _, c := range []int{1, 2, 4, 5} {
		if res.DeltaPMap[row3+c] >= 0 {
			t.Errorf("hunting PMap[3000, col %d] delta = %+.0f, want < 0", c, res.DeltaPMap[row3+c])
		}
		if res.DeltaIMap[row3+c] >= 0 {
			t.Errorf("hunting IMap[3000, col %d] delta = %+.0f, want < 0", c, res.DeltaIMap[row3+c])
		}
	}
}

func TestAnalyzeBoostPIDRegMapDeficitGuardVsTrueSluggish(t *testing.T) {
	fw := makePIDMockFW()
	md, _ := LoadPIDMapData(fw)

	// Case A: Persistent +60 mg/c underboost with high IFac (+9.5% PWM) -> REGMAP_DEFICIT, no P/I increase.
	var regDefSamples []PIDLogSample
	for i := 0; i < 16; i++ {
		regDefSamples = append(regDefSamples, makeCleanPullSample(float64(i)*0.10, 4000, 1200, 1140, 95.0))
	}
	resDef := AnalyzeBoostPID(md, regDefSamples, DefaultPIDAnalyzerConfig(), DefaultGearGateConfig())
	if resDef.Pulls[0].Classification != "REGMAP_DEFICIT" || !resDef.Rows[4].RegMapWarn {
		t.Fatalf("expected REGMAP_DEFICIT & RegMapWarn, got pull=%s row=%+v", resDef.Pulls[0].Classification, resDef.Rows[4])
	}
	row4 := 4 * 7
	for c := 4; c <= 6; c++ {
		if resDef.DeltaPMap[row4+c] > 0 || resDef.DeltaIMap[row4+c] > 0 {
			t.Errorf("REGMAP_DEFICIT must not increase P/I at col %d: dP=%+.0f dI=%+.0f", c, resDef.DeltaPMap[row4+c], resDef.DeltaIMap[row4+c])
		}
	}

	// Case B: True sluggish creep (+55 mg/c underboost with small IFac +1.2% PWM, no overshoot, no knock) -> nudge positive IMap up.
	var slugSamples []PIDLogSample
	for i := 0; i < 16; i++ {
		slugSamples = append(slugSamples, makeCleanPullSample(float64(i)*0.10, 4000, 1200, 1145, 12.0))
	}
	resSlug := AnalyzeBoostPID(md, slugSamples, DefaultPIDAnalyzerConfig(), DefaultGearGateConfig())
	if resSlug.Pulls[0].Classification != "SLUGGISH" {
		t.Fatalf("expected SLUGGISH, got %s", resSlug.Pulls[0].Classification)
	}
	if resSlug.DeltaIMap[row4+4] <= 0 || resSlug.DeltaIMap[row4+5] <= 0 {
		t.Errorf("expected positive IMap (+30/+100) nudge for sluggish pull, got dI=[%+.0f, %+.0f]",
			resSlug.DeltaIMap[row4+4], resSlug.DeltaIMap[row4+5])
	}
}

func TestAnalyzeBoostPIDKnockBlocksPositiveIncreasesAndSlipExcluded(t *testing.T) {
	fw := makePIDMockFW()
	md, _ := LoadPIDMapData(fw)

	// Knocked sluggish pull at 4000 RPM -> positive P/I increases must be blocked.
	var knkSlug []PIDLogSample
	for i := 0; i < 15; i++ {
		s := makeCleanPullSample(float64(i)*0.10, 4000, 1200, 1140, 10.0)
		if i >= 6 && i <= 10 {
			s.IgnOff = -2.5
			s.HasIgn = true
		}
		knkSlug = append(knkSlug, s)
	}
	resKnk := AnalyzeBoostPID(md, knkSlug, DefaultPIDAnalyzerConfig(), DefaultGearGateConfig())
	if !resKnk.Pulls[0].KnockDetected {
		t.Fatal("expected KnockDetected=true")
	}
	row4 := 4 * 7
	for c := 4; c <= 6; c++ {
		if resKnk.DeltaPMap[row4+c] > 0 || resKnk.DeltaIMap[row4+c] > 0 {
			t.Errorf("knocked row must block positive P/I increase at col %d: dP=%+.0f dI=%+.0f",
				c, resKnk.DeltaPMap[row4+c], resKnk.DeltaIMap[row4+c])
		}
	}

	// Slip transition (11 -> 7) during WOT pull -> excluded by default.
	var slipSamples []PIDLogSample
	for i := 0; i < 14; i++ {
		s := makeCleanPullSample(float64(i)*0.10, 4000, 1200, 1280, 0)
		if i >= 6 {
			s.GearCode = 7 // unlocked 3rd slip
		}
		slipSamples = append(slipSamples, s)
	}
	resSlip := AnalyzeBoostPID(md, slipSamples, DefaultPIDAnalyzerConfig(), DefaultGearGateConfig())
	if resSlip.TotalPulls != 1 || resSlip.ExcludedPulls != 1 || !resSlip.Pulls[0].Excluded {
		t.Fatalf("expected slip pull to be excluded, got %+v", resSlip.Pulls)
	}
}

func TestPIDAnalyzerCSVLoadPatchRoundTripAndWidget(t *testing.T) {
	csvData := strings.Join([]string{
		"Timestamp,ActualIn.n_Engine,Out.X_AccPedal,MAF.m_AirInletBoost,Boost.SetValue,Out.PWM_BoostCntrl,BoostProt.PFac,BoostProt.IFac,BoostProt.DFac,BoostProt.ST_PPartEnable,BoostProt.ST_IPartEnable,ActualIn.T_Engine,In.X_ActualGear,ECMStat.ST_ActiveAirDem,FCut.CutStatus",
		`"2026-12-23 12:00:00,000",3900,100,980,1200,60,150,5,0,1,1,88,11,50,0`,
		`"2026-12-23 12:00:00,100",3940,100,1060,1200,62,100,6,0,1,1,88,11,50,0`,
		`"2026-12-23 12:00:00,200",3980,100,1160,1200,60,20,6,0,1,1,88,11,50,0`,
		`"2026-12-23 12:00:00,300",4010,100,1245,1200,52,-22,5,0,1,1,88,11,50,0`,
		`"2026-12-23 12:00:00,400",4040,100,1285,1200,48,-42,4,0,1,1,88,11,50,0`,
		`"2026-12-23 12:00:00,500",4070,100,1265,1200,50,-32,3,0,1,1,88,11,50,0`,
		`"2026-12-23 12:00:00,600",4100,100,1235,1200,51,-17,3,0,1,1,88,11,50,0`,
		`"2026-12-23 12:00:00,700",4130,100,1210,1200,52,-5,2,0,1,1,88,11,50,0`,
		`"2026-12-23 12:00:00,800",4160,100,1202,1200,52,-1,2,0,1,1,88,11,50,0`,
		`"2026-12-23 12:00:00,900",4190,100,1199,1200,52,0,2,0,1,1,88,11,50,0`,
	}, "\n")

	samples, err := LoadPIDSamplesFromReader("test_boost.csv", strings.NewReader(csvData), 1)
	if err != nil {
		t.Fatalf("LoadPIDSamplesFromReader: %v", err)
	}
	if len(samples) != 10 {
		t.Fatalf("parsed %d samples, want 10", len(samples))
	}

	fw := makePIDMockFW()
	md, err := LoadPIDMapData(fw)
	if err != nil {
		t.Fatalf("LoadPIDMapData: %v", err)
	}
	res := AnalyzeBoostPID(md, samples, DefaultPIDAnalyzerConfig(), DefaultGearGateConfig())
	if res.ValidPulls != 1 || res.TotalUpdatedCells() == 0 {
		t.Fatalf("expected 1 valid pull with updates, got valid=%d updates=%d", res.ValidPulls, res.TotalUpdatedCells())
	}

	patch, err := BuildPIDAnalyzerPatch(fw, "test_t7.bin", []byte("fakebin"), res)
	if err != nil {
		t.Fatalf("BuildPIDAnalyzerPatch: %v", err)
	}
	rawJSON, err := json.MarshalIndent(patch, "", "  ")
	if err != nil {
		t.Fatalf("marshal patch: %v", err)
	}
	if strings.Contains(string(rawJSON), "000000") || strings.Contains(string(rawJSON), "999999") {
		t.Fatalf("patch JSON contains float noise:\n%s", rawJSON)
	}
	val := tuningpack.ValidatePatch(symbol.ECU_T7, fw, []byte("fakebin"), patch)
	if len(val.Errors) > 0 {
		t.Fatalf("ValidatePatch errors: %v", val.Errors)
	}
	for _, ch := range val.Changes {
		if ch.Rows != 7 || ch.Cols != 7 {
			t.Errorf("validated %s shape = %dx%d, want 7x7", ch.Symbol, ch.Rows, ch.Cols)
		}
	}

	// Verify report formatting produces non-empty diagnostic tables.
	if !strings.Contains(FormatPIDReport(res), "OVERSHOOT") {
		t.Errorf("FormatPIDReport missing OVERSHOOT diagnosis")
	}
	if !strings.Contains(FormatPIDPullsTable(res), "OVERSHOOT") {
		t.Errorf("FormatPIDPullsTable missing OVERSHOOT row")
	}

	// Smoke-test Fyne widget construction & recalculation.
	app := test.NewTempApp(t)
	defer app.Quit()
	w, err := NewPIDAnalyzerWidget(PIDAnalyzerWidgetConfig{
		GetFW:          func() symbol.FirmwareFile { return fw },
		GetBinFilename: func() string { return "test_t7.bin" },
	})
	if err != nil {
		t.Fatalf("NewPIDAnalyzerWidget: %v", err)
	}
	w.AddSamples("test_boost.csv", samples)
	if w.exportPatchBtn.Disabled() || w.applyBinBtn.Disabled() {
		t.Errorf("expected Export/Apply buttons enabled after loading overshoot pull")
	}
}

func TestAnalyzeBoostPIDIgnoresTargetStepDownOnLiftoff(t *testing.T) {
	fw := makePIDMockFW()
	md, _ := LoadPIDMapData(fw)

	// Underboosting pull (1110 vs 1270) that ends with a sudden SetValue drop
	// (1270 -> 940) while physical mAir is still decaying at 1095. Must NOT be
	// misclassified as a +155 mg/c boost overshoot!
	var samples []PIDLogSample
	for i := 0; i < 12; i++ {
		tSec := float64(i) * 0.10
		setVal := 1270.0
		mAir := 1110.0
		if i == 10 {
			setVal = 1100.0
			mAir = 1105.0
		} else if i == 11 {
			setVal = 940.0
			mAir = 1095.0
		}
		samples = append(samples, makeCleanPullSample(tSec, 4800, setVal, mAir, 80.0))
	}

	res := AnalyzeBoostPID(md, samples, DefaultPIDAnalyzerConfig(), DefaultGearGateConfig())
	if res.ValidPulls != 1 {
		t.Fatalf("ValidPulls = %d, want 1", res.ValidPulls)
	}
	if res.Pulls[0].PeakOvershootMgC > 5 {
		t.Errorf("target step-down falsely counted as overshoot: PeakOvershootMgC = %.1f", res.Pulls[0].PeakOvershootMgC)
	}
	if res.Pulls[0].Classification == "OVERSHOOT" {
		t.Errorf("target step-down pull should not be classified as OVERSHOOT")
	}
}
