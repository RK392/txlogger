// Package rescaler resamples a 2D map onto new axis support points while
// preserving the underlying surface — the local reimplementation of the
// Trionic Map Scaler (gray-plant-037f86003.3.azurestaticapps.net), which did
// the same thing through a server-side API and required pasting values by hand.
// Here the values are read straight from the loaded binary instead.
package rescaler

import (
	"fmt"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/roffe/txlogger/pkg/widgets/mapviewer"
)

// Config describes one map to rescale. Axes and data are in engineering units
// (correction factor already applied). ZData is row-major: index = y*len(X)+x,
// matching MapViewer and interpolate.Interpolate64.
type Config struct {
	Name                   string
	XLabel, YLabel, ZLabel string

	XData, YData, ZData []float64

	XPrecision, YPrecision, ZPrecision int

	// Optional underlying integer engineering-unit bounds used to prevent
	// overflow/wraparound when extrapolating or editing axis breakpoints.
	HasBounds        bool
	MinVal, MaxVal   float64
	HasXBounds       bool
	XMinVal, XMaxVal float64
	HasYBounds       bool
	YMinVal, YMaxVal float64

	// Siblings lists all other maps in the binary that share XLabel and/or YLabel.
	Siblings []SiblingMap

	// Apply writes the rescaled result back (e.g. to the binary symbols + disk).
	// newX/newY have the same length as the originals; newZ keeps the same dims.
	Apply func(newX, newY, newZ []float64) error

	// ApplyWithSiblings, when set, is called instead of Apply and receives all
	// selected sibling rescaling results for atomic writeback.
	ApplyWithSiblings func(newX, newY, newZ []float64, siblings []SiblingResult) error
}

// Rescale resamples z (defined on oldX × oldY, row-major row=Y col=X) onto the
// newX × newY grid with clamped bilinear interpolation. Points outside the old
// axis range clamp to the nearest edge — no extrapolation. newX/newY may hold
// different values than the originals but interpolate.Interpolate64 wants the
// same Z layout, so callers keep the breakpoint counts unchanged.
func Rescale(oldX, oldY, z, newX, newY []float64) []float64 {
	return RescaleWithMode(oldX, oldY, z, newX, newY, BoundsClamp)
}

// Rescaler is the editable axis + live preview widget.
type Rescaler struct {
	widget.BaseWidget
	cfg *Config

	xEntry, yEntry *widget.Entry
	modeRadio      *widget.RadioGroup
	previewSelect  *widget.Select
	warningLbl     *widget.Label
	preview        *fyne.Container
	status         *widget.Label

	mode            BoundsMode
	previewTarget   string
	newX, newY      []float64
	newZ            []float64
	primaryClamped  int
	sibResults      []SiblingResult
	siblingChecks   []*widget.Check
	uncheckedCalSib []string
}

func New(cfg *Config) *Rescaler {
	// Make a defensive copy of sibling slices so checkbox toggles mutate local state.
	cfgCopy := *cfg
	if len(cfg.Siblings) > 0 {
		cfgCopy.Siblings = make([]SiblingMap, len(cfg.Siblings))
		copy(cfgCopy.Siblings, cfg.Siblings)
	}

	r := &Rescaler{
		cfg:           &cfgCopy,
		preview:       container.NewStack(),
		status:        widget.NewLabel(""),
		warningLbl:    widget.NewLabel(""),
		mode:          BoundsClamp,
		previewTarget: cfg.Name,
	}
	r.ExtendBaseWidget(r)

	r.warningLbl.Wrapping = fyne.TextWrapWord
	r.warningLbl.Importance = widget.WarningImportance
	r.warningLbl.Hide()

	r.xEntry = widget.NewEntry()
	r.xEntry.SetText(floatsToText(r.cfg.XData, r.cfg.XPrecision))
	if r.cfg.XLabel == "" {
		r.xEntry.Disable()
	}
	r.yEntry = widget.NewEntry()
	r.yEntry.SetText(floatsToText(r.cfg.YData, r.cfg.YPrecision))
	if r.cfg.YLabel == "" {
		r.yEntry.Disable()
	}

	r.modeRadio = widget.NewRadioGroup([]string{"Clamp", "Linear Extrapolate"}, func(sel string) {
		if sel == "Linear Extrapolate" {
			r.mode = BoundsExtrapolate
		} else {
			r.mode = BoundsClamp
		}
		r.rescale()
	})
	r.modeRadio.Horizontal = true
	r.modeRadio.Selected = "Clamp"

	if len(r.cfg.Siblings) > 0 {
		r.previewSelect = widget.NewSelect(r.previewOptions(), func(sel string) {
			if sel == "" || sel == r.previewTarget {
				return
			}
			r.previewTarget = sel
			r.refreshPreview()
		})
		r.previewSelect.Selected = r.cfg.Name
	}

	r.rescale() // identity preview on open
	return r
}

