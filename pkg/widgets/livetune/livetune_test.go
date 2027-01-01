package livetune

import (
	"bytes"
	"errors"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/widgets/matrixbuilder"
)

// fakeLiveFW is an in-memory T7 open-binary FirmwareFile with SRAM-backed maps.
type fakeLiveFW struct {
	*symbol.Collection
	raw []byte
}

func newFakeOpenT7FW() *fakeLiveFW {
	raw := make([]byte, 0x1000)
	col := symbol.NewCollection()
	add := func(name string, sramAddr uint32, typ uint8, cf float64, vals []float64) {
		sym := &symbol.Symbol{
			Name:             name,
			Address:          sramAddr,
			Type:             typ,
			Correctionfactor: cf,
		}
		enc := sym.EncodeFloat64s(vals)
		sym.Length = uint16(len(enc))
		_ = sym.SetData(enc)
		col.Add(sym)
	}

	// BstKnkCal.MaxAirmassAu & MaxAirmass: 16x16 uint16 = 512 bytes each
	// Include lower negative-offset knock pullback cells (e.g. 500 mg/c) to verify
	// min(orig, target) preserves knock pullback safety.
	maxAirAu := make([]float64, 256)
	maxAirMan := make([]float64, 256)
	for i := range maxAirAu {
		if i%16 < 3 {
			maxAirAu[i] = 500
			maxAirMan[i] = 500
		} else {
			maxAirAu[i] = 1400
			maxAirMan[i] = 1450
		}
	}
	add("BstKnkCal.MaxAirmassAu", 0x00F00500, symbol.KONST, 1.0, maxAirAu)
	add("BstKnkCal.MaxAirmass", 0x00F00700, symbol.KONST, 1.0, maxAirMan)

	// BFuelCal.Map: 2x2
	add("BFuelCal.AirXSP", 0x00F00200, symbol.KONST, 1.0, []float64{500, 900})
	add("BFuelCal.RpmYSP", 0x00F00210, symbol.KONST, 1.0, []float64{2000, 4000})
	add("BFuelCal.Map", 0x00F00220, symbol.KONST, 0.01, []float64{1.00, 1.00, 1.00, 1.00})

	// BoostCal.RegMap: 2x2 + adaptation flags
	add("BoostCal.SetLoadXSP", 0x00F00300, symbol.KONST, 1.0, []float64{750, 1050})
	add("BoostCal.n_EngSP", 0x00F00310, symbol.KONST, 1.0, []float64{2500, 4500})
	add("BoostCal.RegMap", 0x00F00320, symbol.KONST, 0.1, []float64{40.0, 60.0, 45.0, 65.0})
	add("BoostCal.EnableBoostAdap", 0x00F00340, symbol.KONST|symbol.CHAR, 1.0, []float64{1})
	add("BoostAdap.Adaption", 0x00F00342, symbol.KONST, 1.0, []float64{5})

	// Torque tables (in flash/RAM)
	add("TorqueCal.M_ManGearLim", 0x00F00400, symbol.KONST, 1.0, []float64{250, 260, 320, 350, 350, 350})
	add("TorqueCal.n_Eng5GearSP", 0x00F00420, symbol.KONST, 1.0, []float64{1000, 6000})
	add("TorqueCal.M_5GearLimTab", 0x00F00430, symbol.KONST, 1.0, []float64{420, 420})

	return &fakeLiveFW{Collection: col, raw: raw}
}

func (f *fakeLiveFW) Save(filename string) error { return os.WriteFile(filename, f.raw, 0o644) }
func (f *fakeLiveFW) VerifyChecksum() error      { return nil }

// fakeRAMWriter simulates KWP2000 SetRAM with configurable failures.
type fakeRAMWriter struct {
	failCount int
	calls     int
	ram       map[uint32][]byte
}

func newFakeRAMWriter(failCount int) *fakeRAMWriter {
	return &fakeRAMWriter{failCount: failCount, ram: make(map[uint32][]byte)}
}

