package update

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
)

func makeZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCompareVersionsForkSemver(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v2.2.4-rk.1", "v2.2.4", 1},
		{"v2.2.4", "v2.2.4-rk.1", -1},
		{"v2.2.4-rk.1", "v2.2.4-rk.1", 0},
		{"v2.2.4-rk.2", "v2.2.4-rk.1", 1},
		{"v2.2.4-rk.10", "v2.2.4-rk.2", 1},
		{"v2.2.4-rk.2", "v2.2.4-rk.10", -1},
		{"v2.2.5", "v2.2.4-rk.99", 1},
		{"v2.2.5-rk.1", "v2.2.4-rk.99", 1},
		{"v2.2.5-rk.1", "v2.2.5", 1},
		{"2.2.4-rk.3", "v2.2.4-rk.2", 1},
		{"v1.10.0", "v1.2.0", 1},
		{"v1.2.0", "v1.2.0", 0},
	}
	for _, tc := range cases {
		if got := CompareVersions(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

type customMetaApp struct {
	fyne.App
	meta fyne.AppMetadata
}

func (a *customMetaApp) Metadata() fyne.AppMetadata { return a.meta }

func TestCurrentVersionPrecedence(t *testing.T) {
	origBuild := BuildVersion
	t.Cleanup(func() { BuildVersion = origBuild })

	BuildVersion = ""
	a := &customMetaApp{meta: fyne.AppMetadata{Version: "2.2.4"}}
	if got := CurrentVersion(a); got != "v2.2.4" {
		t.Fatalf("plain Version = %q, want v2.2.4", got)
	}

	BuildVersion = "v2.2.4-rk.5"
	if got := CurrentVersion(a); got != "v2.2.4-rk.5" {
		t.Fatalf("BuildVersion = %q, want v2.2.4-rk.5", got)
	}

	a.meta.Custom = map[string]string{"releaseTag": "v2.2.4-rk.9"}
	if got := CurrentVersion(a); got != "v2.2.4-rk.9" {
		t.Fatalf("Custom releaseTag = %q, want v2.2.4-rk.9", got)
	}
}

func TestApplyPortableZipAndCleanup(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "txlogger.exe"), []byte("old-exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "j2534proxy.exe"), []byte("old-proxy"), 0o755); err != nil {
		t.Fatal(err)
	}

	zb := makeZip(t, map[string]string{
		"txlogger.exe":   "new-exe",
		"j2534proxy.exe": "new-proxy",
		"libusb-1.0.dll": "new-dll",
	})
	if err := applyPortableZip(zb, dir); err != nil {
		t.Fatalf("applyPortableZip: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "txlogger.exe")); string(b) != "new-exe" {
		t.Errorf("txlogger.exe = %q, want new-exe", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "txlogger.exe.old")); string(b) != "old-exe" {
		t.Errorf("txlogger.exe.old = %q, want old-exe", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "libusb-1.0.dll")); string(b) != "new-dll" {
		t.Errorf("libusb-1.0.dll = %q, want new-dll", b)
	}

	cleanupOldBinariesInDir(dir)
	if _, err := os.Stat(filepath.Join(dir, "txlogger.exe.old")); !os.IsNotExist(err) {
		t.Errorf("txlogger.exe.old still exists after cleanup")
	}
	if _, err := os.Stat(filepath.Join(dir, "j2534proxy.exe.old")); !os.IsNotExist(err) {
		t.Errorf("j2534proxy.exe.old still exists after cleanup")
	}
}

func TestApplyPortableZipRejectsZipSlipAndMissingExe(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "txlogger.exe"), []byte("keep-me"), 0o755); err != nil {
		t.Fatal(err)
	}

	badZip := makeZip(t, map[string]string{
		"../evil.txt":  "pwn",
		"txlogger.exe": "new",
	})
	if err := applyPortableZip(badZip, dir); err == nil || !strings.Contains(err.Error(), "unsafe archive path") {
		t.Errorf("zip slip err = %v, want unsafe archive path", err)
	}

	missingExeZip := makeZip(t, map[string]string{"readme.txt": "hello"})
	if err := applyPortableZip(missingExeZip, dir); err == nil || !strings.Contains(err.Error(), "does not contain txlogger.exe") {
		t.Errorf("missing exe err = %v, want missing txlogger.exe", err)
	}

	if b, _ := os.ReadFile(filepath.Join(dir, "txlogger.exe")); string(b) != "keep-me" {
		t.Errorf("txlogger.exe modified after failed update: %q", b)
	}
}

