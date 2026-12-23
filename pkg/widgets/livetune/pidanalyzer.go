package livetune

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/logfile"
	"github.com/roffe/txlogger/pkg/tuningpack"
)

// DefaultPIDXSP and DefaultPIDYSP match the standard Trionic 7 7x7 PID axes
// (BoostCal.PIDXSP in mg/c LoadDiff = SetValue - mAir, BoostCal.PIDYSP in RPM).
var (
	DefaultPIDXSP = []float64{-200, -100, -50, 0, 30, 100, 200}
	DefaultPIDYSP = []float64{1000, 1600, 2000, 3000, 4000, 5000, 6000}
)

// StockAero15TDMap is Saab's factory 55569105-Aero BoostCal.DMap (7x7 row-major,
// row 0 = 1000 RPM .. row 6 = 6000 RPM, cols = [-200,-100,-50,0,30,100,200]).
// Used as a proven TD04HL-15T shaping template when seeding DMap approach
// braking from an all-zero map.
var StockAero15TDMap = []float64{
	0, 0, 0, 0, 0, 0, 0, // 1000 RPM
	0, 0, 0, 0, 0, 0, 0, // 1600 RPM
	0, 0, 0, 0, 0, 0, 0, // 2000 RPM
	0, 0, 0, 0, 0, 0, 0, // 3000 RPM
	0, 0, 0, 0, 55, 177, 33, // 4000 RPM
	0, 0, 0, 0, 55, 200, 33, // 5000 RPM
	0, 0, 0, 0, 55, 88, 22, // 6000 RPM
}

// StockAero15TPMap is Saab's factory 55569105-Aero BoostCal.PMap (7x7 row-major)
// used for reference diagnostics and safe lower-bound guidance.
var StockAero15TPMap = []float64{
	100, 50, 25, 0, 25, 50, 100, // 1000 RPM
	100, 50, 25, 0, 25, 50, 100, // 1600 RPM
	100, 50, 25, 0, 25, 50, 100, // 2000 RPM
	100, 50, 25, 0, 15, 25, 45, // 3000 RPM
	100, 50, 25, 0, 15, 20, 35, // 4000 RPM
	100, 50, 25, 0, 15, 20, 35, // 5000 RPM
	100, 50, 25, 0, 15, 20, 35, // 6000 RPM
}

// StockAero15TIMap is Saab's factory 55569105-Aero BoostCal.IMap (7x7 row-major).
var StockAero15TIMap = []float64{
	5, 15, 10, 5, 0, 0, 0, // 1000 RPM
	5, 15, 30, 5, 1, 0, 0, // 1600 RPM
	20, 35, 30, 5, 15, 1, 0, // 2000 RPM
	20, 35, 30, 5, 15, 8, 3, // 3000 RPM
	20, 35, 30, 13, 35, 20, 5, // 4000 RPM
	20, 35, 30, 13, 35, 20, 5, // 5000 RPM
	20, 35, 30, 7, 10, 15, 5, // 6000 RPM
}

// PIDMapData holds the Trionic 7 boost PID tables and supporting limits loaded
// from the active firmware binary.
type PIDMapData struct {
	PIDXSP       []float64 // BoostCal.PIDXSP (7 LoadDiff mg/c breakpoints)
	PIDYSP       []float64 // BoostCal.PIDYSP (7 RPM breakpoints)
	PMap         []float64 // BoostCal.PMap (rows x cols, CF=1)
	IMap         []float64 // BoostCal.IMap (rows x cols, CF=1)
	DMap         []float64 // BoostCal.DMap (rows x cols, CF=1)
	FilterFactor float64   // BoostCal.FilterFactor (default 10)
	IFacMax      float64   // BoostCal.IFacMax (raw 0.1% PWM tenths, default 350)
	NEngSP       []float64 // Optional BoostCal.n_EngSP for P_LimTab fallback
	PLimTab      []float64 // Optional BoostCal.P_LimTab
	ILimTab      []float64 // Optional BoostCal.I_LimTab
	EnableAdap   int       // BoostCal.EnableBoostAdap (0 or 1)
	HasAdapFlag  bool
}

// Cols returns the number of LoadDiff columns (normally 7).
func (m *PIDMapData) Cols() int {
	if m == nil {
		return 0
	}
	return len(m.PIDXSP)
}

// Rows returns the number of RPM rows (normally 7).
func (m *PIDMapData) Rows() int {
	if m == nil {
		return 0
	}
	return len(m.PIDYSP)
}

// LoadPIDMapData reads BoostCal.PIDXSP, PIDYSP, PMap, IMap, DMap (and optional
// FilterFactor, IFacMax, P_LimTab, I_LimTab, EnableBoostAdap) from fw.
func LoadPIDMapData(fw symbol.FirmwareFile) (*PIDMapData, error) {
	if fw == nil {
		return nil, fmt.Errorf("no binary loaded")
	}
	xSym := fw.GetByName("BoostCal.PIDXSP")
	ySym := fw.GetByName("BoostCal.PIDYSP")
	pSym := fw.GetByName("BoostCal.PMap")
	iSym := fw.GetByName("BoostCal.IMap")
	dSym := fw.GetByName("BoostCal.DMap")
	if xSym == nil || ySym == nil || pSym == nil || iSym == nil || dSym == nil {
		return nil, fmt.Errorf("binary missing required BoostCal PID symbols (PIDXSP/PIDYSP/PMap/IMap/DMap)")
	}
	xAxis := slices.Clone(xSym.Float64s())
	yAxis := slices.Clone(ySym.Float64s())
	pVals := slices.Clone(pSym.Float64s())
	iVals := slices.Clone(iSym.Float64s())
	dVals := slices.Clone(dSym.Float64s())
	wantLen := len(xAxis) * len(yAxis)
	if wantLen == 0 || len(pVals) != wantLen || len(iVals) != wantLen || len(dVals) != wantLen {
		return nil, fmt.Errorf("BoostCal PID dimension mismatch (%dx%d=%d, P=%d, I=%d, D=%d)",
			len(yAxis), len(xAxis), wantLen, len(pVals), len(iVals), len(dVals))
	}
	md := &PIDMapData{
		PIDXSP:       xAxis,
		PIDYSP:       yAxis,
		PMap:         pVals,
		IMap:         iVals,
		DMap:         dVals,
		FilterFactor: 10,
		IFacMax:      350,
	}
	if s := fw.GetByName("BoostCal.FilterFactor"); s != nil {
		if v := s.Float64s(); len(v) > 0 && v[0] >= 0 {
			md.FilterFactor = v[0]
		}
	}
	if s := fw.GetByName("BoostCal.IFacMax"); s != nil {
		if v := s.Float64s(); len(v) > 0 && v[0] > 0 {
			md.IFacMax = v[0]
		}
	}
	if s := fw.GetByName("BoostCal.n_EngSP"); s != nil {
		md.NEngSP = slices.Clone(s.Float64s())
	}
	if s := fw.GetByName("BoostCal.P_LimTab"); s != nil {
		md.PLimTab = slices.Clone(s.Float64s())
	}
	if s := fw.GetByName("BoostCal.I_LimTab"); s != nil {
		md.ILimTab = slices.Clone(s.Float64s())
	}
	if s := fw.GetByName("BoostCal.EnableBoostAdap"); s != nil {
		if v := s.Float64s(); len(v) > 0 {
			md.EnableAdap = int(math.Round(v[0]))
			md.HasAdapFlag = true
		}
	}
	return md, nil
}

// PIDAnalyzerConfig controls boost-pull detection, RegMap-readiness warnings,
// and bounded PMap/IMap/DMap recommendations.
type PIDAnalyzerConfig struct {
	MinPedalPct          float64 // Minimum Out.X_AccPedal (%) for WOT pull (default 80)
	MinTargetMgC         float64 // Minimum Boost.SetValue (mg/c) for active boost pull (default 850)
	MinRPM               float64 // Minimum RPM during pull (default 1500)
	MinTEngineC          float64 // Minimum coolant temp when logged (default 70)
	MinPullDurationSec   float64 // Minimum continuous WOT boost pull duration (default 0.70 s)
	MinPullSamples       int     // Minimum samples per pull (default 8)
	OnTargetBandMgC      float64 // ±mg/c around SetValue considered on target (default 30)
	OvershootThreshMgC   float64 // Peak overshoot above which damping triggers (default 35)
	SlowRecoverySec      float64 // Overshoot duration above which negative P/I unwind boosts (default 0.55 s)
	OscDeadbandMgC       float64 // Hysteresis deadband (±mg/c) for counting zero-crossings (default 20)
	HuntingMinCrossings  int     // Minimum zero-crossings to flag hunting (default 2)
	HuntingMinSwingMgC   float64 // Minimum peak-to-peak swing after first arrival for hunting (default 45)
	SluggishThreshMgC    float64 // Median positive steady LoadDiff threshold for sluggishness (default 35)
	MaxRegMapIFacWarnPct float64 // Median steady |IFac| (% PWM) above which RegMap readiness warns (default 4.0%)
	Smoothing            float64 // Scaling factor 0..1 applied to proposed deltas (default 0.50)
	MaxStepPct           float64 // Max relative single-pass adjustment per cell (default 25%)
	MaxAbsDeltaP         float64 // Max integer delta per pass for PMap (default 15)
	MaxAbsDeltaI         float64 // Max integer delta per pass for IMap (default 6)
	MaxAbsDeltaD         float64 // Max integer delta per pass for DMap (default 60)
	AllowDMapBraking     bool    // Allow seeding/adjusting positive-side DMap braking at >=3000 RPM (default true)
	ExcludeKnockedPulls  bool    // Exclude knocked pulls completely (even false still blocks positive P/I increases)
	ExcludeSlipOrLimited bool    // Exclude slip-detected or torque-limiter clipped pulls from PID fitting
	KnockThresholdDeg    float64 // IgnProt.fi_Offset retard threshold (default -0.5 deg)
}

