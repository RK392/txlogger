package tuningpack

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	symbol "github.com/roffe/ecusymbol"
)

// fakeFW is an in-memory symbol.FirmwareFile backed by raw flash bytes for
// deterministic round-trip testing, including checksum recalculation on Save.
type fakeFW struct {
	*symbol.Collection
	raw      []byte
	checksum uint32
}

func newFakeT7FW() *fakeFW {
	raw := make([]byte, 0x80000) // 512 KB T7 flash size
	col := symbol.NewCollection()

	addSym := func(name string, addr uint32, typ uint8, cf float64, vals []float64) {
		sym := &symbol.Symbol{
			Name:             name,
			Address:          addr,
			Type:             typ,
			Correctionfactor: cf,
		}
		enc := sym.EncodeFloat64s(vals)
		sym.Length = uint16(len(enc))
		_ = sym.SetData(enc)
		copy(raw[addr:], enc)
		col.Add(sym)
	}

	// 2x2 BFuelCal.Map (uint16, cf=0.01) + axes
	addSym("BFuelCal.AirXSP", 0x10000, symbol.KONST, 1.0, []float64{100, 500})
	addSym("BFuelCal.RpmYSP", 0x10010, symbol.KONST, 1.0, []float64{1000, 4000})
	addSym("BFuelCal.Map", 0x10020, symbol.KONST, 0.01, []float64{1.00, 1.05, 1.10, 1.15})

	// Scalar InjCorrCal.InjectorConst (uint16, cf=1.0)
	addSym("InjCorrCal.InjectorConst", 0x10040, symbol.KONST, 1.0, []float64{261})

	// 1D InjCorrCal.BattCorrSP & BattCorrTab (3 elements)
	addSym("InjCorrCal.BattCorrSP", 0x10050, symbol.KONST, 0.1, []float64{12.0, 13.0, 14.0})
	addSym("InjCorrCal.BattCorrTab", 0x10060, symbol.KONST, 1.0, []float64{650, 570, 500})

	// Non-core symbol to verify core vs all filtering
	addSym("IdleCal.n_EngNomDrive", 0x10080, symbol.KONST, 1.0, []float64{850, 820})

	fw := &fakeFW{Collection: col, raw: raw}
	fw.updateChecksum()
	return fw
}

func (f *fakeFW) Bytes() []byte { return f.raw }

func (f *fakeFW) updateChecksum() {
	var sum uint32
	for i := 0; i < len(f.raw)-4; i += 4 {
		sum += binary.BigEndian.Uint32(f.raw[i : i+4])
	}
	f.checksum = sum
	binary.BigEndian.PutUint32(f.raw[len(f.raw)-4:], sum)
}

func (f *fakeFW) verifyChecksum(data []byte) bool {
	var sum uint32
	for i := 0; i < len(data)-4; i += 4 {
		sum += binary.BigEndian.Uint32(data[i : i+4])
	}
	stored := binary.BigEndian.Uint32(data[len(data)-4:])
	return sum == stored
}

func (f *fakeFW) Save(filename string) error {
	for _, s := range f.Symbols() {
		copy(f.raw[s.Address:], s.Bytes())
	}
	f.updateChecksum()
	return os.WriteFile(filename, f.raw, 0o644)
}

func (f *fakeFW) VerifyChecksum() error { return nil }

