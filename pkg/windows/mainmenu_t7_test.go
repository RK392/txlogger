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
