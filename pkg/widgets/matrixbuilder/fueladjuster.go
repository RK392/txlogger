package matrixbuilder

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/roffe/txlogger/pkg/colors"
	"github.com/roffe/txlogger/pkg/widgets/mapviewer"
)

// Default axes for Trionic 7 BFuelCal.Map and BFuelCal.StartMap (18 columns x 16 rows)
var (
	DefaultAirXSP = []float64{75, 125, 150, 180, 240, 300, 360, 420, 480, 540, 600, 660, 720, 780, 840, 900, 1050, 1300}
	DefaultRpmYSP = []float64{700, 880, 1260, 1640, 2020, 2400, 2780, 3160, 3540, 3920, 4300, 4680, 5060, 5440, 5820, 6200}

	// Reference T7 petrol closed-loop airmass boundary (LambdaCal.MaxLoadNormTab)
	DefaultClosedLoopRpm     = []float64{700, 880, 1260, 1640, 2020, 2400, 2780, 3160, 3540, 3920, 4300, 4680, 5060, 5440, 5820, 6200}
	DefaultClosedLoopMaxLoad = []float64{650, 650, 650, 650, 650, 650, 660, 660, 660, 650, 570, 510, 450, 330, 330, 330}

	// Reference T7 E85 closed-loop airmass boundary (LambdaCal.MaxLoadE85Tab)
	// Higher airmass is permitted in closed-loop on E85 due to lower knock sensitivity and charge cooling.
	DefaultClosedLoopMaxLoadE85 = []float64{750, 750, 750, 750, 750, 750, 780, 780, 780, 750, 680, 620, 550, 450, 450, 450}
)

// Hardcoded default base Target AFR table (18 cols x 16 rows in AFR units, petrol base 14.70).
// Row 0 is 700 RPM, Row 15 is 6200 RPM, aligned with DefaultRpmYSP and T7Suite.
var HardcodedBaseTargetAFR = []float64{
	// Row 0 (700 rpm)
	14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 13.40, 13.20, 13.00, 12.90, 12.70, 12.50, 12.30,
	// Row 1 (880 rpm)
	14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 13.40, 13.20, 13.00, 12.80, 12.60, 12.40, 12.20,
	// Row 2 (1260 rpm)
	14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 13.30, 13.10, 12.90, 12.70, 12.50, 12.30, 12.10,
	// Row 3 (1640 rpm)
	14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 13.20, 13.00, 12.80, 12.60, 12.40, 12.20, 12.00,
	// Row 4 (2020 rpm)
	14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 13.10, 12.90, 12.70, 12.50, 12.30, 12.10, 11.90,
	// Row 5 (2400 rpm)
	14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 13.00, 12.80, 12.60, 12.40, 12.20, 12.00, 11.80,
	// Row 6 (2780 rpm)
	14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 12.90, 12.70, 12.50, 12.30, 12.10, 11.90, 11.70,
	// Row 7 (3160 rpm)
	14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 12.80, 12.60, 12.40, 12.20, 12.00, 11.90, 11.70,
	// Row 8 (3540 rpm)
	14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 12.70, 12.50, 12.30, 12.10, 11.90, 11.70, 11.60,
	// Row 9 (3920 rpm)
	14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 12.60, 12.40, 12.20, 12.00, 11.90, 11.70, 11.50,
	// Row 10 (4300 rpm)
	14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 12.70, 12.50, 12.30, 12.10, 11.90, 11.70, 11.50,
	// Row 11 (4680 rpm)
	14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 12.80, 12.60, 12.40, 12.20, 12.00, 11.80, 11.60,
	// Row 12 (5060 rpm)
	14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 12.90, 12.70, 12.50, 12.30, 12.10, 11.90, 11.70,
	// Row 13 (5440 rpm)
	14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 13.00, 12.80, 12.60, 12.40, 12.20, 12.00, 11.80,
	// Row 14 (5820 rpm)
	14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 13.10, 12.90, 12.70, 12.50, 12.30, 12.10, 11.90,
	// Row 15 (6200 rpm)
	14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 14.70, 13.20, 13.00, 12.80, 12.60, 12.40, 12.20, 12.00,
}

// Default Trionic 7 stoichiometric AFR calibration values (E85Cal.AFR_E00 / 100 and E85Cal.AFR_E85 / 100).
const (
	DefaultAFRE00 = 14.65
	DefaultAFRE85 = 9.84
)

// EthanolStoichAFR returns the Trionic 7 stoichiometric air-fuel ratio for a
// given ethanol percentage (0..85) using default E0/E85 calibration values
// (E0 = 14.65, E85 = 9.84).
func EthanolStoichAFR(ethanolPct float64) float64 {
	return EthanolStoichAFRWithCal(ethanolPct, DefaultAFRE00, DefaultAFRE85)
}

// EthanolStoichAFRWithCal calculates Trionic 7's exact stoichiometric AFR:
// stoich_afr = afr_e00 - (ethanol_pct / 85.0) * (afr_e00 - afr_e85).
func EthanolStoichAFRWithCal(ethanolPct, afrE00, afrE85 float64) float64 {
	if afrE00 <= 0 {
		afrE00 = DefaultAFRE00
	}
	if afrE85 <= 0 {
		afrE85 = DefaultAFRE85
	}
	if ethanolPct < 0 {
		ethanolPct = 0
	}
	if ethanolPct > 85 {
		ethanolPct = 85
	}
	return afrE00 - (ethanolPct/85.0)*(afrE00-afrE85)
}

// loadE85AFRCalibration reads E85Cal.AFR_E00 and E85Cal.AFR_E85 from the loaded
// binary when available, normalizing raw hundredths (e.g. 1465 -> 14.65) and
// falling back to DefaultAFRE00 / DefaultAFRE85.
func loadE85AFRCalibration(updater FuelUpdater) (afrE00, afrE85 float64) {
	afrE00, afrE85 = DefaultAFRE00, DefaultAFRE85
	acc, ok := updater.(SymbolAccessor)
	if !ok || acc == nil {
		return afrE00, afrE85
	}
	normalize := func(v float64) float64 {
		if v > 100.0 {
			return v / 100.0
		}
		return v
	}
	if vals, err := acc.GetSymbolFloat64s("E85Cal.AFR_E00"); err == nil && len(vals) > 0 && vals[0] > 0 {
		if v := normalize(vals[0]); v >= 8.0 && v <= 20.0 {
			afrE00 = v
		}
	}
	if vals, err := acc.GetSymbolFloat64s("E85Cal.AFR_E85"); err == nil && len(vals) > 0 && vals[0] > 0 {
		if v := normalize(vals[0]); v >= 6.0 && v <= 20.0 {
			afrE85 = v
		}
	}
	return afrE00, afrE85
}