func TestExportSnapshotAndPatchRoundTrip(t *testing.T) {
	fw := newFakeT7FW()
	origBytes := append([]byte(nil), fw.Bytes()...)

	// 1. Export Core Tuning Maps snapshot
	snapCore, err := ExportBinSnapshot(symbol.ECU_T7, fw, "stock_t7.bin", origBytes, FilterCoreTuningMaps)
	if err != nil {
		t.Fatalf("ExportBinSnapshot(core): %v", err)
	}
	if snapCore.BinFilename != "stock_t7.bin" {
		t.Errorf("BinFilename = %q, want stock_t7.bin", snapCore.BinFilename)
	}
	if snapCore.BinSHA256 != SHA256Hex(origBytes) {
		t.Errorf("BinSHA256 mismatch")
	}
	// Core filter should include BFuelCal.* and InjCorrCal.*, excluding IdleCal.*
	foundIdle := false
	foundBFuel := false
	for _, s := range snapCore.Symbols {
		if s.Name == "IdleCal.n_EngNomDrive" {
			foundIdle = true
		}
		if s.Name == "BFuelCal.Map" {
			foundBFuel = true
			if s.Type != "2D" || s.Rows != 2 || s.Cols != 2 {
				t.Errorf("BFuelCal.Map metadata = (%s %dx%d), want (2D 2x2)", s.Type, s.Rows, s.Cols)
			}
			if s.TxloggerString == "" {
				t.Error("BFuelCal.Map txlogger_string is empty")
			}
		}
	}
	if foundIdle {
		t.Error("core filter should not include IdleCal.n_EngNomDrive")
	}
	if !foundBFuel {
		t.Error("core filter missing BFuelCal.Map")
	}

	// Verify FilterAllCalibration includes IdleCal.*
	snapAll, err := ExportBinSnapshot(symbol.ECU_T7, fw, "stock_t7.bin", origBytes, FilterAllCalibration)
	if err != nil {
		t.Fatalf("ExportBinSnapshot(all): %v", err)
	}
	if snapAll.SymbolCount <= snapCore.SymbolCount {
		t.Errorf("all symbol count (%d) should exceed core count (%d)", snapAll.SymbolCount, snapCore.SymbolCount)
	}

	// Write & read snapshot JSON
	tmpDir := t.TempDir()
	snapPath := filepath.Join(tmpDir, "bin_snapshot.json")
	if err := WriteBinSnapshot(snapPath, snapCore); err != nil {
		t.Fatalf("WriteBinSnapshot: %v", err)
	}

	// 2. Generate a Patch JSON using both engineering values (2D array) and txlogger_string
	bfuelNew := [][]float64{{1.02, 1.07}, {1.12, 1.18}}
	bfuelRaw, _ := json.Marshal(bfuelNew)
	icRaw, _ := json.Marshal(315.0)
	battStr := SerializeTxloggerString([]float64{680, 600, 530}, 3, 1)

	patch := &TuningPatch{
		TargetBinSHA256: snapCore.BinSHA256,
		Description:     "E0 fuel & injector calibration update",
		Changes: []PatchChange{
			{Symbol: "BFuelCal.Map", Reason: "Trim open-loop cells", Values: bfuelRaw},
			{Symbol: "InjCorrCal.InjectorConst", Reason: "Step A IC regression", Values: icRaw},
			{Symbol: "InjCorrCal.BattCorrTab", Reason: "Step B dead-time shift", TxloggerString: battStr},
		},
	}
	patchPath := filepath.Join(tmpDir, "patch_1.json")
	patchBytes, _ := json.MarshalIndent(patch, "", "  ")
	if err := os.WriteFile(patchPath, patchBytes, 0o644); err != nil {
		t.Fatalf("write patch: %v", err)
	}

	// 3. Read, Validate, and Apply Patch to a new .bin copy
	readPatch, err := ReadTuningPatch(patchPath)
	if err != nil {
		t.Fatalf("ReadTuningPatch: %v", err)
	}
	val := ValidatePatch(symbol.ECU_T7, fw, origBytes, readPatch)
	if val.SHA256Mismatch {
		t.Error("unexpected SHA256Mismatch")
	}
	if len(val.Errors) > 0 {
		t.Fatalf("unexpected validation errors: %v", val.Errors)
	}
	if len(val.Changes) != 3 {
		t.Fatalf("got %d validated changes, want 3", len(val.Changes))
	}

	outBin := DefaultPatchedFilename(filepath.Join(tmpDir, "stock_t7.bin"), time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC))
	if !strings.HasSuffix(outBin, "stock_t7_patched_20261220_030000.bin") {
		t.Errorf("DefaultPatchedFilename = %q", outBin)
	}

	applied, err := ApplyValidatedChanges(fw, val.Changes, outBin)
	if err != nil {
		t.Fatalf("ApplyValidatedChanges: %v", err)
	}
	if applied != 3 {
		t.Fatalf("applied = %d, want 3", applied)
	}

	patchedBytes, err := os.ReadFile(outBin)
	if err != nil {
		t.Fatalf("read patched bin: %v", err)
	}
	if !fw.verifyChecksum(patchedBytes) {
		t.Error("patched binary checksum invalid")
	}
	// Verify exact encoded bytes for BFuelCal.Map at 0x10020 (102, 107, 112, 118)
	for i, wantRaw := range []uint16{102, 107, 112, 118} {
		gotRaw := binary.BigEndian.Uint16(patchedBytes[0x10020+i*2:])
		if gotRaw != wantRaw {
			t.Errorf("BFuelCal.Map[%d] raw = %d, want %d", i, gotRaw, wantRaw)
		}
	}
	// Verify InjectorConst at 0x10040 == 315
	if gotIC := binary.BigEndian.Uint16(patchedBytes[0x10040:]); gotIC != 315 {
		t.Errorf("InjectorConst raw = %d, want 315", gotIC)
	}
	// Verify BattCorrTab at 0x10060 == {680, 600, 530}
	for i, wantDT := range []uint16{680, 600, 530} {
		if gotDT := binary.BigEndian.Uint16(patchedBytes[0x10060+i*2:]); gotDT != wantDT {
			t.Errorf("BattCorrTab[%d] raw = %d, want %d", i, gotDT, wantDT)
		}
	}
}

