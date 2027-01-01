// Package livetune implements an interactive, keyboard-driven Live Tune
// (Boost & Fuel) workflow for Trionic 7 open binaries with SRAM writes,
// shadow .bin mirroring, BstKnkCal.MaxAirmassAu/MaxAirmass airmass ceiling clamping,
// and gear/torque gating.
package livetune

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	symbol "github.com/roffe/ecusymbol"
)

const (
	T7SRAMStart uint32 = 0x00F00000
	T7SRAMEnd   uint32 = 0x00F0FFFF

	BFuelMinAbs = 0.75
	BFuelMaxAbs = 1.55

	BoostPWMMinAbs = 0.0
	BoostPWMMaxAbs = 95.0

	DefaultMaxFuelStepPct  = 3.0
	DefaultMaxBoostStepPWM = 3.0
	DefaultMaxRetries      = 2
)

// DefaultRetryDelaysMS is the default backoff schedule for KWP2000 SRAM retries.
var DefaultRetryDelaysMS = []int{300, 700}

// SyncState tracks whether a symbol's shadow_bin copy matches ECU SRAM.
type SyncState string

const (
	SyncUnknown  SyncState = "IDLE"
	SyncSynced   SyncState = "SYNCED"
	SyncUnsynced SyncState = "UNSYNCED"
)

// RAMWriter abstracts live KWP2000 SRAM read/write (implemented by datalogger.Client).
type RAMWriter interface {
	SetRAM(address uint32, data []byte) error
	GetRAM(address uint32, length uint32) ([]byte, error)
}

// Session manages original_bin (immutable), shadow_bin (mirrors ACKed SRAM
// writes), per-symbol sync state, bounds enforcement, and retry uploads.
type Session struct {
	mu sync.Mutex

	origPath    string
	originalBin []byte
	shadowFW    symbol.FirmwareFile
	writer      RAMWriter

	origSymBytes map[string][]byte
	syncStates   map[string]SyncState

	MaxFuelStepPct  float64
	MaxBoostStepPWM float64

	disarmed bool
	sleepFn  func(time.Duration)
	logFn    func(string)
}

// NewSession constructs a Live Tune session from the original binary bytes and
// a mutable shadow FirmwareFile copy. originalBin is cloned and never mutated.
func NewSession(origPath string, originalBin []byte, shadowFW symbol.FirmwareFile, writer RAMWriter, logFn func(string)) *Session {
	origCopy := make([]byte, len(originalBin))
	copy(origCopy, originalBin)
	if logFn == nil {
		logFn = func(string) {}
	}
	return &Session{
		origPath:        origPath,
		originalBin:     origCopy,
		shadowFW:        shadowFW,
		writer:          writer,
		origSymBytes:    make(map[string][]byte),
		syncStates:      make(map[string]SyncState),
		MaxFuelStepPct:  DefaultMaxFuelStepPct,
		MaxBoostStepPWM: DefaultMaxBoostStepPWM,
		sleepFn:         time.Sleep,
		logFn:           logFn,
	}
}

// OriginalBin returns a read-only copy of the immutable original binary bytes.
func (s *Session) OriginalBin() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.originalBin)
}

// ShadowFW returns the shadow FirmwareFile mirroring ACKed SRAM writes.
func (s *Session) ShadowFW() symbol.FirmwareFile {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shadowFW
}

// SetWriter updates the active RAMWriter (e.g., when logging connects/disconnects).
func (s *Session) SetWriter(w RAMWriter) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writer = w
}

// Disarm blocks further SRAM writes until Arm is called.
func (s *Session) Disarm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.disarmed = true
}

// Arm re-enables SRAM writes.
func (s *Session) Arm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.disarmed = false
}

// IsDisarmed reports whether live SRAM writes are currently disarmed.
func (s *Session) IsDisarmed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.disarmed
}

// SyncStateOf returns the last known SRAM sync state of symbolName.
func (s *Session) SyncStateOf(symbolName string) SyncState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.syncStates[symbolName]; ok {
		return st
	}
	return SyncUnknown
}

// ResolveSRAMAddress verifies sym resides strictly within T7 SRAM
// (0x00F00000–0x00F0FFFF) and returns its base SRAM address.
func ResolveSRAMAddress(sym *symbol.Symbol) (uint32, error) {
	if sym == nil {
		return 0, fmt.Errorf("symbol is nil")
	}
	if sym.Length == 0 {
		return 0, fmt.Errorf("symbol %s has zero length", sym.Name)
	}
	end := sym.Address + uint32(sym.Length) - 1
	if sym.Address < T7SRAMStart || end > T7SRAMEnd {
		return 0, fmt.Errorf("symbol %s address 0x%08X..0x%08X is outside T7 SRAM (0x%08X..0x%08X)",
			sym.Name, sym.Address, end, T7SRAMStart, T7SRAMEnd)
	}
	return sym.Address, nil
}

