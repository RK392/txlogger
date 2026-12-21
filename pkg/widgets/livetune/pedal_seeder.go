package livetune

import (
	"fmt"
	"slices"

	symbol "github.com/roffe/ecusymbol"
)

// MaxAirTabSymbol is the 1D T7 airmass ceiling table (16 x uint16 = 32 bytes,
// indexed by AirCtrlCal.y_axis [450..5820] RPM). Clamping it acts downstream of
// PedalMapCal so Out.X_AccPedal (0–100%) and kickdown stay completely stock
// for the AW55-50 automatic transmission TCM.
const MaxAirTabSymbol = "AirCtrlCal.m_MaxAirTab"

// MaxAirClamp snapshots the original AirCtrlCal.m_MaxAirTab values and clamps
// every element to min(original[i], targetMgC) in SRAM with read-back verification.
type MaxAirClamp struct {
	session *Session

	origSnapshot  []float64 // backed-up original AirCtrlCal.m_MaxAirTab values
	modified      bool
	clampedTarget float64
}

// NewMaxAirClamp creates a MaxAirClamp bound to session.
func NewMaxAirClamp(session *Session) *MaxAirClamp {
	return &MaxAirClamp{session: session}
}

// IsModified reports whether AirCtrlCal.m_MaxAirTab has been clamped in this session.
func (c *MaxAirClamp) IsModified() bool {
	return c.modified
}

// ClampedTarget returns the last applied ceiling target airmass (mg/c).
func (c *MaxAirClamp) ClampedTarget() float64 {
	return c.clampedTarget
}

// OriginalSnapshot returns a copy of the backed-up original AirCtrlCal.m_MaxAirTab values.
func (c *MaxAirClamp) OriginalSnapshot() []float64 {
	return slices.Clone(c.origSnapshot)
}

func (c *MaxAirClamp) resolveSymbol() (*symbol.Symbol, error) {
	if c.session == nil || c.session.ShadowFW() == nil {
		return nil, fmt.Errorf("no binary loaded")
	}
	sym := c.session.ShadowFW().GetByName(MaxAirTabSymbol)
	if sym == nil {
		return nil, fmt.Errorf("symbol %s not found in binary", MaxAirTabSymbol)
	}
	if len(sym.Float64s()) == 0 {
		return nil, fmt.Errorf("%s has no elements", MaxAirTabSymbol)
	}
	return sym, nil
}

// ClampMaxAirTab backs up the original AirCtrlCal.m_MaxAirTab values on first
// use, writes min(original[i], targetMgC) to all elements in SRAM (never
// raising any cell above its flash value), and verifies the write via SRAM readback.
func (c *MaxAirClamp) ClampMaxAirTab(targetMgC float64) error {
	if targetMgC <= 0 {
		return fmt.Errorf("target airmass must be positive (got %.1f)", targetMgC)
	}
	sym, err := c.resolveSymbol()
	if err != nil {
		return err
	}
	if !c.modified && len(c.origSnapshot) == 0 {
		c.origSnapshot = slices.Clone(sym.Float64s())
	}

	updated := slices.Clone(c.origSnapshot)
	for i, v := range updated {
		if v > targetMgC {
			updated[i] = targetMgC
		}
	}
	payload := sym.EncodeFloat64s(updated)
	if err := c.session.UploadSymbolWithRetry(MaxAirTabSymbol, payload, DefaultMaxRetries, DefaultRetryDelaysMS); err != nil {
		return err
	}
	if err := c.session.VerifySRAMBytes(MaxAirTabSymbol, payload); err != nil {
		return err
	}
	c.modified = true
	c.clampedTarget = targetMgC
	return nil
}

// RestoreOriginalMaxAirTab restores the backed-up original AirCtrlCal.m_MaxAirTab
// values to SRAM and verifies the restore via SRAM readback.
func (c *MaxAirClamp) RestoreOriginalMaxAirTab() error {
	if !c.modified || len(c.origSnapshot) == 0 {
		return nil
	}
	sym, err := c.resolveSymbol()
	if err != nil {
		return err
	}
	payload := sym.EncodeFloat64s(c.origSnapshot)
	if err := c.session.UploadSymbolWithRetry(MaxAirTabSymbol, payload, DefaultMaxRetries, DefaultRetryDelaysMS); err != nil {
		return err
	}
	if err := c.session.VerifySRAMBytes(MaxAirTabSymbol, payload); err != nil {
		return err
	}
	c.modified = false
	c.clampedTarget = 0
	return nil
}
