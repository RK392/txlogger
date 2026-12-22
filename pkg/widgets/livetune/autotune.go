package livetune

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/roffe/txlogger/pkg/sound"
)

// AutoTunePhase enumerates the hands-free Auto-Tune cycle states.
type AutoTunePhase string

const (
	AutoIdle        AutoTunePhase = "OFF"
	AutoWaitingPull AutoTunePhase = "WAITING_PULL"
	AutoPullPending AutoTunePhase = "WOT_DETECTING"
	AutoPullActive  AutoTunePhase = "PULL_ACTIVE"
	AutoSettling    AutoTunePhase = "SETTLING"
	AutoUploading   AutoTunePhase = "UPLOADING"
)

// AutoTuneConfig controls pull-trigger detection and post-pull settle timing.
type AutoTuneConfig struct {
	PedalThresholdPct  float64       // Out.X_AccPedal must exceed this (default 98.0%)
	MinPullDuration    time.Duration // minimum continuous WOT time (default 1.0s)
	PostPullDelay      time.Duration // delay after WOT ends before adjusting & uploading (default 5.0s)
	PreBufferDuration  time.Duration // pre-WOT rolling history kept for lookback/knock diff (default 1.0s)
}

// DefaultAutoTuneConfig returns the default Auto-Tune timing and trigger thresholds.
func DefaultAutoTuneConfig() AutoTuneConfig {
	return AutoTuneConfig{
		PedalThresholdPct: 98.0,
		MinPullDuration:   1 * time.Second,
		PostPullDelay:     5 * time.Second,
		PreBufferDuration: 1 * time.Second,
	}
}

// AutoTuneTrigger is returned when a pull has finished settling and is ready
// to be evaluated and uploaded to SRAM off the ebus/UI goroutine.
type AutoTuneTrigger struct {
	Generation uint64
	TargetMgC  float64
	ColIdx     int
	Cycle      int
	Samples    []PullSample
}

// AutoTuner implements the hands-free Live Tune state machine:
//   - Starts at the smallest target airmass in the sequence.
//   - Watches Out.X_AccPedal > 98% continuously for >= 1.0s.
//   - Records the full WOT sweep and waits 5.0s after lift-off (still buffering
//     wideband lag tail samples; re-enters PULL_ACTIVE if driver goes back WOT).
//   - Emits an AutoTuneTrigger so the caller computes deltas, uploads the
//     adjusted map + next target ceiling to SRAM, and wraps around from the end
//     of the sequence back to the smallest target.
type AutoTuner struct {
	cfg        AutoTuneConfig
	phase      AutoTunePhase
	generation uint64
	cycle      int

	columns []float64
	colIdx  int
	warning string // non-blocking banner warning (e.g. knock hold warning)

	// Rolling pre-pull samples so transient lookback and knock-counter deltas
	// are populated right at WOT onset.
	preBuf []stampedSample

	// Active pull capture state
	captureOrigin time.Time
	wotStart      time.Time
	settleStart   time.Time
	pullSamples   []PullSample
}

type stampedSample struct {
	at     time.Time
	sample PullSample
}

// NewAutoTuner creates an idle AutoTuner with default config if zero values are supplied.
func NewAutoTuner(cfg AutoTuneConfig) *AutoTuner {
	def := DefaultAutoTuneConfig()
	if cfg.PedalThresholdPct <= 0 {
		cfg.PedalThresholdPct = def.PedalThresholdPct
	}
	if cfg.MinPullDuration <= 0 {
		cfg.MinPullDuration = def.MinPullDuration
	}
	if cfg.PostPullDelay <= 0 {
		cfg.PostPullDelay = def.PostPullDelay
	}
	if cfg.PreBufferDuration <= 0 {
		cfg.PreBufferDuration = def.PreBufferDuration
	}
	return &AutoTuner{
		cfg:   cfg,
		phase: AutoIdle,
	}
}

