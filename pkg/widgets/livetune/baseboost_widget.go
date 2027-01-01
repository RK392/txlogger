package livetune

import (
	"encoding/json"
	"fmt"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/roffe/txlogger/pkg/ebus"
	"github.com/roffe/txlogger/pkg/widgets"
	"github.com/roffe/txlogger/pkg/widgets/matrixbuilder"
)

var (
	_ fyne.Widget    = (*BaseBoostWidget)(nil)
	_ fyne.Focusable = (*BaseBoostWidget)(nil)
)

// BaseBoostWidgetConfig configures the interactive Base Boost Calibrator UI.
type BaseBoostWidgetConfig struct {
	Session          *Session
	Settings         matrixbuilder.TuningSettings
	ParentWindow     fyne.Window
	BinFilename      string
	IsActive         func() bool
	GetRAMWriter     func() RAMWriter
	OnSaveShadow     func(s *Session)
	OnApplyToBin     func(pLimTab, iLimTab []float64) error
	OpenLogDir       func() string
	RememberLogDir   func(path string)
	ExportPatchDir   func() string
	RememberPatchDir func(path string)
}

// BaseBoostWidget provides hands-free live SRAM base-boost calibration (locking
// BoostCal.ST_Enable=0 + BoostProt.PWMCalc=20 and automatically restoring normal
// boost on completion or stop) as well as offline CSV log analysis for
// BoostCal.P_LimTab and BoostCal.I_LimTab.
type BaseBoostWidget struct {
	widget.BaseWidget

	cfg     BaseBoostWidgetConfig
	session *Session
	lock    *BaseBoostLock
	auto    *BaseBoostAutoController
	gate    GearGateConfig
	bbCfg   BaseBoostConfig

	mu             sync.Mutex
	ioBusy         atomic.Bool // prevents overlapping async SRAM Engage/Restore/Upload calls
	mapData        *BaseBoostMapData
	liveSample     BaseBoostSample
	offlineSamples []BaseBoostSample
	loadedLogs     []string
	result         BaseBoostResult
	voiceEnabled   bool
	lastReassert   time.Time
	ebusCancels    []func()
	prevOnTypedKey func(*fyne.KeyEvent)
	consoleLines   []string

	// UI widgets
	bannerBg     *canvas.Rectangle
	bannerText   *canvas.Text
	covBg        *canvas.Rectangle
	covCaption   *canvas.Text
	covBigText   *canvas.Text
	telemetryLbl *widget.Label
	startBtn     *widget.Button
	finishNowBtn *widget.Button
	manualLockBt *widget.Button
	applyBinBtn  *widget.Button
	exportBtn    *widget.Button
	saveShadowBt *widget.Button
	revertBtn    *widget.Button

	pOffEntry      *widget.Entry
	iOffEntry      *widget.Entry
	minHitsEntry   *widget.Entry
	minRPMEntry    *widget.Entry
	minCovEntry    *widget.Entry
	smoothEntry    *widget.Entry
	interpCheck    *widget.Check
	voiceCheck     *widget.Check
	tableLbl       *widget.Label
	consoleLbl     *widget.Label
	content        fyne.CanvasObject
}

// NewBaseBoostWidget constructs the Base Boost Calibrator and subscribes to
// live ebus channels.
func NewBaseBoostWidget(cfg BaseBoostWidgetConfig) (*BaseBoostWidget, error) {
	if cfg.Session == nil || cfg.Session.ShadowFW() == nil {
		return nil, fmt.Errorf("no binary loaded")
	}
	md, err := LoadBaseBoostMapData(cfg.Session.ShadowFW())
	if err != nil {
		return nil, err
	}
	bbCfg := DefaultBaseBoostConfig()
	if cfg.Settings.MaxDPdtOL > 0 {
		bbCfg.MaxDPdtBarPerSec = cfg.Settings.MaxDPdtOL
	}
	if cfg.Settings.FCutRecoveryLockoutSec > 0 {
		bbCfg.FCutLockoutSec = cfg.Settings.FCutRecoveryLockoutSec
	}
	if cfg.Settings.KnockRetardThreshold < 0 {
		bbCfg.KnockThresholdDeg = cfg.Settings.KnockRetardThreshold
	}

	w := &BaseBoostWidget{
		cfg:          cfg,
		session:      cfg.Session,
		lock:         NewBaseBoostLock(cfg.Session),
		auto:         NewBaseBoostAutoController(bbCfg),
		gate:         LoadGearGateFromBin(cfg.Session.ShadowFW(), cfg.Settings),
		bbCfg:        bbCfg,
		mapData:      md,
		voiceEnabled: true,
	}
	w.result = ComputeBaseBoostCalibration(md, nil, bbCfg, w.gate)
	w.ExtendBaseWidget(w)
	w.buildUI()
	w.installCanvasKeyFallback()
	w.subscribeEbus()
	w.refreshUI()
	return w, nil
}

func (w *BaseBoostWidget) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(w.content)
}

func (w *BaseBoostWidget) FocusGained()   {}
func (w *BaseBoostWidget) FocusLost()     {}
func (w *BaseBoostWidget) TypedRune(rune) {}

func (w *BaseBoostWidget) TypedKey(ev *fyne.KeyEvent) {
	if ev.Name == fyne.KeyEscape {
		w.stopAndRestore("Emergency stop [Esc] — restoring normal boost.")
	}
}