// ClampBFuelValues enforces per-write delta clamping (±maxStepPct%) and hard
// absolute bounds [0.75, 1.55] for BFuelCal.Map.
func ClampBFuelValues(cur, proposed []float64, maxStepPct float64) []float64 {
	if maxStepPct <= 0 {
		maxStepPct = DefaultMaxFuelStepPct
	}
	out := make([]float64, len(proposed))
	frac := maxStepPct / 100.0
	for i, v := range proposed {
		if i < len(cur) && cur[i] > 0 {
			lo := cur[i] * (1.0 - frac)
			hi := cur[i] * (1.0 + frac)
			v = math.Min(math.Max(v, lo), hi)
		}
		v = math.Min(math.Max(v, BFuelMinAbs), BFuelMaxAbs)
		out[i] = math.Round(v*100) / 100
	}
	return out
}

// ClampBoostRegMapValues enforces per-write delta clamping (±maxStepPWM% PWM)
// and hard absolute bounds [0, 95%] for BoostCal.RegMap.
func ClampBoostRegMapValues(cur, proposed []float64, maxStepPWM float64) []float64 {
	if maxStepPWM <= 0 {
		maxStepPWM = DefaultMaxBoostStepPWM
	}
	out := make([]float64, len(proposed))
	for i, v := range proposed {
		if i < len(cur) {
			lo := cur[i] - maxStepPWM
			hi := cur[i] + maxStepPWM
			v = math.Min(math.Max(v, lo), hi)
		}
		v = math.Min(math.Max(v, BoostPWMMinAbs), BoostPWMMaxAbs)
		out[i] = math.Round(v*10) / 10
	}
	return out
}

// notSentError marks a write that was refused before anything reached the ECU,
// so callers know SRAM is unchanged and there is nothing to undo.
type notSentError struct{ error }

func (e notSentError) Unwrap() error { return e.error }

func notSent(err error) bool {
	var e notSentError
	return errors.As(err, &e)
}

// writeBlocker is implemented by writers that can refuse every write up front,
// e.g. because the loaded binary does not match the ECU's software.
type writeBlocker interface{ WriteBlocked() error }

// sramWrite is one validated SRAM write, ready to be sent.
type sramWrite struct {
	name          string
	sym           *symbol.Symbol
	addr          uint32
	payload       []byte
	writer        RAMWriter
	allowDisarmed bool
}

// prepareWrite validates a write without sending anything. Its errors satisfy notSent.
func (s *Session) prepareWrite(symbolName string, payload []byte, allowDisarmed bool) (*sramWrite, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.disarmed && !allowDisarmed {
		return nil, notSentError{fmt.Errorf("live SRAM writes are disarmed (press Enter or re-arm to continue)")}
	}
	if s.shadowFW == nil {
		return nil, notSentError{fmt.Errorf("no shadow binary loaded")}
	}
	if s.writer == nil {
		return nil, notSentError{fmt.Errorf("no active ECU connection for SRAM write")}
	}
	if b, ok := s.writer.(writeBlocker); ok {
		if err := b.WriteBlocked(); err != nil {
			return nil, notSentError{err}
		}
	}
	sym := s.shadowFW.GetByName(symbolName)
	if sym == nil {
		return nil, notSentError{fmt.Errorf("symbol %s not found in loaded binary", symbolName)}
	}
	addr, err := ResolveSRAMAddress(sym)
	if err != nil {
		return nil, notSentError{err}
	}
	if len(payload) != int(sym.Length) {
		return nil, notSentError{fmt.Errorf("symbol %s payload length %d != expected %d", symbolName, len(payload), sym.Length)}
	}
	return &sramWrite{name: symbolName, sym: sym, addr: addr, payload: payload, writer: s.writer, allowDisarmed: allowDisarmed}, nil
}