// Start sorts columns ascending, resets to index 0 (smallest target), enters
// AutoWaitingPull, and returns the generation ID and initial target airmass.
func (a *AutoTuner) Start(columns []float64) (gen uint64, firstTarget float64, sortedCols []float64, err error) {
	var clean []float64
	for _, v := range columns {
		if v > 0 {
			clean = append(clean, v)
		}
	}
	if len(clean) == 0 {
		return 0, 0, nil, fmt.Errorf("no valid target airmass columns configured")
	}
	slices.Sort(clean)
	a.generation++
	a.columns = clean
	a.colIdx = 0
	a.cycle = 1
	a.warning = ""
	a.phase = AutoWaitingPull
	a.preBuf = a.preBuf[:0]
	a.pullSamples = a.pullSamples[:0]
	return a.generation, a.columns[0], slices.Clone(a.columns), nil
}

// Stop aborts any active Auto-Tune session and invalidates in-flight triggers.
func (a *AutoTuner) Stop() {
	a.generation++
	a.phase = AutoIdle
	a.warning = ""
	a.preBuf = a.preBuf[:0]
	a.pullSamples = a.pullSamples[:0]
}

// SetWarning updates the persistent non-blocking banner warning displayed while
// Auto-Tune remains armed (cleared automatically on a knock-free pull or Stop).
func (a *AutoTuner) SetWarning(msg string) {
	a.warning = msg
}

// Warning returns the active non-blocking banner warning, if any.
func (a *AutoTuner) Warning() string {
	return a.warning
}

// Active reports whether Auto-Tune is currently running.
func (a *AutoTuner) Active() bool {
	return a.phase != AutoIdle
}

// Phase returns the current AutoTunePhase.
func (a *AutoTuner) Phase() AutoTunePhase {
	return a.phase
}

// Generation returns the current session generation counter.
func (a *AutoTuner) Generation() uint64 {
	return a.generation
}

// Cycle returns the 1-based sequence pass counter.
func (a *AutoTuner) Cycle() int {
	return a.cycle
}

// ColIdx returns the current 0-based index into the sorted target sequence.
func (a *AutoTuner) ColIdx() int {
	return a.colIdx
}

// CurrentTargetMgC returns the active target airmass column in mg/c.
func (a *AutoTuner) CurrentTargetMgC() float64 {
	if len(a.columns) == 0 {
		return 0
	}
	if a.colIdx < 0 || a.colIdx >= len(a.columns) {
		return a.columns[0]
	}
	return a.columns[a.colIdx]
}

// NextTargetPreview returns the next target index, target airmass, and whether
// advancing wraps back to the beginning of the sequence.
func (a *AutoTuner) NextTargetPreview() (nextIdx int, nextTarget float64, wrapped bool) {
	if len(a.columns) == 0 {
		return 0, 0, false
	}
	nextIdx = a.colIdx + 1
	if nextIdx >= len(a.columns) {
		nextIdx = 0
		wrapped = true
	}
	return nextIdx, a.columns[nextIdx], wrapped
}

// OnSample feeds one live telemetry frame at timestamp now. When a confirmed
// WOT pull (>98% for >= 1s) has finished and the 5s post-pull delay has elapsed,
// OnSample transitions to AutoUploading and returns a non-nil AutoTuneTrigger.
func (a *AutoTuner) OnSample(s PullSample, now time.Time) *AutoTuneTrigger {
	if a.phase == AutoIdle || a.phase == AutoUploading {
		return nil
	}

	isWOT := s.PedalOut > a.cfg.PedalThresholdPct

	switch a.phase {
	case AutoWaitingPull:
		if isWOT {
			a.wotStart = now
			a.pullSamples = a.pullSamples[:0]
			if len(a.preBuf) > 0 {
				a.captureOrigin = a.preBuf[0].at
				for _, ps := range a.preBuf {
					cp := ps.sample
					cp.TimeSec = ps.at.Sub(a.captureOrigin).Seconds()
					a.pullSamples = append(a.pullSamples, cp)
				}
			} else {
				a.captureOrigin = now
			}
			a.appendPullSample(s, now)
			a.phase = AutoPullPending
		} else {
			a.pushPreBuf(s, now)
		}
		return nil

	case AutoPullPending:
		if !isWOT {
			// Pedal dropped before reaching MinPullDuration: ignore blip
			a.pullSamples = a.pullSamples[:0]
			a.pushPreBuf(s, now)
			a.phase = AutoWaitingPull
			return nil
		}
		a.appendPullSample(s, now)
		if now.Sub(a.wotStart) >= a.cfg.MinPullDuration {
			a.phase = AutoPullActive
		}
		return nil

	case AutoPullActive:
		a.appendPullSample(s, now)
		if !isWOT {
			a.settleStart = now
			a.phase = AutoSettling
		}
		return nil

	case AutoSettling:
		a.appendPullSample(s, now)
		if isWOT {
			// Driver got back on WOT during settle: continue capturing same pull
			a.phase = AutoPullActive
			return nil
		}
		if now.Sub(a.settleStart) >= a.cfg.PostPullDelay {
			return a.emitTrigger()
		}
		return nil
	}
	return nil
}

