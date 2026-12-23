// Package tuningpack implements Bin Snapshot Export (JSON) and Patch / Tuning
// Pack Import (JSON) for external analysis tools and AI agents.
package tuningpack

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/common"
	_ "github.com/roffe/txlogger/pkg/ecuaxes"
)

// ExportFilter controls which symbols are included in a BinSnapshot.
type ExportFilter string

const (
	FilterAllCalibration  ExportFilter = "all"
	FilterCoreTuningMaps  ExportFilter = "core"
	FilterSelectedSymbols ExportFilter = "selected"
)

// CoreTuningPrefixes lists the calibration symbol families included in the
// "Core Tuning Maps" preset.
var CoreTuningPrefixes = []string{
	"BFuelCal.",
	"InjCorrCal.",
	"InjAnglCal.",
	"IgnNormCal.",
	"IgnE85Cal.",
	"IgnIdleCal.",
	"IgnKnkCal.",
	"KnkFuelCal.",
	"KnkSoundRedCal.",
	"ExhaustCal.",
	"TransCal.",
	"FCutCal.",
	"LambdaCal.",
	"BoostCal.",
	"TorqueCal.",
	"AirCtrlCal.",
}

// AxisSnapshot captures an axis symbol's name and breakpoints.
type AxisSnapshot struct {
	Name   string    `json:"name"`
	Values []float64 `json:"values"`
}

// SymbolSnapshot is one exported calibration symbol in a BinSnapshot.
type SymbolSnapshot struct {
	Name           string        `json:"name"`
	Type           string        `json:"type"` // "scalar" | "1D" | "2D"
	Rows           int           `json:"rows"`
	Cols           int           `json:"cols"`
	XAxis          *AxisSnapshot `json:"x_axis,omitempty"`
	YAxis          *AxisSnapshot `json:"y_axis,omitempty"`
	Values         any           `json:"values"`
	TxloggerString string        `json:"txlogger_string"`
}

// BinSnapshot is the top-level JSON document produced by ExportBinSnapshot.
type BinSnapshot struct {
	BinFilename string           `json:"bin_filename"`
	BinSHA256   string           `json:"bin_sha256"`
	ExportedAt  string           `json:"exported_at"`
	SymbolCount int              `json:"symbol_count"`
	Symbols     []SymbolSnapshot `json:"symbols"`
}

// PatchChange describes one symbol edit inside a TuningPatch.
type PatchChange struct {
	Symbol         string          `json:"symbol"`
	Reason         string          `json:"reason"`
	Values         json.RawMessage `json:"values,omitempty"`
	TxloggerString string          `json:"txlogger_string,omitempty"`
}

// TuningPatch is the top-level JSON document accepted by ValidatePatch.
type TuningPatch struct {
	TargetBinSHA256 string        `json:"target_bin_sha256,omitempty"`
	Description     string        `json:"description"`
	Changes         []PatchChange `json:"changes"`
	// FromSnapshot is true when the patch was decoded from an edited BinSnapshot
	// JSON ("symbols" array); unchanged symbols are automatically filtered out.
	FromSnapshot bool `json:"-"`
}

// ValidatedChange holds a validated symbol change ready for diff preview and apply.
type ValidatedChange struct {
	Symbol    string
	Reason    string
	Rows      int
	Cols      int
	OldValues []float64
	NewValues []float64
	Deltas    []float64
	Selected  bool
}

// ValidationResult summarizes the result of validating a TuningPatch against a binary.
type ValidationResult struct {
	SHA256Mismatch bool
	ExpectedSHA256 string
	ActualSHA256   string
	Description    string
	Changes        []ValidatedChange
	Unchanged      []ValidatedChange
	Errors         []string
}

