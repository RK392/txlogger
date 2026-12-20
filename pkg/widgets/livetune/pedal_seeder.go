package livetune

import (
	"fmt"
	"slices"

	symbol "github.com/roffe/ecusymbol"
)

const PedalMapSymbol = "PedalMapCal.m_RequestMap"

// PedalSeeder snapshots the original top two pedal-demand rows of
// PedalMapCal.m_RequestMap and seeds them with a controlled target m_Request
// across all RPM columns via UploadSymbolWithRetry.
type PedalSeeder struct {
	session *Session

	rows, cols    int
	origSnapshot  []float64 // full original PedalMapCal.m_RequestMap values
	origTopTwo    []float64 // original top two pedal rows (2*cols values)
	modified      bool
	seededTarget  float64
}

// NewPedalSeeder creates a PedalSeeder bound to session.
func NewPedalSeeder(session *Session) *PedalSeeder {
	return &PedalSeeder{session: session}
}

// IsModified reports whether the top two pedal rows have been modified in this session.
func (p *PedalSeeder) IsModified() bool {
	return p.modified
}

// SeededTarget returns the last seeded target m_Request (mg/c).
func (p *PedalSeeder) SeededTarget() float64 {
	return p.seededTarget
}

// OriginalTopTwoRows returns a copy of the snapshotted original top two rows.
func (p *PedalSeeder) OriginalTopTwoRows() []float64 {
	return slices.Clone(p.origTopTwo)
}

func (p *PedalSeeder) resolveDimensions() (rows, cols int, sym *symbol.Symbol, err error) {
	if p.session == nil || p.session.ShadowFW() == nil {
		return 0, 0, nil, fmt.Errorf("no binary loaded")
	}
	fw := p.session.ShadowFW()
	sym = fw.GetByName(PedalMapSymbol)
	if sym == nil {
		return 0, 0, nil, fmt.Errorf("symbol %s not found in binary", PedalMapSymbol)
	}
	vals := sym.Float64s()
	if len(vals) < 2 {
		return 0, 0, nil, fmt.Errorf("%s has too few elements (%d)", PedalMapSymbol, len(vals))
	}
	// X axis = PedalMapCal.n_EngineMap (RPM columns), Y axis = PedalMapCal.X_PedalMap (pedal rows)
	if sx, sy := fw.GetByName("PedalMapCal.n_EngineMap"), fw.GetByName("PedalMapCal.X_PedalMap"); sx != nil && sy != nil {
		c, r := len(sx.Float64s()), len(sy.Float64s())
		if r >= 2 && c >= 1 && r*c == len(vals) {
			return r, c, sym, nil
		}
	}
	// Fallback: standard T7 PedalMapCal is 10 pedal rows x 8 RPM cols (or 16x8)
	if len(vals)%8 == 0 && len(vals)/8 >= 2 {
		return len(vals) / 8, 8, sym, nil
	}
	return 2, len(vals) / 2, sym, nil
}

// SeedTopTwoRows snapshots the original top two pedal-demand rows on first use,
// fills both top rows across all RPM columns with targetMgC, and uploads to
// SRAM via UploadSymbolWithRetry.
func (p *PedalSeeder) SeedTopTwoRows(targetMgC float64) error {
	if targetMgC <= 0 {
		return fmt.Errorf("target airmass must be positive (got %.1f)", targetMgC)
	}
	rows, cols, sym, err := p.resolveDimensions()
	if err != nil {
		return err
	}
	cur := sym.Float64s()
	if !p.modified && len(p.origSnapshot) == 0 {
		p.rows = rows
		p.cols = cols
		p.origSnapshot = slices.Clone(cur)
		p.origTopTwo = slices.Clone(cur[(rows-2)*cols:])
	}

	updated := slices.Clone(cur)
	start := (rows - 2) * cols
	for i := start; i < rows*cols; i++ {
		updated[i] = targetMgC
	}
	payload := sym.EncodeFloat64s(updated)
	if err := p.session.UploadSymbolWithRetry(PedalMapSymbol, payload, DefaultMaxRetries, DefaultRetryDelaysMS); err != nil {
		return err
	}
	p.modified = true
	p.seededTarget = targetMgC
	return nil
}

// RestoreOriginalRows restores the snapshotted top two pedal-demand rows back
// into SRAM via UploadSymbolWithRetry (leaving original_bin untouched).
func (p *PedalSeeder) RestoreOriginalRows() error {
	if !p.modified || len(p.origTopTwo) == 0 {
		return nil
	}
	_, _, sym, err := p.resolveDimensions()
	if err != nil {
		return err
	}
	cur := sym.Float64s()
	restored := slices.Clone(cur)
	start := (p.rows - 2) * p.cols
	if start >= 0 && start+len(p.origTopTwo) <= len(restored) {
		copy(restored[start:], p.origTopTwo)
	} else if len(p.origSnapshot) == len(restored) {
		copy(restored, p.origSnapshot)
	}
	payload := sym.EncodeFloat64s(restored)
	if err := p.session.UploadSymbolWithRetry(PedalMapSymbol, payload, DefaultMaxRetries, DefaultRetryDelaysMS); err != nil {
		return err
	}
	p.modified = false
	p.seededTarget = 0
	return nil
}