func (w *fakeRAMWriter) SetRAM(address uint32, data []byte) error {
	w.calls++
	if w.calls <= w.failCount {
		return errors.New("KWP2000 timeout / NACK")
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	w.ram[address] = cp
	return nil
}

func (w *fakeRAMWriter) GetRAM(address uint32, length uint32) ([]byte, error) {
	if b, ok := w.ram[address]; ok {
		return b, nil
	}
	return make([]byte, length), nil
}

// Test 1: upload_symbol_with_retry succeeds on 2nd/3rd attempt after simulated
// timeout/NACK, and leaves shadow_bin unchanged + marks UNSYNCED when retries
// are exhausted.
func TestUploadSymbolWithRetry(t *testing.T) {
	t.Run("succeeds on 3rd attempt after 2 failures", func(t *testing.T) {
		fw := newFakeOpenT7FW()
		writer := newFakeRAMWriter(2) // fail attempts 1 and 2, succeed on attempt 3
		var delays []time.Duration
		s := NewSession("stock.bin", []byte{1, 2, 3}, fw, writer, nil)
		s.sleepFn = func(d time.Duration) { delays = append(delays, d) }

		sym := fw.GetByName("BFuelCal.Map")
		newPayload := sym.EncodeFloat64s([]float64{1.02, 1.01, 1.00, 1.03})

		if err := s.UploadSymbolWithRetry("BFuelCal.Map", newPayload, 2, []int{300, 700}); err != nil {
			t.Fatalf("expected success on 3rd attempt, got: %v", err)
		}
		if writer.calls != 3 {
			t.Errorf("calls = %d, want 3", writer.calls)
		}
		if len(delays) != 2 || delays[0] != 300*time.Millisecond || delays[1] != 700*time.Millisecond {
			t.Errorf("delays = %v, want [300ms 700ms]", delays)
		}
		if s.SyncStateOf("BFuelCal.Map") != SyncSynced {
			t.Errorf("sync state = %s, want SYNCED", s.SyncStateOf("BFuelCal.Map"))
		}
		if !bytes.Equal(sym.Bytes(), newPayload) {
			t.Error("shadow_bin was not updated after ACK")
		}
	})

	t.Run("retries exhausted leaves shadow_bin unchanged and marks UNSYNCED", func(t *testing.T) {
		fw := newFakeOpenT7FW()
		writer := newFakeRAMWriter(5) // fail all 3 attempts
		s := NewSession("stock.bin", []byte{1, 2, 3}, fw, writer, nil)
		s.sleepFn = func(time.Duration) {}

		sym := fw.GetByName("BFuelCal.Map")
		origBytes := append([]byte(nil), sym.Bytes()...)
		newPayload := sym.EncodeFloat64s([]float64{1.03, 1.03, 1.03, 1.03})

		if err := s.UploadSymbolWithRetry("BFuelCal.Map", newPayload, 2, []int{300, 700}); err == nil {
			t.Fatal("expected error when retries are exhausted")
		}
		if writer.calls != 3 {
			t.Errorf("calls = %d, want 3", writer.calls)
		}
		if s.SyncStateOf("BFuelCal.Map") != SyncUnsynced {
			t.Errorf("sync state = %s, want UNSYNCED", s.SyncStateOf("BFuelCal.Map"))
		}
		if !bytes.Equal(sym.Bytes(), origBytes) {
			t.Error("shadow_bin was mutated despite failed upload")
		}
	})

	t.Run("hard bounds and per-step clamps enforced", func(t *testing.T) {
		clampedFuel := ClampBFuelValues([]float64{1.00, 0.76, 1.54}, []float64{1.20, 0.60, 1.80}, 3.0)
		wantFuel := []float64{1.03, 0.75, 1.55}
		for i := range wantFuel {
			if math.Abs(clampedFuel[i]-wantFuel[i]) > 1e-9 {
				t.Errorf("fuel[%d] = %v, want %v", i, clampedFuel[i], wantFuel[i])
			}
		}
		clampedBst := ClampBoostRegMapValues([]float64{50.0, 94.0, 1.0}, []float64{65.0, 99.0, -5.0}, 3.0)
		wantBst := []float64{53.0, 95.0, 0.0}
		for i := range wantBst {
			if math.Abs(clampedBst[i]-wantBst[i]) > 1e-9 {
				t.Errorf("boost[%d] = %v, want %v", i, clampedBst[i], wantBst[i])
			}
		}
	})
}

// Test 2: Gear & torque gate decoding, ceilings, Gear 2 cap, slip transitions,
// ECMStat.ST_ActiveAirDem rejection, and missing In.X_ActualGear warning.
func TestGearAndTorqueGate(t *testing.T) {
	// Verify exact decoding of codes 2, 5, 6, 7, 8, 9, 11, 12, 13 and alternates 21, 22, 27, 28, 29
	decodeCases := []struct {
		code    int
		gearNum int
		lockup  bool
		manIdx  int
	}{
		{2, -1, false, 0},
		{3, 0, false, -1},
		{5, 1, false, 1}, {21, 1, false, 1},
		{6, 2, false, 2}, {22, 2, false, 2},
		{7, 3, false, 3}, {27, 3, false, 3},
		{8, 4, false, 4}, {28, 4, false, 4},
		{9, 5, false, 5}, {29, 5, false, 5},
		{11, 3, true, 3},
		{12, 4, true, 4},
		{13, 5, true, 5},
	}
	for _, tc := range decodeCases {
		g := DecodeT7AutoGear(tc.code)
		if g.GearNumber != tc.gearNum || g.Lockup != tc.lockup || g.ManLimIdx != tc.manIdx {
			t.Errorf("DecodeT7AutoGear(%d) = %+v, want gear=%d lockup=%v idx=%d",
				tc.code, g, tc.gearNum, tc.lockup, tc.manIdx)
		}
	}

	gate := DefaultGearGateConfig() // M_ManGearLim = [250,260,320,350,350,350], M_5GearLimTab = 400, margin=10 -> 390 Nm, fallback 3.1

	// Lockup Gear 3 (11) at 1150 mg/c (~371 Nm <= 390 Nm) -> PASS Lockup
	r := gate.EvaluateSample(SampleGateInput{HasGearChannel: true, GearCode: 11, TargetMgC: 1150, RPM: 3500})
	if !r.Accepted || r.Decision != GatePassLockup {
		t.Errorf("G3 Lockup 1150 mg/c = %+v, want PASS Lockup", r)
	}

	// Lockup Gear 4 (12) above ceiling (1300 mg/c -> 419 Nm > 390 Nm) -> HOLD
	r = gate.EvaluateSample(SampleGateInput{HasGearChannel: true, GearCode: 12, TargetMgC: 1300, RPM: 3500})
	if r.Accepted || r.RejectReason != RejectTorqueCapSlip {
		t.Errorf("G4 Lockup 1300 mg/c = %+v, want HOLD TORQUE_CAP_SLIP_GEAR", r)
	}

	// P/N (3), Reverse (2), Gear 1 (5), Gear 2 (6) -> HOLD (Torque Cap / Low Gear)
	for _, lowCode := range []int{2, 3, 5, 6} {
		r = gate.EvaluateSample(SampleGateInput{HasGearChannel: true, GearCode: lowCode, TargetMgC: 660, RPM: 2500})
		if r.Accepted || r.Decision != GateHoldTorqueCap {
			t.Errorf("low gear code %d = %+v, want HOLD (Torque Cap / Low Gear)", lowCode, r)
		}
	}

	// Gear 3 unlocked (7) below 350 Nm cap (900 mg/c -> 290.3 Nm < 350 Nm) -> PASS Unlocked
	r = gate.EvaluateSample(SampleGateInput{HasGearChannel: true, GearCode: 7, TargetMgC: 900, RPM: 3500})
	if !r.Accepted || r.Decision != GatePassUnlocked {
		t.Errorf("G3 unlocked (7) 900 mg/c = %+v, want PASS Unlocked", r)
	}

	// Gear 3 unlocked (7) above 350 Nm cap (1150 mg/c -> 371 Nm >= 350 Nm) -> REJECT TORQUE_CAP_SLIP_GEAR
	r = gate.EvaluateSample(SampleGateInput{HasGearChannel: true, GearCode: 7, TargetMgC: 1150, RPM: 3500})
	if r.Accepted || r.RejectReason != RejectTorqueCapSlip || r.Decision != GateHoldTorqueCap {
		t.Errorf("G3 unlocked (7) 1150 mg/c = %+v, want HOLD TORQUE_CAP_SLIP_GEAR", r)
	}

	// Mid-pull slip transitions (11->7, 12->8, 13->9) under active throttle -> SLIP_DETECTED
	for _, pair := range [][2]int{{11, 7}, {12, 8}, {13, 9}} {
		r = gate.EvaluateSample(SampleGateInput{
			HasGearChannel: true, PrevGearCode: pair[0], GearCode: pair[1],
			HasPedal: true, PedalOut: 95.0, TargetMgC: 900, RPM: 3500,
		})
		if r.Accepted || r.RejectReason != RejectSlipDetected || r.Decision != GateWarnSlip {
			t.Errorf("active-throttle slip %d->%d = %+v, want WARN SLIP_DETECTED", pair[0], pair[1], r)
		}
	}

	// Lift-off lockup release (11->7, 12->8, 13->9) with Pedal <= 50% must NOT flag SLIP_DETECTED
	for _, pair := range [][2]int{{11, 7}, {12, 8}, {13, 9}} {
		r = gate.EvaluateSample(SampleGateInput{
			HasGearChannel: true, PrevGearCode: pair[0], GearCode: pair[1],
			HasPedal: true, PedalOut: 10.0, TargetMgC: 400, RPM: 3500,
		})
		if r.RejectReason == RejectSlipDetected || r.Decision == GateWarnSlip {
			t.Errorf("lift-off release %d->%d at 10%% pedal falsely triggered SLIP_DETECTED: %+v", pair[0], pair[1], r)
		}
		if !r.Accepted {
			t.Errorf("lift-off release %d->%d below unlocked cap should not be rejected as slip: %+v", pair[0], pair[1], r)
		}
	}

	// Secondary limiter check: unexpected limiters (12 idle, 21 TCM, 23 Auto Gearbox, 41 decel, 61/62 tip-in/out, 70 FCut) reject even in lockup
	for _, limCode := range []int{12, 21, 23, 41, 61, 62, 70} {
		r = gate.EvaluateSample(SampleGateInput{
			HasGearChannel: true, GearCode: 11, HasActiveAirDem: true, ActiveAirDem: limCode, HasIgnOffset: true, IgnOffset: 0.0, TargetMgC: 900, RPM: 3500,
		})
		if r.Accepted || r.RejectReason != RejectTorqueLimited {
			t.Errorf("ActiveAirDem=%d = %+v, want TORQUE_LIMITED", limCode, r)
		}
	}

	// Code 50 with real knock (Ioff < -0.5°) MUST reject; code 50 with no knock (Ioff >= -0.5°) and codes 10, 20 MUST accept
	r = gate.EvaluateSample(SampleGateInput{
		HasGearChannel: true, GearCode: 11, HasActiveAirDem: true, ActiveAirDem: 50, HasIgnOffset: true, IgnOffset: -1.2, TargetMgC: 900, RPM: 3500,
	})
	if r.Accepted || r.RejectReason != RejectTorqueLimited {
		t.Errorf("ActiveAirDem=50 with Ioff=-1.2 = %+v, want TORQUE_LIMITED", r)
	}
	for _, okCode := range []int{10, 20, 50} {
		for _, gearCode := range []int{7, 8, 9, 11, 12, 13} {
			r = gate.EvaluateSample(SampleGateInput{
				HasGearChannel: true, GearCode: gearCode, HasActiveAirDem: true, ActiveAirDem: okCode, HasIgnOffset: true, IgnOffset: 0.0, TargetMgC: 660, RPM: 3000,
			})
			if !r.Accepted {
				t.Errorf("ActiveAirDem=%d (Ioff=0) gear=%d = %+v, want ACCEPTED", okCode, gearCode, r)
			}
		}
	}

	// Missing In.X_ActualGear channel -> GEAR CHANNEL MISSING warning & rejected until confirmed
	r = gate.EvaluateSample(SampleGateInput{HasGearChannel: false, TargetMgC: 900, RPM: 3500})
	if r.Accepted || r.Decision != GateMissingChannel || r.RejectReason != RejectGearMissingUnconf {
		t.Errorf("missing gear unconfirmed = %+v, want GEAR CHANNEL MISSING", r)
	}
	gate.ConfirmMissingGear = true
	r = gate.EvaluateSample(SampleGateInput{HasGearChannel: false, TargetMgC: 900, RPM: 3500})
	if !r.Accepted || r.Decision != GateMissingChannel {
		t.Errorf("missing gear confirmed = %+v, want accepted with warning", r)
	}
}

// Test 3: BstKnkCal.MaxAirmassAu + MaxAirmass ceiling clamp (512 bytes each)
// and restore round-trip with SRAM read-back verification (original_bin untouched).
func TestMaxAirmassClampAndRestore(t *testing.T) {
	origBytes := []byte{0xAA, 0xBB, 0xCC, 0xDD}
	fw := newFakeOpenT7FW()
	writer := newFakeRAMWriter(0)
	s := NewSession("stock.bin", origBytes, fw, writer, nil)
	s.sleepFn = func(time.Duration) {}

	clamp := NewMaxAirClamp(s)
	symAu := fw.GetByName(MaxAirmassAuSymbol)
	symMan := fw.GetByName(MaxAirmassSymbol)
	beforeAu := symAu.Float64s()
	beforeMan := symMan.Float64s()
	if len(beforeAu) != 256 || symAu.Length != 512 || len(beforeMan) != 256 || symMan.Length != 512 {
		t.Fatalf("expected 256 elements (512 bytes) each")
	}

	// Clamp to 660 mg/c: cells > 660 clamp to 660; knock-pullback cells (500) stay at 500
	if err := clamp.ClampMaxAirmass(660); err != nil {
		t.Fatalf("ClampMaxAirmass(660): %v", err)
	}
	if !clamp.IsModified() {
		t.Fatal("expected clamp.IsModified() == true")
	}
	inECU := func(sym *symbol.Symbol) []float64 { return sym.BytesToFloat64s(writer.ram[sym.Address]) }
	for i, v := range inECU(symAu) {
		want := min(beforeAu[i], 660.0)
		if v != want {
			t.Fatalf("MaxAirmassAu[%d] = %v, want %v", i, v, want)
		}
	}
	for i, v := range inECU(symMan) {
		want := min(beforeMan[i], 660.0)
		if v != want {
			t.Fatalf("MaxAirmass[%d] = %v, want %v", i, v, want)
		}
	}
	if len(writer.ram[symAu.Address]) != 512 || len(writer.ram[symMan.Address]) != 512 {
		t.Fatalf("expected 512-byte SRAM writes for both tables")
	}

	// Restore original tables
	if err := clamp.RestoreOriginalMaxAirmass(); err != nil {
		t.Fatalf("RestoreOriginalMaxAirmass: %v", err)
	}
	if clamp.IsModified() {
		t.Fatal("expected clamp.IsModified() == false after restore")
	}
	for i, v := range inECU(symAu) {
		if v != beforeAu[i] {
			t.Fatalf("restored MaxAirmassAu[%d] = %v, want %v", i, v, beforeAu[i])
		}
	}
	for i, v := range inECU(symMan) {
		if v != beforeMan[i] {
			t.Fatalf("restored MaxAirmass[%d] = %v, want %v", i, v, beforeMan[i])
		}
	}
	if !bytes.Equal(s.OriginalBin(), origBytes) {
		t.Error("original_bin was mutated")
	}
}

// Test 4: Keyboard stepper state transitions confirming zero auto-advance.
func TestKeyboardStepperZeroAutoAdvance(t *testing.T) {
	st := NewStepper([]float64{600, 750, 900})
	clampedTargets := []float64{}
	uploadCalls := 0
	failNextUpload := false
	maxAirMod := false
	restoredOnEsc := false

	st.OnClampMaxAir = func(target float64) error {
		clampedTargets = append(clampedTargets, target)
		maxAirMod = true
		return nil
	}
	st.OnUploadSRAM = func() error {
		uploadCalls++
		if failNextUpload {
			failNextUpload = false
			return errors.New("CAN drop")
		}
		return nil
	}
	st.OnEscapeDisarm = func() (error, bool) {
		was := maxAirMod
		if maxAirMod {
			maxAirMod = false
			restoredOnEsc = true
		}
		return nil, was
	}

	// Start in SELECT_COLUMN @ 600 mg/c
	if st.State != StateSelectColumn || st.CurrentTargetMgC() != 600 {
		t.Fatalf("initial state=%s target=%v", st.State, st.CurrentTargetMgC())
	}

	// Up/Down nudges ±25 mg/c in SELECT_COLUMN without advancing state
	st.HandleKey(KeyUp)
	if st.State != StateSelectColumn || st.CurrentTargetMgC() != 625 {
		t.Fatalf("after Up: state=%s target=%v, want SELECT_COLUMN 625", st.State, st.CurrentTargetMgC())
	}
	st.HandleKey(KeyDown)
	if st.State != StateSelectColumn || st.CurrentTargetMgC() != 600 {
		t.Fatalf("after Down: state=%s target=%v, want SELECT_COLUMN 600", st.State, st.CurrentTargetMgC())
	}

	// Enter -> CLAMP_MAX_AIR (does NOT clamp yet until second Enter)
	st.HandleKey(KeyEnter)
	if st.State != StateClampMaxAir || len(clampedTargets) != 0 {
		t.Fatalf("after 1st Enter: state=%s clamped=%v", st.State, clampedTargets)
	}

	// Enter -> clamps BstKnkCal.MaxAirmassAu/MaxAirmass & enters CAPTURE_PULL
	st.HandleKey(KeyEnter)
	if st.State != StateCapturePull || len(clampedTargets) != 1 || clampedTargets[0] != 600 {
		t.Fatalf("after 2nd Enter: state=%s clamped=%v", st.State, clampedTargets)
	}

	// Enter -> finishes capture & enters REVIEW_DELTAS
	st.HandleKey(KeyEnter)
	if st.State != StateReviewDeltas {
		t.Fatalf("after 3rd Enter: state=%s, want REVIEW_DELTAS", st.State)
	}

	// Up in REVIEW_DELTAS nudges Fuel by +1% without advancing
	st.HandleKey(KeyUp)
	if st.State != StateReviewDeltas || st.FuelNudgePct != 1.0 {
		t.Fatalf("after Up in REVIEW_DELTAS: state=%s nudge=%v", st.State, st.FuelNudgePct)
	}

	// Simulate failed upload on Enter -> pauses in UPLOAD_SRAM (UNSYNCED), does NOT advance
	failNextUpload = true
	st.HandleKey(KeyEnter)
	if st.State != StateUploadSRAM || !st.LastUploadFailed {
		t.Fatalf("after failed upload: state=%s failed=%v", st.State, st.LastUploadFailed)
	}

	// Left returns to REVIEW_DELTAS to re-adjust
	st.HandleKey(KeyLeft)
	if st.State != StateReviewDeltas {
		t.Fatalf("after Left: state=%s, want REVIEW_DELTAS", st.State)
	}

	// Enter retries upload -> succeeds -> VERIFY_NEXT (MUST NOT auto-advance to column 750!)
	st.HandleKey(KeyEnter)
	if st.State != StateVerifyNext || st.ColIdx != 0 || st.CurrentTargetMgC() != 600 {
		t.Fatalf("after ACK: state=%s colIdx=%d target=%v, want VERIFY_NEXT col 0 (600)",
			st.State, st.ColIdx, st.CurrentTargetMgC())
	}

	// Extra Enter in VERIFY_NEXT must NOT auto-advance column
	st.HandleKey(KeyEnter)
	if st.State != StateVerifyNext || st.ColIdx != 0 {
		t.Fatalf("Enter in VERIFY_NEXT auto-advanced: state=%s colIdx=%d", st.State, st.ColIdx)
	}

	// Explicit Right Arrow advances to next column (750 mg/c) in SELECT_COLUMN
	st.HandleKey(KeyRight)
	if st.State != StateSelectColumn || st.ColIdx != 1 || st.CurrentTargetMgC() != 750 {
		t.Fatalf("after Right: state=%s colIdx=%d target=%v, want SELECT_COLUMN col 1 (750)",
			st.State, st.ColIdx, st.CurrentTargetMgC())
	}

	// Esc restores BstKnkCal.MaxAirmassAu/MaxAirmass and disarms cleanly
	st.HandleKey(KeyEscape)
	if st.State != StateSelectColumn || !restoredOnEsc || st.PromptRestoreMaxAir {
		t.Fatalf("after Esc: state=%s restored=%v promptRestore=%v", st.State, restoredOnEsc, st.PromptRestoreMaxAir)
	}
	if uploadCalls != 2 {
		t.Errorf("uploadCalls = %d, want 2", uploadCalls)
	}
}

// TestBoostProposalEU0DScaling verifies that raw 0.1% PWM tenths in
// BoostProt.OffsetHighAlt/OffsetTemp/pwm_E85adj/IFac and BoostAdap.Adaption
// are converted to % PWM when combined with Out.PWM_BoostCntrl (%) and
// BoostCal.RegMap (%).
func TestBoostProposalEU0DScaling(t *testing.T) {
	gate := DefaultGearGateConfig()
	setLoadX := []float64{900}
	rpmY := []float64{3500}
	curReg := []float64{50.0} // 50.0% PWM

	// Out.PWM_BoostCntrl = 55.0% (CF=0.1)
	// Offsets in raw 0.1% tenths: HighAlt=10 (1.0%), Temp=20 (2.0%), E85=-10 (-1.0%), BoostAdap=10 (1.0%) -> sum = 3.0%
	// Direct feedforward target = 55.0 - 3.0 = 52.0% (within ±3% step clamp of 50.0%)
	// IFac = +40 raw tenths (+4.0% PWM); 60% fold = +2.4% -> 52.4%
	samples := []PullSample{
		{
			TimeSec: 0.1, RPM: 3500, MAF: 900, MAFBoost: 905, BoostSetValue: 900,
			OutPWMBst: 55.0, OffsetHighAlt: 10, OffsetTemp: 20, PWME85Adj: -10, BoostAdap: 10, IFac: 40,
			PedalOut: 95, HasGear: true, GearCode: 11,
		},
	}

	direct := ComputeLiveBoostProposal(samples, 900, setLoadX, rpmY, curReg, gate, matrixbuilder.DefaultTuningSettings(), 0.60, false, 3.0)
	if math.Abs(direct.ProposedRegMap[0]-52.0) > 1e-6 {
		t.Errorf("direct ProposedRegMap[0] = %.2f%%, want 52.00%%", direct.ProposedRegMap[0])
	}

	folded := ComputeLiveBoostProposal(samples, 900, setLoadX, rpmY, curReg, gate, matrixbuilder.DefaultTuningSettings(), 0.60, true, 3.0)
	if math.Abs(folded.ProposedRegMap[0]-52.4) > 1e-6 {
		t.Errorf("IFac-folded ProposedRegMap[0] = %.2f%%, want 52.40%%", folded.ProposedRegMap[0])
	}
}

func TestKnockFilterActivePullAndFuelPolicy(t *testing.T) {
	gate := DefaultGearGateConfig()
	settings := matrixbuilder.DefaultTuningSettings()
	settings.EnableWidebandLagShift = false
	settings.MinValidSamplesOL = 3

	// Parked -7.3° shift retard (AirDem=12, Pedal=0, v=0) + isolated 1-tick -10.0°
	// adaptation pulse (returns in 33ms, zero KnkCnt increment) must NOT flag knock.
	cleanPull := []PullSample{
		{TimeSec: 0.00, RPM: 850, MAF: 190, PedalOut: 0, VehicleSpeed: 0, HasVehicleSpeed: true, ActiveAirDem: 12, HasActiveAirDem: true, IgnOffset: -7.3, HasGear: true, GearCode: 3},
		{TimeSec: 1.00, RPM: 2780, MAF: 660, PedalOut: 75, VehicleSpeed: 65, HasVehicleSpeed: true, IgnOffset: 0.0, LambdaExternal: 0.95, HasGear: true, GearCode: 11, TEngine: 85},
		{TimeSec: 1.033, RPM: 2780, MAF: 660, PedalOut: 75, VehicleSpeed: 66, HasVehicleSpeed: true, IgnOffset: -10.0, LambdaExternal: 0.95, HasGear: true, GearCode: 11, TEngine: 85}, // 1-tick adaptation pulse
		{TimeSec: 1.066, RPM: 2780, MAF: 660, PedalOut: 75, VehicleSpeed: 67, HasVehicleSpeed: true, IgnOffset: 0.0, LambdaExternal: 0.95, HasGear: true, GearCode: 11, TEngine: 85},
		{TimeSec: 1.100, RPM: 2780, MAF: 660, PedalOut: 75, VehicleSpeed: 68, HasVehicleSpeed: true, IgnOffset: 0.0, LambdaExternal: 0.95, HasGear: true, GearCode: 11, TEngine: 85},
	}
	ka := AnalyzePullKnock(cleanPull, 660, -0.5, -4.0)
	if ka.AnyKnock || ka.SevereKnock {
		t.Fatalf("expected parked retard & isolated -10° pulse to be ignored, got %+v", ka)
	}

	// Mild active-pull knock (-1.2°) in Fuel mode: enrichment (+delta) is allowed with warning.
	mildKnock := append([]PullSample(nil), cleanPull...)
	mildKnock[3].IgnOffset = -1.2
	mildKnock = append(mildKnock, PullSample{TimeSec: 1.133, RPM: 2780, MAF: 660, PedalOut: 75, VehicleSpeed: 69, HasVehicleSpeed: true, IgnOffset: 0.0, LambdaExternal: 0.96, HasGear: true, GearCode: 11, TEngine: 85})
	fp := ComputeLiveFuelProposal(mildKnock, 660, []float64{660}, []float64{2780}, []float64{1.09}, []float64{0.91}, gate, settings, 5.0)
	if fp.KnockBlocked {
		t.Fatalf("expected Fuel enrichment to NOT be blocked on mild knock, got reason=%q", fp.KnockReason)
	}
	if fp.KnockWarning == "" {
		t.Error("expected non-blocking KnockWarning on mild knock")
	}
	if fp.Deltas[0] <= 0 {
		t.Errorf("expected positive enrichment delta, got %+.2f", fp.Deltas[0])
	}

	// Severe active-pull knock (-4.5°) in Fuel mode:
	// - Enrichment (delta > 0) is STILL allowed & uploaded (never hard-blocked)
	// - KnockDetected = true so Auto-Tune holds the current column until knock-free.
	severeKnock := append([]PullSample(nil), cleanPull...)
	severeKnock[3].IgnOffset = -4.5
	severeKnock[4].IgnOffset = -4.5
	fpSev := ComputeLiveFuelProposal(severeKnock, 660, []float64{660}, []float64{2780}, []float64{1.09}, []float64{0.91}, gate, settings, 5.0)
	if fpSev.KnockBlocked {
		t.Fatalf("expected severe knock Fuel enrichment to NOT be hard-blocked, got reason=%q", fpSev.KnockReason)
	}
	if !fpSev.KnockDetected {
		t.Fatal("expected KnockDetected=true on severe knock")
	}
	if fpSev.Deltas[0] <= 0 {
		t.Errorf("expected positive enrichment delta on severe lean knock, got %+.2f", fpSev.Deltas[0])
	}
}

func TestPostKnockLeanLockoutAndAutoFuelHoldColumn(t *testing.T) {
	gate := DefaultGearGateConfig()
	settings := matrixbuilder.DefaultTuningSettings()
	settings.EnableWidebandLagShift = false
	settings.MinValidSamplesOL = 2

	// Two open-loop RPM rows at 780 mg/c:
	//   Cell 0 (3500 RPM): knocked cell with rich KnkFuelCal spikes inside 0.75s window + lean-out attempt -> lean-out stripped (delta = 0)
	//   Cell 1 (4500 RPM): genuinely lean readings inside 0.75s post-knock window -> positive enrichment allowed (delta > 0)
	xAxis := []float64{780}
	yAxis := []float64{3500, 4500}
	curMap := []float64{1.20, 1.15}
	tgtLam := []float64{0.86, 0.84}

	samples := []PullSample{
		// Earlier pre-knock rich samples at Cell 0 (3500 RPM) would normally push delta < 0
		{TimeSec: 0.10, RPM: 3500, MAF: 780, PedalOut: 99, VehicleSpeed: 80, HasVehicleSpeed: true, IgnOffset: 0.0, LambdaExternal: 0.80, HasGear: true, GearCode: 11, TEngine: 85},
		{TimeSec: 0.20, RPM: 3500, MAF: 780, PedalOut: 99, VehicleSpeed: 82, HasVehicleSpeed: true, IgnOffset: 0.0, LambdaExternal: 0.80, HasGear: true, GearCode: 11, TEngine: 85},
		// Knock event at t=1.00s on Cell 0 (severe -4.5°)
		{TimeSec: 1.00, RPM: 3500, MAF: 780, PedalOut: 99, VehicleSpeed: 85, HasVehicleSpeed: true, IgnOffset: -4.5, LambdaExternal: 0.78, HasGear: true, GearCode: 11, TEngine: 85},
		// Non-knocking multiplexed cylinders within 0.75s post-knock window seeing KnkFuelCal rich spike (0.76 < 0.86)
		{TimeSec: 1.20, RPM: 3500, MAF: 780, PedalOut: 99, VehicleSpeed: 88, HasVehicleSpeed: true, IgnOffset: 0.0, LambdaExternal: 0.76, HasGear: true, GearCode: 11, TEngine: 85},
		{TimeSec: 1.40, RPM: 3500, MAF: 780, PedalOut: 99, VehicleSpeed: 90, HasVehicleSpeed: true, IgnOffset: 0.0, LambdaExternal: 0.77, HasGear: true, GearCode: 11, TEngine: 85},
		// Genuinely lean readings at Cell 1 (4500 RPM) STILL inside 0.75s window (t=1.50, 1.60 <= 1.75):
		// Lambda.External (0.91) > TargetLambda (0.84) -> allowed to enrich!
		{TimeSec: 1.50, RPM: 4500, MAF: 780, PedalOut: 99, VehicleSpeed: 95, HasVehicleSpeed: true, IgnOffset: 0.0, LambdaExternal: 0.91, HasGear: true, GearCode: 11, TEngine: 85},
		{TimeSec: 1.60, RPM: 4500, MAF: 780, PedalOut: 99, VehicleSpeed: 98, HasVehicleSpeed: true, IgnOffset: 0.0, LambdaExternal: 0.91, HasGear: true, GearCode: 11, TEngine: 85},
		// Normal AW55-50 lift-off lockup release 11->7 at Pedal=5% during tail must NOT register as slip
		{TimeSec: 2.00, RPM: 4200, MAF: 200, PedalOut: 5, VehicleSpeed: 96, HasVehicleSpeed: true, IgnOffset: 0.0, LambdaExternal: 1.00, HasGear: true, GearCode: 7, TEngine: 85},
	}

	fp := ComputeLiveFuelProposal(samples, 780, xAxis, yAxis, curMap, tgtLam, gate, settings, 3.0)
	if fp.RejectedSlip != 0 {
		t.Errorf("lift-off 11->7 at 5%% pedal caused RejectedSlip=%d, want 0", fp.RejectedSlip)
	}
	if !fp.KnockDetected {
		t.Fatal("expected KnockDetected=true")
	}
	if fp.KnockBlocked {
		t.Fatal("expected KnockBlocked=false so valid enrichment can still upload")
	}
	// Cell 0 lean-out must be stripped to 0 (and rich post-knock rows excluded)
	if fp.Deltas[0] != 0 || fp.ProposedMap[0] != curMap[0] {
		t.Errorf("knocked Cell 0 lean-out not stripped: delta=%+.2f proposed=%.2f want 0 / %.2f", fp.Deltas[0], fp.ProposedMap[0], curMap[0])
	}
	if fp.LeanDeltasFiltered != 1 {
		t.Errorf("LeanDeltasFiltered = %d, want 1", fp.LeanDeltasFiltered)
	}
	// Cell 1 genuine lean reading inside 0.75s window must produce positive enrichment
	if fp.Deltas[1] <= 0 || fp.ProposedMap[1] <= curMap[1] {
		t.Errorf("Cell 1 genuine lean enrichment lost: delta=%+.2f proposed=%.2f", fp.Deltas[1], fp.ProposedMap[1])
	}

	// Auto-Tune decision: upload enrichment, hold ColIdx (ShouldAdvance=false), stay armed with warning!
	at := NewAutoTuner(DefaultAutoTuneConfig())
	gen, _, _, err := at.Start([]float64{660, 780, 900})
	if err != nil {
		t.Fatal(err)
	}
	at.colIdx = 1 // 780 mg/c
	at.phase = AutoUploading

	outcome := DecideAutoFuelOutcome(fp, 780)
	if !outcome.ShouldUpload {
		t.Error("expected ShouldUpload=true to upload valid positive enrichment")
	}
	if outcome.ShouldAdvance {
		t.Error("expected ShouldAdvance=false to hold 780 mg/c until knock-free")
	}
	if !strings.Contains(outcome.Warning, "KNOCK WARNING") || !strings.Contains(outcome.Warning, "780") {
		t.Errorf("unexpected warning banner: %q", outcome.Warning)
	}

	// Complete upload with advance=false -> stays armed on ColIdx 1 (780 mg/c)
	at.SetWarning(outcome.Warning)
	colIdx, tgt, _, _, ok := at.CompleteUpload(gen, outcome.ShouldAdvance)
	if !ok || !at.Active() || at.Phase() != AutoWaitingPull {
		t.Fatalf("expected AutoTuner to stay armed in AutoWaitingPull, got active=%v phase=%s", at.Active(), at.Phase())
	}
	if colIdx != 1 || tgt != 780 {
		t.Errorf("expected AutoTuner to hold colIdx=1 (780 mg/c), got colIdx=%d (%.0f mg/c)", colIdx, tgt)
	}
	if !strings.Contains(at.StatusText(time.Now()), "KNOCK WARNING") {
		t.Errorf("StatusText missing KNOCK WARNING: %q", at.StatusText(time.Now()))
	}

	// Follow-up knock-free pull clears warning and advances to 900 mg/c
	cleanOutcome := DecideAutoFuelOutcome(FuelProposal{ValidSamples: 10, UpdatedCells: 0}, 780)
	if !cleanOutcome.ShouldAdvance || cleanOutcome.Warning != "" {
		t.Fatalf("knock-free pull should advance and clear warning: %+v", cleanOutcome)
	}
	at.phase = AutoUploading
	at.SetWarning(cleanOutcome.Warning)
	colIdx, tgt, _, _, ok = at.CompleteUpload(gen, cleanOutcome.ShouldAdvance)
	if !ok || colIdx != 2 || tgt != 900 {
		t.Errorf("after knock-free pull expected colIdx=2 (900 mg/c), got colIdx=%d (%.0f mg/c)", colIdx, tgt)
	}
}

func TestBoostSteadyStateUnderboostAndKnockHold(t *testing.T) {
	gate := DefaultGearGateConfig()
	settings := matrixbuilder.DefaultTuningSettings()
	setLoadX := []float64{1050}
	rpmY := []float64{3500}
	curReg := []float64{50.0}

	// Spool-up (< 0.8s after WOT or |dP/dt| > 0.35 bar/s) must be excluded as spool error,
	// whereas steady-state underboost (>= 0.8s after WOT AND |dP/dt| <= 0.35 bar/s) must be
	// included so RegMap steps up toward target PWM (clamped by +3.0% PWM).
	samples := []PullSample{
		// WOT onset at t=1.0s: fast pressure climb (spool-up -> excluded)
		{TimeSec: 1.00, RPM: 3500, MAF: 700, MAFBoost: 700, BoostSetValue: 1050, PressBar: 1.20, OutPWMBst: 80.0, PedalOut: 99, HasGear: true, GearCode: 11},
		{TimeSec: 1.25, RPM: 3500, MAF: 820, MAFBoost: 820, BoostSetValue: 1050, PressBar: 1.45, OutPWMBst: 80.0, PedalOut: 99, HasGear: true, GearCode: 11}, // dP/dt=1.0, elapsed=0.25s
		{TimeSec: 1.70, RPM: 3500, MAF: 955, MAFBoost: 955, BoostSetValue: 1050, PressBar: 1.69, OutPWMBst: 62.0, PedalOut: 99, HasGear: true, GearCode: 11}, // elapsed=0.70s < 0.8s -> excluded
		// Steady-state underboost at t=1.90s & t=2.15s (elapsed >= 0.8s, |dP/dt| <= 0.05 <= 0.35)
		{TimeSec: 1.90, RPM: 3500, MAF: 960, MAFBoost: 960, BoostSetValue: 1050, PressBar: 1.70, OutPWMBst: 62.0, PedalOut: 99, HasGear: true, GearCode: 11},
		{TimeSec: 2.15, RPM: 3500, MAF: 965, MAFBoost: 965, BoostSetValue: 1050, PressBar: 1.71, OutPWMBst: 62.0, PedalOut: 99, HasGear: true, GearCode: 11},
	}

	bp := ComputeLiveBoostProposal(samples, 1050, setLoadX, rpmY, curReg, gate, settings, 0.60, false, 3.0)
	if bp.ValidSamples != 2 {
		t.Fatalf("expected 2 steady-state underboost samples included (and 3 spool-up excluded), got %d", bp.ValidSamples)
	}
	if bp.SpoolErrorMgC <= 0 {
		t.Errorf("expected non-zero SpoolErrorMgC from spool-up rows, got %v", bp.SpoolErrorMgC)
	}
	// Clamped to +3.0% step -> 53.0% PWM
	if math.Abs(bp.ProposedRegMap[0]-53.0) > 1e-6 {
		t.Errorf("steady-state underboost ProposedRegMap[0] = %.1f%%, want 53.0%%", bp.ProposedRegMap[0])
	}

	// Same pull with active-pull knock: PWM increases (delta > 0) MUST be blocked and column held,
	// without disarming Auto-Tune.
	knockedSamples := append([]PullSample(nil), samples...)
	knockedSamples[4].IgnOffset = -1.5
	bpKnk := ComputeLiveBoostProposal(knockedSamples, 1050, setLoadX, rpmY, curReg, gate, settings, 0.60, false, 3.0)
	if !bpKnk.KnockDetected {
		t.Fatal("expected Boost KnockDetected=true")
	}
	if bpKnk.Deltas[0] > 0 || bpKnk.ProposedRegMap[0] > curReg[0] {
		t.Errorf("Boost knock failed to block PWM increase: delta=%+.1f proposed=%.1f", bpKnk.Deltas[0], bpKnk.ProposedRegMap[0])
	}
	boostOut := DecideAutoBoostOutcome(bpKnk, 1050)
	if boostOut.ShouldUpload || boostOut.ShouldAdvance {
		t.Errorf("Boost knocked pull must not upload increases or advance: %+v", boostOut)
	}
	if !strings.Contains(boostOut.Warning, "KNOCK WARNING") {
		t.Errorf("expected KNOCK WARNING on Boost knock, got %q", boostOut.Warning)
	}
}

func TestAutoTuneStopSoundEmitted(t *testing.T) {
	startPCM := generateStartAlertPCM()
	stopPCM := generateStopAlertPCM()
	if len(startPCM) == 0 || len(startPCM)%4 != 0 {
		t.Fatalf("invalid start alert PCM length: %d", len(startPCM))
	}
	if len(stopPCM) != len(startPCM) {
		t.Fatalf("expected matching start/stop PCM length, got %d vs %d", len(startPCM), len(stopPCM))
	}
	if bytes.Equal(startPCM, stopPCM) {
		t.Fatal("expected start (ascending) and stop (descending) PCM waveforms to differ")
	}
	nonZero := false
	for _, b := range stopPCM {
		if b != 0 {
			nonZero = true
			break
		}
	}
	if !nonZero {
		t.Fatal("expected non-silent stop alert PCM waveform")
	}

	origHook := playAutoTuneStopSound
	defer func() { playAutoTuneStopSound = origHook }()

	beepCount := 0
	playAutoTuneStopSound = func() { beepCount++ }

	w := &Widget{autoTuner: NewAutoTuner(DefaultAutoTuneConfig())}
	// Stopping when idle must NOT emit sound
	w.stopAutoTune("idle")
	if beepCount != 0 {
		t.Fatalf("expected 0 beeps when already idle, got %d", beepCount)
	}
	// Stopping an active Auto-Tune session MUST emit sound once
	if _, _, _, err := w.autoTuner.Start([]float64{660, 780}); err != nil {
		t.Fatal(err)
	}
	w.stopAutoTune("stopped")
	if beepCount != 1 {
		t.Fatalf("expected 1 beep when stopping active Auto-Tune, got %d", beepCount)
	}
}

func TestLiveFuelInterpolatesOpenLoopTargetLambda(t *testing.T) {
	gate := DefaultGearGateConfig()
	gate.M5GearLimTab = []float64{460, 460}
	settings := matrixbuilder.DefaultTuningSettings()
	settings.EnableWidebandLagShift = false
	settings.MinValidSamplesOL = 3

	// Breakpoints 1050 and 1400 mg/c at 3920 RPM (targets 0.790 and 0.770).
	// Sample at MAF = 1280 mg/c (nearest cell = 1400):
	// Interpolated target = 0.790 + ((1280-1050)/(1400-1050))*(0.770-0.790) = 0.776857.
	xAxis := []float64{1050, 1400}
	yAxis := []float64{3920}
	curMap := []float64{1.20, 1.20}
	tgtLam := []float64{0.790, 0.770}
	interpTgt := 0.790 + ((1280.0-1050.0)/(1400.0-1050.0))*(0.770-0.790)

	// 1. On-target at 1280 mg/c -> MUST yield 0.00 delta (no false enrichment toward 0.770)
	var onTarget []PullSample
	for i := 0; i < 5; i++ {
		onTarget = append(onTarget, PullSample{
			TimeSec: float64(i) * 0.1, RPM: 3920, MAF: 1280, PedalOut: 99,
			VehicleSpeed: 100, HasVehicleSpeed: true, LambdaExternal: interpTgt,
			HasGear: true, GearCode: 11, TEngine: 85,
		})
	}
	fpOK := ComputeLiveFuelProposal(onTarget, 1300, xAxis, yAxis, curMap, tgtLam, gate, settings, 5.0)
	if fpOK.ValidSamples != 5 {
		t.Fatalf("expected 5 valid samples at 1280 mg/c, got %d", fpOK.ValidSamples)
	}
	if fpOK.Deltas[1] != 0 {
		t.Errorf("on-target 1280 mg/c produced delta=%+.2f on 1400 col, want 0.00", fpOK.Deltas[1])
	}

	// 2. +5% lean relative to interpolated target -> MUST yield +5% on 1400 col (1.20 * 1.05 = 1.26)
	var leanPull []PullSample
	for i := 0; i < 5; i++ {
		leanPull = append(leanPull, PullSample{
			TimeSec: float64(i) * 0.1, RPM: 3920, MAF: 1280, PedalOut: 99,
			VehicleSpeed: 100, HasVehicleSpeed: true, LambdaExternal: interpTgt * 1.05,
			HasGear: true, GearCode: 11, TEngine: 85,
		})
	}
	fpLean := ComputeLiveFuelProposal(leanPull, 1300, xAxis, yAxis, curMap, tgtLam, gate, settings, 5.0)
	if fpLean.ProposedMap[1] != 1.26 {
		t.Errorf("+5%% lean 1280 mg/c proposed 1400 col = %.2f, want 1.26", fpLean.ProposedMap[1])
	}
}

func TestAutoTunerLifecycleAndWrapAround(t *testing.T) {
	at := NewAutoTuner(DefaultAutoTuneConfig())
	if at.Active() || at.Phase() != AutoIdle {
		t.Fatalf("expected initial AutoIdle, got active=%v phase=%s", at.Active(), at.Phase())
	}

	// Unsorted columns must be sorted ascending so we start at the smallest target (660).
	gen, firstTarget, sorted, err := at.Start([]float64{900, 660, 780})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if firstTarget != 660 || len(sorted) != 3 || sorted[0] != 660 || sorted[2] != 900 {
		t.Fatalf("expected sorted [660 780 900] starting at 660, got first=%.0f sorted=%v", firstTarget, sorted)
	}

	t0 := time.Date(2026, 12, 21, 21, 0, 0, 0, time.UTC)

	// 1. Pre-pull cruise samples
	at.OnSample(PullSample{PedalOut: 25, RPM: 2500, MAF: 300}, t0)
	at.OnSample(PullSample{PedalOut: 30, RPM: 2550, MAF: 320}, t0.Add(200*time.Millisecond))

	// 2. Brief WOT blip (< 1.0s) must be ignored and return to AutoWaitingPull
	at.OnSample(PullSample{PedalOut: 99.0, RPM: 2600, MAF: 600}, t0.Add(400*time.Millisecond))
	if at.Phase() != AutoPullPending {
		t.Fatalf("expected AutoPullPending on WOT onset, got %s", at.Phase())
	}
	at.OnSample(PullSample{PedalOut: 99.0, RPM: 2800, MAF: 650}, t0.Add(1100*time.Millisecond)) // 0.7s
	if at.Phase() != AutoPullPending {
		t.Fatalf("expected AutoPullPending at 0.7s WOT, got %s", at.Phase())
	}
	at.OnSample(PullSample{PedalOut: 50.0, RPM: 2850, MAF: 400}, t0.Add(1200*time.Millisecond))
	if at.Phase() != AutoWaitingPull {
		t.Fatalf("expected brief <1s blip to return to AutoWaitingPull, got %s", at.Phase())
	}

	// 3. Real pull: Out.X_AccPedal > 98% for >= 1.0s
	pullStart := t0.Add(2 * time.Second)
	at.OnSample(PullSample{PedalOut: 98.5, RPM: 2500, MAF: 660}, pullStart)
	at.OnSample(PullSample{PedalOut: 99.5, RPM: 3200, MAF: 660}, pullStart.Add(500*time.Millisecond))
	if at.Phase() != AutoPullPending {
		t.Fatalf("expected AutoPullPending at 0.5s, got %s", at.Phase())
	}
	at.OnSample(PullSample{PedalOut: 100.0, RPM: 4000, MAF: 660}, pullStart.Add(1000*time.Millisecond))
	if at.Phase() != AutoPullActive {
		t.Fatalf("expected AutoPullActive at 1.0s WOT, got %s", at.Phase())
	}
	// Pull continues to 2.5s
	at.OnSample(PullSample{PedalOut: 100.0, RPM: 5500, MAF: 660}, pullStart.Add(2500*time.Millisecond))

	// Lift off -> AutoSettling (5s countdown)
	liftTime := pullStart.Add(2700 * time.Millisecond)
	if trig := at.OnSample(PullSample{PedalOut: 10.0, RPM: 5400, MAF: 200}, liftTime); trig != nil {
		t.Fatal("should not trigger immediately at lift-off")
	}
	if at.Phase() != AutoSettling {
		t.Fatalf("expected AutoSettling after lift-off, got %s", at.Phase())
	}

	// 3s into settle -> still settling (not triggered yet)
	if trig := at.OnSample(PullSample{PedalOut: 5.0, RPM: 3000, MAF: 150}, liftTime.Add(3*time.Second)); trig != nil {
		t.Fatal("should not trigger before 5s settle delay")
	}

	// Re-application of WOT during settle returns to AutoPullActive without triggering
	if trig := at.OnSample(PullSample{PedalOut: 99.0, RPM: 3500, MAF: 660}, liftTime.Add(3500*time.Millisecond)); trig != nil {
		t.Fatal("should not trigger when driver resumes WOT")
	}
	if at.Phase() != AutoPullActive {
		t.Fatalf("expected AutoPullActive when WOT resumed during settle, got %s", at.Phase())
	}

	// Final lift-off -> 5s later triggers AutoTuneTrigger
	finalLift := liftTime.Add(4 * time.Second)
	at.OnSample(PullSample{PedalOut: 0.0, RPM: 4500, MAF: 150}, finalLift)
	if trig := at.OnTick(finalLift.Add(4900 * time.Millisecond)); trig != nil {
		t.Fatal("should not trigger at 4.9s")
	}
	trig := at.OnTick(finalLift.Add(5 * time.Second))
	if trig == nil {
		t.Fatal("expected AutoTuneTrigger after 5.0s settle delay")
	}
	if trig.Generation != gen || trig.TargetMgC != 660 || trig.Cycle != 1 {
		t.Fatalf("unexpected trigger: %+v", trig)
	}
	if len(trig.Samples) < 5 {
		t.Fatalf("expected buffered pull + tail samples, got %d", len(trig.Samples))
	}
	if at.Phase() != AutoUploading {
		t.Fatalf("expected AutoUploading after trigger, got %s", at.Phase())
	}

	// 4. Advance through entire sequence [660 -> 780 -> 900 -> wrap to 660 (Cycle 2)]
	idx, tgt, cycle, wrapped, ok := at.CompleteUpload(gen, true)
	if !ok || idx != 1 || tgt != 780 || cycle != 1 || wrapped {
		t.Fatalf("step 1->2 got idx=%d tgt=%.0f cycle=%d wrapped=%v ok=%v", idx, tgt, cycle, wrapped, ok)
	}

	// Simulate pull 2 (780) -> advance to 900
	at.phase = AutoUploading
	idx, tgt, cycle, wrapped, ok = at.CompleteUpload(gen, true)
	if !ok || idx != 2 || tgt != 900 || cycle != 1 || wrapped {
		t.Fatalf("step 2->3 got idx=%d tgt=%.0f cycle=%d wrapped=%v ok=%v", idx, tgt, cycle, wrapped, ok)
	}

	// Simulate pull 3 (900) -> wrap back to 660 (Cycle 2)
	at.phase = AutoUploading
	idx, tgt, cycle, wrapped, ok = at.CompleteUpload(gen, true)
	if !ok || idx != 0 || tgt != 660 || cycle != 2 || !wrapped {
		t.Fatalf("wrap step 3->1 got idx=%d tgt=%.0f cycle=%d wrapped=%v ok=%v", idx, tgt, cycle, wrapped, ok)
	}

	// 5. Stop invalidates in-flight generation
	at.phase = AutoUploading
	at.Stop()
	if at.Active() || at.Phase() != AutoIdle {
		t.Fatalf("expected AutoIdle after Stop, got %s", at.Phase())
	}
	if _, _, _, _, ok := at.CompleteUpload(gen, true); ok {
		t.Fatal("expected CompleteUpload to reject stale generation after Stop")
	}
}

func TestEU0DF25OActiveAirDemStrictAllowList(t *testing.T) {
	// Strict allow-list verified against EU0DF25O 0x0001AD38..0x0001AEF2:
	// Accept ONLY 10 (PedalMap), 20 (Engine Max Torque), and 50 with Ioff >= -0.5°.
	if IsActiveAirDemRejected(10, 0, true) {
		t.Error("code 10 (PedalMap) must be accepted")
	}
	if IsActiveAirDemRejected(20, 0, true) {
		t.Error("code 20 (Engine Max Torque) must be accepted")
	}
	if IsActiveAirDemRejected(50, -0.5, true) {
		t.Error("code 50 with Ioff = -0.5° must be accepted")
	}
	if !IsActiveAirDemRejected(50, -0.6, true) {
		t.Error("code 50 with Ioff = -0.6° must be rejected")
	}
	// Every other EU0DF25O limiter/fault/unlisted code must be rejected.
	rejected := []int{0, 11, 12, 21, 22, 23, 24, 25, 26, 28, 29, 31, 40, 41, 51, 52, 53, 55, 61, 62, 70, 71, 80, 99}
	for _, code := range rejected {
		if !IsActiveAirDemRejected(code, 0, true) {
			t.Errorf("code %d must be rejected by strict allow-list", code)
		}
	}
}

func TestEU0DF25OAdaptPulse250msAndNoiseReduction(t *testing.T) {
	// 1. 3-combustion KnkAdapt.IgnOffset (-10.0°) pulse lasting 200 ms at ~1800-2000 RPM
	// with zero KnkCntCyl increment must be ignored as an adapt pulse (<= 250 ms).
	adaptSamples := []PullSample{
		{TimeSec: 0.00, RPM: 2000, MAF: 700, PedalOut: 99, IgnOffset: 0.0, HasKnkCnt: true, KnkCntCyl: [4]float64{1, 0, 0, 0}},
		{TimeSec: 0.05, RPM: 2050, MAF: 720, PedalOut: 99, IgnOffset: -10.0, HasKnkCnt: true, KnkCntCyl: [4]float64{1, 0, 0, 0}},
		{TimeSec: 0.15, RPM: 2100, MAF: 730, PedalOut: 99, IgnOffset: -10.0, HasKnkCnt: true, KnkCntCyl: [4]float64{1, 0, 0, 0}},
		{TimeSec: 0.23, RPM: 2150, MAF: 740, PedalOut: 99, IgnOffset: -10.0, HasKnkCnt: true, KnkCntCyl: [4]float64{1, 0, 0, 0}},
		{TimeSec: 0.25, RPM: 2200, MAF: 750, PedalOut: 99, IgnOffset: 0.0, HasKnkCnt: true, KnkCntCyl: [4]float64{1, 0, 0, 0}},
	}
	ka200 := AnalyzePullKnock(adaptSamples, 780, -0.5, -4.0)
	if ka200.AnyKnock {
		t.Fatalf("expected 200ms -10° pulse with 0 knock count increment to be ignored, got %q", ka200.Reason)
	}
	// Extending the pulse past 250 ms (300 ms) must trigger real knock.
	longPulse := append([]PullSample(nil), adaptSamples...)
	longPulse[4].TimeSec = 0.36
	ka300 := AnalyzePullKnock(longPulse, 780, -0.5, -4.0)
	if !ka300.AnyKnock {
		t.Fatal("expected >250ms -10° retard pulse to be flagged as real knock")
	}

	// 2. BoostProt.NoiseReduction (raw 0.1% PWM tenths) must be subtracted in ComputeLiveBoostProposal.
	gate := DefaultGearGateConfig()
	settings := matrixbuilder.DefaultTuningSettings()
	// OutPWMBst=55.0%, HighAlt=10 (1.0%), Temp=20 (2.0%), E85=-10 (-1.0%), BoostAdap=10 (1.0%), NoiseReduction=20 (2.0%)
	// Sum of offsets = 5.0% -> target RegMap = 55.0 - 5.0 = 50.0%
	var bSamples []PullSample
	for i := 0; i < 6; i++ {
		bSamples = append(bSamples, PullSample{
			TimeSec: float64(i) * 0.1, RPM: 3500, MAF: 1000, MAFBoost: 1000, BoostSetValue: 1000,
			PedalOut: 99, PressBar: 1.8, HasGear: true, GearCode: 11,
			OutPWMBst: 55.0, OffsetHighAlt: 10, OffsetTemp: 20, PWME85Adj: -10, BoostAdap: 10, NoiseReduction: 20,
		})
	}
	bp := ComputeLiveBoostProposal(bSamples, 1000, []float64{1000}, []float64{3500}, []float64{48.0}, gate, settings, 0.6, false, 5.0)
	if math.Abs(bp.ProposedRegMap[0]-50.0) > 1e-6 {
		t.Errorf("NoiseReduction feedforward ProposedRegMap[0] = %.2f, want 50.0", bp.ProposedRegMap[0])
	}
}

func TestEU0DF25OLiveE85TargetSelectionAndMaxLoadBlend(t *testing.T) {
	// 1. Target selection thresholds under EU0DF25O E85Cal.X_EthActMinFuel=80, MaxFuel=850
	if sel := SelectLiveFuelTarget(6.9, 80, 850, ""); sel.Blocked || sel.SymbolName != "BFuelCal.Map" || sel.BlendWeight != 0 {
		t.Fatalf("E=6.9%% auto sel = %+v, want BFuelCal.Map (w=0, unblocked)", sel)
	}
	if sel := SelectLiveFuelTarget(15.7, 80, 850, ""); sel.Blocked || sel.SymbolName != "BFuelCal.Map" {
		t.Fatalf("E=15.7%% (w=0.10) auto sel = %+v, want BFuelCal.Map", sel)
	}
	if sel := SelectLiveFuelTarget(77.3, 80, 850, ""); sel.Blocked || sel.SymbolName != "BFuelCal.StartMap" {
		t.Fatalf("E=77.3%% (w=0.90) auto sel = %+v, want BFuelCal.StartMap", sel)
	}
	// Mid-blend (E=46.5%, w=0.50) must block Auto upload and require manual target selection
	midSel := SelectLiveFuelTarget(46.5, 80, 850, "")
	if !midSel.Blocked || midSel.SymbolName != "" || midSel.Warning == "" {
		t.Fatalf("E=46.5%% auto sel = %+v, want Blocked=true with warning", midSel)
	}
	autoOut := DecideAutoFuelOutcome(FuelProposal{TargetBlocked: true, TargetBlockReason: midSel.Warning}, 900)
	if autoOut.ShouldUpload || autoOut.ShouldAdvance || autoOut.Warning == "" {
		t.Fatalf("mid-blend DecideAutoFuelOutcome = %+v, want hold without upload", autoOut)
	}

	// Manual override at E=46.5% (w=0.50) de-blends BFuelCal.Map against BFuelCal.StartMap
	manSel := SelectLiveFuelTarget(46.5, 80, 850, "BFuelCal.Map")
	if manSel.Blocked || manSel.SymbolName != "BFuelCal.Map" || math.Abs(manSel.BlendWeight-0.5) > 1e-9 {
		t.Fatalf("E=46.5%% manual sel = %+v, want BFuelCal.Map w=0.5", manSel)
	}
	gate := DefaultGearGateConfig()
	settings := matrixbuilder.DefaultTuningSettings()
	settings.EnableWidebandLagShift = false
	settings.MinValidSamplesOL = 3
	// CurMap = 1.00, OtherMap (StartMap) = 1.20, w = 0.50 -> blended = 1.10.
	// Measured lambda = 0.84 vs target 0.80 (+5% lean -> target blended = 1.155)
	// De-blended BFuelCal.Map = (1.155 - 0.5*1.20) / 0.5 = 1.11 (clamped by ±15% -> 1.11).
	var samples []PullSample
	for i := 0; i < 5; i++ {
		samples = append(samples, PullSample{
			TimeSec: float64(i) * 0.1, RPM: 3920, MAF: 900, PedalOut: 99,
			VehicleSpeed: 90, HasVehicleSpeed: true, LambdaExternal: 0.84,
			HasGear: true, GearCode: 11, TEngine: 86,
		})
	}
	fp := ComputeLiveFuelProposalForTarget(samples, 900, []float64{900}, []float64{3920},
		[]float64{1.00}, []float64{1.20}, []float64{0.80}, "BFuelCal.Map", 0.50, gate, settings, 15.0)
	if fp.ProposedMap[0] != 1.11 {
		t.Errorf("mid-blend de-blended ProposedMap[0] = %.2f, want 1.11", fp.ProposedMap[0])
	}

	// 2. BlendedLiveMaxLoad reads LambdaCal.MaxLoadNormTab + MaxLoadE85Tab + X_BlendLambdaTAB
	fw := newFakeOpenT7FW()
	add1D := func(name string, addr uint32, vals []float64) {
		sym := &symbol.Symbol{Name: name, Address: addr, Type: symbol.KONST, Correctionfactor: 1.0}
		enc := sym.EncodeFloat64s(vals)
		sym.Length = uint16(len(enc))
		_ = sym.SetData(enc)
		fw.Add(sym)
	}
	add1D("LambdaCal.RpmSp", 0x00F0847E, []float64{2400, 5060})
	add1D("LambdaCal.MaxLoadNormTab", 0x00F084DE, []float64{630, 450})
	add1D("LambdaCal.MaxLoadE85Tab", 0x00F08830, []float64{1150, 570})
	add1D("LambdaCal.X_EthActSP", 0x00F088BA, []float64{150, 250, 450, 650, 850})
	add1D("LambdaCal.X_BlendLambdaTAB", 0x00F088B0, []float64{0, 154, 358, 512, 1024})

	ml65 := BlendedLiveMaxLoad(fw, []float64{2400, 5060}, 65.0)
	if math.Abs(ml65[0]-890) > 1e-6 || math.Abs(ml65[1]-510) > 1e-6 {
		t.Errorf("BlendedLiveMaxLoad(65%%) = %v, want [890 510]", ml65)
	}
}

func TestEU0DF25OPIDHitCellsAndNudgeCells(t *testing.T) {
	pidXSP := []float64{-200, -100, -50, 0, 30, 100, 200}
	pidYSP := []float64{1000, 1600, 2000, 3000, 4000, 5000, 6000}
	gate := DefaultGearGateConfig()

	// EU0DF25O 0x0001B620..0x0001B62C: LoadDiff = Boost.SetValue - MAF.m_AirInletBoost.
	// Sample 1: 3000 RPM (row 3), SetValue=1000, MAFBoost=970 -> LoadDiff=+30 (col 4) -> idx = 3*7+4 = 25
	// Sample 2: 4000 RPM (row 4), SetValue=1000, MAFBoost=1050 -> LoadDiff=-50 (col 2) -> idx = 4*7+2 = 30
	samples := []PullSample{
		{TimeSec: 0.0, RPM: 3000, MAF: 970, MAFBoost: 970, BoostSetValue: 1000, PedalOut: 99, HasGear: true, GearCode: 11},
		{TimeSec: 0.1, RPM: 4000, MAF: 1050, MAFBoost: 1050, BoostSetValue: 1000, PedalOut: 99, HasGear: true, GearCode: 11},
	}
	hits := ComputeHitPIDCells(samples, 1000, pidXSP, pidYSP, gate)
	if len(hits) != 2 {
		t.Fatalf("expected 2 hit PID cells, got %d (%+v)", len(hits), hits)
	}
	if hits[0].Idx != 25 || hits[0].RPM != 3000 || hits[0].LoadDiff != 30 {
		t.Errorf("hits[0] = %+v, want idx=25 (3000 RPM, +30 mg/c)", hits[0])
	}
	if hits[1].Idx != 30 || hits[1].RPM != 4000 || hits[1].LoadDiff != -50 {
		t.Errorf("hits[1] = %+v, want idx=30 (4000 RPM, -50 mg/c)", hits[1])
	}

	// Build a mock 7x7 BoostCal.PMap and verify NudgePIDMapCells updates ONLY hit cells (leaving [0,0] untouched).
	fw := newFakeOpenT7FW()
	pmapVals := make([]float64, 49)
	for i := range pmapVals {
		pmapVals[i] = 50
	}
	pmapSym := &symbol.Symbol{
		Name: "BoostCal.PMap", Address: 0x00F06082,
		Type: symbol.KONST | symbol.SIGNED, Correctionfactor: 1.0,
	}
	pmapEnc := pmapSym.EncodeFloat64s(pmapVals)
	pmapSym.Length = uint16(len(pmapEnc))
	_ = pmapSym.SetData(pmapEnc)
	fw.Add(pmapSym)

	w := newFakeRAMWriter(0)
	sess := NewSession("test.bin", make([]byte, 64), fw, w, nil)
	nudged, err := NudgePIDMapCells(sess, "BoostCal.PMap", hits, +5)
	if err != nil {
		t.Fatalf("NudgePIDMapCells failed: %v", err)
	}
	if len(nudged) != 2 {
		t.Fatalf("nudged count = %d, want 2", len(nudged))
	}
	got := fw.GetByName("BoostCal.PMap").Float64s()
	if got[0] != 50 {
		t.Errorf("BoostCal.PMap[0,0] = %.0f, want 50 (must NOT be nudged)", got[0])
	}
	if got[25] != 55 || got[30] != 55 {
		t.Errorf("hit cells got[25]=%.0f got[30]=%.0f, want 55, 55", got[25], got[30])
	}
}

func TestAutoTuneVoiceAnnouncements(t *testing.T) {
	origSpeak := speakAutoTuneAnnouncement
	origStop := stopAutoTuneSpeech
	origStopBeep := playAutoTuneStopSound
	defer func() {
		speakAutoTuneAnnouncement = origSpeak
		stopAutoTuneSpeech = origStop
		playAutoTuneStopSound = origStopBeep
	}()

	// 1. Verify exact voice phrasing across all stages and targets
	if got := FormatAutoStartVoice(660); got != "Auto tune armed. Target 660." {
		t.Errorf("FormatAutoStartVoice = %q", got)
	}
	if got := FormatAutoPhaseVoice(AutoWaitingPull, AutoPullPending, 660); got != "" {
		t.Errorf("WOT_DETECTING should be silent, got %q", got)
	}
	if got := FormatAutoPhaseVoice(AutoPullPending, AutoPullActive, 660); got != "Pull active. Target 660." {
		t.Errorf("AutoPullActive voice = %q", got)
	}
	if got := FormatAutoPhaseVoice(AutoPullActive, AutoPullActive, 660); got != "" {
		t.Errorf("duplicate AutoPullActive should be silent, got %q", got)
	}
	if got := FormatAutoPhaseVoice(AutoPullActive, AutoSettling, 660); got != "Pull complete. Settling." {
		t.Errorf("AutoSettling voice = %q", got)
	}
	if got := FormatAutoAdvanceVoice(AutoPullOutcome{ShouldUpload: true, UpdatedCells: 1}, 720, 1, false); got != "Uploaded 1 cell. Next target 720." {
		t.Errorf("advance 1 cell voice = %q", got)
	}
	if got := FormatAutoAdvanceVoice(AutoPullOutcome{ShouldUpload: true, UpdatedCells: 4}, 780, 1, false); got != "Uploaded 4 cells. Next target 780." {
		t.Errorf("advance 4 cells voice = %q", got)
	}
	if got := FormatAutoAdvanceVoice(AutoPullOutcome{ShouldUpload: false, UpdatedCells: 0}, 660, 2, true); got != "On target. Cycle 2. Target 660." {
		t.Errorf("wrap on target voice = %q", got)
	}
	if got := FormatAutoStopVoice("Auto-Tune stopped by operator."); got != "Auto tune stopped." {
		t.Errorf("manual stop voice = %q", got)
	}
	if got := FormatAutoStopVoice("AUTO-TUNE STOPPED: SRAM upload of BFuelCal.Map failed (UNSYNCED)"); got != "Upload failed. Auto tune stopped." {
		t.Errorf("upload failure stop voice = %q", got)
	}

	// 2. Verify hold voice phrases on knock, mid-blend, and 0 valid samples
	knkFuel := DecideAutoFuelOutcome(FuelProposal{KnockDetected: true, UpdatedCells: 2}, 780)
	if knkFuel.VoiceHoldMsg != "Knock warning. Enrichment uploaded. Holding 780." {
		t.Errorf("knkFuel.VoiceHoldMsg = %q", knkFuel.VoiceHoldMsg)
	}
	knkBoost := DecideAutoBoostOutcome(BoostProposal{KnockDetected: true, UpdatedCells: 0}, 900)
	if knkBoost.VoiceHoldMsg != "Knock warning. Holding 900." {
		t.Errorf("knkBoost.VoiceHoldMsg = %q", knkBoost.VoiceHoldMsg)
	}
	midBlend := DecideAutoFuelOutcome(FuelProposal{TargetBlocked: true, TargetBlockReason: "Mid-blend"}, 840)
	if midBlend.VoiceHoldMsg != "Mid blend blocked. Holding 840." {
		t.Errorf("midBlend.VoiceHoldMsg = %q", midBlend.VoiceHoldMsg)
	}
	noSamp := DecideAutoFuelOutcome(FuelProposal{ValidSamples: 0, UpdatedCells: 0}, 720)
	if noSamp.VoiceHoldMsg != "No valid samples. Holding 720." {
		t.Errorf("noSamp.VoiceHoldMsg = %q", noSamp.VoiceHoldMsg)
	}

	// 3. Verify widget voiceEnabled toggle gates announcements and stopAutoTune speaks/silences properly
	var spoken []string
	stoppedSpeech := 0
	speakAutoTuneAnnouncement = func(msg string) { spoken = append(spoken, msg) }
	stopAutoTuneSpeech = func() { stoppedSpeech++ }
	playAutoTuneStopSound = func() {}

	w := &Widget{autoTuner: NewAutoTuner(DefaultAutoTuneConfig()), voiceEnabled: false}
	w.announceVoice("Should stay muted")
	if len(spoken) != 0 {
		t.Fatalf("muted widget spoke %v", spoken)
	}

	w.voiceEnabled = true
	if _, _, _, err := w.autoTuner.Start([]float64{660, 780}); err != nil {
		t.Fatal(err)
	}
	w.stopAutoTune("Auto-Tune stopped by operator.")
	if len(spoken) != 1 || spoken[0] != "Auto tune stopped." {
		t.Fatalf("stopAutoTune spoken = %v, want [Auto tune stopped.]", spoken)
	}

	// Silent close (empty reason) stops speech without talking after window closes
	if _, _, _, err := w.autoTuner.Start([]float64{660}); err != nil {
		t.Fatal(err)
	}
	w.stopAutoTune("")
	if stoppedSpeech != 1 || len(spoken) != 1 {
		t.Fatalf("silent stopAutoTune: stoppedSpeech=%d spoken=%v, want 1 and unchanged spoken", stoppedSpeech, spoken)
	}
}