// SHA256Hex returns the lowercase hex SHA-256 digest of data.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// DefaultPatchedFilename returns "<dir>/<stem>_patched_<YYYYMMDD_HHMMSS>.bin".
func DefaultPatchedFilename(originalPath string, now time.Time) string {
	dir := filepath.Dir(originalPath)
	base := filepath.Base(originalPath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if ext == "" {
		ext = ".bin"
	}
	name := fmt.Sprintf("%s_patched_%s%s", stem, now.Format("20060102_150405"), ext)
	if dir == "." || dir == "" {
		return name
	}
	return filepath.Join(dir, name)
}

func isCoreTuningSymbol(name string) bool {
	for _, p := range CoreTuningPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func isCalibrationSymbol(sym *symbol.Symbol) bool {
	if sym == nil || sym.Length == 0 || len(sym.Bytes()) != int(sym.Length) {
		return false
	}
	// Accept KONST calibration symbols (0x02) and flash-backed *Adap.* tables
	// (symbol type bit 0x40, e.g. DisplAdap.AD_ScannerSP, LamScannerTab1..4,
	// ScannerSelect), while runtime-only RAM variables are excluded above via
	// len(sym.Bytes()) != int(sym.Length).
	if sym.Type&(symbol.KONST|0x40) != 0 {
		return true
	}
	return strings.Contains(sym.Name, "Cal.") || strings.HasSuffix(sym.Name, "!")
}

// cleanSymbolFloat64s returns sym's engineering-unit values with IEEE-754
// decimal multiplication noise (such as 113 * 0.01 = 1.1300000000000001)
// removed while preserving exact binary fractions.
func cleanSymbolFloat64s(sym *symbol.Symbol) []float64 {
	vals := sym.Float64s()
	for i, v := range vals {
		vals[i] = common.CleanScaledFloat(v, sym.Correctionfactor)
	}
	return vals
}

// symbolDimensions resolves (rows, cols, xAxis, yAxis) for sym.
func symbolDimensions(ecuType symbol.ECUType, fw symbol.FirmwareFile, sym *symbol.Symbol) (rows, cols int, xAxis, yAxis *AxisSnapshot) {
	vals := cleanSymbolFloat64s(sym)
	n := len(vals)
	if n == 0 {
		return 0, 0, nil, nil
	}
	info := symbol.GetInfo(ecuType, sym.Name)
	var xVals, yVals []float64
	if info.X != "" {
		if sx := fw.GetByName(info.X); sx != nil {
			xVals = cleanSymbolFloat64s(sx)
			xAxis = &AxisSnapshot{Name: info.X, Values: xVals}
		}
	}
	if info.Y != "" {
		if sy := fw.GetByName(info.Y); sy != nil {
			yVals = cleanSymbolFloat64s(sy)
			yAxis = &AxisSnapshot{Name: info.Y, Values: yVals}
		}
	}
	if len(xVals) > 0 && len(yVals) > 0 && len(xVals)*len(yVals) == n {
		return len(yVals), len(xVals), xAxis, yAxis
	}
	if len(xVals) == n && n > 1 {
		return 1, n, xAxis, nil
	}
	if len(yVals) == n && n > 1 {
		return 1, n, yAxis, nil
	}
	if n == 1 {
		return 1, 1, xAxis, yAxis
	}
	return 1, n, xAxis, yAxis
}

// SerializeTxloggerString formats a row-major map (row 0 = bottom) into
// txlogger's native clipboard format ("20:0:val:~1:0:val:~...").
func SerializeTxloggerString(zData []float64, cols, rows int) string {
	if cols <= 0 || rows <= 0 || len(zData) == 0 {
		return ""
	}
	tokens := make([]string, 0, len(zData))
	for y := 0; y < rows; y++ {
		r := (rows - 1) - y
		for c := 0; c < cols; c++ {
			idx := r*cols + c
			if idx >= len(zData) {
				continue
			}
			outX := c
			if y == 0 && c == 0 {
				if outX < 10 {
					outX += 20
				} else {
					outX += 200
				}
			}
			tokens = append(tokens, fmt.Sprintf("%d:%d:%s", outX, y, common.FormatCleanFloat(zData[idx])))
		}
	}
	return strings.Join(tokens, ":~") + ":~"
}

// ParseTxloggerString parses txlogger's "x:y:val:~" format into a flat
// row-major slice of length rows*cols.
func ParseTxloggerString(s string, cols, rows int) ([]float64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, fmt.Errorf("empty txlogger_string")
	}
	if cols <= 0 || rows <= 0 {
		return nil, fmt.Errorf("invalid target dimensions %dx%d", rows, cols)
	}
	parts := strings.Split(s, "~")
	out := make([]float64, rows*cols)
	seen := make([]bool, rows*cols)
	count := 0
	for i, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		fields := strings.Split(part, ":")
		if len(fields) < 3 {
			continue
		}
		x, err := strconv.Atoi(strings.TrimSpace(fields[0]))
		if err != nil {
			return nil, fmt.Errorf("invalid x coordinate %q: %w", fields[0], err)
		}
		if i == 0 {
			if x >= 200 {
				x -= 200
			} else if x >= 20 {
				x -= 20
			}
		}
		y, err := strconv.Atoi(strings.TrimSpace(fields[1]))
		if err != nil {
			return nil, fmt.Errorf("invalid y coordinate %q: %w", fields[1], err)
		}
		val, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(fields[2]), ",", "."), 64)
		if err != nil {
			return nil, fmt.Errorf("invalid value %q: %w", fields[2], err)
		}
		r := (rows - 1) - y
		if x < 0 || x >= cols || r < 0 || r >= rows {
			return nil, fmt.Errorf("cell (%d,%d) out of bounds for %dx%d map", x, y, rows, cols)
		}
		idx := r*cols + x
		out[idx] = val
		if !seen[idx] {
			seen[idx] = true
			count++
		}
	}
	if count != rows*cols {
		return nil, fmt.Errorf("txlogger_string provided %d unique cells, expected %d (%dx%d)", count, rows*cols, rows, cols)
	}
	return out, nil
}

