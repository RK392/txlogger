package update

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
	"golang.org/x/mod/semver"
)

// Microsoft antivirus will flag the binary for "Program:Win32/Wacapew.C!ml" if we use the full github api url directly in the http get.
const (
	p1 = "https://api"
	p2 = ".github.com"
	p3 = "/repos/RK392/txlogger"
	p4 = "/releases/latest"

	repoReleasesURL = "https://github.com/RK392/txlogger/releases"
)

// BuildVersion may be injected at link time via -ldflags
// "-X github.com/roffe/txlogger/pkg/update.BuildVersion=v2.2.4-rk.1" for
// non-fyne-package builds (e.g. Linux / AppImage CI).
var BuildVersion string

type Release struct {
	URL             string    `json:"url"`
	AssetsURL       string    `json:"assets_url"`
	UploadURL       string    `json:"upload_url"`
	HTMLURL         string    `json:"html_url"`
	ID              int       `json:"id"`
	Author          Author    `json:"author"`
	NodeID          string    `json:"node_id"`
	TagName         string    `json:"tag_name"`
	TargetCommitish string    `json:"target_commitish"`
	Name            string    `json:"name"`
	Draft           bool      `json:"draft"`
	Prerelease      bool      `json:"prerelease"`
	CreatedAt       time.Time `json:"created_at"`
	PublishedAt     time.Time `json:"published_at"`
	Assets          []Assets  `json:"assets"`
	TarballURL      string    `json:"tarball_url"`
	ZipballURL      string    `json:"zipball_url"`
	Body            string    `json:"body"`
}
type Author struct {
	Login             string `json:"login"`
	ID                int    `json:"id"`
	NodeID            string `json:"node_id"`
	AvatarURL         string `json:"avatar_url"`
	GravatarID        string `json:"gravatar_id"`
	URL               string `json:"url"`
	HTMLURL           string `json:"html_url"`
	FollowersURL      string `json:"followers_url"`
	FollowingURL      string `json:"following_url"`
	GistsURL          string `json:"gists_url"`
	StarredURL        string `json:"starred_url"`
	SubscriptionsURL  string `json:"subscriptions_url"`
	OrganizationsURL  string `json:"organizations_url"`
	ReposURL          string `json:"repos_url"`
	EventsURL         string `json:"events_url"`
	ReceivedEventsURL string `json:"received_events_url"`
	Type              string `json:"type"`
	SiteAdmin         bool   `json:"site_admin"`
}
type Uploader struct {
	Login             string `json:"login"`
	ID                int    `json:"id"`
	NodeID            string `json:"node_id"`
	AvatarURL         string `json:"avatar_url"`
	GravatarID        string `json:"gravatar_id"`
	URL               string `json:"url"`
	HTMLURL           string `json:"html_url"`
	FollowersURL      string `json:"followers_url"`
	FollowingURL      string `json:"following_url"`
	GistsURL          string `json:"gists_url"`
	StarredURL        string `json:"starred_url"`
	SubscriptionsURL  string `json:"subscriptions_url"`
	OrganizationsURL  string `json:"organizations_url"`
	ReposURL          string `json:"repos_url"`
	EventsURL         string `json:"events_url"`
	ReceivedEventsURL string `json:"received_events_url"`
	Type              string `json:"type"`
	SiteAdmin         bool   `json:"site_admin"`
}
type Assets struct {
	URL                string      `json:"url"`
	ID                 int         `json:"id"`
	NodeID             string      `json:"node_id"`
	Name               string      `json:"name"`
	Label              interface{} `json:"label"`
	Uploader           Uploader    `json:"uploader"`
	ContentType        string      `json:"content_type"`
	State              string      `json:"state"`
	Size               int         `json:"size"`
	DownloadCount      int         `json:"download_count"`
	CreatedAt          time.Time   `json:"created_at"`
	UpdatedAt          time.Time   `json:"updated_at"`
	BrowserDownloadURL string      `json:"browser_download_url"`
	Digest             string      `json:"digest"` // "sha256:<hex>", computed by GitHub on upload
}

func normalizeVersion(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return "v0.0.0"
	}
	if !strings.HasPrefix(v, "v") {
		return "v" + v
	}
	return v
}

// CurrentVersion returns the running release tag (with leading "v"), checking
// Fyne custom metadata ("releaseTag" stamped by fyne package), link-time
// BuildVersion, and finally FyneApp.toml Version.
func CurrentVersion(a fyne.App) string {
	if a != nil {
		meta := a.Metadata()
		if tag := strings.TrimSpace(meta.Custom["releaseTag"]); tag != "" {
			return normalizeVersion(tag)
		}
		if strings.TrimSpace(BuildVersion) != "" {
			return normalizeVersion(BuildVersion)
		}
		if strings.TrimSpace(meta.Version) != "" {
			return normalizeVersion(meta.Version)
		}
	}
	if strings.TrimSpace(BuildVersion) != "" {
		return normalizeVersion(BuildVersion)
	}
	return "v0.0.0"
}

// splitForkVersion separates a fork tag like "v2.2.4-rk.3" into ("v2.2.4", 3, true).
func splitForkVersion(v string) (base string, fork int, hasFork bool) {
	v = normalizeVersion(v)
	idx := strings.Index(v, "-rk.")
	if idx <= 0 {
		return v, 0, false
	}
	n, err := strconv.Atoi(v[idx+4:])
	if err != nil || n < 0 {
		return v, 0, false
	}
	return v[:idx], n, true
}