func TestSelfUpdateWindowsNSISAndPortable(t *testing.T) {
	portableURL := "https://github.com/RK392/txlogger/releases/download/v2.2.4-rk.2/txlogger.zip"
	setupURL := "https://github.com/RK392/txlogger/releases/download/v2.2.4-rk.2/txlogger_setup.zip"

	portableZip := makeZip(t, map[string]string{"txlogger.exe": "new-portable-exe"})
	setupZip := makeZip(t, map[string]string{"txlogger_setup.exe": "fake-nsis-installer"})

	rel := &Release{
		TagName: "v2.2.4-rk.2",
		HTMLURL: "https://github.com/RK392/txlogger/releases/tag/v2.2.4-rk.2",
		Assets: []Assets{
			{Name: windowsPortableAsset, BrowserDownloadURL: portableURL, Digest: digestOf(portableZip)},
			{Name: windowsSetupAsset, BrowserDownloadURL: setupURL, Digest: digestOf(setupZip)},
		},
	}

	serveFake(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.String() {
		case portableURL:
			w.Write(portableZip)
		case setupURL:
			w.Write(setupZip)
		default:
			http.NotFound(w, r)
		}
	})

	origExe := windowsExecutablePath
	origLaunch := windowsLaunchInstaller
	t.Cleanup(func() {
		windowsExecutablePath = origExe
		windowsLaunchInstaller = origLaunch
	})

	// 1. Portable folder (no Uninstall.exe)
	portDir := t.TempDir()
	portExe := filepath.Join(portDir, "txlogger.exe")
	if err := os.WriteFile(portExe, []byte("old-portable-exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	windowsExecutablePath = func() (string, error) { return portExe, nil }

	mode, gotPath, err := selfUpdateWindows(rel)
	if err != nil {
		t.Fatalf("portable selfUpdateWindows: %v", err)
	}
	if mode != windowsInstallPortable || gotPath != portExe {
		t.Fatalf("got mode=%v path=%q, want portable & %q", mode, gotPath, portExe)
	}
	if b, _ := os.ReadFile(portExe); string(b) != "new-portable-exe" {
		t.Errorf("portable exe = %q, want new-portable-exe", b)
	}

	// 2. NSIS folder (Uninstall.exe present)
	nsisDir := t.TempDir()
	nsisExe := filepath.Join(nsisDir, "txlogger.exe")
	if err := os.WriteFile(nsisExe, []byte("old-nsis-exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nsisDir, "Uninstall.exe"), []byte("uninst"), 0o755); err != nil {
		t.Fatal(err)
	}
	windowsExecutablePath = func() (string, error) { return nsisExe, nil }

	var launched, target string
	windowsLaunchInstaller = func(pid int, p, exe string) error {
		if pid != os.Getpid() {
			t.Errorf("installer waits for pid %d, want our own %d", pid, os.Getpid())
		}
		launched, target = p, exe
		return nil
	}

	mode, setupPath, err := selfUpdateWindows(rel)
	if err != nil {
		t.Fatalf("NSIS selfUpdateWindows: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(setupPath)) })
	if mode != windowsInstallNSIS {
		t.Fatalf("mode = %v, want windowsInstallNSIS", mode)
	}
	if launched == "" || launched != setupPath {
		t.Fatalf("launched = %q, setupPath = %q", launched, setupPath)
	}
	if target != nsisExe {
		t.Errorf("relaunch target = %q, want %q", target, nsisExe)
	}
	if b, _ := os.ReadFile(setupPath); string(b) != "fake-nsis-installer" {
		t.Errorf("setup exe = %q, want fake-nsis-installer", b)
	}

	// 3. Neither is used when the download does not match its checksum, or when
	// the release has none.
	for _, digest := range []string{digestOf([]byte("something else")), ""} {
		rel.Assets[0].Digest, rel.Assets[1].Digest = digest, digest
		if err := os.WriteFile(portExe, []byte("keep-me"), 0o755); err != nil {
			t.Fatal(err)
		}
		launched = ""
		for _, exe := range []string{portExe, nsisExe} {
			windowsExecutablePath = func() (string, error) { return exe, nil }
			if _, _, err := selfUpdateWindows(rel); err == nil || !strings.Contains(err.Error(), "checksum") {
				t.Errorf("digest %q, %s: err = %v, want a checksum error", digest, filepath.Base(filepath.Dir(exe)), err)
			}
		}
		if launched != "" {
			t.Errorf("digest %q: installer was launched", digest)
		}
		if b, _ := os.ReadFile(portExe); string(b) != "keep-me" {
			t.Errorf("digest %q: portable exe = %q, want it untouched", digest, b)
		}
	}
}

func TestCheckOnStartupAndWindowsUpdateDialog(t *testing.T) {
	t.Setenv("APPIMAGE", "")
	origWin := isWindowsPlatform
	origExe := windowsExecutablePath
	origRel := windowsScheduleRelaunch
	t.Cleanup(func() {
		isWindowsPlatform = origWin
		windowsExecutablePath = origExe
		windowsScheduleRelaunch = origRel
	})
	isWindowsPlatform = func() bool { return true }

	portDir := t.TempDir()
	portExe := filepath.Join(portDir, "txlogger.exe")
	if err := os.WriteFile(portExe, []byte("old-exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	windowsExecutablePath = func() (string, error) { return portExe, nil }
	windowsScheduleRelaunch = func(int, string) error { return nil }

	portableURL := "https://github.com/RK392/txlogger/releases/download/v2.2.4-rk.1/txlogger.zip"
	portableZip := makeZip(t, map[string]string{"txlogger.exe": "updated-rk1-exe"})
	relJSON := fmt.Sprintf(`{
  "tag_name": "v2.2.4-rk.1",
  "name": "txlogger v2.2.4-rk.1",
  "html_url": "https://github.com/RK392/txlogger/releases/tag/v2.2.4-rk.1",
  "prerelease": false,
  "assets": [
    {"name": "txlogger.zip", "size": %d, "browser_download_url": %q, "digest": %q}
  ]
}`, len(portableZip), portableURL, digestOf(portableZip))

	serveFake(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.String() {
		case latestURL:
			io.WriteString(w, relJSON)
		case portableURL:
			w.Write(portableZip)
		default:
			http.NotFound(w, r)
		}
	})

	// Running base 2.2.4 -> CheckOnStartup should prompt with v2.2.4-rk.1 and Download & Install Update button.
	a, w := startApp(t, "2.2.4")
	CheckOnStartup(a, w, a.Quit)
	runQueued(t, a, func() bool { return strings.Contains(overlayTexts(w), "Update available") })

	btn := findButton(w, "Download & Install Update")
	if btn == nil {
		t.Fatalf("no Windows download button; dialog:\n%s", overlayTexts(w))
	}
	test.Tap(btn)
	runQueued(t, a, func() bool { return strings.Contains(overlayTexts(w), "Updated txlogger to v2.2.4-rk.1") })

	if b, _ := os.ReadFile(portExe); string(b) != "updated-rk1-exe" {
		t.Errorf("portable exe after UI update = %q, want updated-rk1-exe", b)
	}

	// Already on v2.2.4-rk.1 -> CheckOnStartup stays completely silent.
	a2, w2 := startApp(t, "2.2.4-rk.1")
	CheckOnStartup(a2, w2, a2.Quit)
	time.Sleep(50 * time.Millisecond)
	if got := overlayTexts(w2); got != "" {
		t.Errorf("CheckOnStartup showed unexpected dialog when up to date:\n%s", got)
	}
}