func (r *Rescaler) previewOptions() []string {
	opts := []string{r.cfg.Name}
	for _, sib := range r.cfg.Siblings {
		if sib.Selected {
			opts = append(opts, sib.Name)
		}
	}
	return opts
}

func (r *Rescaler) updateSiblingWarnings() {
	r.uncheckedCalSib = r.uncheckedCalSib[:0]
	var adapNames []string
	for _, sib := range r.cfg.Siblings {
		if sib.IsAdaptation {
			adapNames = append(adapNames, sib.Name)
		} else if !sib.Selected {
			r.uncheckedCalSib = append(r.uncheckedCalSib, sib.Name)
		}
	}

	var notes []string
	if len(r.uncheckedCalSib) > 0 {
		notes = append(notes, fmt.Sprintf(
			"Warning: %d shared calibration map(s) unchecked (%s) — leaving them un-rescaled will stretch their breakpoints on the edited axis.",
			len(r.uncheckedCalSib), strings.Join(r.uncheckedCalSib, ", "),
		))
	}
	if len(adapNames) > 0 {
		notes = append(notes, fmt.Sprintf(
			"Live adaptation table(s) (%s) are unchecked by default to keep runtime/neutral cells from being extrapolated.",
			strings.Join(adapNames, ", "),
		))
	}

	if len(notes) > 0 {
		r.warningLbl.SetText(strings.Join(notes, "\n"))
		if len(r.uncheckedCalSib) > 0 {
			r.warningLbl.Importance = widget.WarningImportance
		} else {
			r.warningLbl.Importance = widget.LowImportance
		}
		r.warningLbl.Show()
	} else {
		r.warningLbl.SetText("")
		r.warningLbl.Hide()
	}
}

func (r *Rescaler) syncPreviewOptions() {
	if r.previewSelect == nil {
		return
	}
	opts := r.previewOptions()
	r.previewSelect.Options = opts
	found := false
	for _, o := range opts {
		if o == r.previewTarget {
			found = true
			break
		}
	}
	if !found {
		r.previewTarget = r.cfg.Name
		r.previewSelect.Selected = r.cfg.Name
	}
	r.previewSelect.Refresh()
}

