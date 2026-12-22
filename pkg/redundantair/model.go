package redundantair

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/logfile"
	"github.com/roffe/txlogger/pkg/tuningpack"
)

const (
	// TargetSymbolName is the T7 redundant speed-density airmass calibration map.
	TargetSymbolName = "MAFCal.m_RedundantAirMap"
	// XAxisSymbolName is the engine speed (RPM) X-axis for m_RedundantAirMap.
	XAxisSymbolName = "MAFCal.n_EngXSP"
	// YAxisSymbolName is the temperature-compensated intake pressure Y-axis.
	YAxisSymbolName = "MAFCal.LoadYSP"
)

// Default EU0DF25O breakpoints and temperature compensation curves used only as
// fallbacks when a binary/snapshot does not expose those auxiliary tables.
var (
	DefaultNEngXSP        = []float64{700, 880, 1260, 1640, 2020, 2400, 2780, 3160, 3540, 3920, 4300, 4680, 5060, 5440, 5820, 6200}
	DefaultLoadYSP        = []float64{0.2, 0.3, 0.4, 0.5, 0.6, 0.7, 0.8, 0.9, 1.0, 1.1, 1.2, 1.3, 1.4, 1.6, 2.0, 2.3}
	DefaultTEngineSP      = []float64{-40, -24, -1, 18, 43, 64, 86, 123}
	DefaultConstTEngTab   = []float64{125, 121, 115, 111, 107, 104, 100, 100}
	DefaultTAirInlSP      = []float64{-40, -24, -1, 18, 43, 64, 86, 123}
	DefaultConstTAirInTab = []float64{118, 113, 109, 105, 102, 98, 96, 92}
)

// MapData holds MAFCal.m_RedundantAirMap, its exact axes, and the upstream T7
// temperature compensation tables used by EU0DF25O (0x0001828A / 0x0001732E).
type MapData struct {
	BinFilename     string
	BinSHA256       string
	XAxis           []float64 // MAFCal.n_EngXSP (RPM, cols)
	YAxis           []float64 // MAFCal.LoadYSP (bar, rows)
	Values          []float64 // MAFCal.m_RedundantAirMap (row-major r*cols+c, mg/c)
	TEngineSP       []float64 // MAFCal.T_EngineSP (°C)
	ConstTEngineTab []float64 // MAFCal.ConstT_EngineTab (100 = 1.00)
	TAirInlSP       []float64 // MAFCal.T_AirInlSP (°C)
	ConstTAirInlTab []float64 // MAFCal.ConstT_AirInlTab (100 = 1.00)
	MAFDisabled     bool      // true when MyrtilosCal.MAF_Disabled != 0 in binary
}

// Cols returns the number of RPM columns.
func (m *MapData) Cols() int { return len(m.XAxis) }

// Rows returns the number of LoadPointer pressure rows.
func (m *MapData) Rows() int { return len(m.YAxis) }

// Clone returns a deep copy of MapData.
func (m *MapData) Clone() *MapData {
	if m == nil {
		return nil
	}
	cp := *m
	cp.XAxis = append([]float64(nil), m.XAxis...)
	cp.YAxis = append([]float64(nil), m.YAxis...)
	cp.Values = append([]float64(nil), m.Values...)
	cp.TEngineSP = append([]float64(nil), m.TEngineSP...)
	cp.ConstTEngineTab = append([]float64(nil), m.ConstTEngineTab...)
	cp.TAirInlSP = append([]float64(nil), m.TAirInlSP...)
	cp.ConstTAirInlTab = append([]float64(nil), m.ConstTAirInlTab...)
	return &cp
}

func (m *MapData) ensureTempTables() {
	if len(m.TEngineSP) == 0 || len(m.TEngineSP) != len(m.ConstTEngineTab) {
		m.TEngineSP = append([]float64(nil), DefaultTEngineSP...)
		m.ConstTEngineTab = append([]float64(nil), DefaultConstTEngTab...)
	}
	if len(m.TAirInlSP) == 0 || len(m.TAirInlSP) != len(m.ConstTAirInlTab) {
		m.TAirInlSP = append([]float64(nil), DefaultTAirInlSP...)
		m.ConstTAirInlTab = append([]float64(nil), DefaultConstTAirInTab...)
	}
}