func TestValidatePatchRejectsDimensionMismatchAndOutOfBounds(t *testing.T) {
	fw := newFakeT7FW()

	badDims, _ := json.Marshal([]float64{1.0, 1.1, 1.2}) // BFuelCal.Map needs 4 values
	outOfBounds, _ := json.Marshal(99999.0)            // uint16 max is 65535

	patch := &TuningPatch{
		TargetBinSHA256: "0000000000000000000000000000000000000000000000000000000000000000",
		Description:     "Invalid patch test",
		Changes: []PatchChange{
			{Symbol: "BFuelCal.Map", Reason: "Wrong length", Values: badDims},
			{Symbol: "InjCorrCal.InjectorConst", Reason: "Overflow uint16", Values: outOfBounds},
			{Symbol: "DoesNotExist.Map", Reason: "Missing symbol", Values: badDims},
		},
	}

	val := ValidatePatch(symbol.ECU_T7, fw, fw.Bytes(), patch)
	if !val.SHA256Mismatch {
		t.Error("expected SHA256Mismatch to be true")
	}
	if len(val.Changes) != 0 {
		t.Errorf("expected 0 valid changes, got %d", len(val.Changes))
	}
	if len(val.Errors) != 3 {
		t.Errorf("expected 3 validation errors, got %d: %v", len(val.Errors), val.Errors)
	}
}

// TestTxloggerStringRoundTrip verifies 2D SerializeTxloggerString / ParseTxloggerString.
func TestTxloggerStringRoundTrip(t *testing.T) {
	orig := []float64{1.01, 1.02, 1.03, 1.04, 1.05, 1.06} // 3 cols x 2 rows
	s := SerializeTxloggerString(orig, 3, 2)
	got, err := ParseTxloggerString(s, 3, 2)
	if err != nil {
		t.Fatalf("ParseTxloggerString: %v", err)
	}
	for i := range orig {
		if math.Abs(got[i]-orig[i]) > 1e-9 {
			t.Errorf("idx %d: got %v, want %v", i, got[i], orig[i])
		}
	}
}

// TestImportEditedSnapshotDirectly verifies that a manually edited exported
// BinSnapshot JSON ("symbols" array) can be imported directly as a patch:
// editing "values" alone works even if "txlogger_string" is untouched, and
// unmodified symbols are filtered out of the diff preview.
func TestImportEditedSnapshotDirectly(t *testing.T) {
	fw := newFakeT7FW()
	origBytes := append([]byte(nil), fw.Bytes()...)

	snap, err := ExportBinSnapshot(symbol.ECU_T7, fw, "stock_t7.bin", origBytes, FilterCoreTuningMaps)
	if err != nil {
		t.Fatalf("ExportBinSnapshot: %v", err)
	}
	// Simulate a user manually editing only BFuelCal.Map's "values" in the JSON
	// while leaving its "txlogger_string" and all other symbols untouched.
	for i := range snap.Symbols {
		if snap.Symbols[i].Name == "BFuelCal.Map" {
			snap.Symbols[i].Values = [][]float64{{1.00, 1.05}, {1.10, 1.22}} // changed 1.15 -> 1.22
		}
	}

	snapPath := filepath.Join(t.TempDir(), "edited_snapshot.json")
	if err := WriteBinSnapshot(snapPath, snap); err != nil {
		t.Fatalf("WriteBinSnapshot: %v", err)
	}

	patch, err := ReadTuningPatch(snapPath)
	if err != nil {
		t.Fatalf("ReadTuningPatch: %v", err)
	}
	if !patch.FromSnapshot {
		t.Fatal("expected FromSnapshot=true")
	}

	val := ValidatePatch(symbol.ECU_T7, fw, origBytes, patch)
	if len(val.Errors) > 0 {
		t.Fatalf("unexpected errors: %v", val.Errors)
	}
	if val.SHA256Mismatch {
		t.Error("unexpected SHA256Mismatch")
	}
	if len(val.Changes) != 1 || val.Changes[0].Symbol != "BFuelCal.Map" {
		t.Fatalf("expected only BFuelCal.Map in changes, got %+v", val.Changes)
	}
	if math.Abs(val.Changes[0].NewValues[3]-1.22) > 1e-9 {
		t.Errorf("BFuelCal.Map[3] = %v, want 1.22", val.Changes[0].NewValues[3])
	}
}

