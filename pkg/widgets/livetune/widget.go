package livetune

import (
	"errors"
	"fmt"
	"image/color"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/roffe/txlogger/pkg/ebus"
	"github.com/roffe/txlogger/pkg/widgets/matrixbuilder"
)

var (
	_ fyne.Widget    = (*Widget)(nil)
	_ fyne.Focusable = (*Widget)(nil)
)

// WidgetConfig configures the interactive Live Tune widget.
type WidgetConfig struct {
	Session      *Session
	Settings     matrixbuilder.TuningSettings
	ParentWindow fyne.Window
	OnSaveShadow func(s *Session)
	GetRAMWriter func() RAMWriter
	IsActive     func() bool
}

// Widget is the interactive, keyboard-driven Live Tune (Boost & Fuel) UI.
type Widget struct {
	widget.BaseWidget

	cfg       WidgetConfig
	session   *Session
	clamp     *MaxAirClamp
	gate      GearGateConfig
	stepper   *Stepper
	autoTuner *AutoTuner

	// sramMu serializes whole SRAM sequences (upload, clamp, restore), so a stop
	// waits for the write in flight and always has the last word. Take it before
	// mu, never while holding mu.
	sramMu sync.Mutex

	// Live ebus capture state
	mu              sync.Mutex
	capturing       bool
	captureStart    time.Time
	liveSample      PullSample
	pullSamples     []PullSample
	ebusCancels     []func()
	autoStopCh      chan struct{}
	prevOnTypedKey  func(*fyne.KeyEvent)
	consoleLines    []string
	fuelProposal       FuelProposal
	boostProposal      BoostProposal
	foldIFacEnabled    bool
	foldIFacFrac       float64
	voiceEnabled       bool
	fuelTargetOverride string // "", "BFuelCal.Map", or "BFuelCal.StartMap"
	pidXSP             []float64
	pidYSP             []float64

	// UI widgets
	stateLabel        *widget.Label
	gearPillBg        *canvas.Rectangle
	gearPillText      *canvas.Text
	syncBadgeBg       *canvas.Rectangle
	syncBadgeText     *canvas.Text
	confirmGearCheck  *widget.Check
	autoBtn           *widget.Button
	voiceCheck        *widget.Check
	autoStatusLbl     *widget.Label
	targetBigBg       *canvas.Rectangle
	targetBigCaption  *canvas.Text
	targetBigText     *canvas.Text

	colsEntry         *widget.Entry
	activeColLabel    *widget.Label
	fuelStepEntry     *widget.Entry
	fuelTargetSelect  *widget.Select
	fuelEthanolLbl    *widget.Label
	boostStepEntry    *widget.Entry
	freezeAdapCheck   *widget.Check
	foldIFacCheck     *widget.Check
	foldIFacSlider    *widget.Slider
	foldIFacLabel     *widget.Label
	pidRPMSelect      *widget.Select
	pidLoadDiffSelect *widget.Select
	pidTargetLbl      *widget.Label

	fuelSummaryLbl   *widget.Label
	fuelDiffLbl      *widget.Label
	boostSummaryLbl  *widget.Label
	boostDiffLbl     *widget.Label
	consoleLbl       *widget.Label
	tabs             *container.AppTabs
	content          fyne.CanvasObject
}

// NewWidget creates the Live Tune widget and subscribes to live ebus streams.
func NewWidget(cfg WidgetConfig) *Widget {
	w := &Widget{
		cfg:          cfg,
		session:      cfg.Session,
		clamp:        NewMaxAirClamp(cfg.Session),
		gate:         LoadGearGateFromBin(cfg.Session.ShadowFW(), cfg.Settings),
		stepper:      NewStepper([]float64{660, 720, 780, 840, 900, 1050, 1400}),
		autoTuner:    NewAutoTuner(DefaultAutoTuneConfig()),
		foldIFacFrac: 0.60,
		voiceEnabled: true,
		pidXSP:       []float64{-200, -100, -50, 0, 30, 100, 200},
		pidYSP:       []float64{1000, 1600, 2000, 3000, 4000, 5000, 6000},
	}
	if fw := cfg.Session.ShadowFW(); fw != nil {
		if sx := fw.GetByName("BoostCal.PIDXSP"); sx != nil && len(sx.Float64s()) > 0 {
			w.pidXSP = sx.Float64s()
		}
		if sy := fw.GetByName("BoostCal.PIDYSP"); sy != nil && len(sy.Float64s()) > 0 {
			w.pidYSP = sy.Float64s()
		}
	}
	w.liveSample.IgnOffset = 0
	w.ExtendBaseWidget(w)
	w.wireStepperHooks()
	w.buildUI()
	w.installCanvasKeyFallback()
	w.subscribeEbus()
	w.refreshUI()
	return w
}

func (w *Widget) focusSelf() {
	if w.cfg.ParentWindow == nil {
		return
	}
	if c := w.cfg.ParentWindow.Canvas(); c != nil {
		c.Focus(w)
	}
}

// installCanvasKeyFallback catches keyboard shortcuts when no Entry has focus
// (e.g. after clicking a button, tab, or label in Fyne, which unfocuses w)
// while Live Tune is the active inner window.
func (w *Widget) installCanvasKeyFallback() {
	if w.cfg.ParentWindow == nil {
		return
	}
	c := w.cfg.ParentWindow.Canvas()
	if c == nil {
		return
	}
	w.prevOnTypedKey = c.OnTypedKey()
	prev := w.prevOnTypedKey
	c.SetOnTypedKey(func(ev *fyne.KeyEvent) {
		if w.cfg.IsActive == nil || w.cfg.IsActive() {
			switch ev.Name {
			case fyne.KeyReturn, fyne.KeyEnter,
				fyne.KeyRight, fyne.KeyLeft, fyne.KeyUp, fyne.KeyDown,
				fyne.KeyEscape:
				w.TypedKey(ev)
				return
			}
		}
		if prev != nil {
			prev(ev)
		}
	})
}

func (w *Widget) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(w.content)
}

// Focusable implementation for keyboard-driven operation.
func (w *Widget) FocusGained()    {}
func (w *Widget) FocusLost()      {}
func (w *Widget) TypedRune(rune)  {}

func (w *Widget) TypedKey(ev *fyne.KeyEvent) {
	switch ev.Name {
	case fyne.KeyReturn, fyne.KeyEnter:
		w.dispatchKey(KeyEnter)
	case fyne.KeyRight:
		w.dispatchKey(KeyRight)
	case fyne.KeyLeft:
		w.dispatchKey(KeyLeft)
	case fyne.KeyUp:
		w.dispatchKey(KeyUp)
	case fyne.KeyDown:
		w.dispatchKey(KeyDown)
	case fyne.KeyEscape:
		w.dispatchKey(KeyEscape)
	}
}

// Close unsubscribes from ebus, restores the canvas key handler, and restores
// BstKnkCal.MaxAirmassAu / BstKnkCal.MaxAirmass to SRAM if clamped during this session.
func (w *Widget) Close() {
	w.stopAutoTune("")
	if w.cfg.ParentWindow != nil {
		if c := w.cfg.ParentWindow.Canvas(); c != nil {
			c.SetOnTypedKey(w.prevOnTypedKey)
		}
	}
	for _, cancel := range w.ebusCancels {
		cancel()
	}
	w.ebusCancels = nil
	w.session.Disarm()
	if _, err := w.restoreMaxAir(); err != nil {
		w.promptRestoreMaxAirDialog()
	}
}

// NeedsRestore reports whether the ECU may still hold clamped MaxAirmass tables.
func (w *Widget) NeedsRestore() bool { return w.clamp.IsModified() }

// RestoreECU stops Auto-Tune and puts the original MaxAirmass tables back,
// waiting for any SRAM write in progress. It does nothing if they are not clamped.
func (w *Widget) RestoreECU() error {
	w.stopAutoTune("")
	w.session.Disarm()
	_, err := w.restoreMaxAir()
	return err
}

