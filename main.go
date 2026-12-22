package main

import (
	_ "embed"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	db "runtime/debug"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	_ "github.com/roffe/gocan/v2/adapters/all"
	_ "github.com/roffe/gocan/v2/adapters/combi"
	"github.com/roffe/txlogger/pkg/common"
	"github.com/roffe/txlogger/pkg/debug"
	"github.com/roffe/txlogger/pkg/ecu"
	"github.com/roffe/txlogger/pkg/ipc"
	"github.com/roffe/txlogger/pkg/presets"
	"github.com/roffe/txlogger/pkg/theme"
	"github.com/roffe/txlogger/pkg/tuningpack"
	"github.com/roffe/txlogger/pkg/update"
	"github.com/roffe/txlogger/pkg/widgets"
	"github.com/roffe/txlogger/pkg/widgets/settings"
	"github.com/roffe/txlogger/pkg/windows"
	symbol "github.com/roffe/ecusymbol"
	"time"
)

var (
	workDirectory          string
	allowMultipleInstances = false
	cliBinPath             string
	cliExportSnapshot      string
	cliSnapshotFilter      string
	cliImportPatch         string
	cliPatchOutPath        string
)

func init() {
	log.SetFlags(log.LstdFlags | log.Lshortfile)
	flag.StringVar(&workDirectory, "d", "", "working directory")
	flag.BoolVar(&allowMultipleInstances, "m", false, "allow multiple instances")
	flag.StringVar(&cliBinPath, "bin", "", "binary file path for headless snapshot export or patch import")
	flag.StringVar(&cliExportSnapshot, "export-snapshot", "", "export bin snapshot JSON to path and exit")
	flag.StringVar(&cliSnapshotFilter, "snapshot-filter", "core", "snapshot filter: core or all")
	flag.StringVar(&cliImportPatch, "import-patch", "", "import tuning patch JSON and exit")
	flag.StringVar(&cliPatchOutPath, "out", "", "output .bin path for -import-patch (defaults to <bin>_patched_<timestamp>.bin)")
	flag.Parse()

	log.SetFlags(log.Lshortfile | log.Lmicroseconds)
}

func runHeadlessTuningPack() bool {
	if cliExportSnapshot == "" && cliImportPatch == "" {
		return false
	}
	if cliBinPath == "" {
		fmt.Fprintln(os.Stderr, "error: -bin <file.bin> is required with -export-snapshot or -import-patch")
		os.Exit(1)
	}
	raw, err := os.ReadFile(cliBinPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error reading %s: %v\n", cliBinPath, err)
		os.Exit(1)
	}
	ecuType, fw, err := symbol.Load(cliBinPath, raw, func(string) {})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error loading binary: %v\n", err)
		os.Exit(1)
	}
	if cliExportSnapshot != "" {
		filter := tuningpack.FilterCoreTuningMaps
		if strings.EqualFold(cliSnapshotFilter, "all") {
			filter = tuningpack.FilterAllCalibration
		}
		snap, err := tuningpack.ExportBinSnapshot(ecuType, fw, cliBinPath, raw, filter)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error exporting snapshot: %v\n", err)
			os.Exit(1)
		}
		if err := tuningpack.WriteBinSnapshot(cliExportSnapshot, snap); err != nil {
			fmt.Fprintf(os.Stderr, "error writing snapshot: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Exported %d symbols to %s (sha256=%s)\n", snap.SymbolCount, cliExportSnapshot, snap.BinSHA256)
	}
	if cliImportPatch != "" {
		patch, err := tuningpack.ReadTuningPatch(cliImportPatch)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error reading patch: %v\n", err)
			os.Exit(1)
		}
		val := tuningpack.ValidatePatch(ecuType, fw, raw, patch)
		if val.SHA256Mismatch {
			fmt.Fprintf(os.Stderr, "warning: target_bin_sha256 mismatch (expected %s, got %s)\n", val.ExpectedSHA256, val.ActualSHA256)
		}
		if len(val.Errors) > 0 {
			for _, e := range val.Errors {
				fmt.Fprintf(os.Stderr, "validation error: %s\n", e)
			}
			os.Exit(1)
		}
		outPath := cliPatchOutPath
		if outPath == "" {
			outPath = tuningpack.DefaultPatchedFilename(cliBinPath, time.Now())
		}
		if strings.EqualFold(filepath.Clean(outPath), filepath.Clean(cliBinPath)) {
			fmt.Fprintln(os.Stderr, "error: refusing to overwrite source binary; specify a different -out path")
			os.Exit(1)
		}
		applied, err := tuningpack.ApplyValidatedChanges(fw, val.Changes, outPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error applying patch: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Applied %d symbol(s) to %s\n", applied, outPath)
	}
	return true
}

