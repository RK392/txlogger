package redundantair

import (
	"testing"

	"fyne.io/fyne/v2/test"
	ra "github.com/roffe/txlogger/pkg/redundantair"
)

type stubUpdater struct {
	data    *ra.MapData
	applied []float64
	logs    []string
}

func (s *stubUpdater) GetMapData() (*ra.MapData, error) {
	return s.data, nil
}

func (s *stubUpdater) ApplyMap(zData []float64) error {
	s.applied = append([]float64(nil), zData...)
	return nil
}

func (s *stubUpdater) ExportPatchDir() string  { return "" }
func (s *stubUpdater) RememberPatchDir(string) {}
func (s *stubUpdater) Log(msg string)          { s.logs = append(s.logs, msg) }

func TestWidgetCreationAndAxisReload(t *testing.T) {
	app := test.NewTempApp(t)
	defer app.Quit()

	md := &ra.MapData{
		BinFilename:     "test.bin",
		BinSHA256:       "0123456789abcdef",
		XAxis:           []float64{1000, 2000, 3000},
		YAxis:           []float64{0.4, 0.8, 1.2},
		Values:          []float64{180, 200, 210, 360, 400, 420, 540, 600, 630},
		TEngineSP:       append([]float64(nil), ra.DefaultTEngineSP...),
		ConstTEngineTab: append([]float64(nil), ra.DefaultConstTEngTab...),
		TAirInlSP:       append([]float64(nil), ra.DefaultTAirInlSP...),
		ConstTAirInlTab: append([]float64(nil), ra.DefaultConstTAirInTab...),
	}
	u := &stubUpdater{data: md}
	w := NewWidget(u)
	if w == nil || w.result == nil {
		t.Fatalf("expected initialized widget and calibration result")
	}

	// Simulate clicking a cell and reloading with rescaled axes
	w.onSelectCell(4)
	if w.cellInfoLbl.Text == "" {
		t.Errorf("expected cell info text after selection")
	}

	u.data = &ra.MapData{
		BinFilename:     "test_rescaled.bin",
		BinSHA256:       "fedcba9876543210",
		XAxis:           []float64{1000, 2000, 3000},
		YAxis:           []float64{0.4, 1.0, 1.6},
		Values:          []float64{180, 200, 210, 450, 500, 520, 720, 800, 840},
		TEngineSP:       append([]float64(nil), ra.DefaultTEngineSP...),
		ConstTEngineTab: append([]float64(nil), ra.DefaultConstTEngTab...),
		TAirInlSP:       append([]float64(nil), ra.DefaultTAirInlSP...),
		ConstTAirInlTab: append([]float64(nil), ra.DefaultConstTAirInTab...),
	}
	w.mapData = w.loadMapData()
	w.syncViewerAxes()
	w.recalculate()
	if w.mapData.YAxis[2] != 1.6 {
		t.Errorf("expected reloaded YAxis[2]=1.6, got %v", w.mapData.YAxis[2])
	}
}