// AutoTargetLambdaForAxes computes a fuel-invariant RON95/flex target lambda
// grid anchored to the binary's actual airmass (xAxis) and RPM (yAxis) axes.
// Closed-loop cells (closedLoopMask[idx] == true) target 1.000 lambda; open-loop
// cells taper smoothly across airmass:
//   <=600: 1.00, 660: 0.91, 720: 0.89, 780: 0.87, 840: 0.85,
//   900: 0.83, 1050: 0.80, 1400+: 0.78.
func AutoTargetLambdaForAxes(xAxis, yAxis []float64, closedLoopMask []bool) []float64 {
	airBP := []float64{600, 660, 720, 780, 840, 900, 1050, 1400}
	lamBP := []float64{1.00, 0.91, 0.89, 0.87, 0.85, 0.83, 0.80, 0.78}

	cols, rows := len(xAxis), len(yAxis)
	out := make([]float64, cols*rows)
	for r := 0; r < rows; r++ {
		for c := 0; c < cols; c++ {
			idx := r*cols + c
			if idx < len(closedLoopMask) && closedLoopMask[idx] {
				out[idx] = 1.000
				continue
			}
			lam := Lookup1D(airBP, lamBP, xAxis[c])
			out[idx] = math.Round(lam*1000) / 1000
		}
	}
	return out
}

// BinTargetLambda returns 1 / BFuelCal.Map per cell (clamped to [0.65, 1.05]),
// with closed-loop cells pinned to 1.000 lambda.
func BinTargetLambda(baseFuel []float64, closedLoopMask []bool) []float64 {
	out := make([]float64, len(baseFuel))
	for i, bf := range baseFuel {
		if i < len(closedLoopMask) && closedLoopMask[i] {
			out[i] = 1.000
			continue
		}
		if bf <= 0 {
			out[i] = 1.000
			continue
		}
		lam := 1.0 / bf
		if lam < 0.65 {
			lam = 0.65
		} else if lam > 1.05 {
			lam = 1.05
		}
		out[i] = math.Round(lam*1000) / 1000
	}
	return out
}

// GetDefaultTargetAFR returns a copy of the hardcoded Target AFR map scaled for the given ethanol percentage (2 decimal points).
func GetDefaultTargetAFR(ethanolPct float64) []float64 {
	stoich := EthanolStoichAFR(ethanolPct)
	ratio := stoich / 14.70
	out := make([]float64, len(HardcodedBaseTargetAFR))
	for i, v := range HardcodedBaseTargetAFR {
		out[i] = math.Round(v*ratio*100) / 100
	}
	return out
}

// GetDefaultTargetLambda returns the hardcoded baseline in Lambda units (AFR / 14.70) (3 decimal points).
func GetDefaultTargetLambda() []float64 {
	out := make([]float64, len(HardcodedBaseTargetAFR))
	for i, v := range HardcodedBaseTargetAFR {
		out[i] = math.Round((v/14.70)*1000) / 1000
	}
	return out
}

// Lookup1D performs clamped linear interpolation of ys over xs at point x.
func Lookup1D(xs, ys []float64, x float64) float64 {
	n := len(xs)
	if n == 0 || len(ys) != n {
		return 0
	}
	if x <= xs[0] {
		return ys[0]
	}
	if x >= xs[n-1] {
		return ys[n-1]
	}
	for i := 0; i < n-1; i++ {
		if x >= xs[i] && x <= xs[i+1] {
			span := xs[i+1] - xs[i]
			if span == 0 {
				return ys[i]
			}
			frac := (x - xs[i]) / span
			return ys[i] + frac*(ys[i+1]-ys[i])
		}
	}
	return ys[n-1]
}

// GetClosedLoopMask returns a bool slice (row-major: r*cols + c) flagging whether each cell
// is in closed loop (airmass <= maxLoad at that row's RPM).
func GetClosedLoopMask(xData, yData, limitRpm, limitMaxLoad []float64) []bool {
	mask := make([]bool, len(xData)*len(yData))
	for r, rpm := range yData {
		maxAir := Lookup1D(limitRpm, limitMaxLoad, rpm)
		for c, air := range xData {
			mask[r*len(xData)+c] = air <= maxAir
		}
	}
	return mask
}

// FuelAdjustmentConfig holds all inputs needed to calculate the updated fuel map.
type FuelAdjustmentConfig struct {
	ZSeries               string    // "Lambda.LambdaInt" or "Lambda.External"
	TargetSymbol          string    // "BFuelCal.Map" or "BFuelCal.StartMap" (optional, defaults by EthanolPct)
	LearnedZ              []float64 // MatrixBuilder learned values (same length as CurrentFuel)
	Counts                []int     // MatrixBuilder sample counts per cell
	MinSamples            int       // Minimum valid samples fallback when MinSamplesCL/OL <= 0
	MinSamplesCL          int       // Minimum valid samples required per closed-loop cell
	MinSamplesOL          int       // Minimum valid samples required per open-loop cell
	CurrentFuel           []float64 // Base fuel map values (BFuelCal.Map or BFuelCal.StartMap)
	OtherFuel             []float64 // Complementary fuel map (StartMap when tuning Map, or Map when tuning StartMap)
	EthanolPct            float64   // Flex fuel ethanol percentage (0..85)
	TargetLambda          []float64 // Target lambda values (per cell)
	ClosedLoop            []bool    // true = closed loop, false = open loop
	Smoothing             float64   // 0.0 .. 1.0 (e.g. 0.5 for 50%)
	ProtectHighRPMThermal bool      // skip OL cells at 360-600 mg/c > 4300 RPM when target lambda is 1.000
	XData                 []float64 // Airmass axis breakpoints (mg/c)
	YData                 []float64 // RPM axis breakpoints
}

// FuelAdjustmentResult contains the computed new fuel map and adjustment statistics.
type FuelAdjustmentResult struct {
	NewFuel      []float64
	Difference   []float64
	UpdatedCells int
	SkippedCells int
	MinDelta     float64
	MaxDelta     float64
	AvgDelta     float64
}

