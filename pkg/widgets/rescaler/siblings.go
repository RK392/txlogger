package rescaler

import (
	"fmt"
	"math"
	"sort"
	"strings"

	symbol "github.com/roffe/ecusymbol"
	_ "github.com/roffe/txlogger/pkg/ecuaxes"
)

// BoundsMode controls how values outside the original axis endpoints are
// computed when rescaling a map onto extended axes.
type BoundsMode int

const (
	// BoundsClamp clamps queries outside the original axis endpoints to the
	// nearest edge cell (no extrapolation).
	BoundsClamp BoundsMode = iota
	// BoundsExtrapolate linearly extends the edge slope beyond the original
	// axis endpoints (clamped to the symbol's underlying integer bounds when
	// bounds are provided).
	BoundsExtrapolate
)

func (m BoundsMode) String() string {
	switch m {
	case BoundsExtrapolate:
		return "Linear Extrapolate"
	default:
		return "Clamp"
	}
}

// SiblingMap describes another map in the loaded binary that shares the X
// and/or Y axis of the primary map being rescaled.
type SiblingMap struct {
	Name                   string
	XAxisName, YAxisName   string
	SharesX, SharesY       bool
	IsAdaptation           bool // true for runtime adaptation tables (e.g. MyrtilosAdap.WBLambda_FFMap)
	Selected               bool // default true for calibration maps, false for live adaptation tables
	XData, YData, ZData    []float64
	XPrecision, YPrecision int
	ZPrecision             int
	HasBounds              bool
	MinVal, MaxVal         float64
}

// ShareLabel returns a human-readable summary of which axis(es) the sibling
// shares with the primary map.
func (s SiblingMap) ShareLabel() string {
	switch {
	case s.SharesX && s.SharesY:
		return "shares X & Y"
	case s.SharesX:
		return "shares X"
	case s.SharesY:
		return "shares Y"
	default:
		return ""
	}
}

// SiblingResult holds the rescaled surface computed for one selected sibling.
type SiblingResult struct {
	Name         string
	XAxisName    string
	YAxisName    string
	NewX, NewY   []float64
	NewZ         []float64
	ClampedCount int
	Changed      bool
}

// SymbolEngineeringBounds returns the exact inclusive [minVal, maxVal] range
// representable by sym's underlying raw integer type, correction factor, and
// T5 offset so extrapolated values never overflow or wrap on EncodeFloat64s.
func SymbolEngineeringBounds(sym *symbol.Symbol) (minVal, maxVal float64, ok bool) {
	if sym == nil {
		return 0, 0, false
	}
	signed := sym.Type&symbol.SIGNED == symbol.SIGNED
	char := sym.Type&symbol.CHAR == symbol.CHAR
	long := sym.Type&symbol.LONG == symbol.LONG
	bits := 16
	switch {
	case char && long:
		// Matches ecusymbol: CHAR|LONG is treated as signed 16-bit/32-bit
		// depending on width; keep signed flag consistent with EncodeFloat64s.
		signed = true
	case char:
		bits = 8
	case long:
		bits = 32
	}

	var lo, hi float64
	if signed {
		lo = -float64(int64(1) << (bits - 1))
		hi = float64((int64(1) << (bits - 1)) - 1)
	} else {
		lo = 0
		hi = float64((uint64(1) << bits) - 1)
	}

	cf := sym.Correctionfactor
	if cf == 0 {
		cf = 1
	}
	offset := symbol.T5Offsets[sym.Name]
	a := lo*cf + offset
	b := hi*cf + offset
	if a > b {
		a, b = b, a
	}
	return a, b, true
}

// IsRuntimeAdaptation reports whether sym is a live/runtime adaptation table
// (such as MyrtilosAdap.WBLambda_FFMap or WBLambda_FeedbackMap) rather than a
// static calibration map.
func IsRuntimeAdaptation(sym *symbol.Symbol) bool {
	if sym == nil {
		return false
	}
	if strings.Contains(sym.Name, "Adap.") {
		return true
	}
	// Non-KONST symbols outside Cal.* families are runtime RAM/adaptation arrays.
	if sym.Type&symbol.KONST == 0 && !strings.Contains(sym.Name, "Cal.") {
		return true
	}
	return false
}