// DefaultPIDAnalyzerConfig returns safe, street-tested defaults for T7 Boost PID analysis.
func DefaultPIDAnalyzerConfig() PIDAnalyzerConfig {
	return PIDAnalyzerConfig{
		MinPedalPct:          95.0,
		MinTargetMgC:         850.0,
		MinRPM:               1500.0,
		MinTEngineC:          70.0,
		MinPullDurationSec:   0.70,
		MinPullSamples:       8,
		OnTargetBandMgC:      30.0,
		OvershootThreshMgC:   35.0,
		SlowRecoverySec:      0.55,
		OscDeadbandMgC:       20.0,
		HuntingMinCrossings:  2,
		HuntingMinSwingMgC:   45.0,
		SluggishThreshMgC:    35.0,
		MaxRegMapIFacWarnPct: 4.0,
		Smoothing:            0.50,
		MaxStepPct:           25.0,
		MaxAbsDeltaP:         15.0,
		MaxAbsDeltaI:         6.0,
		MaxAbsDeltaD:         60.0,
		AllowDMapBraking:     true,
		ExcludeKnockedPulls:  false,
		ExcludeSlipOrLimited: true,
		KnockThresholdDeg:    -0.5,
	}
}

// Normalized clamps configuration parameters to sensible safe ranges.
func (c PIDAnalyzerConfig) Normalized() PIDAnalyzerConfig {
	d := DefaultPIDAnalyzerConfig()
	if c.MinPedalPct <= 0 || c.MinPedalPct > 100 {
		c.MinPedalPct = d.MinPedalPct
	}
	if c.MinTargetMgC <= 0 {
		c.MinTargetMgC = d.MinTargetMgC
	}
	if c.MinRPM <= 0 {
		c.MinRPM = d.MinRPM
	}
	if c.MinPullDurationSec <= 0 {
		c.MinPullDurationSec = d.MinPullDurationSec
	}
	if c.MinPullSamples < 4 {
		c.MinPullSamples = d.MinPullSamples
	}
	if c.OnTargetBandMgC <= 0 {
		c.OnTargetBandMgC = d.OnTargetBandMgC
	}
	if c.OvershootThreshMgC <= 0 {
		c.OvershootThreshMgC = d.OvershootThreshMgC
	}
	if c.SlowRecoverySec <= 0 {
		c.SlowRecoverySec = d.SlowRecoverySec
	}
	if c.OscDeadbandMgC <= 0 {
		c.OscDeadbandMgC = d.OscDeadbandMgC
	}
	if c.HuntingMinCrossings < 1 {
		c.HuntingMinCrossings = d.HuntingMinCrossings
	}
	if c.HuntingMinSwingMgC <= 0 {
		c.HuntingMinSwingMgC = d.HuntingMinSwingMgC
	}
	if c.SluggishThreshMgC <= 0 {
		c.SluggishThreshMgC = d.SluggishThreshMgC
	}
	if c.MaxRegMapIFacWarnPct <= 0 {
		c.MaxRegMapIFacWarnPct = d.MaxRegMapIFacWarnPct
	}
	if c.Smoothing < 0 {
		c.Smoothing = 0
	} else if c.Smoothing > 1 {
		c.Smoothing = 1
	}
	if c.MaxStepPct <= 0 || c.MaxStepPct > 100 {
		c.MaxStepPct = d.MaxStepPct
	}
	if c.MaxAbsDeltaP <= 0 {
		c.MaxAbsDeltaP = d.MaxAbsDeltaP
	}
	if c.MaxAbsDeltaI <= 0 {
		c.MaxAbsDeltaI = d.MaxAbsDeltaI
	}
	if c.MaxAbsDeltaD <= 0 {
		c.MaxAbsDeltaD = d.MaxAbsDeltaD
	}
	if c.KnockThresholdDeg >= 0 {
		c.KnockThresholdDeg = d.KnockThresholdDeg
	}
	return c
}

// PIDLogSample represents one chronological telemetry frame from a boost log.
type PIDLogSample struct {
	TimeSec  float64
	FileID   int
	Filename string

	RPM      float64
	MAFBoost float64 // MAF.m_AirInletBoost (fallback MAF.m_AirInlet)
	SetValue float64 // Boost.SetValue (fallback m_Request / AirMassMast.m_Request)
	HasSetV  bool
	PedalOut float64 // Out.X_AccPedal (%)
	HasPedal bool

	PWMPct         float64 // Out.PWM_BoostCntrl (%)
	HasPWM         bool
	RegConValue    float64 // BoostProt.RegConValue (raw 0.1% tenths)
	HasRegCon      bool
	PFac           float64 // BoostProt.PFac (raw 0.1% tenths)
	HasPFac        bool
	IFac           float64 // BoostProt.IFac (raw 0.1% tenths)
	HasIFac        bool
	DFac           float64 // BoostProt.DFac (raw 0.1% tenths)
	HasDFac        bool
	OffsetHighAlt  float64 // BoostProt.OffsetHighAlt (raw 0.1% tenths)
	OffsetTemp     float64 // BoostProt.OffsetTemp (raw 0.1% tenths)
	PWME85Adj      float64 // BoostProt.pwm_E85adj (raw 0.1% tenths)
	BoostAdap      float64 // BoostAdap.Adaption (raw 0.1% tenths)
	NoiseReduction float64 // BoostProt.NoiseReduction (raw 0.1% tenths)

	PressBar float64 // ActualIn.p_AirInlet (bar abs)
	HasPress bool
	TEngine  float64 // ActualIn.T_Engine (°C)
	HasTEng  bool
	TAirInl  float64 // ActualIn.T_AirInlet (°C)
	HasTAir  bool
	FCut     float64 // FCut.CutStatus

	IgnOff float64 // IgnProt.fi_Offset (°)
	HasIgn bool
	KnkCnt [4]float64
	HasKnk bool

	GearCode        int
	HasGear         bool
	ActiveAirDem    int
	HasActiveAirDem bool

	STPPart         int
	HasSTPPart      bool
	STIPart         int
	HasSTIPart      bool
	AirMasterStatus int
	HasAirMaster    bool
}

// LoadPIDSamplesFromReader parses a txlogger CSV/T7L/BPL log into chronological
// PIDLogSample records tagged with fileID and filename.
func LoadPIDSamplesFromReader(name string, r io.Reader, fileID int) ([]PIDLogSample, error) {
	lf, err := logfile.Open(name, r)
	if err != nil {
		return nil, err
	}
	defer lf.Close()

	n := lf.Len()
	out := make([]PIDLogSample, 0, n)
	baseName := filepath.Base(name)
	var t0 float64
	hasT0 := false

	getFirst := func(rec logfile.Record, names ...string) (float64, bool) {
		for _, k := range names {
			if v, ok := rec.Value(k); ok && !math.IsNaN(v) {
				return v, true
			}
		}
		return 0, false
	}

	for i := 0; i < n; i++ {
		rec := lf.RecordAt(i)
		ts := float64(rec.Time.UnixMilli()) / 1000.0
		if !hasT0 {
			t0 = ts
			hasT0 = true
		}
		s := PIDLogSample{
			TimeSec:  ts - t0,
			FileID:   fileID,
			Filename: baseName,
		}
		s.RPM, _ = getFirst(rec, "ActualIn.n_Engine", "In.n_Engine")
		s.MAFBoost, _ = getFirst(rec, "MAF.m_AirInletBoost", "MAF.m_AirInlet")
		s.SetValue, s.HasSetV = getFirst(rec, "Boost.SetValue", "m_Request", "AirMassMast.m_Request")
		s.PedalOut, s.HasPedal = getFirst(rec, "Out.X_AccPedal", "ActualIn.X_AccPedal")
		s.PWMPct, s.HasPWM = getFirst(rec, "Out.PWM_BoostCntrl")
		s.RegConValue, s.HasRegCon = getFirst(rec, "BoostProt.RegConValue")
		s.PFac, s.HasPFac = getFirst(rec, "BoostProt.PFac")
		s.IFac, s.HasIFac = getFirst(rec, "BoostProt.IFac")
		s.DFac, s.HasDFac = getFirst(rec, "BoostProt.DFac")
		s.OffsetHighAlt, _ = getFirst(rec, "BoostProt.OffsetHighAlt")
		s.OffsetTemp, _ = getFirst(rec, "BoostProt.OffsetTemp")
		s.PWME85Adj, _ = getFirst(rec, "BoostProt.pwm_E85adj")
		s.BoostAdap, _ = getFirst(rec, "BoostAdap.Adaption")
		s.NoiseReduction, _ = getFirst(rec, "BoostProt.NoiseReduction")
		s.PressBar, s.HasPress = getFirst(rec, "ActualIn.p_AirInlet", "In.p_AirInlet")
		s.TEngine, s.HasTEng = getFirst(rec, "ActualIn.T_Engine", "In.T_Engine")
		s.TAirInl, s.HasTAir = getFirst(rec, "ActualIn.T_AirInlet", "In.T_AirInlet")
		s.FCut, _ = getFirst(rec, "FCut.CutStatus")
		s.IgnOff, s.HasIgn = getFirst(rec, "IgnProt.fi_Offset")
		if v, ok := getFirst(rec, "In.X_ActualGear"); ok {
			s.GearCode = int(math.Round(v))
			s.HasGear = true
		}
		if v, ok := getFirst(rec, "ECMStat.ST_ActiveAirDem"); ok {
			s.ActiveAirDem = int(math.Round(v))
			s.HasActiveAirDem = true
		}
		if v, ok := getFirst(rec, "BoostProt.ST_PPartEnable"); ok {
			s.STPPart = int(math.Round(v))
			s.HasSTPPart = true
		}
		if v, ok := getFirst(rec, "BoostProt.ST_IPartEnable"); ok {
			s.STIPart = int(math.Round(v))
			s.HasSTIPart = true
		}
		if v, ok := getFirst(rec, "Boost.AirMasterStatus"); ok {
			s.AirMasterStatus = int(math.Round(v))
			s.HasAirMaster = true
		}
		var hasAnyKnk bool
		for c := 0; c < 4; c++ {
			col := fmt.Sprintf("KnkDetAdap.KnkCntCyl.Cyl%d", c+1)
			if v, ok := getFirst(rec, col); ok {
				s.KnkCnt[c] = v
				hasAnyKnk = true
			}
		}
		s.HasKnk = hasAnyKnk
		out = append(out, s)
	}
	return out, nil
}