// restoreMaxAir restores the MaxAirmass tables if they are clamped, and reports
// the result on the console.
func (w *Widget) restoreMaxAir() (wasClamped bool, err error) {
	w.sramMu.Lock()
	defer w.sramMu.Unlock()
	return w.restoreMaxAirLocked()
}

// restoreMaxAirLocked is restoreMaxAir for callers that hold sramMu.
func (w *Widget) restoreMaxAirLocked() (wasClamped bool, err error) {
	if !w.clamp.IsModified() {
		return false, nil
	}
	w.refreshWriter()
	if err := w.clamp.RestoreOriginalMaxAirmass(); err != nil {
		w.appendConsole("FAILED to restore original BstKnkCal.MaxAirmassAu/MaxAirmass: " + err.Error())
		return true, err
	}
	w.appendConsole("Restored original BstKnkCal.MaxAirmassAu/MaxAirmass to SRAM (verified).")
	return true, nil
}

// manualSRAM re-arms live writes and runs one operator-requested SRAM operation.
func (w *Widget) manualSRAM(op func() error) error {
	w.sramMu.Lock()
	defer w.sramMu.Unlock()
	w.refreshWriter()
	w.session.Arm()
	return op()
}

// runAutoOp runs one SRAM operation of Auto-Tune session gen. It does nothing
// if that session has been stopped, and never re-arms writes, so [Esc] and Stop
// stay in force. If op fails, Auto-Tune stops and the MaxAirmass tables are
// restored. It reports whether op ran and succeeded.
func (w *Widget) runAutoOp(gen uint64, op func() error) bool {
	w.sramMu.Lock()
	defer w.sramMu.Unlock()
	w.mu.Lock()
	current := w.autoTuner.Active() && w.autoTuner.Generation() == gen
	w.mu.Unlock()
	if !current {
		return false
	}
	w.refreshWriter()
	err := op()
	if err == nil {
		return true
	}
	if !w.stopAutoTuneSession(gen, err.Error()) {
		return false // stopped by the operator meanwhile, who is restoring
	}
	_, restoreErr := w.restoreMaxAirLocked()
	fyne.Do(func() {
		if restoreErr != nil {
			w.promptRestoreMaxAirDialog()
		}
		w.refreshUI()
	})
	return false
}

func (w *Widget) appendConsole(msg string) {
	line := fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), msg)
	w.mu.Lock()
	w.consoleLines = append(w.consoleLines, line)
	if len(w.consoleLines) > 120 {
		w.consoleLines = w.consoleLines[len(w.consoleLines)-120:]
	}
	text := strings.Join(w.consoleLines, "\n")
	w.mu.Unlock()
	if w.consoleLbl != nil {
		fyne.Do(func() { w.consoleLbl.SetText(text) })
	}
}

func (w *Widget) refreshWriter() {
	if w.cfg.GetRAMWriter != nil {
		w.session.SetWriter(w.cfg.GetRAMWriter())
	}
}

func (w *Widget) wireStepperHooks() {
	w.stepper.OnClampMaxAir = func(targetMgC float64) error {
		return w.manualSRAM(func() error { return w.clamp.ClampMaxAirmass(targetMgC) })
	}
	w.stepper.OnStartCapture = func(targetMgC float64) {
		w.mu.Lock()
		w.capturing = true
		w.captureStart = time.Now()
		w.pullSamples = w.pullSamples[:0]
		w.mu.Unlock()
		w.appendConsole(fmt.Sprintf("Started pull capture for target %.0f mg/c", targetMgC))
	}
	w.stepper.OnFinishCapture = func(targetMgC float64) {
		w.mu.Lock()
		w.capturing = false
		samples := append([]PullSample(nil), w.pullSamples...)
		w.mu.Unlock()
		w.computeProposals(samples, targetMgC)
	}
	upload := func(symbolName string, vals []float64) error {
		return w.manualSRAM(func() error { return w.session.UploadFloat64sWithBounds(symbolName, vals) })
	}
	w.stepper.OnUploadSRAM = func() error {
		if w.stepper.Mode == ModeBoost {
			if w.boostProposal.KnockBlocked {
				return fmt.Errorf("blocked: %s", w.boostProposal.KnockReason)
			}
			return upload("BoostCal.RegMap", w.boostProposal.ProposedRegMap)
		}
		if w.fuelProposal.TargetBlocked {
			return fmt.Errorf("blocked: %s", w.fuelProposal.TargetBlockReason)
		}
		if w.fuelProposal.KnockBlocked {
			return fmt.Errorf("blocked: %s", w.fuelProposal.KnockReason)
		}
		fuelSym := w.fuelProposal.TargetSymbol
		if fuelSym == "" {
			fuelSym = "BFuelCal.Map"
		}
		return upload(fuelSym, w.fuelProposal.ProposedMap)
	}
	w.stepper.OnNudgeReview = func(mode TuneMode, delta float64) {
		if mode == ModeBoost {
			for i := range w.boostProposal.ProposedRegMap {
				if w.boostProposal.CellHits[i] > 0 {
					w.boostProposal.ProposedRegMap[i] = math.Min(math.Max(w.boostProposal.ProposedRegMap[i]+delta, BoostPWMMinAbs), BoostPWMMaxAbs)
				}
			}
		} else {
			for i := range w.fuelProposal.ProposedMap {
				if w.fuelProposal.CellHits[i] > 0 {
					w.fuelProposal.ProposedMap[i] = math.Min(math.Max(w.fuelProposal.ProposedMap[i]*(1.0+delta/100.0), BFuelMinAbs), BFuelMaxAbs)
				}
			}
		}
	}
	w.stepper.OnEscapeDisarm = func() (error, bool) {
		w.stopAutoTune("Stopped Auto-Tune on [Esc]")
		w.mu.Lock()
		w.capturing = false
		w.mu.Unlock()
		// Disarm first: it cuts short the retries of a write in flight, and the
		// restore is allowed while disarmed.
		w.session.Disarm()
		wasMod, restoreErr := w.restoreMaxAir()
		return restoreErr, wasMod
	}
}

func (w *Widget) dispatchKey(key KeyAction) {
	msg := w.stepper.HandleKey(key)
	w.appendConsole(msg)
	w.refreshUI()
	w.focusSelf()
	if w.stepper.PromptRestoreMaxAir {
		w.promptRestoreMaxAirDialog()
	}
}

// promptRestoreMaxAirDialog tells the operator that the clamp is still in the
// ECU and offers to retry the restore, until it works or they decline.
func (w *Widget) promptRestoreMaxAirDialog() {
	if w.cfg.ParentWindow == nil {
		return
	}
	dialog.ShowConfirm(
		"MaxAirmass Not Restored",
		"The original BstKnkCal.MaxAirmassAu / BstKnkCal.MaxAirmass could not be written back,\nso the ECU may still be running with the temporary airmass clamp.\n\nMake sure logging is running, then choose Yes to try again.",
		func(yes bool) {
			if !yes {
				return
			}
			if _, err := w.restoreMaxAir(); err != nil {
				w.promptRestoreMaxAirDialog()
			}
			w.refreshUI()
		},
		w.cfg.ParentWindow,
	)
}

func (w *Widget) e85BlendBounds() (minFuel, maxFuel float64) {
	minFuel, maxFuel = matrixbuilder.DefaultEthActMinFuel, matrixbuilder.DefaultEthActMaxFuel
	fw := w.session.ShadowFW()
	if fw == nil {
		return minFuel, maxFuel
	}
	if s := fw.GetByName("E85Cal.X_EthActMinFuel"); s != nil && len(s.Float64s()) > 0 {
		minFuel = s.Float64s()[0]
	}
	if s := fw.GetByName("E85Cal.X_EthActMaxFuel"); s != nil && len(s.Float64s()) > 0 {
		maxFuel = s.Float64s()[0]
	}
	if maxFuel <= minFuel {
		return matrixbuilder.DefaultEthActMinFuel, matrixbuilder.DefaultEthActMaxFuel
	}
	return minFuel, maxFuel
}

