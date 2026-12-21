package windows

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/tuningpack"
	"github.com/roffe/txlogger/pkg/widgets"
	"github.com/roffe/txlogger/pkg/widgets/settings"
)

// exportBinSnapshotDialog lets the user choose a filter preset (or pick
// specific symbols from a searchable checklist) and export a JSON snapshot.
func (mw *MainWindow) exportBinSnapshotDialog() {
	if mw.fw == nil {
		mw.Error(fmt.Errorf("no binary loaded"))
		return
	}

	const (
		optCore     = "Core Tuning Maps (BFuelCal, InjCorrCal, Ign*, BoostCal, TorqueCal, ...)"
		optAll      = "All Calibration Symbols"
		optSelected = "Select Specific Symbols..."
	)

	allSymbols := tuningpack.AccessibleCalibrationSymbols(mw.fw)
	selected := make(map[string]bool, len(allSymbols))
	for _, name := range allSymbols {
		if tuningpack.IsCoreTuningSymbol(name) {
			selected[name] = true
		}
	}
	filtered := append([]string(nil), allSymbols...)

	countLbl := widget.NewLabel("")
	updateCount := func() {
		n := 0
		for _, on := range selected {
			if on {
				n++
			}
		}
		countLbl.SetText(fmt.Sprintf("%d / %d selected", n, len(allSymbols)))
	}
	updateCount()

	var symList *widget.List
	symList = widget.NewList(
		func() int { return len(filtered) },
		func() fyne.CanvasObject { return widget.NewCheck("", nil) },
		func(i widget.ListItemID, o fyne.CanvasObject) {
			if i < 0 || i >= len(filtered) {
				return
			}
			name := filtered[i]
			chk := o.(*widget.Check)
			chk.OnChanged = nil
			chk.Text = name
			chk.SetChecked(selected[name])
			chk.OnChanged = func(on bool) {
				selected[name] = on
				updateCount()
			}
			chk.Refresh()
		},
	)

	searchEntry := widget.NewEntry()
	searchEntry.SetPlaceHolder("Filter symbols...")
	searchEntry.OnChanged = func(q string) {
		q = strings.ToLower(strings.TrimSpace(q))
		filtered = filtered[:0]
		for _, name := range allSymbols {
			if q == "" || strings.Contains(strings.ToLower(name), q) {
				filtered = append(filtered, name)
			}
		}
		symList.Refresh()
		symList.ScrollToTop()
	}

	selCoreBtn := widget.NewButton("Select Core", func() {
		clear(selected)
		for _, name := range allSymbols {
			if tuningpack.IsCoreTuningSymbol(name) {
				selected[name] = true
			}
		}
		updateCount()
		symList.Refresh()
	})
	selAllBtn := widget.NewButton("Select Visible", func() {
		for _, name := range filtered {
			selected[name] = true
		}
		updateCount()
		symList.Refresh()
	})
	clearBtn := widget.NewButton("Clear All", func() {
		clear(selected)
		updateCount()
		symList.Refresh()
	})

	pickerBox := container.NewBorder(
		container.NewVBox(
			searchEntry,
			container.NewHBox(selCoreBtn, selAllBtn, clearBtn, countLbl),
		),
		nil, nil, nil,
		symList,
	)
	pickerBox.Hide()

	radio := widget.NewRadioGroup([]string{optCore, optAll, optSelected}, func(s string) {
		if s == optSelected {
			pickerBox.Show()
		} else {
			pickerBox.Hide()
		}
	})
	radio.SetSelected(optCore)

	info := widget.NewLabel(fmt.Sprintf("Loaded binary: %s (%d calibration symbols)", filepath.Base(mw.filename), len(allSymbols)))
	top := container.NewVBox(info, widget.NewSeparator(), radio)
	content := container.NewBorder(top, nil, nil, nil, pickerBox)

	d := dialog.NewCustomConfirm("Export Bin Snapshot (JSON)", "Export...", "Cancel", content, func(ok bool) {
		if !ok {
			return
		}
		var rawBin []byte
		if mw.filename != "" {
			rawBin, _ = os.ReadFile(mw.filename)
		}
		ecuType := symbol.ECUTypeFromString(mw.selects.ecuSelect.Selected)

		var snap *tuningpack.BinSnapshot
		var err error
		switch radio.Selected {
		case optAll:
			snap, err = tuningpack.ExportBinSnapshot(ecuType, mw.fw, mw.filename, rawBin, tuningpack.FilterAllCalibration)
		case optSelected:
			var chosen []string
			for _, name := range allSymbols {
				if selected[name] {
					chosen = append(chosen, name)
				}
			}
			snap, err = tuningpack.ExportBinSnapshotSelected(ecuType, mw.fw, mw.filename, rawBin, chosen)
		default:
			snap, err = tuningpack.ExportBinSnapshot(ecuType, mw.fw, mw.filename, rawBin, tuningpack.FilterCoreTuningMaps)
		}
		if err != nil {
			mw.Error(err)
			return
		}
		defaultName := "bin_snapshot.json"
		if mw.filename != "" {
			stem := strings.TrimSuffix(filepath.Base(mw.filename), filepath.Ext(mw.filename))
			defaultName = stem + "_snapshot.json"
		}
		dir := mw.dialogDir(settings.PrefsDialogDirExportSnap, defaultSnapshotsDir)
		widgets.SaveFileInDir(dir, func(dst string) {
			mw.rememberDialogDir(settings.PrefsDialogDirExportSnap, dst)
			if err := tuningpack.WriteBinSnapshot(dst, snap); err != nil {
				mw.Error(err)
				return
			}
			mw.Log(fmt.Sprintf("Exported %d symbols to %s (SHA256: %s)", snap.SymbolCount, dst, snap.BinSHA256[:12]))
			dialog.ShowInformation("Export Complete",
				fmt.Sprintf("Exported %d calibration symbols to:\n%s", snap.SymbolCount, dst), mw)
		}, "JSON Snapshot", "json", defaultName)
	}, mw)
	d.Resize(fyne.NewSize(620, 520))
	d.Show()
}