// LoadPIDSamplesFromFile opens path on disk and parses it into PIDLogSamples.
func LoadPIDSamplesFromFile(path string, fileID int) ([]PIDLogSample, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return LoadPIDSamplesFromReader(path, f, fileID)
}

// BoostPullEvent captures control-loop performance metrics for one detected
// WOT boost pull segment.
type BoostPullEvent struct {
	ID                     int
	FileID                 int
	Filename               string
	StartSec               float64
	EndSec                 float64
	DurationSec            float64
	SampleCount            int
	RPMStart               float64
	RPMEnd                 float64
	RPMAtPeakOvershoot     float64
	TargetMedianMgC        float64
	TargetMaxMgC           float64
	RiseTimeSec            float64
	ReachedTarget          bool
	PeakOvershootMgC       float64 // max(mAir - SetValue), >= 0
	PeakOvershootPct       float64
	OvershootDurSec        float64
	ApproachSlopeMgCPerSec float64 // min d(LoadDiff)/dt (negative = fast rising mAir)
	PeakApproachPFacPct    float64 // max PFac/10 (%) during approach before peak
	PeakOvershootDFacPct   float64 // min DFac/10 (%) during approach/peak (negative = braking)
	OscCrossings           int
	OscPeakToPeakMgC       float64
	Hunting                bool
	SettlingTimeSec        float64
	Settled                bool
	SteadyLoadDiffMgC      float64 // median(SetValue - mAir) after arrival / steady window
	HasSteadyLoadDiff      bool
	SteadyIFacPct          float64 // median(IFac/10) (%) during steady window
	HasSteadyIFac          bool
	RegMapBiasWarn         bool
	KnockDetected          bool
	KnockReason            string
	GearStatus             GateDecision
	GearDetail             string
	Excluded               bool
	ExcludeReason          string
	Classification         string // CLEAN | OVERSHOOT | HUNTING | SLUGGISH | REGMAP_DEFICIT | EXCLUDED
}

// PIDRowDiag aggregates boost-control behavior and recommendations for one
// BoostCal.PIDYSP RPM row.
type PIDRowDiag struct {
	RowIdx                 int
	RPM                    float64
	PullHits               int
	SampleCount            int
	OvershootPulls         int
	HuntingPulls           int
	SluggishPulls          int
	RegMapDeficitPulls     int
	KnockPulls             int
	MedianOvershootMgC     float64
	MaxOvershootMgC        float64
	MedianOvershootDurSec  float64
	MedianApproachSlope    float64
	MedianSteadyLoadDiff   float64
	MedianSteadyIFacPct    float64
	HasSteadyIFac          bool
	RegMapWarn             bool
	Diagnosis              string
	Notes                  []string
}

// PIDAnalysisResult holds the full diagnostic report and bounded PMap/IMap/DMap
// proposals produced by AnalyzeBoostPID.
type PIDAnalysisResult struct {
	Config            PIDAnalyzerConfig
	PIDXSP            []float64
	PIDYSP            []float64
	CurrentPMap       []float64
	ProposedPMap      []float64
	DeltaPMap         []float64
	CurrentIMap       []float64
	ProposedIMap      []float64
	DeltaIMap         []float64
	CurrentDMap       []float64
	ProposedDMap      []float64
	DeltaDMap         []float64
	CellHits          []int // total active pull hits per (row, col)
	UpdatedPCells     int
	UpdatedICells     int
	UpdatedDCells     int
	TotalSamples      int
	TotalPulls        int
	ValidPulls        int
	ExcludedPulls     int
	Pulls             []BoostPullEvent
	Rows              []PIDRowDiag
	Warnings          []string
	HasIFacColumn     bool
	HasPFacColumn     bool
	HasDFacColumn     bool
	HasSTPPartColumn  bool
	HasSTIPartColumn  bool
	HasGearColumn     bool
}

// TotalUpdatedCells returns the combined count of modified cells across P, I, and D maps.
func (r PIDAnalysisResult) TotalUpdatedCells() int {
	return r.UpdatedPCells + r.UpdatedICells + r.UpdatedDCells
}