// TestImportEditedSnapshotTxloggerStringOnly verifies that editing ONLY
// "txlogger_string" in an exported snapshot (leaving "values" untouched) works.
func TestImportEditedSnapshotTxloggerStringOnly(t *testing.T) {
	fw := newFakeT7FW()
	origBytes := append([]byte(nil), fw.Bytes()...)

	snap, err := ExportBinSnapshotSelected(symbol.ECU_T7, fw, "stock_t7.bin", origBytes, []string{"InjCorrCal.BattCorrTab", "BFuelCal.Map"})
	if err != nil {
		t.Fatalf("ExportBinSnapshotSelected: %v", err)
	}
	if snap.SymbolCount != 2 {
		t.Fatalf("SymbolCount = %d, want 2", snap.SymbolCount)
	}

	// Edit ONLY txlogger_string for InjCorrCal.BattCorrTab (leaving values untouched)
	for i := range snap.Symbols {
		if snap.Symbols[i].Name == "InjCorrCal.BattCorrTab" {
			snap.Symbols[i].TxloggerString = SerializeTxloggerString([]float64{700, 610, 520}, 3, 1)
		}
	}

	snapPath := filepath.Join(t.TempDir(), "edited_str_snapshot.json")
	if err := WriteBinSnapshot(snapPath, snap); err != nil {
		t.Fatalf("WriteBinSnapshot: %v", err)
	}

	patch, err := ReadTuningPatch(snapPath)
	if err != nil {
		t.Fatalf("ReadTuningPatch: %v", err)
	}
	val := ValidatePatch(symbol.ECU_T7, fw, origBytes, patch)
	if len(val.Errors) > 0 {
		t.Fatalf("unexpected errors: %v", val.Errors)
	}
	if len(val.Changes) != 1 || val.Changes[0].Symbol != "InjCorrCal.BattCorrTab" {
		t.Fatalf("expected only InjCorrCal.BattCorrTab, got %+v", val.Changes)
	}
	for i, want := range []float64{700, 610, 520} {
		if math.Abs(val.Changes[0].NewValues[i]-want) > 1e-9 {
			t.Errorf("BattCorrTab[%d] = %v, want %v", i, val.Changes[0].NewValues[i], want)
		}
	}
}

// TestBuildDiffPatchChangedSymbolsOnly verifies that comparing two binaries
// exports a TuningPatch containing ONLY symbols whose data differs, and that
// the exported patch validates and applies cleanly back onto the base binary.
func TestBuildDiffPatchChangedSymbolsOnly(t *testing.T) {
	baseFW := newFakeT7FW()
	tunedFW := newFakeT7FW()

	// Modify only BFuelCal.Map and InjCorrCal.InjectorConst in tunedFW
	bf := tunedFW.GetByName("BFuelCal.Map")
	_ = bf.SetData(bf.EncodeFloat64s([]float64{1.00, 1.08, 1.10, 1.20}))
	ic := tunedFW.GetByName("InjCorrCal.InjectorConst")
	_ = ic.SetData(ic.EncodeFloat64s([]float64{315}))

	patch, err := BuildDiffPatch(symbol.ECU_T7, baseFW, tunedFW, baseFW.Bytes(), "tuned over stock")
	if err != nil {
		t.Fatalf("BuildDiffPatch: %v", err)
	}
	if patch.TargetBinSHA256 != SHA256Hex(baseFW.Bytes()) {
		t.Errorf("TargetBinSHA256 mismatch")
	}
	if len(patch.Changes) != 2 {
		t.Fatalf("got %d changes, want 2 (only changed symbols): %+v", len(patch.Changes), patch.Changes)
	}

	patchPath := filepath.Join(t.TempDir(), "diff_patch.json")
	if err := WriteTuningPatch(patchPath, patch); err != nil {
		t.Fatalf("WriteTuningPatch: %v", err)
	}

	readBack, err := ReadTuningPatch(patchPath)
	if err != nil {
		t.Fatalf("ReadTuningPatch: %v", err)
	}
	val := ValidatePatch(symbol.ECU_T7, baseFW, baseFW.Bytes(), readBack)
	if val.SHA256Mismatch || len(val.Errors) > 0 || len(val.Changes) != 2 {
		t.Fatalf("ValidatePatch failed: mismatch=%v errors=%v changes=%d", val.SHA256Mismatch, val.Errors, len(val.Changes))
	}
}