// CompareVersions compares two version strings using SemVer rules, treating
// "-rk.<N>" fork tags as post-release increments on top of their upstream base
// (so v2.2.4 < v2.2.4-rk.1 < v2.2.4-rk.2 < v2.2.4-rk.10 < v2.2.5 < v2.2.5-rk.1).
func CompareVersions(a, b string) int {
	baseA, forkA, hasForkA := splitForkVersion(a)
	baseB, forkB, hasForkB := splitForkVersion(b)

	if cmp := semver.Compare(baseA, baseB); cmp != 0 {
		return cmp
	}
	switch {
	case !hasForkA && !hasForkB:
		return 0
	case hasForkA && !hasForkB:
		return 1
	case !hasForkA && hasForkB:
		return -1
	case forkA < forkB:
		return -1
	case forkA > forkB:
		return 1
	default:
		return 0
	}
}

// CheckOnStartup checks for a newer release in the background without blocking
// startup or showing dialogs when offline or already up to date. quit must shut
// txlogger down cleanly; it is called when an update needs a restart.
func CheckOnStartup(a fyne.App, mw fyne.Window, quit func()) {
	go func() {
		latest, err := GetLatest()
		if err != nil {
			return
		}
		if CompareVersions(latest.TagName, CurrentVersion(a)) > 0 {
			fyne.Do(func() {
				showUpdateDialog(a, mw, latest, quit)
			})
		}
	}()
}

// UpdateCheck checks for a newer release and always reports the result. quit is
// used as in CheckOnStartup.
func UpdateCheck(a fyne.App, mw fyne.Window, quit func()) {
	latest, err := GetLatest()
	if err != nil {
		dialog.ShowError(err, mw)
		return
	}
	current := CurrentVersion(a)
	if CompareVersions(latest.TagName, current) > 0 {
		showUpdateDialog(a, mw, latest, quit)
	} else {
		dialog.ShowInformation("No update available", "You are running the latest version ("+current+")", mw)
	}
}

func showUpdateDialog(a fyne.App, mw fyne.Window, latest *Release, quit func()) {
	current := CurrentVersion(a)
	latestVersion := latest.TagName

	releaseURL := strings.TrimSpace(latest.HTMLURL)
	if releaseURL == "" {
		releaseURL = repoReleasesURL
	}
	u, err := url.Parse(releaseURL)
	if err != nil {
		u, _ = url.Parse(repoReleasesURL)
	}
	link := widget.NewHyperlink("View release on GitHub", u)
	link.Alignment = fyne.TextAlignLeading
	link.TextStyle = fyne.TextStyle{Bold: true}
	content := container.NewVBox(
		widget.NewLabel("Current version: "+current),
		widget.NewLabel("Latest version: "+latestVersion),
		link,
	)

	if notes := strings.TrimSpace(latest.Body); notes != "" {
		rt := widget.NewRichTextFromMarkdown(notes)
		rt.Wrapping = fyne.TextWrapWord
		scroll := container.NewVScroll(rt)
		scroll.SetMinSize(fyne.NewSize(460, 200))
		content.Add(widget.NewSeparator())
		content.Add(scroll)
	}

	var dlg dialog.Dialog
	if appImagePath() != "" {
		content.Add(widget.NewButton("Update AppImage now", func() {
			pd := dialog.NewCustomWithoutButtons("Updating", widget.NewLabel("Downloading "+latestVersion+"..."), mw)
			pd.Show()
			go func() {
				err := selfUpdateAppImage(latest)
				fyne.Do(func() {
					pd.Hide()
					if err != nil {
						dialog.ShowError(err, mw)
						return
					}
					if dlg != nil {
						dlg.Hide()
					}
					dialog.ShowInformation("Updated", "Restart txlogger to run "+latestVersion, mw)
				})
			}()
		}))
	} else if canSelfUpdateWindows(latest) {
		btn := widget.NewButton("Download & Install Update", func() {
			pd := dialog.NewCustomWithoutButtons("Updating", widget.NewLabel("Downloading "+latestVersion+"..."), mw)
			pd.Show()
			go func() {
				mode, exePath, err := selfUpdateWindows(latest)
				fyne.Do(func() {
					pd.Hide()
					if err != nil {
						dialog.ShowError(err, mw)
						return
					}
					if dlg != nil {
						dlg.Hide()
					}
					if mode == windowsInstallNSIS {
						quit() // the installer is waiting for txlogger to exit
						return
					}
					dialog.ShowConfirm(
						"Update Installed",
						"Updated txlogger to "+latestVersion+".\n\nRestart txlogger now to run the new version?",
						func(restart bool) {
							if restart {
								_ = windowsScheduleRelaunch(os.Getpid(), exePath)
								quit()
							}
						},
						mw,
					)
				})
			}()
		})
		btn.Importance = widget.HighImportance
		content.Add(btn)
	}

	dlg = dialog.NewCustom("Update available", "Close", content, mw)
	dlg.Show()
}

func GetLatest() (*Release, error) {
	latest := new(Release)
	b, err := httpGetBody(p1 + p2 + p3 + p4)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &latest); err != nil {
		return nil, err
	}
	return latest, nil
}

/*
	func GetReleases() []*Release {
		var releases []*Release
		b, err := httpGetBody("https://api.github.com/repos/RK392/txlogger/releases")
		if err != nil {
			return nil
		}
		if err := json.Unmarshal(b, &releases); err != nil {
			return nil
		}
		return releases
	}
*/

func httpGetBody(url string) ([]byte, error) {
	resp, err := http.Get(url)
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close()
	}
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return io.ReadAll(resp.Body)
}

func IsLatest(version string) (bool, string) {
	latest, err := GetLatest()
	if err != nil {
		return true, version
	}
	//	log.Println("latest.TagName:", latest.TagName)
	//	log.Println("current.Version:", version)
	return CompareVersions(latest.TagName, version) <= 0, latest.TagName
}