// IsClosedLoopSeries returns true if series is a closed-loop trim series (Lambda.LambdaInt).
func IsClosedLoopSeries(s string) bool {
	lower := strings.ToLower(s)
	return strings.Contains(lower, "lambdaint")
}

// IsOpenLoopSeries returns true if series is an external wideband sensor (Lambda.External).
func IsOpenLoopSeries(s string) bool {
	lower := strings.ToLower(s)
	return strings.Contains(lower, "external") || strings.Contains(lower, "wbl")
}

// CalculateFuelAdjustment calculates the new fuel map:
// - If Lambda.LambdaInt is evaluated: ONLY closed loop cells are updated.
// - If Lambda.External is evaluated: ONLY open loop cells are updated.
// - Takes into account the Biopower flexfuel blend ((1-w)*Map + w*StartMap) to de-blend corrections.
func CalculateFuelAdjustment(cfg FuelAdjustmentConfig) FuelAdjustmentResult {
	n := len(cfg.CurrentFuel)
	res := FuelAdjustmentResult{
		NewFuel:    make([]float64, n),
		Difference: make([]float64, n),
	}
	copy(res.NewFuel, cfg.CurrentFuel)

	isLambdaInt := IsClosedLoopSeries(cfg.ZSeries)
	isExternal := IsOpenLoopSeries(cfg.ZSeries)

	minSamplesCL := cfg.MinSamplesCL
	if minSamplesCL <= 0 {
		minSamplesCL = cfg.MinSamples
	}
	if minSamplesCL <= 0 {
		minSamplesCL = 1
	}
	minSamplesOL := cfg.MinSamplesOL
	if minSamplesOL <= 0 {
		minSamplesOL = cfg.MinSamples
	}
	if minSamplesOL <= 0 {
		minSamplesOL = 1
	}

	var totalDelta float64
	first := true

	for i := 0; i < n; i++ {
		isClosed := false
		if i < len(cfg.ClosedLoop) {
			isClosed = cfg.ClosedLoop[i]
		}

		reqSamples := minSamplesOL
		if isClosed {
			reqSamples = minSamplesCL
		}

		// Only cells meeting the minimum valid sample threshold can be updated
		if i >= len(cfg.Counts) || cfg.Counts[i] < reqSamples {
			res.SkippedCells++
			continue
		}

		// Core rule:
		// Lambda.LambdaInt -> update ONLY closed loop cells
		// Lambda.External -> update ONLY open loop cells
		if isLambdaInt && !isClosed {
			res.SkippedCells++
			continue
		}
		if isExternal && isClosed {
			res.SkippedCells++
			continue
		}

		// Optional safety guardrail: protect stock high-RPM open-loop thermal enrichment
		// (360-600 mg/c above 4300 RPM) when target lambda is 1.000.
		if cfg.ProtectHighRPMThermal && !isClosed && len(cfg.XData) > 0 && len(cfg.YData) > 0 {
			cols := len(cfg.XData)
			c := i % cols
			r := i / cols
			if c < len(cfg.XData) && r < len(cfg.YData) {
				air := cfg.XData[c]
				rpm := cfg.YData[r]
				tgtLam := 1.00
				if i < len(cfg.TargetLambda) && cfg.TargetLambda[i] > 0 {
					tgtLam = cfg.TargetLambda[i]
				}
				if air >= 360 && air <= 600 && rpm > 4300 && math.Abs(tgtLam-1.0) < 0.005 {
					res.SkippedCells++
					continue
				}
			}
		}

		curFuel := cfg.CurrentFuel[i]
		learned := cfg.LearnedZ[i]
		var correctionRatio float64

		if isLambdaInt {
			// LambdaInt is short-term trim in % (e.g. +3.5 means +3.5%)
			trim := learned
			correctionRatio = 1.0 + (trim / 100.0)
		} else if isExternal {
			// External is actual measured lambda (e.g. 0.85)
			if learned <= 0 {
				res.SkippedCells++
				continue
			}
			tgtLam := 1.00
			if i < len(cfg.TargetLambda) && cfg.TargetLambda[i] > 0 {
				tgtLam = cfg.TargetLambda[i]
			}
			correctionRatio = learned / tgtLam
		} else {
			res.SkippedCells++
			continue
		}

		// Apply smoothing
		smoothing := cfg.Smoothing
		if smoothing < 0 {
			smoothing = 0
		} else if smoothing > 1 {
			smoothing = 1
		}
		smoothedRatio := 1.0 + (correctionRatio-1.0)*smoothing

		// Biopower Flexfuel blend weighting:
		// w = ethanolPct / 85.0
		// In Trionic 7, injected fuel is a blend: (1 - w)*BFuelCal.Map + w*BFuelCal.StartMap
		w := cfg.EthanolPct / 85.0
		if w < 0 {
			w = 0
		} else if w > 1 {
			w = 1
		}

		otherVal := curFuel
		if i < len(cfg.OtherFuel) && cfg.OtherFuel[i] > 0 {
			otherVal = cfg.OtherFuel[i]
		}

		isStartMap := (cfg.TargetSymbol == "BFuelCal.StartMap") || (cfg.TargetSymbol == "" && cfg.EthanolPct >= 55.0)

		var newFuel float64
		if isStartMap {
			// Tuning BFuelCal.StartMap (E85 table). Weight on StartMap is w.
			if w < 0.05 {
				newFuel = curFuel * smoothedRatio
			} else {
				currentBlended := (1.0-w)*otherVal + w*curFuel
				targetBlended := currentBlended * smoothedRatio
				newFuel = (targetBlended - (1.0-w)*otherVal) / w
			}
		} else {
			// Tuning BFuelCal.Map (petrol table). Weight on Map is (1 - w).
			if (1.0 - w) < 0.05 {
				newFuel = curFuel * smoothedRatio
			} else {
				currentBlended := (1.0-w)*curFuel + w*otherVal
				targetBlended := currentBlended * smoothedRatio
				newFuel = (targetBlended - w*otherVal) / (1.0 - w)
			}
		}

		if newFuel < 0.10 {
			newFuel = 0.10
		}
		newFuel = math.Round(newFuel*100) / 100

		delta := newFuel - curFuel
		res.NewFuel[i] = newFuel
		res.Difference[i] = math.Round(delta*100) / 100
		res.UpdatedCells++
		totalDelta += math.Abs(delta)

		if first {
			res.MinDelta = delta
			res.MaxDelta = delta
			first = false
		} else {
			if delta < res.MinDelta {
				res.MinDelta = delta
			}
			if delta > res.MaxDelta {
				res.MaxDelta = delta
			}
		}
	}

	for i := range res.Difference {
		res.Difference[i] = math.Round((res.NewFuel[i]-cfg.CurrentFuel[i])*100) / 100
	}

	if res.UpdatedCells > 0 {
		res.AvgDelta = totalDelta / float64(res.UpdatedCells)
	}

	return res
}