// IsCoreTuningSymbol reports whether name belongs to the Core Tuning Maps preset.
func IsCoreTuningSymbol(name string) bool {
	return isCoreTuningSymbol(name)
}

// AccessibleCalibrationSymbols returns the sorted names of all calibration
// symbols in fw that can be exported into a BinSnapshot.
func AccessibleCalibrationSymbols(fw symbol.FirmwareFile) []string {
	if fw == nil {
		return nil
	}
	var names []string
	for _, sym := range fw.Symbols() {
		if !isCalibrationSymbol(sym) {
			continue
		}
		if len(sym.Float64s()) == 0 {
			continue
		}
		names = append(names, sym.Name)
	}
	sort.Slice(names, func(i, j int) bool {
		return strings.ToLower(names[i]) < strings.ToLower(names[j])
	})
	return names
}

// ExportBinSnapshot exports calibration symbols from fw into a BinSnapshot.
func ExportBinSnapshot(
	ecuType symbol.ECUType,
	fw symbol.FirmwareFile,
	binFilename string,
	rawBin []byte,
	filter ExportFilter,
) (*BinSnapshot, error) {
	return exportBinSnapshot(ecuType, fw, binFilename, rawBin, filter, nil)
}

// ExportBinSnapshotSelected exports only the explicitly named calibration
// symbols from fw into a BinSnapshot.
func ExportBinSnapshotSelected(
	ecuType symbol.ECUType,
	fw symbol.FirmwareFile,
	binFilename string,
	rawBin []byte,
	selectedSymbols []string,
) (*BinSnapshot, error) {
	if len(selectedSymbols) == 0 {
		return nil, fmt.Errorf("no symbols selected for export")
	}
	allow := make(map[string]bool, len(selectedSymbols))
	for _, name := range selectedSymbols {
		allow[name] = true
	}
	return exportBinSnapshot(ecuType, fw, binFilename, rawBin, FilterSelectedSymbols, allow)
}