func (w *Widget) activeEthanolPct(samples []PullSample) float64 {
	var vals []float64
	for _, s := range samples {
		if s.HasEthanol && !math.IsNaN(s.EthanolActual) && s.EthanolActual >= 0 {
			pct := math.Min(math.Max(s.EthanolActual/10.0, 0), 85.0)
			vals = append(vals, pct)
		}
	}
	if len(vals) > 0 {
		slices.Sort(vals)
		return vals[len(vals)/2]
	}
	w.mu.Lock()
	ls := w.liveSample
	w.mu.Unlock()
	if ls.HasEthanol && !math.IsNaN(ls.EthanolActual) && ls.EthanolActual >= 0 {
		return math.Min(math.Max(ls.EthanolActual/10.0, 0), 85.0)
	}
	return 0.0
}

func (w *Widget) resolveFuelTarget(ethPct float64) FuelTargetSelection {
	minFuel, maxFuel := w.e85BlendBounds()
	w.mu.Lock()
	override := w.fuelTargetOverride
	w.mu.Unlock()
	return SelectLiveFuelTarget(ethPct, minFuel, maxFuel, override)
}

func (w *Widget) computeProposals(samples []PullSample, targetMgC float64) {
	fw := w.session.ShadowFW()
	if fw == nil {
		return
	}
	// Fuel proposal (with EU0DF25O E85.X_BlendFuel target selection & MaxLoad blend)
	ethPct := w.activeEthanolPct(samples)
	sel := w.resolveFuelTarget(ethPct)
	if sel.Blocked {
		w.setFuelProposal(FuelProposal{
			BlendWeight:       sel.BlendWeight,
			TargetBlocked:     true,
			TargetBlockReason: sel.Warning,
			LastGatePill:      GateHoldTorqueCap,
		})
	} else {
		targetSymName := sel.SymbolName
		sym := fw.GetByName(targetSymName)
		if sym == nil {
			targetSymName = "BFuelCal.Map"
			sym = fw.GetByName(targetSymName)
		}
		if sym != nil {
			xAxis := matrixbuilder.DefaultAirXSP
			yAxis := matrixbuilder.DefaultRpmYSP
			if sx := fw.GetByName("BFuelCal.AirXSP"); sx != nil && len(sx.Float64s()) > 0 {
				xAxis = sx.Float64s()
			}
			if sy := fw.GetByName("BFuelCal.RpmYSP"); sy != nil && len(sy.Float64s()) > 0 {
				yAxis = sy.Float64s()
			}
			curMap := sym.Float64s()
			otherSymName := "BFuelCal.StartMap"
			if targetSymName == "BFuelCal.StartMap" {
				otherSymName = "BFuelCal.Map"
			}
			var otherMap []float64
			if osym := fw.GetByName(otherSymName); osym != nil && len(osym.Float64s()) == len(curMap) {
				otherMap = osym.Float64s()
			}
			maxLoadPerRow := BlendedLiveMaxLoad(fw, yAxis, ethPct)
			tgtLam := matrixbuilder.AutoTargetLambdaForAxesWithEthanol(xAxis, yAxis, maxLoadPerRow, sel.BlendWeight)
			w.setFuelProposal(ComputeLiveFuelProposalForTarget(
				samples, targetMgC, xAxis, yAxis, curMap, otherMap, tgtLam,
				targetSymName, sel.BlendWeight, w.gate, w.cfg.Settings, w.session.MaxFuelStepPct,
			))
		}
	}
	// Boost proposal
	if sym := fw.GetByName("BoostCal.RegMap"); sym != nil {
		var xAxis, yAxis []float64
		if sx := fw.GetByName("BoostCal.SetLoadXSP"); sx != nil {
			xAxis = sx.Float64s()
		}
		if sy := fw.GetByName("BoostCal.n_EngSP"); sy != nil {
			yAxis = sy.Float64s()
		}
		curReg := sym.Float64s()
		w.mu.Lock()
		foldFrac := w.foldIFacFrac
		useFold := w.foldIFacEnabled
		w.mu.Unlock()
		if foldFrac <= 0 {
			foldFrac = 0.60
		}
		proposal := ComputeLiveBoostProposal(
			samples, targetMgC, xAxis, yAxis, curReg,
			w.gate, w.cfg.Settings, foldFrac, useFold, w.session.MaxBoostStepPWM,
		)
		proposal.HitPIDCells = ComputeHitPIDCells(samples, targetMgC, w.pidXSP, w.pidYSP, w.gate)
		w.mu.Lock()
		w.boostProposal = proposal
		w.mu.Unlock()
	}
}

func (w *Widget) setFuelProposal(p FuelProposal) {
	w.mu.Lock()
	w.fuelProposal = p
	w.mu.Unlock()
}

// proposals returns the latest proposals, which Auto-Tune replaces from its own goroutine.
func (w *Widget) proposals() (FuelProposal, BoostProposal) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fuelProposal, w.boostProposal
}