// Unfortunately Fyne installs its own signal handler that needs to be overridden to allow graceful shutdown on SIGINT/SIGTERM.
func signalHandler(mw *windows.MainWindow) {
	log.SetFlags(log.LstdFlags | log.Lshortfile)
	signal.Reset(syscall.SIGINT, syscall.SIGTERM)
	// debug.Log("installed signal handler")
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	s := <-sig
	debug.Log("caught:" + s.String())
	fyne.DoAndWait(mw.Close)
	// fyne.CurrentApp().Driver().Quit()
}

func main() {
	if widgets.RunFileChild() {
		return
	}
	if runHeadlessTuningPack() {
		return
	}

	// Clean up any leftover *.old backup files from a previous portable Windows self-update.
	update.CleanupOldBinary()

	// absolute path so -d (chdir) doesn't break the deferred remove
	if crashLog, err := filepath.Abs("crash.log"); err == nil {
		if f, err := os.Create(crashLog); err == nil {
			defer os.Remove(crashLog)
			defer f.Close()
			db.SetCrashOutput(f, db.CrashOptions{})
		}
	}

	InitConsole()

	// change working directory if requested
	if workDirectory != "" {
		if err := os.Chdir(workDirectory); err != nil {
			log.Printf("failed to change working directory to %s: %v", workDirectory, err)
		}
	}

	// if another instance is running, just show its window and exit
	if ipc.IsRunning() && !allowMultipleInstances {
		return
	}

	// create app
	tx := app.NewWithID("com.roffe.txlogger")

	// apply custom settings folder preference before creating directories or opening logs
	if dir := tx.Preferences().String(settings.PrefsSettingsDir); dir != "" {
		common.SetSettingsDir(dir)
	}
	if err := common.CreatetxloggerDirs(ecu.ProfileNames()); err != nil {
		log.Printf("error creating txlogger dirs: %v", err)
	}
	debug.Reopen()

	// startpprof()
	defer debug.Close()
	defer debug.Log("txlogger exit")
	th, err := theme.Load()
	if err != nil {
		debug.Log("theme.json: " + err.Error())
	}
	tx.Settings().SetTheme(th)

	/*
		if desk, ok := tx.(desktop.App); ok {
			m := fyne.NewMenu("MyApp",
				fyne.NewMenuItem("Show", func() {
					log.Println("Tapped show")
				}))
			desk.SetSystemTrayMenu(m)
		}
	*/

	// load presets
	if err := presets.Load(tx); err != nil {
		debug.Log("failed to load presets: " + err.Error())
	}

	// log version info
	metadata := tx.Metadata()
	debug.Log(fmt.Sprintf("starting txlogger %s build %d", update.CurrentVersion(tx), metadata.Build))

	// create main window
	mw := windows.NewMainWindow(tx)
	mw.SetIcon(fyne.CurrentApp().Icon())

	// install our own signal handler
	fyne.CurrentApp().Lifecycle().SetOnStarted(func() {
		go signalHandler(mw)
	})

	// start IPC server
	sockServ, err := ipc.NewServer(ipc.CreateIPCRouter(mw))
	if err != nil {
		debug.Log("error: " + err.Error())
	} else {
		defer sockServ.Close()
	}

	// handle command line arguments
	handleArgs(mw, tx)

	// show main window
	mw.ShowAndRun()
}

func handleArgs(mw *windows.MainWindow, tx fyne.App) {
	var loadedSymbols bool
	if filename := flag.Arg(0); filename != "" {
		switch strings.ToLower(path.Ext(filename)) {
		case ".bin":
			if err := mw.LoadSymbolsFromFile(filename); err != nil {
				mw.Error(err)
			} else {
				loadedSymbols = true
			}
		case ".t5l", ".t7l", ".t8l", ".csv":
			f, err := os.Open(filename)
			if err != nil {
				mw.Error(err)
			}
			defer f.Close()
			sz := mw.Canvas().Size()
			mw.LoadLogfile(filename, f, fyne.Position{X: sz.Width / 2, Y: sz.Height / 2})
		}
	}

	if filename := tx.Preferences().String("lastBinFile"); filename != "" && !loadedSymbols {
		if fileExists(filename) {
			if err := mw.LoadSymbolsFromFile(filename); err != nil {
				mw.Error(err)
			}
		}
	}
}

func fileExists(name string) bool {
	_, err := os.Stat(name)
	return !os.IsNotExist(err)
}
