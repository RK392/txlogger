package presets

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"fyne.io/fyne/v2/test"
	symbol "github.com/roffe/ecusymbol"
)

// isolate gives the test an empty Map and restores the package's Map when the
// test ends, since Map is shared package state.
func isolate(t *testing.T) {
	t.Helper()
	saved := Map
	Map = map[string]string{}
	t.Cleanup(func() { Map = saved })
}

// Each of the four built-in presets is valid JSON that decodes, through Get,
// into a non-empty list of complete symbols (name, length and correction
// factor set) with no symbol listed twice.
func TestDefaultsDecode(t *testing.T) {
	isolate(t)
	maps.Copy(Map, defaults)

	want := []string{"T5 Dash", "T7 Dash", "T7 Dash+Boost", "T8 Dash"}
	if got := slices.Sorted(maps.Keys(defaults)); !slices.Equal(got, want) {
		t.Fatalf("defaults = %v, want %v", got, want)
	}
	for _, name := range want {
		syms, err := Get(name)
		if err != nil {
			t.Fatalf("Get(%q): %v", name, err)
		}
		if len(syms) == 0 {
			t.Fatalf("%s has no symbols", name)
		}
		seen := map[string]bool{}
		for _, s := range syms {
			if s.Name == "" || s.Length == 0 || s.Correctionfactor == 0 {
				t.Errorf("%s: incomplete symbol %+v", name, s)
			}
			if seen[s.Name] {
				t.Errorf("%s lists %s twice", name, s.Name)
			}
			seen[s.Name] = true
		}
	}
}

// Names lists every preset in Map in sorted order.
func TestNamesSorted(t *testing.T) {
	isolate(t)
	Map["b"], Map["A"], Map["a"] = "[]", "[]", "[]"
	if got := strings.Join(Names(), ","); got != "A,a,b" {
		t.Errorf("Names = %s, want A,a,b", got)
	}
}

