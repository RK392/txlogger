package datalogger

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/roffe/gocan/v2/t7kwp"
)

// t7SoftwareVersionID is the ECU identification field holding the software
// version, e.g. "EU0DF25O.55P". A binary carries it in its header under the same ID.
const t7SoftwareVersionID = 0x95

// ErrStillConnecting is returned by CheckBin until the ECU has been identified.
var ErrStillConnecting = errors.New("still connecting to the ECU, try again in a moment")

// softwareVersion is the ECU's software version as read at connect.
type softwareVersion struct {
	mu      sync.Mutex
	pending bool   // connecting: the version has not been read yet
	value   string // empty when the ECU did not report one
}

func (v *softwareVersion) set(value string, pending bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.value, v.pending = value, pending
}

func trimVersion(s string) string { return strings.Trim(s, "\x00 ") }

// CheckBin reports an error if a binary with software version binVersion must
// not be used to write to the connected ECU, because symbol addresses differ
// between software versions. If either version is unknown there is nothing to
// compare and it returns nil.
func (bl *BaseLogger) CheckBin(binVersion string) error {
	bl.ecuVersion.mu.Lock()
	defer bl.ecuVersion.mu.Unlock()
	if bl.ecuVersion.pending {
		return ErrStillConnecting
	}
	ecu, bin := bl.ecuVersion.value, trimVersion(binVersion)
	if ecu == "" || bin == "" || ecu == bin {
		return nil
	}
	return fmt.Errorf("writing to the ECU is blocked: it runs software %s but the .bin is %s, so its addresses do not match. Open the .bin that matches the ECU", ecu, bin)
}

// CheckBin implements the check of the wrapped logger. Loggers that do not
// identify the ECU allow every binary.
func (d *Client) CheckBin(binVersion string) error {
	if c, ok := d.IClient.(interface{ CheckBin(string) error }); ok {
		return c.CheckBin(binVersion)
	}
	return nil
}

// readT7Version reads the ECU's software version once, before logging starts,
// and tells the user whether it matches the loaded binary. Logging goes on
// either way: a version that cannot be read only costs the check.
func (bl *BaseLogger) readT7Version(ctx context.Context, kwp *t7kwp.Client) {
	var raw []byte
	var err error
	for range 2 {
		if raw, err = kwp.ReadECUIdentification(ctx, t7SoftwareVersionID); err == nil {
			break
		}
	}
	ecu := trimVersion(string(raw))
	bl.ecuVersion.set(ecu, false)

	switch bin := trimVersion(bl.BinVersion); {
	case ecu == "":
		bl.OnMessage(fmt.Sprintf("WARNING: could not read the ECU's software version, so it is not checked against the .bin (%v)", err))
	case bin == "":
		bl.OnMessage(fmt.Sprintf("ECU software version %s (the .bin has none to compare with)", ecu))
	case bl.CheckBin(bin) != nil:
		bl.OnMessage("WARNING: " + bl.CheckBin(bin).Error())
	default:
		bl.OnMessage(fmt.Sprintf("ECU software version %s matches the .bin", ecu))
	}
}