// TestValidateUnmodifiedSnapshotPopulatesUnchanged verifies that importing an
// unmodified snapshot records its valid symbols in Unchanged so the UI can
// still offer ECU upload for all or selected symbols.
func TestValidateUnmodifiedSnapshotPopulatesUnchanged(t *testing.T) {
	fw := newFakeT7FW()
	origBytes := append([]byte(nil), fw.Bytes()...)

	snap, err := ExportBinSnapshotSelected(symbol.ECU_T7, fw, "stock_t7.bin", origBytes, []string{"BFuelCal.Map", "InjCorrCal.BattCorrTab"})
	if err != nil {
		t.Fatalf("ExportBinSnapshotSelected: %v", err)
	}
	snapPath := filepath.Join(t.TempDir(), "unmodified_snapshot.json")
	if err := WriteBinSnapshot(snapPath, snap); err != nil {
		t.Fatalf("WriteBinSnapshot: %v", err)
	}
	patch, err := ReadTuningPatch(snapPath)
	if err != nil {
		t.Fatalf("ReadTuningPatch: %v", err)
	}
	val := ValidatePatch(symbol.ECU_T7, fw, origBytes, patch)
	if len(val.Changes) != 0 {
		t.Fatalf("Changes = %d, want 0", len(val.Changes))
	}
	if len(val.Unchanged) != 2 {
		t.Fatalf("Unchanged = %d, want 2", len(val.Unchanged))
	}
	for _, u := range val.Unchanged {
		if !u.Selected {
			t.Errorf("Unchanged symbol %s should default to Selected=true", u.Symbol)
		}
	}
}

// TestExportSnapshotIncludesFlashBackedAdapAndExcludesRuntimeRAM verifies that
// flash-backed *Adap.* tables (symbol type bit 0x40, e.g. DisplAdap.AD_ScannerSP,
// LamScannerTab1, ScannerSelect) are exported by ExportBinSnapshot and
// AccessibleCalibrationSymbols, while runtime-only RAM symbols (len(Bytes()) == 0)
// remain excluded.
func TestExportSnapshotIncludesFlashBackedAdapAndExcludesRuntimeRAM(t *testing.T) {
	fw := newFakeT7FW()

	// Add flash-backed DisplAdap.* symbols matching EU0DF25O types (0x61 = 0x40|0x20|0x01, 0x64 = 0x40|0x20|0x04)
	spSym := &symbol.Symbol{
		Name: "DisplAdap.AD_ScannerSP", Address: 0x00F010C2,
		Type: 0x61, Correctionfactor: 1.0,
	}
	spEnc := spSym.EncodeFloat64s([]float64{-11, 376, 506, 635, 764, 894, 1281})
	spSym.Length = uint16(len(spEnc))
	_ = spSym.SetData(spEnc)
	fw.Add(spSym)

	selSym := &symbol.Symbol{
		Name: "DisplAdap.ScannerSelect", Address: 0x00F010C1,
		Type: 0x64, Correctionfactor: 1.0,
	}
	selEnc := selSym.EncodeFloat64s([]float64{1})
	selSym.Length = uint16(len(selEnc))
	_ = selSym.SetData(selEnc)
	fw.Add(selSym)

	// Add runtime-only RAM variable (Length > 0, Bytes() == nil)
	fw.Add(&symbol.Symbol{
		Name: "IgnProt.fi_Offset", Address: 0x00F0E5CA, Length: 2,
		Type: 0x21, Correctionfactor: 0.1,
	})

	accessible := AccessibleCalibrationSymbols(fw)
	hasSP, hasSel, hasRAM := false, false, false
	for _, name := range accessible {
		switch name {
		case "DisplAdap.AD_ScannerSP":
			hasSP = true
		case "DisplAdap.ScannerSelect":
			hasSel = true
		case "IgnProt.fi_Offset":
			hasRAM = true
		}
	}
	if !hasSP || !hasSel {
		t.Fatalf("AccessibleCalibrationSymbols missing DisplAdap tables: hasSP=%v hasSel=%v", hasSP, hasSel)
	}
	if hasRAM {
		t.Fatal("AccessibleCalibrationSymbols must exclude runtime-only RAM symbol IgnProt.fi_Offset")
	}

	snap, err := ExportBinSnapshot(symbol.ECU_T7, fw, "eu0d.bin", fw.Bytes(), FilterAllCalibration)
	if err != nil {
		t.Fatalf("ExportBinSnapshot(all): %v", err)
	}
	foundSP := false
	for _, s := range snap.Symbols {
		if s.Name == "IgnProt.fi_Offset" {
			t.Fatal("ExportBinSnapshot must exclude runtime-only RAM symbol IgnProt.fi_Offset")
		}
		if s.Name == "DisplAdap.AD_ScannerSP" {
			foundSP = true
			vals, ok := s.Values.([]float64)
			if !ok || len(vals) != 7 || vals[0] != -11 {
				t.Fatalf("DisplAdap.AD_ScannerSP values = %#v, want [-11, 376, ...]", s.Values)
			}
		}
	}
	if !foundSP {
		t.Fatal("ExportBinSnapshot(all) missing DisplAdap.AD_ScannerSP")
	}
}

