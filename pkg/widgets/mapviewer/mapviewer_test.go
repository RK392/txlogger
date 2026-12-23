package mapviewer

import (
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
)

// TestGridGeometry pins the overlays (crosshair, region lines, mouse) to the
// cells laid out by fyne's grid, and ZData row 0 to the bottom.
func TestGridGeometry(t *testing.T) {
	test.NewTempApp(t)
	const cols, rows = 4, 3
	mv, err := New(&Config{
		XData: []float64{0, 1, 2, 3},
		YData: []float64{0, 1, 2},
		ZData: make([]float64, cols*rows),
	})
	if err != nil {
		t.Fatal(err)
	}
	w := test.NewTempWindow(t, mv)
	w.Resize(fyne.NewSize(437.3, 311.7))

	size := mv.innerView.Size()
	pw, ph := cellPitch(size.Width, cols), cellPitch(size.Height, rows)
	near := func(a, b float32) bool { return a-b < 0.01 && b-a < 0.01 }
	cell := mv.cellSize()
	for r := range rows {
		for c := range cols {
			rect := mv.zDataRects[r*cols+c]
			x, y := float32(c)*pw, float32(rows-1-r)*ph // row 0 is the bottom
			if p, s := rect.Position(), rect.Size(); !near(p.X, x) || !near(p.Y, y) || !near(s.Width, cell.Width) || !near(s.Height, cell.Height) {
				t.Fatalf("cell r%d c%d at %v %v, want %v,%v %v", r, c, p, s, x, y, cell)
			}
			if sel := mv.selectionRects[r*cols+c]; sel.Position() != rect.Position() {
				t.Fatalf("selection r%d c%d at %v, want %v", r, c, sel.Position(), rect.Position())
			}
		}
	}

	mv.setXY(2, 1)
	want, ch := mv.zDataRects[1*cols+2], mv.crosshair
	if !near(ch.Position().X, want.Position().X) || !near(ch.Position().Y, want.Position().Y) || !near(ch.Size().Width, want.Size().Width) || !near(ch.Size().Height, want.Size().Height) {
		t.Fatalf("crosshair at %v %v, want %v %v", ch.Position(), ch.Size(), want.Position(), want.Size())
	}

	// middle of cell r1 c2, in widget coordinates
	mid := mv.zDataRects[1*cols+2]
	pos := mv.innerView.Position().Add(mid.Position()).Add(fyne.NewPos(mid.Size().Width/2, mid.Size().Height/2))
	if x, y := mv.calculateSelectionBounds(pos); x != 2 || y != 1 {
		t.Fatalf("hit test got c%d r%d, want c2 r1", x, y)
	}
}

func TestSetAxesAndName(t *testing.T) {
	test.NewTempApp(t)
	mv, err := New(&Config{
		Name:       "BFuelCal.Map",
		XData:      []float64{900, 1050, 1300},
		YData:      []float64{2400, 5060},
		ZData:      []float64{1.10, 1.15, 1.25, 1.20, 1.30, 1.40},
		XPrecision: 0,
		YPrecision: 0,
		ZPrecision: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	w := test.NewTempWindow(t, mv)
	w.Resize(fyne.NewSize(400, 300))

	if mv.Name() != "BFuelCal.Map" {
		t.Fatalf("Name() = %q, want BFuelCal.Map", mv.Name())
	}
	if err := mv.SetAxes([]float64{900, 1050, 1400}, []float64{2500, 5200}); err != nil {
		t.Fatalf("SetAxes: %v", err)
	}
	if mv.xAxisTexts[2].Text != "1400" {
		t.Errorf("X axis label[2] = %q, want 1400", mv.xAxisTexts[2].Text)
	}
	// Y axis is rendered top-to-bottom (row 1 at index 0, row 0 at index 1).
	if mv.yAxisTexts[0].Text != "5200" || mv.yAxisTexts[1].Text != "2500" {
		t.Errorf("Y axis labels = [%q, %q], want [5200, 2500]", mv.yAxisTexts[0].Text, mv.yAxisTexts[1].Text)
	}
	if err := mv.SetAxes([]float64{1, 2}, nil); err == nil {
		t.Errorf("expected length mismatch error from SetAxes")
	}
}

func TestCopyEliminatesFloatNoise(t *testing.T) {
	app := test.NewTempApp(t)
	mv, err := New(&Config{
		Name:       "BFuelCal.Map",
		XData:      []float64{600, 900, 1050},
		YData:      []float64{2400},
		ZData:      []float64{float64(113) * 0.01, float64(700) * 0.001, float64(48) * 0.1},
		ZPrecision: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	mv.selectedCells = []int{0, 1, 2}
	mv.copy()

	got := app.Clipboard().Content()
	if strings.Contains(got, "000000") || strings.Contains(got, "999999") {
		t.Fatalf("clipboard copy emitted float noise: %q", got)
	}
	want := "20:0:1.13:~1:0:0.7:~2:0:4.8:~"
	if got != want {
		t.Errorf("clipboard = %q, want %q", got, want)
	}
}
