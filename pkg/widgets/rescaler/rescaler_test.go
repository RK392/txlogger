package rescaler

import (
	"math"
	"strings"
	"testing"

	"fyne.io/fyne/v2/test"
	symbol "github.com/roffe/ecusymbol"
)

func eq(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func approxEq(a, b []float64, tol float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if math.Abs(a[i]-b[i]) > tol {
			return false
		}
	}
	return true
}

type fakeRescaleFW struct {
	*symbol.Collection
}

func (f *fakeRescaleFW) Save(string) error    { return nil }
func (f *fakeRescaleFW) VerifyChecksum() error { return nil }

func addTestSym(col *symbol.Collection, name string, addr uint32, typ uint8, cf float64, vals []float64) *symbol.Symbol {
	sym := &symbol.Symbol{
		Name:             name,
		Address:          addr,
		Type:             typ,
		Correctionfactor: cf,
	}
	enc := sym.EncodeFloat64s(vals)
	sym.Length = uint16(len(enc))
	_ = sym.SetData(enc)
	col.Add(sym)
	return sym
}

func TestRescale(t *testing.T) {
	// Surface z(x,y) = x + y on a 2x2 grid, row-major row=Y col=X.
	oldX := []float64{0, 10}
	oldY := []float64{0, 10}
	z := []float64{0, 10, 10, 20}

	// Identity: same axes -> same data.
	if got := Rescale(oldX, oldY, z, oldX, oldY); !eq(got, z) {
		t.Fatalf("identity rescale changed data: %v", got)
	}

	// Add a midpoint X breakpoint: linear surface => exact midpoints.
	newX := []float64{0, 5, 10}
	want := []float64{0, 5, 10, 10, 15, 20}
	if got := Rescale(oldX, oldY, z, newX, oldY); !eq(got, want) {
		t.Fatalf("midpoint rescale = %v, want %v", got, want)
	}

	// Outside the old range clamps to the edge (no extrapolation).
	if got := Rescale(oldX, oldY, z, []float64{-5, 0}, []float64{0, 0})[0]; got != 0 {
		t.Fatalf("clamp below min = %v, want 0", got)
	}
}

