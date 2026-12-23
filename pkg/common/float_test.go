package common

import (
	"encoding/json"
	"math"
	"testing"
)

func TestCleanScaledFloatAndFormat(t *testing.T) {
	tests := []struct {
		name     string
		raw      int
		cf       float64
		wantJSON string
		wantStr  string
	}{
		{"BFuelCal 1.13", 113, 0.01, "1.13", "1.13"},
		{"BFuelCal 0.94", 94, 0.01, "0.94", "0.94"},
		{"BFuelCal 0.95", 95, 0.01, "0.95", "0.95"},
		{"IgnNorm 4.8", 48, 0.1, "4.8", "4.8"},
		{"IgnNorm 3.4", 34, 0.1, "3.4", "3.4"},
		{"IgnNorm -3.8", -38, 0.1, "-3.8", "-3.8"},
		{"KnkFuel 1.003", 1003, 0.001, "1.003", "1.003"},
		{"KnkFuel 1.15", 1150, 0.001, "1.15", "1.15"},
		{"MAF LoadYSP 0.7", 700, 0.001, "0.7", "0.7"},
		{"MAF LoadYSP 1.4", 1400, 0.001, "1.4", "1.4"},
		{"T5 0.004 step", 3, 0.004, "0.012", "0.012"},
		{"T5 3bar 0.012 step", 115, 0.012, "1.38", "1.38"},
		{"Power-of-two 1/128", 1, 0.0078125, "0.0078125", "0.0078125"},
		{"Power-of-two 1/1024", 1, 0.0009765625, "0.0009765625", "0.0009765625"},
		{"Power-of-two 1023/1024", 1023, 0.0009765625, "0.9990234375", "0.9990234375"},
		{"Integer scale 1", 1400, 1, "1400", "1400"},
		{"Zero", 0, 0.01, "0", "0"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			noisy := float64(tc.raw) * tc.cf
			cleaned := CleanScaledFloat(noisy, tc.cf)

			jb, err := json.Marshal(cleaned)
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			if string(jb) != tc.wantJSON {
				t.Errorf("JSON(CleanScaledFloat(%v, %v)) = %s, want %s", noisy, tc.cf, jb, tc.wantJSON)
			}
			if got := FormatCleanFloat(noisy); got != tc.wantStr {
				t.Errorf("FormatCleanFloat(%v) = %q, want %q", noisy, got, tc.wantStr)
			}
			if got := FormatCleanFloat(cleaned); got != tc.wantStr {
				t.Errorf("FormatCleanFloat(cleaned %v) = %q, want %q", cleaned, got, tc.wantStr)
			}
		})
	}

	// Negative zero must normalize to "0", never "-0".
	negZero := math.Copysign(0, -1)
	if got := FormatCleanFloat(negZero); got != "0" {
		t.Errorf("FormatCleanFloat(-0) = %q, want \"0\"", got)
	}
	if got := CleanScaledFloat(negZero, 0.01); math.Signbit(got) || got != 0 {
		t.Errorf("CleanScaledFloat(-0, 0.01) = %v (signbit=%v), want +0", got, math.Signbit(got))
	}
}
