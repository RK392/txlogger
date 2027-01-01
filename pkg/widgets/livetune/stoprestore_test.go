package livetune

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/roffe/txlogger/pkg/widgets/internal/uitest"
	"github.com/roffe/txlogger/pkg/widgets/matrixbuilder"
)

// fakeECU is SRAM that can fail writes to chosen addresses and hold one write
// open, so a test can act while it is in flight.
type fakeECU struct {
	mu      sync.Mutex
	ram     map[uint32][]byte
	writes  int
	fail    map[uint32]bool
	holdAt  uint32
	holding chan struct{} // closed when the write to holdAt has arrived
	release chan struct{}
}

func newFakeECU() *fakeECU {
	return &fakeECU{ram: map[uint32][]byte{}, fail: map[uint32]bool{}}
}

// hold makes the next write to addr block until release is closed.
func (e *fakeECU) hold(addr uint32) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.holdAt, e.holding, e.release = addr, make(chan struct{}), make(chan struct{})
}

func (e *fakeECU) setFail(addr uint32, fail bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.fail[addr] = fail
}

func (e *fakeECU) SetRAM(addr uint32, data []byte) error {
	e.mu.Lock()
	e.writes++
	if e.holdAt == addr {
		e.holdAt = 0
		holding, release := e.holding, e.release
		e.mu.Unlock()
		close(holding)
		<-release
		e.mu.Lock()
	}
	defer e.mu.Unlock()
	if e.fail[addr] {
		return errors.New("simulated NACK")
	}
	e.ram[addr] = bytes.Clone(data)
	return nil
}

func (e *fakeECU) GetRAM(addr, _ uint32) ([]byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if b, ok := e.ram[addr]; ok {
		return bytes.Clone(b), nil
	}
	return nil, errors.New("never written")
}

func (e *fakeECU) at(addr uint32) []byte {
	e.mu.Lock()
	defer e.mu.Unlock()
	return bytes.Clone(e.ram[addr])
}

func (e *fakeECU) writeCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.writes
}

const (
	addrMaxAirAu  = 0x00F00500
	addrMaxAirMan = 0x00F00700
	addrFuelMap   = 0x00F00220
	addrSTEnable  = 0x00F0629A
	addrBoostAdap = 0x00F06300
)

// startUI installs the UI loop and silences the sound and voice hooks.
func startUI(t *testing.T) (onUI func(func())) {
	t.Helper()
	start, stop, speak := playAutoTuneStartSound, playAutoTuneStopSound, speakAutoTuneAnnouncement
	playAutoTuneStartSound, playAutoTuneStopSound, speakAutoTuneAnnouncement = nil, nil, nil
	t.Cleanup(func() {
		playAutoTuneStartSound, playAutoTuneStopSound, speakAutoTuneAnnouncement = start, stop, speak
	})
	return uitest.Start(t)
}

