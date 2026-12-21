package livetune

import (
	"fmt"
	"math"
)

// StepperState enumerates the explicit operator-driven workflow states.
type StepperState string

const (
	StateSelectColumn  StepperState = "SELECT_COLUMN"
	StateClampMaxAir   StepperState = "CLAMP_MAX_AIR"
	StateCapturePull   StepperState = "CAPTURE_PULL"
	StateReviewDeltas  StepperState = "REVIEW_DELTAS"
	StateUploadSRAM    StepperState = "UPLOAD_SRAM"
	StateVerifyNext    StepperState = "VERIFY_NEXT"
)

// KeyAction represents the 6 explicit keyboard/button commands.
type KeyAction string

const (
	KeyEnter  KeyAction = "Enter"
	KeyRight  KeyAction = "Right"
	KeyLeft   KeyAction = "Left"
	KeyUp     KeyAction = "Up"
	KeyDown   KeyAction = "Down"
	KeyEscape KeyAction = "Esc"
)

// TuneMode selects whether Up/Down nudges during REVIEW_DELTAS adjust Fuel (%)
// or Boost (% PWM).
type TuneMode string

const (
	ModeFuel  TuneMode = "Fuel"
	ModeBoost TuneMode = "Boost"
)

// Stepper implements the keypress-driven Live Tune state machine with strictly
// zero auto-advance: every state transition requires an explicit HandleKey call.
type Stepper struct {
	State              StepperState
	Mode               TuneMode
	Columns            []float64 // target airmass sequence in mg/c
	ColIdx             int
	LastUploadFailed    bool
	PromptRestoreMaxAir bool
	LastMessage         string

	// Review nudges applied to the focused cell/row during REVIEW_DELTAS
	FuelNudgePct  float64 // ±1% increments
	BoostNudgePWM float64 // ±1% PWM increments

	// Hooks invoked only when explicitly triggered by operator keypresses
	OnClampMaxAir   func(targetMgC float64) error
	OnStartCapture  func(targetMgC float64)
	OnFinishCapture func(targetMgC float64)
	OnUploadSRAM    func() error
	OnNudgeReview   func(mode TuneMode, delta float64)
	OnEscapeDisarm  func() (maxAirRestoreErr error, wasModified bool)
}

// NewStepper initializes a Stepper in SELECT_COLUMN with default target columns.
func NewStepper(columns []float64) *Stepper {
	if len(columns) == 0 {
		columns = []float64{600, 750, 900, 1050, 1150}
	}
	cp := make([]float64, len(columns))
	copy(cp, columns)
	return &Stepper{
		State:   StateSelectColumn,
		Mode:    ModeFuel,
		Columns: cp,
		ColIdx:  0,
	}
}

// CurrentTargetMgC returns the active target airmass column in mg/c.
func (st *Stepper) CurrentTargetMgC() float64 {
	if len(st.Columns) == 0 {
		return 0
	}
	if st.ColIdx < 0 {
		st.ColIdx = 0
	}
	if st.ColIdx >= len(st.Columns) {
		st.ColIdx = len(st.Columns) - 1
	}
	return st.Columns[st.ColIdx]
}

// HandleKey processes one explicit operator keypress and returns a human-readable
// status message. No background timer or callback ever advances State automatically.
func (st *Stepper) HandleKey(key KeyAction) string {
	st.PromptRestoreMaxAir = false

	switch key {
	case KeyEscape:
		var restoreErr error
		var wasMod bool
		if st.OnEscapeDisarm != nil {
			restoreErr, wasMod = st.OnEscapeDisarm()
		}
		st.LastUploadFailed = false
		st.State = StateSelectColumn
		switch {
		case wasMod && restoreErr != nil:
			st.PromptRestoreMaxAir = true
			st.LastMessage = fmt.Sprintf("Esc: Disarmed live writes. Failed to restore BstKnkCal.MaxAirmassAu/MaxAirmass: %v", restoreErr)
		case wasMod:
			st.LastMessage = "Esc: Restored original BstKnkCal.MaxAirmassAu/MaxAirmass, disarmed live writes, and returned to SELECT_COLUMN."
		default:
			st.LastMessage = "Esc: Disarmed live writes and returned to SELECT_COLUMN."
		}
		return st.LastMessage

	case KeyEnter:
		return st.handleEnter()

	case KeyRight:
		return st.handleRight()

	case KeyLeft:
		return st.handleLeft()

	case KeyUp:
		return st.handleNudge(+1)

	case KeyDown:
		return st.handleNudge(-1)
	}
	return st.LastMessage
}