// NormalizeLoadBar converts raw mbar values (> 20) to bar.
func NormalizeLoadBar(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	if v > 20.0 {
		return v / 1000.0
	}
	return v
}

func normalizeYAxisBar(ys []float64) []float64 {
	out := make([]float64, len(ys))
	needScale := false
	for _, v := range ys {
		if v > 20.0 {
			needScale = true
			break
		}
	}
	for i, v := range ys {
		if needScale {
			out[i] = v / 1000.0
		} else {
			out[i] = v
		}
	}
	return out
}

// ComputeLoadPointerBar replicates T7 0x0001828A + 0x0001732E..0x0001734C:
//
//	ConstT_Engine   = Lookup1D(MAFCal.T_EngineSP, MAFCal.ConstT_EngineTab, T_Engine)
//	ConstT_AirInlet = Lookup1D(MAFCal.T_AirInlSP, MAFCal.ConstT_AirInlTab, T_AirInlet)
//	LoadPointer     = (p_AirInlet * ConstT_Engine * ConstT_AirInlet) / 10000
func (m *MapData) ComputeLoadPointerBar(pAirInletBar, tEngineC, tAirInletC float64) float64 {
	m.ensureTempTables()
	cEng := 100.0
	if !math.IsNaN(tEngineC) {
		cEng = Lookup1D(m.TEngineSP, m.ConstTEngineTab, tEngineC)
	}
	cAir := 100.0
	if !math.IsNaN(tAirInletC) {
		cAir = Lookup1D(m.TAirInlSP, m.ConstTAirInlTab, tAirInletC)
	}
	return pAirInletBar * (cEng * cAir / 10000.0)
}

// LoadMapFromFirmware extracts MAFCal.m_RedundantAirMap and its supporting
// axes and temperature tables from an open ecusymbol FirmwareFile.
func LoadMapFromFirmware(fw symbol.FirmwareFile, binFilename string, rawBin []byte) (*MapData, error) {
	if fw == nil {
		return nil, fmt.Errorf("no binary loaded")
	}
	symZ := fw.GetByName(TargetSymbolName)
	if symZ == nil {
		return nil, fmt.Errorf("symbol %s not found in binary", TargetSymbolName)
	}
	symX := fw.GetByName(XAxisSymbolName)
	symY := fw.GetByName(YAxisSymbolName)
	if symX == nil || symY == nil {
		return nil, fmt.Errorf("axis symbols %s / %s not found in binary", XAxisSymbolName, YAxisSymbolName)
	}
	xVals := symX.Float64s()
	yVals := normalizeYAxisBar(symY.Float64s())
	zVals := symZ.Float64s()
	if len(xVals) == 0 || len(yVals) == 0 || len(zVals) != len(xVals)*len(yVals) {
		return nil, fmt.Errorf("dimension mismatch for %s: got %d values for %dx%d axes",
			TargetSymbolName, len(zVals), len(yVals), len(xVals))
	}

	if len(rawBin) == 0 {
		if raw, ok := fw.(interface{ Bytes() []byte }); ok {
			rawBin = raw.Bytes()
		}
	}
	sha := ""
	if len(rawBin) > 0 {
		sha = tuningpack.SHA256Hex(rawBin)
	}

	m := &MapData{
		BinFilename: filepath.Base(binFilename),
		BinSHA256:   sha,
		XAxis:       xVals,
		YAxis:       yVals,
		Values:      zVals,
	}
	if s := fw.GetByName("MAFCal.T_EngineSP"); s != nil {
		m.TEngineSP = s.Float64s()
	}
	if s := fw.GetByName("MAFCal.ConstT_EngineTab"); s != nil {
		m.ConstTEngineTab = s.Float64s()
	}
	if s := fw.GetByName("MAFCal.T_AirInlSP"); s != nil {
		m.TAirInlSP = s.Float64s()
	}
	if s := fw.GetByName("MAFCal.ConstT_AirInlTab"); s != nil {
		m.ConstTAirInlTab = s.Float64s()
	}
	if s := fw.GetByName("MyrtilosCal.MAF_Disabled"); s != nil {
		if vals := s.Float64s(); len(vals) > 0 && vals[0] != 0 {
			m.MAFDisabled = true
		}
	}
	m.ensureTempTables()
	return m, nil
}