func TestCoreTuningPrefixesCoversAllSharedAxisCalibrationMaps(t *testing.T) {
	fw := newFakeT7FW()

	addMap := func(name string, addr uint32, typ uint8, cf float64, vals []float64) {
		sym := &symbol.Symbol{
			Name:             name,
			Address:          addr,
			Type:             typ,
			Correctionfactor: cf,
		}
		enc := sym.EncodeFloat64s(vals)
		sym.Length = uint16(len(enc))
		_ = sym.SetData(enc)
		fw.Add(sym)
	}

	// Shared-axis calibration consumers on BFuelCal.AirXSP, IgnNormCal.m_AirXSP,
	// IgnKnkCal.m_AirXSP, BoostCal.SetLoadXSP, and InjAnglCal.AirXSP.
	expectedCore := []string{
		"BFuelCal.Map",
		"BFuelCal.StartMap",
		"BFuelCal.GasMap",
		"ExhaustCal.T_Lambda1Map",
		"IgnNormCal.Map",
		"IgnE85Cal.fi_AbsMap",
		"IgnNormCal.GasMap",
		"KnkSoundRedCal.fi_OffsMap",
		"IgnKnkCal.IndexMap",
		"KnkFuelCal.EnrichmentMap",
		"KnkFuelCal.fi_MapMaxOffset",
		"BoostCal.RegMap",
		"InjAnglCal.Map",
	}

	addr := uint32(0x11000)
	for _, name := range expectedCore {
		if fw.GetByName(name) != nil {
			continue
		}
		addMap(name, addr, symbol.SIGNED|symbol.KONST, 1.0, []float64{10, 20, 30, 40})
		addr += 0x40
	}

	// Live adaptation arrays must stay excluded from Core Tuning Maps snapshots.
	addMap("MyrtilosAdap.WBLambda_FFMap", 0x15000, 0x61, 1.0, []float64{1024, 1024, 1024, 1024})
	addMap("MyrtilosAdap.WBLambda_FeedbackMap", 0x15040, 0x61, 0.001, []float64{1, 1, 1, 1})

	snapCore, err := ExportBinSnapshot(symbol.ECU_T7, fw, "eu0d_test.bin", fw.Bytes(), FilterCoreTuningMaps)
	if err != nil {
		t.Fatalf("ExportBinSnapshot(core): %v", err)
	}

	exported := make(map[string]bool, len(snapCore.Symbols))
	for _, s := range snapCore.Symbols {
		exported[s.Name] = true
	}

	for _, name := range expectedCore {
		if !exported[name] {
			t.Errorf("FilterCoreTuningMaps missing shared-axis calibration map %s", name)
		}
	}
	for _, excluded := range []string{"IdleCal.n_EngNomDrive", "MyrtilosAdap.WBLambda_FFMap", "MyrtilosAdap.WBLambda_FeedbackMap"} {
		if exported[excluded] {
			t.Errorf("FilterCoreTuningMaps should exclude %s", excluded)
		}
	}
}