// OnTick checks whether a settling timer has elapsed even if no new CAN frames
// arrived. Returns a non-nil AutoTuneTrigger if ready to process.
func (a *AutoTuner) OnTick(now time.Time) *AutoTuneTrigger {
	if a.phase == AutoSettling && now.Sub(a.settleStart) >= a.cfg.PostPullDelay {
		return a.emitTrigger()
	}
	return nil
}

// CompleteUpload finishes an AutoUploading step for generation gen.
// If advance is true, moves to the next target column (wrapping back to index 0
// and incrementing Cycle at the end of the sequence). Always returns to
// AutoWaitingPull if gen still matches.
func (a *AutoTuner) CompleteUpload(gen uint64, advance bool) (colIdx int, target float64, cycle int, wrapped bool, ok bool) {
	if a.generation != gen || a.phase != AutoUploading {
		return a.colIdx, a.CurrentTargetMgC(), a.cycle, false, false
	}
	if advance && len(a.columns) > 0 {
		a.colIdx++
		if a.colIdx >= len(a.columns) {
			a.colIdx = 0
			a.cycle++
			wrapped = true
		}
	}
	a.phase = AutoWaitingPull
	a.preBuf = a.preBuf[:0]
	a.pullSamples = a.pullSamples[:0]
	return a.colIdx, a.CurrentTargetMgC(), a.cycle, wrapped, true
}

// StatusText returns a concise human-readable status string for the UI banner.
func (a *AutoTuner) StatusText(now time.Time) string {
	if a.phase == AutoIdle {
		return "Auto-Tune: OFF"
	}
	prefix := fmt.Sprintf("AUTO [Cycle %d | %d/%d @ %.0f mg/c]",
		a.cycle, a.colIdx+1, max(len(a.columns), 1), a.CurrentTargetMgC())
	var body string
	switch a.phase {
	case AutoWaitingPull:
		body = fmt.Sprintf("%s: Armed — waiting for WOT (Pedal >%.0f%% for >=%.1fs)",
			prefix, a.cfg.PedalThresholdPct, a.cfg.MinPullDuration.Seconds())
	case AutoPullPending:
		el := now.Sub(a.wotStart).Seconds()
		body = fmt.Sprintf("%s: WOT detected (%.1fs / %.1fs)...",
			prefix, el, a.cfg.MinPullDuration.Seconds())
	case AutoPullActive:
		el := now.Sub(a.wotStart).Seconds()
		body = fmt.Sprintf("%s: Capturing pull (WOT %.1fs, %d samples)...",
			prefix, el, len(a.pullSamples))
	case AutoSettling:
		rem := (a.cfg.PostPullDelay - now.Sub(a.settleStart)).Seconds()
		if rem < 0 {
			rem = 0
		}
		body = fmt.Sprintf("%s: Pull complete — adjusting & uploading in %.1fs...", prefix, rem)
	case AutoUploading:
		body = fmt.Sprintf("%s: Computing deltas & uploading to SRAM...", prefix)
	default:
		body = prefix
	}
	if a.warning != "" {
		return "⚠ " + a.warning + " | " + body
	}
	return body
}

// AutoPullOutcome summarizes how Auto-Tune should act on a computed Fuel or
// Boost proposal after a pull finishes settling.
type AutoPullOutcome struct {
	SymbolName    string
	ProposedVals  []float64
	UpdatedCells  int
	ShouldUpload  bool
	ShouldAdvance bool
	Warning       string
	ConsoleMsg    string
	VoiceHoldMsg  string
}