// importTuningPatchDialog opens a JSON patch file, validates it against the
// loaded binary, previews all symbol diffs with per-symbol checkboxes, and
// saves selected changes to a new checksummed .bin file.
func (mw *MainWindow) importTuningPatchDialog() {
	if mw.fw == nil {
		mw.Error(fmt.Errorf("no binary loaded"))
		return
	}

	dir := mw.dialogDir(settings.PrefsDialogDirImportSnap, defaultSnapshotsDir)
	widgets.SelectFileInDir(dir, func(r fyne.URIReadCloser) {
		if r == nil {
			return
		}
		patchPath := r.URI().Path()
		r.Close()
		mw.rememberDialogDir(settings.PrefsDialogDirImportSnap, patchPath)

		patch, err := tuningpack.ReadTuningPatch(patchPath)
		if err != nil {
			mw.Error(err)
			return
		}
		var rawBin []byte
		if mw.filename != "" {
			rawBin, _ = os.ReadFile(mw.filename)
		}
		ecuType := symbol.ECUTypeFromString(mw.selects.ecuSelect.Selected)
		val := tuningpack.ValidatePatch(ecuType, mw.fw, rawBin, patch)
		mw.showPatchDiffPreviewDialog(val)
	}, "Tuning Patch JSON", "json")
}