func (st *Stepper) handleEnter() string {
	switch st.State {
	case StateSelectColumn:
		st.State = StateClampMaxAir
		st.LastMessage = fmt.Sprintf("Column %.0f mg/c selected. Press [Enter] to clamp BstKnkCal.MaxAirmassAu ceiling.", st.CurrentTargetMgC())

	case StateClampMaxAir:
		target := st.CurrentTargetMgC()
		if st.OnClampMaxAir != nil {
			if err := st.OnClampMaxAir(target); err != nil {
				st.LastUploadFailed = true
				st.LastMessage = fmt.Sprintf("MaxAirmass clamp failed (UNSYNCED): %v — press [Enter] to retry or [Esc] to abort.", err)
				return st.LastMessage
			}
		}
		st.LastUploadFailed = false
		st.State = StateCapturePull
		if st.OnStartCapture != nil {
			st.OnStartCapture(target)
		}
		st.LastMessage = fmt.Sprintf("BstKnkCal.MaxAirmassAu/MaxAirmass clamped to <= %.0f mg/c. Capturing pull — press [Enter] when pull is complete.", target)

	case StateCapturePull:
		if st.OnFinishCapture != nil {
			st.OnFinishCapture(st.CurrentTargetMgC())
		}
		st.FuelNudgePct = 0
		st.BoostNudgePWM = 0
		st.State = StateReviewDeltas
		st.LastMessage = "Pull captured. Review deltas ([Up/Down] nudge, [Enter] upload to SRAM, [Left] re-capture)."

	case StateReviewDeltas:
		st.State = StateUploadSRAM
		if st.OnUploadSRAM != nil {
			if err := st.OnUploadSRAM(); err != nil {
				st.LastUploadFailed = true
				st.LastMessage = fmt.Sprintf("SRAM upload failed (UNSYNCED): %v — press [Enter] to retry or [Esc] to abort.", err)
				return st.LastMessage
			}
		}
		st.LastUploadFailed = false
		st.State = StateVerifyNext
		st.LastMessage = "SRAM upload ACKed (SYNCED). Verify behavior, then press [Right] for next column or [Left] to re-adjust."

	case StateUploadSRAM:
		if st.OnUploadSRAM != nil {
			if err := st.OnUploadSRAM(); err != nil {
				st.LastUploadFailed = true
				st.LastMessage = fmt.Sprintf("Retry failed (UNSYNCED): %v — press [Enter] to retry or [Esc] to abort.", err)
				return st.LastMessage
			}
		}
		st.LastUploadFailed = false
		st.State = StateVerifyNext
		st.LastMessage = "Retry upload ACKed (SYNCED). Press [Right] for next column."

	case StateVerifyNext:
		st.LastMessage = "Ready. Press [Right] to advance to the next target airmass column (no auto-advance)."
	}
	return st.LastMessage
}

func (st *Stepper) handleRight() string {
	switch st.State {
	case StateSelectColumn, StateVerifyNext:
		if st.ColIdx+1 < len(st.Columns) {
			st.ColIdx++
			st.State = StateSelectColumn
			st.LastMessage = fmt.Sprintf("Advanced to column %d/%d (%.0f mg/c). Press [Enter] to prepare MaxAirmass clamp.",
				st.ColIdx+1, len(st.Columns), st.CurrentTargetMgC())
		} else {
			st.State = StateSelectColumn
			st.LastMessage = fmt.Sprintf("Already at final column %d/%d (%.0f mg/c).",
				st.ColIdx+1, len(st.Columns), st.CurrentTargetMgC())
		}
	case StateClampMaxAir:
		st.State = StateCapturePull
		st.LastMessage = "Moved to CAPTURE_PULL (without clamping MaxAirmass). Press [Enter] to finish capture."
	case StateCapturePull:
		if st.OnFinishCapture != nil {
			st.OnFinishCapture(st.CurrentTargetMgC())
		}
		st.State = StateReviewDeltas
		st.LastMessage = "Moved to REVIEW_DELTAS."
	case StateReviewDeltas:
		st.State = StateUploadSRAM
		st.LastMessage = "Moved to UPLOAD_SRAM. Press [Enter] to commit to SRAM."
	case StateUploadSRAM:
		st.State = StateVerifyNext
		st.LastMessage = "Moved to VERIFY_NEXT."
	}
	return st.LastMessage
}

func (st *Stepper) handleLeft() string {
	switch st.State {
	case StateSelectColumn:
		if st.ColIdx > 0 {
			st.ColIdx--
			st.LastMessage = fmt.Sprintf("Stepped back to column %d/%d (%.0f mg/c).",
				st.ColIdx+1, len(st.Columns), st.CurrentTargetMgC())
		} else {
			st.LastMessage = "Already at first column."
		}
	case StateClampMaxAir:
		st.State = StateSelectColumn
		st.LastMessage = "Returned to SELECT_COLUMN."
	case StateCapturePull:
		st.State = StateClampMaxAir
		st.LastMessage = "Returned to CLAMP_MAX_AIR."
	case StateReviewDeltas:
		st.State = StateCapturePull
		st.LastMessage = "Returned to CAPTURE_PULL."
	case StateUploadSRAM, StateVerifyNext:
		st.LastUploadFailed = false
		st.State = StateReviewDeltas
		st.LastMessage = "Returned to REVIEW_DELTAS for re-adjustment."
	}
	return st.LastMessage
}

func (st *Stepper) handleNudge(sign float64) string {
	switch st.State {
	case StateSelectColumn:
		if len(st.Columns) == 0 {
			return st.LastMessage
		}
		next := math.Max(100, st.Columns[st.ColIdx]+sign*25.0)
		st.Columns[st.ColIdx] = next
		st.LastMessage = fmt.Sprintf("Nudged target m_Request to %.0f mg/c.", next)
	case StateReviewDeltas:
		if st.Mode == ModeBoost {
			st.BoostNudgePWM += sign * 1.0
			if st.OnNudgeReview != nil {
				st.OnNudgeReview(ModeBoost, sign*1.0)
			}
			st.LastMessage = fmt.Sprintf("Nudged Boost PWM by %+.0f%% (cumulative %+.0f%% PWM).", sign, st.BoostNudgePWM)
		} else {
			st.FuelNudgePct += sign * 1.0
			if st.OnNudgeReview != nil {
				st.OnNudgeReview(ModeFuel, sign*1.0)
			}
			st.LastMessage = fmt.Sprintf("Nudged Fuel by %+.0f%% (cumulative %+.0f%%).", sign, st.FuelNudgePct)
		}
	default:
		st.LastMessage = fmt.Sprintf("Up/Down nudges apply in SELECT_COLUMN (±25 mg/c) or REVIEW_DELTAS (±1%%); currently in %s.", st.State)
	}
	return st.LastMessage
}
