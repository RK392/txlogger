package common

import (
	"math"
	"strconv"
	"strings"
)

// CleanFloat eliminates trailing IEEE-754 binary64 arithmetic noise (such as
// 113 * 0.01 = 1.1300000000000001 or 700 * 0.001 = 0.7000000000000001) by
// rounding finite non-zero values to 12 significant decimal digits and
// normalizing -0 to 0. Twelve significant digits preserves exact binary
// fractions used by Trionic (1/128, 1/256, 1/512, 1/1024) while stripping
// 1-ULP multiplication drift in decimal-scaled ECU maps.
func CleanFloat(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	if v == 0 {
		return 0
	}
	s := strconv.FormatFloat(v, 'g', 12, 64)
	c, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return v
	}
	if c == 0 {
		return 0
	}
	return c
}

// CleanScaledFloat removes IEEE-754 multiplication noise introduced by
// scaling raw ECU integer values by cf (e.g. float64(113) * 0.01). Exact
// powers of two (1, 1/128, 1/256, 1/512, 1/1024, etc.) are already exact in
// binary64 and are returned untouched (with -0 normalized to 0). Decimal
// correction factors with 0..6 fractional digits (0.1, 0.01, 0.001, 0.004,
// 0.012, 10, 100, etc.) are rounded to their exact decimal precision so both
// JSON serialization and decimal string formatting produce clean shortest
// representations without losing any representable precision.
func CleanScaledFloat(v, cf float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	if v == 0 {
		return 0
	}
	if cf == 0 {
		cf = 1
	}
	absCF := math.Abs(cf)
	if isExactPowerOfTwo(absCF) {
		return v
	}
	s := strconv.FormatFloat(absCF, 'f', -1, 64)
	decimals := 0
	if dot := strings.IndexByte(s, '.'); dot >= 0 {
		decimals = len(s) - dot - 1
	}
	if decimals == 0 {
		r := math.Round(v)
		if r == 0 {
			return 0
		}
		return r
	}
	if decimals <= 6 && math.Abs(v) < 1e9 {
		scale := math.Pow10(decimals)
		r := math.Round(v*scale) / scale
		if r == 0 {
			return 0
		}
		return r
	}
	return CleanFloat(v)
}

func isExactPowerOfTwo(x float64) bool {
	if x <= 0 || math.IsNaN(x) || math.IsInf(x, 0) {
		return false
	}
	m, _ := math.Frexp(x)
	return m == 0.5
}

// FormatCleanFloat formats v for clipboard / txlogger_string output without
// IEEE-754 formatting noise (e.g. "1.13" instead of "1.1300000000000001") and
// avoids scientific notation for normal ECU engineering ranges.
func FormatCleanFloat(v float64) string {
	c := CleanFloat(v)
	if math.IsNaN(c) || math.IsInf(c, 0) {
		return strconv.FormatFloat(c, 'g', -1, 64)
	}
	if c == 0 {
		return "0"
	}
	abs := math.Abs(c)
	if abs >= 1e-6 && abs < 1e12 {
		return strconv.FormatFloat(c, 'f', -1, 64)
	}
	return strconv.FormatFloat(c, 'g', -1, 64)
}
