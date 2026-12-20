package windows

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/tuningpack"
	"github.com/roffe/txlogger/pkg/widgets"
	"github.com/roffe/txlogger/pkg/widgets/mapviewer"
	"github.com/roffe/txlogger/pkg/widgets/multiwindow"
	"github.com/roffe/txlogger/pkg/widgets/settings"
	"github.com/roffe/txlogger/pkg/widgets/symbolcompare"
)

// openSymbolCompare lets the user pick a second binary and lists every symbol
// whose data differs from the currently loaded one.
func (mw *MainWindow) openSymbolCompare() {
	if mw.fw == nil {
		mw.Error(fmt.Errorf("no binary loaded"))
		return
	}
	dir := mw.dialogDir(settings.PrefsDialogDirCompareBin, defaultBinDir)
	widgets.SelectFileInDir(dir, func(r fyne.URIReadCloser) {
		defer r.Close()
		mw.rememberDialogDir(settings.PrefsDialogDirCompareBin, r.URI().Path())
		data, err := io.ReadAll(r)
		if err != nil {
			mw.Error(err)
			return
		}
		filename := filepath.Base(r.URI().Path())
		otherEcu, other, err := symbol.Load(filename, data, mw.Log)
		if err != nil {
			mw.Error(fmt.Errorf("failed to load %s: %w", filename, err))
			return
		}
		typ := symbol.ECUTypeFromString(mw.selects.ecuSelect.Selected)
		if otherEcu != typ {
			mw.Error(fmt.Errorf("ECU type mismatch: current is %s, %s is %s", typ, filename, otherEcu))
			return
		}
		mw.showSymbolCompare(typ, filename, data, other)
	}, "Binary file", "bin")
}

