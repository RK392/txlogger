package windows

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/data/binding"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/roffe/txlogger/pkg/datalogger"
)

type versionedClient struct {
	datalogger.IClient
	version string
	writes  int
}

func (c *versionedClient) CheckBin(v string) error {
	if v != c.version {
		return errors.New("blocked")
	}
	return nil
}
func (c *versionedClient) SetRAM(uint32, []byte) error { c.writes++; return nil }

func TestECUWriterRefusesOtherBin(t *testing.T) {
	c := &versionedClient{version: "A"}
	if err := (ecuWriter{IClient: c, binVersion: "B"}).SetRAM(1, nil); err == nil || c.writes != 0 {
		t.Errorf("other bin: err = %v after %d write(s), want refused", err, c.writes)
	}
	if err := (ecuWriter{IClient: c, binVersion: "A"}).SetRAM(1, nil); err != nil || c.writes != 1 {
		t.Errorf("same bin: err = %v after %d write(s), want written", err, c.writes)
	}
}

type fakeRestorer struct {
	needs atomic.Bool
	err   error
}

func (r *fakeRestorer) NeedsRestore() bool { return r.needs.Load() }
func (r *fakeRestorer) RestoreECU() error {
	if r.err == nil {
		r.needs.Store(false)
	}
	return r.err
}

// Closing txlogger restores the ECU first, and if that fails it stays open
// until the user chooses to close anyway.
func TestCloseRestoresECUFirst(t *testing.T) {
	a := test.NewTempApp(t)
	open := func(rs ...ecuRestorer) (mw *MainWindow, closed *atomic.Bool) {
		w := test.NewWindow(widget.NewLabel(""))
		w.Resize(fyne.NewSize(900, 700))
		closed = new(atomic.Bool)
		w.SetOnClosed(func() { closed.Store(true) })
		return &MainWindow{Window: w, app: a, outputData: binding.NewStringList(), ecuRestorers: rs}, closed
	}
	wait := func(what string, cond func() bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); !cond(); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}

	idle := &fakeRestorer{}
	mw, closed := open(idle)
	mw.Close()
	if !closed.Load() {
		t.Error("nothing to restore, but the window did not close at once")
	}

	good := &fakeRestorer{}
	good.needs.Store(true)
	mw, closed = open(idle, good)
	mw.Close()
	wait("the window to close", closed.Load)
	if good.NeedsRestore() {
		t.Error("closed without restoring")
	}

	bad := &fakeRestorer{err: errors.New("no connection")}
	bad.needs.Store(true)
	good.needs.Store(true)
	mw, closed = open(bad, good)
	mw.Close()
	var closeAnyway *widget.Button
	var text strings.Builder
	wait("the warning", func() bool {
		top := mw.Canvas().Overlays().Top()
		if top == nil {
			return false
		}
		for _, o := range test.LaidOutObjects(top) {
			switch o := o.(type) {
			case *widget.Label:
				text.WriteString(o.Text)
			case *widget.Button:
				if o.Text == "Close anyway" {
					closeAnyway = o
				}
			}
		}
		return closeAnyway != nil
	})
	if closed.Load() || good.NeedsRestore() || !strings.Contains(text.String(), "no connection") {
		t.Errorf("closed = %v, other window unrestored = %v, warning %q", closed.Load(), good.NeedsRestore(), text.String())
	}
	test.Tap(closeAnyway)
	wait("the window to close", closed.Load)
}
