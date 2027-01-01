package livetune

import (
	"math"
	"testing"

	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/widgets/matrixbuilder"
)

// torqueFW is a binary whose torque tables are made up so every answer can be
// worked out by hand. The map is 3 airmass columns by 2 rpm rows, so reading it
// transposed gives different numbers:
//
//	          300   600  1200 mg/c
//	2000 rpm   80   200   440 Nm
//	4000 rpm  100   240   500 Nm
func torqueFW(torqueMap []float64) *fakeLiveFW {
	col := symbol.NewCollection()
	for i, s := range []struct {
		name string
		vals []float64
	}{
		{"TorqueCal.m_AirXSP", []float64{300, 600, 1200}},
		{"TorqueCal.n_EngYSP", []float64{2000, 4000}},
		{"TorqueCal.M_NominalMap", torqueMap},
		{"TorqueCal.M_ManGearLim", []float64{10, 110, 120, 230, 240, 330}},
		{"TorqueCal.n_Eng5GearSP", []float64{2000, 4000}},
		{"TorqueCal.M_5GearLimTab", []float64{330, 430}},
	} {
		sym := &symbol.Symbol{Name: s.name, Address: 0x00F01000 + uint32(i)*0x100, Type: symbol.KONST, Correctionfactor: 1}
		enc := sym.EncodeFloat64s(s.vals)
		sym.Length = uint16(len(enc))
		_ = sym.SetData(enc)
		col.Add(sym)
	}
	return &fakeLiveFW{Collection: col}
}

var knownTorqueMap = []float64{80, 200, 440, 100, 240, 500}

func TestGearGateTorqueMapFromBin(t *testing.T) {
	g := LoadGearGateFromBin(torqueFW(knownTorqueMap), matrixbuilder.TuningSettings{})
	for _, c := range []struct{ mgc, rpm, want float64 }{
		{300, 2000, 80}, {1200, 2000, 440}, {300, 4000, 100}, {1200, 4000, 500}, // corners
		{900, 2000, 320},                   // between columns
		{600, 3000, 220},                   // between rows
		{900, 3000, 345},                   // between both
		{100, 1000, 80}, {2000, 7000, 500}, // held at the edges
	} {
		if got := g.EstimateTorqueNm(c.mgc, c.rpm); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("torque at %.0f mg/c, %.0f rpm = %v Nm, want %v", c.mgc, c.rpm, got, c.want)
		}
	}

	// A map that does not fit its axes is ignored in favour of the simple estimate.
	bad := LoadGearGateFromBin(torqueFW(knownTorqueMap[:5]), matrixbuilder.TuningSettings{})
	if got := bad.EstimateTorqueNm(620, 3000); math.Abs(got-200) > 1e-9 {
		t.Errorf("fallback estimate = %v Nm, want 620/3.1 = 200", got)
	}
}

func TestGearGateLimitsFromBin(t *testing.T) {
	g := LoadGearGateFromBin(torqueFW(knownTorqueMap), matrixbuilder.TuningSettings{})
	for _, c := range []struct {
		name     string
		gear     int
		mgc, rpm float64
		accept   bool
		ceiling  float64
	}{
		// Lockup: M_5GearLimTab at that rpm, minus the 10 Nm margin.
		{"lockup under, 2000 rpm", 11, 900, 2000, true, 320},  // 320 Nm
		{"lockup over, 2000 rpm", 11, 910, 2000, false, 320},  // 324 Nm
		{"lockup under, 3000 rpm", 12, 900, 3000, true, 370},  // 345 Nm
		{"lockup over, 4000 rpm", 13, 1050, 4000, false, 420}, // 435 Nm
		// Converter open: M_ManGearLim of that gear, which must not be reached.
		{"3rd under", 7, 600, 2000, true, 230},     // 200 Nm
		{"3rd over", 7, 600, 4000, false, 230},     // 240 Nm
		{"4th at limit", 8, 600, 4000, false, 240}, // 240 Nm
		{"5th under", 9, 900, 2000, true, 330},     // 320 Nm
		{"5th over", 9, 900, 3000, false, 330},     // 345 Nm
		{"2nd is always held", 6, 300, 2000, false, 120},
	} {
		r := g.EvaluateSample(SampleGateInput{HasGearChannel: true, GearCode: c.gear, TargetMgC: c.mgc, RPM: c.rpm})
		if r.Accepted != c.accept || math.Abs(r.TorqueCeiling-c.ceiling) > 1e-9 {
			t.Errorf("%s: accepted = %v with limit %v (estimate %v Nm), want %v with limit %v",
				c.name, r.Accepted, r.TorqueCeiling, r.EstimatedNm, c.accept, c.ceiling)
		}
	}
}

func TestGearGateSettingsOverrideBin(t *testing.T) {
	g := LoadGearGateFromBin(torqueFW(knownTorqueMap), matrixbuilder.TuningSettings{
		GearLockupMarginNm:  25,
		FallbackMgCPerNm:    4,
		OverrideMManGearLim: []float64{1, 2, 3, 4, 5, 6},
		OverrideM5GearLimNm: 300,
	})
	if got := g.LockupCeilingNm(3000); got != 275 {
		t.Errorf("lockup ceiling = %v, want 300-25", got)
	}
	if g.MManGearLim[5] != 6 || g.FallbackMgCPerNm != 4 {
		t.Errorf("overrides not applied: %v, %v", g.MManGearLim, g.FallbackMgCPerNm)
	}
}
