package livetune

import (
	"math"
	"testing"

	"github.com/roffe/txlogger/pkg/widgets/matrixbuilder"
)

// Live Tune corrects RegMap by the gap between the needed duty and the value the
// ECU interpolated, so a load between two columns never rewrites a good map.
func TestLiveBoostProposal_LoadBetweenColumns(t *testing.T) {
	xs := []float64{900, 1000, 1100}
	ys := []float64{3000, 3500}
	cur := []float64{
		13, 27, 40,
		12, 25, 42,
	}
	pull := func(load, errPct float64) []PullSample {
		var out []PullSample
		for i := 0; i <= 100; i++ {
			rpm := 3000 + 5*float64(i)
			out = append(out, PullSample{
				TimeSec: 0.02 * float64(i), RPM: rpm, PedalOut: 100, PressBar: 1.9, HasGear: true, GearCode: 11,
				MAF: load, MAFBoost: load, BoostSetValue: load,
				OutPWMBst: matrixbuilder.Lookup2D(xs, ys, cur, load, rpm) + errPct,
				IFac:      errPct * 10,
			})
		}
		return out
	}
	run := func(load, errPct float64, fold bool) BoostProposal {
		t.Helper()
		p := ComputeLiveBoostProposal(pull(load, errPct), load, xs, ys, cur, DefaultGearGateConfig(),
			matrixbuilder.DefaultTuningSettings(), 1, fold, 3)
		if p.ValidSamples == 0 {
			t.Fatalf("load %v: no valid samples", load)
		}
		return p
	}
	check := func(name string, p BoostProposal, want []float64) {
		t.Helper()
		for i := range want {
			if math.Abs(p.Deltas[i]-want[i]) > 1e-9 {
				t.Errorf("%s: deltas = %v, want %v", name, p.Deltas, want)
				return
			}
		}
	}

	for _, load := range []float64{900, 930, 950, 1000, 1030, 1050, 1070, 1100} {
		check("good map", run(load, 0, false), make([]float64, 6))
	}
	for _, fold := range []bool{false, true} {
		check("on a column", run(1000, 2, fold), []float64{0, 2, 0, 0, 2, 0})
		check("near a column", run(1010, 2, fold), []float64{0, 2, 0, 0, 2, 0})
		check("between columns", run(1050, 2, fold), []float64{0, 2, 2, 0, 2, 2})
		check("step limit", run(1050, 5, fold), []float64{0, 3, 3, 0, 3, 3})
	}
}