func (w *BaseBoostWidget) installCanvasKeyFallback() {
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
		if (w.cfg.IsActive == nil || w.cfg.IsActive()) && ev.Name == fyne.KeyEscape {
			w.TypedKey(ev)
			return
		}
		if prev != nil {
			prev(ev)
		}
	})
}

// Close unsubscribes ebus listeners and ALWAYS restores BoostCal.ST_Enable and
// BoostCal.EnableBoostAdap to SRAM if base-boost lock is currently engaged.
func (w *BaseBoostWidget) Close() {
	if w.cfg.ParentWindow != nil {
		if c := w.cfg.ParentWindow.Canvas(); c != nil {
			c.SetOnTypedKey(w.prevOnTypedKey)
		}
	}
	for _, cancel := range w.ebusCancels {
		cancel()
	}
	w.ebusCancels = nil

	w.mu.Lock()
	wasActive := w.auto.Active()
	w.auto.Stop()
	w.mu.Unlock()

	w.session.Disarm()
	if w.lock.NeedsRestore() {
		go w.restoreAfterClose()
	}
	if wasActive && playAutoTuneStopSound != nil {
		go playAutoTuneStopSound()
	}
}

// restoreAfterClose restores normal boost once the window is gone. If that
// fails it tells the operator and offers to retry, until it works or they decline.
func (w *BaseBoostWidget) restoreAfterClose() {
	err := w.RestoreECU()
	if err == nil || w.cfg.ParentWindow == nil {
		return
	}
	fyne.Do(func() {
		dialog.ShowConfirm(
			"Normal Boost Not Restored",
			"Normal boost could not be restored, so the ECU may still be locked to base boost:\n"+err.Error()+
				"\n\nMake sure logging is running, then choose Yes to try again.",
			func(yes bool) {
				if yes {
					go w.restoreAfterClose()
				}
			},
			w.cfg.ParentWindow,
		)
	})
}

// NeedsRestore reports whether the ECU may still hold base-boost lock values.
func (w *BaseBoostWidget) NeedsRestore() bool { return w.lock.NeedsRestore() }

// RestoreECU stops any calibration and restores normal boost, waiting for an
// SRAM sequence in progress. It does nothing if the lock was never written.
func (w *BaseBoostWidget) RestoreECU() error {
	w.mu.Lock()
	w.auto.Stop()
	w.mu.Unlock()
	w.session.Disarm()
	w.refreshWriter()
	return w.lock.Restore()
}

func (w *BaseBoostWidget) refreshWriter() {
	if w.cfg.GetRAMWriter != nil {
		w.session.SetWriter(w.cfg.GetRAMWriter())
	}
}

func (w *BaseBoostWidget) appendConsole(msg string) {
	line := fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), msg)
	w.mu.Lock()
	w.consoleLines = append(w.consoleLines, line)
	if len(w.consoleLines) > 100 {
		w.consoleLines = w.consoleLines[len(w.consoleLines)-100:]
	}
	text := strings.Join(w.consoleLines, "\n")
	w.mu.Unlock()
	if w.consoleLbl != nil {
		fyne.Do(func() { w.consoleLbl.SetText(text) })
	}
}