// send performs w with retry backoff and returns the attempt that was ACKed.
// Disarming the session abandons the remaining retries, unless the write is a
// safety restore (allowDisarmed).
func (s *Session) send(w *sramWrite, maxRetries int, retryDelaysMS []int, retryTag string) (attempt, totalAttempts int, err error) {
	if maxRetries < 0 {
		maxRetries = DefaultMaxRetries
	}
	if len(retryDelaysMS) == 0 {
		retryDelaysMS = DefaultRetryDelaysMS
	}
	totalAttempts = maxRetries + 1
	for attempt = 1; ; attempt++ {
		if err = w.writer.SetRAM(w.addr, w.payload); err == nil {
			return attempt, totalAttempts, nil
		}
		s.logFn(fmt.Sprintf("[%s %d/%d] %s @ 0x%08X failed: %v", retryTag, attempt, totalAttempts, w.name, w.addr, err))
		if attempt == totalAttempts {
			return attempt, totalAttempts, err
		}
		if delayMS := retryDelaysMS[min(attempt-1, len(retryDelaysMS)-1)]; delayMS > 0 && s.sleepFn != nil {
			s.sleepFn(time.Duration(delayMS) * time.Millisecond)
		}
		if !w.allowDisarmed && s.IsDisarmed() {
			return attempt, totalAttempts, fmt.Errorf("stopped by operator: %w", err)
		}
	}
}

// UploadSymbolWithRetry routes a live SRAM write through KWP2000 with retry
// backoff. It mirrors the payload into shadow_bin and marks the symbol SYNCED
// only after an ACK; if all attempts fail, shadow_bin stays at the last ACKed
// state and the symbol is marked UNSYNCED.
func (s *Session) UploadSymbolWithRetry(symbolName string, payload []byte, maxRetries int, retryDelaysMS []int) error {
	w, err := s.prepareWrite(symbolName, payload, false)
	if err != nil {
		return err
	}
	attempt, totalAttempts, err := s.send(w, maxRetries, retryDelaysMS, "RETRY")
	if err != nil {
		s.mu.Lock()
		s.syncStates[symbolName] = SyncUnsynced
		s.mu.Unlock()
		s.logFn(fmt.Sprintf("[UNSYNCED] %s @ 0x%08X failed after %d attempts: %v (shadow_bin preserved at last ACKed state)",
			symbolName, w.addr, attempt, err))
		return fmt.Errorf("upload %s failed after %d attempts: %w", symbolName, attempt, err)
	}
	// ACK received: snapshot original bytes (first touch only) and mirror to shadow_bin.
	s.mu.Lock()
	if _, saved := s.origSymBytes[symbolName]; !saved {
		s.origSymBytes[symbolName] = slices.Clone(w.sym.Bytes())
	}
	_ = w.sym.SetData(slices.Clone(payload))
	s.syncStates[symbolName] = SyncSynced
	s.mu.Unlock()
	s.logFn(fmt.Sprintf("[ACK] %s @ 0x%08X (%d bytes) SYNCED (attempt %d/%d)",
		symbolName, w.addr, len(payload), attempt, totalAttempts))
	return nil
}

// WriteRuntimeSRAMWithRetry writes temporary runtime control bytes directly to
// T7 SRAM with retry backoff WITHOUT modifying shadow_bin (so transient
// overrides such as the MaxAirmass clamp, BoostCal.ST_Enable=0 or
// BoostProt.PWMCalc=20 are never persisted into a flashable shadow .bin). When
// allowDisarmed is true, the write is permitted even if live tuning writes are
// disarmed (used for safety restores).
func (s *Session) WriteRuntimeSRAMWithRetry(symbolName string, payload []byte, maxRetries int, retryDelaysMS []int, allowDisarmed bool) error {
	w, err := s.prepareWrite(symbolName, payload, allowDisarmed)
	if err != nil {
		return err
	}
	attempt, totalAttempts, err := s.send(w, maxRetries, retryDelaysMS, "RUNTIME RETRY")
	if err != nil {
		return fmt.Errorf("runtime SRAM write %s failed after %d attempts: %w", symbolName, attempt, err)
	}
	s.logFn(fmt.Sprintf("[RUNTIME ACK] %s @ 0x%08X (%d bytes) (attempt %d/%d)",
		symbolName, w.addr, len(payload), attempt, totalAttempts))
	return nil
}