func TestRescaleClampVsExtrapolateAndIntegerBounds(t *testing.T) {
	// Linear surface with known edge slope: at X=1050->1300, Z rises 756->839 (+83 over 250 = 0.332/unit).
	oldX := []float64{900, 1050, 1300}
	oldY := []float64{2400, 5060}
	z := []float64{
		700, 756, 839,
		1050, 1148, 1231,
	}
	newX := []float64{900, 1050, 1400}

	// Clamp mode keeps top edge flat at 839 / 1231.
	clamped := RescaleWithMode(oldX, oldY, z, newX, oldY, BoundsClamp)
	if clamped[2] != 839 || clamped[5] != 1231 {
		t.Fatalf("BoundsClamp top col = [%g, %g], want [839, 1231]", clamped[2], clamped[5])
	}

	// Linear Extrapolate extends the 1050->1300 slope (+83 * 350/250 = +116.2) to 1400.
	extrap := RescaleWithMode(oldX, oldY, z, newX, oldY, BoundsExtrapolate)
	want0 := 756.0 + 83.0*(350.0/250.0)   // 872.2
	want1 := 1148.0 + 83.0*(350.0/250.0)  // 1264.2
	if math.Abs(extrap[2]-want0) > 1e-6 || math.Abs(extrap[5]-want1) > 1e-6 {
		t.Fatalf("BoundsExtrapolate top col = [%g, %g], want [%g, %g]", extrap[2], extrap[5], want0, want1)
	}

	// Also verify below-min extrapolation (X=750 below 900 -> 700 - (756-700) = 644).
	extrapLow := RescaleWithMode(oldX, oldY, z, []float64{750, 1050, 1300}, oldY, BoundsExtrapolate)
	if math.Abs(extrapLow[0]-644.0) > 1e-6 {
		t.Fatalf("BoundsExtrapolate below min = %g, want 644", extrapLow[0])
	}

	// Integer bounds protection: steep extrapolation must clamp cleanly to exact
	// representable raw integer limits with zero wraparound on EncodeFloat64s.
	cases := []struct {
		name     string
		typ      uint8
		cf       float64
		zVals    []float64
		newX     []float64
		wantLo   float64
		wantHi   float64
	}{
		{
			name:   "uint8_cf0.01_no_wrap",
			typ:    symbol.CHAR | symbol.KONST,
			cf:     0.01,
			zVals:  []float64{0.20, 2.40},
			newX:   []float64{-100, 100}, // extrapolates far below 0 and far above 2.55
			wantLo: 0.00,
			wantHi: 2.55,
		},
		{
			name:   "int8_cf1_no_wrap",
			typ:    symbol.CHAR | symbol.SIGNED | symbol.KONST,
			cf:     1.0,
			zVals:  []float64{-100, 100},
			newX:   []float64{-100, 100},
			wantLo: -128,
			wantHi: 127,
		},
		{
			name:   "uint16_cf1_no_wrap",
			typ:    symbol.KONST,
			cf:     1.0,
			zVals:  []float64{1000, 60000},
			newX:   []float64{-100, 100},
			wantLo: 0,
			wantHi: 65535,
		},
		{
			name:   "int16_cf0.1_no_wrap",
			typ:    symbol.SIGNED | symbol.KONST,
			cf:     0.1,
			zVals:  []float64{-3000.0, 3000.0},
			newX:   []float64{-100, 100},
			wantLo: -3276.8,
			wantHi: 3276.7,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sym := &symbol.Symbol{Name: "Test." + tc.name, Type: tc.typ, Correctionfactor: tc.cf}
			minV, maxV, ok := SymbolEngineeringBounds(sym)
			if !ok {
				t.Fatalf("SymbolEngineeringBounds returned ok=false")
			}
			if math.Abs(minV-tc.wantLo) > 1e-6 || math.Abs(maxV-tc.wantHi) > 1e-6 {
				t.Fatalf("bounds = [%g, %g], want [%g, %g]", minV, maxV, tc.wantLo, tc.wantHi)
			}

			got, nClamped := RescaleBounded([]float64{0, 10}, []float64{0}, tc.zVals, tc.newX, []float64{0}, BoundsExtrapolate, true, minV, maxV)
			if nClamped != 2 {
				t.Fatalf("clampedCount = %d, want 2 (got=%v)", nClamped, got)
			}
			if math.Abs(got[0]-tc.wantLo) > 1e-6 || math.Abs(got[1]-tc.wantHi) > 1e-6 {
				t.Fatalf("clamped values = %v, want [%g, %g]", got, tc.wantLo, tc.wantHi)
			}

			// Round-trip through ecusymbol encoder/decoder: must not wrap around!
			enc := sym.EncodeFloat64s(got)
			sym.Length = uint16(len(enc))
			dec := sym.BytesToFloat64s(enc)
			if math.Abs(dec[0]-tc.wantLo) > tc.cf || math.Abs(dec[1]-tc.wantHi) > tc.cf {
				t.Fatalf("encoded round-trip wrapped! got=%v, want=[%g, %g]", dec, tc.wantLo, tc.wantHi)
			}
		})
	}
}