// AnalyzeBoostPID segments chronological boost logs into clean WOT pull events,
// evaluates rise time, overshoot, oscillation/hunting, and RegMap readiness per
// pull and per PIDYSP RPM row, and proposes conservative, safety-bounded updates
// to BoostCal.PMap, BoostCal.IMap, and BoostCal.DMap.
func AnalyzeBoostPID(
	md *PIDMapData,
	samples []PIDLogSample,
	cfg PIDAnalyzerConfig,
	gate GearGateConfig,
) PIDAnalysisResult {
	cfg = cfg.Normalized()
	res := PIDAnalysisResult{
		Config:       cfg,
		TotalSamples: len(samples),
	}
	if md == nil || md.Cols() == 0 || md.Rows() == 0 {
		res.Warnings = append(res.Warnings, "No BoostCal PID maps loaded.")
		return res
	}
	cols, rows := md.Cols(), md.Rows()
	nCells := rows * cols

	res.PIDXSP = slices.Clone(md.PIDXSP)
	res.PIDYSP = slices.Clone(md.PIDYSP)
	res.CurrentPMap = slices.Clone(md.PMap)
	res.ProposedPMap = slices.Clone(md.PMap)
	res.DeltaPMap = make([]float64, nCells)
	res.CurrentIMap = slices.Clone(md.IMap)
	res.ProposedIMap = slices.Clone(md.IMap)
	res.DeltaIMap = make([]float64, nCells)
	res.CurrentDMap = slices.Clone(md.DMap)
	res.ProposedDMap = slices.Clone(md.DMap)
	res.DeltaDMap = make([]float64, nCells)
	res.CellHits = make([]int, nCells)
	res.Rows = make([]PIDRowDiag, rows)
	for r := 0; r < rows; r++ {
		res.Rows[r] = PIDRowDiag{RowIdx: r, RPM: md.PIDYSP[r], Diagnosis: "NO DATA"}
	}

	if md.HasAdapFlag && md.EnableAdap != 0 {
		res.Warnings = append(res.Warnings, "Loaded binary has BoostCal.EnableBoostAdap = 1; disable boost adaptation (0) while dialing RegMap/PID so adaptation does not fight your changes.")
	}

	// Detect optional column availability across loaded samples (refined to
	// pull samples below once pulls are segmented).
	for _, s := range samples {
		if s.HasSTPPart {
			res.HasSTPPartColumn = true
		}
		if s.HasSTIPart {
			res.HasSTIPartColumn = true
		}
	}
	if len(samples) == 0 {
		return res
	}

	// Precompute per-sample knock counter increments (isolated per FileID).
	knkInc := make([]bool, len(samples))
	for i := 1; i < len(samples); i++ {
		if samples[i].FileID != samples[i-1].FileID || !samples[i].HasKnk || !samples[i-1].HasKnk {
			continue
		}
		for c := 0; c < 4; c++ {
			if samples[i].KnkCnt[c] > samples[i-1].KnkCnt[c] {
				knkInc[i] = true
				break
			}
		}
	}

	// Segment continuous WOT boost pulls per FileID.
	type rawSegment struct {
		startIdx int
		endIdx   int // inclusive
	}
	var segs []rawSegment
	inSeg := false
	segStart := 0
	for i := 0; i < len(samples); i++ {
		s := samples[i]
		// File boundary always closes an open segment.
		if inSeg && s.FileID != samples[i-1].FileID {
			segs = append(segs, rawSegment{startIdx: segStart, endIdx: i - 1})
			inSeg = false
		}
		// Break if time jumps backward or gap > 0.75 s inside a file.
		if inSeg && (s.TimeSec < samples[i-1].TimeSec || s.TimeSec-samples[i-1].TimeSec > 0.75) {
			segs = append(segs, rawSegment{startIdx: segStart, endIdx: i - 1})
			inSeg = false
		}

		active := isPIDActivePullSample(s, md, cfg)
		if active {
			if !inSeg {
				inSeg = true
				segStart = i
			}
		} else if inSeg {
			segs = append(segs, rawSegment{startIdx: segStart, endIdx: i - 1})
			inSeg = false
		}
	}
	if inSeg {
		segs = append(segs, rawSegment{startIdx: segStart, endIdx: len(samples) - 1})
	}

	// Per-RPM-row accumulators across all valid (non-excluded) pulls.
	type rowAccum struct {
		pullSeen         map[int]bool
		overshootPulls   map[int]bool
		huntingPulls     map[int]bool
		sluggishPulls    map[int]bool
		regDeficitPulls  map[int]bool
		knockPulls       map[int]bool
		overshoots       []float64
		overshootDurs    []float64
		approachSlopes   []float64
		steadyLoadDiffs  []float64
		steadyIFacs      []float64
		approachColHits  []int // col hits during approach before overshoot
		overshootColHits []int // col hits during overshoot
		huntingColHits   []int // col hits during hunting
		sluggishColHits  []int // col hits during sluggish creep
	}
	acc := make([]rowAccum, rows)
	for r := 0; r < rows; r++ {
		acc[r] = rowAccum{
			pullSeen:         make(map[int]bool),
			overshootPulls:   make(map[int]bool),
			huntingPulls:     make(map[int]bool),
			sluggishPulls:    make(map[int]bool),
			regDeficitPulls:  make(map[int]bool),
			knockPulls:       make(map[int]bool),
			approachColHits:  make([]int, cols),
			overshootColHits: make([]int, cols),
			huntingColHits:   make([]int, cols),
			sluggishColHits:  make([]int, cols),
		}
	}

	pullID := 0
	for _, seg := range segs {
		segSamples := samples[seg.startIdx : seg.endIdx+1]
		if len(segSamples) < cfg.MinPullSamples {
			continue
		}
		dur := segSamples[len(segSamples)-1].TimeSec - segSamples[0].TimeSec
		if dur < cfg.MinPullDurationSec {
			continue
		}
		pullID++
		ev, rowData := evaluateBoostPullEvent(pullID, samples, seg.startIdx, seg.endIdx, knkInc, md, cfg, gate)
		res.Pulls = append(res.Pulls, ev)
		res.TotalPulls++
		if ev.Excluded {
			res.ExcludedPulls++
			continue
		}
		res.ValidPulls++
		for _, ps := range segSamples {
			if ps.HasIFac {
				res.HasIFacColumn = true
			}
			if ps.HasPFac {
				res.HasPFacColumn = true
			}
			if ps.HasDFac {
				res.HasDFacColumn = true
			}
			if ps.HasGear {
				res.HasGearColumn = true
			}
		}

		// Accumulate cell hits and per-RPM-row evidence.
		for r := 0; r < rows; r++ {
			rd := rowData[r]
			if rd.samples == 0 {
				continue
			}
			res.Rows[r].SampleCount += rd.samples
			acc[r].pullSeen[ev.ID] = true
			if rd.knocked {
				acc[r].knockPulls[ev.ID] = true
			}
			if rd.hasOvershoot {
				acc[r].overshootPulls[ev.ID] = true
				acc[r].overshoots = append(acc[r].overshoots, rd.peakOvershoot)
				if rd.overshootDur > 0 {
					acc[r].overshootDurs = append(acc[r].overshootDurs, rd.overshootDur)
				}
				if rd.approachSlope < 0 {
					acc[r].approachSlopes = append(acc[r].approachSlopes, rd.approachSlope)
				}
			}
			if rd.hunting {
				acc[r].huntingPulls[ev.ID] = true
			}
			if rd.sluggish {
				acc[r].sluggishPulls[ev.ID] = true
			}
			if rd.regDeficit {
				acc[r].regDeficitPulls[ev.ID] = true
			}
			acc[r].steadyLoadDiffs = append(acc[r].steadyLoadDiffs, rd.steadyLoadDiffs...)
			acc[r].steadyIFacs = append(acc[r].steadyIFacs, rd.steadyIFacs...)
			for c := 0; c < cols; c++ {
				res.CellHits[r*cols+c] += rd.cellHits[c]
				acc[r].approachColHits[c] += rd.approachColHits[c]
				acc[r].overshootColHits[c] += rd.overshootColHits[c]
				acc[r].huntingColHits[c] += rd.huntingColHits[c]
				acc[r].sluggishColHits[c] += rd.sluggishColHits[c]
			}
		}
	}

	if res.TotalPulls == 0 {
		res.Warnings = append(res.Warnings, fmt.Sprintf("No qualifying WOT boost pulls found (require Pedal >= %.0f%%, SetValue >= %.0f mg/c, duration >= %.2fs).",
			cfg.MinPedalPct, cfg.MinTargetMgC, cfg.MinPullDurationSec))
		return res
	}
	if res.ValidPulls == 0 {
		res.Warnings = append(res.Warnings, fmt.Sprintf("All %d detected pull(s) were excluded by slip/limiter/knock gates.", res.TotalPulls))
		return res
	}
	if !res.HasIFacColumn {
		res.Warnings = append(res.Warnings, "BoostProt.IFac absent in analyzed pull(s) — RegMap readiness check skipped (use the Tune Boost preset for full IFac/DFac diagnostics).")
	}
	if !res.HasDFacColumn {
		res.Warnings = append(res.Warnings, "BoostProt.DFac absent in analyzed pull(s) — derivative braking is inferred from LoadDiff slope and DMap values.")
	}
	if !res.HasGearColumn {
		res.Warnings = append(res.Warnings, "In.X_ActualGear absent in analyzed pull(s) — automatic lockup/slip gating skipped.")
	}

	// Identify column indices on BoostCal.PIDXSP (handles standard and custom axes).
	zeroCol := -1
	for c, x := range md.PIDXSP {
		if math.Abs(x) < 1e-6 {
			zeroCol = c
			break
		}
	}

	// Synthesize per-RPM-row diagnostics and bounded P/I/D adjustments.
	regMapWarnRows := 0
	for r := 0; r < rows; r++ {
		a := acc[r]
		diag := &res.Rows[r]
		diag.PullHits = len(a.pullSeen)
		diag.OvershootPulls = len(a.overshootPulls)
		diag.HuntingPulls = len(a.huntingPulls)
		diag.SluggishPulls = len(a.sluggishPulls)
		diag.RegMapDeficitPulls = len(a.regDeficitPulls)
		diag.KnockPulls = len(a.knockPulls)

		if diag.PullHits == 0 {
			continue
		}
		if len(a.overshoots) > 0 {
			diag.MedianOvershootMgC = medianSlice(a.overshoots)
			for _, v := range a.overshoots {
				if v > diag.MaxOvershootMgC {
					diag.MaxOvershootMgC = v
				}
			}
		}
		if len(a.overshootDurs) > 0 {
			diag.MedianOvershootDurSec = medianSlice(a.overshootDurs)
		}
		if len(a.approachSlopes) > 0 {
			diag.MedianApproachSlope = medianSlice(a.approachSlopes)
		}
		if len(a.steadyLoadDiffs) > 0 {
			diag.MedianSteadyLoadDiff = medianSlice(a.steadyLoadDiffs)
		}
		if len(a.steadyIFacs) > 0 {
			diag.MedianSteadyIFacPct = medianSlice(a.steadyIFacs)
			diag.HasSteadyIFac = true
			if math.Abs(diag.MedianSteadyIFacPct) > cfg.MaxRegMapIFacWarnPct {
				diag.RegMapWarn = true
				regMapWarnRows++
				diag.Notes = append(diag.Notes, fmt.Sprintf("RegMap offset warning: steady IFac = %+.1f%% PWM (> ±%.1f%%) — dial BoostCal.RegMap here first",
					diag.MedianSteadyIFacPct, cfg.MaxRegMapIFacWarnPct))
			}
		}

		// Accumulate proposed raw deltas per column before applying safety clamps.
		dP := make([]float64, cols)
		dI := make([]float64, cols)
		dD := make([]float64, cols)

		var flags []string
		hasOvershoot := diag.OvershootPulls > 0 && diag.MedianOvershootMgC > cfg.OvershootThreshMgC
		hasHunting := diag.HuntingPulls > 0
		hasSluggish := diag.SluggishPulls > 0 && !hasOvershoot && !hasHunting

		// Rule A: Overshoot suppression -> trim positive PMap and/or add DMap approach braking.
		if hasOvershoot {
			flags = append(flags, fmt.Sprintf("OVERSHOOT (+%.0f mg/c)", diag.MedianOvershootMgC))
			sev := clampFloat((diag.MedianOvershootMgC-cfg.OvershootThreshMgC)/80.0, 0.25, 1.0)
			if diag.RegMapWarn && diag.MedianSteadyIFacPct < -cfg.MaxRegMapIFacWarnPct {
				diag.Notes = append(diag.Notes, "Steady IFac is strongly negative — overshoot is partly caused by BoostCal.RegMap being too high; damping P/D conservatively.")
				sev *= 0.65
			}

			for c, x := range md.PIDXSP {
				if x <= 0 {
					continue
				}
				curP := md.PMap[r*cols+c]
				// Trim positive P-gain on approach columns (heavier on columns actually hit).
				weight := 0.70
				if a.approachColHits[c] > 0 {
					weight = 1.0
				}
				trimFrac := (0.12 + 0.13*sev) * cfg.Smoothing * weight
				delta := -math.Max(1.0, math.Round(curP*trimFrac))
				// Respect Stock Aero PMap floor so we never make spool overly lazy unless already lower.
				aeroFloor := aeroRefValue(StockAero15TPMap, md.PIDYSP[r], x)
				if curP > aeroFloor && curP+delta < aeroFloor {
					delta = aeroFloor - curP
				}
				if curP <= 5 {
					delta = 0
				}
				dP[c] += delta

				// Add/increase positive-side DMap approach braking at >= 3000 RPM when enabled.
				if cfg.AllowDMapBraking && md.PIDYSP[r] >= 3000 {
					curD := md.DMap[r*cols+c]
					if curD <= 0 {
						// Seed proportionally toward Saab's Stock Aero 15T DMap shape.
						targetSeed := aeroDMapSeed(md.PIDYSP[r], x)
						if targetSeed > 0 {
							step := math.Round(targetSeed * (0.35 + 0.40*sev) * cfg.Smoothing)
							if step < 5 && cfg.Smoothing > 0 {
								step = 5
							}
							dD[c] += step
						}
					} else {
						inc := math.Round(curD * (0.12 + 0.13*sev) * cfg.Smoothing)
						if inc < 3 && cfg.Smoothing > 0 {
							inc = 3
						}
						dD[c] += inc
					}
				}
			}

			// Slow overshoot recovery (> 0.55 s above target): increase negative-side P/I unwind.
			if diag.MedianOvershootDurSec > cfg.SlowRecoverySec {
				flags = append(flags, fmt.Sprintf("SLOW RECOVERY (%.2fs)", diag.MedianOvershootDurSec))
				for c, x := range md.PIDXSP {
					if x >= 0 || x < -150 {
						continue // focus on -50 and -100 mg/c recovery band
					}
					curP := md.PMap[r*cols+c]
					if curP < 120 {
						dP[c] += math.Round(math.Max(2, curP*0.15*cfg.Smoothing))
					}
					curI := md.IMap[r*cols+c]
					if curI < 45 {
						dI[c] += math.Round(math.Max(2, curI*0.20*cfg.Smoothing))
					}
				}
				diag.Notes = append(diag.Notes, "Overshoot lingered above target — nudging negative (-50/-100) P/I unwind upward.")
			}
		}

		// Rule B: Hunting / oscillation damping -> soften PMap and IMap near target.
		if hasHunting {
			flags = append(flags, fmt.Sprintf("HUNTING (%d pull)", diag.HuntingPulls))
			for c, x := range md.PIDXSP {
				if x == 0 || math.Abs(x) > 120 {
					continue // target ±50, +30, ±100 near-target oscillation band
				}
				curP := md.PMap[r*cols+c]
				if curP > 10 {
					dP[c] -= math.Round(math.Max(2, curP*0.16*cfg.Smoothing))
				}
				curI := md.IMap[r*cols+c]
				if curI > 4 {
					dI[c] -= math.Round(math.Max(1, curI*0.18*cfg.Smoothing))
				}
			}
			diag.Notes = append(diag.Notes, "Oscillation detected around setpoint — softening near-target PMap and IMap (±50/±100/+30).")
		}

		// Rule C: Sluggish creep / persistent underboost (only when no overshoot/hunting).
		if hasSluggish {
			// Check whether IFac is already high (RegMap deficit) rather than weak I-gain.
			regDeficit := diag.RegMapDeficitPulls >= diag.SluggishPulls ||
				(diag.HasSteadyIFac && diag.MedianSteadyIFacPct > cfg.MaxRegMapIFacWarnPct) ||
				(diag.HasSteadyIFac && diag.MedianSteadyIFacPct > (md.IFacMax/10.0)*0.70)
			if regDeficit {
				flags = append(flags, "REGMAP DEFICIT")
				diag.Notes = append(diag.Notes, fmt.Sprintf("Underboost with high IFac (%+.1f%% PWM) — raise BoostCal.RegMap rather than cranking P/I.", diag.MedianSteadyIFacPct))
			} else if diag.KnockPulls > 0 {
				flags = append(flags, "SLUGGISH (KNOCK BLOCKED)")
				diag.Notes = append(diag.Notes, "Knock occurred in this RPM band — positive P/I increases blocked for safety.")
			} else {
				flags = append(flags, fmt.Sprintf("SLUGGISH (+%.0f mg/c)", diag.MedianSteadyLoadDiff))
				for c, x := range md.PIDXSP {
					if x <= 0 || x > 120 {
						continue // +30 and +100 mg/c creep band
					}
					curI := md.IMap[r*cols+c]
					if curI < 40 {
						incI := math.Round(math.Max(2, curI*0.18*cfg.Smoothing))
						dI[c] += incI
					}
					curP := md.PMap[r*cols+c]
					aeroP := aeroRefValue(StockAero15TPMap, md.PIDYSP[r], x)
					if curP < math.Max(25, aeroP*1.25) {
						dP[c] += math.Round(math.Max(2, curP*0.10*cfg.Smoothing))
					}
				}
				diag.Notes = append(diag.Notes, "Slow climb to target with low IFac and no overshoot — nudging positive (+30/+100) IMap upward.")
			}
		}

		if len(flags) == 0 {
			diag.Diagnosis = "ON TARGET"
		} else {
			diag.Diagnosis = strings.Join(flags, " | ")
		}

		// Rule D: Apply per-pass step clamps, hard bounds, zero-column locks, and knock safety.
		for c, x := range md.PIDXSP {
			idx := r*cols + c

			// Knock protection: never increase positive-side P or I in any row with knock.
			if diag.KnockPulls > 0 && x > 0 {
				if dP[c] > 0 {
					dP[c] = 0
				}
				if dI[c] > 0 {
					dI[c] = 0
				}
			}

			// Lock LoadDiff == 0 column of PMap to 0.
			if c == zeroCol {
				dP[c] = 0
				dD[c] = 0
			}
			// Lock LoadDiff <= 0 columns of DMap to 0 (approach brake only on positive LoadDiff).
			if x <= 0 {
				dD[c] = 0
			}

			newP := clampPIDCell(md.PMap[idx], dP[c], cfg.MaxStepPct, cfg.MaxAbsDeltaP, 0, 150)
			if c == zeroCol {
				newP = 0
			}
			newI := clampPIDCell(md.IMap[idx], dI[c], cfg.MaxStepPct, cfg.MaxAbsDeltaI, 0, 60)
			newD := clampPIDCell(md.DMap[idx], dD[c], cfg.MaxStepPct, cfg.MaxAbsDeltaD, 0, 220)
			if x <= 0 {
				newD = 0
			}

			res.ProposedPMap[idx] = newP
			res.DeltaPMap[idx] = newP - md.PMap[idx]
			if res.DeltaPMap[idx] != 0 {
				res.UpdatedPCells++
			}
			res.ProposedIMap[idx] = newI
			res.DeltaIMap[idx] = newI - md.IMap[idx]
			if res.DeltaIMap[idx] != 0 {
				res.UpdatedICells++
			}
			res.ProposedDMap[idx] = newD
			res.DeltaDMap[idx] = newD - md.DMap[idx]
			if res.DeltaDMap[idx] != 0 {
				res.UpdatedDCells++
			}
		}
	}

	if regMapWarnRows > 0 {
		res.Warnings = append(res.Warnings, fmt.Sprintf("RegMap Readiness Warning: %d RPM row(s) had steady |IFac| > %.1f%% PWM. Finish dialing BoostCal.RegMap first so PID isn't compensating for feedforward error.",
			regMapWarnRows, cfg.MaxRegMapIFacWarnPct))
	}

	// Reference check against Stock Aero 15T DMap (helpful note if DMap is all zeros and overshoot occurred).
	dAllZero := true
	for _, v := range md.DMap {
		if v != 0 {
			dAllZero = false
			break
		}
	}
	if dAllZero && res.UpdatedDCells > 0 {
		res.Warnings = append(res.Warnings, "Current BoostCal.DMap is all zeros — seeding conservative Aero-shaped approach braking at >=3000 RPM on positive LoadDiff columns.")
	}

	return res
}