// SerializeT7FuelString serializes map data into the T7Suite clipboard string format:
// "20:0:val:~1:0:val:~...x:y:val:~"
// In T7Suite, Y-axis coordinates start at 0 for the highest RPM (6200) down to rows-1 for lowest RPM (700).
// In txlogger, row 0 is 700 RPM and row rows-1 is 6200 RPM.
// Therefore, T7Suite y = (rows - 1) - r.
func SerializeT7FuelString(zData []float64, cols, rows int) string {
	tokens := make([]string, 0, len(zData))
	for y := 0; y < rows; y++ {
		r := (rows - 1) - y // map T7Suite y (top=0) to txlogger row r (bottom=0)
		for c := 0; c < cols; c++ {
			idx := r*cols + c
			if idx >= len(zData) {
				continue
			}
			val := zData[idx]
			outX := c
			if y == 0 && c == 0 {
				outX = 20
			}
			var valStr string
			if val == math.Trunc(val) {
				valStr = strconv.Itoa(int(val))
			} else {
				valStr = strconv.FormatFloat(val, 'f', 2, 64)
			}
			tokens = append(tokens, fmt.Sprintf("%d:%d:%s", outX, y, valStr))
		}
	}
	return strings.Join(tokens, ":~") + ":~"
}

// FuelUpdater is the interface provided by MainWindow to read/update BFuelCal maps and closed loop regions.
type FuelUpdater interface {
	GetFuelMap(symbolName string) (xData, yData, zData []float64, err error)
	GetClosedLoopRegion(regionSymbol string, xData, yData []float64) []bool
	UpdateFuelMap(symbolName string, zData []float64) error
	Log(msg string)
}

// FuelAdjusterWidget is the interactive UI component to tune BFuelCal maps using MatrixBuilder results.
type FuelAdjusterWidget struct {
	widget.BaseWidget
	mb      *MatrixBuilder
	updater FuelUpdater

	ethanolPct     float64
	autoEthanolPct float64
	hasAutoEthanol bool
	ethanolManual  bool
	afrE00         float64
	afrE85         float64
	smoothing      float64
	targetMode     string // "Target AFR", "Target Lambda", "Match Bin Target (1 / BFuelCal.Map)"
	targetMapMode  string // "Auto", "BFuelCal.Map", "BFuelCal.StartMap"

	xAxis        []float64 // active BFuelCal.AirXSP from loaded binary (or DefaultAirXSP)
	yAxis        []float64 // active BFuelCal.RpmYSP from loaded binary (or DefaultRpmYSP)
	targetAFR    []float64 // base target AFR values (petrol 14.70 base, kept synced with targetLambda)
	targetLambda []float64 // normalized target lambda values (fuel-invariant)
	displayedZ   []float64 // values currently shown in targetViewer (AFR or Lambda)
	newFuel      []float64
	difference   []float64
	result       FuelAdjustmentResult
	settings     TuningSettings
	preprocessed PreprocessedFuelGrid

	// UI controls
	modeSelect         *widget.Select
	targetMapSelect    *widget.Select
	targetMapLbl       *widget.Label
	ethSlider          *widget.Slider
	ethLabel           *widget.Label
	smoothSlider       *widget.Slider
	smoothLabel        *widget.Label
	ruleBadge          *widget.Label
	warningBadge       *widget.Label
	statsLabel         *widget.Label
	rejectSummaryLabel *widget.Label
	cellInfoLabel      *widget.Label
	statusLabel        *widget.Label
	applyBtn           *widget.Button

	targetViewer     *mapviewer.MapViewer
	previewViewer    *mapviewer.MapViewer
	diffViewer       *mapviewer.MapViewer
	injectorAnalyzer *InjectorAnalyzerWidget
	tabContainer     *container.AppTabs

	content fyne.CanvasObject
}

// NewFuelAdjusterWidget creates a new fuel adjuster interface.
func NewFuelAdjusterWidget(mb *MatrixBuilder, updater FuelUpdater) *FuelAdjusterWidget {
	settings := LoadTuningSettings()
	if mb != nil {
		settings = mb.TuningSettings()
	}
	afrE00, afrE85 := loadE85AFRCalibration(updater)
	ethPct := 0.0
	autoEth := 0.0
	hasAuto := false
	if mb != nil {
		if pct, ok := ExtractEthanolPctFromLogs(mb.LogFiles()); ok {
			ethPct = pct
			autoEth = pct
			hasAuto = true
		}
	}
	fa := &FuelAdjusterWidget{
		mb:             mb,
		updater:        updater,
		ethanolPct:     ethPct,
		autoEthanolPct: autoEth,
		hasAutoEthanol: hasAuto,
		afrE00:         afrE00,
		afrE85:         afrE85,
		smoothing:      0.50,
		targetMode:     "Target AFR",
		targetMapMode:  "Auto",
		settings:       settings,
	}
	fuelSym, regionSym := fa.targetMapNames()
	xData, yData, _ := fa.getBaseFuelMap(fuelSym)
	fa.xAxis = xData
	fa.yAxis = yData
	initMask := fa.getClosedLoopMask(regionSym, xData, yData)
	fa.resetAutoTarget(xData, yData, initMask)

	fa.ExtendBaseWidget(fa)
	fa.buildUI()
	fa.recalculate()
	return fa
}

func (fa *FuelAdjusterWidget) resetAutoTarget(xData, yData []float64, mask []bool) {
	fa.targetLambda = AutoTargetLambdaForAxes(xData, yData, mask)
	fa.targetAFR = make([]float64, len(fa.targetLambda))
	for i, lam := range fa.targetLambda {
		fa.targetAFR[i] = lam * 14.70
	}
}