// LoadMapFromBinFile loads a T7 .bin file and returns its MapData, FirmwareFile,
// and raw binary bytes.
func LoadMapFromBinFile(path string) (*MapData, symbol.FirmwareFile, []byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, nil, err
	}
	_, fw, err := symbol.Load(path, raw, func(string) {})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load binary %s: %w", filepath.Base(path), err)
	}
	m, err := LoadMapFromFirmware(fw, path, raw)
	if err != nil {
		return nil, nil, nil, err
	}
	return m, fw, raw, nil
}

// LoadMapFromSnapshotFile loads MAFCal.m_RedundantAirMap and supporting axes/tables
// from a txlogger BinSnapshot JSON file produced by Export Bin Snapshot.
func LoadMapFromSnapshotFile(path string) (*MapData, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var snap struct {
		BinFilename string `json:"bin_filename"`
		BinSHA256   string `json:"bin_sha256"`
		Symbols     []struct {
			Name   string          `json:"name"`
			Rows   int             `json:"rows"`
			Cols   int             `json:"cols"`
			XAxis  *axisJSON       `json:"x_axis"`
			YAxis  *axisJSON       `json:"y_axis"`
			Values json.RawMessage `json:"values"`
		} `json:"symbols"`
	}
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, fmt.Errorf("parse snapshot JSON: %w", err)
	}
	byName := make(map[string][]float64, len(snap.Symbols))
	var mapX, mapY []float64
	var rows, cols int
	for _, s := range snap.Symbols {
		vals, err := decodeFlatFloat64s(s.Values)
		if err != nil {
			continue
		}
		byName[s.Name] = vals
		if s.Name == TargetSymbolName {
			rows, cols = s.Rows, s.Cols
			if s.XAxis != nil && len(s.XAxis.Values) > 0 {
				mapX = s.XAxis.Values
			}
			if s.YAxis != nil && len(s.YAxis.Values) > 0 {
				mapY = s.YAxis.Values
			}
		}
	}
	zVals, ok := byName[TargetSymbolName]
	if !ok || len(zVals) == 0 {
		return nil, fmt.Errorf("snapshot %s does not contain %s", filepath.Base(path), TargetSymbolName)
	}
	if len(mapX) == 0 {
		mapX = byName[XAxisSymbolName]
	}
	if len(mapY) == 0 {
		mapY = byName[YAxisSymbolName]
	}
	if len(mapX) == 0 && cols == len(DefaultNEngXSP) {
		mapX = append([]float64(nil), DefaultNEngXSP...)
	}
	if len(mapY) == 0 && rows == len(DefaultLoadYSP) {
		mapY = append([]float64(nil), DefaultLoadYSP...)
	}
	mapY = normalizeYAxisBar(mapY)
	if len(mapX) == 0 || len(mapY) == 0 || len(zVals) != len(mapX)*len(mapY) {
		return nil, fmt.Errorf("snapshot %s has mismatched dimensions for %s (%d values, %dx%d axes)",
			filepath.Base(path), TargetSymbolName, len(zVals), len(mapY), len(mapX))
	}

	m := &MapData{
		BinFilename:     snap.BinFilename,
		BinSHA256:       snap.BinSHA256,
		XAxis:           mapX,
		YAxis:           mapY,
		Values:          zVals,
		TEngineSP:       byName["MAFCal.T_EngineSP"],
		ConstTEngineTab: byName["MAFCal.ConstT_EngineTab"],
		TAirInlSP:       byName["MAFCal.T_AirInlSP"],
		ConstTAirInlTab: byName["MAFCal.ConstT_AirInlTab"],
	}
	if v, ok := byName["MyrtilosCal.MAF_Disabled"]; ok && len(v) > 0 && v[0] != 0 {
		m.MAFDisabled = true
	}
	m.ensureTempTables()
	return m, nil
}

// LoadMapFromFile auto-detects a .json snapshot vs .bin firmware image.
func LoadMapFromFile(path string) (*MapData, error) {
	if strings.EqualFold(filepath.Ext(path), ".json") {
		return LoadMapFromSnapshotFile(path)
	}
	m, _, _, err := LoadMapFromBinFile(path)
	return m, err
}

type axisJSON struct {
	Name   string    `json:"name"`
	Values []float64 `json:"values"`
}