type pullRowEvidence struct {
	samples          int
	knocked          bool
	hasOvershoot     bool
	peakOvershoot    float64
	overshootDur     float64
	approachSlope    float64
	hunting          bool
	sluggish         bool
	regDeficit       bool
	steadyLoadDiffs  []float64
	steadyIFacs      []float64
	cellHits         []int
	approachColHits  []int
	overshootColHits []int
	huntingColHits   []int
	sluggishColHits  []int
}

func isPIDActivePullSample(s PIDLogSample, md *PIDMapData, cfg PIDAnalyzerConfig) bool {
	if s.RPM < cfg.MinRPM {
		return false
	}
	if s.FCut != 0 {
		return false
	}
	if s.HasTEng && s.TEngine < cfg.MinTEngineC {
		return false
	}
	if s.HasPedal && s.PedalOut < cfg.MinPedalPct {
		return false
	}
	if !s.HasSetV || s.SetValue < cfg.MinTargetMgC {
		return false
	}
	if s.HasSTPPart {
		return s.STPPart != 0
	}
	// Fallback when ST_PPartEnable isn't logged: require SetValue above P_LimTab (if available).
	if md != nil && len(md.NEngSP) > 0 && len(md.NEngSP) == len(md.PLimTab) {
		pLim := lookup1DLinear(md.NEngSP, md.PLimTab, s.RPM)
		if s.SetValue <= pLim-20 {
			return false
		}
	}
	return true
}

