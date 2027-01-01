package datalogger

import (
	"errors"
	"strings"
	"testing"
	"time"

	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/ecusim"
)

// The T7 logger reads the ECU's software version once at connect and only
// objects to a binary whose version is known to differ. Logging always goes on.
func TestT7BinVersionCheck(t *testing.T) {
	const ecuVersion = "EU0DF25O.55P"
	for _, c := range []struct {
		name    string
		ident   map[byte]string
		bin     string
		blocked bool
		message string
	}{
		{"match", map[byte]string{0x95: ecuVersion + "\x00"}, ecuVersion + "\x00", false, "matches the .bin"},
		{"mismatch", map[byte]string{0x95: ecuVersion}, "EU0DF18O.55P\x00", true, "WARNING: writing to the ECU is blocked"},
		{"ECU has none", nil, ecuVersion, false, "WARNING: could not read"},
		{"bin has none", map[byte]string{0x95: ecuVersion}, "", false, "none to compare with"},
	} {
		t.Run(c.name, func(t *testing.T) {
			sim := &ecusim.T7{Ident: c.ident}
			sim.SetSymbol(100, []byte{0, 7})
			msgs := newMsgLog(t)
			cfg := testCfg(t, "T7", obd(sim), []*symbol.Symbol{{Name: "MAF.m_AirInlet", Number: 100, Length: 2, Correctionfactor: 1}}, msgs)
			cfg.BinVersion = c.bin
			rec := newRecWriter()
			inner, _ := NewT7(cfg, rec)
			cl := &Client{IClient: inner, cfg: cfg}
			if err := cl.CheckBin(c.bin); !errors.Is(err, ErrStillConnecting) {
				t.Errorf("before connecting: %v, want ErrStillConnecting", err)
			}
			runLogger(t, inner)
			if row := rec.waitRows(t, 2, 10*time.Second)[1]; row.text["MAF.m_AirInlet"] != "7" {
				t.Errorf("row %v", row.text)
			}
			if !msgs.has(c.message) {
				t.Errorf("no message containing %q", c.message)
			}
			err := cl.CheckBin(c.bin)
			if (err != nil) != c.blocked {
				t.Errorf("CheckBin = %v, want blocked %v", err, c.blocked)
			}
			if c.blocked && !(strings.Contains(err.Error(), ecuVersion) && strings.Contains(err.Error(), "EU0DF18O.55P")) {
				t.Errorf("error does not name both versions: %v", err)
			}
		})
	}
}