// DecideAutoFuelOutcome applies the hardened Fuel Auto-Tune policy:
//   - Never stops/disarms Auto-Tune on knock.
//   - Uploads safe positive enrichments (delta > 0) even on severe knock, while
//     lean-outs (delta < 0) on knocked cells are already stripped.
//   - Holds the current target airmass column (ShouldAdvance = false) whenever
//     knock occurred, with a prominent non-blocking warning banner.
//   - Advances to the next column only after a knock-free pull with valid samples.
func DecideAutoFuelOutcome(fp FuelProposal, targetMgC float64) AutoPullOutcome {
	symName := fp.TargetSymbol
	if symName == "" {
		symName = "BFuelCal.Map"
	}
	out := AutoPullOutcome{
		SymbolName:   symName,
		ProposedVals: fp.ProposedMap,
		UpdatedCells: fp.UpdatedCells,
	}
	if fp.TargetBlocked {
		out.ShouldUpload = false
		out.ShouldAdvance = false
		out.Warning = fp.TargetBlockReason
		out.ConsoleMsg = fmt.Sprintf("AUTO-TUNE: %s (holding %.0f mg/c)", fp.TargetBlockReason, targetMgC)
		out.VoiceHoldMsg = fmt.Sprintf("Mid blend blocked. Holding %.0f.", targetMgC)
		return out
	}
	if fp.KnockDetected {
		out.ShouldAdvance = false
		if fp.UpdatedCells > 0 {
			out.ShouldUpload = true
			out.Warning = fmt.Sprintf("KNOCK WARNING: enrichment uploaded (%d cell(s)) / holding %.0f mg/c — re-pull to verify knock-free",
				fp.UpdatedCells, targetMgC)
			out.ConsoleMsg = fmt.Sprintf("AUTO-TUNE: %s (%s)", out.Warning, fp.KnockReason)
			out.VoiceHoldMsg = fmt.Sprintf("Knock warning. Enrichment uploaded. Holding %.0f.", targetMgC)
		} else {
			out.ShouldUpload = false
			out.Warning = fmt.Sprintf("KNOCK WARNING: 0 cells updated (lean-outs filtered) / holding %.0f mg/c — re-pull to verify knock-free",
				targetMgC)
			out.ConsoleMsg = fmt.Sprintf("AUTO-TUNE: %s (%s)", out.Warning, fp.KnockReason)
			out.VoiceHoldMsg = fmt.Sprintf("Knock warning. Holding %.0f.", targetMgC)
		}
		return out
	}
	if fp.ValidSamples == 0 && fp.UpdatedCells == 0 {
		out.ShouldUpload = false
		out.ShouldAdvance = false
		out.ConsoleMsg = fmt.Sprintf("AUTO-TUNE: 0 valid gated samples at %.0f mg/c (Rejected Gear:%d Slip:%d TrqLim:%d) — keeping current target and waiting for next pull.",
			targetMgC, fp.RejectedGear, fp.RejectedSlip, fp.RejectedTrqLim)
		out.VoiceHoldMsg = fmt.Sprintf("No valid samples. Holding %.0f.", targetMgC)
		return out
	}
	out.ShouldAdvance = true
	if fp.UpdatedCells > 0 {
		out.ShouldUpload = true
		out.ConsoleMsg = fmt.Sprintf("AUTO-TUNE: Uploaded %s to SRAM (%d cell(s) updated from %d valid samples at %.0f mg/c).",
			symName, fp.UpdatedCells, fp.ValidSamples, targetMgC)
	} else {
		out.ShouldUpload = false
		out.ConsoleMsg = fmt.Sprintf("AUTO-TUNE: %s already on target at %.0f mg/c (%d valid samples, 0 cell deltas).",
			symName, targetMgC, fp.ValidSamples)
	}
	return out
}