func (fa *FuelAdjusterWidget) stoichAFR() float64 {
	return EthanolStoichAFRWithCal(fa.ethanolPct, fa.afrE00, fa.afrE85)
}

func (fa *FuelAdjusterWidget) formatEthanolLabel() string {
	stoich := fa.stoichAFR()
	if fa.hasAutoEthanol && !fa.ethanolManual {
		return fmt.Sprintf("%.1f%% (Stoich: %.2f) (Auto from log: %.1f%%)", fa.ethanolPct, stoich, fa.autoEthanolPct)
	}
	return fmt.Sprintf("%.1f%% (Stoich: %.2f)", fa.ethanolPct, stoich)
}

func (fa *FuelAdjusterWidget) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(fa.content)
}

func (fa *FuelAdjusterWidget) targetMapNames() (fuelSymbol, regionSymbol string) {
	if fa.targetMapMode == "BFuelCal.StartMap" {
		return "BFuelCal.StartMap", "LambdaCal.MaxLoadE85Tab"
	}
	if fa.targetMapMode == "BFuelCal.Map" {
		return "BFuelCal.Map", "LambdaCal.MaxLoadNormTab"
	}
	// "Auto" mode: switch to BFuelCal.StartMap at 55% or higher
	if fa.ethanolPct >= 55.0 {
		return "BFuelCal.StartMap", "LambdaCal.MaxLoadE85Tab"
	}
	return "BFuelCal.Map", "LambdaCal.MaxLoadNormTab"
}