func (w *BaseBoostWidget) announceVoice(text string) {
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

func (w *BaseBoostWidget) buildUI() {
	w.bannerBg = canvas.NewRectangle(color.NRGBA{R: 45, G: 55, B: 72, A: 255})
	w.bannerBg.CornerRadius = 6
	w.bannerText = canvas.NewText("IDLE — Ready to calibrate base boost (BoostCal.P_LimTab & I_LimTab)", color.White)
	w.bannerText.TextStyle = fyne.TextStyle{Bold: true}
	w.bannerText.TextSize = 14
	banner := container.NewStack(w.bannerBg, container.NewPadded(w.bannerText))

	w.covBg = canvas.NewRectangle(color.NRGBA{R: 28, G: 38, B: 56, A: 255})
	w.covBg.CornerRadius = 8
	w.covBg.SetMinSize(fyne.NewSize(200, 62))
	w.covCaption = canvas.NewText("TARGET RPM COVERAGE", color.NRGBA{R: 150, G: 190, B: 245, A: 255})
	w.covCaption.TextSize = 11
	w.covCaption.Alignment = fyne.TextAlignCenter
	w.covBigText = canvas.NewText("0 / 10 bins", color.White)
	w.covBigText.TextSize = 24
	w.covBigText.TextStyle = fyne.TextStyle{Bold: true}
	w.covBigText.Alignment = fyne.TextAlignCenter
	covBadge := container.NewStack(w.covBg, container.NewPadded(container.NewVBox(w.covCaption, w.covBigText)))

	w.telemetryLbl = widget.NewLabel("Live: waiting for telemetry (use Tune Boost preset with AirComp.LimComp, ST_PPartEnable, ST_IPartEnable)")
	w.telemetryLbl.TextStyle = fyne.TextStyle{Monospace: true}
	w.telemetryLbl.Wrapping = fyne.TextWrapWord

	w.startBtn = widget.NewButtonWithIcon("Start Auto Base-Boost Calibration", theme.MediaPlayIcon(), w.toggleAuto)
	w.startBtn.Importance = widget.HighImportance

	w.finishNowBtn = widget.NewButtonWithIcon("Calibrate, Upload & Restore Now", theme.ConfirmIcon(), w.finishAndUploadNow)
	w.manualLockBt = widget.NewButton("Lock Base Boost (PWM=2%)", w.toggleManualLock)

	loadLogBtn := widget.NewButtonWithIcon("Load CSV Log(s)...", theme.FolderOpenIcon(), w.loadCSVLogs)
	clearBtn := widget.NewButtonWithIcon("Clear Samples", theme.ContentClearIcon(), w.clearSamples)

	w.applyBinBtn = widget.NewButtonWithIcon("Apply to Loaded Bin", theme.DocumentSaveIcon(), w.applyToLoadedBin)
	w.exportBtn = widget.NewButtonWithIcon("Export Patch (JSON)...", theme.UploadIcon(), w.exportPatchJSON)
	w.saveShadowBt = widget.NewButtonWithIcon("Save Shadow .bin...", theme.DocumentSaveIcon(), func() {
		if w.cfg.OnSaveShadow != nil {
			w.cfg.OnSaveShadow(w.session)
		}
	})
	w.revertBtn = widget.NewButtonWithIcon("Revert All to Flash", theme.MediaReplayIcon(), w.revertAll)
	w.revertBtn.Importance = widget.DangerImportance

	// Config inputs
	makeFloatEntry := func(val float64, decimals int, onSet func(float64)) *widget.Entry {
		e := widget.NewEntry()
		e.SetText(strconv.FormatFloat(val, 'f', decimals, 64))
		e.OnChanged = func(s string) {
			if v, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
				w.mu.Lock()
				onSet(v)
				w.mu.Unlock()
				w.recomputeFromCurrentSamples()
			}
		}
		return e
	}
	w.pOffEntry = makeFloatEntry(w.bbCfg.PLimOffsetMgC, 0, func(v float64) { w.bbCfg.PLimOffsetMgC = v })
	w.iOffEntry = makeFloatEntry(w.bbCfg.ILimOffsetMgC, 0, func(v float64) { w.bbCfg.ILimOffsetMgC = v })
	w.minHitsEntry = makeFloatEntry(float64(w.bbCfg.MinSamplesPerBin), 0, func(v float64) {
		if v >= 1 {
			w.bbCfg.MinSamplesPerBin = int(math.Round(v))
		}
	})
	w.minRPMEntry = makeFloatEntry(w.bbCfg.MinRPMToCalibrate, 0, func(v float64) {
		if v >= 1000 && v <= 4500 {
			w.bbCfg.MinRPMToCalibrate = v
		}
	})
	w.minCovEntry = makeFloatEntry(float64(w.bbCfg.MinCoveredBins), 0, func(v float64) {
		if v >= 1 {
			w.bbCfg.MinCoveredBins = int(math.Round(v))
		}
	})
	w.smoothEntry = makeFloatEntry(w.bbCfg.SmoothingPct, 0, func(v float64) {
		if v > 0 && v <= 100 {
			w.bbCfg.SmoothingPct = v
		}
	})
	w.interpCheck = widget.NewCheck("Interpolate Interior Gaps", func(on bool) {
		w.mu.Lock()
		w.bbCfg.InterpolateInteriorGaps = on
		w.mu.Unlock()
		w.recomputeFromCurrentSamples()
	})
	w.interpCheck.SetChecked(w.bbCfg.InterpolateInteriorGaps)

	w.voiceCheck = widget.NewCheck("Voice Alerts", func(on bool) {
		w.mu.Lock()
		w.voiceEnabled = on
		w.mu.Unlock()
	})
	w.voiceCheck.SetChecked(w.voiceEnabled)

	cfgRow := container.NewGridWithColumns(4,
		container.NewBorder(nil, nil, widget.NewLabel("P Offset (mg/c):"), nil, w.pOffEntry),
		container.NewBorder(nil, nil, widget.NewLabel("I Offset (mg/c):"), nil, w.iOffEntry),
		container.NewBorder(nil, nil, widget.NewLabel("Min Hits/Bin:"), nil, w.minHitsEntry),
		container.NewBorder(nil, nil, widget.NewLabel("Auto-Finish Bins:"), nil, w.minCovEntry),
	)
	cfgRow2 := container.NewGridWithColumns(4,
		container.NewBorder(nil, nil, widget.NewLabel("Min RPM Cal:"), nil, w.minRPMEntry),
		container.NewBorder(nil, nil, widget.NewLabel("Smoothing (%):"), nil, w.smoothEntry),
		w.interpCheck,
		w.voiceCheck,
	)

	liveControls := container.NewGridWithColumns(3, w.startBtn, w.finishNowBtn, w.manualLockBt)
	fileControls := container.NewGridWithColumns(6, loadLogBtn, clearBtn, w.applyBinBtn, w.exportBtn, w.saveShadowBt, w.revertBtn)

	safetyNote := widget.NewLabel(
		"Safety: Entering Base Boost writes EnableBoostAdap=0, BoostCal.ST_Enable=0, BoostProt.PWMCalc=20 (2.0% PWM), and ST_PWM2Perc=0 with SRAM readback verify. " +
			"Stop, Auto-Finish, [Esc], Revert, or closing this window always restores original BoostCal.ST_Enable & BoostCal.EnableBoostAdap.",
	)
	safetyNote.Wrapping = fyne.TextWrapWord

	headerLeft := container.NewVBox(
		banner,
		w.telemetryLbl,
		liveControls,
	)
	header := container.NewVBox(
		container.NewBorder(nil, nil, nil, covBadge, headerLeft),
		cfgRow,
		cfgRow2,
		fileControls,
		safetyNote,
		widget.NewSeparator(),
	)

	w.tableLbl = widget.NewLabel("")
	w.tableLbl.TextStyle = fyne.TextStyle{Monospace: true}
	tableScroll := container.NewVScroll(w.tableLbl)

	w.consoleLbl = widget.NewLabel("Base Boost Calibrator ready.")
	w.consoleLbl.TextStyle = fyne.TextStyle{Monospace: true}
	w.consoleLbl.Wrapping = fyne.TextWrapWord
	consoleScroll := container.NewVScroll(w.consoleLbl)
	consoleScroll.SetMinSize(fyne.NewSize(0, 110))

	split := container.NewVSplit(tableScroll, consoleScroll)
	split.Offset = 0.74

	w.content = container.NewBorder(header, nil, nil, nil, split)
}