func (mw *MainWindow) showSymbolCompare(typ symbol.ECUType, otherName string, otherRaw []byte, other symbol.FirmwareFile) {
	var diffs []symbolcompare.Item
	for _, s := range mw.fw.Symbols() {
		o := other.GetByName(s.Name)
		if o == nil {
			continue // ponytail: only symbols present in both; added/removed skipped
		}
		if !bytes.Equal(s.Bytes(), o.Bytes()) {
			diffs = append(diffs, symbolcompare.Item{
				Name:        s.Name,
				Number:      s.Number,
				Length:      s.Length,
				OtherLength: o.Length,
				Address:     s.Address,
			})
		}
	}
	sort.Slice(diffs, func(i, j int) bool { return diffs[i].Name < diffs[j].Name })

	if len(diffs) == 0 {
		dialog.ShowInformation("No differences", "The two binaries have identical symbol data", mw)
		return
	}

	mapTabs := container.NewDocTabs()
	previewTab := container.NewTabItem("Preview", widget.NewLabel("Click a symbol to preview it"))
	mapTabs.Append(previewTab)
	cmp := symbolcompare.New(&symbolcompare.Config{
		Diffs: diffs,
		OnPreview: func(name string) {
			for _, ti := range mapTabs.Items {
				if ti.Text == name {
					mapTabs.Select(ti)
					return
				}
			}
			content, err := mw.compareTabContent(typ, otherName, other, name)
			if err != nil {
				mw.Error(err)
				return
			}
			previewTab.Text = "Preview: " + name
			previewTab.Content = content
			if !slices.Contains(mapTabs.Items, previewTab) {
				// closed or promoted away; bring it back as the first tab
				mapTabs.Items = append([]*container.TabItem{previewTab}, mapTabs.Items...)
			}
			mapTabs.Select(previewTab)
			mapTabs.Refresh()
		},
		OnOpen: func(name string) {
			for _, ti := range mapTabs.Items {
				if ti.Text == name {
					mapTabs.Select(ti)
					return
				}
			}
			// the first click of the double-click already built the preview:
			// promote it to a named tab instead of rebuilding
			if previewTab.Text == "Preview: "+name && slices.Contains(mapTabs.Items, previewTab) {
				promoted := previewTab
				promoted.Text = name
				previewTab = container.NewTabItem("Preview", widget.NewLabel("Click a symbol to preview it"))
				mapTabs.Refresh()
				mapTabs.Select(promoted)
				return
			}
			content, err := mw.compareTabContent(typ, otherName, other, name)
			if err != nil {
				mw.Error(err)
				return
			}
			ti := container.NewTabItem(name, content)
			mapTabs.Append(ti)
			mapTabs.Select(ti)
		},
	})
	exportPatchBtn := widget.NewButtonWithIcon("Export Patch (Changed Only)...", theme.DocumentSaveIcon(), func() {
		curName := filepath.Base(mw.filename)
		if curName == "" || curName == "." {
			curName = "Current"
		}
		optCurOverOther := fmt.Sprintf("Use values from %s (Current) to patch %s (Other)", curName, otherName)
		optOtherOverCur := fmt.Sprintf("Use values from %s (Other) to patch %s (Current)", otherName, curName)
		dirRadio := widget.NewRadioGroup([]string{optCurOverOther, optOtherOverCur}, nil)
		dirRadio.SetSelected(optCurOverOther)

		d := dialog.NewCustomConfirm("Export Diff Patch (JSON)", "Export...", "Cancel",
			container.NewVBox(
				widget.NewLabel(fmt.Sprintf("%d differing symbols detected. Choose patch direction:", len(diffs))),
				dirRadio,
			),
			func(ok bool) {
				if !ok {
					return
				}
				var baseFW, srcFW symbol.FirmwareFile
				var baseRaw []byte
				var desc string
				if dirRadio.Selected == optOtherOverCur {
					baseFW, srcFW = mw.fw, other
					if mw.filename != "" {
						baseRaw, _ = os.ReadFile(mw.filename)
					}
					desc = fmt.Sprintf("Diff patch: %s -> %s", otherName, curName)
				} else {
					baseFW, srcFW = other, mw.fw
					baseRaw = otherRaw
					desc = fmt.Sprintf("Diff patch: %s -> %s", curName, otherName)
				}
				patch, err := tuningpack.BuildDiffPatch(typ, baseFW, srcFW, baseRaw, desc)
				if err != nil {
					mw.Error(err)
					return
				}
				stem := strings.TrimSuffix(curName, filepath.Ext(curName))
				defaultName := fmt.Sprintf("patch_%s_diff.json", stem)
				dir := mw.dialogDir(settings.PrefsDialogDirExportSnap, defaultSnapshotsDir)
				widgets.SaveFileInDir(dir, func(dst string) {
					mw.rememberDialogDir(settings.PrefsDialogDirExportSnap, dst)
					if err := tuningpack.WriteTuningPatch(dst, patch); err != nil {
						mw.Error(err)
						return
					}
					mw.Log(fmt.Sprintf("Exported diff patch with %d changed symbol(s) to %s", len(patch.Changes), dst))
					dialog.ShowInformation("Patch Exported",
						fmt.Sprintf("Exported %d changed symbol(s) to:\n%s", len(patch.Changes), dst), mw)
				}, "Tuning Patch JSON", "json", defaultName)
			}, mw)
		d.Resize(fyne.NewSize(560, 200))
		d.Show()
	})
	exportPatchBtn.Importance = widget.HighImportance

	uploadECUBtn := widget.NewButtonWithIcon("Upload to ECU...", theme.UploadIcon(), func() {
		if mw.dlc == nil {
			mw.Error(errors.New("not connected to ECU — start logging/connect to ECU first"))
			return
		}
		ramAddr := mw.profile().RAMAddress
		if ramAddr == nil {
			mw.Error(fmt.Errorf("live ECU RAM upload is not supported for %s", mw.profile().Name))
			return
		}

		curName := filepath.Base(mw.filename)
		if curName == "" || curName == "." {
			curName = "Current"
		}
		optFromOther := fmt.Sprintf("Upload values from %s (Other)", otherName)
		optFromCur := fmt.Sprintf("Upload values from %s (Current)", curName)
		srcRadio := widget.NewRadioGroup([]string{optFromOther, optFromCur}, nil)
		srcRadio.SetSelected(optFromOther)

		selected := make([]bool, len(diffs))
		checks := make([]*widget.Check, len(diffs))
		checkObjs := make([]fyne.CanvasObject, len(diffs))
		for i, diff := range diffs {
			idx := i
			selected[idx] = true
			chk := widget.NewCheck(diff.Name, func(on bool) {
				selected[idx] = on
			})
			chk.SetChecked(true)
			checks[idx] = chk
			checkObjs[idx] = chk
		}

		selAllBtn := widget.NewButton("Select All", func() {
			for i, chk := range checks {
				selected[i] = true
				chk.SetChecked(true)
			}
		})
		selNoneBtn := widget.NewButton("Select None", func() {
			for i, chk := range checks {
				selected[i] = false
				chk.SetChecked(false)
			}
		})

		top := container.NewVBox(
			widget.NewLabel(fmt.Sprintf("%d differing symbol(s). Choose source values and symbols to upload to ECU RAM:", len(diffs))),
			srcRadio,
			container.NewHBox(selAllBtn, selNoneBtn),
		)
		listScroll := container.NewVScroll(container.NewVBox(checkObjs...))
		body := container.NewBorder(top, nil, nil, nil, listScroll)

		d := dialog.NewCustomConfirm("Upload Compared Symbols to ECU", "Upload", "Cancel", body, func(ok bool) {
			if !ok {
				return
			}
			var chosen []string
			for i, diff := range diffs {
				if selected[i] {
					chosen = append(chosen, diff.Name)
				}
			}
			if len(chosen) == 0 {
				mw.Error(errors.New("no symbols selected to upload"))
				return
			}
			srcFW := other
			if srcRadio.Selected == optFromCur {
				srcFW = mw.fw
			}
			items, skipped := buildCompareUploadItems(mw.fw, srcFW, ramAddr, chosen)
			mw.showECUUploadDialog("Upload Compared Symbols to ECU", items, skipped)
		}, mw)
		d.Resize(fyne.NewSize(560, 480))
		d.Show()
	})

	actionBtns := container.NewVBox(uploadECUBtn, exportPatchBtn)
	leftPane := container.NewBorder(nil, actionBtns, nil, nil, cmp)
	split := container.NewHSplit(leftPane, mapTabs)
	split.Offset = 0.3
	inner := multiwindow.NewInnerWindowWithIcon("Compare with "+otherName, split, theme.SearchReplaceIcon())
	mw.wm.Add(inner)
	inner.Resize(fyne.NewSize(1200, 700))
}

