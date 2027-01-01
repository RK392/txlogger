package windows

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/tuningpack"
)

const (
	defaultUploadMaxRetries = 3
	defaultUploadInterDelay = 50 * time.Millisecond
)

var defaultUploadRetryDelays = []time.Duration{
	200 * time.Millisecond,
	500 * time.Millisecond,
	1000 * time.Millisecond,
}

type ramWriter interface {
	SetRAM(address uint32, data []byte) error
}

type ecuUploadItem struct {
	Name    string
	Address uint32
	Data    []byte
}

type ecuUploadResult struct {
	Item     ecuUploadItem
	Attempts int
	Err      error
}

type ecuUploadConfig struct {
	MaxRetries  int
	RetryDelays []time.Duration
	InterDelay  time.Duration
	Sleep       func(context.Context, time.Duration) error
	OnProgress  func(idx, total int, item ecuUploadItem, attempt, maxAttempts int, err error)
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// uploadSymbolsSequential writes items to ECU RAM one by one, retrying failed
// writes up to cfg.MaxRetries times with backoff. It continues through the list
// if an individual symbol exhausts retries, and stops early if ctx is cancelled.
func uploadSymbolsSequential(ctx context.Context, writer ramWriter, items []ecuUploadItem, cfg ecuUploadConfig) []ecuUploadResult {
	maxRetries := cfg.MaxRetries
	if maxRetries < 0 {
		maxRetries = defaultUploadMaxRetries
	}
	delays := cfg.RetryDelays
	if len(delays) == 0 {
		delays = defaultUploadRetryDelays
	}
	sleepFn := cfg.Sleep
	if sleepFn == nil {
		sleepFn = sleepWithContext
	}
	maxAttempts := maxRetries + 1
	results := make([]ecuUploadResult, 0, len(items))

	for i, item := range items {
		if err := ctx.Err(); err != nil {
			results = append(results, ecuUploadResult{Item: item, Err: err})
			continue
		}

		var lastErr error
		attempts := 0
		for attempt := 0; attempt < maxAttempts; attempt++ {
			if err := ctx.Err(); err != nil {
				lastErr = err
				break
			}
			attempts = attempt + 1
			if cfg.OnProgress != nil {
				cfg.OnProgress(i, len(items), item, attempts, maxAttempts, nil)
			}
			if err := writer.SetRAM(item.Address, item.Data); err == nil {
				lastErr = nil
				break
			} else {
				lastErr = err
				if cfg.OnProgress != nil {
					cfg.OnProgress(i, len(items), item, attempts, maxAttempts, err)
				}
				if attempt < maxRetries {
					delay := delays[min(attempt, len(delays)-1)]
					if sErr := sleepFn(ctx, delay); sErr != nil {
						lastErr = sErr
						break
					}
				}
			}
		}

		results = append(results, ecuUploadResult{
			Item:     item,
			Attempts: attempts,
			Err:      lastErr,
		})

		if lastErr == nil && i < len(items)-1 && cfg.InterDelay > 0 {
			if err := sleepFn(ctx, cfg.InterDelay); err != nil {
				// Context cancelled between symbols; remaining items will record ctx.Err().
				continue
			}
		}
	}

	return results
}

func buildCompareUploadItems(
	curFW, srcFW symbol.FirmwareFile,
	ramAddr func(*symbol.Symbol) (uint32, bool),
	names []string,
) (items []ecuUploadItem, skipped []string) {
	if curFW == nil || srcFW == nil || ramAddr == nil {
		return nil, nil
	}
	for _, name := range names {
		curSym := curFW.GetByName(name)
		srcSym := srcFW.GetByName(name)
		if curSym == nil || srcSym == nil {
			skipped = append(skipped, fmt.Sprintf("%s: symbol missing in one of the binaries", name))
			continue
		}
		addr, live := ramAddr(curSym)
		if !live {
			skipped = append(skipped, fmt.Sprintf("%s: not in ECU RAM (open binary required)", name))
			continue
		}
		payload := slices.Clone(srcSym.Bytes())
		if len(payload) == 0 || len(payload) != int(curSym.Length) {
			skipped = append(skipped, fmt.Sprintf("%s: length mismatch (source %d bytes != target %d bytes)", name, len(payload), curSym.Length))
			continue
		}
		items = append(items, ecuUploadItem{
			Name:    curSym.Name,
			Address: addr,
			Data:    payload,
		})
	}
	return items, skipped
}

func buildPatchUploadItems(
	fw symbol.FirmwareFile,
	ramAddr func(*symbol.Symbol) (uint32, bool),
	changes []tuningpack.ValidatedChange,
) (items []ecuUploadItem, skipped []string) {
	if fw == nil || ramAddr == nil {
		return nil, nil
	}
	for _, ch := range changes {
		if !ch.Selected {
			continue
		}
		sym := fw.GetByName(ch.Symbol)
		if sym == nil {
			skipped = append(skipped, fmt.Sprintf("%s: symbol not found in loaded binary", ch.Symbol))
			continue
		}
		addr, live := ramAddr(sym)
		if !live {
			skipped = append(skipped, fmt.Sprintf("%s: not in ECU RAM (open binary required)", ch.Symbol))
			continue
		}
		payload := sym.EncodeFloat64s(ch.NewValues)
		if len(payload) == 0 || len(payload) != int(sym.Length) {
			skipped = append(skipped, fmt.Sprintf("%s: encoded length %d != expected %d bytes", ch.Symbol, len(payload), sym.Length))
			continue
		}
		items = append(items, ecuUploadItem{
			Name:    sym.Name,
			Address: addr,
			Data:    payload,
		})
	}
	return items, skipped
}

// showECUUploadDialog uploads items to the connected ECU one by one, showing
// live progress, retry status, and a "Retry Failed" button if any symbol fails.
func (mw *MainWindow) showECUUploadDialog(title string, items []ecuUploadItem, skipped []string) {
	if mw.dlc == nil {
		mw.Error(fmt.Errorf("not connected to ECU — start logging/connect to ECU first"))
		return
	}
	if err := mw.ecuWriter().WriteBlocked(); err != nil {
		mw.Error(err)
		return
	}
	if len(items) == 0 {
		msg := "No RAM-writable symbols to upload."
		if len(skipped) > 0 {
			msg += "\n\nSkipped:\n- " + strings.Join(skipped, "\n- ")
		}
		dialog.ShowInformation(title, msg, mw)
		return
	}

	statusLbl := widget.NewLabel(fmt.Sprintf("Preparing to upload %d symbol(s)...", len(items)))
	statusLbl.Wrapping = fyne.TextWrapWord

	progress := widget.NewProgressBar()
	progress.Min = 0
	progress.Max = float64(len(items))

	var logLines []string
	for _, s := range skipped {
		logLines = append(logLines, "[SKIP] "+s)
	}
	logLbl := widget.NewLabel(strings.Join(logLines, "\n"))
	logLbl.TextStyle = fyne.TextStyle{Monospace: true}
	logScroll := container.NewScroll(logLbl)

	appendLog := func(line string) {
		logLines = append(logLines, line)
		logLbl.SetText(strings.Join(logLines, "\n"))
		logScroll.ScrollToBottom()
	}

	var (
		ctx    context.Context
		cancel context.CancelFunc
		failed []ecuUploadItem
	)

	var retryBtn, cancelBtn, closeBtn *widget.Button
	var d *dialog.CustomDialog

	runBatch := func(batch []ecuUploadItem) {
		if mw.dlc == nil {
			appendLog("[ERROR] ECU disconnected")
			statusLbl.SetText("Upload aborted: ECU disconnected.")
			return
		}
		ctx, cancel = context.WithCancel(context.Background())
		failed = nil
		progress.Max = float64(len(batch))
		progress.SetValue(0)
		retryBtn.Disable()
		closeBtn.Disable()
		cancelBtn.Enable()

		writer := mw.ecuWriter()
		go func() {
			results := uploadSymbolsSequential(ctx, writer, batch, ecuUploadConfig{
				MaxRetries:  defaultUploadMaxRetries,
				RetryDelays: defaultUploadRetryDelays,
				InterDelay:  defaultUploadInterDelay,
				OnProgress: func(idx, total int, item ecuUploadItem, attempt, maxAttempts int, err error) {
					fyne.Do(func() {
						if err == nil {
							if attempt == 1 {
								progress.SetValue(float64(idx))
							}
							statusLbl.SetText(fmt.Sprintf("Uploading %d/%d: %s (attempt %d/%d)...",
								idx+1, total, item.Name, attempt, maxAttempts))
						} else {
							line := fmt.Sprintf("[RETRY %d/%d] %s @ 0x%X failed: %v",
								attempt, maxAttempts, item.Name, item.Address, err)
							appendLog(line)
							mw.Log(line)
						}
					})
				},
			})

			fyne.Do(func() {
				cancelBtn.Disable()
				closeBtn.Enable()

				succeeded := 0
				for _, r := range results {
					if r.Err == nil {
						succeeded++
						line := fmt.Sprintf("[OK] %s @ 0x%X (%d bytes, attempt %d)",
							r.Item.Name, r.Item.Address, len(r.Item.Data), r.Attempts)
						appendLog(line)
						mw.Log(line)
					} else {
						failed = append(failed, r.Item)
						line := fmt.Sprintf("[FAIL] %s @ 0x%X after %d attempt(s): %v",
							r.Item.Name, r.Item.Address, r.Attempts, r.Err)
						appendLog(line)
						mw.Log(line)
					}
				}
				progress.SetValue(float64(len(batch)))

				if len(failed) == 0 {
					statusLbl.SetText(fmt.Sprintf("Uploaded %d/%d symbol(s) to ECU RAM.", succeeded, len(batch)))
				} else {
					statusLbl.SetText(fmt.Sprintf("Uploaded %d/%d symbol(s); %d failed.", succeeded, len(batch), len(failed)))
					retryBtn.Enable()
				}
			})
		}()
	}

	retryBtn = widget.NewButtonWithIcon("Retry Failed", theme.ViewRefreshIcon(), func() {
		if len(failed) > 0 {
			toRetry := slices.Clone(failed)
			appendLog(fmt.Sprintf("--- Retrying %d failed symbol(s) ---", len(toRetry)))
			runBatch(toRetry)
		}
	})
	retryBtn.Disable()

	cancelBtn = widget.NewButtonWithIcon("Cancel", theme.CancelIcon(), func() {
		if cancel != nil {
			cancel()
		}
		cancelBtn.Disable()
		statusLbl.SetText("Cancelling upload...")
	})

	closeBtn = widget.NewButton("Close", func() {
		if cancel != nil {
			cancel()
		}
		d.Hide()
	})
	closeBtn.Disable()

	top := container.NewVBox(statusLbl, progress)
	buttons := container.NewHBox(retryBtn, cancelBtn, closeBtn)
	body := container.NewBorder(top, buttons, nil, nil, logScroll)

	d = dialog.NewCustomWithoutButtons(title, body, mw)
	d.Resize(fyne.NewSize(640, 420))
	d.Show()

	runBatch(items)
}