func exportBinSnapshot(
	ecuType symbol.ECUType,
	fw symbol.FirmwareFile,
	binFilename string,
	rawBin []byte,
	filter ExportFilter,
	selected map[string]bool,
) (*BinSnapshot, error) {
	if fw == nil {
		return nil, fmt.Errorf("no firmware binary loaded")
	}
	if len(rawBin) == 0 {
		if raw, ok := fw.(interface{ Bytes() []byte }); ok {
			rawBin = raw.Bytes()
		} else if binFilename != "" {
			rawBin, _ = os.ReadFile(binFilename)
		}
	}
	if filter == "" {
		filter = FilterCoreTuningMaps
	}

	syms := slices.Clone(fw.Symbols())
	sort.Slice(syms, func(i, j int) bool {
		return strings.ToLower(syms[i].Name) < strings.ToLower(syms[j].Name)
	})

	exported := make([]SymbolSnapshot, 0, len(syms))
	for _, sym := range syms {
		if !isCalibrationSymbol(sym) {
			continue
		}
		if filter == FilterCoreTuningMaps && !isCoreTuningSymbol(sym.Name) {
			continue
		}
		if filter == FilterSelectedSymbols && !selected[sym.Name] {
			continue
		}
		vals := cleanSymbolFloat64s(sym)
		if len(vals) == 0 {
			continue
		}
		rows, cols, xAxis, yAxis := symbolDimensions(ecuType, fw, sym)
		if rows == 0 || cols == 0 {
			continue
		}

		var typ string
		var jsonVals any
		switch {
		case rows == 1 && cols == 1:
			typ = "scalar"
			jsonVals = vals
		case rows == 1:
			typ = "1D"
			jsonVals = vals
		default:
			typ = "2D"
			grid := make([][]float64, rows)
			for r := 0; r < rows; r++ {
				row := make([]float64, cols)
				copy(row, vals[r*cols:(r+1)*cols])
				grid[r] = row
			}
			jsonVals = grid
		}

		exported = append(exported, SymbolSnapshot{
			Name:           sym.Name,
			Type:           typ,
			Rows:           rows,
			Cols:           cols,
			XAxis:          xAxis,
			YAxis:          yAxis,
			Values:         jsonVals,
			TxloggerString: SerializeTxloggerString(vals, cols, rows),
		})
	}

	return &BinSnapshot{
		BinFilename: filepath.Base(binFilename),
		BinSHA256:   SHA256Hex(rawBin),
		ExportedAt:  time.Now().UTC().Format(time.RFC3339),
		SymbolCount: len(exported),
		Symbols:     exported,
	}, nil
}

// WriteBinSnapshot writes snap as formatted JSON to path.
func WriteBinSnapshot(path string, snap *BinSnapshot) error {
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o644)
}

// WriteTuningPatch writes patch as formatted JSON to path.
func WriteTuningPatch(path string, patch *TuningPatch) error {
	raw, err := json.MarshalIndent(patch, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o644)
}