func evaluateBoostPullEvent(
	id int,
	all []PIDLogSample,
	startIdx, endIdx int,
	knkInc []bool,
	md *PIDMapData,
	cfg PIDAnalyzerConfig,
	gate GearGateConfig,
) (BoostPullEvent, []pullRowEvidence) {
	rows, cols := md.Rows(), md.Cols()
	rowEv := make([]pullRowEvidence, rows)
	for r := 0; r < rows; r++ {
		rowEv[r] = pullRowEvidence{
			cellHits:         make([]int, cols),
			approachColHits:  make([]int, cols),
			overshootColHits: make([]int, cols),
			huntingColHits:   make([]int, cols),
			sluggishColHits:  make([]int, cols),
		}
	}

	seg := all[startIdx : endIdx+1]
	t0 := seg[0].TimeSec
	ev := BoostPullEvent{
		ID:          id,
		FileID:      seg[0].FileID,
		Filename:    seg[0].Filename,
		StartSec:    t0,
		EndSec:      seg[len(seg)-1].TimeSec,
		DurationSec: seg[len(seg)-1].TimeSec - t0,
		SampleCount: len(seg),
		RPMStart:    seg[0].RPM,
		RPMEnd:      seg[len(seg)-1].RPM,
		GearStatus:  GatePassLockup,
	}

	targets := make([]float64, 0, len(seg))
	loadDiffs := make([]float64, len(seg))
	targetStepDown := make([]bool, len(seg))
	arrivalIdx := -1
	peakOvIdx := -1
	peakOvVal := 0.0

	// Flag sudden target step-downs (> 50 mg/c drop in Boost.SetValue over the
	// preceding 0.35 s, e.g. pedal lift-off, shift torque cut, or high-RPM taper)
	// so physical manifold decay is never misclassified as boost overshoot or hunting.
	for i, s := range seg {
		maxPrev := s.SetValue
		for j := i - 1; j >= 0 && s.TimeSec-seg[j].TimeSec <= 0.35; j-- {
			if seg[j].SetValue > maxPrev {
				maxPrev = seg[j].SetValue
			}
		}
		if s.SetValue < maxPrev-50.0 {
			targetStepDown[i] = true
		}
	}

	// Track gear slip, active air demand limiter, and knock across the pull.
	prevGear := 0
	hasPrevGear := false
	slipSeen := false
	limiterCount := 0
	knockCount := 0
	worstIgn := 0.0
	knkCntHits := 0

	for i, s := range seg {
		gIdx := startIdx + i
		ld := s.SetValue - s.MAFBoost // positive = underboost, negative = overshoot
		loadDiffs[i] = ld
		targets = append(targets, s.SetValue)
		if s.SetValue > ev.TargetMaxMgC {
			ev.TargetMaxMgC = s.SetValue
		}

		r := nearestIdx(md.PIDYSP, s.RPM)
		c := nearestIdx(md.PIDXSP, ld)
		rowEv[r].samples++
		rowEv[r].cellHits[c]++

		if !targetStepDown[i] {
			if arrivalIdx < 0 && ld <= cfg.OnTargetBandMgC {
				arrivalIdx = i
				ev.ReachedTarget = true
				ev.RiseTimeSec = s.TimeSec - t0
			}
			if -ld > peakOvVal {
				peakOvVal = -ld
				peakOvIdx = i
			}
		}

		// Gear & torque-limiter gate check (scoped to active WOT, same as Live Tune).
		if s.HasGear && hasPrevGear && IsSlipTransition(prevGear, s.GearCode) {
			slipSeen = true
		}
		if s.HasGear {
			prevGear = s.GearCode
			hasPrevGear = true
		}
		if s.HasActiveAirDem && IsActiveAirDemRejected(s.ActiveAirDem, s.IgnOff, s.HasIgn) {
			limiterCount++
		}
		if s.HasGear {
			gr := gate.EvaluateSample(SampleGateInput{
				HasGearChannel:  true,
				GearCode:        s.GearCode,
				PrevGearCode:    prevGear,
				HasPedal:        s.HasPedal,
				PedalOut:        s.PedalOut,
				HasActiveAirDem: s.HasActiveAirDem,
				ActiveAirDem:    s.ActiveAirDem,
				HasIgnOffset:    s.HasIgn,
				IgnOffset:       s.IgnOff,
				TargetMgC:       s.SetValue,
				RPM:             s.RPM,
			})
			if gr.Decision == GateHoldTorqueCap && ev.GearStatus == GatePassLockup {
				ev.GearStatus = GateHoldTorqueCap
				ev.GearDetail = string(gr.RejectReason)
			} else if gr.Decision == GatePassUnlocked && ev.GearStatus == GatePassLockup {
				ev.GearStatus = GatePassUnlocked
				ev.GearDetail = gr.Gear.Label
			}
		}

		// Knock check (filtering isolated 250 ms T7 adaptation pulses when KnkCnt didn't increment).
		sampleKnk := knkInc[gIdx]
		if sampleKnk {
			knkCntHits++
		}
		if s.HasIgn && s.IgnOff < cfg.KnockThresholdDeg {
			if !isPIDAdaptPulse(all, gIdx, knkInc) {
				sampleKnk = true
				if s.IgnOff < worstIgn {
					worstIgn = s.IgnOff
				}
			}
		}
		if sampleKnk {
			knockCount++
			rowEv[r].knocked = true
		}
	}

	ev.TargetMedianMgC = medianSlice(targets)
	if !ev.ReachedTarget {
		ev.RiseTimeSec = ev.DurationSec
	}

	if slipSeen {
		ev.GearStatus = GateWarnSlip
		ev.GearDetail = "Lockup slip transition during pull"
	} else if limiterCount > len(seg)/3 {
		ev.GearStatus = GateHoldTorqueCap
		ev.GearDetail = fmt.Sprintf("ActiveAirDem limiter active on %d/%d samples", limiterCount, len(seg))
	}

	if knockCount > 0 {
		ev.KnockDetected = true
		if knkCntHits > 0 && worstIgn < cfg.KnockThresholdDeg {
			ev.KnockReason = fmt.Sprintf("Ioff %.1f° & KnkCnt+%d", worstIgn, knkCntHits)
		} else if knkCntHits > 0 {
			ev.KnockReason = fmt.Sprintf("KnkCnt+%d", knkCntHits)
		} else {
			ev.KnockReason = fmt.Sprintf("Ioff %.1f° (%d hits)", worstIgn, knockCount)
		}
	}

	// Check exclusion criteria.
	if cfg.ExcludeSlipOrLimited && (slipSeen || limiterCount > len(seg)/3) {
		ev.Excluded = true
		ev.ExcludeReason = ev.GearDetail
		ev.Classification = "EXCLUDED"
		return ev, rowEv
	}
	if cfg.ExcludeKnockedPulls && ev.KnockDetected {
		ev.Excluded = true
		ev.ExcludeReason = "Knock: " + ev.KnockReason
		ev.Classification = "EXCLUDED"
		return ev, rowEv
	}

	// Overshoot metrics: peak, RPM at peak, duration above +OnTargetBand, and pre-peak approach slope.
	if peakOvIdx >= 0 && peakOvVal > 0 {
		ev.PeakOvershootMgC = peakOvVal
		ev.RPMAtPeakOvershoot = seg[peakOvIdx].RPM
		if seg[peakOvIdx].SetValue > 0 {
			ev.PeakOvershootPct = (peakOvVal / seg[peakOvIdx].SetValue) * 100.0
		}

		// Measure contiguous overshoot duration containing peakOvIdx (where mAir > SetValue + OnTargetBand).
		ovStart, ovEnd := peakOvIdx, peakOvIdx
		for ovStart > 0 && !targetStepDown[ovStart-1] && -loadDiffs[ovStart-1] > cfg.OnTargetBandMgC {
			ovStart--
		}
		for ovEnd+1 < len(seg) && !targetStepDown[ovEnd+1] && -loadDiffs[ovEnd+1] > cfg.OnTargetBandMgC {
			ovEnd++
		}
		if -loadDiffs[peakOvIdx] > cfg.OnTargetBandMgC {
			ev.OvershootDurSec = seg[ovEnd].TimeSec - seg[ovStart].TimeSec
			if ev.OvershootDurSec == 0 && ovEnd > ovStart {
				ev.OvershootDurSec = 0.05
			}
		}

		// Measure steepest approach slope (dLoadDiff/dt, negative = fast rising mAir) and peak PFac/DFac
		// in the 0.45 s window leading into peak overshoot.
		tPeak := seg[peakOvIdx].TimeSec
		minSlope := 0.0
		for i := peakOvIdx; i >= 0 && tPeak-seg[i].TimeSec <= 0.45; i-- {
			s := seg[i]
			if s.HasPFac && s.PFac/10.0 > ev.PeakApproachPFacPct {
				ev.PeakApproachPFacPct = s.PFac / 10.0
			}
			if s.HasDFac && s.DFac/10.0 < ev.PeakOvershootDFacPct {
				ev.PeakOvershootDFacPct = s.DFac / 10.0
			}
			if loadDiffs[i] > 0 {
				rr := nearestIdx(md.PIDYSP, s.RPM)
				cc := nearestIdx(md.PIDXSP, loadDiffs[i])
				rowEv[rr].approachColHits[cc]++
			}
			if i > 0 {
				if dt := seg[i].TimeSec - seg[i-1].TimeSec; dt > 0.005 {
					slope := (loadDiffs[i] - loadDiffs[i-1]) / dt
					if slope < minSlope {
						minSlope = slope
					}
				}
			}
		}
		ev.ApproachSlopeMgCPerSec = minSlope

		if peakOvVal > cfg.OvershootThreshMgC {
			ovRow := nearestIdx(md.PIDYSP, ev.RPMAtPeakOvershoot)
			rowEv[ovRow].hasOvershoot = true
			if peakOvVal > rowEv[ovRow].peakOvershoot {
				rowEv[ovRow].peakOvershoot = peakOvVal
			}
			if ev.OvershootDurSec > rowEv[ovRow].overshootDur {
				rowEv[ovRow].overshootDur = ev.OvershootDurSec
			}
			if minSlope < rowEv[ovRow].approachSlope {
				rowEv[ovRow].approachSlope = minSlope
			}
			for i := ovStart; i <= ovEnd; i++ {
				rr := nearestIdx(md.PIDYSP, seg[i].RPM)
				cc := nearestIdx(md.PIDXSP, loadDiffs[i])
				rowEv[rr].overshootColHits[cc]++
			}
		}
	}

	// Oscillation / hunting detection (after first arrival, with hysteresis deadband ±OscDeadbandMgC).
	if arrivalIdx >= 0 && arrivalIdx < len(seg)-2 {
		lastSign := 0
		minLD, maxLD := loadDiffs[arrivalIdx], loadDiffs[arrivalIdx]
		crossRows := make(map[int]bool)
		for i := arrivalIdx; i < len(seg); i++ {
			if targetStepDown[i] {
				continue
			}
			ld := loadDiffs[i]
			if ld < minLD {
				minLD = ld
			}
			if ld > maxLD {
				maxLD = ld
			}
			sign := 0
			if ld > cfg.OscDeadbandMgC {
				sign = 1
			} else if ld < -cfg.OscDeadbandMgC {
				sign = -1
			}
			if sign != 0 {
				if lastSign != 0 && sign != lastSign {
					ev.OscCrossings++
					rr := nearestIdx(md.PIDYSP, seg[i].RPM)
					cc := nearestIdx(md.PIDXSP, ld)
					crossRows[rr] = true
					rowEv[rr].huntingColHits[cc]++
				}
				lastSign = sign
			}
		}
		ev.OscPeakToPeakMgC = maxLD - minLD
		if ev.OscCrossings >= cfg.HuntingMinCrossings && ev.OscPeakToPeakMgC >= cfg.HuntingMinSwingMgC {
			ev.Hunting = true
			for rr := range crossRows {
				rowEv[rr].hunting = true
			}
		}

		// Settling time: last point outside ±OnTargetBandMgC.
		lastOut := -1
		for i := len(seg) - 1; i >= arrivalIdx; i-- {
			if math.Abs(loadDiffs[i]) > cfg.OnTargetBandMgC {
				lastOut = i
				break
			}
		}
		if lastOut < 0 {
			ev.Settled = true
			ev.SettlingTimeSec = seg[arrivalIdx].TimeSec - t0
		} else if lastOut < len(seg)-1 && seg[len(seg)-1].TimeSec-seg[lastOut].TimeSec >= 0.35 {
			ev.Settled = true
			ev.SettlingTimeSec = seg[lastOut+1].TimeSec - t0
		}
	}

	// Steady-state tracking & IFac residual (RegMap readiness) over samples after
	// arrival OR >= 0.7 s into WOT (so persistently underboosting pulls still get evaluated).
	var steadyLDs, steadyIFacs []float64
	steadyStart := arrivalIdx
	if steadyStart < 0 {
		for i, s := range seg {
			if s.TimeSec-t0 >= 0.70 {
				steadyStart = i
				break
			}
		}
	}
	if steadyStart >= 0 {
		for i := steadyStart; i < len(seg); i++ {
			if targetStepDown[i] {
				continue
			}
			s := seg[i]
			ld := loadDiffs[i]
			rr := nearestIdx(md.PIDYSP, s.RPM)
			cc := nearestIdx(md.PIDXSP, ld)
			steadyLDs = append(steadyLDs, ld)
			rowEv[rr].steadyLoadDiffs = append(rowEv[rr].steadyLoadDiffs, ld)
			if s.HasIFac {
				ifPct := s.IFac / 10.0
				steadyIFacs = append(steadyIFacs, ifPct)
				rowEv[rr].steadyIFacs = append(rowEv[rr].steadyIFacs, ifPct)
			}
			if ld > cfg.SluggishThreshMgC {
				rowEv[rr].sluggishColHits[cc]++
			}
		}
	}
	if len(steadyLDs) > 0 {
		ev.SteadyLoadDiffMgC = medianSlice(steadyLDs)
		ev.HasSteadyLoadDiff = true
	}
	if len(steadyIFacs) > 0 {
		ev.SteadyIFacPct = medianSlice(steadyIFacs)
		ev.HasSteadyIFac = true
		if math.Abs(ev.SteadyIFacPct) > cfg.MaxRegMapIFacWarnPct {
			ev.RegMapBiasWarn = true
		}
	}

	// Tag per-row sluggishness / RegMap deficit where steady positive error persists without overshoot/hunting.
	for r := 0; r < rows; r++ {
		if len(rowEv[r].steadyLoadDiffs) == 0 || rowEv[r].hasOvershoot || rowEv[r].hunting {
			continue
		}
		medLD := medianSlice(rowEv[r].steadyLoadDiffs)
		if medLD > cfg.SluggishThreshMgC {
			rowEv[r].sluggish = true
			if len(rowEv[r].steadyIFacs) > 0 {
				medI := medianSlice(rowEv[r].steadyIFacs)
				if medI > cfg.MaxRegMapIFacWarnPct || medI > (md.IFacMax/10.0)*0.70 {
					rowEv[r].regDeficit = true
				}
			}
		}
	}

	// Whole-pull classification.
	switch {
	case ev.Hunting:
		ev.Classification = "HUNTING"
	case ev.PeakOvershootMgC > cfg.OvershootThreshMgC:
		ev.Classification = "OVERSHOOT"
	case ev.HasSteadyLoadDiff && ev.SteadyLoadDiffMgC > cfg.SluggishThreshMgC:
		if ev.HasSteadyIFac && (ev.SteadyIFacPct > cfg.MaxRegMapIFacWarnPct || ev.SteadyIFacPct > (md.IFacMax/10.0)*0.70) {
			ev.Classification = "REGMAP_DEFICIT"
		} else {
			ev.Classification = "SLUGGISH"
		}
	default:
		ev.Classification = "CLEAN"
	}

	return ev, rowEv
}

