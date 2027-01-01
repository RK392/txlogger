package livetune

import (
	"errors"
	"fmt"
	"slices"
	"sync"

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

// MaxAirClamp temporarily clamps every cell of BstKnkCal.MaxAirmassAu and
// BstKnkCal.MaxAirmass to min(original[i], targetMgC) in SRAM with read-back
// verification. The shadow binary always keeps the original tables, so the
// clamp can never end up in a saved .bin.
type MaxAirClamp struct {
	session *Session

	opMu sync.Mutex // serializes clamp / restore SRAM sequences

	mu            sync.Mutex      // guards the fields below, never held across SRAM I/O
	touched       map[string]bool // tables that may hold clamped values in SRAM
	clampedTarget float64
}

// NewMaxAirClamp creates a MaxAirClamp bound to session.
func NewMaxAirClamp(session *Session) *MaxAirClamp {
	return &MaxAirClamp{session: session, touched: make(map[string]bool)}
}

// IsModified reports whether either table may hold clamped values in SRAM,
// including after a clamp that failed partway.
func (c *MaxAirClamp) IsModified() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.touched) > 0
}

// ClampedTarget returns the last applied ceiling target airmass (mg/c).
func (c *MaxAirClamp) ClampedTarget() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.clampedTarget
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

// ClampMaxAirmass writes min(original[i], targetMgC) to every cell of
// BstKnkCal.MaxAirmassAu and BstKnkCal.MaxAirmass in SRAM (never raising any
// cell above its original value, preserving knock-pullback safety on
// negative-offset columns), and verifies each write via SRAM read-back.
func (c *MaxAirClamp) ClampMaxAirmass(targetMgC float64) error {
	if targetMgC <= 0 {
		return fmt.Errorf("target airmass must be positive (got %.1f)", targetMgC)
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	syms, err := c.resolveSymbols()
	if err != nil {
		return err
	}
	for _, sym := range syms {
		updated := slices.Clone(sym.Float64s())
		for i, v := range updated {
			updated[i] = min(v, targetMgC)
		}
		payload := sym.EncodeFloat64s(updated)

		// Mark the table before writing: a write that fails may still have
		// reached the ECU and must be undone by a restore.
		c.mu.Lock()
		before := c.touched[sym.Name]
		c.touched[sym.Name] = true
		c.mu.Unlock()
		if err := c.session.WriteRuntimeSRAMWithRetry(sym.Name, payload, DefaultMaxRetries, DefaultRetryDelaysMS, false); err != nil {
			if notSent(err) && !before {
				c.mu.Lock()
				delete(c.touched, sym.Name)
				c.mu.Unlock()
			}
			return err
		}
		if err := c.session.VerifySRAMBytes(sym.Name, payload); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.clampedTarget = targetMgC
	c.mu.Unlock()
	return nil
}

// RestoreOriginalMaxAirmass writes the original tables back to SRAM and
// verifies each via read-back. It is allowed while writes are disarmed, tries
// every clamped table even if one fails, and keeps a failed one marked so a
// later call retries it.
func (c *MaxAirClamp) RestoreOriginalMaxAirmass() error {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if !c.IsModified() {
		return nil
	}
	syms, err := c.resolveSymbols()
	if err != nil {
		return err
	}
	var errs []error
	for _, sym := range syms {
		c.mu.Lock()
		touched := c.touched[sym.Name]
		c.mu.Unlock()
		if !touched {
			continue
		}
		orig := slices.Clone(sym.Bytes())
		if err := c.session.WriteRuntimeSRAMWithRetry(sym.Name, orig, DefaultMaxRetries, DefaultRetryDelaysMS, true); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := c.session.VerifySRAMBytes(sym.Name, orig); err != nil {
			errs = append(errs, err)
			continue
		}
		c.mu.Lock()
		delete(c.touched, sym.Name)
		c.mu.Unlock()
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	c.mu.Lock()
	c.clampedTarget = 0
	c.mu.Unlock()
	return nil
}