func (w *BaseBoostWidget) subscribeEbus() {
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
	sub("Boost.SetValue", func(v float64) { w.liveSample.SetValue = v; w.liveSample.HasSetV = true })
	sub("m_Request", func(v float64) {
		if !w.liveSample.HasSetV {
			w.liveSample.SetValue = v
			w.liveSample.HasSetV = true
		}
	})
	sub("Out.X_AccPedal", func(v float64) { w.liveSample.PedalOut = v; w.liveSample.HasPedal = true })
	sub("Out.PWM_BoostCntrl", func(v float64) { w.liveSample.PWMPct = v; w.liveSample.HasPWM = true })
	sub("ActualIn.p_AirInlet", func(v float64) { w.liveSample.PressBar = v; w.liveSample.HasPress = true })
	sub("In.p_AirBefThrottle", func(v float64) { w.liveSample.PBefThrottle = v; w.liveSample.HasPBefThrottle = true })
	sub("ActualIn.T_Engine", func(v float64) { w.liveSample.TEngine = v; w.liveSample.HasTEng = true })
	sub("ActualIn.T_AirInlet", func(v float64) { w.liveSample.TAirInl = v; w.liveSample.HasTAir = true })
	sub("AirComp.LimComp", func(v float64) { w.liveSample.LimComp = v; w.liveSample.HasLimC = true })
	sub("FCut.CutStatus", func(v float64) { w.liveSample.FCut = v })
	sub("IgnProt.fi_Offset", func(v float64) { w.liveSample.IgnOff = v; w.liveSample.HasIgn = true })
	sub("In.X_ActualGear", func(v float64) { w.liveSample.GearCode = int(math.Round(v)); w.liveSample.HasGear = true })
	sub("ECMStat.ST_ActiveAirDem", func(v float64) { w.liveSample.ActiveAirDem = int(math.Round(v)); w.liveSample.HasActiveAirDem = true })
	sub("In.v_Vehicle", func(v float64) { w.liveSample.VehicleSpeed = v; w.liveSample.HasVehicleSpeed = true })
	sub("BoostProt.ST_PPartEnable", func(v float64) { w.liveSample.STPPart = int(math.Round(v)); w.liveSample.HasSTPPart = true })
	sub("BoostProt.ST_IPartEnable", func(v float64) { w.liveSample.STIPart = int(math.Round(v)); w.liveSample.HasSTIPart = true })
	sub("KnkDetAdap.KnkCntCyl.Cyl1", func(v float64) { w.liveSample.KnkCnt[0] = v; w.liveSample.HasKnk = true })
	sub("KnkDetAdap.KnkCntCyl.Cyl2", func(v float64) { w.liveSample.KnkCnt[1] = v; w.liveSample.HasKnk = true })
	sub("KnkDetAdap.KnkCntCyl.Cyl3", func(v float64) { w.liveSample.KnkCnt[2] = v; w.liveSample.HasKnk = true })
	sub("KnkDetAdap.KnkCntCyl.Cyl4", func(v float64) { w.liveSample.KnkCnt[3] = v; w.liveSample.HasKnk = true })

	w.ebusCancels = append(w.ebusCancels, ebus.SubscribeFunc(ebus.TOPIC_FRAME, func(_ float64) {
		now := time.Now()
		var ev *BaseBoostAutoEvent
		var announce string
		var needReassert bool

		w.mu.Lock()
		ls := w.liveSample
		if w.lock.IsEngaged() && ls.HasPWM && ls.PWMPct > w.bbCfg.MaxPWMPct && now.Sub(w.lastReassert) >= time.Second {
			w.lastReassert = now
			needReassert = true
		}
		if w.auto.Active() {
			prevPhase := w.auto.Phase()
			ev = w.auto.OnSample(ls, now)
			newPhase := w.auto.Phase()
			if prevPhase != BaseBoostPullActive && newPhase == BaseBoostPullActive {
				announce = "Pull active"
			} else if prevPhase == BaseBoostPullActive && newPhase == BaseBoostSettling {
				announce = "Pull complete, evaluating base boost"
			}
		}
		w.mu.Unlock()

		if needReassert {
			go func() {
				w.refreshWriter()
				if err := w.lock.ReassertBasePWM(); err != nil {
					w.appendConsole("Watchdog re-assert PWMCalc=20 failed: " + err.Error())
				} else {
					w.appendConsole(fmt.Sprintf("Watchdog: Out.PWM_BoostCntrl=%.1f%% > %.1f%% while locked; re-wrote BoostProt.PWMCalc=20", ls.PWMPct, w.bbCfg.MaxPWMPct))
				}
			}()
		}
		if announce != "" {
			w.announceVoice(announce)
		}
		if ev != nil {
			go w.handleAutoEvent(ev)
		}
		w.updateTelemetryLine(ls)
	}))
}