// BuildDiffPatch compares baseFW against sourceFW and builds a TuningPatch
// containing ONLY symbols whose flash data differs between the two binaries,
// taking the new values from sourceFW and targeting baseFW (target_bin_sha256).
func BuildDiffPatch(
	ecuType symbol.ECUType,
	baseFW, sourceFW symbol.FirmwareFile,
	baseRaw []byte,
	description string,
) (*TuningPatch, error) {
	if baseFW == nil || sourceFW == nil {
		return nil, fmt.Errorf("both base and source binaries are required")
	}
	if len(baseRaw) == 0 {
		if raw, ok := baseFW.(interface{ Bytes() []byte }); ok {
			baseRaw = raw.Bytes()
		}
	}

	syms := slices.Clone(baseFW.Symbols())
	sort.Slice(syms, func(i, j int) bool {
		return strings.ToLower(syms[i].Name) < strings.ToLower(syms[j].Name)
	})

	changes := make([]PatchChange, 0)
	for _, baseSym := range syms {
		if baseSym.Length == 0 || len(baseSym.Bytes()) != int(baseSym.Length) {
			continue
		}
		srcSym := sourceFW.GetByName(baseSym.Name)
		if srcSym == nil || srcSym.Length != baseSym.Length || len(srcSym.Bytes()) != int(srcSym.Length) {
			continue
		}
		if bytes.Equal(baseSym.Bytes(), srcSym.Bytes()) {
			continue
		}

		baseVals := cleanSymbolFloat64s(baseSym)
		srcVals := cleanSymbolFloat64s(srcSym)
		if len(srcVals) == 0 || len(srcVals) != len(baseVals) {
			continue
		}
		rows, cols, _, _ := symbolDimensions(ecuType, sourceFW, srcSym)
		if rows*cols != len(srcVals) {
			rows, cols = 1, len(srcVals)
		}

		changedCells := 0
		for i := range srcVals {
			if math.Abs(srcVals[i]-baseVals[i]) > 1e-9 {
				changedCells++
			}
		}

		var jsonVals any
		if rows > 1 && cols > 1 {
			grid := make([][]float64, rows)
			for r := 0; r < rows; r++ {
				row := make([]float64, cols)
				copy(row, srcVals[r*cols:(r+1)*cols])
				grid[r] = row
			}
			jsonVals = grid
		} else {
			jsonVals = srcVals
		}
		rawVals, err := json.Marshal(jsonVals)
		if err != nil {
			return nil, fmt.Errorf("marshal %s: %w", srcSym.Name, err)
		}

		changes = append(changes, PatchChange{
			Symbol:         srcSym.Name,
			Reason:         fmt.Sprintf("Changed in binary compare (%d/%d cells)", changedCells, len(srcVals)),
			Values:         rawVals,
			TxloggerString: SerializeTxloggerString(srcVals, cols, rows),
		})
	}

	if len(changes) == 0 {
		return nil, fmt.Errorf("no differing symbols with matching dimensions found")
	}

	return &TuningPatch{
		TargetBinSHA256: SHA256Hex(baseRaw),
		Description:     description,
		Changes:         changes,
	}, nil
}

// ReadTuningPatch reads and decodes a TuningPatch JSON file from path. It also
// accepts an edited BinSnapshot JSON ("symbols" array) directly.
func ReadTuningPatch(path string) (*TuningPatch, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var p TuningPatch
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("invalid patch JSON: %w", err)
	}
	if len(p.Changes) > 0 {
		return &p, nil
	}

	// Fallback: accept an edited BinSnapshot JSON ("symbols" array)
	var snap struct {
		BinFilename string `json:"bin_filename"`
		BinSHA256   string `json:"bin_sha256"`
		Symbols     []struct {
			Name           string          `json:"name"`
			Values         json.RawMessage `json:"values,omitempty"`
			TxloggerString string          `json:"txlogger_string,omitempty"`
		} `json:"symbols"`
	}
	if err := json.Unmarshal(raw, &snap); err == nil && len(snap.Symbols) > 0 {
		p.FromSnapshot = true
		if p.TargetBinSHA256 == "" {
			p.TargetBinSHA256 = snap.BinSHA256
		}
		if p.Description == "" {
			if snap.BinFilename != "" {
				p.Description = "Edited snapshot: " + snap.BinFilename
			} else {
				p.Description = "Edited bin snapshot"
			}
		}
		p.Changes = make([]PatchChange, 0, len(snap.Symbols))
		for _, s := range snap.Symbols {
			p.Changes = append(p.Changes, PatchChange{
				Symbol:         s.Name,
				Reason:         "Edited in snapshot JSON",
				Values:         s.Values,
				TxloggerString: s.TxloggerString,
			})
		}
	}
	return &p, nil
}

// symbolEngineeringBounds computes the inclusive min/max engineering-unit bounds
// representable by sym's underlying raw integer type and correction factor.
func symbolEngineeringBounds(sym *symbol.Symbol) (minVal, maxVal float64) {
	signed := sym.Type&symbol.SIGNED == symbol.SIGNED
	char := sym.Type&symbol.CHAR == symbol.CHAR
	long := sym.Type&symbol.LONG == symbol.LONG
	bits := 16
	switch {
	case char && long:
		signed = true
	case char:
		bits = 8
	case long:
		bits = 32
	}
	var lo, hi float64
	if signed {
		lo = -float64(int64(1) << (bits - 1))
		hi = float64((int64(1) << (bits - 1)) - 1)
	} else {
		lo = 0
		hi = float64((uint64(1) << bits) - 1)
	}
	cf := sym.Correctionfactor
	if cf == 0 {
		cf = 1
	}
	offset := symbol.T5Offsets[sym.Name]
	a := lo*cf + offset
	b := hi*cf + offset
	if a > b {
		a, b = b, a
	}
	// Small tolerance for floating-point rounding on boundary values
	tol := math.Abs(cf) * 0.51
	return a - tol, b + tol
}

