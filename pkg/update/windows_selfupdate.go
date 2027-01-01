package update

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	windowsPortableAsset = "txlogger.zip"
	windowsSetupAsset    = "txlogger_setup.zip"
	windowsExeName       = "txlogger.exe"
	windowsSetupExeName  = "txlogger_setup.exe"
	windowsUninstallName = "Uninstall.exe"
)

type windowsInstallMode int

const (
	windowsInstallPortable windowsInstallMode = iota
	windowsInstallNSIS
)

// Test hooks for deterministic, process-free unit tests.
var (
	isWindowsPlatform       = func() bool { return runtime.GOOS == "windows" }
	windowsExecutablePath   = defaultExecutablePath
	windowsLaunchInstaller  = launchInstaller
	windowsScheduleRelaunch = scheduleRelaunch
)

func defaultExecutablePath() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved, nil
	}
	return p, nil
}

// findReleaseAsset returns the named asset of rel, or nil if it has none that
// can be downloaded.
func findReleaseAsset(rel *Release, name string) *Assets {
	if rel == nil {
		return nil
	}
	for i := range rel.Assets {
		if a := &rel.Assets[i]; strings.EqualFold(a.Name, name) && a.BrowserDownloadURL != "" {
			return a
		}
	}
	return nil
}

func canSelfUpdateWindows(rel *Release) bool {
	if !isWindowsPlatform() || rel == nil {
		return false
	}
	return findReleaseAsset(rel, windowsPortableAsset) != nil || findReleaseAsset(rel, windowsSetupAsset) != nil
}

// detectWindowsInstallMode reports whether exePath appears to be an NSIS
// installation (Uninstall.exe alongside the binary or a non-writable install
// directory such as Program Files) or a writable portable folder.
func detectWindowsInstallMode(exePath string) windowsInstallMode {
	dir := filepath.Dir(exePath)
	if _, err := os.Stat(filepath.Join(dir, windowsUninstallName)); err == nil {
		return windowsInstallNSIS
	}
	if !isDirWritable(dir) {
		return windowsInstallNSIS
	}
	return windowsInstallPortable
}

func isDirWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".txlogger-writecheck-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

// selfUpdateWindows downloads the appropriate Windows release asset from rel
// and either hands over to the NSIS installer, which runs silently once
// txlogger has exited and then relaunches it, or atomically updates a portable
// folder in place.
func selfUpdateWindows(rel *Release) (windowsInstallMode, string, error) {
	exePath, err := windowsExecutablePath()
	if err != nil {
		return windowsInstallPortable, "", fmt.Errorf("locate executable: %w", err)
	}
	mode := detectWindowsInstallMode(exePath)
	portable := findReleaseAsset(rel, windowsPortableAsset)
	setup := findReleaseAsset(rel, windowsSetupAsset)

	if mode == windowsInstallNSIS && setup != nil {
		setupExe, err := startSetupInstaller(setup, exePath)
		return windowsInstallNSIS, setupExe, err
	}

	if portable == nil {
		if setup != nil {
			setupExe, err := startSetupInstaller(setup, exePath)
			return windowsInstallNSIS, setupExe, err
		}
		return windowsInstallPortable, "", fmt.Errorf("release %s has no Windows update asset (%s or %s)", rel.TagName, windowsPortableAsset, windowsSetupAsset)
	}

	zipBytes, err := downloadAsset(portable)
	if err != nil {
		return windowsInstallPortable, "", err
	}
	targetDir := filepath.Dir(exePath)
	if err := applyPortableZip(zipBytes, targetDir); err != nil {
		return windowsInstallPortable, "", err
	}
	return windowsInstallPortable, exePath, nil
}

// startSetupInstaller downloads and unpacks the installer and starts the helper
// that runs it. The caller must quit txlogger for the installation to begin.
func startSetupInstaller(setup *Assets, exePath string) (string, error) {
	zipBytes, err := downloadAsset(setup)
	if err != nil {
		return "", err
	}
	tmpDir, err := os.MkdirTemp("", "txlogger-setup-*")
	if err != nil {
		return "", err
	}
	setupExe, err := extractSetupInstaller(zipBytes, tmpDir)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", err
	}
	if err := windowsLaunchInstaller(os.Getpid(), setupExe, exePath); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", fmt.Errorf("launch installer: %w", err)
	}
	return setupExe, nil
}