func testSession(fw *fakeLiveFW, w RAMWriter) *Session {
	s := NewSession("stock.bin", []byte{1}, fw, w, nil)
	s.sleepFn = func(time.Duration) {}
	return s
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// assertMaxAirOriginal checks both tables; one that was never written is original.
func assertMaxAirOriginal(t *testing.T, ecu *fakeECU, fw *fakeLiveFW) {
	t.Helper()
	for name, addr := range map[string]uint32{MaxAirmassAuSymbol: addrMaxAirAu, MaxAirmassSymbol: addrMaxAirMan} {
		if got := ecu.at(addr); got != nil && !bytes.Equal(got, fw.GetByName(name).Bytes()) {
			t.Errorf("%s in the ECU is not the original table", name)
		}
	}
}

// fuelPull is a clean lockup pull that proposes a fuel change and an advance.
func fuelPull() []PullSample {
	var out []PullSample
	for i := range 40 {
		out = append(out, PullSample{
			TimeSec: float64(i) * 0.05, RPM: 2000, MAF: 900, MAFBoost: 900, BoostSetValue: 900, PedalOut: 100,
			LambdaInt: 1, LambdaExternal: 0.95, TEngine: 90, TAirInlet: 20, GearCode: 11, HasGear: true,
			ActiveAirDem: 20, HasActiveAirDem: true,
		})
	}
	return out
}

// However Auto-Tune is stopped, and whichever write is in flight at that
// moment, the original MaxAirmass tables are what the ECU ends up with.
func TestStoppingAutoTuneMidWriteRestoresMaxAirmass(t *testing.T) {
	stops := map[string]func(*Widget){
		"Esc":         func(w *Widget) { w.dispatchKey(KeyEscape) },
		"Stop button": (*Widget).toggleAutoTune,
		"Revert":      func(w *Widget) { tapButton(w, "Revert All to Flash") },
		"close":       (*Widget).Close,
		"app close":   func(w *Widget) { _ = w.RestoreECU() },
	}
	for name, stop := range stops {
		for at, addr := range map[string]uint32{"first clamp": addrMaxAirAu, "fuel upload": addrFuelMap, "next clamp": addrMaxAirMan} {
			t.Run(name+" during "+at, func(t *testing.T) {
				onUI := startUI(t)
				fw, ecu := newFakeOpenT7FW(), newFakeECU()
				var w *Widget
				onUI(func() {
					w = NewWidget(WidgetConfig{Session: testSession(fw, ecu), Settings: matrixbuilder.DefaultTuningSettings()})
					w.colsEntry.SetText("900, 1000")
				})
				done := make(chan struct{})
				if at == "first clamp" {
					ecu.hold(addr)
					onUI(w.startAutoTune)
					close(done)
				} else {
					onUI(w.startAutoTune)
					waitFor(t, "Auto-Tune to arm", func() bool {
						w.mu.Lock()
						defer w.mu.Unlock()
						return w.autoTuner.Phase() == AutoWaitingPull
					})
					w.mu.Lock()
					w.autoTuner.phase = AutoUploading
					trig := &AutoTuneTrigger{Generation: w.autoTuner.Generation(), TargetMgC: 900, Cycle: 1, Samples: fuelPull()}
					w.mu.Unlock()
					ecu.hold(addr)
					go func() { defer close(done); w.handleAutoTrigger(trig) }()
				}
				select {
				case <-ecu.holding:
				case <-time.After(5 * time.Second):
					t.Fatal("the write never started")
				}

				// Let the write finish only once the stop is waiting for it.
				go func() {
					for w.autoActive() || !w.session.IsDisarmed() {
						time.Sleep(time.Millisecond)
					}
					close(ecu.release)
				}()
				onUI(func() { stop(w) })
				<-done
				assertMaxAirOriginal(t, ecu, fw)
				if w.NeedsRestore() {
					t.Error("clamp still marked as active")
				}
				if name == "Esc" && !w.session.IsDisarmed() {
					t.Error("writes were re-armed after Esc")
				}
				settled := ecu.writeCount()
				time.Sleep(20 * time.Millisecond)
				if n := ecu.writeCount(); n != settled {
					t.Errorf("%d more write(s) after the stop", n-settled)
				}
				if name != "close" {
					onUI(w.Close)
				}
			})
		}
	}
}

func (w *Widget) autoActive() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.autoTuner.Active()
}

func tapButton(w *Widget, label string) {
	for _, o := range test.LaidOutObjects(w.content) {
		if b, ok := o.(*widget.Button); ok && b.Text == label {
			b.OnTapped()
			return
		}
	}
	panic("no button " + label)
}

// An upload that fails stops Auto-Tune and takes the clamp off again.
func TestFailedAutoUploadRestoresMaxAirmass(t *testing.T) {
	onUI := startUI(t)
	fw, ecu := newFakeOpenT7FW(), newFakeECU()
	ecu.setFail(addrFuelMap, true)
	var w *Widget
	onUI(func() {
		w = NewWidget(WidgetConfig{Session: testSession(fw, ecu), Settings: matrixbuilder.DefaultTuningSettings()})
		w.colsEntry.SetText("900, 1000")
		w.startAutoTune()
	})
	waitFor(t, "Auto-Tune to arm", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.autoTuner.Phase() == AutoWaitingPull
	})
	w.mu.Lock()
	w.autoTuner.phase = AutoUploading
	trig := &AutoTuneTrigger{Generation: w.autoTuner.Generation(), TargetMgC: 900, Cycle: 1, Samples: fuelPull()}
	w.mu.Unlock()
	w.handleAutoTrigger(trig)
	if w.fuelProposal.UpdatedCells == 0 {
		t.Fatalf("the pull proposed no fuel change: %+v", w.fuelProposal)
	}
	if w.autoActive() || w.NeedsRestore() {
		t.Errorf("active = %v, clamped = %v; want both false", w.autoActive(), w.NeedsRestore())
	}
	assertMaxAirOriginal(t, ecu, fw)
	onUI(w.Close)
}

// The shadow binary gets tuned tables but never the clamp, so a .bin saved at
// any moment is safe to flash.
func TestShadowNeverHoldsClamp(t *testing.T) {
	fw, ecu := newFakeOpenT7FW(), newFakeECU()
	s := testSession(fw, ecu)
	before := slices.Clone(fw.GetByName(MaxAirmassAuSymbol).Float64s())
	c := NewMaxAirClamp(s)
	if err := c.ClampMaxAirmass(660); err != nil {
		t.Fatal(err)
	}
	if err := s.UploadFloat64sWithBounds("BFuelCal.Map", []float64{1.02, 1, 1, 1}); err != nil {
		t.Fatal(err)
	}
	if got := fw.GetByName(MaxAirmassAuSymbol).Float64s(); !slices.Equal(got, before) {
		t.Error("the clamp reached the shadow binary")
	}
	if got := fw.GetByName("BFuelCal.Map").Float64s()[0]; got != 1.02 {
		t.Errorf("tuned fuel cell = %v, want 1.02", got)
	}
	if got := s.ModifiedSymbols(); !slices.Equal(got, []string{"BFuelCal.Map"}) {
		t.Errorf("modified symbols = %v", got)
	}
}