// compareTabContent builds the current and other binary's version of a map
// plus a per-cell diff as three tabs. ponytail: native AppTabs, no custom
// wrapper.
func (mw *MainWindow) compareTabContent(typ symbol.ECUType, otherName string, other symbol.FirmwareFile, mapName string) (fyne.CanvasObject, error) {
	_, _, _, othZ, _, _, _, err := compareMapData(other, typ, mapName)
	if err != nil {
		return nil, err
	}
	return mw.mapDiffTabs(typ, mapName, "Current", otherName, othZ)
}

// mapDiffTabs renders mapName from the loaded binary next to othZ (another
// binary's values, or a proposal from the AI chat) plus a per-cell delta.
func (mw *MainWindow) mapDiffTabs(typ symbol.ECUType, mapName, curLabel, otherLabel string, othZ []float64) (fyne.CanvasObject, error) {
	axis, xData, yData, curZ, xPrec, yPrec, zPrec, err := compareMapData(mw.fw, typ, mapName)
	if err != nil {
		return nil, err
	}
	if len(curZ) != len(othZ) {
		return nil, fmt.Errorf("%s: %d values expected, got %d", mapName, len(curZ), len(othZ))
	}
	cur, err := mw.readonlyMapViewer(mapName, axis.ZDescription, axis, xData, yData, curZ, xPrec, yPrec, zPrec)
	if err != nil {
		return nil, err
	}
	oth, err := mw.readonlyMapViewer(mapName, axis.ZDescription, axis, xData, yData, othZ, xPrec, yPrec, zPrec)
	if err != nil {
		return nil, err
	}
	diff := make([]float64, len(curZ))
	for i := range curZ {
		diff[i] = curZ[i] - othZ[i]
	}
	diffMv, err := mw.readonlyMapViewer(mapName, "Δ "+axis.ZDescription, axis, xData, yData, diff, xPrec, yPrec, zPrec)
	if err != nil {
		return nil, err
	}
	return container.NewAppTabs(
		container.NewTabItem("Diff", diffMv),
		container.NewTabItem(curLabel, cur),
		container.NewTabItem(otherLabel, oth),
	), nil
}