func (r *Rescaler) rescale() {
	var newX, newY []float64
	var err error

	if r.cfg.XLabel != "" {
		newX, err = parseAxis(r.xEntry.Text, len(r.cfg.XData))
		if err != nil {
			r.status.SetText("X axis: " + err.Error())
			return
		}
		if r.cfg.HasXBounds {
			for _, v := range newX {
				if v < r.cfg.XMinVal || v > r.cfg.XMaxVal {
					r.status.SetText(fmt.Sprintf("X axis value %g out of integer bounds [%g, %g]", v, r.cfg.XMinVal, r.cfg.XMaxVal))
					return
				}
			}
		}
	} else {
		newX = append([]float64(nil), r.cfg.XData...)
	}

	if r.cfg.YLabel != "" {
		newY, err = parseAxis(r.yEntry.Text, len(r.cfg.YData))
		if err != nil {
			r.status.SetText("Y axis: " + err.Error())
			return
		}
		if r.cfg.HasYBounds {
			for _, v := range newY {
				if v < r.cfg.YMinVal || v > r.cfg.YMaxVal {
					r.status.SetText(fmt.Sprintf("Y axis value %g out of integer bounds [%g, %g]", v, r.cfg.YMinVal, r.cfg.YMaxVal))
					return
				}
			}
		}
	} else {
		newY = append([]float64(nil), r.cfg.YData...)
	}

	newZ, clamped := RescaleBounded(
		r.cfg.XData, r.cfg.YData, r.cfg.ZData,
		newX, newY,
		r.mode,
		r.cfg.HasBounds, r.cfg.MinVal, r.cfg.MaxVal,
	)
	r.newX, r.newY, r.newZ = newX, newY, newZ
	r.primaryClamped = clamped
	r.sibResults = ComputeSiblingResults(r.cfg.XLabel, r.cfg.YLabel, newX, newY, r.cfg.Siblings, r.mode)

	r.updateSiblingWarnings()
	r.syncPreviewOptions()
	r.refreshPreview()

	totalClamped := r.primaryClamped
	changedSibs := 0
	for _, sr := range r.sibResults {
		totalClamped += sr.ClampedCount
		if sr.Changed {
			changedSibs++
		}
	}

	var statusParts []string
	statusParts = append(statusParts, fmt.Sprintf("Rescaled (%s)", r.mode.String()))
	if len(r.cfg.Siblings) > 0 {
		statusParts = append(statusParts, fmt.Sprintf("%d/%d sibling(s) selected (%d affected)", len(r.sibResults), len(r.cfg.Siblings), changedSibs))
	}
	if totalClamped > 0 {
		statusParts = append(statusParts, fmt.Sprintf("%d cell(s) clamped to integer bounds", totalClamped))
	}
	statusParts = append(statusParts, "review preview, then Apply & Save")
	r.status.SetText(strings.Join(statusParts, " — "))
}

func (r *Rescaler) refreshPreview() {
	if r.newZ == nil {
		return
	}
	mvCfg := &mapviewer.Config{
		Name:       r.cfg.Name,
		XData:      r.newX,
		YData:      r.newY,
		ZData:      r.newZ,
		XPrecision: r.cfg.XPrecision,
		YPrecision: r.cfg.YPrecision,
		ZPrecision: r.cfg.ZPrecision,
		XLabel:     r.cfg.XLabel,
		YLabel:     r.cfg.YLabel,
		ZLabel:     r.cfg.ZLabel,
	}

	if r.previewTarget != "" && r.previewTarget != r.cfg.Name {
		for _, sib := range r.cfg.Siblings {
			if sib.Name != r.previewTarget {
				continue
			}
			for _, sr := range r.sibResults {
				if sr.Name == sib.Name {
					mvCfg = &mapviewer.Config{
						Name:       sib.Name,
						XData:      sr.NewX,
						YData:      sr.NewY,
						ZData:      sr.NewZ,
						XPrecision: sib.XPrecision,
						YPrecision: sib.YPrecision,
						ZPrecision: sib.ZPrecision,
						XLabel:     sib.XAxisName,
						YLabel:     sib.YAxisName,
						ZLabel:     sib.Name,
					}
					break
				}
			}
			break
		}
	}

	mv, err := mapviewer.New(mvCfg)
	if err != nil {
		r.status.SetText(err.Error())
		return
	}
	r.preview.Objects = []fyne.CanvasObject{mv}
	r.preview.Refresh()
}

