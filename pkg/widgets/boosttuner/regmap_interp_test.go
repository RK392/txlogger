package boosttuner

import (
	"math"
	"testing"
)

// A steep map with unequal columns and rows, like a real RegMap above base boost.
var (
	interpX   = []float64{900, 1000, 1100}
	interpY   = []float64{3000, 3500}
	interpMap = []float64{
		13, 27, 40,
		12, 25, 42,
	}
)

// interpPull sweeps rpm at a fixed requested load on a car that needs the map's
// interpolated duty plus errPct, with errPct supplied by the I part.
func interpPull(load, errPct float64, rpmLo, rpmHi float64) regMapInputs {
	const n = 101
	in := regMapInputs{n: n}
	for i := 0; i < n; i++ {
		rpm := rpmLo + (rpmHi-rpmLo)*float64(i)/(n-1)
		reg := bilerp(interpX, interpY, interpMap, load, rpm) * dutyRawPerPct
		in.rpm = append(in.rpm, rpm)
		in.setv = append(in.setv, load)
		in.regCon = append(in.regCon, reg)
		in.pFac = append(in.pFac, 0)
		in.iFac = append(in.iFac, errPct*dutyRawPerPct)
		in.dFac = append(in.dFac, 0)
		in.adap = append(in.adap, 0)
		in.loadDiff = append(in.loadDiff, 0)
		in.pwmCalc = append(in.pwmCalc, reg+errPct*dutyRawPerPct)
		in.pwm2pct = append(in.pwm2pct, 0)
	}
	return in
}

func interpParams(current []float64) regMapParams {
	return regMapParams{
		axisX: interpX, axisY: interpY, cols: 3, rows: 2, current: current,
		onTarget: 30, rpmStab: 150, loadStab: 50,
	}
}

// A map that already gives the right duty must not change, wherever the requested
// load sits between its columns.
func TestLearnRegMap_PerfectMapStays(t *testing.T) {
	for _, load := range []float64{850, 900, 930, 950, 1000, 1030, 1050, 1070, 1100, 1200} {
		learned, _, used, _ := learnRegMap(interpPull(load, 0, 3000, 3500), interpParams(interpMap))
		if used == 0 {
			t.Fatalf("load %v: no samples used", load)
		}
		for i := range learned {
			if math.Abs(learned[i]-interpMap[i]) > 1e-9 {
				t.Errorf("load %v: cell %d = %v, want %v", load, i, learned[i], interpMap[i])
			}
		}
	}
}

// A real error between two columns is fixed at that load in one pass, and
// analysing the same log against the corrected map asks for nothing more.
func TestLearnRegMap_FixesErrorBetweenColumns(t *testing.T) {
	in := interpPull(1050, 4, 3000, 3500)
	learned, _, _, _ := learnRegMap(in, interpParams(interpMap))
	for _, rpm := range []float64{3000, 3250, 3500} {
		want := bilerp(interpX, interpY, interpMap, 1050, rpm) + 4
		if got := bilerp(interpX, interpY, learned, 1050, rpm); math.Abs(got-want) > 1e-9 {
			t.Errorf("rpm %v: duty at 1050 = %v, want %v", rpm, got, want)
		}
	}
	again, _, _, _ := learnRegMap(in, interpParams(learned))
	for i := range again {
		if math.Abs(again[i]-learned[i]) > 1e-9 {
			t.Errorf("second pass moved cell %d from %v to %v", i, learned[i], again[i])
		}
	}
}

// A sample close to one column corrects only that column.
func TestLearnRegMap_NearColumnOnly(t *testing.T) {
	learned, counts, _, _ := learnRegMap(interpPull(1010, 4, 3000, 3000), interpParams(interpMap))
	want := []float64{13, 31, 40, 12, 25, 42}
	for i := range want {
		if math.Abs(learned[i]-want[i]) > 1e-9 {
			t.Errorf("cell %d = %v, want %v", i, learned[i], want[i])
		}
	}
	if counts[1] != 101 || counts[2] != 0 {
		t.Errorf("counts = %v, want 101 at the near column and 0 at the far one", counts)
	}
}
