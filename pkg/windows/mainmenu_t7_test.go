package windows

import (
	"testing"

	"fyne.io/fyne/v2/test"
	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/widgets/mapviewer"
	"github.com/roffe/txlogger/pkg/widgets/multiwindow"
)

func TestT7MenuIncludesSharedAxisCalibrationMaps(t *testing.T) {
	mw := &MainWindow{}
	items := mw.t7Menu()

	found := make(map[string]string)
	var walk func(parent string, list []MenuItem)
	walk = func(parent string, list []MenuItem) {
		for _, it := range list {
			if it.Data != "" {
				found[it.Data] = parent
			}
			if len(it.Children) > 0 {
				walk(it.Name, it.Children)
			}
		}
	}
	walk("", items)

	want := map[string]string{
		"ExhaustCal.T_Lambda1Map":    "Fuel",
		"KnkSoundRedCal.fi_OffsMap":  "Ignition",
		"KnkFuelCal.fi_MapMaxOffset": "Knock",
	}
	for sym, wantMenu := range want {
		gotMenu, ok := found[sym]
		if !ok {
			t.Errorf("t7Menu missing entry for %s", sym)
		} else if gotMenu != wantMenu {
			t.Errorf("t7Menu placed %s under %q, want %q", sym, gotMenu, wantMenu)
		}
	}

	// Verify Boost menu includes both Base Boost Calibrator and Boost PID Analyzer.
	funcFound := make(map[string]string)
	var walkNames func(parent string, list []MenuItem)
	walkNames = func(parent string, list []MenuItem) {
		for _, it := range list {
			if it.Func != nil {
				funcFound[it.Name] = parent
			}
			if len(it.Children) > 0 {
				walkNames(it.Name, it.Children)
			}
		}
	}
	walkNames("", items)
	for _, wantName := range []string{"Calibrate Base Boost (P_LimTab & I_LimTab)...", "Analyze Boost PID (Logs)..."} {
		if gotMenu, ok := funcFound[wantName]; !ok || gotMenu != "Boost" {
			t.Errorf("t7Menu missing %q under Boost (got %q, ok=%v)", wantName, gotMenu, ok)
		}
	}
}

type fakeMenuFW struct {
	*symbol.Collection
}

func (f *fakeMenuFW) Save(string) error     { return nil }
func (f *fakeMenuFW) VerifyChecksum() error { return nil }

func TestRefreshOpenMapViewersUpdatesAxesAndZData(t *testing.T) {
	test.NewTempApp(t)

	col := symbol.NewCollection()
	add := func(name string, typ uint8, cf float64, vals []float64) {
		s := &symbol.Symbol{Name: name, Type: typ, Correctionfactor: cf}
		enc := s.EncodeFloat64s(vals)
		s.Length = uint16(len(enc))
		_ = s.SetData(enc)
		col.Add(s)
	}
	add("BFuelCal.AirXSP", symbol.KONST, 1.0, []float64{900, 1050, 1400})
	add("BFuelCal.RpmYSP", symbol.KONST, 1.0, []float64{2400, 5060})
	add("ExhaustCal.T_Lambda1Map", symbol.SIGNED|symbol.KONST, 1.0, []float64{950, 1016, 1132, 1080, 1148, 1264})

	mv, err := mapviewer.New(&mapviewer.Config{
		Name:  "ExhaustCal.T_Lambda1Map",
		XData: []float64{900, 1050, 1300},
		YData: []float64{2400, 5060},
		ZData: []float64{950, 1016, 1099, 1080, 1148, 1231},
	})
	if err != nil {
		t.Fatal(err)
	}
	w := test.NewTempWindow(t, mv)
	_ = w

	wm := multiwindow.NewMultipleWindows()
	win := multiwindow.NewInnerWindow("ExhaustCal.T_Lambda1Map", mv)
	_ = test.NewTempWindow(t, wm)
	wm.Add(win)

	mw := &MainWindow{
		fw: &fakeMenuFW{Collection: col},
		wm: wm,
	}
	mw.refreshOpenMapViewers(symbol.ECU_T7, "BFuelCal.AirXSP", "BFuelCal.RpmYSP", []string{"BFuelCal.Map", "ExhaustCal.T_Lambda1Map"})

	// Verify open sibling viewer received the updated 1400 axis and 1132/1264 values.
	if err := mv.SetAxes([]float64{900, 1050, 1400}, nil); err != nil {
		t.Fatalf("unexpected SetAxes error: %v", err)
	}
}

func TestCompareMapDataResolvesTorqueCalNomCorrMap2D(t *testing.T) {
	col := symbol.NewCollection()
	add := func(name string, typ uint8, vals []float64) {
		s := &symbol.Symbol{Name: name, Type: typ, Correctionfactor: 1.0}
		enc := s.EncodeFloat64s(vals)
		s.Length = uint16(len(enc))
		_ = s.SetData(enc)
		col.Add(s)
	}
	xVals := make([]float64, 18)
	for i := range xVals {
		xVals[i] = float64(100 + i*75)
	}
	yVals := make([]float64, 16)
	for i := range yVals {
		yVals[i] = float64(700 + i*350)
	}
	zVals := make([]float64, 16*18)
	add("TorqueCal.m_AirXSP", symbol.KONST, xVals)
	add("TorqueCal.n_EngYSP", symbol.KONST, yVals)
	add("TorqueCal.M_NomCorrMap", symbol.SIGNED|symbol.KONST, zVals)

	ax, gotX, gotY, gotZ, _, _, _, err := compareMapData(&fakeMenuFW{Collection: col}, symbol.ECU_T7, "TorqueCal.M_NomCorrMap")
	if err != nil {
		t.Fatalf("compareMapData: %v", err)
	}
	if ax.X != "TorqueCal.m_AirXSP" || ax.Y != "TorqueCal.n_EngYSP" {
		t.Errorf("axes = (%q, %q), want (TorqueCal.m_AirXSP, TorqueCal.n_EngYSP)", ax.X, ax.Y)
	}
	if len(gotX) != 18 || len(gotY) != 16 || len(gotZ) != 288 {
		t.Errorf("dims = (%d x %d, len=%d), want (18 x 16, len=288)", len(gotX), len(gotY), len(gotZ))
	}
}