// TestTorqueCalNomCorrMapExportsAs2D verifies that TorqueCal.M_NomCorrMap
// resolves its T7 16x18 axes (TorqueCal.m_AirXSP x TorqueCal.n_EngYSP) in both
// ExportBinSnapshot and BuildDiffPatch, and round-trips through ValidatePatch.
func TestTorqueCalNomCorrMapExportsAs2D(t *testing.T) {
	buildFW := func(corrVal float64) *fakeFW {
		fw := newFakeT7FW()
		add := func(name string, addr uint32, typ uint8, cf float64, vals []float64) {
			s := &symbol.Symbol{
				Name:             name,
				Address:          addr,
				Type:             typ,
				Correctionfactor: cf,
			}
			enc := s.EncodeFloat64s(vals)
			s.Length = uint16(len(enc))
			_ = s.SetData(enc)
			copy(fw.raw[addr:], enc)
			fw.Add(s)
		}
		xAxis := make([]float64, 18)
		for i := range xAxis {
			xAxis[i] = float64(100 + i*75)
		}
		yAxis := make([]float64, 16)
		for i := range yAxis {
			yAxis[i] = float64(700 + i*350)
		}
		nomCorr := make([]float64, 16*18)
		for i := range nomCorr {
			nomCorr[i] = corrVal + float64(i%18)
		}
		add("TorqueCal.m_AirXSP", 0x12000, symbol.KONST, 1.0, xAxis)
		add("TorqueCal.n_EngYSP", 0x12100, symbol.KONST, 1.0, yAxis)
		add("TorqueCal.M_NomCorrMap", 0x12200, symbol.SIGNED|symbol.KONST, 1.0, nomCorr)
		return fw
	}

	baseFW := buildFW(10)
	srcFW := buildFW(15)

	snap, err := ExportBinSnapshot(symbol.ECU_T7, srcFW, "test.bin", srcFW.Bytes(), FilterCoreTuningMaps)
	if err != nil {
		t.Fatalf("ExportBinSnapshot: %v", err)
	}
	var foundSnap *SymbolSnapshot
	for i := range snap.Symbols {
		if snap.Symbols[i].Name == "TorqueCal.M_NomCorrMap" {
			foundSnap = &snap.Symbols[i]
			break
		}
	}
	if foundSnap == nil {
		t.Fatal("TorqueCal.M_NomCorrMap missing from CoreTuningMaps snapshot")
	}
	if foundSnap.Type != "2D" || foundSnap.Rows != 16 || foundSnap.Cols != 18 {
		t.Fatalf("snapshot TorqueCal.M_NomCorrMap shape = (%s, %dx%d), want (2D, 16x18)", foundSnap.Type, foundSnap.Rows, foundSnap.Cols)
	}
	if foundSnap.XAxis == nil || foundSnap.XAxis.Name != "TorqueCal.m_AirXSP" {
		t.Errorf("XAxis = %+v, want TorqueCal.m_AirXSP", foundSnap.XAxis)
	}
	if foundSnap.YAxis == nil || foundSnap.YAxis.Name != "TorqueCal.n_EngYSP" {
		t.Errorf("YAxis = %+v, want TorqueCal.n_EngYSP", foundSnap.YAxis)
	}

	patch, err := BuildDiffPatch(symbol.ECU_T7, baseFW, srcFW, baseFW.Bytes(), "nomcorr diff")
	if err != nil {
		t.Fatalf("BuildDiffPatch: %v", err)
	}
	var foundChange *PatchChange
	for i := range patch.Changes {
		if patch.Changes[i].Symbol == "TorqueCal.M_NomCorrMap" {
			foundChange = &patch.Changes[i]
			break
		}
	}
	if foundChange == nil {
		t.Fatal("TorqueCal.M_NomCorrMap missing from BuildDiffPatch")
	}
	var grid [][]float64
	if err := json.Unmarshal(foundChange.Values, &grid); err != nil {
		t.Fatalf("expected 2D values array for TorqueCal.M_NomCorrMap: %v", err)
	}
	if len(grid) != 16 || len(grid[0]) != 18 {
		t.Fatalf("diff patch grid = %dx%d, want 16x18", len(grid), len(grid[0]))
	}
	// Verify txlogger_string uses 2D coordinates (18 cols x 16 rows) and round-trips.
	if _, err := ParseTxloggerString(foundChange.TxloggerString, 18, 16); err != nil {
		t.Fatalf("ParseTxloggerString(18x16) failed: %v", err)
	}
	val := ValidatePatch(symbol.ECU_T7, baseFW, baseFW.Bytes(), patch)
	if len(val.Errors) > 0 {
		t.Fatalf("ValidatePatch errors: %v", val.Errors)
	}
	if len(val.Changes) != 1 || val.Changes[0].Rows != 16 || val.Changes[0].Cols != 18 {
		t.Fatalf("validated change = %+v, want 16x18", val.Changes)
	}
}