// A clamp that fails halfway is still undone, and a restore that fails keeps
// the table marked so the next one retries it.
func TestHalfFailedClampIsRestored(t *testing.T) {
	fw, ecu := newFakeOpenT7FW(), newFakeECU()
	c := NewMaxAirClamp(testSession(fw, ecu))
	ecu.setFail(addrMaxAirMan, true)
	if err := c.ClampMaxAirmass(660); err == nil {
		t.Fatal("want an error from the second table")
	}
	if !c.IsModified() {
		t.Fatal("a half-applied clamp must count as modified")
	}
	if err := c.RestoreOriginalMaxAirmass(); err == nil || !c.IsModified() {
		t.Fatalf("restore with a failing table: err = %v, modified = %v; want an error and true", err, c.IsModified())
	}
	if !bytes.Equal(ecu.at(addrMaxAirAu), fw.GetByName(MaxAirmassAuSymbol).Bytes()) {
		t.Error("the other table was not restored")
	}
	ecu.setFail(addrMaxAirMan, false)
	if err := c.RestoreOriginalMaxAirmass(); err != nil || c.IsModified() {
		t.Fatalf("retry: err = %v, modified = %v", err, c.IsModified())
	}
	assertMaxAirOriginal(t, ecu, fw)
}

// blockedECU refuses writes up front, like a .bin that does not match the ECU.
type blockedECU struct{ *fakeECU }

func (blockedECU) WriteBlocked() error { return errors.New("wrong .bin") }

// A write refused before it was sent leaves nothing to undo.
func TestRefusedWritesNeedNoRestore(t *testing.T) {
	ecu := newFakeECU()
	for name, writer := range map[string]RAMWriter{"disconnected": nil, "blocked": blockedECU{ecu}} {
		c := NewMaxAirClamp(testSession(newFakeOpenT7FW(), writer))
		if err := c.ClampMaxAirmass(660); err == nil || c.IsModified() {
			t.Errorf("%s clamp: err = %v, modified = %v", name, err, c.IsModified())
		}
		l := NewBaseBoostLock(testSession(makeBaseBoostMockFW(), writer))
		if err := l.Engage(); err == nil || l.NeedsRestore() {
			t.Errorf("%s lock: err = %v, needs restore = %v", name, err, l.NeedsRestore())
		}
	}
	if n := ecu.writeCount(); n != 0 {
		t.Errorf("%d write(s) reached a blocked ECU", n)
	}
}

// Disarming abandons the retries of a failing upload, but not of a restore.
func TestDisarmStopsRetries(t *testing.T) {
	for _, restore := range []bool{false, true} {
		ecu := newFakeECU()
		ecu.setFail(addrFuelMap, true)
		fw := newFakeOpenT7FW()
		s := testSession(fw, ecu)
		s.sleepFn = func(time.Duration) { s.Disarm() }
		payload := fw.GetByName("BFuelCal.Map").Bytes()
		if err := s.WriteRuntimeSRAMWithRetry("BFuelCal.Map", payload, 2, []int{1}, restore); err == nil {
			t.Fatal("want an error")
		}
		if want := map[bool]int{false: 1, true: 3}[restore]; ecu.writeCount() != want {
			t.Errorf("restore=%v: %d attempts, want %d", restore, ecu.writeCount(), want)
		}
	}
}

func assertNormalBoost(t *testing.T, ecu *fakeECU, fw *fakeLiveFW) {
	t.Helper()
	for name, addr := range map[string]uint32{"BoostCal.ST_Enable": addrSTEnable, "BoostCal.EnableBoostAdap": addrBoostAdap} {
		if got, want := ecu.at(addr), fw.GetByName(name).Bytes(); !bytes.Equal(got, want) {
			t.Errorf("%s in the ECU = %x, want %x", name, got, want)
		}
	}
}