func TestDiscoverSiblingsSharedXSharedYAndSingleConsumer(t *testing.T) {
	col := symbol.NewCollection()

	// Shared X & Y family on BFuelCal.AirXSP / BFuelCal.RpmYSP (2x3 for compact test)
	addTestSym(col, "BFuelCal.AirXSP", 0xF071C8, symbol.KONST, 1.0, []float64{900, 1050, 1300})
	addTestSym(col, "BFuelCal.RpmYSP", 0xF071EC, symbol.KONST, 1.0, []float64{2400, 5060})
	addTestSym(col, "BFuelCal.Map", 0xF0720C, symbol.CHAR|symbol.KONST, 0.01, []float64{1.05, 1.15, 1.25, 1.15, 1.25, 1.35})
	addTestSym(col, "BFuelCal.StartMap", 0xF0732C, symbol.CHAR|symbol.KONST, 0.01, []float64{1.00, 1.10, 1.20, 1.10, 1.20, 1.30})
	// Alias at identical address (BFuelCal.E85Map) should be deduplicated
	addTestSym(col, "BFuelCal.E85Map", 0xF0732C, symbol.CHAR|symbol.KONST, 0.01, []float64{1.00, 1.10, 1.20, 1.10, 1.20, 1.30})
	addTestSym(col, "BFuelCal.GasMap", 0xF0B1B2, symbol.CHAR|symbol.KONST, 0.01, []float64{1.05, 1.15, 1.25, 1.15, 1.25, 1.35})
	addTestSym(col, "ExhaustCal.T_Lambda1Map", 0xF07830, symbol.SIGNED|symbol.KONST, 1.0, []float64{950, 1016, 1099, 1080, 1148, 1231})
	// Runtime adaptation arrays sharing BFuelCal.AirXSP / RpmYSP (type 0x21: signed, non-KONST)
	addTestSym(col, "MyrtilosAdap.WBLambda_FFMap", 0xF01EC6, 0x21, 1.0, []float64{1024, 1024, 1024, 1024, 1024, 1024})
	addTestSym(col, "MyrtilosAdap.WBLambda_FeedbackMap", 0xF01C86, 0x21, 0.001, []float64{1, 1, 1, 1, 1, 1})

	// Shared Y-only family: BstKnkCal.MaxAirmass shares BstKnkCal.n_EngYSP (Y-only) with KnkFuelCal.fi_MapMaxOff
	addTestSym(col, "BstKnkCal.OffsetXSP", 0xF03B00, symbol.SIGNED|symbol.KONST, 0.1, []float64{-2.0, 0.0})
	addTestSym(col, "BstKnkCal.n_EngYSP", 0xF03B20, symbol.KONST, 1.0, []float64{2000, 4000})
	addTestSym(col, "BstKnkCal.MaxAirmass", 0xF03B40, symbol.KONST, 1.0, []float64{1000, 1200, 1050, 1250})
	addTestSym(col, "KnkFuelCal.m_AirXSP", 0xF08390, symbol.SIGNED|symbol.KONST, 1.0, []float64{600, 1100})
	addTestSym(col, "KnkFuelCal.fi_MapMaxOff", 0xF08190, symbol.SIGNED|symbol.KONST, 0.1, []float64{-8.0, -6.0, -7.0, -5.0})

	// Single-consumer axes: BoostCal.SetLoadXSP (X-only) & InjAnglCal.AirXSP/RpmYSP
	addTestSym(col, "BoostCal.SetLoadXSP", 0xF05F54, symbol.KONST, 1.0, []float64{900, 1100, 1300})
	addTestSym(col, "BoostCal.n_EngSP", 0xF05EF2, symbol.KONST, 1.0, []float64{2000, 4000})
	addTestSym(col, "BoostCal.RegMap", 0xF05F64, symbol.KONST, 0.1, []float64{50, 60, 70, 55, 65, 75})

	addTestSym(col, "InjAnglCal.AirXSP", 0xF07AD0, symbol.KONST, 1.0, []float64{900, 1200})
	addTestSym(col, "InjAnglCal.RpmYSP", 0xF07AF0, symbol.KONST, 1.0, []float64{2000, 4000})
	addTestSym(col, "InjAnglCal.Map", 0xF07B10, symbol.KONST, 0.1, []float64{450, 480, 460, 490})

	fw := &fakeRescaleFW{Collection: col}

	// 1. BFuelCal.Map should discover 3 calibration siblings (Selected=true) + 2 live adaptation siblings (Selected=false),
	//    deduplicating BFuelCal.E85Map which shares address 0xF0732C with BFuelCal.StartMap.
	bfSibs := DiscoverSiblings(symbol.ECU_T7, fw, "BFuelCal.Map", "BFuelCal.AirXSP", "BFuelCal.RpmYSP")
	if len(bfSibs) != 5 {
		t.Fatalf("BFuelCal.Map siblings = %d (%+v), want 5", len(bfSibs), bfSibs)
	}
	byName := make(map[string]SiblingMap, len(bfSibs))
	for _, s := range bfSibs {
		byName[s.Name] = s
	}
	for _, calName := range []string{"BFuelCal.GasMap", "ExhaustCal.T_Lambda1Map"} {
		s, ok := byName[calName]
		if !ok {
			t.Fatalf("missing calibration sibling %s", calName)
		}
		if s.IsAdaptation || !s.Selected || !s.SharesX || !s.SharesY {
			t.Errorf("sibling %s unexpected flags: %+v", calName, s)
		}
	}
	// Either BFuelCal.E85Map or BFuelCal.StartMap appears once (sorted alphabetically, E85Map comes first when both exist at same addr).
	if _, hasE85 := byName["BFuelCal.E85Map"]; !hasE85 {
		if _, hasStart := byName["BFuelCal.StartMap"]; !hasStart {
			t.Errorf("expected deduplicated StartMap/E85Map sibling")
		}
	}
	for _, adapName := range []string{"MyrtilosAdap.WBLambda_FFMap", "MyrtilosAdap.WBLambda_FeedbackMap"} {
		s, ok := byName[adapName]
		if !ok {
			t.Fatalf("missing adaptation sibling %s", adapName)
		}
		if !s.IsAdaptation || s.Selected {
			t.Errorf("adaptation sibling %s should have IsAdaptation=true, Selected=false; got %+v", adapName, s)
		}
	}
	// Calibration maps must sort before live adaptation tables.
	if bfSibs[0].IsAdaptation || !bfSibs[len(bfSibs)-1].IsAdaptation {
		t.Errorf("expected calibration siblings before adaptation tables, got order: %v", bfSibs)
	}

	// 2. Shared-Y-only discovery: KnkFuelCal.fi_MapMaxOff shares BstKnkCal.n_EngYSP (Y only, NOT X) with BstKnkCal.MaxAirmass.
	yOnlySibs := DiscoverSiblings(symbol.ECU_T7, fw, "BstKnkCal.MaxAirmass", "BstKnkCal.OffsetXSP", "BstKnkCal.n_EngYSP")
	if len(yOnlySibs) != 1 || yOnlySibs[0].Name != "KnkFuelCal.fi_MapMaxOff" {
		t.Fatalf("BstKnkCal.MaxAirmass siblings = %+v, want [KnkFuelCal.fi_MapMaxOff]", yOnlySibs)
	}
	if yOnlySibs[0].SharesX || !yOnlySibs[0].SharesY || yOnlySibs[0].ShareLabel() != "shares Y" {
		t.Errorf("expected Y-only share on KnkFuelCal.fi_MapMaxOff, got %+v", yOnlySibs[0])
	}

	// 3. Shared-X-only discovery: querying BFuelCal.Map with X only (yAxisName="") marks SharesX=true, SharesY=false.
	xOnlySibs := DiscoverSiblings(symbol.ECU_T7, fw, "BFuelCal.Map", "BFuelCal.AirXSP", "")
	if len(xOnlySibs) != 5 {
		t.Fatalf("X-only siblings = %d, want 5", len(xOnlySibs))
	}
	for _, s := range xOnlySibs {
		if !s.SharesX || s.SharesY || s.ShareLabel() != "shares X" {
			t.Errorf("expected X-only share for %s, got %+v", s.Name, s)
		}
	}

	// 4. Single-consumer axes: BoostCal.SetLoadXSP (X-only) and InjAnglCal.AirXSP/RpmYSP return 0 siblings.
	if got := DiscoverSiblings(symbol.ECU_T7, fw, "BoostCal.RegMap", "BoostCal.SetLoadXSP", ""); len(got) != 0 {
		t.Errorf("BoostCal.SetLoadXSP should have 0 siblings, got %+v", got)
	}
	if got := DiscoverSiblings(symbol.ECU_T7, fw, "InjAnglCal.Map", "InjAnglCal.AirXSP", "InjAnglCal.RpmYSP"); len(got) != 0 {
		t.Errorf("InjAnglCal.Map should have 0 siblings, got %+v", got)
	}
}