func (fa *FuelAdjusterWidget) buildUI() {
	// Mode selector: Target AFR vs. Target Lambda vs. Match Bin Target (1 / BFuelCal.Map)
	fa.modeSelect = widget.NewSelect([]string{"Target AFR", "Target Lambda", "Match Bin Target (1 / BFuelCal.Map)"}, func(s string) {
		fa.targetMode = s
		if s == "Match Bin Target (1 / BFuelCal.Map)" {
			fuelSym, regionSym := fa.targetMapNames()
			xData, yData, baseZ := fa.getBaseFuelMap(fuelSym)
			mask := fa.getClosedLoopMask(regionSym, xData, yData)
			fa.targetLambda = BinTargetLambda(baseZ, mask)
			fa.targetAFR = make([]float64, len(fa.targetLambda))
			for i, lam := range fa.targetLambda {
				fa.targetAFR[i] = lam * 14.70
			}
		}
		fa.updateTargetViewerDisplay()
		fa.recalculate()
	})
	fa.modeSelect.Selected = "Target AFR"

	// Target Map dropdown: Auto vs explicit BFuelCal.Map vs BFuelCal.StartMap
	fa.targetMapSelect = widget.NewSelect([]string{"Auto", "BFuelCal.Map (Petrol)", "BFuelCal.StartMap (E85)"}, func(s string) {
		switch s {
		case "BFuelCal.Map (Petrol)":
			fa.targetMapMode = "BFuelCal.Map"
		case "BFuelCal.StartMap (E85)":
			fa.targetMapMode = "BFuelCal.StartMap"
		default:
			fa.targetMapMode = "Auto"
		}
		fuelSymbol, _ := fa.targetMapNames()
		fa.targetMapLbl.SetText("Target: " + fuelSymbol)
		if fa.applyBtn != nil {
			fa.applyBtn.SetText("Apply to " + fuelSymbol)
		}
		fa.recalculate()
	})
	fa.targetMapSelect.Selected = "Auto"

	// Target Map label (e.g. BFuelCal.Map vs BFuelCal.StartMap)
	fa.targetMapLbl = widget.NewLabelWithStyle("Target: BFuelCal.Map", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

	// Ethanol slider (0..85%) with 0.1% precision
	fa.ethLabel = widget.NewLabel(fa.formatEthanolLabel())
	fa.ethSlider = widget.NewSlider(0, 85)
	fa.ethSlider.Step = 0.1
	fa.ethSlider.SetValue(fa.ethanolPct)
	fa.ethSlider.OnChanged = func(val float64) {
		fa.ethanolPct = math.Round(val*10) / 10
		fa.ethanolManual = !(fa.hasAutoEthanol && math.Abs(fa.ethanolPct-fa.autoEthanolPct) < 0.05)
		fa.ethLabel.SetText(fa.formatEthanolLabel())

		fuelSymbol, _ := fa.targetMapNames()
		fa.targetMapLbl.SetText("Target: " + fuelSymbol)
		if fa.applyBtn != nil {
			fa.applyBtn.SetText("Apply to " + fuelSymbol)
		}

		fa.updateTargetViewerDisplay()
		fa.recalculate()
	}

	// Smoothing slider (0..100%)
	fa.smoothLabel = widget.NewLabel("50%")
	fa.smoothSlider = widget.NewSlider(0, 100)
	fa.smoothSlider.Step = 5
	fa.smoothSlider.SetValue(fa.smoothing * 100)
	fa.smoothSlider.OnChanged = func(val float64) {
		fa.smoothing = val / 100.0
		fa.smoothLabel.SetText(fmt.Sprintf("%d%%", int(val)))
		fa.recalculate()
	}

	// Rule explanation badge
	fa.ruleBadge = widget.NewLabel("")
	fa.ruleBadge.TextStyle = fyne.TextStyle{Bold: true}

	// Mid-blend warning badge
	fa.warningBadge = widget.NewLabel("")
	fa.warningBadge.TextStyle = fyne.TextStyle{Bold: true}

	fa.statsLabel = widget.NewLabel("")
	fa.rejectSummaryLabel = widget.NewLabel("")
	fa.rejectSummaryLabel.TextStyle = fyne.TextStyle{Monospace: true}
	fa.cellInfoLabel = widget.NewLabel("Click a cell to inspect Valid n / Total n and Raw vs. Lag-Aligned Lambda")
	fa.statusLabel = widget.NewLabel("")

	resetAFRBtn := widget.NewButtonWithIcon("Reset Target", theme.ViewRefreshIcon(), func() {
		fuelSym, regionSym := fa.targetMapNames()
		xData, yData, baseZ := fa.getBaseFuelMap(fuelSym)
		mask := fa.getClosedLoopMask(regionSym, xData, yData)
		if fa.targetMode == "Match Bin Target (1 / BFuelCal.Map)" {
			fa.targetLambda = BinTargetLambda(baseZ, mask)
			fa.targetAFR = make([]float64, len(fa.targetLambda))
			for i, lam := range fa.targetLambda {
				fa.targetAFR[i] = lam * 14.70
			}
		} else {
			fa.resetAutoTarget(xData, yData, mask)
		}
		fa.updateTargetViewerDisplay()
		fa.recalculate()
		fa.statusLabel.SetText("Reset Target table to defaults")
	})

	settingsBtn := widget.NewButtonWithIcon("Settings", theme.SettingsIcon(), func() {
		ShowTuningSettingsDialog(nil, fa.settings, func(updated TuningSettings) {
			fa.settings = updated
			if fa.mb != nil {
				fa.mb.SetTuningSettings(updated)
			}
			fa.recalculate()
			if fa.injectorAnalyzer != nil {
				fa.injectorAnalyzer.Recalculate()
			}
			fa.statusLabel.SetText("Updated tuning settings and recalculated")
		}, func() (float64, float64, int, error) {
			if fa.mb == nil {
				return 0, 0, 0, fmt.Errorf("no matrix builder available")
			}
			return AutoCalibrateWidebandLag(fa.mb.LogFiles(), fa.settings)
		})
	})

	topControls := container.NewVBox(
		container.NewHBox(
			widget.NewLabelWithStyle("Series:", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
			widget.NewLabel(fa.mb.zSeries),
			widget.NewSeparator(),
			fa.targetMapLbl,
			layout.NewSpacer(),
			fa.ruleBadge,
		),
		container.NewGridWithColumns(4,
			container.NewBorder(nil, nil, widget.NewLabel("Mode:"), nil, fa.modeSelect),
			container.NewBorder(nil, nil, widget.NewLabel("Target:"), nil, fa.targetMapSelect),
			container.NewBorder(nil, nil, widget.NewLabel("Ethanol:"), fa.ethLabel, fa.ethSlider),
			container.NewBorder(nil, nil, widget.NewLabel("Smoothing:"), fa.smoothLabel, fa.smoothSlider),
		),
		container.NewHBox(
			resetAFRBtn,
			settingsBtn,
			layout.NewSpacer(),
			fa.warningBadge,
			layout.NewSpacer(),
			fa.statsLabel,
		),
		fa.rejectSummaryLabel,
		fa.cellInfoLabel,
		widget.NewSeparator(),
	)

	fuelSymbol, regionSymbol := fa.targetMapNames()
	initialMask := fa.getClosedLoopMask(regionSymbol, fa.xAxis, fa.yAxis)
	fa.displayedZ = make([]float64, len(fa.targetLambda))

	// Tab 1: Target Map (Editable)
	tCfg := &mapviewer.Config{
		Name:           "Target Map",
		XData:          fa.xAxis,
		YData:          fa.yAxis,
		ZData:          fa.displayedZ,
		RegionBorder:   initialMask,
		XPrecision:     0,
		YPrecision:     0,
		ZPrecision:     2,
		XLabel:         "Airmass (mg/c)",
		YLabel:         "RPM",
		ZLabel:         "Target AFR",
		Editable:       true,
		ColorblindMode: colors.ModeNormal,
		OnUpdateCell: func(idx int, data []float64) {
			if idx >= 0 && idx < len(fa.targetLambda) {
				stoich := fa.stoichAFR()
				val := data[idx]
				if fa.targetMode != "Target AFR" {
					fa.targetLambda[idx] = val
					fa.targetAFR[idx] = val * 14.70
				} else {
					fa.targetLambda[idx] = val / stoich
					fa.targetAFR[idx] = fa.targetLambda[idx] * 14.70
				}
				fa.recalculate()
			}
		},
	}
	tMv, _ := mapviewer.New(tCfg)
	fa.targetViewer = tMv

	// Tab 2: Adjusted Fuel Map Preview
	pCfg := &mapviewer.Config{
		Name:           "Adjusted Fuel Map Preview",
		XData:          fa.xAxis,
		YData:          fa.yAxis,
		ZData:          make([]float64, len(fa.targetLambda)),
		RegionBorder:   initialMask,
		XPrecision:     0,
		YPrecision:     0,
		ZPrecision:     2,
		XLabel:         "Airmass (mg/c)",
		YLabel:         "RPM",
		ZLabel:         "Fuel Factor",
		Editable:       false,
		ColorblindMode: colors.ModeNormal,
		OnSelectCell:   fa.onSelectCell,
	}
	pMv, _ := mapviewer.New(pCfg)
	fa.previewViewer = pMv

	// Tab 3: Difference Map (Δ New - Current)
	dCfg := &mapviewer.Config{
		Name:           "Difference (Δ New - Current)",
		XData:          fa.xAxis,
		YData:          fa.yAxis,
		ZData:          make([]float64, len(fa.targetLambda)),
		RegionBorder:   initialMask,
		XPrecision:     0,
		YPrecision:     0,
		ZPrecision:     2,
		XLabel:         "Airmass (mg/c)",
		YLabel:         "RPM",
		ZLabel:         "Δ Fuel Factor",
		Editable:       false,
		ColorblindMode: colors.ModeNormal,
		OnSelectCell:   fa.onSelectCell,
	}
	dMv, _ := mapviewer.New(dCfg)
	fa.diffViewer = dMv

	// Tab 4: Analyze Injectors (InjectorConst & BattCorrTab)
	fa.injectorAnalyzer = NewInjectorAnalyzerWidget(
		fa.mb,
		fa.updater,
		func() float64 { return fa.ethanolPct },
		func() TuningSettings { return fa.settings },
	)

	fa.tabContainer = container.NewAppTabs(
		container.NewTabItemWithIcon("Target Map (Editable)", theme.DocumentIcon(), fa.targetViewer),
		container.NewTabItemWithIcon("Preview "+fuelSymbol, theme.GridIcon(), fa.previewViewer),
		container.NewTabItemWithIcon("Δ Difference (New - Current)", theme.ViewRefreshIcon(), fa.diffViewer),
		container.NewTabItemWithIcon("Analyze Injectors (IC & BattCorrTab)", theme.InfoIcon(), fa.injectorAnalyzer),
	)

	// Bottom action buttons
	fa.applyBtn = widget.NewButtonWithIcon("Apply to "+fuelSymbol, theme.DocumentSaveIcon(), func() {
		fa.applyToFuelMap()
	})
	fa.applyBtn.Importance = widget.HighImportance

	copyT7Btn := widget.NewButtonWithIcon("Copy T7Suite String", theme.ContentCopyIcon(), func() {
		fa.copyT7SuiteString()
	})

	bottomBar := container.NewBorder(nil, nil,
		fa.statusLabel,
		container.NewHBox(copyT7Btn, fa.applyBtn),
	)

	fa.content = container.NewBorder(topControls, bottomBar, nil, nil, fa.tabContainer)
	fa.updateTargetViewerDisplay()
}

func (fa *FuelAdjusterWidget) updateTargetViewerDisplay() {
	if fa.targetViewer == nil {
		return
	}
	stoich := fa.stoichAFR()
	displayData := make([]float64, len(fa.targetLambda))
	if fa.targetMode != "Target AFR" {
		fa.targetViewer.SetZPrecision(3)
		for i, lam := range fa.targetLambda {
			displayData[i] = math.Round(lam*1000) / 1000
		}
	} else {
		fa.targetViewer.SetZPrecision(2)
		for i, lam := range fa.targetLambda {
			displayData[i] = math.Round(lam*stoich*100) / 100
		}
	}
	_ = fa.targetViewer.SetZData(displayData)
	fa.targetViewer.Refresh()

	if len(fa.tabContainer.Items) > 0 {
		label := "Target Map (AFR) (Editable)"
		switch fa.targetMode {
		case "Target Lambda":
			label = "Target Map (Lambda) (Editable)"
		case "Match Bin Target (1 / BFuelCal.Map)":
			label = "Target Map (1 / Bin) (Editable)"
		}
		fa.tabContainer.Items[0].Text = label
		fa.tabContainer.Refresh()
	}
}

func (fa *FuelAdjusterWidget) getClosedLoopMask(regionSymbol string, xData, yData []float64) []bool {
	if fa.updater != nil {
		if mask := fa.updater.GetClosedLoopRegion(regionSymbol, xData, yData); len(mask) == len(xData)*len(yData) {
			return mask
		}
	}
	if regionSymbol == "LambdaCal.MaxLoadE85Tab" {
		return GetClosedLoopMask(xData, yData, DefaultClosedLoopRpm, DefaultClosedLoopMaxLoadE85)
	}
	return GetClosedLoopMask(xData, yData, DefaultClosedLoopRpm, DefaultClosedLoopMaxLoad)
}

func (fa *FuelAdjusterWidget) getBaseFuelMap(fuelSymbol string) (xData, yData, zData []float64) {
	if fa.updater != nil {
		if x, y, z, err := fa.updater.GetFuelMap(fuelSymbol); err == nil && len(z) == len(x)*len(y) {
			return x, y, z
		}
	}
	// Fallback reference map (1.00 base)
	size := len(DefaultAirXSP) * len(DefaultRpmYSP)
	fallbackZ := make([]float64, size)
	for i := range fallbackZ {
		fallbackZ[i] = 1.00
	}
	return DefaultAirXSP, DefaultRpmYSP, fallbackZ
}

func (fa *FuelAdjusterWidget) loadInjectorModel(xData, yData, baseZ []float64) *InjectorModel {
	acc, ok := fa.updater.(SymbolAccessor)
	if !ok || acc == nil {
		return nil
	}
	icVals, err := acc.GetSymbolFloat64s("InjCorrCal.InjectorConst")
	if err != nil || len(icVals) == 0 || icVals[0] <= 0 {
		return nil
	}
	sp, err := acc.GetSymbolFloat64s("InjCorrCal.BattCorrSP")
	if err != nil || len(sp) == 0 {
		return nil
	}
	tab, err := acc.GetSymbolFloat64s("InjCorrCal.BattCorrTab")
	if err != nil || len(tab) != len(sp) {
		return nil
	}
	return &InjectorModel{
		InjectorConst: icVals[0],
		BattCorrSP:    sp,
		BattCorrTab:   tab,
		AirXSP:        xData,
		RpmYSP:        yData,
		BFuelMap:      baseZ,
		EthanolPct:    fa.ethanolPct,
		AFRE00:        fa.afrE00,
		AFRE85:        fa.afrE85,
	}
}

func (fa *FuelAdjusterWidget) onSelectCell(idx int) {
	if fa.cellInfoLabel == nil {
		return
	}
	p := fa.preprocessed
	if idx < 0 || idx >= len(p.ValidCounts) {
		return
	}
	rawStr := "-"
	if idx < len(p.RawLambda) && p.RawLambda[idx] > 0 {
		rawStr = fmt.Sprintf("%.3f", p.RawLambda[idx])
	}
	alStr := "-"
	if idx < len(p.AlignedLambda) && p.AlignedLambda[idx] > 0 {
		alStr = fmt.Sprintf("%.3f", p.AlignedLambda[idx])
	}
	fa.cellInfoLabel.SetText(fmt.Sprintf(
		"Cell #%d | Valid n / Total n: %d / %d (n_min CL=%d, OL=%d) | Lambda Raw: %s vs Lag-Aligned: %s",
		idx, p.ValidCounts[idx], p.TotalCounts[idx], fa.settings.MinValidSamplesCL, fa.settings.MinValidSamplesOL, rawStr, alStr,
	))
}

func (fa *FuelAdjusterWidget) recalculate() {
	zSeries := fa.mb.zSeries
	if zSeries == "" {
		zSeries = "Lambda.External"
	}

	fuelSymbol, regionSymbol := fa.targetMapNames()
	otherSymbol := "BFuelCal.StartMap"
	if fuelSymbol == "BFuelCal.StartMap" {
		otherSymbol = "BFuelCal.Map"
	}

	// Update warning badge for mid-blends
	if fa.ethanolPct >= 20.0 && fa.ethanolPct <= 65.0 {
		fa.warningBadge.SetText("⚠ Warning: Mid-blend (20-65% E) - high cross-table sensitivity! Tune near E0 or E85 recommended.")
	} else {
		fa.warningBadge.SetText("")
	}

	// Update rule badge
	if IsClosedLoopSeries(zSeries) {
		fa.ruleBadge.SetText("Mode: CLOSED-LOOP ONLY (updating cells where Airmass <= MaxLoad)")
	} else if IsOpenLoopSeries(zSeries) {
		fa.ruleBadge.SetText("Mode: OPEN-LOOP ONLY (updating cells where Airmass > MaxLoad)")
	} else {
		fa.ruleBadge.SetText("Mode: Neutral (" + zSeries + ")")
	}

	xData, yData, baseZ := fa.getBaseFuelMap(fuelSymbol)
	_, _, otherZ := fa.getBaseFuelMap(otherSymbol)
	mask := fa.getClosedLoopMask(regionSymbol, xData, yData)

	learnedZ := fa.mb.zData
	counts := fa.mb.counts
	minSamplesCL := 1
	minSamplesOL := 1

	if files := fa.mb.LogFiles(); len(files) > 0 {
		inj := fa.loadInjectorModel(xData, yData, baseZ)
		prep := PreprocessAndBinFuelData(
			files,
			zSeries,
			xData,
			yData,
			mask,
			fa.mb.xTolerance,
			fa.mb.yTolerance,
			fa.settings,
			inj,
		)
		fa.preprocessed = prep
		learnedZ = prep.Values
		counts = prep.ValidCounts
		minSamplesCL = fa.settings.MinValidSamplesCL
		minSamplesOL = fa.settings.MinValidSamplesOL

		rej := prep.Rejections
		var rawSum, alSum float64
		var rawCnt, alCnt int
		for i := range prep.RawLambda {
			if prep.RawLambda[i] > 0 {
				rawSum += prep.RawLambda[i]
				rawCnt++
			}
			if prep.AlignedLambda[i] > 0 {
				alSum += prep.AlignedLambda[i]
				alCnt++
			}
		}
		lamNote := "Raw vs Aligned: n/a"
		if rawCnt > 0 && alCnt > 0 {
			lamNote = fmt.Sprintf("Avg Cell Lambda Raw: %.3f vs Aligned: %.3f", rawSum/float64(rawCnt), alSum/float64(alCnt))
		}
		fa.rejectSummaryLabel.SetText(fmt.Sprintf(
			"Valid n / Total n: %d / %d | Rejected -> Trans: %d, FCut: %d, Knock: %d, Temp: %d, BasePW: %d | %s (%s)",
			rej.ValidRows, rej.TotalRows, rej.TransRejected, rej.FCutRejected, rej.KnockRejected, rej.TempRejected, rej.BasePWRejected,
			lamNote, fa.settings.AggregationMethod,
		))
		if len(prep.MissingColumns) > 0 {
			fa.statusLabel.SetText("Optional columns absent (skipped): " + strings.Join(prep.MissingColumns, ", "))
		}
	} else {
		fa.rejectSummaryLabel.SetText("No chronological log files loaded (using raw MatrixBuilder grid)")
	}

	// If matrix dimensions differ, create zero counts
	if len(learnedZ) != len(baseZ) {
		learnedZ = make([]float64, len(baseZ))
		counts = make([]int, len(baseZ))
	}

	// Keep targetLambda sized to the active fuel map
	if len(fa.targetLambda) != len(baseZ) {
		if fa.targetMode == "Match Bin Target (1 / BFuelCal.Map)" {
			fa.targetLambda = BinTargetLambda(baseZ, mask)
		} else {
			fa.resetAutoTarget(xData, yData, mask)
		}
	}

	cfg := FuelAdjustmentConfig{
		ZSeries:               zSeries,
		TargetSymbol:          fuelSymbol,
		LearnedZ:              learnedZ,
		Counts:                counts,
		MinSamplesCL:          minSamplesCL,
		MinSamplesOL:          minSamplesOL,
		CurrentFuel:           baseZ,
		OtherFuel:             otherZ,
		EthanolPct:            fa.ethanolPct,
		TargetLambda:          fa.targetLambda,
		ClosedLoop:            mask,
		Smoothing:             fa.smoothing,
		ProtectHighRPMThermal: fa.settings.ProtectHighRPMThermal,
		XData:                 xData,
		YData:                 yData,
	}

	res := CalculateFuelAdjustment(cfg)
	fa.result = res
	fa.newFuel = res.NewFuel
	fa.difference = res.Difference

	// Update all 3 viewers with the grey border and new data
	if fa.targetViewer != nil {
		fa.targetViewer.SetRegionBorder(mask)
	}
	if fa.previewViewer != nil {
		fa.previewViewer.SetRegionBorder(mask)
		_ = fa.previewViewer.SetZData(res.NewFuel)
		fa.previewViewer.Refresh()
	}
	if fa.diffViewer != nil {
		fa.diffViewer.SetRegionBorder(mask)
		_ = fa.diffViewer.SetZData(res.Difference)
		fa.diffViewer.Refresh()
	}
	if fa.injectorAnalyzer != nil {
		fa.injectorAnalyzer.Recalculate()
	}

	if len(fa.tabContainer.Items) > 1 {
		fa.tabContainer.Items[1].Text = "Preview " + fuelSymbol
		fa.tabContainer.Refresh()
	}

	fa.statsLabel.SetText(fmt.Sprintf("%s | Updated: %d | Skipped: %d | Avg Δ: %+.2f",
		fuelSymbol, res.UpdatedCells, res.SkippedCells, res.AvgDelta))
}

func (fa *FuelAdjusterWidget) applyToFuelMap() {
	if fa.updater == nil {
		fa.statusLabel.SetText("No active ECU binary connection to update fuel map")
		return
	}
	fuelSymbol, _ := fa.targetMapNames()
	if err := fa.updater.UpdateFuelMap(fuelSymbol, fa.newFuel); err != nil {
		fa.statusLabel.SetText("Error updating " + fuelSymbol + ": " + err.Error())
		return
	}
	fa.statusLabel.SetText(fmt.Sprintf("Successfully updated %d cells in %s!", fa.result.UpdatedCells, fuelSymbol))
}

func (fa *FuelAdjusterWidget) copyT7SuiteString() {
	fuelSymbol, _ := fa.targetMapNames()
	xData, yData, _ := fa.getBaseFuelMap(fuelSymbol)
	str := SerializeT7FuelString(fa.newFuel, len(xData), len(yData))
	if app := fyne.CurrentApp(); app != nil {
		if drv := app.Driver(); drv != nil {
			windows := drv.AllWindows()
			if len(windows) > 0 {
				windows[0].Clipboard().SetContent(str)
				fa.statusLabel.SetText(fmt.Sprintf("Copied %s to clipboard (T7Suite format)", fuelSymbol))
				return
			}
		}
	}
	fa.statusLabel.SetText("Failed to access system clipboard")
}