func (w *BaseBoostWidget) updateTelemetryLine(ls BaseBoostSample) {
	limStr := "n/a"
	if ls.HasLimC {
		limStr = fmt.Sprintf("%.0f", ls.LimComp)
	}
	pStr, iStr := "-", "-"
	if ls.HasSTPPart {
		pStr = strconv.Itoa(ls.STPPart)
	}
	if ls.HasSTIPart {
		iStr = strconv.Itoa(ls.STIPart)
	}
	line := fmt.Sprintf(
		"Live: RPM=%4.0f | MAF=%4.0f | SetV=%4.0f | Pedal=%5.1f%% | PWM=%4.1f%% | P=%4.2fbar | LimComp=%s | ST_P=%s ST_I=%s",
		ls.RPM, ls.MAF, ls.SetValue, ls.PedalOut, ls.PWMPct, ls.PressBar, limStr, pStr, iStr,
	)
	fyne.Do(func() {
		if w.telemetryLbl != nil {
			w.telemetryLbl.SetText(line)
		}
	})
}

func (w *BaseBoostWidget) toggleAuto() {
	w.mu.Lock()
	active := w.auto.Active()
	w.mu.Unlock()
	if active {
		w.stopAndRestore("Auto Base-Boost Calibration stopped by operator.")
		return
	}
	w.startAuto()
}

func (w *BaseBoostWidget) startAuto() {
	if !w.ioBusy.CompareAndSwap(false, true) {
		w.appendConsole("SRAM operation already in progress...")
		return
	}
	w.appendConsole("Engaging Base Boost Lock (EnableBoostAdap=0, ST_Enable=0, PWMCalc=20 [2.0%], ST_PWM2Perc=0)...")
	// Arm here rather than in the goroutine, which could undo an [Esc].
	w.session.Arm()
	go func() {
		defer w.ioBusy.Store(false)
		w.refreshWriter()
		if err := w.lock.Engage(); err != nil {
			w.appendConsole("FAILED to engage Base Boost Lock: " + err.Error())
			if w.cfg.ParentWindow != nil && !w.session.IsDisarmed() {
				fyne.Do(func() { dialog.ShowError(err, w.cfg.ParentWindow) })
			}
			w.refreshUI()
			return
		}
		w.mu.Lock()
		if w.session.IsDisarmed() {
			// Stopped with [Esc] or closed while engaging: the restore is under way.
			w.mu.Unlock()
			return
		}
		w.offlineSamples = nil
		w.loadedLogs = nil
		w.auto.Start(w.bbCfg)
		w.result = ComputeBaseBoostCalibration(w.mapData, nil, w.bbCfg, w.gate)
		w.mu.Unlock()

		w.appendConsole("Base Boost Lock VERIFIED (PWM=2.0%). Perform 1–2 full-throttle pulls across 2000–5800 RPM.")
		if playAutoTuneStartSound != nil {
			go playAutoTuneStartSound()
		}
		w.announceVoice("Base boost calibration started. Boost locked to base pressure. Do a full throttle pull.")
		w.refreshUI()
	}()
}

func (w *BaseBoostWidget) stopAndRestore(reason string) {
	// Disarm first: it aborts an Engage or upload in progress, and the restore is
	// allowed while disarmed. Every start re-arms.
	w.session.Disarm()
	w.mu.Lock()
	wasActive := w.auto.Active()
	w.auto.Stop()
	w.mu.Unlock()

	if reason != "" {
		w.appendConsole(reason)
	}
	if w.lock.NeedsRestore() {
		go func() {
			w.refreshWriter()
			if err := w.lock.Restore(); err != nil {
				w.appendConsole("CRITICAL: Failed to restore BoostCal.ST_Enable=1: " + err.Error())
				if w.cfg.ParentWindow != nil {
					fyne.Do(func() { dialog.ShowError(err, w.cfg.ParentWindow) })
				}
			} else {
				w.appendConsole(fmt.Sprintf("Normal boost RESTORED (%s).", w.lock.RestoredStatusSummary()))
			}
			w.refreshUI()
		}()
	}
	if wasActive {
		if playAutoTuneStopSound != nil {
			go playAutoTuneStopSound()
		}
		w.announceVoice("Base boost calibration stopped. Normal boost restored.")
	}
	w.refreshUI()
}

func (w *BaseBoostWidget) toggleManualLock() {
	if !w.ioBusy.CompareAndSwap(false, true) {
		w.appendConsole("SRAM operation already in progress...")
		return
	}
	restoring := w.lock.NeedsRestore()
	if !restoring {
		w.session.Arm()
	}
	go func() {
		defer w.ioBusy.Store(false)
		w.refreshWriter()
		if restoring {
			if err := w.lock.Restore(); err != nil {
				w.appendConsole("Restore normal boost failed: " + err.Error())
				if w.cfg.ParentWindow != nil {
					fyne.Do(func() { dialog.ShowError(err, w.cfg.ParentWindow) })
				}
			} else {
				w.appendConsole(fmt.Sprintf("Normal boost RESTORED (%s).", w.lock.RestoredStatusSummary()))
			}
			w.refreshUI()
			return
		}
		if err := w.lock.Engage(); err != nil {
			w.appendConsole("Manual Base Boost Lock failed: " + err.Error())
			if w.cfg.ParentWindow != nil && !w.session.IsDisarmed() {
				fyne.Do(func() { dialog.ShowError(err, w.cfg.ParentWindow) })
			}
		} else {
			w.appendConsole("Manual Base Boost Lock ENGAGED (ST_Enable=0, PWMCalc=20 [2.0%]).")
		}
		w.refreshUI()
	}()
}