func TestCoRescaleMixedTypesAndAtomicApply(t *testing.T) {
	col := symbol.NewCollection()
	addTestSym(col, "BFuelCal.AirXSP", 0xF071C8, symbol.KONST, 1.0, []float64{900, 1050, 1300})
	addTestSym(col, "BFuelCal.RpmYSP", 0xF071EC, symbol.KONST, 1.0, []float64{2400, 5060})
	// uint8, cf=0.01
	addTestSym(col, "BFuelCal.Map", 0xF0720C, symbol.CHAR|symbol.KONST, 0.01, []float64{
		1.10, 1.15, 1.25,
		1.20, 1.30, 1.40,
	})
	// int16, cf=1.0 (+83 C across 1050->1300, matching real EU0DF25O ExhaustCal.T_Lambda1Map!)
	addTestSym(col, "ExhaustCal.T_Lambda1Map", 0xF07830, symbol.SIGNED|symbol.KONST, 1.0, []float64{
		950, 1016, 1099,
		1080, 1148, 1231,
	})
	// Runtime adaptation table (unchecked by default -> must remain flat 1024)
	addTestSym(col, "MyrtilosAdap.WBLambda_FFMap", 0xF01EC6, 0x21, 1.0, []float64{
		1024, 1024, 1024,
		1024, 1024, 1024,
	})
	fw := &fakeRescaleFW{Collection: col}

	sibs := DiscoverSiblings(symbol.ECU_T7, fw, "BFuelCal.Map", "BFuelCal.AirXSP", "BFuelCal.RpmYSP")
	if len(sibs) != 2 {
		t.Fatalf("expected 2 siblings, got %d", len(sibs))
	}

	oldX := fw.GetByName("BFuelCal.AirXSP").Float64s()
	oldY := fw.GetByName("BFuelCal.RpmYSP").Float64s()
	oldZ := fw.GetByName("BFuelCal.Map").Float64s()
	newX := []float64{900, 1050, 1400}

	minZ, maxZ, hasB := SymbolEngineeringBounds(fw.GetByName("BFuelCal.Map"))
	newZ, _ := RescaleBounded(oldX, oldY, oldZ, newX, oldY, BoundsExtrapolate, hasB, minZ, maxZ)
	sibRes := ComputeSiblingResults("BFuelCal.AirXSP", "BFuelCal.RpmYSP", newX, oldY, sibs, BoundsExtrapolate)

	if len(sibRes) != 1 || sibRes[0].Name != "ExhaustCal.T_Lambda1Map" {
		t.Fatalf("expected only ExhaustCal.T_Lambda1Map selected, got %+v", sibRes)
	}

	updated, err := ApplyRescaleToFirmware(fw, "BFuelCal.AirXSP", "BFuelCal.RpmYSP", "BFuelCal.Map", newX, oldY, newZ, sibRes)
	if err != nil {
		t.Fatalf("ApplyRescaleToFirmware: %v", err)
	}
	if len(updated) != 2 || updated[0] != "BFuelCal.Map" || updated[1] != "ExhaustCal.T_Lambda1Map" {
		t.Fatalf("updated = %v, want [BFuelCal.Map ExhaustCal.T_Lambda1Map]", updated)
	}

	// Verify axis updated to 1400
	gotX := fw.GetByName("BFuelCal.AirXSP").Float64s()
	if !approxEq(gotX, newX, 1e-6) {
		t.Fatalf("BFuelCal.AirXSP = %v, want %v", gotX, newX)
	}
	// Verify uint8 BFuelCal.Map extrapolated top col: 1.15 + 0.10*(350/250) = 1.29; 1.30 + 0.10*(350/250) = 1.44
	gotBF := fw.GetByName("BFuelCal.Map").Float64s()
	if math.Abs(gotBF[2]-1.29) > 0.011 || math.Abs(gotBF[5]-1.44) > 0.011 {
		t.Fatalf("BFuelCal.Map top col = [%g, %g], want [1.29, 1.44]", gotBF[2], gotBF[5])
	}
	// Verify int16 ExhaustCal.T_Lambda1Map extrapolated top col: 1016 + 83*(350/250) = 1132; 1148 + 83*(350/250) = 1264
	gotEx := fw.GetByName("ExhaustCal.T_Lambda1Map").Float64s()
	if math.Abs(gotEx[2]-1132) > 1.0 || math.Abs(gotEx[5]-1264) > 1.0 {
		t.Fatalf("ExhaustCal.T_Lambda1Map top col = [%g, %g], want [1132, 1264]", gotEx[2], gotEx[5])
	}
	// Verify unchecked MyrtilosAdap.WBLambda_FFMap stayed completely untouched at 1024
	gotFF := fw.GetByName("MyrtilosAdap.WBLambda_FFMap").Float64s()
	for i, v := range gotFF {
		if v != 1024 {
			t.Fatalf("WBLambda_FFMap[%d] = %g, want untouched 1024", i, v)
		}
	}

	// Verify atomic failure leaves firmware unchanged when a staged sibling is missing.
	beforeX := append([]byte(nil), fw.GetByName("BFuelCal.AirXSP").Bytes()...)
	badSib := []SiblingResult{{Name: "NonExistent.Map", NewZ: []float64{1, 2}, Changed: true}}
	if _, err := ApplyRescaleToFirmware(fw, "BFuelCal.AirXSP", "BFuelCal.RpmYSP", "BFuelCal.Map", []float64{900, 1050, 1500}, oldY, newZ, badSib); err == nil {
		t.Fatal("expected error for missing sibling symbol")
	}
	if string(fw.GetByName("BFuelCal.AirXSP").Bytes()) != string(beforeX) {
		t.Fatal("failed ApplyRescaleToFirmware must not mutate BFuelCal.AirXSP")
	}
}