// extractSetupInstaller extracts txlogger_setup.exe from txlogger_setup.zip
// into workDir.
func extractSetupInstaller(zipBytes []byte, workDir string) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return "", fmt.Errorf("open setup archive: %w", err)
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if !strings.EqualFold(filepath.Base(f.Name), windowsSetupExeName) {
			continue
		}
		dst := filepath.Join(workDir, windowsSetupExeName)
		if err := copyZipEntry(f, dst); err != nil {
			return "", err
		}
		return dst, nil
	}
	return "", fmt.Errorf("archive does not contain %s", windowsSetupExeName)
}

// applyPortableZip extracts a portable txlogger.zip into a staging folder
// inside targetDir and swaps all files into place, renaming running binaries
// to *.old so Windows permits replacing them cleanly. On error, already-moved
// files are rolled back.
func applyPortableZip(zipBytes []byte, targetDir string) error {
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return fmt.Errorf("open update archive: %w", err)
	}
	stageDir, err := os.MkdirTemp(targetDir, ".txlogger-update-*")
	if err != nil {
		return fmt.Errorf("create staging dir: %w", err)
	}
	defer os.RemoveAll(stageDir)

	cleanStage := filepath.Clean(stageDir)
	stagePrefix := cleanStage + string(os.PathSeparator)

	type stagedFile struct {
		rel    string
		staged string
	}
	var files []stagedFile
	hasMainExe := false

	for _, f := range zr.File {
		rel := filepath.Clean(filepath.FromSlash(f.Name))
		if rel == "." || rel == "" {
			continue
		}
		if filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || rel == ".." {
			return fmt.Errorf("unsafe archive path %q", f.Name)
		}
		dst := filepath.Join(cleanStage, rel)
		if !strings.HasPrefix(dst, stagePrefix) {
			return fmt.Errorf("unsafe archive path %q", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return err
			}
			continue
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink entry %q in update archive", f.Name)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := copyZipEntry(f, dst); err != nil {
			return err
		}
		if strings.EqualFold(rel, windowsExeName) {
			hasMainExe = true
		}
		files = append(files, stagedFile{rel: rel, staged: dst})
	}
	if !hasMainExe {
		return fmt.Errorf("update archive does not contain %s", windowsExeName)
	}

	type moved struct {
		dst string
		bak string
	}
	var swapped []moved
	rollback := func() {
		for i := len(swapped) - 1; i >= 0; i-- {
			m := swapped[i]
			_ = os.Remove(m.dst)
			if m.bak != "" {
				_ = os.Rename(m.bak, m.dst)
			}
		}
	}

	for _, sf := range files {
		dst := filepath.Join(targetDir, sf.rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			rollback()
			return err
		}
		bak := ""
		if _, err := os.Stat(dst); err == nil {
			bak = dst + ".old"
			if err := os.Remove(bak); err != nil && !os.IsNotExist(err) {
				bak = fmt.Sprintf("%s.old.%d", dst, time.Now().UnixNano())
			}
			if err := os.Rename(dst, bak); err != nil {
				rollback()
				return fmt.Errorf("backup %s: %w", sf.rel, err)
			}
		}
		if err := os.Rename(sf.staged, dst); err != nil {
			if bak != "" {
				_ = os.Rename(bak, dst)
			}
			rollback()
			return fmt.Errorf("install %s: %w", sf.rel, err)
		}
		swapped = append(swapped, moved{dst: dst, bak: bak})
	}
	return nil
}

func copyZipEntry(f *zip.File, dst string) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, rc); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// CleanupOldBinary removes leftover *.old backup files left behind by a
// previous in-place Windows portable update.
func CleanupOldBinary() {
	if !isWindowsPlatform() {
		return
	}
	exePath, err := windowsExecutablePath()
	if err != nil {
		return
	}
	cleanupOldBinariesInDir(filepath.Dir(exePath))
}

func cleanupOldBinariesInDir(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		lower := strings.ToLower(name)
		if strings.HasSuffix(lower, ".old") || strings.Contains(lower, ".old.") {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}