// DecideAutoBoostOutcome applies the hardened Boost Auto-Tune policy:
//   - Never stops/disarms Auto-Tune on knock.
//   - Blocks all BoostCal.RegMap PWM increases (delta > 0) and holds the
//     current target column (ShouldAdvance = false) with a knock warning banner.
//   - Advances to the next boost column only after a knock-free pull with valid samples.
func DecideAutoBoostOutcome(bp BoostProposal, targetMgC float64) AutoPullOutcome {
	out := AutoPullOutcome{
		SymbolName:   "BoostCal.RegMap",
		ProposedVals: bp.ProposedRegMap,
		UpdatedCells: bp.UpdatedCells,
	}
	if bp.KnockDetected {
		out.ShouldAdvance = false
		if bp.UpdatedCells > 0 {
			// Only safe PWM reductions (delta < 0) survive ComputeLiveBoostProposal on knock.
			out.ShouldUpload = true
			out.Warning = fmt.Sprintf("KNOCK WARNING: PWM increases blocked, reductions uploaded (%d cell(s)) / holding %.0f mg/c — re-pull to verify knock-free",
				bp.UpdatedCells, targetMgC)
			out.VoiceHoldMsg = fmt.Sprintf("Knock warning. Boost reduced. Holding %.0f.", targetMgC)
		} else {
			out.ShouldUpload = false
			out.Warning = fmt.Sprintf("KNOCK WARNING: PWM increases blocked / holding %.0f mg/c — re-pull to verify knock-free",
				targetMgC)
			out.VoiceHoldMsg = fmt.Sprintf("Knock warning. Holding %.0f.", targetMgC)
		}
		out.ConsoleMsg = fmt.Sprintf("AUTO-TUNE: %s (%s)", out.Warning, bp.KnockReason)
		return out
	}
	if bp.ValidSamples == 0 && bp.UpdatedCells == 0 {
		out.ShouldUpload = false
		out.ShouldAdvance = false
		out.ConsoleMsg = fmt.Sprintf("AUTO-TUNE: 0 valid gated Boost samples at %.0f mg/c — keeping current target and waiting for next pull.", targetMgC)
		out.VoiceHoldMsg = fmt.Sprintf("No valid samples. Holding %.0f.", targetMgC)
		return out
	}
	out.ShouldAdvance = true
	if bp.UpdatedCells > 0 {
		out.ShouldUpload = true
		out.ConsoleMsg = fmt.Sprintf("AUTO-TUNE: Uploaded BoostCal.RegMap to SRAM (%d cell(s) updated from %d valid samples at %.0f mg/c).",
			bp.UpdatedCells, bp.ValidSamples, targetMgC)
	} else {
		out.ShouldUpload = false
		out.ConsoleMsg = fmt.Sprintf("AUTO-TUNE: BoostCal.RegMap already on target at %.0f mg/c (%d valid samples, 0 cell deltas).",
			targetMgC, bp.ValidSamples)
	}
	return out
}

// FormatAutoStartVoice formats the spoken announcement when Auto-Tune arms.
func FormatAutoStartVoice(targetMgC float64) string {
	return fmt.Sprintf("Auto tune armed. Target %.0f.", targetMgC)
}

// FormatAutoPhaseVoice returns the spoken announcement for a live AutoTuner
// phase transition, or empty string if the transition should stay silent.
func FormatAutoPhaseVoice(prevPhase, nextPhase AutoTunePhase, targetMgC float64) string {
	if prevPhase == nextPhase {
		return ""
	}
	switch nextPhase {
	case AutoPullActive:
		return fmt.Sprintf("Pull active. Target %.0f.", targetMgC)
	case AutoSettling:
		if prevPhase == AutoPullActive {
			return "Pull complete. Settling."
		}
	}
	return ""
}

// FormatAutoAdvanceVoice formats the spoken announcement after a clean pull
// uploads/verifies and advances (or wraps) to the next target airmass.
func FormatAutoAdvanceVoice(outcome AutoPullOutcome, nextTarget float64, cycle int, didWrap bool) string {
	var prefix string
	switch {
	case outcome.ShouldUpload && outcome.UpdatedCells == 1:
		prefix = "Uploaded 1 cell."
	case outcome.ShouldUpload && outcome.UpdatedCells > 1:
		prefix = fmt.Sprintf("Uploaded %d cells.", outcome.UpdatedCells)
	default:
		prefix = "On target."
	}
	if didWrap {
		return fmt.Sprintf("%s Cycle %d. Target %.0f.", prefix, cycle, nextTarget)
	}
	return fmt.Sprintf("%s Next target %.0f.", prefix, nextTarget)
}

// FormatAutoStopVoice formats the spoken announcement when Auto-Tune stops.
func FormatAutoStopVoice(reason string) string {
	low := strings.ToLower(reason)
	if strings.Contains(low, "failed") || strings.Contains(low, "unsynced") || strings.Contains(low, "aborted") {
		return "Upload failed. Auto tune stopped."
	}
	return "Auto tune stopped."
}