func (w *BaseBoostWidget) handleAutoEvent(ev *BaseBoostAutoEvent) {
	w.mu.Lock()
	if ev.Generation != w.auto.Generation() {
		w.mu.Unlock()
		return
	}
	md := w.mapData
	cfg := w.bbCfg
	gate := w.gate
	w.mu.Unlock()

	res := ComputeBaseBoostCalibration(md, ev.Samples, cfg, gate)

	w.mu.Lock()
	if ev.Generation != w.auto.Generation() {
		w.mu.Unlock()
		return
	}
	w.result = res
	w.mu.Unlock()

	w.appendConsole(fmt.Sprintf(
		"Pull #%d evaluated: %d valid base-boost samples, %d/%d target RPM bins covered (need %d).",
		ev.PullNumber, res.Rejections.ValidSamples, res.TargetBinsCovered, res.TargetBinsTotal,
		min(res.Config.MinCoveredBins, res.TargetBinsTotal),
	))

	if !res.ReadyToAutoFinish() {
		w.mu.Lock()
		w.auto.ResumeWaiting(ev.Generation)
		w.mu.Unlock()
		w.announceVoice(fmt.Sprintf("%d of %d target bins filled. Do another pull.",
			res.TargetBinsCovered, min(res.Config.MinCoveredBins, res.TargetBinsTotal)))
		w.refreshUI()
		return
	}

	// Enough data collected! Upload calibrated P_LimTab & I_LimTab and restore normal boost.
	if err := w.uploadTablesAndRestore(res, ev.Generation); err != nil {
		w.appendConsole("Auto-finish upload error: " + err.Error())
		if w.lock.NeedsRestore() && w.cfg.ParentWindow != nil {
			fyne.Do(func() { dialog.ShowError(err, w.cfg.ParentWindow) })
		}
		w.mu.Lock()
		w.auto.Stop()
		w.mu.Unlock()
		if playAutoTuneStopSound != nil {
			go playAutoTuneStopSound()
		}
		w.refreshUI()
		return
	}
	w.mu.Lock()
	w.auto.MarkComplete(ev.Generation)
	w.mu.Unlock()
	if playAutoTuneStopSound != nil {
		go playAutoTuneStopSound()
	}
	w.announceVoice("Base boost calibration complete. Normal boost restored.")
	w.refreshUI()
}

func (w *BaseBoostWidget) finishAndUploadNow() {
	if !w.ioBusy.CompareAndSwap(false, true) {
		w.appendConsole("SRAM operation already in progress...")
		return
	}
	w.session.Arm()
	go func() {
		defer w.ioBusy.Store(false)
		w.mu.Lock()
		gen := w.auto.Generation()
		samples := w.activeSamplesLocked()
		md := w.mapData
		cfg := w.bbCfg
		gate := w.gate
		w.mu.Unlock()

		res := ComputeBaseBoostCalibration(md, samples, cfg, gate)
		w.mu.Lock()
		w.result = res
		w.mu.Unlock()

		if res.UpdatedBins == 0 {
			w.appendConsole("No RPM breakpoints met minimum hit count yet; restoring normal boost without modifying P/I tables.")
			w.stopAndRestore("")
			return
		}
		if err := w.uploadTablesAndRestore(res, gen); err != nil {
			w.appendConsole("Upload & restore failed: " + err.Error())
			if w.cfg.ParentWindow != nil {
				fyne.Do(func() { dialog.ShowError(err, w.cfg.ParentWindow) })
			}
			w.refreshUI()
			return
		}
		w.mu.Lock()
		w.auto.MarkComplete(gen)
		w.mu.Unlock()
		w.refreshUI()
	}()
}

// uploadTablesAndRestore never re-arms writes: if the operator has stopped the
// calibration meanwhile, the upload is refused and only the restore runs.
func (w *BaseBoostWidget) uploadTablesAndRestore(res BaseBoostResult, _ uint64) error {
	w.refreshWriter()
	var uploadErr error
	if err := w.session.UploadFloat64sWithBounds("BoostCal.P_LimTab", res.ProposedPLimTab); err != nil {
		uploadErr = fmt.Errorf("upload BoostCal.P_LimTab: %w", err)
	} else if err := w.session.UploadFloat64sWithBounds("BoostCal.I_LimTab", res.ProposedILimTab); err != nil {
		uploadErr = fmt.Errorf("upload BoostCal.I_LimTab: %w", err)
	} else {
		w.appendConsole(fmt.Sprintf("Uploaded calibrated BoostCal.P_LimTab & BoostCal.I_LimTab (%d updated RPM bins) to SRAM & shadow .bin.", res.UpdatedBins))
		if md, err := LoadBaseBoostMapData(w.session.ShadowFW()); err == nil {
			w.mu.Lock()
			w.mapData = md
			w.mu.Unlock()
		}
	}

	// Always restore normal boost regardless of whether P/I upload succeeded!
	if w.lock.NeedsRestore() {
		if rerr := w.lock.Restore(); rerr != nil {
			w.appendConsole("CRITICAL: Failed to restore BoostCal.ST_Enable=1: " + rerr.Error())
			if uploadErr == nil {
				uploadErr = rerr
			}
		} else {
			w.appendConsole(fmt.Sprintf("Normal boost RESTORED (%s).", w.lock.RestoredStatusSummary()))
		}
	}
	return uploadErr
}

