// Command redundantair is a standalone Trionic 7 MAFCal.m_RedundantAirMap
// calibration tool that processes one or more txlogger CSV/t7l/bpl logs
// against a loaded .bin or BinSnapshot JSON and outputs a diagnostic report,
// txlogger/T7Suite clipboard string, tuningpack-compatible patch JSON, and/or
// checksummed patched .bin copy.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/redundantair"
	"github.com/roffe/txlogger/pkg/tuningpack"
)

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			*m = append(*m, part)
		}
	}
	return nil
}

func main() {
	def := redundantair.DefaultSettings()

	var (
		binPath      string
		logArgs      multiFlag
		outPatch     string
		outBin       string
		outReport    string
		printT7Str   bool
		quiet        bool
		desc         string
		smoothing    float64
		minSamples   int
		maxStepPct   float64
		maxDPdt      float64
		maxDMAFdt    float64
		maxDPedaldt  float64
		maxDRPMdt    float64
		minTEng      float64
		minTAir      float64
		maxTAir      float64
		fcutLock     float64
		transLock    float64
		bypassSettle float64
		purgeMode    string
		aggMethod    string
		noTransFlag  bool
		inclClamped  bool
		noMonotonic  bool
	)

	flag.StringVar(&binPath, "bin", "", "Path to T7 .bin firmware file or txlogger snapshot .json (required)")
	flag.Var(&logArgs, "log", "Log file path or glob pattern (.csv, .t7l, .bpl); repeatable or comma-separated")
	flag.StringVar(&outPatch, "out-patch", "", "Write tuningpack-compatible patch JSON to this path")
	flag.StringVar(&outBin, "out-bin", "", "Apply calibrated map and write a new checksummed .bin (requires .bin input)")
	flag.StringVar(&outReport, "report", "", "Optional path to save the full text diagnostic report")
	flag.BoolVar(&printT7Str, "txlogger-string", false, "Print updated MAFCal.m_RedundantAirMap in txlogger/T7Suite clipboard format")
	flag.BoolVar(&quiet, "quiet", false, "Suppress report printout to stdout")
	flag.StringVar(&desc, "description", "", "Optional patch description override")

	flag.Float64Var(&smoothing, "smoothing", def.Smoothing, "Smoothing blend factor 0..1 (e.g. 0.5 = 50%)")
	flag.IntVar(&minSamples, "min-samples", def.MinSamplesPerCell, "Minimum valid steady samples per cell")
	flag.Float64Var(&maxStepPct, "max-step", def.MaxStepPct, "Maximum per-pass relative change per cell (%)")
	flag.Float64Var(&maxDPdt, "max-dpdt", def.MaxDPdt, "Max |dP/dt| steady-state threshold (bar/s)")
	flag.Float64Var(&maxDMAFdt, "max-dmafdt", def.MaxDMAFdt, "Max |dMAF/dt| steady-state threshold (mg/c/s)")
	flag.Float64Var(&maxDPedaldt, "max-dpedaldt", def.MaxDPedaldt, "Max |dPedal/dt| steady-state threshold (%/s)")
	flag.Float64Var(&maxDRPMdt, "max-drpmdt", def.MaxDRPMdt, "Max |dRPM/dt| steady-state threshold (RPM/s)")
	flag.Float64Var(&minTEng, "min-t-engine", def.MinTEngine, "Minimum coolant temperature (°C)")
	flag.Float64Var(&minTAir, "min-t-air", def.MinTAirInlet, "Minimum inlet air temperature (°C)")
	flag.Float64Var(&maxTAir, "max-t-air", def.MaxTAirInlet, "Maximum inlet air temperature (°C)")
	flag.Float64Var(&fcutLock, "fcut-lockout", def.FCutRecoverySec, "Fuel-cut recovery lockout (s)")
	flag.Float64Var(&transLock, "trans-lockout", def.TransRecoverySec, "Trans.ST_Active recovery lockout (s)")
	flag.Float64Var(&bypassSettle, "bypass-settle", def.BypassSettleSec, "Out.CMD_Bypass transition settling lockout (s)")
	flag.StringVar(&purgeMode, "purge", def.PurgeMode, "EVAP purge handling: Exclude, Compensate, or Ignore")
	flag.StringVar(&aggMethod, "agg", def.AggregationMethod, "Cell aggregation method: Median or Mean")
	flag.BoolVar(&noTransFlag, "ignore-trans-flag", false, "Do not exclude rows when Trans.ST_Active != 0")
	flag.BoolVar(&inclClamped, "include-clamped", false, "Include rows beyond MAFCal.LoadYSP / n_EngXSP bounds (not recommended)")
	flag.BoolVar(&noMonotonic, "no-monotonic", false, "Disable pressure-axis monotonicity enforcement")

	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: %s --bin <file.bin|snapshot.json> --log <log1.csv> [--log <log2.csv> ...] [options] [extra_logs...]\n\n", filepath.Base(os.Args[0]))
		flag.PrintDefaults()
	}
	flag.Parse()

	// Accept trailing positional arguments as additional log paths/globs.
	for _, arg := range flag.Args() {
		_ = logArgs.Set(arg)
	}

	if strings.TrimSpace(binPath) == "" {
		fmt.Fprintln(os.Stderr, "error: --bin is required")
		flag.Usage()
		os.Exit(2)
	}
	if len(logArgs) == 0 {
		fmt.Fprintln(os.Stderr, "error: at least one log file is required (--log or positional arguments)")
		flag.Usage()
		os.Exit(2)
	}

	// Expand globs cleanly (especially on Windows shells that don't expand wildcards).
	var logPaths []string
	seenPath := make(map[string]bool)
	for _, pat := range logArgs {
		matches, err := filepath.Glob(pat)
		if err != nil || len(matches) == 0 {
			matches = []string{pat}
		}
		for _, p := range matches {
			clean := filepath.Clean(p)
			if !seenPath[clean] {
				seenPath[clean] = true
				logPaths = append(logPaths, clean)
			}
		}
	}

	var (
		mapData *redundantair.MapData
		rawBin  []byte
		isBin   bool
		err     error
	)
	if strings.EqualFold(filepath.Ext(binPath), ".json") {
		mapData, err = redundantair.LoadMapFromSnapshotFile(binPath)
	} else {
		isBin = true
		mapData, _, rawBin, err = redundantair.LoadMapFromBinFile(binPath)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error loading %s: %v\n", binPath, err)
		os.Exit(1)
	}

	logs := make([]redundantair.LogFile, 0, len(logPaths))
	for _, p := range logPaths {
		lf, err := redundantair.LoadLogFile(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: failed to load %s: %v\n", p, err)
			continue
		}
		logs = append(logs, lf)
	}
	if len(logs) == 0 {
		fmt.Fprintln(os.Stderr, "error: no valid log files could be parsed")
		os.Exit(1)
	}

	cfg := def
	cfg.Smoothing = smoothing
	cfg.MinSamplesPerCell = minSamples
	cfg.MaxStepPct = maxStepPct
	cfg.MaxDPdt = maxDPdt
	cfg.MaxDMAFdt = maxDMAFdt
	cfg.MaxDPedaldt = maxDPedaldt
	cfg.MaxDRPMdt = maxDRPMdt
	cfg.MinTEngine = minTEng
	cfg.MinTAirInlet = minTAir
	cfg.MaxTAirInlet = maxTAir
	cfg.FCutRecoverySec = fcutLock
	cfg.ExcludeTransFlag = !noTransFlag
	cfg.TransRecoverySec = transLock
	cfg.BypassSettleSec = bypassSettle
	cfg.PurgeMode = purgeMode
	cfg.AggregationMethod = aggMethod
	cfg.ExcludeClamped = !inclClamped
	cfg.EnforceMonotonicity = !noMonotonic
	cfg = cfg.Normalized()

	res, err := redundantair.Calibrate(mapData, logs, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "calibration error: %v\n", err)
		os.Exit(1)
	}

	report := redundantair.FormatReport(mapData, res)
	if !quiet {
		fmt.Print(report)
	}
	if outReport != "" {
		if err := os.WriteFile(outReport, []byte(report), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "error writing report %s: %v\n", outReport, err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "Wrote report to %s\n", outReport)
	}

	if printT7Str {
		fmt.Println("\n--- txlogger / T7Suite Map String ---")
		fmt.Println(redundantair.FormatT7SuiteString(res.NewValues, mapData.Cols(), mapData.Rows()))
	}

	if outPatch != "" || outBin != "" {
		patch, err := redundantair.BuildPatch(mapData, res, desc)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error building patch: %v\n", err)
			os.Exit(1)
		}
		if outPatch != "" {
			if err := tuningpack.WriteTuningPatch(outPatch, patch); err != nil {
				fmt.Fprintf(os.Stderr, "error writing patch %s: %v\n", outPatch, err)
				os.Exit(1)
			}
			fmt.Fprintf(os.Stderr, "Wrote tuningpack patch to %s (%d updated cell(s))\n", outPatch, res.UpdatedCells)
		}
		if outBin != "" {
			if !isBin {
				fmt.Fprintln(os.Stderr, "error: --out-bin requires a .bin input file (not a JSON snapshot)")
				os.Exit(1)
			}
			if strings.EqualFold(filepath.Clean(outBin), filepath.Clean(binPath)) {
				fmt.Fprintf(os.Stderr, "error: refusing to overwrite source binary %s; specify a new filename\n", outBin)
				os.Exit(1)
			}
			_, freshFW, err := symbol.Load(binPath, rawBin, func(string) {})
			if err != nil {
				fmt.Fprintf(os.Stderr, "error reloading binary for patching: %v\n", err)
				os.Exit(1)
			}
			val := tuningpack.ValidatePatch(symbol.ECU_T7, freshFW, rawBin, patch)
			if len(val.Errors) > 0 {
				fmt.Fprintf(os.Stderr, "patch validation errors: %s\n", strings.Join(val.Errors, "; "))
				os.Exit(1)
			}
			if len(val.Changes) == 0 {
				fmt.Fprintln(os.Stderr, "no cell values changed vs. source binary; skipping --out-bin write")
			} else {
				applied, err := tuningpack.ApplyValidatedChanges(freshFW, val.Changes, outBin)
				if err != nil {
					fmt.Fprintf(os.Stderr, "error applying patch to %s: %v\n", outBin, err)
					os.Exit(1)
				}
				fmt.Fprintf(os.Stderr, "Applied %d symbol(s) and wrote checksummed binary to %s\n", applied, outBin)
			}
		}
	}
}