func parsePatchValues(raw json.RawMessage, rows, cols int) ([]float64, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, fmt.Errorf("empty values")
	}
	// Try scalar number
	var scalar float64
	if err := json.Unmarshal(raw, &scalar); err == nil {
		if rows*cols != 1 {
			return nil, fmt.Errorf("scalar value provided for %dx%d symbol", rows, cols)
		}
		return []float64{scalar}, nil
	}
	// Try flat 1D slice
	var flat []float64
	if err := json.Unmarshal(raw, &flat); err == nil {
		if len(flat) != rows*cols {
			return nil, fmt.Errorf("dimension mismatch: got %d values, expected %d (%dx%d)", len(flat), rows*cols, rows, cols)
		}
		return flat, nil
	}
	// Try 2D slice
	var grid [][]float64
	if err := json.Unmarshal(raw, &grid); err == nil {
		if len(grid) != rows {
			return nil, fmt.Errorf("row count mismatch: got %d rows, expected %d", len(grid), rows)
		}
		out := make([]float64, 0, rows*cols)
		for r, row := range grid {
			if len(row) != cols {
				return nil, fmt.Errorf("col count mismatch at row %d: got %d cols, expected %d", r, len(row), cols)
			}
			out = append(out, row...)
		}
		return out, nil
	}
	return nil, fmt.Errorf("values must be a number, 1D array, or 2D array")
}