// IsSystem is true only for the built-in presets, whether or not they are in
// Map at the moment.
func TestIsSystem(t *testing.T) {
	isolate(t)
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"T5 Dash", true},
		{"T7 Dash", true},
		{"T7 Dash+Boost", true},
		{"T8 Dash", true},
		{"t7 dash", false},
		{"My preset", false},
		{"", false},
	} {
		if got := IsSystem(tc.name); got != tc.want {
			t.Errorf("IsSystem(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Set stores the symbols as JSON under the name and Get decodes them back;
// a later Set replaces the earlier one.
func TestSetGetRoundTrip(t *testing.T) {
	isolate(t)
	in := []*symbol.Symbol{
		{Name: "In.v_Vehicle", Number: 3408, Address: 0xF0EA12, Length: 2, Type: 0x21, Correctionfactor: 0.1, Unit: "Km/h"},
		{Name: "ECMStat.ST_ActiveAirDem", Number: 3753, Address: 0xF0EF8A, Length: 1, Type: 0x24, Correctionfactor: 1},
	}
	if err := Set("mine", in); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if !strings.Contains(Map["mine"], `"Name":"In.v_Vehicle"`) {
		t.Errorf("stored JSON = %s", Map["mine"])
	}
	out, err := Get("mine")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(out) != len(in) {
		t.Fatalf("Get returned %d symbols, want %d", len(out), len(in))
	}
	for i := range in {
		if !reflect.DeepEqual(out[i], in[i]) {
			t.Errorf("symbol %d = %+v, want %+v", i, *out[i], *in[i])
		}
	}

	if err := Set("mine", in[:1]); err != nil {
		t.Fatalf("second Set: %v", err)
	}
	if out, _ := Get("mine"); len(out) != 1 {
		t.Errorf("after replace Get returned %d symbols, want 1", len(out))
	}
}

// Set and Delete refuse built-in presets and leave Map untouched.
func TestSystemPresetsAreReadOnly(t *testing.T) {
	isolate(t)
	maps.Copy(Map, defaults)
	before := Map["T7 Dash"]

	if err := Set("T7 Dash", nil); err == nil {
		t.Error("Set on a system preset succeeded")
	}
	if err := Delete("T7 Dash"); err == nil {
		t.Error("Delete on a system preset succeeded")
	}
	if Map["T7 Dash"] != before {
		t.Error("system preset was modified")
	}
}

// Delete removes a user preset, after which Get reports it as not found;
// deleting a name that does not exist is not an error.
func TestDelete(t *testing.T) {
	isolate(t)
	Map["mine"] = "[]"
	if err := Delete("mine"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := Map["mine"]; ok {
		t.Error("preset still in Map")
	}
	if _, err := Get("mine"); err == nil || err.Error() != "preset not found" {
		t.Errorf("Get after Delete = %v, want preset not found", err)
	}
	if err := Delete("never existed"); err != nil {
		t.Errorf("Delete of a missing preset = %v", err)
	}
}

// Get returns the JSON decode error for a preset whose stored data is corrupt.
func TestGetCorrupt(t *testing.T) {
	isolate(t)
	Map["broken"] = `[{"Name":`
	if syms, err := Get("broken"); err == nil {
		t.Errorf("Get = %v, nil; want a decode error", syms)
	}
}

// Save stores Map as JSON in the "presets" preference, and Load restores the
// user presets from it while putting back the built-in presets on top of any
// stored copy of them.
func TestSaveLoad(t *testing.T) {
	isolate(t)
	app := test.NewTempApp(t)

	Map["mine"] = `[{"Name":"Rpm"}]`
	Map["T5 Dash"] = `[]` // a stale or tampered copy of a system preset
	if err := Save(app); err != nil {
		t.Fatalf("Save: %v", err)
	}
	var stored map[string]string
	if err := json.Unmarshal([]byte(app.Preferences().String("presets")), &stored); err != nil {
		t.Fatalf("stored preference is not JSON: %v", err)
	}
	if stored["mine"] != Map["mine"] {
		t.Errorf("stored mine = %q", stored["mine"])
	}

	Map = map[string]string{}
	if err := Load(app); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if Map["mine"] != `[{"Name":"Rpm"}]` {
		t.Errorf("user preset after Load = %q", Map["mine"])
	}
	for name, data := range defaults {
		if Map[name] != data {
			t.Errorf("system preset %q not restored by Load", name)
		}
	}
	if got := len(Names()); got != len(defaults)+1 {
		t.Errorf("Names has %d entries, want %d", got, len(defaults)+1)
	}
}

// Load with no stored preference installs just the built-in presets, and a
// corrupt preference is reported as an error.
func TestLoadEmptyAndCorrupt(t *testing.T) {
	isolate(t)
	app := test.NewTempApp(t)

	if err := Load(app); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !maps.Equal(Map, defaults) {
		t.Errorf("Map after Load = %v, want the defaults", slices.Sorted(maps.Keys(Map)))
	}

	app.Preferences().SetString("presets", "{not json")
	if err := Load(app); err == nil {
		t.Error("Load of a corrupt preference succeeded")
	}
}

// TestTxpTuningPresetsDecodeAndMeetToolContracts validates the shipped T7
// tuning .txp presets in presets/: clean JSON decode, unique complete symbols,
// within T7 KWP 0xF0 limits (<= 60 slots, <= 255 payload bytes), exact byte
// budgets, and complete coverage of every channel required by txlogger's
// boost, fuel, injector, live-tune, and redundant-air tools.
func TestTxpTuningPresetsDecodeAndMeetToolContracts(t *testing.T) {
	cases := []struct {
		file       string
		wantCount  int
		wantBytes  int
		required   []string
		disallowed []string
	}{
		{
			file:      "T7_TuneBoost.txp",
			wantCount: 32,
			wantBytes: 63,
			required: []string{
				// BoostTuner required channels + LiveTune Boost + Base Boost Calibrator + full EU0DF25O PWM sum
				"ActualIn.n_Engine",
				"Out.X_AccPedal",
				"In.v_Vehicle",
				"MAF.m_AirInlet",
				"MAF.m_AirInletBoost",
				"Boost.SetValue",
				"AirComp.LimComp",
				"BoostProt.ST_PPartEnable",
				"BoostProt.ST_IPartEnable",
				"ECMStat.ST_ActiveAirDem",
				"Out.PWM_BoostCntrl",
				"BoostProt.RegConValue",
				"BoostProt.PFac",
				"BoostProt.IFac",
				"BoostProt.DFac",
				"BoostProt.LoadDiff",
				"BoostProt.PWMCalc",
				"BoostProt.ST_PWM2Perc",
				"BoostProt.OffsetHighAlt",
				"BoostProt.OffsetTemp",
				"BoostProt.pwm_E85adj",
				"BoostProt.NoiseReduction",
				"BoostAdap.Adaption",
				"ActualIn.p_AirInlet",
				"In.p_AirBefThrottle",
				"ActualIn.T_Engine",
				"ActualIn.T_AirInlet",
				"FCut.CutStatus",
				"Out.CMD_Bypass",
				"In.X_ActualGear",
				"IgnProt.fi_Offset",
				"KnkDetAdap.KnkCntCyl",
			},
			disallowed: []string{
				"MissfAdap.MissfCntCyl",
				"m_Request",
				"Boost.AirMasterStatus",
			},
		},
		{
			file:      "T7_TuneFuel.txp",
			wantCount: 23,
			wantBytes: 50,
			required: []string{
				// FuelAdjuster (CL+OL), InjectorAnalyzer, LiveTune Fuel, EU0DF25O fuel diagnostics
				"ActualIn.n_Engine",
				"Out.X_AccPedal",
				"In.v_Vehicle",
				"MAF.m_AirInlet",
				"MAF.m_AirInletFuel",
				"m_Request",
				"ECMStat.ST_ActiveAirDem",
				"ActualIn.p_AirInlet",
				"Lambda.LambdaInt",
				"Lambda.Status",
				"AdpFuelAdap.MulFuelAdapt",
				"E85.X_EthanolActual",
				"BFuelProt.t_InjActual",
				"FCut.CutStatus",
				"TransProt.ActualFactor",
				"Purge.m_AirPrg",
				"ActualIn.U_Batt",
				"ActualIn.T_Engine",
				"ActualIn.T_AirInlet",
				"In.X_ActualGear",
				"IgnProt.fi_Offset",
				"Out.fi_Ignition",
				"KnkDetAdap.KnkCntCyl",
			},
			disallowed: []string{
				"MissfAdap.MissfCntCyl",
				"AdpFuelAdap.AddFuelAdapt",
				"ECMStat.p_Diff",
				"In.p_AirBefThrottle",
				"Out.CMD_Bypass",
			},
		},
		{
			file:      "T7_RedundantAirMap.txp",
			wantCount: 14,
			wantBytes: 23,
			required: []string{
				"ActualIn.n_Engine",
				"Out.X_AccPedal",
				"MAFProt.LoadPointer",
				"MAF.m_AirInlet",
				"MAF.m_AirFromp_AirInlet",
				"ActualIn.p_AirInlet",
				"ActualIn.T_Engine",
				"ActualIn.T_AirInlet",
				"Purge.m_AirPrg",
				"FCut.CutStatus",
				"Trans.ST_Active",
				"Out.CMD_Bypass",
				"Fault.Q_AirInlet",
				"Fault.p_AirInlet",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			path := filepath.Join("..", "..", "presets", tc.file)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			var syms []*symbol.Symbol
			if err := json.Unmarshal(raw, &syms); err != nil {
				t.Fatalf("unmarshal %s: %v", tc.file, err)
			}
			if len(syms) != tc.wantCount {
				t.Fatalf("%s symbol count = %d, want %d", tc.file, len(syms), tc.wantCount)
			}
			if len(syms) > 60 {
				t.Errorf("%s exceeds T7 0xF0 max 60 slots: %d", tc.file, len(syms))
			}

			seen := make(map[string]bool, len(syms))
			totalBytes := 0
			for _, s := range syms {
				if s.Name == "" || s.Length == 0 || s.Correctionfactor == 0 || s.Address == 0 {
					t.Errorf("%s has incomplete symbol %+v", tc.file, s)
				}
				if seen[s.Name] {
					t.Errorf("%s lists %q more than once", tc.file, s.Name)
				}
				seen[s.Name] = true
				totalBytes += int(s.Length)
			}
			if totalBytes > 255 {
				t.Errorf("%s exceeds T7 0xF0 max 255 payload bytes: %d", tc.file, totalBytes)
			}
			if totalBytes != tc.wantBytes {
				t.Errorf("%s total payload bytes = %d, want %d", tc.file, totalBytes, tc.wantBytes)
			}
			for _, req := range tc.required {
				if !seen[req] {
					t.Errorf("%s missing required symbol %q", tc.file, req)
				}
			}
			for _, bad := range tc.disallowed {
				if seen[bad] {
					t.Errorf("%s should not include trimmed symbol %q", tc.file, bad)
				}
			}
		})
	}
}
