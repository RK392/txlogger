package livetune

import (
	"fmt"
	"slices"

	symbol "github.com/roffe/ecusymbol"
)

const PedalMapSymbol = "PedalMapCal.m_RequestMap"

// PedalSeeder snapshots the original PedalMapCal.m_RequestMap and clamps all
// cells exceeding a target m_Request ceiling via UploadSymbolWithRetry, keeping
// lower-demand cells untouched for normal drivability.
type PedalSeeder struct {
	session *Session

	rows, cols   int
	origSnapshot []float64 // full original PedalMapCal.m_RequestMap values
	modified     bool
	seededTarget float64
}

// NewPedalSeeder creates a PedalSeeder bound to session.
func NewPedalSeeder(session *Session) *PedalSeeder {
	return &PedalSeeder{session: session}
}

// IsModified reports whether PedalMapCal.m_RequestMap has been modified in this session.
func (p *PedalSeeder) IsModified() bool {
	return p.modified
}

// SeededTarget returns the last applied ceiling target m_Request (mg/c).
func (p *PedalSeeder) SeededTarget() float64 {
	return p.seededTarget
}

// OriginalSnapshot returns a copy of the snapshotted original pedal map values.
func (p *PedalSeeder) OriginalSnapshot() []float64 {
	return slices.Clone(p.origSnapshot)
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

// ClampPedalMap snapshots the original PedalMapCal.m_RequestMap on first use,
// clamps every cell above targetMgC down to targetMgC (starting from the
// original snapshot so raising targetMgC later uncovers original values up to
// the new ceiling), and uploads to SRAM via UploadSymbolWithRetry.
func (p *PedalSeeder) ClampPedalMap(targetMgC float64) error {
	if targetMgC <= 0 {
		return fmt.Errorf("target airmass must be positive (got %.1f)", targetMgC)
	}
	rows, cols, sym, err := p.resolveDimensions()
	if err != nil {
		return err
	}
	if !p.modified && len(p.origSnapshot) == 0 {
		p.rows = rows
		p.cols = cols
		p.origSnapshot = slices.Clone(sym.Float64s())
	}

	updated := slices.Clone(p.origSnapshot)
	for i, v := range updated {
		if v > targetMgC {
			updated[i] = targetMgC
		}
	}
	payload := sym.EncodeFloat64s(updated)
	if err := p.session.UploadSymbolWithRetry(PedalMapSymbol, payload, DefaultMaxRetries, DefaultRetryDelaysMS); err != nil {
		return err
	}
	p.modified = true
	p.seededTarget = targetMgC
	return nil
}

// RestoreOriginalMap restores the full snapshotted original PedalMapCal.m_RequestMap
// back into SRAM via UploadSymbolWithRetry (leaving original_bin untouched).
func (p *PedalSeeder) RestoreOriginalMap() error {
	if !p.modified || len(p.origSnapshot) == 0 {
		return nil
	}
	_, _, sym, err := p.resolveDimensions()
	if err != nil {
		return err
	}
	payload := sym.EncodeFloat64s(p.origSnapshot)
	if err := p.session.UploadSymbolWithRetry(PedalMapSymbol, payload, DefaultMaxRetries, DefaultRetryDelaysMS); err != nil {
		return err
	}
	p.modified = false
	p.seededTarget = 0
	return nil
}