func (w *BaseBoostWidget) loadCSVLogs() {
	dir := ""
	if w.cfg.OpenLogDir != nil {
		dir = w.cfg.OpenLogDir()
	}
	widgets.SelectFilesInDir(dir, func(readers []fyne.URIReadCloser) {
		if len(readers) == 0 {
			return
		}
		if w.cfg.RememberLogDir != nil {
			w.cfg.RememberLogDir(readers[0].URI().Path())
		}
		w.mu.Lock()
		nextFileID := len(w.loadedLogs) + 1
		w.mu.Unlock()

		var added []BaseBoostSample
		var addedNames []string
		for _, rc := range readers {
			name := rc.URI().Name()
			rows, err := LoadBaseBoostSamplesFromReader(name, rc, nextFileID)
			_ = rc.Close()
			if err != nil {
				w.appendConsole(fmt.Sprintf("Parse %s failed: %v", name, err))
				continue
			}
			nextFileID++
			added = append(added, rows...)
			addedNames = append(addedNames, name)
		}
		if len(added) == 0 {
			return
		}
		w.mu.Lock()
		w.offlineSamples = append(w.offlineSamples, added...)
		w.loadedLogs = append(w.loadedLogs, addedNames...)
		w.mu.Unlock()
		w.appendConsole(fmt.Sprintf("Loaded %d log(s) (%d rows): %s", len(addedNames), len(added), strings.Join(addedNames, ", ")))
		w.recomputeFromCurrentSamples()
	}, "Log files", "csv", "t7l", "bpl")
}

func (w *BaseBoostWidget) clearSamples() {
	w.mu.Lock()
	w.offlineSamples = nil
	w.loadedLogs = nil
	if !w.auto.Active() {
		w.auto.cumulative = nil
	}
	w.mu.Unlock()
	w.recomputeFromCurrentSamples()
	w.appendConsole("Cleared base-boost samples.")
}

func (w *BaseBoostWidget) activeSamplesLocked() []BaseBoostSample {
	if len(w.offlineSamples) > 0 {
		return w.offlineSamples
	}
	return w.auto.CumulativeSamples()
}

func (w *BaseBoostWidget) recomputeFromCurrentSamples() {
	w.mu.Lock()
	samples := slices.Clone(w.activeSamplesLocked())
	md := w.mapData
	cfg := w.bbCfg
	gate := w.gate
	w.mu.Unlock()

	res := ComputeBaseBoostCalibration(md, samples, cfg, gate)
	w.mu.Lock()
	w.result = res
	w.mu.Unlock()
	w.refreshUI()
}

func (w *BaseBoostWidget) applyToLoadedBin() {
	w.mu.Lock()
	res := w.result
	w.mu.Unlock()
	if res.UpdatedBins == 0 {
		if w.cfg.ParentWindow != nil {
			dialog.ShowInformation("Nothing to Apply", "No RPM breakpoints have been calibrated yet.", w.cfg.ParentWindow)
		}
		return
	}
	if w.cfg.OnApplyToBin == nil {
		return
	}
	if err := w.cfg.OnApplyToBin(res.ProposedPLimTab, res.ProposedILimTab); err != nil {
		w.appendConsole("Apply to loaded bin failed: " + err.Error())
		if w.cfg.ParentWindow != nil {
			dialog.ShowError(err, w.cfg.ParentWindow)
		}
		return
	}
	// Mirror into shadowFW too so shadow_bin stays in sync.
	if fw := w.session.ShadowFW(); fw != nil {
		if pSym := fw.GetByName("BoostCal.P_LimTab"); pSym != nil {
			_ = pSym.SetData(pSym.EncodeFloat64s(res.ProposedPLimTab))
		}
		if iSym := fw.GetByName("BoostCal.I_LimTab"); iSym != nil {
			_ = iSym.SetData(iSym.EncodeFloat64s(res.ProposedILimTab))
		}
		if md, err := LoadBaseBoostMapData(fw); err == nil {
			w.mu.Lock()
			w.mapData = md
			w.mu.Unlock()
		}
	}
	w.appendConsole(fmt.Sprintf("Applied BoostCal.P_LimTab & BoostCal.I_LimTab (%d bins) to loaded binary.", res.UpdatedBins))
	w.recomputeFromCurrentSamples()
}