func TestRescalerWidgetSiblingsAndModeToggle(t *testing.T) {
	app := test.NewTempApp(t)
	defer app.Quit()

	var appliedModeZ []float64
	var appliedSibs []SiblingResult

	cfg := &Config{
		Name:       "BFuelCal.Map",
		XLabel:     "BFuelCal.AirXSP",
		YLabel:     "BFuelCal.RpmYSP",
		ZLabel:     "BFuelCal.Map",
		XData:      []float64{900, 1050, 1300},
		YData:      []float64{2400, 5060},
		ZData:      []float64{1.10, 1.15, 1.25, 1.20, 1.30, 1.40},
		XPrecision: 0,
		YPrecision: 0,
		ZPrecision: 2,
		HasBounds:  true,
		MinVal:     0,
		MaxVal:     2.55,
		Siblings: []SiblingMap{
			{
				Name:       "ExhaustCal.T_Lambda1Map",
				XAxisName:  "BFuelCal.AirXSP",
				YAxisName:  "BFuelCal.RpmYSP",
				SharesX:    true,
				SharesY:    true,
				Selected:   true,
				XData:      []float64{900, 1050, 1300},
				YData:      []float64{2400, 5060},
				ZData:      []float64{950, 1016, 1099, 1080, 1148, 1231},
				HasBounds:  true,
				MinVal:     -32768,
				MaxVal:     32767,
			},
			{
				Name:         "MyrtilosAdap.WBLambda_FFMap",
				XAxisName:    "BFuelCal.AirXSP",
				YAxisName:    "BFuelCal.RpmYSP",
				SharesX:      true,
				SharesY:      true,
				IsAdaptation: true,
				Selected:     false,
				XData:        []float64{900, 1050, 1300},
				YData:        []float64{2400, 5060},
				ZData:        []float64{1024, 1024, 1024, 1024, 1024, 1024},
			},
		},
		ApplyWithSiblings: func(newX, newY, newZ []float64, siblings []SiblingResult) error {
			appliedModeZ = append([]float64(nil), newZ...)
			appliedSibs = append([]SiblingResult(nil), siblings...)
			return nil
		},
	}

	r := New(cfg)
	_ = r.CreateRenderer()

	// Edit X axis to extend 1300 -> 1400 in Clamp mode first
	r.xEntry.SetText("900, 1050, 1400")
	r.rescale()
	if math.Abs(r.newZ[2]-1.25) > 1e-6 {
		t.Fatalf("Clamp mode top col = %g, want 1.25", r.newZ[2])
	}

	// Switch to Linear Extrapolate -> preview and sibling results recalculate immediately
	r.modeRadio.SetSelected("Linear Extrapolate")
	if math.Abs(r.newZ[2]-1.29) > 1e-6 {
		t.Fatalf("Linear Extrapolate top col = %g, want 1.29", r.newZ[2])
	}
	if len(r.sibResults) != 1 || math.Abs(r.sibResults[0].NewZ[2]-1132.2) > 0.1 {
		t.Fatalf("unexpected sibling extrapolated result: %+v", r.sibResults)
	}

	// Preview switching to sibling map works cleanly
	r.previewSelect.SetSelected("ExhaustCal.T_Lambda1Map")
	if r.previewTarget != "ExhaustCal.T_Lambda1Map" {
		t.Errorf("previewTarget = %q, want ExhaustCal.T_Lambda1Map", r.previewTarget)
	}

	// Unchecking calibration sibling triggers explicit warning and resets preview to primary map
	r.siblingChecks[0].SetChecked(false)
	if !strings.Contains(r.warningLbl.Text, "ExhaustCal.T_Lambda1Map") || !strings.Contains(r.warningLbl.Text, "Warning:") {
		t.Errorf("expected unchecked sibling warning banner, got %q", r.warningLbl.Text)
	}
	if r.previewTarget != "BFuelCal.Map" {
		t.Errorf("expected previewTarget reset to BFuelCal.Map when sibling unchecked, got %q", r.previewTarget)
	}

	// Re-check calibration sibling and apply
	r.siblingChecks[0].SetChecked(true)
	if err := r.applyNow(); err != nil {
		t.Fatalf("applyNow: %v", err)
	}
	if len(appliedModeZ) != 6 || len(appliedSibs) != 1 || appliedSibs[0].Name != "ExhaustCal.T_Lambda1Map" {
		t.Fatalf("unexpected applied callback args: z=%v sibs=%+v", appliedModeZ, appliedSibs)
	}
}

