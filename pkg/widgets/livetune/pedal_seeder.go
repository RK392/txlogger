package livetune

import (
	"fmt"
	"slices"

	symbol "github.com/roffe/ecusymbol"
)

// BstKnkCal.MaxAirmassAu and BstKnkCal.MaxAirmass are 2D 16x16 uint16 (512-byte)
// airmass ceiling tables that cap m_Request upstream of boost control while
// leaving Out.X_AccPedal (0–100%) and kickdown completely stock for the AW55-50
// TCM. Writing min(original[r,c], targetMgC) preserves knock-pullback safety on
// negative-offset columns.
const (
	MaxAirmassAuSymbol = "BstKnkCal.MaxAirmassAu"
	MaxAirmassSymbol   = "BstKnkCal.MaxAirmass"
)

var maxAirmassSymbols = []string{MaxAirmassAuSymbol, MaxAirmassSymbol}

// MaxAirClamp snapshots the original BstKnkCal.MaxAirmassAu and
// BstKnkCal.MaxAirmass tables and clamps every cell to
// min(original[i], targetMgC) in SRAM with read-back verification.
type MaxAirClamp struct {
	session *Session

	origSnapshots map[string][]float64 // backed-up original values per symbol
	modified      bool
	clampedTarget float64
}

// NewMaxAirClamp creates a MaxAirClamp bound to session.
func NewMaxAirClamp(session *Session) *MaxAirClamp {
	return &MaxAirClamp{
		session:       session,
		origSnapshots: make(map[string][]float64),
	}
}

// IsModified reports whether BstKnkCal.MaxAirmassAu / MaxAirmass have been clamped in this session.
func (c *MaxAirClamp) IsModified() bool {
	return c.modified
}

// ClampedTarget returns the last applied ceiling target airmass (mg/c).
func (c *MaxAirClamp) ClampedTarget() float64 {
	return c.clampedTarget
}

// OriginalSnapshot returns a copy of the backed-up original BstKnkCal.MaxAirmassAu values
// (falling back to BstKnkCal.MaxAirmass if Au is absent).
func (c *MaxAirClamp) OriginalSnapshot() []float64 {
	if snap, ok := c.origSnapshots[MaxAirmassAuSymbol]; ok {
		return slices.Clone(snap)
	}
	return slices.Clone(c.origSnapshots[MaxAirmassSymbol])
}

func (c *MaxAirClamp) resolveSymbols() ([]*symbol.Symbol, error) {
	if c.session == nil || c.session.ShadowFW() == nil {
		return nil, fmt.Errorf("no binary loaded")
	}
	fw := c.session.ShadowFW()
	var syms []*symbol.Symbol
	for _, name := range maxAirmassSymbols {
		if sym := fw.GetByName(name); sym != nil && len(sym.Float64s()) > 0 {
			syms = append(syms, sym)
		}
	}
	if len(syms) == 0 {
		return nil, fmt.Errorf("neither %s nor %s found in binary", MaxAirmassAuSymbol, MaxAirmassSymbol)
	}
	return syms, nil
}

// ClampMaxAirmass backs up the original BstKnkCal.MaxAirmassAu and
// BstKnkCal.MaxAirmass tables on first use, writes min(original[i], targetMgC)
// to every cell in SRAM (never raising any cell above its flash value,
// preserving knock-pullback safety on negative-offset columns), and verifies
// each write via SRAM read-back.
func (c *MaxAirClamp) ClampMaxAirmass(targetMgC float64) error {
	if targetMgC <= 0 {
		return fmt.Errorf("target airmass must be positive (got %.1f)", targetMgC)
	}
	syms, err := c.resolveSymbols()
	if err != nil {
		return err
	}
	for _, sym := range syms {
		if _, saved := c.origSnapshots[sym.Name]; !saved {
			c.origSnapshots[sym.Name] = slices.Clone(sym.Float64s())
		}
		orig := c.origSnapshots[sym.Name]
		updated := slices.Clone(orig)
		for i, v := range updated {
			if v > targetMgC {
				updated[i] = targetMgC
			}
		}
		payload := sym.EncodeFloat64s(updated)
		if err := c.session.UploadSymbolWithRetry(sym.Name, payload, DefaultMaxRetries, DefaultRetryDelaysMS); err != nil {
			return err
		}
		if err := c.session.VerifySRAMBytes(sym.Name, payload); err != nil {
			return err
		}
	}
	c.modified = true
	c.clampedTarget = targetMgC
	return nil
}

// RestoreOriginalMaxAirmass restores the backed-up original
// BstKnkCal.MaxAirmassAu and BstKnkCal.MaxAirmass tables to SRAM and verifies
// each restore via SRAM read-back.
func (c *MaxAirClamp) RestoreOriginalMaxAirmass() error {
	if !c.modified || len(c.origSnapshots) == 0 {
		return nil
	}
	syms, err := c.resolveSymbols()
	if err != nil {
		return err
	}
	for _, sym := range syms {
		orig, ok := c.origSnapshots[sym.Name]
		if !ok || len(orig) == 0 {
			continue
		}
		payload := sym.EncodeFloat64s(orig)
		if err := c.session.UploadSymbolWithRetry(sym.Name, payload, DefaultMaxRetries, DefaultRetryDelaysMS); err != nil {
			return err
		}
		if err := c.session.VerifySRAMBytes(sym.Name, payload); err != nil {
			return err
		}
	}
	c.modified = false
	c.clampedTarget = 0
	return nil
}
