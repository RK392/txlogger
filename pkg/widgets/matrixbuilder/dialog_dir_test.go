package matrixbuilder

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/roffe/browse"
	"github.com/roffe/txlogger/pkg/widgets"
)

type logDirFuelUpdater struct {
	logDir     string
	remembered []string
}

func (u *logDirFuelUpdater) GetFuelMap(string) ([]float64, []float64, []float64, error) {
	return nil, nil, nil, os.ErrNotExist
}
func (u *logDirFuelUpdater) GetClosedLoopRegion(string, []float64, []float64) []bool { return nil }
func (u *logDirFuelUpdater) UpdateFuelMap(string, []float64) error                  { return nil }
func (u *logDirFuelUpdater) Log(string)                                             {}
func (u *logDirFuelUpdater) OpenLogDir() string                                     { return u.logDir }
func (u *logDirFuelUpdater) RememberLogDir(p string)                                { u.remembered = append(u.remembered, p) }

// queueApp routes fyne.Do calls to a channel, so the test runs them on its own
// goroutine. The stock test driver runs them on the calling goroutine, where
// they race with widgets the test is building.
type queueApp struct {
	fyne.App
	drv *queueDriver
}

func (a *queueApp) Driver() fyne.Driver { return a.drv }

type queueDriver struct {
	fyne.Driver
	q chan func()
}

func (d *queueDriver) DoFromGoroutine(f func(), _ bool) { d.q <- f }

// waitLoaded runs queued fyne.Do calls until status reports the log as loaded.
func waitLoaded(t *testing.T, drv *queueDriver, status *widget.Label) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for !strings.HasPrefix(status.Text, "Loaded ") {
		select {
		case f := <-drv.q:
			f()
		case <-deadline:
			t.Fatalf("timed out waiting for the log to load, status = %q", status.Text)
		}
	}
	if strings.Contains(status.Text, "failed") {
		t.Fatalf("log did not load: %q", status.Text)
	}
}

func TestMatrixBuilderAndFuelAdjusterOpenLogDir(t *testing.T) {
	base := test.NewTempApp(t)
	defer base.Quit()
	drv := &queueDriver{Driver: base.Driver(), q: make(chan func(), 16)}
	fyne.SetCurrentApp(&queueApp{App: base, drv: drv})

	logDir := t.TempDir()
	logPath := filepath.Join(logDir, "run.csv")
	if err := os.WriteFile(logPath, []byte("Time,ActualIn.n_Engine,MAF.m_AirInlet\n\"2026-12-22 14:00:00,000\",2400,400\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	old := widgets.FileDialog
	t.Cleanup(func() { widgets.FileDialog = old })
	asked := make(chan browse.Options, 2)
	widgets.FileDialog = func(_ string, o browse.Options) ([]string, error) {
		asked <- o
		return []string{logPath}, nil
	}

	// 1. MatrixBuilder.openLogDialog
	mb := New(0)
	mb.LogDir = func() string { return logDir }
	mb.openLogDialog()
	select {
	case o := <-asked:
		if o.Dir != filepath.Clean(logDir) {
			t.Fatalf("MatrixBuilder dialog Dir = %q, want %q", o.Dir, filepath.Clean(logDir))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("MatrixBuilder.openLogDialog did not invoke FileDialog")
	}
	waitLoaded(t, drv, mb.status)

	// 2. FuelAdjusterWidget.openLogDialog
	u := &logDirFuelUpdater{logDir: logDir}
	fa := NewFuelAdjusterWidget(nil, u)
	fa.openLogDialog()
	select {
	case o := <-asked:
		if o.Dir != filepath.Clean(logDir) {
			t.Fatalf("FuelAdjusterWidget dialog Dir = %q, want %q", o.Dir, filepath.Clean(logDir))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("FuelAdjusterWidget.openLogDialog did not invoke FileDialog")
	}
	waitLoaded(t, drv, fa.statusLabel)
}