// UploadFloat64sWithBounds encodes values for symbolName (enforcing BFuelCal /
// BoostCal bounds & per-step clamps automatically) and uploads to SRAM.
func (s *Session) UploadFloat64sWithBounds(symbolName string, proposed []float64) error {
	s.mu.Lock()
	if s.shadowFW == nil {
		s.mu.Unlock()
		return fmt.Errorf("no shadow binary loaded")
	}
	sym := s.shadowFW.GetByName(symbolName)
	if sym == nil {
		s.mu.Unlock()
		return fmt.Errorf("symbol %s not found", symbolName)
	}
	cur := sym.Float64s()
	maxFuel := s.MaxFuelStepPct
	maxBoost := s.MaxBoostStepPWM
	s.mu.Unlock()

	clamped := proposed
	switch symbolName {
	case "BFuelCal.Map", "BFuelCal.StartMap":
		clamped = ClampBFuelValues(cur, proposed, maxFuel)
	case "BoostCal.RegMap":
		clamped = ClampBoostRegMapValues(cur, proposed, maxBoost)
	}
	payload := sym.EncodeFloat64s(clamped)
	return s.UploadSymbolWithRetry(symbolName, payload, DefaultMaxRetries, DefaultRetryDelaysMS)
}

// VerifySRAMBytes reads back symbolName from ECU SRAM via GetRAM (with retry on
// transient read/busy errors) and verifies the returned bytes match expected verbatim.
func (s *Session) VerifySRAMBytes(symbolName string, expected []byte) error {
	s.mu.Lock()
	fw := s.shadowFW
	writer := s.writer
	sleepFn := s.sleepFn
	logFn := s.logFn
	s.mu.Unlock()

	if fw == nil {
		return fmt.Errorf("no shadow binary loaded")
	}
	if writer == nil {
		return fmt.Errorf("no active ECU connection for SRAM readback")
	}
	sym := fw.GetByName(symbolName)
	if sym == nil {
		return fmt.Errorf("symbol %s not found in loaded binary", symbolName)
	}
	addr, err := ResolveSRAMAddress(sym)
	if err != nil {
		return err
	}

	var got []byte
	var lastErr error
	totalAttempts := DefaultMaxRetries + 1
	for attempt := 0; attempt < totalAttempts; attempt++ {
		got, lastErr = writer.GetRAM(addr, uint32(len(expected)))
		if lastErr == nil {
			break
		}
		logFn(fmt.Sprintf("[VERIFY RETRY %d/%d] %s @ 0x%08X readback failed: %v",
			attempt+1, totalAttempts, symbolName, addr, lastErr))
		if attempt < DefaultMaxRetries && sleepFn != nil {
			delayMS := DefaultRetryDelaysMS[min(attempt, len(DefaultRetryDelaysMS)-1)]
			if delayMS > 0 {
				sleepFn(time.Duration(delayMS) * time.Millisecond)
			}
		}
	}
	if lastErr != nil {
		return fmt.Errorf("readback %s @ 0x%08X failed: %w", symbolName, addr, lastErr)
	}
	if !bytes.Equal(got, expected) {
		return fmt.Errorf("readback mismatch for %s @ 0x%08X (got %d bytes, expected %d)", symbolName, addr, len(got), len(expected))
	}
	logFn(fmt.Sprintf("[VERIFY OK] %s @ 0x%08X (%d bytes verified)", symbolName, addr, len(expected)))
	return nil
}

// RevertAllToFlash writes the original flash bytes of every modified symbol
// back to SRAM (including boost adaptation flags). Temporary overrides written
// with WriteRuntimeSRAMWithRetry are restored by their owners instead.
func (s *Session) RevertAllToFlash() error {
	s.mu.Lock()
	names := make([]string, 0, len(s.origSymBytes))
	copies := make(map[string][]byte, len(s.origSymBytes))
	for k, v := range s.origSymBytes {
		names = append(names, k)
		copies[k] = slices.Clone(v)
	}
	s.disarmed = false
	s.mu.Unlock()

	slices.Sort(names)
	var errs []string
	for _, name := range names {
		if err := s.UploadSymbolWithRetry(name, copies[name], DefaultMaxRetries, DefaultRetryDelaysMS); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("revert errors: %s", strings.Join(errs, "; "))
	}
	return nil
}

// SaveShadowBin writes the current shadow_bin (with recalculated checksums) to
// dstPath, refusing to overwrite the original source binary in place.
func (s *Session) SaveShadowBin(dstPath string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shadowFW == nil {
		return fmt.Errorf("no shadow binary loaded")
	}
	if strings.TrimSpace(dstPath) == "" {
		return fmt.Errorf("destination path is required")
	}
	if s.origPath != "" && strings.EqualFold(filepath.Clean(dstPath), filepath.Clean(s.origPath)) {
		return fmt.Errorf("refusing to overwrite original_bin (%s); save to a new file", dstPath)
	}
	return s.shadowFW.Save(dstPath)
}

// ModifiedSymbols returns a sorted list of symbol names modified in this session.
func (s *Session) ModifiedSymbols() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.origSymBytes))
	for k := range s.origSymBytes {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