func (w *Widget) buildUI() {
	w.stateLabel = widget.NewLabelWithStyle("State: SELECT_COLUMN", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

	w.gearPillBg = canvas.NewRectangle(color.RGBA{0x44, 0x44, 0x44, 0xFF})
	w.gearPillText = canvas.NewText(string(GateMissingChannel), color.White)
	w.gearPillText.TextStyle = fyne.TextStyle{Bold: true}
	w.gearPillText.TextSize = 12
	gearPill := container.NewStack(w.gearPillBg, container.NewPadded(w.gearPillText))

	w.syncBadgeBg = canvas.NewRectangle(color.RGBA{0x33, 0x55, 0x33, 0xFF})
	w.syncBadgeText = canvas.NewText("IDLE", color.White)
	w.syncBadgeText.TextStyle = fyne.TextStyle{Bold: true}
	w.syncBadgeText.TextSize = 12
	syncBadge := container.NewStack(w.syncBadgeBg, container.NewPadded(w.syncBadgeText))

	w.confirmGearCheck = widget.NewCheck("Confirm Missing Gear Channel", func(on bool) {
		w.gate.ConfirmMissingGear = on
		w.refreshUI()
	})

	revertBtn := widget.NewButtonWithIcon("Revert All to Flash", theme.HistoryIcon(), func() {
		w.stopAutoTune("Stopped Auto-Tune for Revert All to Flash")
		w.session.Disarm() // cut short the retries of a write in flight
		err := w.manualSRAM(func() error {
			_, restoreErr := w.restoreMaxAirLocked()
			return errors.Join(restoreErr, w.session.RevertAllToFlash())
		})
		if err != nil {
			w.appendConsole("Revert error: " + err.Error())
		} else {
			w.appendConsole("Reverted all modified symbols in SRAM (including BstKnkCal.MaxAirmassAu/MaxAirmass) back to original_bin.")
		}
		w.refreshUI()
		w.focusSelf()
	})

	saveShadowBtn := widget.NewButtonWithIcon("Save Shadow .bin...", theme.DocumentSaveIcon(), func() {
		if w.cfg.OnSaveShadow != nil {
			w.cfg.OnSaveShadow(w.session)
		}
	})
	saveShadowBtn.Importance = widget.HighImportance

	// Airmass Ceiling Clamp panel (BstKnkCal.MaxAirmassAu + BstKnkCal.MaxAirmass)
	w.colsEntry = widget.NewEntry()
	w.colsEntry.SetText("660, 720, 780, 840, 900, 1050, 1400")
	w.activeColLabel = widget.NewLabelWithStyle("Target: 660 mg/c (1/7)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

	applyColsBtn := widget.NewButton("Set Sequence", func() {
		parts := strings.Split(w.colsEntry.Text, ",")
		var cols []float64
		for _, p := range parts {
			if v, err := strconv.ParseFloat(strings.TrimSpace(p), 64); err == nil && v > 0 {
				cols = append(cols, v)
			}
		}
		if len(cols) > 0 {
			w.stepper.Columns = cols
			w.stepper.ColIdx = 0
			w.appendConsole(fmt.Sprintf("Updated target airmass sequence (%d columns)", len(cols)))
			w.refreshUI()
		}
		w.focusSelf()
	})
	w.colsEntry.OnSubmitted = func(string) {
		applyColsBtn.OnTapped()
	}
	fromFuelAxisBtn := widget.NewButton("From BFuelCal.AirXSP", func() {
		if fw := w.session.ShadowFW(); fw != nil {
			if s := fw.GetByName("BFuelCal.AirXSP"); s != nil {
				w.loadAxisIntoColumns(s.Float64s())
			}
		}
		w.focusSelf()
	})
	fromBoostAxisBtn := widget.NewButton("From BoostCal.SetLoadXSP", func() {
		if fw := w.session.ShadowFW(); fw != nil {
			if s := fw.GetByName("BoostCal.SetLoadXSP"); s != nil {
				w.loadAxisIntoColumns(s.Float64s())
			}
		}
		w.focusSelf()
	})
	clampNowBtn := widget.NewButtonWithIcon("Clamp MaxAirmass to Target", theme.UploadIcon(), func() {
		if err := w.stepper.OnClampMaxAir(w.stepper.CurrentTargetMgC()); err != nil {
			w.appendConsole("MaxAirmass clamp error: " + err.Error())
		} else {
			w.appendConsole(fmt.Sprintf("Clamped BstKnkCal.MaxAirmassAu/MaxAirmass ceiling to <= %.0f mg/c (SRAM verified)", w.stepper.CurrentTargetMgC()))
		}
		w.refreshUI()
		w.focusSelf()
	})
	restoreMaxAirBtn := widget.NewButtonWithIcon("Restore Original MaxAirmass", theme.ViewRefreshIcon(), func() {
		wasClamped, err := w.restoreMaxAir()
		if err != nil {
			w.promptRestoreMaxAirDialog()
		} else if !wasClamped {
			w.appendConsole("BstKnkCal.MaxAirmassAu/MaxAirmass are not clamped; nothing to restore.")
		}
		w.refreshUI()
		w.focusSelf()
	})

	w.autoBtn = widget.NewButtonWithIcon("Start Auto-Tune", theme.MediaPlayIcon(), func() {
		w.toggleAutoTune()
		w.focusSelf()
	})
	w.autoBtn.Importance = widget.HighImportance
	w.voiceCheck = widget.NewCheck("Voice", func(on bool) {
		w.mu.Lock()
		w.voiceEnabled = on
		w.mu.Unlock()
		if !on && stopAutoTuneSpeech != nil {
			stopAutoTuneSpeech()
		}
		w.focusSelf()
	})
	w.voiceCheck.SetChecked(w.voiceEnabled)
	w.autoStatusLbl = widget.NewLabelWithStyle("Auto-Tune: OFF", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

	// Large-font current target MaxAirmass readout for quick glances on the road.
	w.targetBigBg = canvas.NewRectangle(color.RGBA{0x1E, 0x26, 0x33, 0xFF})
	w.targetBigBg.CornerRadius = 6
	w.targetBigCaption = canvas.NewText("TARGET MAX AIRMASS", color.RGBA{0xA8, 0xB8, 0xCC, 0xFF})
	w.targetBigCaption.TextSize = 11
	w.targetBigCaption.TextStyle = fyne.TextStyle{Bold: true}
	w.targetBigCaption.Alignment = fyne.TextAlignCenter
	w.targetBigText = canvas.NewText("660 mg/c", color.White)
	w.targetBigText.TextSize = 32
	w.targetBigText.TextStyle = fyne.TextStyle{Bold: true}
	w.targetBigText.Alignment = fyne.TextAlignCenter
	targetBigBadge := container.NewStack(
		w.targetBigBg,
		container.NewPadded(container.NewVBox(w.targetBigCaption, w.targetBigText)),
	)

	clampLeft := container.NewVBox(
		widget.NewLabelWithStyle("Airmass Ceiling Clamp (BstKnkCal.MaxAirmassAu)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		container.NewBorder(nil, nil, widget.NewLabel("Targets (mg/c):"),
			container.NewHBox(applyColsBtn, fromFuelAxisBtn, fromBoostAxisBtn),
			w.colsEntry,
		),
		container.NewHBox(w.activeColLabel, clampNowBtn, restoreMaxAirBtn),
		container.NewBorder(nil, nil, container.NewHBox(w.autoBtn, w.voiceCheck), nil, w.autoStatusLbl),
	)
	clampPanel := container.NewBorder(nil, nil, nil, targetBigBadge, clampLeft)

	// Keyboard-driven Stepper controls (every button displays its exact key hint)
	btnEnter := widget.NewButton("[Enter] Confirm / Upload", func() { w.dispatchKey(KeyEnter) })
	btnEnter.Importance = widget.HighImportance
	btnLeft := widget.NewButton("[←] Prev / Re-adjust", func() { w.dispatchKey(KeyLeft) })
	btnRight := widget.NewButton("[→] Next Column", func() { w.dispatchKey(KeyRight) })
	btnUp := widget.NewButton("[↑] Nudge +", func() { w.dispatchKey(KeyUp) })
	btnDown := widget.NewButton("[↓] Nudge -", func() { w.dispatchKey(KeyDown) })
	btnEsc := widget.NewButton("[Esc] Disarm / Abort", func() { w.dispatchKey(KeyEscape) })
	btnEsc.Importance = widget.DangerImportance

	keyBar := container.NewGridWithColumns(6, btnLeft, btnDown, btnUp, btnEnter, btnRight, btnEsc)

	// Fuel Tab
	w.fuelStepEntry = widget.NewEntry()
	w.fuelStepEntry.SetText(strconv.FormatFloat(w.session.MaxFuelStepPct, 'f', 1, 64))
	w.fuelStepEntry.OnChanged = func(s string) {
		if v, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil && v > 0 && v <= 15 {
			w.session.MaxFuelStepPct = v
		}
	}
	w.fuelTargetSelect = widget.NewSelect([]string{"Auto (by E85%)", "BFuelCal.Map (Petrol)", "BFuelCal.StartMap (E85)"}, func(s string) {
		w.mu.Lock()
		switch s {
		case "BFuelCal.Map (Petrol)":
			w.fuelTargetOverride = "BFuelCal.Map"
		case "BFuelCal.StartMap (E85)":
			w.fuelTargetOverride = "BFuelCal.StartMap"
		default:
			w.fuelTargetOverride = ""
		}
		w.mu.Unlock()
		w.refreshUI()
	})
	w.fuelTargetSelect.Selected = "Auto (by E85%)"
	w.fuelEthanolLbl = widget.NewLabel("E85: 0.0% (w=0%) -> BFuelCal.Map")
	w.fuelSummaryLbl = widget.NewLabel("Capture a pull ([Enter]) to compute RAM_BFuelCal.Map deltas.")
	w.fuelDiffLbl = widget.NewLabel("")
	w.fuelDiffLbl.TextStyle = fyne.TextStyle{Monospace: true}
	fuelTab := container.NewBorder(
		container.NewVBox(
			container.NewGridWithColumns(2,
				container.NewBorder(nil, nil, widget.NewLabel("Max Step Clamp (±%, 0.75–1.55):"), nil, w.fuelStepEntry),
				container.NewBorder(nil, nil, widget.NewLabel("Fuel Target:"), w.fuelEthanolLbl, w.fuelTargetSelect),
			),
			w.fuelSummaryLbl,
		),
		nil, nil, nil,
		container.NewVScroll(w.fuelDiffLbl),
	)

	// Boost Tab
	w.boostStepEntry = widget.NewEntry()
	w.boostStepEntry.SetText(strconv.FormatFloat(w.session.MaxBoostStepPWM, 'f', 1, 64))
	w.boostStepEntry.OnChanged = func(s string) {
		if v, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil && v > 0 && v <= 15 {
			w.session.MaxBoostStepPWM = v
		}
	}
	w.freezeAdapCheck = widget.NewCheck("Freeze Boost Adaptation in SRAM (EnableBoostAdap=0, Adaption=0)", func(on bool) {
		err := w.manualSRAM(func() error { return SetBoostAdaptationFrozen(w.session, on) })
		if err != nil {
			w.appendConsole("Boost adaptation toggle error: " + err.Error())
		} else if on {
			w.appendConsole("Froze T7 boost adaptation in SRAM (EnableBoostAdap=0, Adaption=0).")
		} else {
			w.appendConsole("Restored T7 boost adaptation in SRAM (EnableBoostAdap=1).")
		}
		w.refreshUI()
	})
	w.foldIFacCheck = widget.NewCheck("Fold Steady BoostProt.IFac Fraction into RegMap", func(on bool) {
		w.mu.Lock()
		w.foldIFacEnabled = on
		w.mu.Unlock()
	})
	w.foldIFacLabel = widget.NewLabel("60%")
	w.foldIFacSlider = widget.NewSlider(50, 70)
	w.foldIFacSlider.Step = 5
	w.foldIFacSlider.SetValue(60)
	w.foldIFacSlider.OnChanged = func(v float64) {
		w.mu.Lock()
		w.foldIFacFrac = v / 100.0
		w.mu.Unlock()
		w.foldIFacLabel.SetText(fmt.Sprintf("%d%%", int(v)))
	}

	rpmOpts := make([]string, len(w.pidYSP))
	defaultRPMIdx := 0
	for i, r := range w.pidYSP {
		rpmOpts[i] = fmt.Sprintf("%.0f", r)
		if math.Abs(r-3000) < math.Abs(w.pidYSP[defaultRPMIdx]-3000) {
			defaultRPMIdx = i
		}
	}
	diffOpts := make([]string, len(w.pidXSP))
	defaultDiffIdx := 0
	for i, d := range w.pidXSP {
		diffOpts[i] = fmt.Sprintf("%+.0f", d)
		if math.Abs(d-30) < math.Abs(w.pidXSP[defaultDiffIdx]-30) {
			defaultDiffIdx = i
		}
	}
	w.pidRPMSelect = widget.NewSelect(rpmOpts, func(string) { w.refreshUI() })
	if len(rpmOpts) > 0 {
		w.pidRPMSelect.Selected = rpmOpts[defaultRPMIdx]
	}
	w.pidLoadDiffSelect = widget.NewSelect(diffOpts, func(string) { w.refreshUI() })
	if len(diffOpts) > 0 {
		w.pidLoadDiffSelect.Selected = diffOpts[defaultDiffIdx]
	}
	w.pidTargetLbl = widget.NewLabel("PID target: fallback cell")

	selectedFallbackPIDCell := func() []PIDCellCoord {
		if len(w.pidXSP) == 0 || len(w.pidYSP) == 0 {
			return nil
		}
		r := defaultRPMIdx
		if w.pidRPMSelect != nil {
			if idx := w.pidRPMSelect.SelectedIndex(); idx >= 0 && idx < len(w.pidYSP) {
				r = idx
			}
		}
		c := defaultDiffIdx
		if w.pidLoadDiffSelect != nil {
			if idx := w.pidLoadDiffSelect.SelectedIndex(); idx >= 0 && idx < len(w.pidXSP) {
				c = idx
			}
		}
		return []PIDCellCoord{{
			Row:      r,
			Col:      c,
			Idx:      r*len(w.pidXSP) + c,
			RPM:      w.pidYSP[r],
			LoadDiff: w.pidXSP[c],
		}}
	}

	makePIDNudge := func(sym string, label string, delta float64) *widget.Button {
		return widget.NewButton(label, func() {
			_, bp := w.proposals()
			cells := bp.HitPIDCells
			src := "last pull"
			if len(cells) == 0 {
				cells = selectedFallbackPIDCell()
				src = "selected fallback"
			}
			var nudged []PIDCellCoord
			err := w.manualSRAM(func() (err error) {
				nudged, err = NudgePIDMapCells(w.session, sym, cells, delta)
				return err
			})
			if err != nil {
				w.appendConsole(fmt.Sprintf("PID nudge %s failed: %v", sym, err))
			} else {
				coords := make([]string, len(nudged))
				for i, c := range nudged {
					coords[i] = fmt.Sprintf("(%.0f RPM, %+.0f mg/c)", c.RPM, c.LoadDiff)
				}
				w.appendConsole(fmt.Sprintf("Nudged %s by %+.1f at %d cell(s) [%s]: %s",
					sym, delta, len(nudged), src, strings.Join(coords, ", ")))
			}
			w.refreshUI()
		})
	}
	pidBar := container.NewVBox(
		container.NewHBox(
			widget.NewLabel("Manual PID Nudge:"),
			makePIDNudge("BoostCal.PMap", "P -1", -1), makePIDNudge("BoostCal.PMap", "P +1", +1),
			makePIDNudge("BoostCal.IMap", "I -1", -1), makePIDNudge("BoostCal.IMap", "I +1", +1),
			makePIDNudge("BoostCal.DMap", "D -1", -1), makePIDNudge("BoostCal.DMap", "D +1", +1),
		),
		container.NewHBox(
			widget.NewLabel("Fallback RPM:"), w.pidRPMSelect,
			widget.NewLabel("LoadDiff (mg/c):"), w.pidLoadDiffSelect,
			w.pidTargetLbl,
		),
	)

	w.boostSummaryLbl = widget.NewLabel("Capture a pull ([Enter]) to compute RAM_BoostCal.RegMap deltas & overshoot.")
	w.boostDiffLbl = widget.NewLabel("")
	w.boostDiffLbl.TextStyle = fyne.TextStyle{Monospace: true}
	boostTab := container.NewBorder(
		container.NewVBox(
			w.freezeAdapCheck,
			container.NewGridWithColumns(2,
				container.NewBorder(nil, nil, widget.NewLabel("Max Step (±% PWM, 0–95%):"), nil, w.boostStepEntry),
				container.NewBorder(nil, nil, w.foldIFacCheck, w.foldIFacLabel, w.foldIFacSlider),
			),
			pidBar,
			w.boostSummaryLbl,
		),
		nil, nil, nil,
		container.NewVScroll(w.boostDiffLbl),
	)

	w.tabs = container.NewAppTabs(
		container.NewTabItemWithIcon("Fuel (RAM_BFuelCal.Map)", theme.GridIcon(), fuelTab),
		container.NewTabItemWithIcon("Boost (RAM_BoostCal.RegMap & PID)", theme.MediaFastForwardIcon(), boostTab),
	)
	w.tabs.OnSelected = func(it *container.TabItem) {
		if strings.HasPrefix(it.Text, "Boost") {
			w.stepper.Mode = ModeBoost
		} else {
			w.stepper.Mode = ModeFuel
		}
		w.focusSelf()
	}

	w.consoleLbl = widget.NewLabel("Live Tune console ready. Press [Enter] to begin.")
	w.consoleLbl.TextStyle = fyne.TextStyle{Monospace: true}
	consoleBox := container.NewBorder(
		widget.NewLabelWithStyle("Live Tune Status Console", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		nil, nil, nil,
		container.NewVScroll(w.consoleLbl),
	)

	topBar := container.NewVBox(
		container.NewHBox(w.stateLabel, gearPill, syncBadge, w.confirmGearCheck, revertBtn, saveShadowBtn),
		widget.NewSeparator(),
		clampPanel,
		widget.NewSeparator(),
		keyBar,
		widget.NewSeparator(),
	)

	split := container.NewVSplit(w.tabs, consoleBox)
	split.Offset = 0.72
	w.content = container.NewBorder(topBar, nil, nil, nil, split)
}

func (w *Widget) loadAxisIntoColumns(axis []float64) {
	if len(axis) == 0 {
		return
	}
	var parts []string
	var cols []float64
	for _, v := range axis {
		if v >= 500 {
			cols = append(cols, v)
			parts = append(parts, strconv.FormatFloat(v, 'f', 0, 64))
		}
	}
	if len(cols) == 0 {
		for _, v := range axis {
			cols = append(cols, v)
			parts = append(parts, strconv.FormatFloat(v, 'f', 0, 64))
		}
	}
	w.colsEntry.SetText(strings.Join(parts, ", "))
	w.stepper.Columns = cols
	w.stepper.ColIdx = 0
	w.refreshUI()
}

func (w *Widget) refreshUI() {
	if w.stateLabel == nil {
		return
	}
	w.stateLabel.SetText(fmt.Sprintf("State: %s | Mode: %s", w.stepper.State, w.stepper.Mode))
	curTarget := w.stepper.CurrentTargetMgC()
	w.activeColLabel.SetText(fmt.Sprintf("Target: %.0f mg/c (%d/%d)",
		curTarget, w.stepper.ColIdx+1, max(len(w.stepper.Columns), 1)))
	if w.autoBtn != nil && w.autoStatusLbl != nil {
		w.mu.Lock()
		active := w.autoTuner != nil && w.autoTuner.Active()
		hasWarn := w.autoTuner != nil && w.autoTuner.Warning() != ""
		statusTxt := "Auto-Tune: OFF"
		if w.autoTuner != nil {
			statusTxt = w.autoTuner.StatusText(time.Now())
		}
		w.mu.Unlock()
		if active {
			w.autoBtn.SetText("Stop Auto-Tune")
			w.autoBtn.SetIcon(theme.MediaStopIcon())
			w.autoBtn.Importance = widget.DangerImportance
		} else {
			w.autoBtn.SetText("Start Auto-Tune")
			w.autoBtn.SetIcon(theme.MediaPlayIcon())
			w.autoBtn.Importance = widget.HighImportance
		}
		w.autoBtn.Refresh()
		w.autoStatusLbl.SetText(statusTxt)
		if w.targetBigText != nil && w.targetBigBg != nil {
			w.targetBigText.Text = fmt.Sprintf("%.0f mg/c", curTarget)
			switch {
			case active && hasWarn:
				w.targetBigBg.FillColor = color.RGBA{0x8A, 0x4B, 0x00, 0xFF}
				w.targetBigText.Color = color.RGBA{0xFF, 0xE0, 0x82, 0xFF}
			case active:
				w.targetBigBg.FillColor = color.RGBA{0x14, 0x52, 0x2D, 0xFF}
				w.targetBigText.Color = color.RGBA{0x7F, 0xFF, 0xB2, 0xFF}
			default:
				w.targetBigBg.FillColor = color.RGBA{0x1E, 0x26, 0x33, 0xFF}
				w.targetBigText.Color = color.White
			}
			w.targetBigBg.Refresh()
			w.targetBigText.Refresh()
		}
	}

	fp, bp := w.proposals()

	// Update ethanol / fuel target readout and sync badge
	ethPct := w.activeEthanolPct(nil)
	fuelSel := w.resolveFuelTarget(ethPct)
	if w.fuelEthanolLbl != nil {
		if fuelSel.Blocked {
			w.fuelEthanolLbl.SetText(fmt.Sprintf("⚠ E85: %.1f%% (w=%.0f%%) — Select Map", ethPct, fuelSel.BlendWeight*100))
		} else {
			w.fuelEthanolLbl.SetText(fmt.Sprintf("E85: %.1f%% (w=%.0f%%) -> %s", ethPct, fuelSel.BlendWeight*100, fuelSel.SymbolName))
		}
	}
	if w.pidTargetLbl != nil {
		if n := len(bp.HitPIDCells); n > 0 {
			w.pidTargetLbl.SetText(fmt.Sprintf("PID target: %d hit cell(s) from last pull", n))
		} else if w.pidRPMSelect != nil && w.pidLoadDiffSelect != nil {
			w.pidTargetLbl.SetText(fmt.Sprintf("PID target: fallback (%s RPM, %s mg/c)", w.pidRPMSelect.Selected, w.pidLoadDiffSelect.Selected))
		}
	}
	targetSym := fuelSel.SymbolName
	if targetSym == "" {
		targetSym = "BFuelCal.Map"
	}
	if w.stepper.Mode == ModeBoost {
		targetSym = "BoostCal.RegMap"
	}
	st := w.session.SyncStateOf(targetSym)
	if w.session.IsDisarmed() {
		w.syncBadgeBg.FillColor = color.RGBA{0x88, 0x55, 0x11, 0xFF}
		w.syncBadgeText.Text = "DISARMED"
	} else if st == SyncUnsynced || w.stepper.LastUploadFailed {
		w.syncBadgeBg.FillColor = color.RGBA{0xB0, 0x22, 0x22, 0xFF}
		w.syncBadgeText.Text = "UNSYNCED"
	} else if st == SyncSynced {
		w.syncBadgeBg.FillColor = color.RGBA{0x1F, 0x7A, 0x3A, 0xFF}
		w.syncBadgeText.Text = "SYNCED"
	} else {
		w.syncBadgeBg.FillColor = color.RGBA{0x44, 0x44, 0x44, 0xFF}
		w.syncBadgeText.Text = "IDLE"
	}
	w.syncBadgeBg.Refresh()
	w.syncBadgeText.Refresh()

	// Update Gear/Torque pill from live sample.
	// During REVIEW_DELTAS / UPLOAD_SRAM, being parked (P/N or v < 5 km/h) is
	// safe and expected — HOLD only gates pull capture, never SRAM upload.
	w.mu.Lock()
	ls := w.liveSample
	w.mu.Unlock()
	if (w.stepper.State == StateReviewDeltas || w.stepper.State == StateUploadSRAM) &&
		(ls.GearCode == 3 || (ls.HasVehicleSpeed && ls.VehicleSpeed < 5.0)) {
		w.gearPillText.Text = "READY TO UPLOAD (Parked)"
		w.gearPillBg.FillColor = color.RGBA{0x1F, 0x7A, 0x3A, 0xFF}
	} else {
		gr := w.gate.EvaluateSample(SampleGateInput{
			HasGearChannel:  ls.HasGear,
			GearCode:        ls.GearCode,
			HasPedal:        true,
			PedalOut:        ls.PedalOut,
			HasActiveAirDem: ls.HasActiveAirDem,
			ActiveAirDem:    ls.ActiveAirDem,
			HasIgnOffset:    !math.IsNaN(ls.IgnOffset),
			IgnOffset:       ls.IgnOffset,
			TargetMgC:       w.stepper.CurrentTargetMgC(),
			RPM:             ls.RPM,
		})
		w.gearPillText.Text = string(gr.Decision)
		switch gr.Decision {
		case GatePassLockup, GatePassUnlocked:
			w.gearPillBg.FillColor = color.RGBA{0x1F, 0x7A, 0x3A, 0xFF}
		case GateWarnSlip:
			w.gearPillBg.FillColor = color.RGBA{0xB8, 0x73, 0x00, 0xFF}
		default:
			w.gearPillBg.FillColor = color.RGBA{0x9E, 0x2A, 0x2B, 0xFF}
		}
	}
	w.gearPillBg.Refresh()
	w.gearPillText.Refresh()

	// Update Fuel & Boost diff summaries
	if fp.TargetBlocked {
		w.fuelSummaryLbl.SetText("⚠ BLOCKED: " + fp.TargetBlockReason)
		w.fuelDiffLbl.SetText("")
	} else if fp.KnockBlocked {
		w.fuelSummaryLbl.SetText("BLOCKED: " + fp.KnockReason)
	} else if fp.ValidSamples > 0 || fp.UpdatedCells > 0 {
		symLabel := fp.TargetSymbol
		if symLabel == "" {
			symLabel = "BFuelCal.Map"
		}
		summary := fmt.Sprintf("[%s] Valid samples: %d | Updated cells: %d | Rejected (Gear: %d, Slip: %d, TrqLim: %d)",
			symLabel, fp.ValidSamples, fp.UpdatedCells, fp.RejectedGear, fp.RejectedSlip, fp.RejectedTrqLim)
		if fp.KnockWarning != "" {
			summary += " | ⚠ " + fp.KnockWarning
		}
		w.fuelSummaryLbl.SetText(summary)
		var sb strings.Builder
		for i, d := range fp.Deltas {
			if math.Abs(d) > 1e-6 {
				sb.WriteString(fmt.Sprintf("Cell[%3d] hits=%2d  new=%.2f  delta=%+.2f\n", i, fp.CellHits[i], fp.ProposedMap[i], d))
			}
		}
		w.fuelDiffLbl.SetText(sb.String())
	}

	if bp.KnockDetected && bp.UpdatedCells == 0 {
		w.boostSummaryLbl.SetText("⚠ " + bp.KnockWarning)
	} else if bp.ValidSamples > 0 || bp.UpdatedCells > 0 {
		summary := fmt.Sprintf("Valid on-target samples: %d | Updated cells: %d | Peak Overshoot: %+.0f mg/c | Spool Error: %.0f mg/c",
			bp.ValidSamples, bp.UpdatedCells, bp.PeakOvershoot, bp.SpoolErrorMgC)
		if bp.KnockWarning != "" {
			summary += " | ⚠ " + bp.KnockWarning
		}
		w.boostSummaryLbl.SetText(summary)
		var sb strings.Builder
		for i, d := range bp.Deltas {
			if math.Abs(d) > 1e-6 {
				sb.WriteString(fmt.Sprintf("Cell[%3d] hits=%2d  new=%.1f%%  delta=%+.1f%% PWM\n", i, bp.CellHits[i], bp.ProposedRegMap[i], d))
			}
		}
		w.boostDiffLbl.SetText(sb.String())
	}
}

func (w *Widget) subscribeEbus() {
	sub := func(topic string, fn func(float64)) {
		w.ebusCancels = append(w.ebusCancels, ebus.SubscribeFunc(topic, func(v float64) {
			w.mu.Lock()
			fn(v)
			w.mu.Unlock()
		}))
	}
	sub("ActualIn.n_Engine", func(v float64) { w.liveSample.RPM = v })
	sub("MAF.m_AirInlet", func(v float64) { w.liveSample.MAF = v })
	sub("MAF.m_AirInletBoost", func(v float64) { w.liveSample.MAFBoost = v })
	sub("Boost.SetValue", func(v float64) { w.liveSample.BoostSetValue = v })
	sub("Out.PWM_BoostCntrl", func(v float64) { w.liveSample.OutPWMBst = v })
	sub("BoostProt.RegConValue", func(v float64) { w.liveSample.RegConValue = v })
	sub("BoostProt.PFac", func(v float64) { w.liveSample.PFac = v })
	sub("BoostProt.IFac", func(v float64) { w.liveSample.IFac = v })
	sub("BoostProt.DFac", func(v float64) { w.liveSample.DFac = v })
	sub("BoostProt.OffsetHighAlt", func(v float64) { w.liveSample.OffsetHighAlt = v })
	sub("BoostProt.OffsetTemp", func(v float64) { w.liveSample.OffsetTemp = v })
	sub("BoostProt.pwm_E85adj", func(v float64) { w.liveSample.PWME85Adj = v })
	sub("BoostAdap.Adaption", func(v float64) { w.liveSample.BoostAdap = v })
	sub("BoostProt.NoiseReduction", func(v float64) { w.liveSample.NoiseReduction = v })
	sub("Out.X_AccPedal", func(v float64) { w.liveSample.PedalOut = v })
	sub("ActualIn.p_AirInlet", func(v float64) { w.liveSample.PressBar = v })
	sub("ActualIn.T_Engine", func(v float64) { w.liveSample.TEngine = v })
	sub("ActualIn.T_AirInlet", func(v float64) { w.liveSample.TAirInlet = v })
	sub("FCut.CutStatus", func(v float64) { w.liveSample.FCut = v })
	sub("In.v_Vehicle", func(v float64) { w.liveSample.VehicleSpeed = v; w.liveSample.HasVehicleSpeed = true })
	sub("Lambda.LambdaInt", func(v float64) { w.liveSample.LambdaInt = v })
	sub("Lambda.External", func(v float64) { w.liveSample.LambdaExternal = v })
	sub("E85.X_EthanolActual", func(v float64) { w.liveSample.EthanolActual = v; w.liveSample.HasEthanol = true })
	sub("IgnProt.fi_Offset", func(v float64) { w.liveSample.IgnOffset = v })
	sub("KnkDetAdap.KnkCntCyl.Cyl1", func(v float64) { w.liveSample.KnkCntCyl[0] = v; w.liveSample.HasKnkCnt = true })
	sub("KnkDetAdap.KnkCntCyl.Cyl2", func(v float64) { w.liveSample.KnkCntCyl[1] = v; w.liveSample.HasKnkCnt = true })
	sub("KnkDetAdap.KnkCntCyl.Cyl3", func(v float64) { w.liveSample.KnkCntCyl[2] = v; w.liveSample.HasKnkCnt = true })
	sub("KnkDetAdap.KnkCntCyl.Cyl4", func(v float64) { w.liveSample.KnkCntCyl[3] = v; w.liveSample.HasKnkCnt = true })
	sub("In.X_ActualGear", func(v float64) { w.liveSample.GearCode = int(math.Round(v)); w.liveSample.HasGear = true })
	sub("ECMStat.ST_ActiveAirDem", func(v float64) { w.liveSample.ActiveAirDem = int(math.Round(v)); w.liveSample.HasActiveAirDem = true })

	w.ebusCancels = append(w.ebusCancels, ebus.SubscribeFunc(ebus.TOPIC_FRAME, func(_ float64) {
		var autoTrig *AutoTuneTrigger
		var phaseVoice string
		w.mu.Lock()
		if w.capturing {
			snap := w.liveSample
			snap.TimeSec = time.Since(w.captureStart).Seconds()
			w.pullSamples = append(w.pullSamples, snap)
		}
		if w.autoTuner != nil && w.autoTuner.Active() {
			prevPhase := w.autoTuner.Phase()
			autoTrig = w.autoTuner.OnSample(w.liveSample, time.Now())
			newPhase := w.autoTuner.Phase()
			phaseVoice = FormatAutoPhaseVoice(prevPhase, newPhase, w.autoTuner.CurrentTargetMgC())
		}
		w.mu.Unlock()
		if phaseVoice != "" {
			w.announceVoice(phaseVoice)
		}
		if autoTrig != nil {
			go w.handleAutoTrigger(autoTrig)
		}
	}))
}

func (w *Widget) announceVoice(text string) {
	if text == "" {
		return
	}
	w.mu.Lock()
	enabled := w.voiceEnabled
	w.mu.Unlock()
	if enabled && speakAutoTuneAnnouncement != nil {
		speakAutoTuneAnnouncement(text)
	}
}

func (w *Widget) parseEntryColumns() []float64 {
	if w.colsEntry != nil {
		parts := strings.Split(w.colsEntry.Text, ",")
		var cols []float64
		for _, p := range parts {
			if v, err := strconv.ParseFloat(strings.TrimSpace(p), 64); err == nil && v > 0 {
				cols = append(cols, v)
			}
		}
		if len(cols) > 0 {
			return cols
		}
	}
	return w.stepper.Columns
}

func (w *Widget) toggleAutoTune() {
	w.mu.Lock()
	active := w.autoTuner != nil && w.autoTuner.Active()
	w.mu.Unlock()
	if active {
		w.stopAutoTune("Auto-Tune stopped by operator.")
		w.session.Disarm() // cut short the retries of a write in flight
		_, err := w.restoreMaxAir()
		w.session.Arm()
		if err != nil {
			w.promptRestoreMaxAirDialog()
		}
		w.refreshUI()
		return
	}
	w.startAutoTune()
}

func (w *Widget) startAutoTune() {
	cols := w.parseEntryColumns()
	w.mu.Lock()
	gen, firstTarget, sortedCols, err := w.autoTuner.Start(cols)
	if err != nil {
		w.mu.Unlock()
		w.appendConsole("Auto-Tune start error: " + err.Error())
		return
	}
	// Hold in AutoUploading while clamping initial smallest target to SRAM
	// so no pull is triggered before the ceiling clamp is confirmed.
	w.autoTuner.phase = AutoUploading
	w.capturing = false
	if w.autoStopCh != nil {
		close(w.autoStopCh)
	}
	stopCh := make(chan struct{})
	w.autoStopCh = stopCh
	w.mu.Unlock()

	w.stepper.Columns = sortedCols
	w.stepper.ColIdx = 0
	if w.colsEntry != nil {
		parts := make([]string, len(sortedCols))
		for i, v := range sortedCols {
			parts[i] = strconv.FormatFloat(v, 'f', 0, 64)
		}
		w.colsEntry.SetText(strings.Join(parts, ", "))
	}
	w.appendConsole(fmt.Sprintf("AUTO-TUNE: Starting %s sequence (%d targets, smallest first: %.0f mg/c). Clamping MaxAirmass...",
		w.stepper.Mode, len(sortedCols), firstTarget))
	w.refreshUI()

	// Arm here rather than in the goroutine, which could undo an [Esc].
	w.session.Arm()
	go func() {
		ok := w.runAutoOp(gen, func() error {
			if err := w.clamp.ClampMaxAirmass(firstTarget); err != nil {
				return fmt.Errorf("AUTO-TUNE aborted: failed to clamp initial target %.0f mg/c: %w", firstTarget, err)
			}
			return nil
		})
		if !ok {
			return
		}
		w.mu.Lock()
		_, _, _, _, ok = w.autoTuner.CompleteUpload(gen, false)
		w.mu.Unlock()
		if !ok {
			return
		}
		if playAutoTuneStartSound != nil {
			playAutoTuneStartSound()
		}
		w.announceVoice(FormatAutoStartVoice(firstTarget))
		w.appendConsole(fmt.Sprintf("AUTO-TUNE armed at target 1/%d (%.0f mg/c). Monitoring Out.X_AccPedal > 98%% for >= 1.0s...",
			len(sortedCols), firstTarget))
		fyne.Do(w.refreshUI)
		go w.runAutoTuneTicker(gen, stopCh)
	}()
}

func (w *Widget) stopAutoTune(reason string) {
	w.mu.Lock()
	w.stopAutoTuneAndUnlock(reason)
}

// stopAutoTuneSession stops Auto-Tune only if session gen is still the running
// one, and reports whether it was.
func (w *Widget) stopAutoTuneSession(gen uint64, reason string) bool {
	w.mu.Lock()
	if !w.autoTuner.Active() || w.autoTuner.Generation() != gen {
		w.mu.Unlock()
		return false
	}
	w.stopAutoTuneAndUnlock(reason)
	return true
}

// stopAutoTuneAndUnlock is called with mu held and releases it.
func (w *Widget) stopAutoTuneAndUnlock(reason string) {
	wasActive := w.autoTuner != nil && w.autoTuner.Active()
	if w.autoTuner != nil {
		w.autoTuner.Stop()
	}
	if w.autoStopCh != nil {
		close(w.autoStopCh)
		w.autoStopCh = nil
	}
	w.mu.Unlock()
	if wasActive {
		if playAutoTuneStopSound != nil {
			playAutoTuneStopSound()
		}
		if reason != "" {
			w.announceVoice(FormatAutoStopVoice(reason))
			w.appendConsole(reason)
		} else if stopAutoTuneSpeech != nil {
			stopAutoTuneSpeech()
		}
	}
}

func (w *Widget) runAutoTuneTicker(gen uint64, stopCh <-chan struct{}) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stopCh:
			return
		case now := <-ticker.C:
			w.mu.Lock()
			if w.autoTuner == nil || !w.autoTuner.Active() || w.autoTuner.Generation() != gen {
				w.mu.Unlock()
				return
			}
			trig := w.autoTuner.OnTick(now)
			status := w.autoTuner.StatusText(now)
			w.mu.Unlock()
			if trig != nil {
				go w.handleAutoTrigger(trig)
			}
			if w.autoStatusLbl != nil {
				fyne.Do(func() { w.autoStatusLbl.SetText(status) })
			}
		}
	}
}

func (w *Widget) handleAutoTrigger(trig *AutoTuneTrigger) {
	w.mu.Lock()
	if w.autoTuner == nil || w.autoTuner.Generation() != trig.Generation {
		w.mu.Unlock()
		return
	}
	mode := w.stepper.Mode
	w.mu.Unlock()

	w.appendConsole(fmt.Sprintf("AUTO-TUNE [Cycle %d | %.0f mg/c]: Pull settled (%d samples). Computing %s adjustments...",
		trig.Cycle, trig.TargetMgC, len(trig.Samples), mode))
	w.computeProposals(trig.Samples, trig.TargetMgC)

	var outcome AutoPullOutcome
	if mode == ModeBoost {
		outcome = DecideAutoBoostOutcome(w.boostProposal, trig.TargetMgC)
	} else {
		outcome = DecideAutoFuelOutcome(w.fuelProposal, trig.TargetMgC)
	}

	// Re-check generation before touching SRAM
	w.mu.Lock()
	stillActive := w.autoTuner != nil && w.autoTuner.Generation() == trig.Generation
	_, nextTarget, _ := w.autoTuner.NextTargetPreview()
	w.mu.Unlock()
	if !stillActive {
		return
	}

	if outcome.ShouldUpload {
		ok := w.runAutoOp(trig.Generation, func() error {
			if err := w.session.UploadFloat64sWithBounds(outcome.SymbolName, outcome.ProposedVals); err != nil {
				return fmt.Errorf("AUTO-TUNE STOPPED: SRAM upload of %s failed (UNSYNCED): %w", outcome.SymbolName, err)
			}
			return nil
		})
		if !ok {
			return
		}
	}
	if outcome.ConsoleMsg != "" {
		w.appendConsole(outcome.ConsoleMsg)
	}

	// Hold current target column on knock or 0 valid gated samples (never stop/disarm on knock).
	if !outcome.ShouldAdvance {
		w.mu.Lock()
		_, _, _, _, ok := w.autoTuner.CompleteUpload(trig.Generation, false)
		if ok {
			w.autoTuner.SetWarning(outcome.Warning)
		}
		w.mu.Unlock()
		if !ok {
			return
		}
		w.announceVoice(outcome.VoiceHoldMsg)
		fyne.Do(w.refreshUI)
		return
	}

	// Pull completed knock-free: clamp MaxAirmass ceiling to the next target in the sequence.
	clamped := w.runAutoOp(trig.Generation, func() error {
		if err := w.clamp.ClampMaxAirmass(nextTarget); err != nil {
			return fmt.Errorf("AUTO-TUNE STOPPED: failed to clamp next target %.0f mg/c: %w", nextTarget, err)
		}
		return nil
	})
	if !clamped {
		return
	}

	w.mu.Lock()
	colIdx, target, cycle, didWrap, ok := w.autoTuner.CompleteUpload(trig.Generation, true)
	if ok {
		w.autoTuner.SetWarning("")
	}
	w.mu.Unlock()
	if !ok {
		return
	}
	w.announceVoice(FormatAutoAdvanceVoice(outcome, target, cycle, didWrap))
	if didWrap {
		w.appendConsole(fmt.Sprintf("AUTO-TUNE: Completed sequence — cycling back to start (Cycle %d, target 1: %.0f mg/c). Waiting for next WOT pull...",
			cycle, target))
	} else {
		w.appendConsole(fmt.Sprintf("AUTO-TUNE: Clamped MaxAirmass to next target %d/%d (%.0f mg/c). Waiting for next WOT pull...",
			colIdx+1, len(w.stepper.Columns), target))
	}
	fyne.Do(func() {
		w.stepper.ColIdx = colIdx
		w.refreshUI()
	})
}