// DiscoverSiblings queries ecusymbol's axis collection for ecuType and returns
// every other map present in fw that shares xAxisName and/or yAxisName with
// primaryMap. Aliases that resolve to the same symbol address as primaryMap or
// an already-discovered sibling are deduplicated. Calibration maps are sorted
// first (Selected=true), followed by runtime adaptation tables (Selected=false).
func DiscoverSiblings(
	ecuType symbol.ECUType,
	fw symbol.FirmwareFile,
	primaryMap, xAxisName, yAxisName string,
) []SiblingMap {
	if fw == nil || (xAxisName == "" && yAxisName == "") {
		return nil
	}

	seenAddr := make(map[uint32]bool)
	seenName := map[string]bool{primaryMap: true}
	if pSym := fw.GetByName(primaryMap); pSym != nil && pSym.Address != 0 {
		seenAddr[pSym.Address] = true
	}

	ac := symbol.GetAxisCollection(ecuType)
	names := make([]string, 0, len(ac))
	for name := range ac {
		names = append(names, name)
	}
	sort.Strings(names)

	var out []SiblingMap
	for _, name := range names {
		if seenName[name] {
			continue
		}
		ax := ac[name]
		sharesX := xAxisName != "" && (ax.X == xAxisName || ax.Y == xAxisName)
		sharesY := yAxisName != "" && (ax.Y == yAxisName || ax.X == yAxisName)
		if !sharesX && !sharesY {
			continue
		}

		symZ := fw.GetByName(name)
		if symZ == nil {
			continue
		}
		if symZ.Address != 0 && seenAddr[symZ.Address] {
			continue
		}
		zData := symZ.Float64s()
		if len(zData) == 0 {
			continue
		}

		var xData, yData []float64
		xPrec, yPrec := 0, 0
		if ax.X != "" {
			sx := fw.GetByName(ax.X)
			if sx == nil {
				continue
			}
			xData = sx.Float64s()
			xPrec = symbol.GetPrecision(sx.Correctionfactor)
		} else {
			xData = []float64{0}
		}
		if ax.Y != "" {
			sy := fw.GetByName(ax.Y)
			if sy == nil {
				continue
			}
			yData = sy.Float64s()
			yPrec = symbol.GetPrecision(sy.Correctionfactor)
		} else {
			yData = []float64{0}
		}
		if len(xData) == 0 || len(yData) == 0 || len(xData)*len(yData) != len(zData) {
			continue
		}

		isAdap := IsRuntimeAdaptation(symZ)
		minV, maxV, hasBounds := SymbolEngineeringBounds(symZ)

		seenName[name] = true
		if symZ.Address != 0 {
			seenAddr[symZ.Address] = true
		}

		out = append(out, SiblingMap{
			Name:         name,
			XAxisName:    ax.X,
			YAxisName:    ax.Y,
			SharesX:      sharesX,
			SharesY:      sharesY,
			IsAdaptation: isAdap,
			Selected:     !isAdap,
			XData:        xData,
			YData:        yData,
			ZData:        zData,
			XPrecision:   xPrec,
			YPrecision:   yPrec,
			ZPrecision:   symbol.GetPrecision(symZ.Correctionfactor),
			HasBounds:    hasBounds,
			MinVal:       minV,
			MaxVal:       maxV,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].IsAdaptation != out[j].IsAdaptation {
			return !out[i].IsAdaptation
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// axisBracket locates the bracketing indices (i0, i1) and interpolation factor
// t for value along ascending axis under mode. Under BoundsExtrapolate, t may
// be < 0 (below axis[0]) or > 1 (above axis[n-1]) using the nearest edge
// segment slope.
func axisBracket(axis []float64, value float64, mode BoundsMode) (i0, i1 int, t float64) {
	n := len(axis)
	if n <= 1 {
		return 0, 0, 0
	}
	if value <= axis[0] {
		if mode == BoundsExtrapolate {
			dx := axis[1] - axis[0]
			if dx != 0 {
				return 0, 1, (value - axis[0]) / dx
			}
		}
		return 0, 0, 0
	}
	if value >= axis[n-1] {
		if mode == BoundsExtrapolate {
			dx := axis[n-1] - axis[n-2]
			if dx != 0 {
				return n - 2, n - 1, (value - axis[n-2]) / dx
			}
		}
		return n - 1, n - 1, 0
	}

	left, right := 0, n-1
	for right-left > 1 {
		mid := (left + right) / 2
		if axis[mid] > value {
			right = mid
		} else {
			left = mid
		}
	}
	dx := axis[right] - axis[left]
	if dx == 0 {
		return left, left, 0
	}
	return left, right, (value - axis[left]) / dx
}

// RescaleWithMode resamples z (defined on oldX × oldY, row-major row=Y col=X)
// onto newX × newY using either clamped or linearly extrapolated edge behavior.
func RescaleWithMode(oldX, oldY, z, newX, newY []float64, mode BoundsMode) []float64 {
	out, _ := RescaleBounded(oldX, oldY, z, newX, newY, mode, false, 0, 0)
	return out
}

// RescaleBounded resamples z onto newX × newY under mode, clamping every cell
// into [minVal, maxVal] when hasBounds is true and returning the count of cells
// that hit those bounds.
func RescaleBounded(
	oldX, oldY, z, newX, newY []float64,
	mode BoundsMode,
	hasBounds bool,
	minVal, maxVal float64,
) ([]float64, int) {
	nxOld := len(oldX)
	nyOld := len(oldY)
	nxNew := len(newX)
	nyNew := len(newY)
	out := make([]float64, nxNew*nyNew)
	if nxOld == 0 || nyOld == 0 || len(z) < nxOld*nyOld {
		return out, 0
	}

	clamped := 0
	for yi, yv := range newY {
		y0, y1, ty := axisBracket(oldY, yv, mode)
		row0 := y0 * nxOld
		row1 := y1 * nxOld
		for xi, xv := range newX {
			x0, x1, tx := axisBracket(oldX, xv, mode)
			v00 := z[row0+x0]
			v01 := z[row0+x1]
			v10 := z[row1+x0]
			v11 := z[row1+x1]

			vx0 := v00 + tx*(v01-v00)
			vx1 := v10 + tx*(v11-v10)
			v := vx0 + ty*(vx1-vx0)

			if math.IsNaN(v) || math.IsInf(v, 0) {
				v = v00
			}
			if hasBounds {
				if v < minVal {
					v = minVal
					clamped++
				} else if v > maxVal {
					v = maxVal
					clamped++
				}
			}
			out[yi*nxNew+xi] = v
		}
	}
	return out, clamped
}

func floatSlicesEqual(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if math.Abs(a[i]-b[i]) > 1e-9 {
			return false
		}
	}
	return true
}

// ComputeSiblingResults computes the rescaled surfaces for all selected sibling
// maps given the primary map's edited axes (primaryXName/newX, primaryYName/newY)
// and out-of-bounds mode.
func ComputeSiblingResults(
	primaryXName, primaryYName string,
	newX, newY []float64,
	siblings []SiblingMap,
	mode BoundsMode,
) []SiblingResult {
	results := make([]SiblingResult, 0, len(siblings))
	for _, sib := range siblings {
		if !sib.Selected {
			continue
		}
		sibNewX := sib.XData
		if primaryXName != "" && sib.XAxisName == primaryXName {
			sibNewX = newX
		} else if primaryYName != "" && sib.XAxisName == primaryYName {
			sibNewX = newY
		}

		sibNewY := sib.YData
		if primaryYName != "" && sib.YAxisName == primaryYName {
			sibNewY = newY
		} else if primaryXName != "" && sib.YAxisName == primaryXName {
			sibNewY = newX
		}

		if floatSlicesEqual(sib.XData, sibNewX) && floatSlicesEqual(sib.YData, sibNewY) {
			// Neither of this sibling's axes actually changed; keep exact values.
			results = append(results, SiblingResult{
				Name:      sib.Name,
				XAxisName: sib.XAxisName,
				YAxisName: sib.YAxisName,
				NewX:      append([]float64(nil), sibNewX...),
				NewY:      append([]float64(nil), sibNewY...),
				NewZ:      append([]float64(nil), sib.ZData...),
				Changed:   false,
			})
			continue
		}

		newZ, clamped := RescaleBounded(
			sib.XData, sib.YData, sib.ZData,
			sibNewX, sibNewY,
			mode,
			sib.HasBounds, sib.MinVal, sib.MaxVal,
		)
		results = append(results, SiblingResult{
			Name:         sib.Name,
			XAxisName:    sib.XAxisName,
			YAxisName:    sib.YAxisName,
			NewX:         append([]float64(nil), sibNewX...),
			NewY:         append([]float64(nil), sibNewY...),
			NewZ:         newZ,
			ClampedCount: clamped,
			Changed:      true,
		})
	}
	return results
}

// ApplyRescaleToFirmware atomically validates and writes the edited X/Y axes,
// the primary map, and every selected sibling map into fw. If any encoding or
// SetData call fails, all previously mutated symbols are rolled back to their
// original bytes before returning an error.
func ApplyRescaleToFirmware(
	fw symbol.FirmwareFile,
	xAxisName, yAxisName, primaryMap string,
	newX, newY, newZ []float64,
	siblings []SiblingResult,
) ([]string, error) {
	if fw == nil {
		return nil, fmt.Errorf("no binary loaded")
	}

	type pendingWrite struct {
		sym  *symbol.Symbol
		orig []byte
		next []byte
	}
	var writes []pendingWrite
	seen := make(map[string]bool)

	stage := func(name string, vals []float64) error {
		if name == "" || seen[name] {
			return nil
		}
		sym := fw.GetByName(name)
		if sym == nil {
			return fmt.Errorf("symbol %s not found in binary", name)
		}
		if minV, maxV, ok := SymbolEngineeringBounds(sym); ok {
			clamped := make([]float64, len(vals))
			for i, v := range vals {
				if v < minV {
					v = minV
				} else if v > maxV {
					v = maxV
				}
				clamped[i] = v
			}
			vals = clamped
		}
		encoded := sym.EncodeFloat64s(vals)
		if len(encoded) != int(sym.Length) {
			return fmt.Errorf("encoded byte length mismatch for %s: got %d, want %d", name, len(encoded), sym.Length)
		}
		orig := append([]byte(nil), sym.Bytes()...)
		writes = append(writes, pendingWrite{sym: sym, orig: orig, next: encoded})
		seen[name] = true
		return nil
	}

	if xAxisName != "" {
		if err := stage(xAxisName, newX); err != nil {
			return nil, err
		}
	}
	if yAxisName != "" {
		if err := stage(yAxisName, newY); err != nil {
			return nil, err
		}
	}
	if err := stage(primaryMap, newZ); err != nil {
		return nil, err
	}

	updatedMaps := []string{primaryMap}
	for _, sib := range siblings {
		if !sib.Changed {
			continue
		}
		if err := stage(sib.Name, sib.NewZ); err != nil {
			return nil, err
		}
		updatedMaps = append(updatedMaps, sib.Name)
	}

	// Commit all staged writes; roll back on any failure.
	for i, w := range writes {
		if err := w.sym.SetData(w.next); err != nil {
			for j := i - 1; j >= 0; j-- {
				_ = writes[j].sym.SetData(writes[j].orig)
			}
			return nil, fmt.Errorf("writing %s: %w", w.sym.Name, err)
		}
	}
	return updatedMaps, nil
}