// playAutoTuneStartSound, playAutoTuneStopSound, speakAutoTuneAnnouncement, and
// stopAutoTuneSpeech emit audible chimes and OS TTS voice announcements during
// Auto-Tune. Overridable in tests.
var (
	playAutoTuneStartSound    = defaultPlayAutoTuneStartSound
	playAutoTuneStopSound     = defaultPlayAutoTuneStopSound
	speakAutoTuneAnnouncement = sound.Speak
	stopAutoTuneSpeech        = sound.StopSpeech
)

func playPCMAsync(pcm []byte) {
	go func() {
		player, err := sound.NewPlayer(bytes.NewReader(pcm))
		if err != nil {
			return
		}
		player.Play()
		for player.IsPlaying() {
			time.Sleep(10 * time.Millisecond)
		}
		_ = player.Close()
		sound.Suspend()
	}()
}

func defaultPlayAutoTuneStartSound() {
	playPCMAsync(generateStartAlertPCM())
}

func defaultPlayAutoTuneStopSound() {
	playPCMAsync(generateStopAlertPCM())
}

// generateStartAlertPCM synthesizes a crisp ascending two-tone alert (587 Hz -> 880 Hz).
func generateStartAlertPCM() []byte {
	return generateTwoTonePCM(587.33, 880.0)
}

// generateStopAlertPCM synthesizes a crisp descending two-tone alert (880 Hz -> 587 Hz).
func generateStopAlertPCM() []byte {
	return generateTwoTonePCM(880.0, 587.33)
}

// generateTwoTonePCM synthesizes a 44.1 kHz stereo 16-bit LE two-tone alert
// with smooth fade ramps to prevent clicks.
func generateTwoTonePCM(freq1, freq2 float64) []byte {
	const sampleRate = 44100
	type seg struct {
		freq float64
		ms   int
	}
	segs := []seg{
		{freq: freq1, ms: 140},
		{freq: 0.0, ms: 45},
		{freq: freq2, ms: 220},
	}
	totalFrames := 0
	for _, sg := range segs {
		totalFrames += sampleRate * sg.ms / 1000
	}
	buf := make([]byte, totalFrames*4) // 2 channels * 2 bytes
	off := 0
	fadeFrames := sampleRate * 8 / 1000
	const amp = 0.35 * 32767.0
	for _, sg := range segs {
		frames := sampleRate * sg.ms / 1000
		for i := 0; i < frames; i++ {
			var sample int16
			if sg.freq > 0 {
				env := 1.0
				if i < fadeFrames {
					env = float64(i) / float64(fadeFrames)
				} else if i > frames-fadeFrames {
					env = float64(frames-i) / float64(fadeFrames)
				}
				v := math.Sin(2.0*math.Pi*sg.freq*float64(i)/sampleRate) * amp * env
				sample = int16(v)
			}
			binary.LittleEndian.PutUint16(buf[off:], uint16(sample))
			binary.LittleEndian.PutUint16(buf[off+2:], uint16(sample))
			off += 4
		}
	}
	return buf
}

func (a *AutoTuner) emitTrigger() *AutoTuneTrigger {
	a.phase = AutoUploading
	samples := append([]PullSample(nil), a.pullSamples...)
	a.pullSamples = a.pullSamples[:0]
	a.preBuf = a.preBuf[:0]
	return &AutoTuneTrigger{
		Generation: a.generation,
		TargetMgC:  a.CurrentTargetMgC(),
		ColIdx:     a.colIdx,
		Cycle:      a.cycle,
		Samples:    samples,
	}
}

func (a *AutoTuner) appendPullSample(s PullSample, now time.Time) {
	cp := s
	cp.TimeSec = now.Sub(a.captureOrigin).Seconds()
	a.pullSamples = append(a.pullSamples, cp)
}

func (a *AutoTuner) pushPreBuf(s PullSample, now time.Time) {
	a.preBuf = append(a.preBuf, stampedSample{at: now, sample: s})
	cutoff := now.Add(-a.cfg.PreBufferDuration)
	drop := 0
	for drop < len(a.preBuf) && a.preBuf[drop].at.Before(cutoff) {
		drop++
	}
	if drop > 0 {
		a.preBuf = append(a.preBuf[:0], a.preBuf[drop:]...)
	}
}
