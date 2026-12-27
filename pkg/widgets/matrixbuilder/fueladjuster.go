package matrixbuilder

import (
	"fmt"
	"log"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/roffe/txlogger/pkg/colors"
	"github.com/roffe/txlogger/pkg/widgets"
	"github.com/roffe/txlogger/pkg/widgets/mapviewer"
	"github.com/roffe/txlogger/pkg/widgets/progressmodal"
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

// Default Trionic 7 stoichiometric AFR calibration values (E85Cal.AFR_E00 / 100 and E85Cal.AFR_E85 / 100),
// Biopower fuel-map blend bounds (E85Cal.X_EthActMinFuel / X_EthActMaxFuel in 0.1% units),
// and closed-loop max-load blend table (LambdaCal.X_EthActSP / X_BlendLambdaTAB, 0..1024).
const (
	DefaultAFRE00        = 14.65
	DefaultAFRE85        = 9.84
	DefaultEthActMinFuel = 80.0  // 8.0% ethanol (EU0DF25O E85Cal.X_EthActMinFuel)
	DefaultEthActMaxFuel = 850.0 // 85.0% ethanol (EU0DF25O E85Cal.X_EthActMaxFuel)
)

var (
	DefaultLambdaBlendEthSP = []float64{150, 250, 450, 650, 850}
	DefaultLambdaBlendTab   = []float64{0, 154, 358, 512, 1024}
)

// EthanolFuelBlendWeight computes Trionic 7's E85.X_BlendFuel / 1024.0 weight
// (EU0DF25O 0x0003BE8C..0x0003BEE0): clamped linear interpolation of ethanol
// (in 0.1% units) between E85Cal.X_EthActMinFuel and E85Cal.X_EthActMaxFuel.
// Below minFuel (default 8.0%), weight is 0.0 (100% BFuelCal.Map).
func EthanolFuelBlendWeight(ethanolPct, minFuelTenths, maxFuelTenths float64) float64 {
	if maxFuelTenths <= 0 || maxFuelTenths <= minFuelTenths {
		minFuelTenths = DefaultEthActMinFuel
		maxFuelTenths = DefaultEthActMaxFuel
	}
	ethTenths := ethanolPct * 10.0
	if ethTenths <= minFuelTenths {
		return 0
	}
	if ethTenths >= maxFuelTenths {
		return 1
	}
	return (ethTenths - minFuelTenths) / (maxFuelTenths - minFuelTenths)
}

// EthanolLambdaBlendWeight computes Trionic 7's closed-loop max-load blend
// fraction (EU0DF25O 0x0003FE0C..0x0003FF48):
// Lookup1D(LambdaCal.X_EthActSP, LambdaCal.X_BlendLambdaTAB, eth_tenths) / 1024.0.
func EthanolLambdaBlendWeight(ethanolPct float64, ethSP, blendTab []float64) float64 {
	if len(ethSP) == 0 || len(ethSP) != len(blendTab) {
		ethSP = DefaultLambdaBlendEthSP
		blendTab = DefaultLambdaBlendTab
	}
	w := Lookup1D(ethSP, blendTab, ethanolPct*10.0) / 1024.0
	if w < 0 {
		return 0
	}
	if w > 1 {
		return 1
	}
	return w
}

// BlendedClosedLoopMaxLoad computes per-RPM closed-loop airmass limits by
// blending LambdaCal.MaxLoadNormTab and LambdaCal.MaxLoadE85Tab with
// EthanolLambdaBlendWeight, matching EU0DF25O 0x0003FE0C..0x0003FF48.
func BlendedClosedLoopMaxLoad(yData, rpmSp, normTab, e85Tab []float64, ethanolPct float64, ethSP, blendTab []float64) []float64 {
	out := make([]float64, len(yData))
	wLam := EthanolLambdaBlendWeight(ethanolPct, ethSP, blendTab)
	hasE85 := len(e85Tab) > 0 && len(e85Tab) == len(rpmSp)
	for r, rpm := range yData {
		norm := Lookup1D(rpmSp, normTab, rpm)
		if hasE85 && wLam > 0 {
			e85 := Lookup1D(rpmSp, e85Tab, rpm)
			out[r] = norm + wLam*(e85-norm)
		} else {
			out[r] = norm
		}
	}
	return out
}

// LoadE85FuelBlendCalibration reads E85Cal.X_EthActMinFuel and
// E85Cal.X_EthActMaxFuel (in tenths-of-a-percent) from the loaded binary,
// falling back to DefaultEthActMinFuel (80) / DefaultEthActMaxFuel (850).
func LoadE85FuelBlendCalibration(updater FuelUpdater) (minFuelTenths, maxFuelTenths float64) {
	minFuelTenths, maxFuelTenths = DefaultEthActMinFuel, DefaultEthActMaxFuel
	acc, ok := updater.(SymbolAccessor)
	if !ok || acc == nil {
		return minFuelTenths, maxFuelTenths
	}
	if vals, err := acc.GetSymbolFloat64s("E85Cal.X_EthActMinFuel"); err == nil && len(vals) > 0 && vals[0] >= 0 && vals[0] <= 1000 {
		minFuelTenths = vals[0]
	}
	if vals, err := acc.GetSymbolFloat64s("E85Cal.X_EthActMaxFuel"); err == nil && len(vals) > 0 && vals[0] > 0 && vals[0] <= 1000 {
		maxFuelTenths = vals[0]
	}
	if maxFuelTenths <= minFuelTenths {
		return DefaultEthActMinFuel, DefaultEthActMaxFuel
	}
	return minFuelTenths, maxFuelTenths
}

func loadLambdaBlendCalibration(updater FuelUpdater) (ethSP, blendTab []float64) {
	ethSP = DefaultLambdaBlendEthSP
	blendTab = DefaultLambdaBlendTab
	acc, ok := updater.(SymbolAccessor)
	if !ok || acc == nil {
		return ethSP, blendTab
	}
	sp, err1 := acc.GetSymbolFloat64s("LambdaCal.X_EthActSP")
	tab, err2 := acc.GetSymbolFloat64s("LambdaCal.X_BlendLambdaTAB")
	if err1 == nil && err2 == nil && len(sp) > 0 && len(sp) == len(tab) {
		return sp, tab
	}
	return ethSP, blendTab
}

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

// 2D RPM x Load anchor grid for Target: Auto open-loop lambda (B235 EGT protection).
var (
	autoTargetRpmBP = []float64{700, 2400, 3920, 5060, 6200}
	autoTargetAirBP = []float64{660, 720, 780, 840, 900, 1050, 1400}
	autoTargetGrid  = [][]float64{
		{0.915, 0.900, 0.885, 0.865, 0.845, 0.815, 0.790}, // 700 RPM
		{0.910, 0.890, 0.870, 0.850, 0.830, 0.800, 0.780}, // 2400 RPM
		{0.900, 0.880, 0.860, 0.840, 0.820, 0.790, 0.770}, // 3920 RPM
		{0.870, 0.850, 0.830, 0.815, 0.800, 0.780, 0.760}, // 5060 RPM
		{0.840, 0.820, 0.810, 0.800, 0.790, 0.770, 0.750}, // 6200 RPM
	}
	// 2D RPM x Load anchor grid for Target: Auto open-loop lambda on E85 (BFuelCal.StartMap).
	// E85's higher octane and charge cooling allow leaner open-loop targets (~0.855 -> 0.795)
	// than pump petrol while still tapering richer at high RPM/load for EGT protection.
	autoTargetGridE85 = [][]float64{
		{0.945, 0.935, 0.925, 0.910, 0.895, 0.865, 0.835}, // 700 RPM
		{0.940, 0.925, 0.910, 0.895, 0.880, 0.855, 0.825}, // 2400 RPM
		{0.930, 0.915, 0.900, 0.885, 0.870, 0.845, 0.815}, // 3920 RPM
		{0.910, 0.895, 0.880, 0.865, 0.855, 0.830, 0.805}, // 5060 RPM
		{0.890, 0.875, 0.865, 0.855, 0.845, 0.820, 0.795}, // 6200 RPM
	}
)

// interpAutoOpenLoopLambdaGrid bilinearly interpolates an anchor grid across
// RPM (clamped to [700, 6200]) and airmass (clamped to [660, 1400]).
func interpAutoOpenLoopLambdaGrid(grid [][]float64, rpm, air float64) float64 {
	if rpm <= autoTargetRpmBP[0] {
		return Lookup1D(autoTargetAirBP, grid[0], air)
	}
	last := len(autoTargetRpmBP) - 1
	if rpm >= autoTargetRpmBP[last] {
		return Lookup1D(autoTargetAirBP, grid[last], air)
	}
	for i := 0; i < last; i++ {
		if rpm >= autoTargetRpmBP[i] && rpm <= autoTargetRpmBP[i+1] {
			lo := Lookup1D(autoTargetAirBP, grid[i], air)
			hi := Lookup1D(autoTargetAirBP, grid[i+1], air)
			span := autoTargetRpmBP[i+1] - autoTargetRpmBP[i]
			if span == 0 {
				return lo
			}
			frac := (rpm - autoTargetRpmBP[i]) / span
			return lo + frac*(hi-lo)
		}
	}
	return Lookup1D(autoTargetAirBP, grid[last], air)
}

// interpAutoOpenLoopLambda bilinearly interpolates petrol target lambda across RPM
// (clamped to [700, 6200]) and airmass (clamped to [660, 1400]).
func interpAutoOpenLoopLambda(rpm, air float64) float64 {
	return interpAutoOpenLoopLambdaGrid(autoTargetGrid, rpm, air)
}

// interpAutoOpenLoopLambdaBlended linearly blends petrol (w=0) and E85 (w=1)
// open-loop target lambda grids using e85BlendWeight clamped to [0, 1].
func interpAutoOpenLoopLambdaBlended(rpm, air, e85BlendWeight float64) float64 {
	w := e85BlendWeight
	if w <= 0 {
		return interpAutoOpenLoopLambdaGrid(autoTargetGrid, rpm, air)
	}
	if w >= 1 {
		return interpAutoOpenLoopLambdaGrid(autoTargetGridE85, rpm, air)
	}
	petrol := interpAutoOpenLoopLambdaGrid(autoTargetGrid, rpm, air)
	e85 := interpAutoOpenLoopLambdaGrid(autoTargetGridE85, rpm, air)
	return petrol + w*(e85-petrol)
}

// AutoTargetLambdaForAxesWithMaxLoad computes a 2D RPM x Load petrol
// target lambda grid anchored to the binary's actual airmass (xAxis), RPM
// (yAxis), and per-RPM closed-loop boundary (maxLoadPerRow, e.g. from
// LambdaCal.MaxLoadNormTab interpolated onto yAxis).
// Closed-loop cells (airmass <= maxLoadPerRow[r]) target 1.000 lambda;
// high-RPM open-loop cells below 660 mg/c linearly taper from 0.960 just past
// maxLoadPerRow[r] down to the row's 660 mg/c target; open-loop cells at
// 660..1400 mg/c bilinearly interpolate the 2D RPM x Load anchor grid.
func AutoTargetLambdaForAxesWithMaxLoad(xAxis, yAxis, maxLoadPerRow []float64) []float64 {
	return AutoTargetLambdaForAxesWithEthanol(xAxis, yAxis, maxLoadPerRow, 0.0)
}

// AutoTargetLambdaForAxesWithEthanol computes a 2D RPM x Load target lambda
// grid that blends between the petrol anchor curve (e85BlendWeight = 0) and
// the leaner E85 anchor curve (e85BlendWeight = 1), respecting maxLoadPerRow
// as the closed-loop (1.000 lambda) boundary.
func AutoTargetLambdaForAxesWithEthanol(xAxis, yAxis, maxLoadPerRow []float64, e85BlendWeight float64) []float64 {
	cols, rows := len(xAxis), len(yAxis)
	out := make([]float64, cols*rows)
	for r := 0; r < rows; r++ {
		rpm := yAxis[r]
		var maxLoad float64
		if r < len(maxLoadPerRow) {
			maxLoad = maxLoadPerRow[r]
		} else {
			maxLoad = Lookup1D(DefaultClosedLoopRpm, DefaultClosedLoopMaxLoad, rpm)
		}
		target660 := interpAutoOpenLoopLambdaBlended(rpm, 660.0, e85BlendWeight)
		for c := 0; c < cols; c++ {
			idx := r*cols + c
			air := xAxis[c]
			if air <= maxLoad {
				out[idx] = 1.000
				continue
			}
			var lam float64
			if air < 660.0 {
				denom := math.Max(660.0-maxLoad, 1.0)
				frac := (air - maxLoad) / denom
				if frac < 0 {
					frac = 0
				} else if frac > 1 {
					frac = 1
				}
				lam = 0.960 - frac*(0.960-target660)
			} else {
				lam = interpAutoOpenLoopLambdaBlended(rpm, air, e85BlendWeight)
			}
			out[idx] = math.Round(lam*1000) / 1000
		}
	}
	return out
}

// AutoTargetLambdaForAxes computes a 2D RPM x Load fuel-invariant target lambda
// grid anchored to the binary's actual airmass (xAxis) and RPM (yAxis) axes.
// Closed-loop cells (closedLoopMask[idx] == true) target 1.000 lambda; open-loop
// cells taper richer with both airmass and RPM. When exact per-row max-load
// breakpoints from LambdaCal.MaxLoadNormTab are available, prefer
// AutoTargetLambdaForAxesWithMaxLoad.
func AutoTargetLambdaForAxes(xAxis, yAxis []float64, closedLoopMask []bool) []float64 {
	cols, rows := len(xAxis), len(yAxis)
	out := make([]float64, cols*rows)
	for r := 0; r < rows; r++ {
		rpm := yAxis[r]
		maxLoad := Lookup1D(DefaultClosedLoopRpm, DefaultClosedLoopMaxLoad, rpm)
		target660 := interpAutoOpenLoopLambda(rpm, 660.0)
		rowMaxCL := 0.0
		hasCustomLowerOL := false
		for c := 0; c < cols; c++ {
			idx := r*cols + c
			if idx < len(closedLoopMask) {
				if closedLoopMask[idx] {
					if xAxis[c] > rowMaxCL {
						rowMaxCL = xAxis[c]
					}
				} else if xAxis[c] <= maxLoad {
					hasCustomLowerOL = true
				}
			}
		}
		if hasCustomLowerOL {
			maxLoad = rowMaxCL
		}
		for c := 0; c < cols; c++ {
			idx := r*cols + c
			if idx < len(closedLoopMask) && closedLoopMask[idx] {
				out[idx] = 1.000
				continue
			}
			air := xAxis[c]
			var lam float64
			if air < 660.0 {
				denom := math.Max(660.0-maxLoad, 1.0)
				frac := (air - maxLoad) / denom
				if frac < 0 {
					frac = 0
				} else if frac > 1 {
					frac = 1
				}
				lam = 0.960 - frac*(0.960-target660)
			} else {
				lam = interpAutoOpenLoopLambda(rpm, air)
			}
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
	ZSeries               string    // "Lambda.LambdaInt" or wideband series (e.g. "Lambda.External")
	TargetSymbol          string    // "BFuelCal.Map" or "BFuelCal.StartMap" (optional, defaults by EthanolPct)
	LearnedZ              []float64 // MatrixBuilder learned values (same length as CurrentFuel)
	Counts                []int     // MatrixBuilder sample counts per cell
	UpdateBoth            bool      // When true, update CL cells from LearnedCL/CountsCL and OL cells from LearnedOL/CountsOL simultaneously
	WidebandAll           bool      // When true, update BOTH CL and OL cells from the wideband series (LearnedZ / Counts) against TargetLambda
	OLIsRatio             bool      // When true, open-loop LearnedOL/LearnedZ values are pre-computed per-sample Lambda / Lookup2D(TargetLambda) ratios
	LearnedCL             []float64 // Closed-loop learned Lambda.LambdaInt (%) per cell when UpdateBoth is true
	CountsCL              []int     // Closed-loop valid sample counts per cell when UpdateBoth is true
	LearnedOL             []float64 // Open-loop learned wideband lambda per cell when UpdateBoth is true
	CountsOL              []int     // Open-loop valid sample counts per cell when UpdateBoth is true
	MinSamples            int       // Minimum valid samples fallback when MinSamplesCL/OL <= 0
	MinSamplesCL          int       // Minimum valid samples required per closed-loop cell
	MinSamplesOL          int       // Minimum valid samples required per open-loop cell
	CurrentFuel           []float64 // Base fuel map values (BFuelCal.Map or BFuelCal.StartMap)
	OtherFuel             []float64 // Complementary fuel map (StartMap when tuning Map, or Map when tuning StartMap)
	EthanolPct            float64   // Flex fuel ethanol percentage (0..85)
	EthActMinFuel         float64   // E85Cal.X_EthActMinFuel (0.1% units; 0 => DefaultEthActMinFuel = 80)
	EthActMaxFuel         float64   // E85Cal.X_EthActMaxFuel (0.1% units; 0 => DefaultEthActMaxFuel = 850)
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
	UpdatedCL    int
	UpdatedOL    int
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

// IsOpenLoopSeries returns true if series is an external wideband sensor (e.g. Lambda.External, DisplProt.LambdaScanner).
func IsOpenLoopSeries(s string) bool {
	lower := strings.ToLower(s)
	if strings.Contains(lower, "lambdaint") {
		return false
	}
	return strings.Contains(lower, "external") ||
		strings.Contains(lower, "wbl") ||
		strings.Contains(lower, "lambdascanner") ||
		strings.Contains(lower, "adscanner") ||
		strings.Contains(lower, "wideband")
}

// CalculateFuelAdjustment calculates the new fuel map:
// - If UpdateBoth is true: closed-loop cells update from LearnedCL (Lambda.LambdaInt)
//   and open-loop cells update from LearnedOL (wideband lambda) simultaneously.
// - If WidebandAll is true: both closed-loop and open-loop cells update from
//   LearnedZ (wideband lambda or pre-computed Lambda/TargetLambda ratios).
// - Otherwise, if Lambda.LambdaInt is evaluated: ONLY closed loop cells are updated.
// - Otherwise, if a wideband series is evaluated: ONLY open loop cells are updated.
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

		var useCL, useOL bool
		var learned float64
		var cnt int

		if cfg.UpdateBoth {
			if isClosed {
				useCL = true
				if i < len(cfg.CountsCL) {
					cnt = cfg.CountsCL[i]
				}
				if i < len(cfg.LearnedCL) {
					learned = cfg.LearnedCL[i]
				}
			} else {
				useOL = true
				if i < len(cfg.CountsOL) {
					cnt = cfg.CountsOL[i]
				}
				if i < len(cfg.LearnedOL) {
					learned = cfg.LearnedOL[i]
				}
			}
		} else if cfg.WidebandAll {
			useOL = true
			if i < len(cfg.Counts) {
				cnt = cfg.Counts[i]
			}
			if i < len(cfg.LearnedZ) {
				learned = cfg.LearnedZ[i]
			}
		} else {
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
			useCL = isLambdaInt
			useOL = isExternal
			if i < len(cfg.Counts) {
				cnt = cfg.Counts[i]
			}
			if i < len(cfg.LearnedZ) {
				learned = cfg.LearnedZ[i]
			}
		}

		// Only cells meeting the minimum valid sample threshold can be updated
		if cnt < reqSamples {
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
		var correctionRatio float64

		if useCL {
			// LambdaInt is short-term trim in % (e.g. +3.5 means +3.5%)
			trim := learned
			correctionRatio = 1.0 + (trim / 100.0)
		} else if useOL {
			// External is either a pre-computed per-sample Lambda/TargetLambda ratio
			// (when OLIsRatio is true) or actual measured lambda (e.g. 0.85).
			if learned <= 0 {
				res.SkippedCells++
				continue
			}
			if cfg.OLIsRatio {
				correctionRatio = learned
			} else {
				tgtLam := 1.00
				if i < len(cfg.TargetLambda) && cfg.TargetLambda[i] > 0 {
					tgtLam = cfg.TargetLambda[i]
				}
				correctionRatio = learned / tgtLam
			}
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

		// Biopower Flexfuel blend weighting (EU0DF25O 0x0003BE8C..0x0003EE52):
		// w = clamp((eth_tenths - E85Cal.X_EthActMinFuel) / (E85Cal.X_EthActMaxFuel - E85Cal.X_EthActMinFuel), 0, 1)
		// In Trionic 7, injected fuel is a blend: (1 - w)*BFuelCal.Map + w*BFuelCal.StartMap
		w := EthanolFuelBlendWeight(cfg.EthanolPct, cfg.EthActMinFuel, cfg.EthActMaxFuel)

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
		if isClosed {
			res.UpdatedCL++
		} else {
			res.UpdatedOL++
		}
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

type logDirProvider interface {
	OpenLogDir() string
	RememberLogDir(path string)
}

const (
	sourceModeBoth        = "Both (CL + OL)"
	sourceModeWidebandAll = "Wideband (CL + OL)"
	sourceModeCL          = "Closed-Loop (Lambda.LambdaInt)"
	sourceModeOL          = "Open-Loop (Wideband)"

	defaultWidebandSeries = "Lambda.External"
)

// FuelAdjusterWidget is the interactive UI component to tune BFuelCal maps
// directly from one or more log files (or optionally seeded from MatrixBuilder).
type FuelAdjusterWidget struct {
	widget.BaseWidget
	mb       *MatrixBuilder // optional; may be nil when opened standalone
	updater  FuelUpdater
	logFiles []LogFileData

	sourceMode     string // sourceModeBoth, sourceModeCL, or sourceModeOL
	widebandSeries string // open-loop wideband column (default "Lambda.External")

	ethanolPct     float64
	autoEthanolPct float64
	hasAutoEthanol bool
	ethanolManual  bool
	afrE00         float64
	afrE85         float64
	ethActMinFuel  float64
	ethActMaxFuel  float64
	lamBlendEthSP  []float64
	lamBlendTab    []float64
	smoothing      float64
	targetMode         string // "Target AFR", "Target Lambda", "Match Bin Target (1 / BFuelCal.Map)"
	targetMapMode      string // "Auto", "BFuelCal.Map", "BFuelCal.StartMap"
	targetCustomEdited bool   // true when the user manually edited a Target Map cell (cleared on Reset Target)

	xAxis          []float64 // active BFuelCal.AirXSP from loaded binary (or DefaultAirXSP)
	yAxis          []float64 // active BFuelCal.RpmYSP from loaded binary (or DefaultRpmYSP)
	lastMask       []bool    // closed-loop mask from most recent recalculate()
	targetAFR      []float64 // base target AFR values (petrol 14.70 base, kept synced with targetLambda)
	targetLambda   []float64 // normalized target lambda values (fuel-invariant)
	displayedZ     []float64 // values currently shown in targetViewer (AFR or Lambda)
	newFuel        []float64
	difference     []float64
	result         FuelAdjustmentResult
	settings       TuningSettings
	preprocessed   PreprocessedFuelGrid
	preprocessedCL PreprocessedFuelGrid
	preprocessedOL PreprocessedFuelGrid

	// UI controls
	logsSummaryLabel   *widget.Label
	sourceSelect       *widget.Select
	widebandSelect     *widget.Select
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

// NewFuelAdjusterWidget creates a new fuel adjuster interface. mb is optional;
// when non-nil its loaded logs and tuning settings seed the adjuster, and when
// nil the user can load one or more logs directly inside the window.
func NewFuelAdjusterWidget(mb *MatrixBuilder, updater FuelUpdater) *FuelAdjusterWidget {
	settings := LoadTuningSettings()
	var seededLogs []LogFileData
	srcMode := sourceModeBoth
	wbSeries := defaultWidebandSeries
	if mb != nil {
		settings = mb.TuningSettings()
		if lf := mb.LogFiles(); len(lf) > 0 {
			seededLogs = append(seededLogs, lf...)
		}
		if IsOpenLoopSeries(mb.zSeries) {
			wbSeries = mb.zSeries
		}
		if len(seededLogs) == 0 && mb.zSeries != "" {
			if IsClosedLoopSeries(mb.zSeries) {
				srcMode = sourceModeCL
			} else if IsOpenLoopSeries(mb.zSeries) {
				srcMode = sourceModeOL
			}
		}
	}
	afrE00, afrE85 := loadE85AFRCalibration(updater)
	ethMinFuel, ethMaxFuel := LoadE85FuelBlendCalibration(updater)
	lamEthSP, lamBlendTab := loadLambdaBlendCalibration(updater)
	ethPct := 0.0
	autoEth := 0.0
	hasAuto := false
	if pct, ok := ExtractEthanolPctFromLogs(seededLogs); ok {
		ethPct = pct
		autoEth = pct
		hasAuto = true
	}
	fa := &FuelAdjusterWidget{
		mb:             mb,
		updater:        updater,
		logFiles:       seededLogs,
		sourceMode:     srcMode,
		widebandSeries: wbSeries,
		ethanolPct:     ethPct,
		autoEthanolPct: autoEth,
		hasAutoEthanol: hasAuto,
		afrE00:         afrE00,
		afrE85:         afrE85,
		ethActMinFuel:  ethMinFuel,
		ethActMaxFuel:  ethMaxFuel,
		lamBlendEthSP:  lamEthSP,
		lamBlendTab:    lamBlendTab,
		smoothing:      0.50,
		targetMode:     "Target AFR",
		targetMapMode:  "Auto",
		settings:       settings,
	}
	fuelSym, regionSym := fa.targetMapNames()
	xData, yData, _ := fa.getBaseFuelMap(fuelSym)
	fa.xAxis = xData
	fa.yAxis = yData
	fa.resetAutoTarget(xData, yData, regionSym)

	fa.ExtendBaseWidget(fa)
	fa.buildUI()
	fa.recalculate()
	return fa
}

// AddLogFiles appends parsed logs to the adjuster, refreshes auto-detected
// ethanol and wideband column options, and recalculates all tabs.
func (fa *FuelAdjusterWidget) AddLogFiles(files ...LogFileData) {
	if len(files) == 0 {
		return
	}
	fa.logFiles = append(fa.logFiles, files...)
	fa.onLogsChanged()
}

// ClearLogs removes all loaded logs from the adjuster and recalculates.
func (fa *FuelAdjusterWidget) ClearLogs() {
	fa.logFiles = nil
	fa.onLogsChanged()
}

func (fa *FuelAdjusterWidget) onLogsChanged() {
	fa.refreshLogsSummary()
	fa.refreshWidebandOptions()
	if pct, ok := ExtractEthanolPctFromLogs(fa.logFiles); ok {
		fa.autoEthanolPct = pct
		fa.hasAutoEthanol = true
		if !fa.ethanolManual {
			fa.ethanolPct = pct
			if fa.ethSlider != nil {
				fa.ethSlider.SetValue(pct)
			}
			if fa.ethLabel != nil {
				fa.ethLabel.SetText(fa.formatEthanolLabel())
			}
			fa.syncTargetForFuelState()
			fa.updateTargetViewerDisplay()
		}
	} else {
		fa.hasAutoEthanol = false
		if fa.ethLabel != nil {
			fa.ethLabel.SetText(fa.formatEthanolLabel())
		}
	}
	fa.recalculate()
}

func (fa *FuelAdjusterWidget) widebandOptions() []string {
	opts := []string{defaultWidebandSeries, "DisplProt.LambdaScanner", "Lambda.ADScanner"}
	seen := map[string]bool{
		defaultWidebandSeries:     true,
		"DisplProt.LambdaScanner": true,
		"Lambda.ADScanner":        true,
	}
	var extras []string
	for _, f := range fa.logFiles {
		for k := range f.Series {
			if seen[k] || !IsOpenLoopSeries(k) {
				continue
			}
			seen[k] = true
			extras = append(extras, k)
		}
	}
	sort.Strings(extras)
	opts = append(opts, extras...)
	if fa.widebandSeries != "" && !seen[fa.widebandSeries] {
		opts = append(opts, fa.widebandSeries)
	}
	return opts
}

func (fa *FuelAdjusterWidget) refreshWidebandOptions() {
	if fa.widebandSelect == nil {
		return
	}
	opts := fa.widebandOptions()
	fa.widebandSelect.SetOptions(opts)
	if !slices.Contains(opts, fa.widebandSeries) {
		fa.widebandSeries = defaultWidebandSeries
	}
	fa.widebandSelect.Selected = fa.widebandSeries
	fa.widebandSelect.Refresh()
}

func (fa *FuelAdjusterWidget) refreshLogsSummary() {
	if fa.logsSummaryLabel == nil {
		return
	}
	if len(fa.logFiles) == 0 {
		if fa.mb != nil && len(fa.mb.zData) > 0 {
			fa.logsSummaryLabel.SetText("No chronological logs loaded (using MatrixBuilder grid) — click \"Add Log(s)...\" to load files directly")
		} else {
			fa.logsSummaryLabel.SetText("No logs loaded — click \"Add Log(s)...\" to load one or more .csv/.t7l/.bpl logs")
		}
		return
	}
	totalRows := 0
	names := make([]string, 0, len(fa.logFiles))
	for _, f := range fa.logFiles {
		totalRows += f.N
		if f.Name != "" {
			names = append(names, f.Name)
		}
	}
	if len(names) > 0 {
		fa.logsSummaryLabel.SetText(fmt.Sprintf("%d log(s) loaded (%d rows): %s", len(fa.logFiles), totalRows, strings.Join(names, ", ")))
	} else {
		fa.logsSummaryLabel.SetText(fmt.Sprintf("%d log(s) loaded (%d rows)", len(fa.logFiles), totalRows))
	}
}

func (fa *FuelAdjusterWidget) openLogDialog() {
	dir := ""
	if p, ok := fa.updater.(logDirProvider); ok {
		dir = p.OpenLogDir()
	} else if fa.mb != nil && fa.mb.LogDir != nil {
		dir = fa.mb.LogDir()
	}
	widgets.SelectFilesInDir(dir, func(readers []fyne.URIReadCloser) {
		if len(readers) > 0 {
			firstPath := readers[0].URI().Path()
			if p, ok := fa.updater.(logDirProvider); ok {
				p.RememberLogDir(firstPath)
			} else if fa.mb != nil && fa.mb.OnLogDir != nil {
				fa.mb.OnLogDir(firstPath)
			}
		}
		var c fyne.Canvas
		if app := fyne.CurrentApp(); app != nil && app.Driver() != nil {
			c = app.Driver().CanvasForObject(fa)
			if c == nil {
				if wins := app.Driver().AllWindows(); len(wins) > 0 {
					c = wins[0].Canvas()
				}
			}
		}
		var pm *progressmodal.ProgressModal
		if c != nil {
			pm = progressmodal.New(c, fmt.Sprintf("Parsing %d log file(s)...", len(readers)))
			pm.Show()
		}

		go func() {
			var parsed []LogFileData
			var failed int
			for _, r := range readers {
				name := r.URI().Name()
				times, local, n, err := parseLog(name, r)
				r.Close()
				if err != nil {
					log.Println("fueladjuster:", err)
					failed++
					continue
				}
				parsed = append(parsed, LogFileData{
					Name:   name,
					Times:  times,
					Series: local,
					N:      n,
				})
			}

			fyne.Do(func() {
				if pm != nil {
					pm.Hide()
				}
				if len(parsed) > 0 {
					fa.AddLogFiles(parsed...)
				}
				if failed > 0 {
					fa.statusLabel.SetText(fmt.Sprintf("Loaded %d log(s), %d failed", len(parsed), failed))
				} else if len(parsed) > 0 {
					fa.statusLabel.SetText(fmt.Sprintf("Loaded %d log(s) (%d total loaded)", len(parsed), len(fa.logFiles)))
				}
			})
		}()
	}, "Log file", "t5l", "t7l", "t8l", "csv", "bpl")
}

func (fa *FuelAdjusterWidget) autoTargetBlendWeight() float64 {
	switch fa.targetMapMode {
	case "BFuelCal.Map":
		return 0.0
	case "BFuelCal.StartMap":
		return 1.0
	default:
		return EthanolFuelBlendWeight(fa.ethanolPct, fa.ethActMinFuel, fa.ethActMaxFuel)
	}
}

func (fa *FuelAdjusterWidget) resetAutoTarget(xData, yData []float64, regionSym string) {
	maxLoadPerRow := fa.getClosedLoopMaxLoadPerRow(regionSym, yData)
	fa.targetLambda = AutoTargetLambdaForAxesWithEthanol(xData, yData, maxLoadPerRow, fa.autoTargetBlendWeight())
	fa.targetAFR = make([]float64, len(fa.targetLambda))
	for i, lam := range fa.targetLambda {
		fa.targetAFR[i] = lam * 14.70
	}
	fa.targetCustomEdited = false
}

// syncTargetForFuelState refreshes fa.targetLambda to match the current ethanol
// blend and target map selection unless the user has manually edited cells.
func (fa *FuelAdjusterWidget) syncTargetForFuelState() {
	if fa.targetCustomEdited {
		return
	}
	fuelSym, regionSym := fa.targetMapNames()
	xData, yData, baseZ := fa.getBaseFuelMap(fuelSym)
	if fa.targetMode == "Match Bin Target (1 / BFuelCal.Map)" {
		mask := fa.getClosedLoopMask(regionSym, xData, yData)
		fa.targetLambda = BinTargetLambda(baseZ, mask)
		fa.targetAFR = make([]float64, len(fa.targetLambda))
		for i, lam := range fa.targetLambda {
			fa.targetAFR[i] = lam * 14.70
		}
		return
	}
	fa.resetAutoTarget(xData, yData, regionSym)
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
		prevMode := fa.targetMode
		fa.targetMode = s
		if s == "Match Bin Target (1 / BFuelCal.Map)" || prevMode == "Match Bin Target (1 / BFuelCal.Map)" {
			fa.targetCustomEdited = false
			fa.syncTargetForFuelState()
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
		fa.syncTargetForFuelState()
		fa.updateTargetViewerDisplay()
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

		fa.syncTargetForFuelState()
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
		fa.targetCustomEdited = false
		fa.syncTargetForFuelState()
		fa.updateTargetViewerDisplay()
		fa.recalculate()
		fa.statusLabel.SetText("Reset Target table to defaults")
	})

	addLogsBtn := widget.NewButtonWithIcon("Add Log(s)...", theme.FolderOpenIcon(), fa.openLogDialog)
	addLogsBtn.Importance = widget.HighImportance
	clearLogsBtn := widget.NewButtonWithIcon("Clear", theme.ContentClearIcon(), func() {
		fa.ClearLogs()
		fa.statusLabel.SetText("Cleared loaded logs")
	})
	fa.logsSummaryLabel = widget.NewLabel("")
	fa.logsSummaryLabel.Truncation = fyne.TextTruncateEllipsis
	fa.refreshLogsSummary()

	fa.sourceSelect = widget.NewSelect([]string{sourceModeBoth, sourceModeWidebandAll, sourceModeCL, sourceModeOL}, func(s string) {
		if s == "" {
			return
		}
		fa.sourceMode = s
		fa.recalculate()
	})
	fa.sourceSelect.Selected = fa.sourceMode

	fa.widebandSelect = widget.NewSelect(fa.widebandOptions(), func(s string) {
		if s == "" {
			return
		}
		fa.widebandSeries = s
		fa.recalculate()
	})
	fa.widebandSelect.Selected = fa.widebandSeries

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
			if len(fa.logFiles) == 0 {
				return 0, 0, 0, fmt.Errorf("no log files loaded")
			}
			return AutoCalibrateWidebandLagWithSeries(fa.logFiles, fa.settings, fa.widebandSeries)
		})
	})

	topControls := container.NewVBox(
		container.NewBorder(nil, nil,
			container.NewHBox(addLogsBtn, clearLogsBtn),
			nil,
			fa.logsSummaryLabel,
		),
		container.NewHBox(
			widget.NewLabelWithStyle("Update:", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
			fa.sourceSelect,
			widget.NewLabelWithStyle("Wideband:", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
			fa.widebandSelect,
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
			fa.applyTargetCellUpdates(idx, data)
		},
		SaveECUFunc: func(data []float64) {
			fa.applyTargetCellUpdates(0, data)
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
	fa.injectorAnalyzer.SetLogProvider(func() []LogFileData { return fa.logFiles })
	fa.injectorAnalyzer.SetWidebandProvider(func() string { return fa.widebandSeries })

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

func (fa *FuelAdjusterWidget) applyTargetCellUpdates(startIdx int, data []float64) {
	if len(data) == 0 || len(fa.targetLambda) == 0 {
		return
	}
	stoich := fa.stoichAFR()
	if stoich <= 0 {
		stoich = 14.70
	}
	updated := false
	for off, val := range data {
		cellIdx := startIdx + off
		if cellIdx < 0 || cellIdx >= len(fa.targetLambda) {
			continue
		}
		if math.IsNaN(val) || math.IsInf(val, 0) || val <= 0 {
			continue
		}
		if fa.targetMode != "Target AFR" {
			fa.targetLambda[cellIdx] = val
			fa.targetAFR[cellIdx] = val * 14.70
		} else {
			fa.targetLambda[cellIdx] = val / stoich
			fa.targetAFR[cellIdx] = fa.targetLambda[cellIdx] * 14.70
		}
		updated = true
	}
	if updated {
		fa.targetCustomEdited = true
		fa.recalculate()
	} else {
		fa.updateTargetViewerDisplay()
	}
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

func (fa *FuelAdjusterWidget) getClosedLoopMaxLoadPerRow(regionSymbol string, yData []float64) []float64 {
	var limitRpm, normLoad, e85Load []float64
	if acc, ok := fa.updater.(SymbolAccessor); ok && acc != nil {
		if vals, err := acc.GetSymbolFloat64s("LambdaCal.MaxLoadNormTab"); err == nil && len(vals) > 0 {
			normLoad = vals
			if e85Vals, err := acc.GetSymbolFloat64s("LambdaCal.MaxLoadE85Tab"); err == nil && len(e85Vals) == len(normLoad) {
				e85Load = e85Vals
			}
		} else if vals, err := acc.GetSymbolFloat64s(regionSymbol); err == nil && len(vals) > 0 {
			normLoad = vals
		}
		if len(normLoad) > 0 {
			for _, rpmSym := range []string{"LambdaCal.RpmSp", "LambdaCal.n_EngYSP"} {
				if rpms, err := acc.GetSymbolFloat64s(rpmSym); err == nil && len(rpms) == len(normLoad) {
					limitRpm = rpms
					break
				}
			}
			if len(limitRpm) == 0 && len(yData) == len(normLoad) {
				limitRpm = yData
			}
		}
	}
	if len(normLoad) == 0 || len(limitRpm) != len(normLoad) {
		limitRpm = DefaultClosedLoopRpm
		normLoad = DefaultClosedLoopMaxLoad
		e85Load = DefaultClosedLoopMaxLoadE85
	}
	return BlendedClosedLoopMaxLoad(yData, limitRpm, normLoad, e85Load, fa.ethanolPct, fa.lamBlendEthSP, fa.lamBlendTab)
}

func (fa *FuelAdjusterWidget) getClosedLoopMask(regionSymbol string, xData, yData []float64) []bool {
	// When SymbolAccessor is available, blend MaxLoadNormTab and MaxLoadE85Tab
	// using LambdaCal.X_BlendLambdaTAB (matching EU0DF25O 0x0003FE0C..0x0003FF48).
	if acc, ok := fa.updater.(SymbolAccessor); ok && acc != nil {
		if _, err := acc.GetSymbolFloat64s("LambdaCal.MaxLoadNormTab"); err == nil {
			maxLoadPerRow := fa.getClosedLoopMaxLoadPerRow(regionSymbol, yData)
			mask := make([]bool, len(xData)*len(yData))
			for r := range yData {
				for c, air := range xData {
					mask[r*len(xData)+c] = air <= maxLoadPerRow[r]
				}
			}
			return mask
		}
	}
	if fa.updater != nil {
		if mask := fa.updater.GetClosedLoopRegion(regionSymbol, xData, yData); len(mask) == len(xData)*len(yData) {
			return mask
		}
	}
	maxLoadPerRow := BlendedClosedLoopMaxLoad(yData, DefaultClosedLoopRpm, DefaultClosedLoopMaxLoad, DefaultClosedLoopMaxLoadE85, fa.ethanolPct, fa.lamBlendEthSP, fa.lamBlendTab)
	mask := make([]bool, len(xData)*len(yData))
	for r := range yData {
		for c, air := range xData {
			mask[r*len(xData)+c] = air <= maxLoadPerRow[r]
		}
	}
	return mask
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
	petrolMap := baseZ
	var e85Map []float64
	if fa.updater != nil {
		if _, _, mz, err := fa.updater.GetFuelMap("BFuelCal.Map"); err == nil && len(mz) == len(xData)*len(yData) {
			petrolMap = mz
		}
		if _, _, ez, err := fa.updater.GetFuelMap("BFuelCal.StartMap"); err == nil && len(ez) == len(xData)*len(yData) {
			e85Map = ez
		}
	}
	return &InjectorModel{
		InjectorConst: icVals[0],
		BattCorrSP:    sp,
		BattCorrTab:   tab,
		AirXSP:        xData,
		RpmYSP:        yData,
		BFuelMap:      petrolMap,
		E85FuelMap:    e85Map,
		EthanolPct:    fa.ethanolPct,
		EthActMinFuel: fa.ethActMinFuel,
		EthActMaxFuel: fa.ethActMaxFuel,
		AFRE00:        fa.afrE00,
		AFRE85:        fa.afrE85,
	}
}

func (fa *FuelAdjusterWidget) onSelectCell(idx int) {
	if fa.cellInfoLabel == nil {
		return
	}
	cols := len(fa.xAxis)
	cellDesc := fmt.Sprintf("Cell #%d", idx)
	if cols > 0 {
		c := idx % cols
		r := idx / cols
		if c < len(fa.xAxis) && r < len(fa.yAxis) {
			cellDesc = fmt.Sprintf("Cell [%.0f RPM, %.0f mg/c]", fa.yAxis[r], fa.xAxis[c])
		}
	}
	isCL := idx >= 0 && idx < len(fa.lastMask) && fa.lastMask[idx]
	wbSeries := fa.widebandSeries
	if wbSeries == "" {
		wbSeries = defaultWidebandSeries
	}

	if isCL && (fa.sourceMode == sourceModeBoth || fa.sourceMode == sourceModeCL) {
		p := fa.preprocessedCL
		if idx < 0 || idx >= len(p.ValidCounts) {
			return
		}
		trimStr := "-"
		if p.ValidCounts[idx] > 0 && idx < len(p.Values) {
			trimStr = fmt.Sprintf("%+.2f%%", p.Values[idx])
		}
		fa.cellInfoLabel.SetText(fmt.Sprintf(
			"%s (CL: Lambda.LambdaInt) | Valid n / Total n: %d / %d (n_min CL=%d) | %s Trim: %s",
			cellDesc, p.ValidCounts[idx], p.TotalCounts[idx], fa.settings.MinValidSamplesCL, fa.settings.AggregationMethod, trimStr,
		))
		return
	}
	if fa.sourceMode == sourceModeWidebandAll || (!isCL && fa.sourceMode != sourceModeCL) {
		p := fa.preprocessedOL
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
		tgtStr := "-"
		if idx < len(fa.targetLambda) && fa.targetLambda[idx] > 0 {
			tgtStr = fmt.Sprintf("%.3f", fa.targetLambda[idx])
		}
		regionTag := "OL"
		minReq := fa.settings.MinValidSamplesOL
		if isCL {
			regionTag = "CL"
			minReq = fa.settings.MinValidSamplesCL
		}
		fa.cellInfoLabel.SetText(fmt.Sprintf(
			"%s (%s: %s) | Valid n / Total n: %d / %d (n_min %s=%d) | Lambda Raw: %s vs Lag-Aligned: %s (Target: %s)",
			cellDesc, regionTag, wbSeries, p.ValidCounts[idx], p.TotalCounts[idx], regionTag, minReq, rawStr, alStr, tgtStr,
		))
		return
	}
	if isCL {
		fa.cellInfoLabel.SetText(fmt.Sprintf("%s (Closed-Loop — skipped in %s mode)", cellDesc, fa.sourceMode))
	} else {
		fa.cellInfoLabel.SetText(fmt.Sprintf("%s (Open-Loop — skipped in %s mode)", cellDesc, fa.sourceMode))
	}
}

func (fa *FuelAdjusterWidget) cellTolerances() (xTol, yTol float64) {
	xTol = fa.settings.CellXTolerancePct
	yTol = fa.settings.CellYTolerancePct
	if xTol < 1 || xTol > 100 {
		xTol = defaultTolerance
	}
	if yTol < 1 || yTol > 100 {
		yTol = defaultTolerance
	}
	if fa.mb != nil && (fa.mb.xTolerance < 100 || fa.mb.yTolerance < 100) {
		xTol = fa.mb.xTolerance
		yTol = fa.mb.yTolerance
	}
	return xTol, yTol
}

func logFilesHaveSeries(files []LogFileData, name string) bool {
	for _, f := range files {
		if arr := f.Series[name]; len(arr) >= f.N && f.N > 0 {
			return true
		}
	}
	return false
}

func (fa *FuelAdjusterWidget) recalculate() {
	wbSeries := fa.widebandSeries
	if wbSeries == "" {
		wbSeries = defaultWidebandSeries
	}
	mode := fa.sourceMode
	if mode == "" {
		mode = sourceModeBoth
	}

	zSeries := wbSeries
	if mode == sourceModeCL {
		zSeries = "Lambda.LambdaInt"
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
	switch mode {
	case sourceModeBoth:
		fa.ruleBadge.SetText("CL: Lambda.LambdaInt + OL: " + wbSeries)
	case sourceModeWidebandAll:
		fa.ruleBadge.SetText("CL + OL: " + wbSeries + " (Wideband All)")
	case sourceModeCL:
		fa.ruleBadge.SetText("Mode: CLOSED-LOOP ONLY (Airmass <= MaxLoad)")
	default:
		fa.ruleBadge.SetText("Mode: OPEN-LOOP ONLY (" + wbSeries + ", Airmass > MaxLoad)")
	}

	xData, yData, baseZ := fa.getBaseFuelMap(fuelSymbol)
	_, _, otherZ := fa.getBaseFuelMap(otherSymbol)
	mask := fa.getClosedLoopMask(regionSymbol, xData, yData)
	fa.lastMask = mask

	// Keep targetLambda sized to the active fuel map before preprocessing so
	// open-loop samples can interpolate TargetLambda at each sample's (MAF, RPM).
	if len(fa.targetLambda) != len(baseZ) {
		if fa.targetMode == "Match Bin Target (1 / BFuelCal.Map)" {
			fa.targetLambda = BinTargetLambda(baseZ, mask)
		} else {
			fa.resetAutoTarget(xData, yData, regionSymbol)
		}
	}

	var learnedZ []float64
	var counts []int
	var learnedCL, learnedOL []float64
	var countsCL, countsOL []int
	updateBoth := false
	widebandAll := mode == sourceModeWidebandAll
	olIsRatio := false
	minSamplesCL := 1
	minSamplesOL := 1

	if len(fa.logFiles) > 0 {
		inj := fa.loadInjectorModel(xData, yData, baseZ)
		xTol, yTol := fa.cellTolerances()
		minSamplesCL = fa.settings.MinValidSamplesCL
		minSamplesOL = fa.settings.MinValidSamplesOL

		var missingNotes []string
		switch mode {
		case sourceModeBoth:
			updateBoth = true
			olIsRatio = true
			hasCL := logFilesHaveSeries(fa.logFiles, "Lambda.LambdaInt")
			hasOL := logFilesHaveSeries(fa.logFiles, wbSeries)

			prepCL := PreprocessAndBinFuelData(fa.logFiles, "Lambda.LambdaInt", xData, yData, mask, xTol, yTol, fa.settings, inj)
			prepOL := PreprocessAndBinFuelDataWithTarget(fa.logFiles, wbSeries, xData, yData, mask, xTol, yTol, fa.settings, inj, fa.targetLambda)
			fa.preprocessedCL = prepCL
			fa.preprocessedOL = prepOL
			fa.preprocessed = prepOL
			learnedCL = prepCL.Values
			countsCL = prepCL.ValidCounts
			learnedOL = prepOL.CorrectionRatios
			countsOL = prepOL.ValidCounts

			var rawSum, alSum float64
			var rawCnt, alCnt int
			for i := range prepOL.RawLambda {
				if prepOL.RawLambda[i] > 0 {
					rawSum += prepOL.RawLambda[i]
					rawCnt++
				}
				if prepOL.AlignedLambda[i] > 0 {
					alSum += prepOL.AlignedLambda[i]
					alCnt++
				}
			}
			lamNote := "Raw vs Aligned: n/a"
			if rawCnt > 0 && alCnt > 0 {
				lamNote = fmt.Sprintf("Avg OL Lambda Raw: %.3f vs Aligned: %.3f", rawSum/float64(rawCnt), alSum/float64(alCnt))
			}
			rejOL := prepOL.Rejections
			fa.rejectSummaryLabel.SetText(fmt.Sprintf(
				"CL Valid: %d/%d | OL (%s) Valid: %d/%d (Trans: %d, FCut: %d, Knock: %d, Temp: %d, BasePW: %d) | %s (%s)",
				prepCL.Rejections.ValidRows, prepCL.Rejections.TotalRows,
				wbSeries, rejOL.ValidRows, rejOL.TotalRows,
				rejOL.TransRejected, rejOL.FCutRejected, rejOL.KnockRejected, rejOL.TempRejected, rejOL.BasePWRejected,
				lamNote, fa.settings.AggregationMethod,
			))
			if !hasCL {
				missingNotes = append(missingNotes, "Lambda.LambdaInt")
			}
			if !hasOL {
				missingNotes = append(missingNotes, wbSeries)
			}
			for _, m := range prepOL.MissingColumns {
				missingNotes = append(missingNotes, m)
			}
		case sourceModeWidebandAll:
			olIsRatio = true
			prepWB := PreprocessAndBinFuelDataWithTarget(fa.logFiles, wbSeries, xData, yData, mask, xTol, yTol, fa.settings, inj, fa.targetLambda)
			fa.preprocessedCL = PreprocessedFuelGrid{}
			fa.preprocessedOL = prepWB
			fa.preprocessed = prepWB
			learnedZ = prepWB.CorrectionRatios
			counts = prepWB.ValidCounts

			rej := prepWB.Rejections
			var rawSum, alSum float64
			var rawCnt, alCnt int
			for i := range prepWB.RawLambda {
				if prepWB.RawLambda[i] > 0 {
					rawSum += prepWB.RawLambda[i]
					rawCnt++
				}
				if prepWB.AlignedLambda[i] > 0 {
					alSum += prepWB.AlignedLambda[i]
					alCnt++
				}
			}
			lamNote := "Raw vs Aligned: n/a"
			if rawCnt > 0 && alCnt > 0 {
				lamNote = fmt.Sprintf("Avg Cell Lambda Raw: %.3f vs Aligned: %.3f", rawSum/float64(rawCnt), alSum/float64(alCnt))
			}
			fa.rejectSummaryLabel.SetText(fmt.Sprintf(
				"CL+OL (%s) Valid n / Total n: %d / %d | Rejected -> Trans: %d, FCut: %d, Knock: %d, Temp: %d, BasePW: %d | %s (%s)",
				wbSeries, rej.ValidRows, rej.TotalRows, rej.TransRejected, rej.FCutRejected, rej.KnockRejected, rej.TempRejected, rej.BasePWRejected,
				lamNote, fa.settings.AggregationMethod,
			))
			if !logFilesHaveSeries(fa.logFiles, wbSeries) {
				missingNotes = append(missingNotes, wbSeries)
			}
			missingNotes = append(missingNotes, prepWB.MissingColumns...)
		case sourceModeCL:
			prepCL := PreprocessAndBinFuelData(fa.logFiles, "Lambda.LambdaInt", xData, yData, mask, xTol, yTol, fa.settings, inj)
			fa.preprocessedCL = prepCL
			fa.preprocessedOL = PreprocessedFuelGrid{}
			fa.preprocessed = prepCL
			learnedZ = prepCL.Values
			counts = prepCL.ValidCounts
			rej := prepCL.Rejections
			fa.rejectSummaryLabel.SetText(fmt.Sprintf(
				"CL (Lambda.LambdaInt) Valid n / Total n: %d / %d | Rejected -> Trans: %d, FCut: %d, Temp: %d (%s)",
				rej.ValidRows, rej.TotalRows, rej.TransRejected, rej.FCutRejected, rej.TempRejected, fa.settings.AggregationMethod,
			))
			if !logFilesHaveSeries(fa.logFiles, "Lambda.LambdaInt") {
				missingNotes = append(missingNotes, "Lambda.LambdaInt")
			}
		default:
			olIsRatio = true
			prepOL := PreprocessAndBinFuelDataWithTarget(fa.logFiles, wbSeries, xData, yData, mask, xTol, yTol, fa.settings, inj, fa.targetLambda)
			fa.preprocessedCL = PreprocessedFuelGrid{}
			fa.preprocessedOL = prepOL
			fa.preprocessed = prepOL
			learnedZ = prepOL.CorrectionRatios
			counts = prepOL.ValidCounts

			rej := prepOL.Rejections
			var rawSum, alSum float64
			var rawCnt, alCnt int
			for i := range prepOL.RawLambda {
				if prepOL.RawLambda[i] > 0 {
					rawSum += prepOL.RawLambda[i]
					rawCnt++
				}
				if prepOL.AlignedLambda[i] > 0 {
					alSum += prepOL.AlignedLambda[i]
					alCnt++
				}
			}
			lamNote := "Raw vs Aligned: n/a"
			if rawCnt > 0 && alCnt > 0 {
				lamNote = fmt.Sprintf("Avg Cell Lambda Raw: %.3f vs Aligned: %.3f", rawSum/float64(rawCnt), alSum/float64(alCnt))
			}
			fa.rejectSummaryLabel.SetText(fmt.Sprintf(
				"OL (%s) Valid n / Total n: %d / %d | Rejected -> Trans: %d, FCut: %d, Knock: %d, Temp: %d, BasePW: %d | %s (%s)",
				wbSeries, rej.ValidRows, rej.TotalRows, rej.TransRejected, rej.FCutRejected, rej.KnockRejected, rej.TempRejected, rej.BasePWRejected,
				lamNote, fa.settings.AggregationMethod,
			))
			if !logFilesHaveSeries(fa.logFiles, wbSeries) {
				missingNotes = append(missingNotes, wbSeries)
			}
			missingNotes = append(missingNotes, prepOL.MissingColumns...)
		}
		if len(missingNotes) > 0 {
			fa.statusLabel.SetText("Absent columns (skipped): " + strings.Join(missingNotes, ", "))
		}
	} else if fa.mb != nil && len(fa.mb.zData) == len(baseZ) {
		learnedZ = fa.mb.zData
		counts = fa.mb.counts
		if fa.mb.zSeries != "" {
			zSeries = fa.mb.zSeries
		}
		fa.rejectSummaryLabel.SetText("No chronological log files loaded (using raw MatrixBuilder grid)")
	} else {
		fa.preprocessed = PreprocessedFuelGrid{}
		fa.preprocessedCL = PreprocessedFuelGrid{}
		fa.preprocessedOL = PreprocessedFuelGrid{}
		fa.rejectSummaryLabel.SetText("Load one or more log files using \"Add Log(s)...\" to compute fuel adjustments")
	}

	// If matrix dimensions differ, create zero counts
	if !updateBoth && len(learnedZ) != len(baseZ) {
		learnedZ = make([]float64, len(baseZ))
		counts = make([]int, len(baseZ))
	}

	cfg := FuelAdjustmentConfig{
		ZSeries:               zSeries,
		TargetSymbol:          fuelSymbol,
		LearnedZ:              learnedZ,
		Counts:                counts,
		UpdateBoth:            updateBoth,
		WidebandAll:           widebandAll,
		OLIsRatio:             olIsRatio,
		LearnedCL:             learnedCL,
		CountsCL:              countsCL,
		LearnedOL:             learnedOL,
		CountsOL:              countsOL,
		MinSamplesCL:          minSamplesCL,
		MinSamplesOL:          minSamplesOL,
		CurrentFuel:           baseZ,
		OtherFuel:             otherZ,
		EthanolPct:            fa.ethanolPct,
		EthActMinFuel:         fa.ethActMinFuel,
		EthActMaxFuel:         fa.ethActMaxFuel,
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
		fa.targetViewer.Refresh()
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

	if updateBoth || widebandAll {
		fa.statsLabel.SetText(fmt.Sprintf("%s | Updated: %d (CL: %d, OL: %d) | Skipped: %d | Avg Δ: %+.2f",
			fuelSymbol, res.UpdatedCells, res.UpdatedCL, res.UpdatedOL, res.SkippedCells, res.AvgDelta))
	} else {
		fa.statsLabel.SetText(fmt.Sprintf("%s | Updated: %d | Skipped: %d | Avg Δ: %+.2f",
			fuelSymbol, res.UpdatedCells, res.SkippedCells, res.AvgDelta))
	}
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
