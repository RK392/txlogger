package livetune

import (
	"bytes"
	"errors"
	"math"
	"os"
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

	// Mid-pull slip transitions (11->7, 12->8, 13->9) -> SLIP_DETECTED
	for _, pair := range [][2]int{{11, 7}, {12, 8}, {13, 9}} {
		r = gate.EvaluateSample(SampleGateInput{
			HasGearChannel: true, PrevGearCode: pair[0], GearCode: pair[1], TargetMgC: 900, RPM: 3500,
		})
		if r.Accepted || r.RejectReason != RejectSlipDetected || r.Decision != GateWarnSlip {
			t.Errorf("slip %d->%d = %+v, want WARN SLIP_DETECTED", pair[0], pair[1], r)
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
	for i, v := range symAu.Float64s() {
		want := min(beforeAu[i], 660.0)
		if v != want {
			t.Fatalf("MaxAirmassAu[%d] = %v, want %v", i, v, want)
		}
	}
	for i, v := range symMan.Float64s() {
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
	for i, v := range symAu.Float64s() {
		if v != beforeAu[i] {
			t.Fatalf("restored MaxAirmassAu[%d] = %v, want %v", i, v, beforeAu[i])
		}
	}
	for i, v := range symMan.Float64s() {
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

	// Severe active-pull knock (-4.5°) in Fuel mode MUST block.
	severeKnock := append([]PullSample(nil), cleanPull...)
	severeKnock[3].IgnOffset = -4.5
	severeKnock[4].IgnOffset = -4.5
	fpSev := ComputeLiveFuelProposal(severeKnock, 660, []float64{660}, []float64{2780}, []float64{1.09}, []float64{0.91}, gate, settings, 5.0)
	if !fpSev.KnockBlocked {
		t.Fatal("expected severe knock (< -4.0°) to hard-block Fuel upload")
	}
}
