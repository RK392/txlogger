package common

import (
	"cmp"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	Pi15            = math.Pi * 1.5
	Pi43            = math.Pi / 4 * 3
	PiDiv180        = math.Pi / 180
	OneOneFive      = 1.0 / 1.5    // 0.6666666666666666
	OneOneEight     = 1.0 / 1.8    // 0.5555555555555556
	OneHalf         = 1.0 / 2.0    // 0.5
	OneHalfOne      = 1.0 / 2.1    // 0.47619047619047616
	OneHalfSix      = 1.0 / 2.6    // 0.38461538461538464
	OneThird        = 1.0 / 3.0    // 0.3333333333333333
	OneThirdAndHalf = 1.0 / 3.5    // 0.2857142857142857
	OneFourth       = 1.0 / 4.0    // 0.25
	OneFifth        = 1.0 / 5.0    // 0.2
	OneSixth        = 1.0 / 6.0    // 0.16666666666666666
	OneSeventh      = 1.0 / 7.0    // 0.14285714285714285
	OneEight        = 1.0 / 8.0    // 0.125
	OneTenth        = 1.0 / 10.0   // 0.1
	OneTwelfth      = 1.0 / 12.0   // 0.08333333333333333
	OneTwentieth    = 1.0 / 20.0   // 0.05
	OneTwentyFifth  = 1.0 / 25.0   // 0.04
	OneSixthieth    = 1.0 / 60.0   // 0.016666666666666666
	OneEighthieth   = 1.0 / 80.0   // 0.0125
	OneTwohundredth = 1.0 / 200.0  // 0.005
	OneTwelvehundth = 1.0 / 1200.0 // 0.0008333333333333334
)

var safeNameRE = regexp.MustCompile(`[^\w.\-]+`) // allow letters, numbers, _, -, .

func SanitizeFilename(name string) string {
	name = filepath.Base(name) // strip directories
	name = safeNameRE.ReplaceAllString(name, "_")
	if name == "" || name == "." || name == ".." {
		name = fmt.Sprintf("file_%d", time.Now().Unix())
	}
	return name
}

func ListFilesInPathByExtension(path, ext string) ([]string, error) {
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.EqualFold(filepath.Ext(entry.Name()), ext) {
			files = append(files, entry.Name())
		}
	}
	return files, nil
}

var (
	settingsDirMu sync.RWMutex
	settingsDir   string
)

// SetSettingsDir sets a custom root directory for txlogger data and settings,
// replacing the default <home>/txlogger. Passing an empty string resets it
// back to the default.
func SetSettingsDir(dir string) {
	settingsDirMu.Lock()
	settingsDir = strings.TrimSpace(dir)
	settingsDirMu.Unlock()
}

// GetCustomSettingsDir returns the configured custom settings directory, or an
// empty string when the default <home>/txlogger location is in use.
func GetCustomSettingsDir() string {
	settingsDirMu.RLock()
	dir := settingsDir
	settingsDirMu.RUnlock()
	if dir != "" {
		return filepath.Clean(dir)
	}
	return ""
}

// DefaultSettingsDir returns the default txlogger settings folder (<home>/txlogger).
func DefaultSettingsDir() (string, error) {
	dir, err := GetUserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "txlogger"), nil
}

// GetSettingsDir returns the active settings folder: the custom directory set
// via SetSettingsDir, or the default <home>/txlogger when none is set.
func GetSettingsDir() (string, error) {
	if dir := GetCustomSettingsDir(); dir != "" {
		return dir, nil
	}
	return DefaultSettingsDir()
}

func getComponentDir(typ string) (string, error) {
	dir, err := GetSettingsDir()
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, typ)
	return p, createDirIfNotExists(p)
}

func GetLogPath() (string, error) {
	return getComponentDir("logs")
}

func GetADScannerPath() (string, error) {
	return getComponentDir("adscanner")
}

func GetLayoutPath() (string, error) {
	return getComponentDir("layouts")
}

func GetDashboardPath() (string, error) {
	return getComponentDir("dashboards")
}

func GetMatrixBuilderPath() (string, error) {
	return getComponentDir("matrixbuilder")
}

func GetScriptsPath() (string, error) {
	return getComponentDir("scripts")
}

func GetBinPath() (string, error) {
	return getComponentDir("bins")
}

func GetSnapshotsPath() (string, error) {
	return getComponentDir("snapshots")
}

func GetComponentPath(base, typ string) string {
	return filepath.Join(base, "txlogger", typ)
}

func GetUserHomeDir() (string, error) {
	dir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("could not determine user home directory: %v", err)
	}
	return dir, nil
}

// CreatetxloggerDirs creates the txlogger directory tree under the configured
// settings folder, with a scripts dir per ECU.
func CreatetxloggerDirs(ecus []string) error {
	path, err := GetSettingsDir()
	if err != nil {
		return err
	}

	logs := filepath.Join(path, "logs")
	layouts := filepath.Join(path, "layouts")
	bins := filepath.Join(path, "bins")
	adscanner := filepath.Join(path, "adscanner")
	dashboards := filepath.Join(path, "dashboards")
	snapshots := filepath.Join(path, "snapshots")

	dirs := []string{logs, layouts, bins, adscanner, dashboards, snapshots}
	for _, ecu := range ecus {
		dirs = append(dirs, filepath.Join(path, "scripts", ecu))
	}

	for _, p := range dirs {
		if err := createDirIfNotExists(p); err != nil {
			return err
		}
	}

	return nil
}

func createDirIfNotExists(path string) error {
	if err := os.MkdirAll(path, os.ModePerm); err != nil {
		return fmt.Errorf("could not create directory %s: %v", path, err)
	}
	return nil
}

func ParseFixedPrec(format string) int {
	if len(format) >= 4 && format[0] == '%' && format[1] == '.' && format[len(format)-1] == 'f' {
		n := 0
		has := false
		for i := 2; i < len(format)-1; i++ {
			ch := format[i]
			if ch < '0' || ch > '9' {
				return -1
			}
			has = true
			n = n*10 + int(ch-'0')
		}
		if has {
			return n
		}
	}
	return -1
}

func AppendFormatFloat(dst []byte, format string, v float64) []byte {
	if n := ParseFixedPrec(format); n >= 0 {
		return strconv.AppendFloat(dst, v, 'f', n, 64)
	}
	return fmt.Appendf(dst, format, v)
}

// SameTextBytes reports whether s and b have identical contents, without allocating.
func SameTextBytes(s string, b []byte) bool {
	if len(s) != len(b) {
		return false
	}
	for i, v := range b {
		if s[i] != v {
			return false
		}
	}
	return true
}

func Abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

type Number interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~float32 | ~float64
}

// Generic function that works with any numeric type
func FindMinMax[T Number](data []T) (T, T) {
	if len(data) == 0 {
		panic("empty slice")
	}

	min, max := data[0], data[0]
	for _, v := range data {
		if v < min {
			min = v
		}
		if v > max {
			max = v
		}
	}
	return min, max
}

func Clamp[T cmp.Ordered](value, min, max T) T {
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}