// isPIDAdaptPulse filters isolated single-cylinder T7 knock adaptation pulses
// (<= 250 ms deep retard <= -8.0 deg with zero KnkCntCyl increment), matching
// isIsolatedAdaptPulse in calculators.go.
func isPIDAdaptPulse(samples []PIDLogSample, idx int, knkInc []bool) bool {
	s := samples[idx]
	if !s.HasIgn || s.IgnOff > -8.0 || !s.HasKnk || knkInc[idx] {
		return false
	}
	lo, hi := idx, idx
	for lo > 0 && samples[lo-1].FileID == s.FileID && samples[lo-1].HasIgn && samples[lo-1].IgnOff < -0.5 {
		if knkInc[lo-1] {
			return false
		}
		lo--
	}
	for hi+1 < len(samples) && samples[hi+1].FileID == s.FileID && samples[hi+1].HasIgn && samples[hi+1].IgnOff < -0.5 {
		if knkInc[hi+1] {
			return false
		}
		hi++
	}
	return samples[hi].TimeSec-samples[lo].TimeSec <= 0.25
}

func aeroRefValue(table []float64, rpm, loadDiff float64) float64 {
	r := nearestIdx(DefaultPIDYSP, rpm)
	c := nearestIdx(DefaultPIDXSP, loadDiff)
	return table[r*len(DefaultPIDXSP)+c]
}

// aeroDMapSeed returns a Stock Aero 15T-proportioned DMap target for a positive
// LoadDiff cell at rpm >= 3000 (with a gentler ramp at 3000 RPM).
func aeroDMapSeed(rpm, loadDiff float64) float64 {
	if loadDiff <= 0 || rpm < 2900 {
		return 0
	}
	if rpm < 3500 {
		// Gentle ramp at 3000 RPM (approx 40% of 4000 RPM Aero profile).
		c := nearestIdx(DefaultPIDXSP, loadDiff)
		switch c {
		case 4: // +30
			return 25
		case 5: // +100
			return 70
		case 6: // +200
			return 15
		default:
			return 0
		}
	}
	return aeroRefValue(StockAero15TDMap, rpm, loadDiff)
}