func (w *BaseBoostWidget) exportPatchJSON() {
	w.mu.Lock()
	res := w.result
	w.mu.Unlock()
	if res.UpdatedBins == 0 {
		if w.cfg.ParentWindow != nil {
			dialog.ShowInformation("Nothing to Export", "No RPM breakpoints have been calibrated yet.", w.cfg.ParentWindow)
		}
		return
	}
	patch, err := BuildBaseBoostPatch(w.session.ShadowFW(), w.cfg.BinFilename, w.session.OriginalBin(), res)
	if err != nil {
		if w.cfg.ParentWindow != nil {
			dialog.ShowError(err, w.cfg.ParentWindow)
		}
		return
	}
	base := strings.TrimSuffix(filepath.Base(w.cfg.BinFilename), filepath.Ext(w.cfg.BinFilename))
	if base == "" {
		base = "t7"
	}
	defaultName := fmt.Sprintf("patch_%s_BaseBoost_%s.json", base, time.Now().Format("20060102_150405"))
	dir := ""
	if w.cfg.ExportPatchDir != nil {
		dir = w.cfg.ExportPatchDir()
	}
	widgets.SaveFileInDir(dir, func(dst string) {
		if w.cfg.RememberPatchDir != nil {
			w.cfg.RememberPatchDir(dst)
		}
		raw, err := json.MarshalIndent(patch, "", "  ")
		if err != nil {
			w.appendConsole("Marshal patch failed: " + err.Error())
			return
		}
		if err := os.WriteFile(dst, raw, 0o644); err != nil {
			w.appendConsole("Write patch failed: " + err.Error())
			return
		}
		w.appendConsole("Exported Base Boost patch to " + dst)
		if w.cfg.ParentWindow != nil {
			dialog.ShowInformation("Patch Exported", "Saved Base Boost tuning patch:\n"+dst, w.cfg.ParentWindow)
		}
	}, "JSON patch", "json", defaultName)
}

func (w *BaseBoostWidget) revertAll() {
	if !w.ioBusy.CompareAndSwap(false, true) {
		w.appendConsole("SRAM operation already in progress...")
		return
	}
	w.mu.Lock()
	w.auto.Stop()
	w.mu.Unlock()

	go func() {
		defer w.ioBusy.Store(false)
		w.refreshWriter()
		var errs []string
		if w.lock.NeedsRestore() {
			if err := w.lock.Restore(); err != nil {
				errs = append(errs, err.Error())
			}
		}
		if err := w.session.RevertAllToFlash(); err != nil {
			errs = append(errs, err.Error())
		}
		if md, err := LoadBaseBoostMapData(w.session.ShadowFW()); err == nil {
			w.mu.Lock()
			w.mapData = md
			w.mu.Unlock()
		}
		if len(errs) > 0 {
			w.appendConsole("Revert errors: " + strings.Join(errs, "; "))
		} else {
			w.appendConsole("Reverted all modified maps to original flash bytes and restored normal boost.")
		}
		w.recomputeFromCurrentSamples()
	}()
}

func (w *BaseBoostWidget) refreshUI() {
	w.mu.Lock()
	phase := w.auto.Phase()
	active := w.auto.Active()
	locked := w.lock.IsEngaged()
	res := w.result
	w.mu.Unlock()

	reqBins := min(res.Config.MinCoveredBins, res.TargetBinsTotal)
	covText := fmt.Sprintf("%d / %d bins", res.TargetBinsCovered, reqBins)

	var bannerTxt string
	var bannerCol color.NRGBA
	switch {
	case phase == BaseBoostPullActive:
		bannerTxt = "PULL ACTIVE — LOCKED TO BASE BOOST (PWM=2.0%) — Hold WOT through RPM sweep"
		bannerCol = color.NRGBA{R: 30, G: 110, B: 200, A: 255}
	case phase == BaseBoostSettling:
		bannerTxt = "SETTLING — Evaluating base-boost RPM coverage..."
		bannerCol = color.NRGBA{R: 170, G: 120, B: 20, A: 255}
	case phase == BaseBoostUploading:
		bannerTxt = "UPLOADING BoostCal.P_LimTab & I_LimTab and RESTORING normal boost..."
		bannerCol = color.NRGBA{R: 140, G: 90, B: 20, A: 255}
	case phase == BaseBoostWaitingPull || locked:
		bannerTxt = "BASE BOOST LOCKED (ST_Enable=0, PWM=2.0%) — Perform WOT pull (2000→5800 RPM) | [Esc] to restore"
		bannerCol = color.NRGBA{R: 185, G: 65, B: 30, A: 255}
	case phase == BaseBoostComplete:
		bannerTxt = fmt.Sprintf("COMPLETE — Calibrated %d RPM bins & restored normal boost (ST_Enable=1)", res.UpdatedBins)
		bannerCol = color.NRGBA{R: 30, G: 135, B: 75, A: 255}
	default:
		bannerTxt = "IDLE — Ready to calibrate base boost (Live SRAM or Load CSV Log)"
		bannerCol = color.NRGBA{R: 45, G: 55, B: 72, A: 255}
	}

	report := FormatBaseBoostReport(res)

	fyne.Do(func() {
		w.bannerBg.FillColor = bannerCol
		w.bannerBg.Refresh()
		w.bannerText.Text = bannerTxt
		w.bannerText.Refresh()

		w.covBigText.Text = covText
		if res.ReadyToAutoFinish() {
			w.covBigText.Color = color.NRGBA{R: 110, G: 240, B: 140, A: 255}
		} else {
			w.covBigText.Color = color.White
		}
		w.covBigText.Refresh()

		if active {
			w.startBtn.SetText("Stop & Restore Normal Boost")
			w.startBtn.Importance = widget.DangerImportance
		} else {
			w.startBtn.SetText("Start Auto Base-Boost Calibration")
			w.startBtn.Importance = widget.HighImportance
		}
		w.startBtn.Refresh()

		if locked {
			w.manualLockBt.SetText("Unlock / Restore Normal Boost")
			w.manualLockBt.Importance = widget.WarningImportance
		} else {
			w.manualLockBt.SetText("Lock Base Boost (PWM=2%)")
			w.manualLockBt.Importance = widget.MediumImportance
		}
		w.manualLockBt.Refresh()

		w.tableLbl.SetText(report)
	})
}
