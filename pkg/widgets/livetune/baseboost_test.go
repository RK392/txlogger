package livetune

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/tuningpack"
)

func makeBaseBoostMockFW() *fakeLiveFW {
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

	// Exact EU0DF25O BoostCal.n_EngSP (16 RPM breakpoints)
	nEng := []float64{450, 650, 850, 1260, 1640, 2020, 2400, 2780, 3160, 3540, 3920, 4300, 4680, 5060, 5440, 5820}
	pLim := []float64{600, 625, 645, 785, 800, 815, 835, 845, 865, 855, 840, 835, 825, 810, 795, 775}
	iLim := []float64{1400, 1300, 700, 785, 800, 815, 835, 845, 865, 855, 840, 835, 825, 810, 795, 775}

	add("BoostCal.n_EngSP", 0x00F05EF2, 0x22, 1.0, nEng)
	add("BoostCal.P_LimTab", 0x00F05F12, 0x22, 1.0, pLim)
	add("BoostCal.I_LimTab", 0x00F05F32, 0x22, 1.0, iLim)
	add("BoostCal.Hysteres", 0x00F05F52, 0x22, 1.0, []float64{2})
	add("BoostCal.ST_Enable", 0x00F0629A, 0x26, 1.0, []float64{1})
	add("BoostCal.EnableBoostAdap", 0x00F06300, 0x22, 1.0, []float64{1})
	add("BoostProt.PWMCalc", 0x00F0BA22, 0x21, 1.0, []float64{980}) // stale 98% NoiseReduction!
	add("BoostProt.ST_PWM2Perc", 0x00F0BA34, 0x24, 1.0, []float64{1})
	add("AirCompCal.T_AirLimSP", 0x00F023B0, 0x23, 1.0,
		[]float64{-30, -20, -10, 0, 10, 20, 30, 40, 50, 60, 70, 80, 90, 100})
	add("AirCompCal.AirLimTab", 0x00F023CC, 0x22, 1.0,
		[]float64{1315, 1260, 1220, 1170, 1130, 1090, 1040, 1000, 960, 920, 880, 880, 880, 880})
	return &fakeLiveFW{Collection: col, raw: raw}
}

// recordingRAMWriter records every SetRAM write in exact chronological order
// and allows injecting failures on a specific target SRAM address.
type recordingRAMWriter struct {
	ram      map[uint32][]byte
	ops      []uint32
	failAddr uint32
	failLeft int
}

func newRecordingRAMWriter() *recordingRAMWriter {
	return &recordingRAMWriter{ram: make(map[uint32][]byte)}
}