// showAIMapDiff opens the AI chat's proposed values for a map next to the
// current ones. Called from the chat's tool loop, so it must run on the main
// thread — aichat wraps it in fyne.DoAndWait.
func (mw *MainWindow) showAIMapDiff(mapName string, proposed []float64) error {
	if mw.fw == nil {
		return errors.New("no binary loaded")
	}
	typ := symbol.ECUTypeFromString(mw.selects.ecuSelect.Selected)
	content, err := mw.mapDiffTabs(typ, mapName, "Before", "After", proposed)
	if err != nil {
		return err
	}
	title := "AI suggestion: " + mapName
	if w := mw.wm.HasWindow(title); w != nil {
		w.Close() // replace the previous suggestion for this map
	}
	inner := multiwindow.NewInnerWindowWithIcon(title, content, theme.SearchReplaceIcon())
	mw.wm.Add(inner)
	inner.Resize(fyne.NewSize(900, 600))
	return nil
}

func (mw *MainWindow) readonlyMapViewer(name, zLabel string, axis symbol.Axis, xData, yData, zData []float64, xPrec, yPrec, zPrec int) (*mapviewer.MapViewer, error) {
	return mapviewer.New(&mapviewer.Config{
		Name:           name,
		XData:          xData,
		YData:          yData,
		ZData:          zData,
		XPrecision:     xPrec,
		YPrecision:     yPrec,
		ZPrecision:     zPrec,
		XLabel:         axis.XDescription,
		YLabel:         axis.YDescription,
		ZLabel:         zLabel,
		MeshView:       mw.settings.GetMeshView(),
		MeshRenderer:   mw.settings.GetMeshRenderer(),
		Editable:       false,
		ColorblindMode: mw.settings.GetColorBlindMode(),
	})
}

// compareMapData resolves a map's axes + data from one collection. A trimmed
// version of newMapViewer's resolution: no as2, no T5 coolant special-case.
func compareMapData(coll symbol.FirmwareFile, typ symbol.ECUType, mapName string) (axis symbol.Axis, xData, yData, zData []float64, xPrec, yPrec, zPrec int, err error) {
	axis = symbol.GetInfo(typ, mapName)

	symX := coll.GetByName(axis.X)
	if symX == nil && axis.X == "BstKnkCal.fi_offsetXSP" {
		symX = coll.GetByName("BstKnkCal.OffsetXSP")
	}
	symY := coll.GetByName(axis.Y)
	symZ := coll.GetByName(axis.Z)
	if symZ == nil {
		err = fmt.Errorf("symbol %s not found", axis.Z)
		return
	}

	zData = symZ.Float64s()
	zPrec = symbol.GetPrecision(symZ.Correctionfactor)

	if symX != nil {
		xData = symX.Float64s()
		xPrec = symbol.GetPrecision(symX.Correctionfactor)
	} else {
		xData = []float64{0}
	}

	switch {
	case symY != nil:
		yData = symY.Float64s()
		yPrec = symbol.GetPrecision(symY.Correctionfactor)
	case len(xData) <= 1 && len(zData) > 1:
		// 1xN column with no Y axis: index it so the viewer can lay it out
		yData = make([]float64, len(zData))
		for i := range yData {
			yData[i] = float64(i)
		}
	default:
		yData = []float64{0}
	}
	return
}