func decodeFlatFloat64s(raw json.RawMessage) ([]float64, error) {
	var flat []float64
	if err := json.Unmarshal(raw, &flat); err == nil {
		return flat, nil
	}
	var grid [][]float64
	if err := json.Unmarshal(raw, &grid); err == nil {
		var out []float64
		for _, row := range grid {
			out = append(out, row...)
		}
		return out, nil
	}
	var scalar float64
	if err := json.Unmarshal(raw, &scalar); err == nil {
		return []float64{scalar}, nil
	}
	return nil, fmt.Errorf("unsupported JSON numeric array")
}

// LogFile represents one chronological txlogger log file with row-aligned columns.
type LogFile struct {
	Name   string
	Times  []float64            // elapsed seconds from first record
	Series map[string][]float64 // row-aligned series (NaN for missing samples)
	N      int
}

// LoadLogFile opens and parses a single .csv, .t7l, .t5l, .t8l, or .bpl log file.
func LoadLogFile(path string) (LogFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return LogFile{}, err
	}
	defer f.Close()
	return LoadLogReader(filepath.Base(path), f)
}

// LoadLogReader parses a log stream using pkg/logfile.Open.
func LoadLogReader(name string, r io.Reader) (LogFile, error) {
	lf, err := logfile.Open(name, r)
	if err != nil {
		return LogFile{}, fmt.Errorf("open log %s: %w", name, err)
	}
	defer lf.Close()

	n := lf.Len()
	if n == 0 {
		return LogFile{}, fmt.Errorf("log %s contains no records", name)
	}
	series := make(map[string][]float64, len(lf.Columns()))
	for _, col := range lf.Columns() {
		if col == "Pgm_status" {
			continue
		}
		series[col] = lf.Column(col)
	}
	times := make([]float64, n)
	t0 := lf.RecordAt(0).Time
	for i := 0; i < n; i++ {
		ts := lf.RecordAt(i).Time
		if !t0.IsZero() && !ts.IsZero() {
			times[i] = ts.Sub(t0).Seconds()
		} else {
			times[i] = float64(i) * 0.1
		}
	}
	return LogFile{
		Name:   name,
		Times:  times,
		Series: series,
		N:      n,
	}, nil
}

// Lookup1D performs clamped linear interpolation matching T7 1D table lookup.
func Lookup1D(xs, ys []float64, x float64) float64 {
	n := len(xs)
	if n == 0 || len(ys) != n {
		return 0
	}
	if x <= xs[0] {
		return ys[0]
	}
	if x >= xs[n-1] {
		return ys[n-1]
	}
	for i := 0; i < n-1; i++ {
		if x >= xs[i] && x <= xs[i+1] {
			span := xs[i+1] - xs[i]
			if span == 0 {
				return ys[i]
			}
			return ys[i] + ((x-xs[i])/span)*(ys[i+1]-ys[i])
		}
	}
	return ys[n-1]
}

// Lookup2D performs clamped bilinear interpolation matching T7 0x000506CE.
// grid is row-major with len(grid) == len(yAxis)*len(xAxis).
func Lookup2D(xAxis, yAxis, grid []float64, x, y float64) float64 {
	cols, rows := len(xAxis), len(yAxis)
	if cols == 0 || rows == 0 || len(grid) != cols*rows {
		return 0
	}
	ix, fx := bracketIndex(xAxis, x)
	iy, fy := bracketIndex(yAxis, y)
	ix1 := ix + 1
	if ix1 >= cols {
		ix1 = cols - 1
	}
	iy1 := iy + 1
	if iy1 >= rows {
		iy1 = rows - 1
	}
	v00 := grid[iy*cols+ix]
	v10 := grid[iy*cols+ix1]
	v01 := grid[iy1*cols+ix]
	v11 := grid[iy1*cols+ix1]
	row0 := v00 + fx*(v10-v00)
	row1 := v01 + fx*(v11-v01)
	return row0 + fy*(row1-row0)
}

func bracketIndex(axis []float64, v float64) (idx int, frac float64) {
	n := len(axis)
	if n <= 1 || v <= axis[0] {
		return 0, 0
	}
	if v >= axis[n-1] {
		return n - 1, 0
	}
	for i := 0; i < n-1; i++ {
		if v >= axis[i] && v <= axis[i+1] {
			span := axis[i+1] - axis[i]
			if span <= 0 {
				return i, 0
			}
			return i, (v - axis[i]) / span
		}
	}
	return n - 1, 0
}