func (r *recordingRAMWriter) SetRAM(addr uint32, data []byte) error {
	r.ops = append(r.ops, addr)
	if r.failAddr == addr && r.failLeft > 0 {
		r.failLeft--
		return errors.New("simulated CAN NACK")
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	r.ram[addr] = cp
	return nil
}

func (r *recordingRAMWriter) GetRAM(addr uint32, length uint32) ([]byte, error) {
	if b, ok := r.ram[addr]; ok && uint32(len(b)) == length {
		cp := make([]byte, len(b))
		copy(cp, b)
		return cp, nil
	}
	return nil, errors.New("uninitialized SRAM address")
}

// TestBaseBoostLockSafeEngageAndRestore verifies the critical EU0DF25O safety
// sequence: EnableBoostAdap=0 -> ST_Enable=0 -> PWMCalc=20 (0x0014, 2.0%) ->
// ST_PWM2Perc=0 with readback verification, zero shadow_bin mutation, and
// clean Restore() back to ST_Enable=1 even when live writes are disarmed.
func TestBaseBoostLockSafeEngageAndRestore(t *testing.T) {
	fw := makeBaseBoostMockFW()
	rw := newRecordingRAMWriter()
	sess := NewSession("orig.bin", []byte("orig"), fw, rw, nil)
	sess.sleepFn = func(time.Duration) {}

	lock := NewBaseBoostLock(sess)
	if err := lock.Engage(); err != nil {
		t.Fatalf("Engage failed: %v", err)
	}
	if !lock.IsEngaged() {
		t.Fatal("expected lock.IsEngaged() == true")
	}

	// Verify exact write ordering: ST_Enable=0 BEFORE PWMCalc=20.
	stAddr := uint32(0x00F0629A)
	pwmAddr := uint32(0x00F0BA22)
	adapAddr := uint32(0x00F06300)
	p2Addr := uint32(0x00F0BA34)

	idxOf := func(a uint32) int {
		for i, op := range rw.ops {
			if op == a {
				return i
			}
		}
		return -1
	}
	if idxOf(adapAddr) < 0 || idxOf(stAddr) < 0 || idxOf(pwmAddr) < 0 || idxOf(p2Addr) < 0 {
		t.Fatalf("missing expected SRAM writes; ops=%x", rw.ops)
	}
	if !(idxOf(adapAddr) < idxOf(stAddr) && idxOf(stAddr) < idxOf(pwmAddr)) {
		t.Fatalf("unsafe write order: expected EnableBoostAdap -> ST_Enable -> PWMCalc, got %x", rw.ops)
	}

	// Verify exact bytes in SRAM: ST_Enable=0x00, PWMCalc=0x0014 (20 = 2.0%), ST_PWM2Perc=0x00.
	if got := rw.ram[stAddr]; !bytes.Equal(got, []byte{0x00}) {
		t.Errorf("SRAM BoostCal.ST_Enable = %x, want 00", got)
	}
	wantPWM20 := make([]byte, 2)
	binary.BigEndian.PutUint16(wantPWM20, BaseBoostPWMRaw)
	if got := rw.ram[pwmAddr]; !bytes.Equal(got, wantPWM20) {
		t.Errorf("SRAM BoostProt.PWMCalc = %x, want %x (20 = 2.0%%)", got, wantPWM20)
	}
	if got := rw.ram[p2Addr]; !bytes.Equal(got, []byte{0x00}) {
		t.Errorf("SRAM BoostProt.ST_PWM2Perc = %x, want 00", got)
	}

	// Verify shadow_bin was NOT mutated with ST_Enable=0!
	if vals := fw.GetByName("BoostCal.ST_Enable").Float64s(); len(vals) != 1 || vals[0] != 1 {
		t.Fatalf("shadow_bin BoostCal.ST_Enable mutated to %v; must remain 1", vals)
	}

	// Disarm session (e.g. Esc) and verify Restore() STILL restores ST_Enable=1 and EnableBoostAdap=1!
	sess.Disarm()
	if err := lock.Restore(); err != nil {
		t.Fatalf("Restore while disarmed failed: %v", err)
	}
	if lock.IsEngaged() {
		t.Fatal("expected lock.IsEngaged() == false after Restore")
	}
	if got := rw.ram[stAddr]; !bytes.Equal(got, []byte{0x01}) {
		t.Errorf("restored SRAM BoostCal.ST_Enable = %x, want 01", got)
	}
	if got := rw.ram[adapAddr]; !bytes.Equal(got, []byte{0x00, 0x01}) {
		t.Errorf("restored SRAM BoostCal.EnableBoostAdap = %x, want 0001", got)
	}
}

// TestBaseBoostLockRollsBackSTEnableIfPWMWriteFails verifies that if writing
// BoostProt.PWMCalc=20 fails after setting BoostCal.ST_Enable=0, Engage()
// immediately rolls back BoostCal.ST_Enable=1 so stale 98% PWM is never held.
func TestBaseBoostLockRollsBackSTEnableIfPWMWriteFails(t *testing.T) {
	fw := makeBaseBoostMockFW()
	rw := newRecordingRAMWriter()
	rw.failAddr = 0x00F0BA22 // BoostProt.PWMCalc fails all 3 retry attempts
	rw.failLeft = 10

	sess := NewSession("orig.bin", []byte("orig"), fw, rw, nil)
	sess.sleepFn = func(time.Duration) {}

	lock := NewBaseBoostLock(sess)
	if err := lock.Engage(); err == nil {
		t.Fatal("expected Engage() to fail when BoostProt.PWMCalc write fails")
	}
	if lock.IsEngaged() {
		t.Fatal("lock must not report engaged after failed PWMCalc write")
	}
	if got := rw.ram[0x00F0629A]; !bytes.Equal(got, []byte{0x01}) {
		t.Errorf("BoostCal.ST_Enable was NOT rolled back to 0x01 (got %x)", got)
	}
}

// TestComputeBaseBoostCalibrationNormalizationAndGates verifies:
//   - AirComp.LimComp normalization (cold night LimComp=1130 recovers true 40°C standard base boost)
//   - Rejection of HighPWM (>2.5%), throttle-limited (SetValue-MAF < 15), spool ramp (<0.6s & high dP/dt),
//     FCut, knock, TCM limiter (ST_ActiveAirDem=21)
//   - Preservation of low-RPM idle breakpoints (450, 650, 850, 1260 RPM)
//   - Interior gap linear interpolation and P_Lim <= I_Lim invariant
func TestComputeBaseBoostCalibrationNormalizationAndGates(t *testing.T) {
	fw := makeBaseBoostMockFW()
	md, err := LoadBaseBoostMapData(fw)
	if err != nil {
		t.Fatalf("LoadBaseBoostMapData: %v", err)
	}

	// True standard (40°C, 1013 mbar) base boost curve across 2020..5440 RPM.
	// Deliberately skip 3540 RPM so interior-gap interpolation is tested.
	trueStd := map[float64]float64{
		2020: 760,
		2400: 790,
		2780: 810,
		3160: 830,
		// 3540 omitted -> should linearly interpolate to (830+820)/2 = 825
		3920: 820,
		4300: 805,
		4680: 790,
		5060: 775,
		5440: 755,
	}

	// Simulate a cold night: AirComp.LimComp = 1130 (1.13x denser air -> raw MAF is 1.13x higher!).
	const limComp = 1130.0
	var samples []BaseBoostSample
	tSec := 0.0

	// Spool-up rows (t = 0.0..0.4s -> should be rejected by MinSpoolDelaySec=0.6s).
	for i := 0; i < 5; i++ {
		samples = append(samples, BaseBoostSample{
			TimeSec: tSec, FileID: 1, RPM: 2020, MAF: 600, SetValue: 1150, HasSetV: true,
			PedalOut: 100, HasPedal: true, PWMPct: 2.0, HasPWM: true, PressBar: 1.10 + 0.10*float64(i), HasPress: true,
			TEngine: 85, HasTEng: true, LimComp: limComp, HasLimC: true, ActiveAirDem: 10, HasActiveAirDem: true,
		})
		tSec += 0.1
	}

	// Clean steady WOT base-boost rows across each RPM breakpoint (starting at t=0.7s).
	tSec = 0.7
	rpms := []float64{2020, 2400, 2780, 3160, 3920, 4300, 4680, 5060, 5440}
	for _, rpm := range rpms {
		rawMAF := trueStd[rpm] * (limComp / 1000.0)
		for k := 0; k < 6; k++ {
			samples = append(samples, BaseBoostSample{
				TimeSec: tSec, FileID: 1, RPM: rpm, MAF: rawMAF, SetValue: 1180, HasSetV: true,
				PedalOut: 100, HasPedal: true, PWMPct: 2.0, HasPWM: true, PressBar: 1.50, HasPress: true,
				TEngine: 88, HasTEng: true, LimComp: limComp, HasLimC: true,
				ActiveAirDem: 10, HasActiveAirDem: true, IgnOff: 0, HasIgn: true,
				STPPart: 1, HasSTPPart: true, STIPart: 1, HasSTIPart: true,
			})
			tSec += 0.05
		}
	}

	// Inject bad samples that MUST be rejected:
	// (a) High PWM (45% BPC active)
	samples = append(samples, BaseBoostSample{
		TimeSec: tSec, FileID: 1, RPM: 3160, MAF: 1200, SetValue: 1250, HasSetV: true,
		PedalOut: 100, HasPedal: true, PWMPct: 45.0, HasPWM: true, PressBar: 2.1, HasPress: true,
		TEngine: 88, HasTEng: true, LimComp: limComp, HasLimC: true,
	})
	tSec += 0.05
	// (b) Throttle-limited (SetValue == MAF, zero headroom)
	samples = append(samples, BaseBoostSample{
		TimeSec: tSec, FileID: 1, RPM: 3160, MAF: 650, SetValue: 655, HasSetV: true,
		PedalOut: 100, HasPedal: true, PWMPct: 2.0, HasPWM: true, PressBar: 1.5, HasPress: true,
		TEngine: 88, HasTEng: true, LimComp: limComp, HasLimC: true,
	})
	tSec += 0.05
	// (c) TCM gear shift limiter (ST_ActiveAirDem = 21)
	samples = append(samples, BaseBoostSample{
		TimeSec: tSec, FileID: 1, RPM: 3160, MAF: 500, SetValue: 1180, HasSetV: true,
		PedalOut: 100, HasPedal: true, PWMPct: 2.0, HasPWM: true, PressBar: 1.5, HasPress: true,
		TEngine: 88, HasTEng: true, LimComp: limComp, HasLimC: true, ActiveAirDem: 21, HasActiveAirDem: true,
	})
	tSec += 0.05
	// (d) Knock retard (-3.0°)
	samples = append(samples, BaseBoostSample{
		TimeSec: tSec, FileID: 1, RPM: 3160, MAF: 500, SetValue: 1180, HasSetV: true,
		PedalOut: 100, HasPedal: true, PWMPct: 2.0, HasPWM: true, PressBar: 1.5, HasPress: true,
		TEngine: 88, HasTEng: true, LimComp: limComp, HasLimC: true, IgnOff: -3.0, HasIgn: true,
	})
	tSec += 0.05
	// (e) Idle RPM (850 RPM) must NOT overwrite idle I_LimTab=700!
	samples = append(samples, BaseBoostSample{
		TimeSec: tSec, FileID: 1, RPM: 850, MAF: 500, SetValue: 1180, HasSetV: true,
		PedalOut: 100, HasPedal: true, PWMPct: 2.0, HasPWM: true, PressBar: 1.5, HasPress: true,
		TEngine: 88, HasTEng: true, LimComp: limComp, HasLimC: true,
	})

	cfg := DefaultBaseBoostConfig()
	cfg.PLimOffsetMgC = -10 // P wakes 10 mg/c ahead of I
	cfg.ILimOffsetMgC = 0
	res := ComputeBaseBoostCalibration(md, samples, cfg, GearGateConfig{})

	if res.Rejections.HighPWM != 1 || res.Rejections.ThrottleLimited != 1 || res.Rejections.LimiterRejected != 1 || res.Rejections.KnockRejected != 1 {
		t.Errorf("unexpected rejection counts: %+v", res.Rejections)
	}
	if !res.ReadyToAutoFinish() {
		t.Errorf("expected ReadyToAutoFinish() == true (covered %d/%d)", res.TargetBinsCovered, res.TargetBinsTotal)
	}
	if res.InterpolatedBins != 1 {
		t.Errorf("InterpolatedBins = %d, want 1 (3540 RPM)", res.InterpolatedBins)
	}

	// Verify low-RPM idle I_LimTab values (450, 650, 850, 1260 RPM) are untouched!
	wantIdleI := []float64{1400, 1300, 700, 785}
	for k, want := range wantIdleI {
		if res.ProposedILimTab[k] != want {
			t.Errorf("idle I_LimTab[%d] (%.0f RPM) = %.0f, want preserved %.0f", k, md.NEngSP[k], res.ProposedILimTab[k], want)
		}
	}

	// Verify normalized values match trueStd within 1 mg/c, and P = I - 10.
	for k, rpm := range md.NEngSP {
		if want, ok := trueStd[rpm]; ok {
			if math.Abs(res.ProposedILimTab[k]-want) > 1.0 {
				t.Errorf("I_LimTab[%.0f] = %.0f, want %.0f (LimComp=1130 normalized)", rpm, res.ProposedILimTab[k], want)
			}
			if math.Abs(res.ProposedPLimTab[k]-(want-10)) > 1.0 {
				t.Errorf("P_LimTab[%.0f] = %.0f, want %.0f", rpm, res.ProposedPLimTab[k], want-10)
			}
		}
		if rpm == 3540 {
			// Linear interpolation between 3160 (830) and 3920 (820) = 825
			if math.Abs(res.ProposedILimTab[k]-825) > 1.0 {
				t.Errorf("interpolated I_LimTab[3540] = %.0f, want 825", res.ProposedILimTab[k])
			}
		}
	}

	// Verify BuildBaseBoostPatch creates a valid tuningpack.TuningPatch with both tables.
	patch, err := BuildBaseBoostPatch(fw, "test.bin", []byte("dummybin"), res)
	if err != nil {
		t.Fatalf("BuildBaseBoostPatch: %v", err)
	}
	if len(patch.Changes) != 2 || patch.Changes[0].Symbol != "BoostCal.P_LimTab" || patch.Changes[1].Symbol != "BoostCal.I_LimTab" {
		t.Fatalf("unexpected patch changes: %+v", patch.Changes)
	}
	parsedP, err := tuningpack.ParseTxloggerString(patch.Changes[0].TxloggerString, 16, 1)
	if err != nil || len(parsedP) != 16 || math.Abs(parsedP[8]-820) > 1 { // idx 8 = 3160 -> 830-10=820
		t.Errorf("patch P_LimTab txlogger string round-trip mismatch: err=%v, idx8=%v", err, parsedP)
	}
}

// TestComputeBaseBoostReconstructsLimCompWhenAbsent verifies fallback
// AirCompCal.AirLimTab(IAT) reconstruction when AirComp.LimComp is not logged.
func TestComputeBaseBoostReconstructsLimCompWhenAbsent(t *testing.T) {
	fw := makeBaseBoostMockFW()
	md, _ := LoadBaseBoostMapData(fw)

	// At IAT = 20°C, AirLimTab = 1090 (1.09x). True std base boost = 800 -> raw MAF = 872.
	var samples []BaseBoostSample
	for i := 0; i < 12; i++ {
		samples = append(samples, BaseBoostSample{
			TimeSec: float64(i) * 0.1, FileID: 1, RPM: 3160, MAF: 872,
			SetValue: 1150, HasSetV: true, PedalOut: 100, HasPedal: true,
			PWMPct: 2.0, HasPWM: true, PressBar: 1.5, HasPress: true,
			TEngine: 85, HasTEng: true, TAirInl: 20, HasTAir: true, HasLimC: false,
		})
	}
	res := ComputeBaseBoostCalibration(md, samples, DefaultBaseBoostConfig(), GearGateConfig{})
	if res.UsedReconLimComp == 0 || res.UsedDirectLimComp != 0 {
		t.Fatalf("expected reconstructed LimComp usage, got direct=%d recon=%d", res.UsedDirectLimComp, res.UsedReconLimComp)
	}
	// idx 8 = 3160 RPM -> 872 / 1.09 = 800 mg/c normalized; default -20 mg/c overlap -> 780 mg/c
	if math.Abs(res.Bins[8].NormBaseMgC-800) > 1.0 {
		t.Errorf("reconstructed NormBase[3160] = %.0f, want 800", res.Bins[8].NormBaseMgC)
	}
	if math.Abs(res.ProposedPLimTab[8]-780) > 1.0 || math.Abs(res.ProposedILimTab[8]-780) > 1.0 {
		t.Errorf("default -20 overlap P/I_LimTab[3160] = %.0f/%.0f, want 780/780", res.ProposedPLimTab[8], res.ProposedILimTab[8])
	}
	// Verify offset remains user-adjustable (e.g. 0 mg/c -> 800 mg/c)
	zeroCfg := DefaultBaseBoostConfig()
	zeroCfg.PLimOffsetMgC = 0
	zeroCfg.ILimOffsetMgC = 0
	resZero := ComputeBaseBoostCalibration(md, samples, zeroCfg, GearGateConfig{})
	if math.Abs(resZero.ProposedILimTab[8]-800) > 1.0 {
		t.Errorf("0-offset I_LimTab[3160] = %.0f, want 800", resZero.ProposedILimTab[8])
	}
}

// TestBaseBoostAllowsUnthrottledAirDem61AndRejectsThrottled verifies that
// ECMStat.ST_ActiveAirDem == 61 (gear torque limit, e.g. 2nd gear high RPM)
// is accepted during base-boost calibration ONLY when Boost.SetValue still has
// >= 30 mg/c headroom above MAF and In.p_AirBefThrottle - ActualIn.p_AirInlet
// proves the throttle plate is wide open (<= 0.05 bar).
func TestBaseBoostAllowsUnthrottledAirDem61AndRejectsThrottled(t *testing.T) {
	fw := makeBaseBoostMockFW()
	md, _ := LoadBaseBoostMapData(fw)
	gate := DefaultGearGateConfig()

	var samples []BaseBoostSample
	tSec := 0.0
	// Spool-in rows (0.0..0.6s)
	for i := 0; i < 6; i++ {
		samples = append(samples, BaseBoostSample{
			TimeSec: tSec, FileID: 1, RPM: 4300, MAF: 780, SetValue: 965, HasSetV: true,
			PedalOut: 100, HasPedal: true, PWMPct: 2.0, HasPWM: true,
			PressBar: 1.43, HasPress: true, PBefThrottle: 1.45, HasPBefThrottle: true,
			TEngine: 95, HasTEng: true, LimComp: 968, HasLimC: true,
			GearCode: 6, HasGear: true, ActiveAirDem: 61, HasActiveAirDem: true,
		})
		tSec += 0.1
	}
	// 6 clean unthrottled Gear 6 rows with AirDem=61 (pBef-pIn = 0.022 bar, headroom = 185 mg/c)
	for i := 0; i < 6; i++ {
		samples = append(samples, BaseBoostSample{
			TimeSec: tSec, FileID: 1, RPM: 4300, MAF: 782, SetValue: 967, HasSetV: true,
			PedalOut: 100, HasPedal: true, PWMPct: 2.0, HasPWM: true,
			PressBar: 1.434, HasPress: true, PBefThrottle: 1.456, HasPBefThrottle: true,
			TEngine: 97, HasTEng: true, LimComp: 968, HasLimC: true,
			GearCode: 6, HasGear: true, ActiveAirDem: 61, HasActiveAirDem: true,
		})
		tSec += 0.05
	}
	// 1 throttled AirDem=61 row (pBef - pIn = 0.18 bar > 0.05 -> must reject!)
	samples = append(samples, BaseBoostSample{
		TimeSec: tSec, FileID: 1, RPM: 4300, MAF: 600, SetValue: 950, HasSetV: true,
		PedalOut: 100, HasPedal: true, PWMPct: 2.0, HasPWM: true,
		PressBar: 1.30, HasPress: true, PBefThrottle: 1.48, HasPBefThrottle: true,
		TEngine: 97, HasTEng: true, LimComp: 968, HasLimC: true,
		GearCode: 6, HasGear: true, ActiveAirDem: 61, HasActiveAirDem: true,
	})
	tSec += 0.05
	// 1 tight-headroom AirDem=61 row (SetValue - MAF = 20 < 30 -> must reject!)
	samples = append(samples, BaseBoostSample{
		TimeSec: tSec, FileID: 1, RPM: 4300, MAF: 780, SetValue: 800, HasSetV: true,
		PedalOut: 100, HasPedal: true, PWMPct: 2.0, HasPWM: true,
		PressBar: 1.43, HasPress: true, PBefThrottle: 1.45, HasPBefThrottle: true,
		TEngine: 97, HasTEng: true, LimComp: 968, HasLimC: true,
		GearCode: 6, HasGear: true, ActiveAirDem: 61, HasActiveAirDem: true,
	})

	res := ComputeBaseBoostCalibration(md, samples, DefaultBaseBoostConfig(), gate)
	// idx 11 = 4300 RPM: 782 / 0.968 = 807.85 mg/c; with -20 default offset = 788 mg/c
	if res.Bins[11].Hits != 6 {
		t.Fatalf("4300 RPM hits = %d, want 6 (rejections=%+v)", res.Bins[11].Hits, res.Rejections)
	}
	if res.Rejections.LimiterRejected != 2 {
		t.Errorf("LimiterRejected = %d, want 2 (1 throttled + 1 low-headroom AirDem=61)", res.Rejections.LimiterRejected)
	}
	if math.Abs(res.Bins[11].NormBaseMgC-807.85) > 1.0 {
		t.Errorf("4300 RPM NormBase = %.2f, want ~807.85", res.Bins[11].NormBaseMgC)
	}
	if math.Abs(res.ProposedPLimTab[11]-788) > 1.0 {
		t.Errorf("4300 RPM ProposedPLim = %.0f, want 788 (808 - 20)", res.ProposedPLimTab[11])
	}
}

// TestBaseBoostLockPreservesOriginalEnableBoostAdapZero verifies that when the
// loaded binary has BoostCal.EnableBoostAdap = 0, Restore() restores 0 (not 1)
// and RestoredStatusSummary() reports EnableBoostAdap=0 accurately.
func TestBaseBoostLockPreservesOriginalEnableBoostAdapZero(t *testing.T) {
	fw := makeBaseBoostMockFW()
	adapSym := fw.GetByName("BoostCal.EnableBoostAdap")
	_ = adapSym.SetData(adapSym.EncodeFloat64s([]float64{0}))

	rw := newRecordingRAMWriter()
	sess := NewSession("fixed.bin", []byte("fixed"), fw, rw, nil)
	sess.sleepFn = func(time.Duration) {}

	lock := NewBaseBoostLock(sess)
	if err := lock.Engage(); err != nil {
		t.Fatalf("Engage failed: %v", err)
	}
	if err := lock.Restore(); err != nil {
		t.Fatalf("Restore failed: %v", err)
	}
	if got := rw.ram[0x00F06300]; !bytes.Equal(got, []byte{0x00, 0x00}) {
		t.Errorf("restored SRAM BoostCal.EnableBoostAdap = %x, want 0000", got)
	}
	summary := lock.RestoredStatusSummary()
	if !strings.Contains(summary, "BoostCal.ST_Enable=1 verified") || !strings.Contains(summary, "BoostCal.EnableBoostAdap=0 restored") {
		t.Errorf("unexpected RestoredStatusSummary: %q", summary)
	}
}

// TestBaseBoostAutoControllerAccumulatesPulls verifies the hands-free pull
// state machine arms on >= MinPullDuration WOT, settles after lift-off, and
// accumulates samples across multiple pulls without prematurely resetting.
func TestBaseBoostAutoControllerAccumulatesPulls(t *testing.T) {
	cfg := DefaultBaseBoostConfig()
	cfg.MinPullDuration = 500 * time.Millisecond
	cfg.PostPullSettle = 1 * time.Second

	ac := NewBaseBoostAutoController(cfg)
	gen := ac.Start(cfg)
	t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	var ev *BaseBoostAutoEvent
	// Pull 1: WOT for 1.0s then lift for 1.2s
	for ms := 0; ms <= 2200; ms += 100 {
		pedal := 100.0
		if ms > 1000 {
			pedal = 5.0
		}
		got := ac.OnSample(BaseBoostSample{RPM: 3160, MAF: 830, PedalOut: pedal, HasPedal: true}, t0.Add(time.Duration(ms)*time.Millisecond))
		if got != nil {
			ev = got
		}
	}
	if ev == nil || ev.Generation != gen || ev.PullNumber != 1 || len(ev.Samples) == 0 {
		t.Fatalf("Pull 1 did not trigger event as expected: %+v", ev)
	}
	nPull1 := len(ev.Samples)

	// Simulate insufficient coverage -> resume waiting and perform Pull 2
	ac.ResumeWaiting(gen)
	if ac.Phase() != BaseBoostWaitingPull {
		t.Fatalf("expected WAITING_PULL after ResumeWaiting, got %s", ac.Phase())
	}
	ev = nil
	for ms := 3000; ms <= 5200; ms += 100 {
		pedal := 100.0
		if ms > 4000 {
			pedal = 5.0
		}
		got := ac.OnSample(BaseBoostSample{RPM: 4680, MAF: 790, PedalOut: pedal, HasPedal: true}, t0.Add(time.Duration(ms)*time.Millisecond))
		if got != nil {
			ev = got
		}
	}
	if ev == nil || ev.PullNumber != 2 || len(ev.Samples) <= nPull1 {
		t.Fatalf("Pull 2 did not accumulate on top of Pull 1: pull1=%d, ev=%+v", nPull1, ev)
	}

	ac.MarkComplete(gen)
	if ac.Phase() != BaseBoostComplete || ac.Active() {
		t.Fatalf("expected COMPLETE/inactive after MarkComplete, got phase=%s active=%v", ac.Phase(), ac.Active())
	}
}

// TestLoadBaseBoostSamplesFromCSV verifies offline CSV loading reads
// AirComp.LimComp, ST_PPartEnable, ST_IPartEnable, PWM, and SetValue cleanly.
func TestLoadBaseBoostSamplesFromCSV(t *testing.T) {
	csvData := strings.Join([]string{
		"Timestamp,ActualIn.n_Engine,MAF.m_AirInlet,Boost.SetValue,Out.X_AccPedal,Out.PWM_BoostCntrl,ActualIn.p_AirInlet,In.p_AirBefThrottle,ActualIn.T_Engine,AirComp.LimComp,BoostProt.ST_PPartEnable,BoostProt.ST_IPartEnable",
		`"2026-12-23 12:00:00,000",3160,880,1180,100,2.0,1.50,1.52,88,1100,1,1`,
		`"2026-12-23 12:00:00,100",3160,880,1180,100,2.0,1.50,1.52,88,1100,1,1`,
	}, "\n")
	rows, err := LoadBaseBoostSamplesFromReader("test.csv", strings.NewReader(csvData), 1)
	if err != nil {
		t.Fatalf("LoadBaseBoostSamplesFromReader: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if !rows[0].HasLimC || rows[0].LimComp != 1100 || !rows[0].HasSTPPart || rows[0].STPPart != 1 || !rows[0].HasSTIPart || rows[0].STIPart != 1 || !rows[0].HasPBefThrottle || rows[0].PBefThrottle != 1.52 {
		t.Errorf("parsed row[0] missing expected fields: %+v", rows[0])
	}
}

// loggerLoopRAMWriter simulates T7Client's single-goroutine logger loop:
// every frame calls onFrame() (which invokes lock.IsEngaged(), matching
// BaseBoostWidget's ebus TOPIC_FRAME handler) BEFORE servicing SetRAM/GetRAM
// requests from 1-slot buffered channels. Holding a mutex shared with
// IsEngaged() across SetRAM/GetRAM immediately deadlocks this harness.
type loggerLoopRAMWriter struct {
	writeCh chan struct {
		addr uint32
		data []byte
		done chan error
	}
	readCh chan struct {
		addr   uint32
		length uint32
		done   chan struct {
			data []byte
			err  error
		}
	}
	stopCh chan struct{}
	ram    map[uint32][]byte
}

func newLoggerLoopRAMWriter(onFrame func()) *loggerLoopRAMWriter {
	w := &loggerLoopRAMWriter{
		writeCh: make(chan struct {
			addr uint32
			data []byte
			done chan error
		}, 1),
		readCh: make(chan struct {
			addr   uint32
			length uint32
			done   chan struct {
				data []byte
				err  error
			}
		}, 1),
		stopCh: make(chan struct{}),
		ram:    make(map[uint32][]byte),
	}
	go func() {
		for {
			// Run the synchronous TOPIC_FRAME callback on the logger goroutine
			// before draining SRAM read/write requests (exact T7Client pattern).
			if onFrame != nil {
				onFrame()
			}
			select {
			case <-w.stopCh:
				return
			case req := <-w.writeCh:
				buf := make([]byte, len(req.data))
				copy(buf, req.data)
				w.ram[req.addr] = buf
				req.done <- nil
			case req := <-w.readCh:
				buf := make([]byte, req.length)
				if cur, ok := w.ram[req.addr]; ok {
					copy(buf, cur)
				}
				req.done <- struct {
					data []byte
					err  error
				}{data: buf}
			default:
				time.Sleep(1 * time.Millisecond)
			}
		}
	}()
	return w
}

func (w *loggerLoopRAMWriter) Close() { close(w.stopCh) }

func (w *loggerLoopRAMWriter) SetRAM(addr uint32, data []byte) error {
	done := make(chan error, 1)
	select {
	case w.writeCh <- struct {
		addr uint32
		data []byte
		done chan error
	}{addr: addr, data: data, done: done}:
	default:
		return fmt.Errorf("busy")
	}
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		return fmt.Errorf("RAM read timeout")
	}
}

func (w *loggerLoopRAMWriter) GetRAM(addr uint32, length uint32) ([]byte, error) {
	done := make(chan struct {
		data []byte
		err  error
	}, 1)
	select {
	case w.readCh <- struct {
		addr   uint32
		length uint32
		done   chan struct {
			data []byte
			err  error
		}
	}{addr: addr, length: length, done: done}:
	default:
		return nil, fmt.Errorf("busy")
	}
	select {
	case r := <-done:
		return r.data, r.err
	case <-time.After(2 * time.Second):
		return nil, fmt.Errorf("RAM read timeout")
	}
}

func TestBaseBoostLockDoesNotDeadlockWithLiveFrameCallback(t *testing.T) {
	fw := makeBaseBoostMockFW()
	sess := NewSession("test.bin", make([]byte, 16), fw, nil, func(string) {})
	sess.sleepFn = func(time.Duration) {}
	lock := NewBaseBoostLock(sess)

	writer := newLoggerLoopRAMWriter(func() {
		_ = lock.IsEngaged()
	})
	defer writer.Close()
	sess.SetWriter(writer)

	// Engage, ReassertBasePWM, and Restore must all complete quickly with zero
	// deadlock, "busy", or "RAM read timeout" errors while the logger goroutine
	// continuously polls lock.IsEngaged().
	if err := lock.Engage(); err != nil {
		t.Fatalf("Engage deadlocked or failed: %v", err)
	}
	if !lock.IsEngaged() {
		t.Fatal("expected lock.IsEngaged() == true")
	}
	if err := lock.ReassertBasePWM(); err != nil {
		t.Fatalf("ReassertBasePWM failed: %v", err)
	}
	if err := lock.Restore(); err != nil {
		t.Fatalf("Restore deadlocked or failed: %v", err)
	}
	if lock.IsEngaged() {
		t.Fatal("expected lock.IsEngaged() == false after Restore")
	}
}

// Ensure symbol import is exercised by mock firmware helpers.
var _ *symbol.Symbol