func clampPIDCell(cur, delta, maxStepPct, maxAbsDelta, minVal, maxVal float64) float64 {
	if delta == 0 {
		return math.Round(cur)
	}
	// Apply relative cap when current cell is non-zero; allow seeding from 0 up to maxAbsDelta.
	limit := maxAbsDelta
	if cur > 0 {
		relLim := math.Max(3.0, math.Round(math.Abs(cur)*maxStepPct/100.0))
		if relLim < limit {
			limit = relLim
		}
	}
	if delta > limit {
		delta = limit
	} else if delta < -limit {
		delta = -limit
	}
	next := math.Round(cur + delta)
	if next < minVal {
		next = minVal
	}
	if next > maxVal {
		next = maxVal
	}
	return next
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// BuildPIDAnalyzerPatch builds a standard TuningPatch JSON containing only the
// BoostCal PID maps (PMap, IMap, DMap) that have non-zero proposed changes.
func BuildPIDAnalyzerPatch(
	fw symbol.FirmwareFile,
	binFilename string,
	binBytes []byte,
	res PIDAnalysisResult,
) (*tuningpack.TuningPatch, error) {
	if res.TotalUpdatedCells() == 0 {
		return nil, fmt.Errorf("no PID map changes to export")
	}
	rows, cols := len(res.PIDYSP), len(res.PIDXSP)
	if rows == 0 || cols == 0 {
		return nil, fmt.Errorf("invalid PID map dimensions")
	}
	if len(binBytes) == 0 && fw != nil {
		if raw, ok := fw.(interface{ Bytes() []byte }); ok {
			binBytes = raw.Bytes()
		}
	}
	binHash := ""
	if len(binBytes) > 0 {
		binHash = tuningpack.SHA256Hex(binBytes)
	}

	makeChange := func(symName string, vals []float64, updated int) (*tuningpack.PatchChange, error) {
		if updated == 0 {
			return nil, nil
		}
		grid := make([][]float64, rows)
		for r := 0; r < rows; r++ {
			row := make([]float64, cols)
			copy(row, vals[r*cols:(r+1)*cols])
			grid[r] = row
		}
		raw, err := json.Marshal(grid)
		if err != nil {
			return nil, err
		}
		return &tuningpack.PatchChange{
			Symbol: symName,
			Reason: fmt.Sprintf("Boost PID Analyzer: %d cell(s) adjusted from %d valid WOT pull(s) (smoothing %.0f%%)",
				updated, res.ValidPulls, res.Config.Smoothing*100),
			Values:         raw,
			TxloggerString: tuningpack.SerializeTxloggerString(vals, cols, rows),
		}, nil
	}

	var changes []tuningpack.PatchChange
	for _, spec := range []struct {
		name    string
		vals    []float64
		updated int
	}{
		{"BoostCal.DMap", res.ProposedDMap, res.UpdatedDCells},
		{"BoostCal.IMap", res.ProposedIMap, res.UpdatedICells},
		{"BoostCal.PMap", res.ProposedPMap, res.UpdatedPCells},
	} {
		ch, err := makeChange(spec.name, spec.vals, spec.updated)
		if err != nil {
			return nil, err
		}
		if ch != nil {
			changes = append(changes, *ch)
		}
	}

	return &tuningpack.TuningPatch{
		TargetBinSHA256: binHash,
		Description:     fmt.Sprintf("Boost PID Calibration (P/I/D) for %s (%d valid pulls)", filepath.Base(binFilename), res.ValidPulls),
		Changes:         changes,
	}, nil
}

// FormatPIDReport renders a concise monospace diagnostic scorecard across all
// PIDYSP RPM rows plus warnings and adjustment notes.
func FormatPIDReport(res PIDAnalysisResult) string {
	var sb strings.Builder
	sb.WriteString("=====================================================================================\n")
	sb.WriteString("  Trionic 7 Boost PID Analyzer (BoostCal.PMap / IMap / DMap)\n")
	sb.WriteString("=====================================================================================\n")
	sb.WriteString(fmt.Sprintf("Samples      : %d | Pulls: %d valid / %d total (%d excluded)\n",
		res.TotalSamples, res.ValidPulls, res.TotalPulls, res.ExcludedPulls))
	sb.WriteString(fmt.Sprintf("Settings     : Overshoot>%.0f mg/c | Hunting>=%dx / %.0f mg/c | Smooth=%.0f%% | MaxStep=±%.0f%% | DMapBrake=%v\n",
		res.Config.OvershootThreshMgC, res.Config.HuntingMinCrossings, res.Config.HuntingMinSwingMgC,
		res.Config.Smoothing*100, res.Config.MaxStepPct, res.Config.AllowDMapBraking))
	sb.WriteString(fmt.Sprintf("Proposed     : PMap=%d cell(s), IMap=%d cell(s), DMap=%d cell(s) (Total=%d)\n",
		res.UpdatedPCells, res.UpdatedICells, res.UpdatedDCells, res.TotalUpdatedCells()))

	if len(res.Warnings) > 0 {
		sb.WriteString("\nWarnings:\n")
		for _, w := range res.Warnings {
			sb.WriteString("  ! ")
			sb.WriteString(w)
			sb.WriteByte('\n')
		}
	}

	sb.WriteString("\n--- Per-RPM Band Control Scorecard (BoostCal.PIDYSP) ---\n")
	sb.WriteString("  RPM | Pulls | Hits | Med/Max Ov | OvDur | SteadyErr | Steady IFac | Knk | Diagnosis\n")
	sb.WriteString("------+-------+------+------------+-------+-----------+-------------+-----+---------------------------\n")
	for _, r := range res.Rows {
		ovStr := "    -     "
		if r.OvershootPulls > 0 {
			ovStr = fmt.Sprintf("+%3.0f/+%3.0f ", r.MedianOvershootMgC, r.MaxOvershootMgC)
		}
		durStr := "  -  "
		if r.MedianOvershootDurSec > 0 {
			durStr = fmt.Sprintf("%4.2fs", r.MedianOvershootDurSec)
		}
		errStr := "    -    "
		if r.PullHits > 0 {
			errStr = fmt.Sprintf("%+6.0f mg", r.MedianSteadyLoadDiff)
		}
		iStr := "     -     "
		if r.HasSteadyIFac {
			mark := " "
			if r.RegMapWarn {
				mark = "!"
			}
			iStr = fmt.Sprintf("%+6.1f%%%s   ", r.MedianSteadyIFacPct, mark)
		}
		sb.WriteString(fmt.Sprintf("%5.0f | %5d | %4d | %s | %s | %s | %s | %3d | %s\n",
			r.RPM, r.PullHits, r.SampleCount, ovStr, durStr, errStr, iStr, r.KnockPulls, r.Diagnosis))
	}

	hasNotes := false
	for _, r := range res.Rows {
		if len(r.Notes) == 0 {
			continue
		}
		if !hasNotes {
			sb.WriteString("\n--- Per-RPM Engineering Notes ---\n")
			hasNotes = true
		}
		for _, n := range r.Notes {
			sb.WriteString(fmt.Sprintf("  [%4.0f RPM] %s\n", r.RPM, n))
		}
	}
	return sb.String()
}

// FormatPIDPullsTable renders a per-pull summary table of every detected WOT pull.
func FormatPIDPullsTable(res PIDAnalysisResult) string {
	if len(res.Pulls) == 0 {
		return "No qualifying boost pulls detected yet. Add one or more Tune Boost CSV logs."
	}
	var sb strings.Builder
	sb.WriteString(" # | Time(s)   | Dur  | RPM Sweep   | Tgt  | Rise  | Peak Ov (@RPM)   | Osc (P-P) | StErr | IFac  | Status / Notes\n")
	sb.WriteString("---+-----------+------+-------------+------+-------+------------------+-----------+-------+-------+-------------------------\n")
	for _, p := range res.Pulls {
		riseStr := fmt.Sprintf("%4.2fs", p.RiseTimeSec)
		if !p.ReachedTarget {
			riseStr = ">pull"
		}
		ovStr := "      -         "
		if p.PeakOvershootMgC > 0 {
			ovStr = fmt.Sprintf("+%3.0f (@%4.0f RPM)", p.PeakOvershootMgC, p.RPMAtPeakOvershoot)
		}
		oscStr := fmt.Sprintf("%2dx %3.0f", p.OscCrossings, p.OscPeakToPeakMgC)
		errStr := "  -  "
		if p.HasSteadyLoadDiff {
			errStr = fmt.Sprintf("%+5.0f", p.SteadyLoadDiffMgC)
		}
		iStr := "  -  "
		if p.HasSteadyIFac {
			iStr = fmt.Sprintf("%+4.1f%%", p.SteadyIFacPct)
		}
		notes := p.Classification
		if p.Excluded && p.ExcludeReason != "" {
			notes += " (" + p.ExcludeReason + ")"
		} else {
			if p.KnockDetected {
				notes += " [KNK: " + p.KnockReason + "]"
			}
			if p.RegMapBiasWarn {
				notes += " [REGMAP!]"
			}
		}
		sb.WriteString(fmt.Sprintf("%2d | %4.1f-%4.1f | %3.1fs | %4.0f->%4.0f | %4.0f | %5s | %-16s | %-9s | %5s | %5s | %s\n",
			p.ID, p.StartSec, p.EndSec, p.DurationSec, p.RPMStart, p.RPMEnd,
			p.TargetMedianMgC, riseStr, ovStr, oscStr, errStr, iStr, notes))
	}
	return sb.String()
}

// FormatPIDMapDiff renders a side-by-side Current, Proposed, and Delta table
// for one 7x7 PID map (high RPM at top, matching T7Suite/txlogger MapViewer).
func FormatPIDMapDiff(title string, xAxis, yAxis, cur, prop, delta []float64) string {
	cols, rows := len(xAxis), len(yAxis)
	if cols == 0 || rows == 0 || len(cur) != rows*cols {
		return title + ": no map data loaded."
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("=== %s (Current -> Proposed [Delta]) ===\n\n", title))

	sb.WriteString("RPM \\ dAir |")
	for _, x := range xAxis {
		sb.WriteString(fmt.Sprintf(" %+13.0f |", x))
	}
	sb.WriteString("\n-----------+")
	for range xAxis {
		sb.WriteString("---------------+")
	}
	sb.WriteByte('\n')

	for r := rows - 1; r >= 0; r-- {
		sb.WriteString(fmt.Sprintf("%10.0f |", yAxis[r]))
		for c := 0; c < cols; c++ {
			idx := r*cols + c
			if delta[idx] != 0 {
				sb.WriteString(fmt.Sprintf(" %3.0f->%3.0f(%+3.0f) |", cur[idx], prop[idx], delta[idx]))
			} else {
				sb.WriteString(fmt.Sprintf("     %3.0f       |", cur[idx]))
			}
		}
		sb.WriteByte('\n')
	}
	return sb.String()
}
