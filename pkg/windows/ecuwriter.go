package windows

import (
	"errors"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"github.com/roffe/txlogger/pkg/datalogger"
	"github.com/roffe/txlogger/pkg/ecu/t7"
)

// ecuWriter reads and writes ECU RAM on behalf of one loaded binary, and refuses
// writes while that binary's software version differs from the ECU's.
type ecuWriter struct {
	datalogger.IClient
	binVersion string
}

// WriteBlocked returns the reason writes are refused, or nil.
func (w ecuWriter) WriteBlocked() error {
	if c, ok := w.IClient.(interface{ CheckBin(string) error }); ok {
		return c.CheckBin(w.binVersion)
	}
	return nil
}

func (w ecuWriter) SetRAM(address uint32, data []byte) error {
	if err := w.WriteBlocked(); err != nil {
		return err
	}
	return w.IClient.SetRAM(address, data)
}

// ecuWriter returns the connected ECU's RAM for the currently loaded binary.
// Only call it while mw.dlc is set.
func (mw *MainWindow) ecuWriter() ecuWriter {
	return ecuWriter{IClient: mw.dlc, binVersion: mw.binVersion}
}

// t7BinVersion returns the software version in a T7 binary's header, or "" if
// it has none.
func t7BinVersion(data []byte) string {
	v, err := t7.GetHeaderField(data, 0x95)
	if err != nil {
		return ""
	}
	return v
}

// ecuRestorer is a window that changes ECU limits temporarily.
type ecuRestorer interface {
	NeedsRestore() bool
	RestoreECU() error
}

// trackRestorer remembers r so closing txlogger restores the ECU first. Windows
// stay tracked after they are closed, for as long as their restore is unfinished.
func (mw *MainWindow) trackRestorer(r ecuRestorer) {
	kept := mw.ecuRestorers[:0]
	for _, old := range mw.ecuRestorers {
		if old.NeedsRestore() || mw.restorerOpen(old) {
			kept = append(kept, old)
		}
	}
	mw.ecuRestorers = append(kept, r)
}

func (mw *MainWindow) restorerOpen(r ecuRestorer) bool {
	obj, ok := r.(fyne.CanvasObject)
	if !ok {
		return false
	}
	for _, iw := range mw.wm.Windows() {
		if iw.Content() == obj {
			return true
		}
	}
	return false
}

func needsRestore(rs []ecuRestorer) bool {
	for _, r := range rs {
		if r.NeedsRestore() {
			return true
		}
	}
	return false
}

// restoreAll restores every window's temporary limits, trying all of them even
// if one fails.
func restoreAll(rs []ecuRestorer) error {
	var errs []error
	for _, r := range rs {
		errs = append(errs, r.RestoreECU())
	}
	return errors.Join(errs...)
}

// restoreThenClose puts temporary ECU limits back while logging is still
// connected, then closes txlogger. If that fails the user decides.
func (mw *MainWindow) restoreThenClose() {
	if mw.restoring {
		return
	}
	mw.restoring = true
	mw.Log("Restoring the ECU's original limits before closing")
	rs := append([]ecuRestorer(nil), mw.ecuRestorers...)
	go func() {
		err := restoreAll(rs)
		fyne.Do(func() {
			mw.restoring = false
			if err == nil {
				mw.closeNow()
				return
			}
			mw.Log("Failed to restore the ECU's original limits: " + err.Error())
			d := dialog.NewConfirm("ECU Not Restored",
				"Live Tune or Base Boost changed limits in the ECU, and they could not be put back:\n"+err.Error()+
					"\n\nTo try again, keep txlogger open, make sure logging is running, and close it again.",
				func(closeAnyway bool) {
					if closeAnyway {
						mw.closeNow()
					}
				}, mw.Window)
			d.SetConfirmText("Close anyway")
			d.SetDismissText("Keep open")
			d.Show()
		})
	}()
}