func (mw *MainWindow) showPatchDiffPreviewDialog(val *tuningpack.ValidationResult) {
	noChangesOnly := len(val.Changes) == 0 && len(val.Unchanged) > 0
	items := val.Changes
	if noChangesOnly {
		items = val.Unchanged
	}

	headerLines := []string{}
	if val.Description != "" {
		headerLines = append(headerLines, "Description: "+val.Description)
	}
	if val.SHA256Mismatch {
		headerLines = append(headerLines, fmt.Sprintf(
			"WARNING: target_bin_sha256 mismatch! Patch expects %s, loaded bin is %s",
			shortHash(val.ExpectedSHA256), shortHash(val.ActualSHA256),
		))
	}
	if noChangesOnly {
		headerLines = append(headerLines, fmt.Sprintf(
			"No differences detected vs. the loaded binary (%d matching symbol(s)). You can still select all or specific symbols to upload to a connected ECU.",
			len(items),
		))
	} else if len(val.Errors) > 0 {
		headerLines = append(headerLines, "Validation errors:\n- "+strings.Join(val.Errors, "\n- "))
	}

	headerLbl := widget.NewLabel(strings.Join(headerLines, "\n"))
	headerLbl.Wrapping = fyne.TextWrapWord

	if len(items) == 0 {
		dialog.ShowError(fmt.Errorf("no valid changes in patch:\n%s", strings.Join(val.Errors, "\n")), mw)
		return
	}

	reasonLbl := widget.NewLabel("")
	reasonLbl.Wrapping = fyne.TextWrapWord
	diffText := widget.NewLabel("")
	diffText.TextStyle = fyne.TextStyle{Monospace: true}
	diffScroll := container.NewScroll(diffText)

	showChange := func(idx int) {
		if idx < 0 || idx >= len(items) {
			return
		}
		ch := items[idx]
		reason := ch.Reason
		if reason == "" {
			reason = "(no reason specified)"
		}
		reasonLbl.SetText(fmt.Sprintf("%s (%dx%d) — %s", ch.Symbol, ch.Rows, ch.Cols, reason))
		diffText.SetText(formatChangeDiffTable(ch))
		diffScroll.Refresh()
	}

	// Build checkbox list on the left
	checkWidgets := make([]*widget.Check, 0, len(items))
	checks := make([]fyne.CanvasObject, 0, len(items))
	for i := range items {
		idx := i
		chk := widget.NewCheck(items[idx].Symbol, func(on bool) {
			items[idx].Selected = on
		})
		chk.SetChecked(items[idx].Selected)
		checkWidgets = append(checkWidgets, chk)
		viewBtn := widget.NewButtonWithIcon("", theme.VisibilityIcon(), func() {
			showChange(idx)
		})
		checks = append(checks, container.NewBorder(nil, nil, nil, viewBtn, chk))
	}
	showChange(0)

	selAllBtn := widget.NewButton("Select All", func() {
		for i, chk := range checkWidgets {
			items[i].Selected = true
			chk.SetChecked(true)
		}
	})
	selNoneBtn := widget.NewButton("Select None", func() {
		for i, chk := range checkWidgets {
			items[i].Selected = false
			chk.SetChecked(false)
		}
	})

	left := container.NewBorder(
		container.NewHBox(selAllBtn, selNoneBtn),
		nil, nil, nil,
		container.NewVScroll(container.NewVBox(checks...)),
	)
	right := container.NewBorder(reasonLbl, nil, nil, nil, diffScroll)
	split := container.NewHSplit(left, right)
	split.Offset = 0.30

	uploadECUBtn := widget.NewButtonWithIcon("Upload Selected to ECU...", theme.UploadIcon(), func() {
		if mw.dlc == nil {
			mw.Error(fmt.Errorf("not connected to ECU — start logging/connect to ECU first"))
			return
		}
		ramAddr := mw.profile().RAMAddress
		if ramAddr == nil {
			mw.Error(fmt.Errorf("live ECU RAM upload is not supported for %s", mw.profile().Name))
			return
		}
		uploadItems, skipped := buildPatchUploadItems(mw.fw, ramAddr, items)
		mw.showECUUploadDialog("Upload Patch Symbols to ECU", uploadItems, skipped)
	})
	if noChangesOnly {
		uploadECUBtn.Importance = widget.HighImportance
	}

	body := container.NewBorder(headerLbl, uploadECUBtn, nil, nil, split)

	if noChangesOnly {
		d := dialog.NewCustom("Import Patch / Tuning Pack — No File Differences", "Close", body, mw)
		d.Resize(fyne.NewSize(960, 620))
		d.Show()
		return
	}

	d := dialog.NewCustomConfirm("Import Patch / Tuning Pack — Diff Preview", "Apply & Save As New .bin", "Cancel", body, func(ok bool) {
		if !ok {
			return
		}
		defaultDst := tuningpack.DefaultPatchedFilename(mw.filename, time.Now())
		dir := mw.dialogDir(settings.PrefsDialogDirOpenBin, defaultBinDir)
		widgets.SaveFileInDir(dir, func(dst string) {
			mw.rememberDialogDir(settings.PrefsDialogDirOpenBin, dst)
			// Guard against silently overwriting the source binary
			if mw.filename != "" && strings.EqualFold(filepath.Clean(dst), filepath.Clean(mw.filename)) {
				mw.Error(fmt.Errorf("refusing to overwrite the source binary (%s); please choose a new filename", dst))
				return
			}
			// Reload a fresh copy from disk (or bytes) so in-memory fw isn't mutated on failure
			var srcBytes []byte
			var err error
			if mw.filename != "" {
				srcBytes, err = os.ReadFile(mw.filename)
			}
			if err != nil || len(srcBytes) == 0 {
				if raw, ok := mw.fw.(interface{ Bytes() []byte }); ok {
					srcBytes = append([]byte(nil), raw.Bytes()...)
				}
			}
			_, freshFW, err := symbol.Load(mw.filename, srcBytes, func(string) {})
			if err != nil {
				mw.Error(fmt.Errorf("failed to clone loaded binary: %w", err))
				return
			}
			applied, err := tuningpack.ApplyValidatedChanges(freshFW, val.Changes, dst)
			if err != nil {
				mw.Error(err)
				return
			}
			mw.Log(fmt.Sprintf("Applied %d patched symbol(s) and saved checksummed binary to %s", applied, dst))
			loggingActive := mw.loggingRunning || mw.dlc != nil
			msg := fmt.Sprintf("Applied %d symbol(s) and saved new binary:\n%s\n\nWould you like to open the patched binary now?", applied, dst)
			confirmText := "Open Patched Bin"
			if loggingActive {
				msg = fmt.Sprintf("Applied %d symbol(s) and saved new binary:\n%s\n\nLive logging is currently active. Stop logging and open the patched binary now?", applied, dst)
				confirmText = "Stop Logging & Open Patched Bin"
			}
			confirm := dialog.NewConfirm("Patch Applied", msg, func(openNew bool) {
				if !openNew {
					return
				}
				openPatched := func() {
					if err := mw.LoadSymbolsFromFile(dst); err != nil {
						mw.Error(err)
						return
					}
				}
				if mw.loggingRunning || mw.dlc != nil {
					mw.stopLoggingAndThen(5*time.Second, func(timedOut bool) {
						if timedOut && (mw.loggingRunning || mw.dlc != nil) {
							mw.Error(fmt.Errorf("timed out waiting for logging to stop; please stop logging manually before opening %s", filepath.Base(dst)))
							return
						}
						openPatched()
					})
					return
				}
				openPatched()
			}, mw)
			confirm.SetConfirmText(confirmText)
			confirm.SetDismissText("Stay on Current Bin")
			confirm.Show()
		}, "Binary file", "bin", filepath.Base(defaultDst))
	}, mw)
	d.Resize(fyne.NewSize(960, 640))
	d.Show()
}

func formatChangeDiffTable(ch tuningpack.ValidatedChange) string {
	var sb strings.Builder
	changed := 0
	sb.WriteString(fmt.Sprintf("%-8s %12s %12s %12s\n", "Cell", "Old", "New", "Delta"))
	for i := range ch.OldValues {
		d := ch.Deltas[i]
		if math.Abs(d) > 1e-9 {
			changed++
		}
		r := i / max(ch.Cols, 1)
		c := i % max(ch.Cols, 1)
		marker := " "
		if math.Abs(d) > 1e-9 {
			marker = "*"
		}
		sb.WriteString(fmt.Sprintf("%s[%2d,%2d] %12.4g %12.4g %+12.4g\n",
			marker, r, c, ch.OldValues[i], ch.NewValues[i], d))
	}
	return fmt.Sprintf("Modified cells: %d / %d\n\n%s", changed, len(ch.OldValues), sb.String())
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}