// TestNoFloatFormattingNoiseInExports verifies that IEEE-754 multiplication
// artifacts (such as 113*0.01 = 1.1300000000000001 or 700*0.001 = 0.7000000000000001)
// never appear in txlogger_string or marshaled JSON values for snapshots or diff patches.
func TestNoFloatFormattingNoiseInExports(t *testing.T) {
	// Direct SerializeTxloggerString check on raw noisy IEEE-754 floats.
	noisy := []float64{
		float64(113) * 0.01,
		float64(94) * 0.01,
		float64(48) * 0.1,
		float64(700) * 0.001,
		float64(1003) * 0.001,
		float64(1400) * 0.001,
	}
	s := SerializeTxloggerString(noisy, 3, 2)
	if strings.Contains(s, "000000") || strings.Contains(s, "999999") {
		t.Fatalf("SerializeTxloggerString emitted float noise: %q", s)
	}
	for _, want := range []string{":1.13:~", ":0.94:~", ":4.8:~", ":0.7:~", ":1.003:~", ":1.4:~"} {
		if !strings.Contains(s, want) {
			t.Errorf("SerializeTxloggerString(%q) missing clean value %q", s, want)
		}
	}

	// End-to-end ExportBinSnapshot and BuildDiffPatch check across CF=0.01, 0.1, 0.001.
	buildFW := func(bfRaw []int, ignRaw []int, knkRaw []int, loadRaw []int) *fakeFW {
		fw := newFakeT7FW()
		addInts := func(name string, addr uint32, typ uint8, cf float64, raw []int) {
			sym := &symbol.Symbol{
				Name:             name,
				Address:          addr,
				Type:             typ,
				Correctionfactor: cf,
			}
			enc := sym.EncodeInts(raw)
			sym.Length = uint16(len(enc))
			_ = sym.SetData(enc)
			copy(fw.raw[addr:], enc)
			fw.Add(sym)
		}
		// Override BFuelCal.Map (2x2) with noisy CF=0.01 values.
		addInts("BFuelCal.Map", 0x10020, symbol.KONST, 0.01, bfRaw)
		addInts("IgnNormCal.GasMap", 0x12000, symbol.SIGNED|symbol.KONST, 0.1, ignRaw)
		addInts("KnkFuelCal.EnrichmentMap", 0x12100, symbol.KONST, 0.001, knkRaw)
		addInts("MAFCal.LoadYSP", 0x12200, symbol.KONST, 0.001, loadRaw)
		return fw
	}

	baseFW := buildFW(
		[]int{100, 100, 100, 100},
		[]int{10, 10, 10, 10},
		[]int{1000, 1000, 1000, 1000},
		[]int{500, 1000},
	)
	srcFW := buildFW(
		[]int{94, 95, 113, 115},
		[]int{14, 34, 38, 48},
		[]int{1003, 1015, 1150, 1200},
		[]int{700, 1400},
	)

	snap, err := ExportBinSnapshot(symbol.ECU_T7, srcFW, "noisy.bin", srcFW.Bytes(), FilterAllCalibration)
	if err != nil {
		t.Fatalf("ExportBinSnapshot: %v", err)
	}
	snapJSON, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	if strings.Contains(string(snapJSON), "0000000") || strings.Contains(string(snapJSON), "9999999") {
		t.Fatalf("ExportBinSnapshot JSON contains float noise:\n%s", snapJSON)
	}

	patch, err := BuildDiffPatch(symbol.ECU_T7, baseFW, srcFW, baseFW.Bytes(), "noisy diff")
	if err != nil {
		t.Fatalf("BuildDiffPatch: %v", err)
	}
	patchJSON, err := json.MarshalIndent(patch, "", "  ")
	if err != nil {
		t.Fatalf("marshal patch: %v", err)
	}
	if strings.Contains(string(patchJSON), "0000000") || strings.Contains(string(patchJSON), "9999999") {
		t.Fatalf("BuildDiffPatch JSON contains float noise:\n%s", patchJSON)
	}
	for _, want := range []string{"1.13", "0.94", "4.8", "3.4", "1.003", "0.7", "1.4"} {
		if !strings.Contains(string(patchJSON), want) {
			t.Errorf("BuildDiffPatch JSON missing clean value %q", want)
		}
	}
}