func (r *Rescaler) applyNow() error {
	if r.newZ == nil {
		return fmt.Errorf("no rescaled map ready")
	}
	if r.cfg.ApplyWithSiblings != nil {
		if err := r.cfg.ApplyWithSiblings(r.newX, r.newY, r.newZ, r.sibResults); err != nil {
			return err
		}
	} else if r.cfg.Apply != nil {
		if err := r.cfg.Apply(r.newX, r.newY, r.newZ); err != nil {
			return err
		}
	} else {
		return nil
	}

	// Update baseline state so subsequent edits in the same dialog start from
	// the newly saved axes and values.
	r.cfg.XData = append([]float64(nil), r.newX...)
	r.cfg.YData = append([]float64(nil), r.newY...)
	r.cfg.ZData = append([]float64(nil), r.newZ...)
	resByName := make(map[string]SiblingResult, len(r.sibResults))
	for _, sr := range r.sibResults {
		resByName[sr.Name] = sr
	}
	for i := range r.cfg.Siblings {
		if sr, ok := resByName[r.cfg.Siblings[i].Name]; ok && sr.Changed {
			r.cfg.Siblings[i].XData = append([]float64(nil), sr.NewX...)
			r.cfg.Siblings[i].YData = append([]float64(nil), sr.NewY...)
			r.cfg.Siblings[i].ZData = append([]float64(nil), sr.NewZ...)
		} else {
			// Even unchecked siblings now sit on the updated shared axis bytes.
			if r.cfg.XLabel != "" && r.cfg.Siblings[i].XAxisName == r.cfg.XLabel {
				r.cfg.Siblings[i].XData = append([]float64(nil), r.newX...)
			} else if r.cfg.YLabel != "" && r.cfg.Siblings[i].XAxisName == r.cfg.YLabel {
				r.cfg.Siblings[i].XData = append([]float64(nil), r.newY...)
			}
			if r.cfg.YLabel != "" && r.cfg.Siblings[i].YAxisName == r.cfg.YLabel {
				r.cfg.Siblings[i].YData = append([]float64(nil), r.newY...)
			} else if r.cfg.XLabel != "" && r.cfg.Siblings[i].YAxisName == r.cfg.XLabel {
				r.cfg.Siblings[i].YData = append([]float64(nil), r.newX...)
			}
		}
	}
	return nil
}

func (r *Rescaler) apply() {
	if (r.cfg.ApplyWithSiblings == nil && r.cfg.Apply == nil) || r.newZ == nil {
		return
	}
	var msg strings.Builder
	fmt.Fprintf(&msg, "Overwrite %s and its axes in the binary (%s) and save to disk?", r.cfg.Name, r.mode.String())
	var selectedNames []string
	for _, sr := range r.sibResults {
		if sr.Changed {
			selectedNames = append(selectedNames, sr.Name)
		}
	}
	if len(selectedNames) > 0 {
		fmt.Fprintf(&msg, "\n\nCo-rescaling %d sibling map(s):\n• %s", len(selectedNames), strings.Join(selectedNames, "\n• "))
	}
	if len(r.uncheckedCalSib) > 0 {
		fmt.Fprintf(&msg, "\n\n⚠ Unchecked calibration sibling(s) will NOT be rescaled:\n• %s", strings.Join(r.uncheckedCalSib, "\n• "))
	}

	onConfirm := func(ok bool) {
		if !ok {
			return
		}
		if err := r.applyNow(); err != nil {
			r.status.SetText("Apply failed: " + err.Error())
			return
		}
		if len(selectedNames) > 0 {
			r.status.SetText(fmt.Sprintf("Applied and saved %s + %d sibling map(s)", r.cfg.Name, len(selectedNames)))
		} else {
			r.status.SetText("Applied and saved " + r.cfg.Name)
		}
	}

	wins := fyne.CurrentApp().Driver().AllWindows()
	if len(wins) == 0 {
		onConfirm(true)
		return
	}
	dialog.ShowConfirm("Apply & Save", msg.String(), onConfirm, wins[0])
}