// ValidatePatch validates every symbol in patch against fw: existence, exact
// dimensions, and data-type min/max bounds.
func ValidatePatch(
	ecuType symbol.ECUType,
	fw symbol.FirmwareFile,
	rawBin []byte,
	patch *TuningPatch,
) *ValidationResult {
	res := &ValidationResult{}
	if patch == nil {
		res.Errors = append(res.Errors, "patch is nil")
		return res
	}
	res.Description = patch.Description
	if fw == nil {
		res.Errors = append(res.Errors, "no firmware binary loaded")
		return res
	}
	if len(rawBin) == 0 {
		if raw, ok := fw.(interface{ Bytes() []byte }); ok {
			rawBin = raw.Bytes()
		}
	}
	res.ActualSHA256 = SHA256Hex(rawBin)
	res.ExpectedSHA256 = strings.ToLower(strings.TrimSpace(patch.TargetBinSHA256))
	if res.ExpectedSHA256 != "" && res.ExpectedSHA256 != res.ActualSHA256 {
		res.SHA256Mismatch = true
	}

	if len(patch.Changes) == 0 {
		res.Errors = append(res.Errors, "patch contains no changes")
		return res
	}

	for _, ch := range patch.Changes {
		sym := fw.GetByName(ch.Symbol)
		if sym == nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: symbol not found in loaded binary", ch.Symbol))
			continue
		}
		if sym.Length == 0 || len(sym.Bytes()) != int(sym.Length) {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: symbol is not stored in flash (length=%d, bytes=%d)", ch.Symbol, sym.Length, len(sym.Bytes())))
			continue
		}
		oldVals := cleanSymbolFloat64s(sym)
		rows, cols, _, _ := symbolDimensions(ecuType, fw, sym)
		if rows*cols != len(oldVals) {
			rows, cols = 1, len(oldVals)
		}

		var newVals []float64
		var err error
		hasVals := len(bytesTrimSpace(ch.Values)) > 0 && string(bytesTrimSpace(ch.Values)) != "null"
		hasStr := strings.TrimSpace(ch.TxloggerString) != ""
		switch {
		case hasVals && hasStr:
			// When both are present (e.g. an edited BinSnapshot), prefer whichever
			// field actually differs from the loaded binary so editing "values"
			// alone works without also hand-editing "txlogger_string".
			valsParsed, vErr := parsePatchValues(ch.Values, rows, cols)
			strParsed, sErr := ParseTxloggerString(ch.TxloggerString, cols, rows)
			if vErr != nil && sErr != nil {
				err = vErr
			} else if vErr == nil && hasDiff(oldVals, valsParsed) {
				newVals = valsParsed
			} else if sErr == nil && hasDiff(oldVals, strParsed) {
				newVals = strParsed
			} else if vErr == nil {
				newVals = valsParsed
			} else {
				newVals = strParsed
			}
		case hasStr:
			newVals, err = ParseTxloggerString(ch.TxloggerString, cols, rows)
		case hasVals:
			newVals, err = parsePatchValues(ch.Values, rows, cols)
		default:
			err = fmt.Errorf("must specify either values or txlogger_string")
		}
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", ch.Symbol, err))
			continue
		}
		if len(newVals) != len(oldVals) {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: element count mismatch (got %d, expected %d)", ch.Symbol, len(newVals), len(oldVals)))
			continue
		}

		// For edited snapshots, track untouched symbols separately so the diff
		// preview lists modified maps while still allowing ECU upload when no
		// differences are detected against the loaded binary.
		unchanged := patch.FromSnapshot && !hasDiff(oldVals, newVals)

		minB, maxB := symbolEngineeringBounds(sym)
		boundErr := false
		for i, v := range newVals {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				res.Errors = append(res.Errors, fmt.Sprintf("%s[%d]: non-finite value", ch.Symbol, i))
				boundErr = true
				break
			}
			if v < minB || v > maxB {
				res.Errors = append(res.Errors, fmt.Sprintf("%s[%d]: value %g out of representable range [%g, %g]", ch.Symbol, i, v, minB, maxB))
				boundErr = true
				break
			}
		}
		if boundErr {
			continue
		}

		deltas := make([]float64, len(oldVals))
		for i := range oldVals {
			deltas[i] = newVals[i] - oldVals[i]
		}
		vc := ValidatedChange{
			Symbol:    ch.Symbol,
			Reason:    ch.Reason,
			Rows:      rows,
			Cols:      cols,
			OldValues: oldVals,
			NewValues: newVals,
			Deltas:    deltas,
			Selected:  true,
		}
		if unchanged {
			res.Unchanged = append(res.Unchanged, vc)
		} else {
			res.Changes = append(res.Changes, vc)
		}
	}
	if patch.FromSnapshot && len(res.Changes) == 0 && len(res.Errors) == 0 {
		res.Errors = append(res.Errors, "no modified symbols found in snapshot (all values match the loaded binary)")
	}
	return res
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

func hasDiff(a, b []float64) bool {
	if len(a) != len(b) {
		return true
	}
	for i := range a {
		if math.Abs(a[i]-b[i]) > 1e-9 {
			return true
		}
	}
	return false
}

// ApplyValidatedChanges applies all selected ValidatedChanges to fw in memory
// and saves the updated binary (with recalculated checksums) to outputPath.
func ApplyValidatedChanges(fw symbol.FirmwareFile, changes []ValidatedChange, outputPath string) (int, error) {
	if fw == nil {
		return 0, fmt.Errorf("no firmware binary loaded")
	}
	if strings.TrimSpace(outputPath) == "" {
		return 0, fmt.Errorf("output path is required")
	}
	applied := 0
	for _, ch := range changes {
		if !ch.Selected {
			continue
		}
		sym := fw.GetByName(ch.Symbol)
		if sym == nil {
			return applied, fmt.Errorf("symbol %s not found", ch.Symbol)
		}
		if err := sym.SetData(sym.EncodeFloat64s(ch.NewValues)); err != nil {
			return applied, fmt.Errorf("%s: %w", ch.Symbol, err)
		}
		applied++
	}
	if applied == 0 {
		return 0, fmt.Errorf("no changes selected to apply")
	}
	if err := fw.Save(outputPath); err != nil {
		return applied, fmt.Errorf("failed to save patched binary: %w", err)
	}
	return applied, nil
}