// Stopping while the base-boost lock is still engaging must not leave it on.
func TestStoppingBaseBoostWhileEngaging(t *testing.T) {
	stops := map[string]func(*BaseBoostWidget){
		"Esc":       func(w *BaseBoostWidget) { w.TypedKey(&fyne.KeyEvent{Name: fyne.KeyEscape}) },
		"close":     (*BaseBoostWidget).Close,
		"app close": func(w *BaseBoostWidget) { go func() { _ = w.RestoreECU() }() },
	}
	starts := map[string]func(*BaseBoostWidget){"auto": (*BaseBoostWidget).startAuto, "manual": (*BaseBoostWidget).toggleManualLock}
	for stopName, stop := range stops {
		for startName, start := range starts {
			for at, addr := range map[string]uint32{"first write": addrBoostAdap, "last write": 0x00F0BA34} {
				t.Run(stopName+" "+startName+" "+at, func(t *testing.T) {
					onUI := startUI(t)
					fw, ecu := makeBaseBoostMockFW(), newFakeECU()
					var w *BaseBoostWidget
					onUI(func() {
						var err error
						if w, err = NewBaseBoostWidget(BaseBoostWidgetConfig{Session: testSession(fw, ecu)}); err != nil {
							t.Error(err)
						}
					})
					ecu.hold(addr)
					onUI(func() { start(w) })
					<-ecu.holding
					onUI(func() { stop(w) })
					waitFor(t, "the stop", w.session.IsDisarmed)
					close(ecu.release)
					waitFor(t, "the restore", func() bool { return !w.NeedsRestore() && !w.ioBusy.Load() })
					assertNormalBoost(t, ecu, fw)
					w.mu.Lock()
					active := w.auto.Active()
					w.mu.Unlock()
					if active || w.lock.IsEngaged() {
						t.Errorf("active = %v, engaged = %v after the stop", active, w.lock.IsEngaged())
					}
					if stopName != "close" {
						onUI(w.Close)
					}
				})
			}
		}
	}
}

// If logging has stopped by the time the window closes, the operator is told,
// and choosing Yes retries until the ECU is restored.
func TestCloseWithoutConnectionPromptsAndRetries(t *testing.T) {
	type closer interface {
		NeedsRestore() bool
		Close()
	}
	cases := map[string]func(t *testing.T, win fyne.Window, ecu *fakeECU, writer func() RAMWriter) (w closer, check func()){
		"MaxAirmass Not Restored": func(t *testing.T, win fyne.Window, ecu *fakeECU, writer func() RAMWriter) (closer, func()) {
			fw := newFakeOpenT7FW()
			w := NewWidget(WidgetConfig{Session: testSession(fw, ecu), ParentWindow: win, GetRAMWriter: writer})
			if err := w.clamp.ClampMaxAirmass(660); err != nil {
				t.Error(err)
			}
			return w, func() { assertMaxAirOriginal(t, ecu, fw) }
		},
		"Normal Boost Not Restored": func(t *testing.T, win fyne.Window, ecu *fakeECU, writer func() RAMWriter) (closer, func()) {
			fw := makeBaseBoostMockFW()
			w, err := NewBaseBoostWidget(BaseBoostWidgetConfig{Session: testSession(fw, ecu), ParentWindow: win, GetRAMWriter: writer})
			if err != nil {
				t.Error(err)
			}
			if err := w.lock.Engage(); err != nil {
				t.Error(err)
			}
			return w, func() { assertNormalBoost(t, ecu, fw) }
		},
	}
	for title, open := range cases {
		t.Run(title, func(t *testing.T) {
			onUI := startUI(t)
			ecu := newFakeECU()
			var connected bool // only touched on the UI goroutine or while it waits
			var mu sync.Mutex
			writer := func() RAMWriter {
				mu.Lock()
				defer mu.Unlock()
				if connected {
					return ecu
				}
				return nil
			}
			var win fyne.Window
			var w closer
			var check func()
			onUI(func() {
				win = test.NewWindow(widget.NewLabel(""))
				win.Resize(fyne.NewSize(900, 700))
				w, check = open(t, win, ecu, writer)
				w.Close()
			})
			// prompt returns the shown dialog's Yes button.
			prompt := func() (yes *widget.Button) {
				onUI(func() {
					top := win.Canvas().Overlays().Top()
					if top == nil {
						return
					}
					var titled bool
					for _, o := range test.LaidOutObjects(top) {
						if l, ok := o.(*widget.Label); ok && strings.Contains(l.Text, title) {
							titled = true
						}
						if b, ok := o.(*widget.Button); ok && b.Text == "Yes" {
							yes = b
						}
					}
					if !titled {
						yes = nil
					}
				})
				return yes
			}
			var first *widget.Button
			waitFor(t, "the prompt", func() bool { first = prompt(); return first != nil })
			onUI(func() { test.Tap(first) })
			var second *widget.Button
			waitFor(t, "the prompt to come back", func() bool { second = prompt(); return second != nil && second != first })

			mu.Lock()
			connected = true
			mu.Unlock()
			onUI(func() { test.Tap(second) })
			waitFor(t, "the restore", func() bool { return !w.NeedsRestore() })
			check()
		})
	}
}