func (r *Rescaler) buildSiblingsSection() fyne.CanvasObject {
	if len(r.cfg.Siblings) == 0 {
		return nil
	}
	r.siblingChecks = make([]*widget.Check, len(r.cfg.Siblings))
	rows := make([]fyne.CanvasObject, 0, len(r.cfg.Siblings))
	for i := range r.cfg.Siblings {
		idx := i
		sib := r.cfg.Siblings[idx]
		label := fmt.Sprintf("%s (%s)", sib.Name, sib.ShareLabel())
		if sib.IsAdaptation {
			label = fmt.Sprintf("%s (%s — live adaptation table; keep neutral/reset)", sib.Name, sib.ShareLabel())
		}
		chk := widget.NewCheck(label, func(on bool) {
			r.cfg.Siblings[idx].Selected = on
			r.rescale()
		})
		chk.Checked = sib.Selected
		r.siblingChecks[idx] = chk
		rows = append(rows, chk)
	}

	listBox := container.NewVBox(rows...)
	scroll := container.NewVScroll(listBox)
	h := float32(len(r.cfg.Siblings)*30 + 6)
	if h > 130 {
		h = 130
	}
	scroll.SetMinSize(fyne.NewSize(0, h))

	header := widget.NewLabelWithStyle(
		fmt.Sprintf("Shared-axis sibling maps (%d found):", len(r.cfg.Siblings)),
		fyne.TextAlignLeading,
		fyne.TextStyle{Bold: true},
	)
	return container.NewVBox(header, scroll, r.warningLbl)
}

func (r *Rescaler) CreateRenderer() fyne.WidgetRenderer {
	rescaleBtn := widget.NewButtonWithIcon("Rescale", theme.ViewRefreshIcon(), r.rescale)
	rescaleBtn.Importance = widget.HighImportance
	applyBtn := widget.NewButtonWithIcon("Apply & Save", theme.DocumentSaveIcon(), r.apply)

	actionRowItems := []fyne.CanvasObject{
		widget.NewLabel("Out-of-bounds:"),
		r.modeRadio,
		rescaleBtn,
		applyBtn,
	}
	if r.previewSelect != nil {
		actionRowItems = append(actionRowItems, widget.NewLabel("Preview:"), r.previewSelect)
	}

	formItems := []fyne.CanvasObject{
		widget.NewLabel(fmt.Sprintf("New X axis (%s) — %d points:", r.cfg.XLabel, len(r.cfg.XData))),
		r.xEntry,
		widget.NewLabel(fmt.Sprintf("New Y axis (%s) — %d points:", r.cfg.YLabel, len(r.cfg.YData))),
		r.yEntry,
	}
	if sibSection := r.buildSiblingsSection(); sibSection != nil {
		formItems = append(formItems, sibSection)
	}
	formItems = append(formItems,
		container.NewHBox(actionRowItems...),
		r.status,
	)

	form := container.NewVBox(formItems...)
	content := container.NewBorder(form, nil, nil, nil, r.preview)
	return widget.NewSimpleRenderer(content)
}

func floatsToText(vals []float64, prec int) string {
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = strconv.FormatFloat(v, 'f', prec, 64)
	}
	return strings.Join(parts, ", ")
}

// parseAxis parses comma/space/newline separated numbers, requiring exactly want
// strictly-ascending values (interpolate.Interpolate64 binary-searches the axis,
// and SetData rejects a changed table length).
func parseAxis(text string, want int) ([]float64, error) {
	fields := strings.FieldsFunc(text, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	if len(fields) != want {
		return nil, fmt.Errorf("need %d values, got %d", want, len(fields))
	}
	out := make([]float64, len(fields))
	for i, f := range fields {
		v, err := strconv.ParseFloat(f, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not a number", f)
		}
		if i > 0 && v <= out[i-1] {
			return nil, fmt.Errorf("values must strictly ascend (%g after %g)", v, out[i-1])
		}
		out[i] = v
	}
	return out, nil
}