func TestDiscoverSiblingsIncludesTorqueCalNomCorrMap(t *testing.T) {
	col := symbol.NewCollection()
	xAxis := []float64{200, 600, 1050, 1300}
	yAxis := []float64{1000, 3000, 5000}
	zVals := make([]float64, len(xAxis)*len(yAxis))
	for i := range zVals {
		zVals[i] = float64(50 + i*10)
	}

	addTestSym(col, "TorqueCal.m_AirXSP", 0x2000, symbol.KONST, 1.0, xAxis)
	addTestSym(col, "TorqueCal.n_EngYSP", 0x2100, symbol.KONST, 1.0, yAxis)
	addTestSym(col, "TorqueCal.M_NominalMap", 0x2200, symbol.SIGNED|symbol.KONST, 1.0, zVals)
	addTestSym(col, "TorqueCal.M_NomCorrMap", 0x2400, symbol.SIGNED|symbol.KONST, 1.0, zVals)
	fw := &fakeRescaleFW{Collection: col}

	sibs := DiscoverSiblings(symbol.ECU_T7, fw, "TorqueCal.M_NominalMap", "TorqueCal.m_AirXSP", "TorqueCal.n_EngYSP")
	var found *SiblingMap
	for i := range sibs {
		if sibs[i].Name == "TorqueCal.M_NomCorrMap" {
			found = &sibs[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("DiscoverSiblings did not find TorqueCal.M_NomCorrMap; got %+v", sibs)
	}
	if !found.SharesX || !found.SharesY || !found.Selected || found.IsAdaptation {
		t.Errorf("unexpected TorqueCal.M_NomCorrMap sibling metadata: %+v", *found)
	}
}
