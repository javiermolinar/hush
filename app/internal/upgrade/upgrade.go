// Package upgrade checks GitHub Releases for newer Hush versions and performs
// verified in-place upgrades of both the CLI and embedded backend (and Hush.app
// on macOS), coordinating with the Hush user service so active runs are not
// interrupted.
package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/javiermolinar/hush/app/internal/backendstart"
	"github.com/javiermolinar/hush/app/internal/buildinfo"
	"github.com/javiermolinar/hush/sdk"
)

const (
	DefaultRepo    = "javiermolinar/hush"
	DefaultAPIBase = "https://api.github.com"
	BundleID       = "io.github.javiermolinar.hush"
	CacheTTL       = 24 * time.Hour
	FailureBackoff = 1 * time.Hour

	ModeApp    = "app"
	ModeBinary = "binary"
)

var allowedRemoteHosts = map[string]bool{
	"api.github.com":                        true,
	"github.com":                            true,
	"objects.githubusercontent.com":         true,
	"release-assets.githubusercontent.com":  true,
	"github-releases.githubusercontent.com": true,
	"codeload.github.com":                   true,
}

// TargetInfo describes the local Hush installation that would be upgraded.
type TargetInfo struct {
	Mode         string `json:"mode"`
	Path         string `json:"path"`
	CLIPath      string `json:"cliPath"`
	AssetName    string `json:"assetName"`
	ChecksumName string `json:"checksumName"`
	CanUpgrade   bool   `json:"canUpgrade"`
	Reason       string `json:"reason,omitempty"`
}

// ReleaseAsset is one downloadable file attached to a GitHub Release.
type ReleaseAsset struct {
	Name        string `json:"name"`
	DownloadURL string `json:"browser_download_url"`
	Size        int64  `json:"size"`
}

// Release is the subset of a GitHub Release record needed by the upgrader.
type Release struct {
	TagName     string         `json:"tag_name"`
	HTMLURL     string         `json:"html_url"`
	PublishedAt string         `json:"published_at"`
	Draft       bool           `json:"draft"`
	Prerelease  bool           `json:"prerelease"`
	Assets      []ReleaseAsset `json:"assets"`
}

// Status is the JSON shape returned by `hush upgrade status --json` and
// `hush upgrade check --json`.
type Status struct {
	CurrentVersion  string `json:"currentVersion"`
	LatestVersion   string `json:"latestVersion,omitempty"`
	UpdateAvailable bool   `json:"updateAvailable"`
	ReleaseURL      string `json:"releaseUrl,omitempty"`
	PublishedAt     string `json:"publishedAt,omitempty"`
	AssetName       string `json:"assetName,omitempty"`
	InstallMode     string `json:"installMode"`
	Target          string `json:"target,omitempty"`
	CanUpgrade      bool   `json:"canUpgrade"`
	Reason          string `json:"reason,omitempty"`
	CheckedAt       string `json:"checkedAt,omitempty"`
	Cached          bool   `json:"cached"`
	Stale           bool   `json:"stale"`
}

// Options configures an upgrade run.
type Options struct {
	TargetVersion string // optional tag or semver (e.g. "v0.2.0"); empty selects latest
	NoRestart     bool
	QuitPID       int  // hidden: PID of HushMenu to terminate right before app swap
	RelaunchApp   bool // hidden: reopen Hush.app after swap
	JSON          bool
}

// Result is the JSON shape returned by `hush upgrade --json`.
type Result struct {
	PreviousVersion string `json:"previousVersion"`
	NewVersion      string `json:"newVersion"`
	InstallMode     string `json:"installMode"`
	Target          string `json:"target"`
	AssetName       string `json:"assetName,omitempty"`
	AlreadyCurrent  bool   `json:"alreadyCurrent,omitempty"`
	Restarted       bool   `json:"restarted"`
	ServiceAction   string `json:"serviceAction,omitempty"`
	RelaunchedApp   bool   `json:"relaunchedApp,omitempty"`
	Warning         string `json:"warning,omitempty"`
}

// Manager runs update checks and upgrades with injectable dependencies for tests.
type Manager struct {
	Client            *http.Client
	APIBase           string
	Repo              string
	Current           buildinfo.Info
	Executable        func() (string, error)
	HomeDir           func() (string, error)
	Now               func() time.Time
	ServiceState      func(context.Context) (backendstart.ServiceInfo, error)
	ServicePause      func(context.Context, io.Writer, io.Writer) error
	Standalone        func(context.Context) (bool, string, error)
	StandaloneRuns    func(ctx context.Context, socket string) (running int, partial bool, err error)
	CheckNode         func(context.Context) error
	RunCLI            func(ctx context.Context, cliPath string, args ...string) ([]byte, error)
	MountDMG          func(ctx context.Context, dmgPath, mountPoint string) error
	UnmountDMG        func(ctx context.Context, mountPoint string) error
	CopyApp           func(ctx context.Context, srcApp, dstApp string) error
	VerifyAppSign     func(ctx context.Context, appPath string) error
	VerifyAppIdentity func(ctx context.Context, appPath string) error
	TerminateApp      func(ctx context.Context, appPath string, extraPID int) (hadRunning bool, err error)
	OpenApp           func(ctx context.Context, appPath string) error
}

// DefaultManager constructs a Manager wired to the real host environment.
func DefaultManager() *Manager {
	apiBase := DefaultAPIBase
	repo := DefaultRepo
	// Only allow endpoint/repo overrides in non-release builds; release builds
	// pin GitHub Releases directly.
	if !buildinfo.IsRelease() {
		if v := strings.TrimSpace(os.Getenv("HUSH_UPGRADE_API_BASE")); v != "" {
			apiBase = strings.TrimRight(v, "/")
		}
		if v := strings.TrimSpace(os.Getenv("HUSH_UPGRADE_REPO")); v != "" {
			repo = v
		}
	}
	m := &Manager{
		APIBase:    apiBase,
		Repo:       repo,
		Current:    buildinfo.Current(),
		Executable: os.Executable,
		HomeDir:    os.UserHomeDir,
		Now:        time.Now,
		ServiceState: func(ctx context.Context) (backendstart.ServiceInfo, error) {
			return backendstart.ServiceState(ctx)
		},
		ServicePause: func(ctx context.Context, out, stderr io.Writer) error {
			return backendstart.Service(ctx, "pause", "", out, stderr)
		},
		Standalone: func(ctx context.Context) (bool, string, error) {
			return backendstart.Standalone(ctx)
		},
		StandaloneRuns:    defaultStandaloneRuns,
		CheckNode:         func(ctx context.Context) error { _, _, err := backendstart.NodeRuntime(ctx); return err },
		RunCLI:            defaultRunCLI,
		MountDMG:          defaultMountDMG,
		UnmountDMG:        defaultUnmountDMG,
		CopyApp:           defaultCopyApp,
		VerifyAppSign:     defaultVerifyAppSign,
		VerifyAppIdentity: defaultVerifyAppIdentity,
		TerminateApp:      defaultTerminateApp,
		OpenApp:           defaultOpenApp,
	}
	m.Client = m.newHTTPClient()
	return m
}

func (m *Manager) newHTTPClient() *http.Client {
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       60 * time.Second,
	}
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			return m.validateDownloadURL(req.URL.String())
		},
	}
}

func (m *Manager) httpClient() *http.Client {
	if m.Client == nil {
		return m.newHTTPClient()
	}
	// Copy to guarantee CheckRedirect is always enforced even with injected clients.
	c := *m.Client
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return m.validateDownloadURL(req.URL.String())
	}
	return &c
}

func defaultStandaloneRuns(ctx context.Context, socket string) (int, bool, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	client := sdk.NewClient(socket, sdk.ClientOptions{
		Capabilities:         map[string][]uint64{"intro": {sdk.IntroActionsVersion}},
		RequiredCapabilities: map[string]uint64{"hushProfile": 1},
	})
	defer client.Close()
	report, err := client.Intro(probeCtx, sdk.IntroScope{})
	if err != nil {
		return 0, false, err
	}
	return report.Sessions.Running, report.Sessions.Partial, nil
}

func defaultRunCLI(ctx context.Context, cliPath string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, cliPath, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return out, fmt.Errorf("%w: %s", err, msg)
		}
		return out, err
	}
	return out, nil
}

// DetectTarget classifies the current installation and whether it is eligible
// for in-place upgrade.
func (m *Manager) DetectTarget() TargetInfo {
	targetOS := m.Current.OS
	targetArch := m.Current.Arch
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	if targetArch == "" {
		targetArch = runtime.GOARCH
	}

	var resolved string
	if exe, err := m.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			resolved = real
		} else {
			resolved = exe
		}
	}

	info := TargetInfo{
		Mode:    ModeBinary,
		Path:    resolved,
		CLIPath: resolved,
	}

	if targetOS == "darwin" {
		if bundle := findAppBundle(resolved); bundle != "" {
			info.Mode = ModeApp
			info.Path = bundle
			info.CLIPath = filepath.Join(bundle, "Contents", "MacOS", "hush")
		}
	}

	asset, ok := assetForTarget(info.Mode, targetOS, targetArch)
	if !ok {
		info.CanUpgrade = false
		info.Reason = fmt.Sprintf("pre-built release archives are not published for %s/%s", targetOS, targetArch)
		return info
	}
	info.AssetName = asset
	info.ChecksumName = asset + ".sha256"

	if !m.Current.Release {
		info.CanUpgrade = false
		if info.Mode == ModeApp {
			info.Reason = "this is a development build; update from your checkout with 'mise run app:macos:install'"
		} else {
			info.Reason = "this is a development build; install a release build to use 'hush upgrade'"
		}
		return info
	}
	if resolved == "" {
		info.CanUpgrade = false
		info.Reason = "could not determine the installed Hush path"
		return info
	}
	if info.Mode == ModeApp {
		if strings.Contains(info.Path, "/AppTranslocation/") {
			info.CanUpgrade = false
			info.Reason = "Hush is running from an App Translocation path; move Hush.app to Applications first"
			return info
		}
		if filepath.Base(info.Path) != "Hush.app" || !m.isApplicationsBundle(info.Path) {
			info.CanUpgrade = false
			info.Reason = fmt.Sprintf("Hush.app at %s is outside /Applications or ~/Applications; move it to Applications first", info.Path)
			return info
		}
	}
	if _, ok := buildinfo.ParseSemver(m.Current.Version); !ok {
		info.CanUpgrade = false
		info.Reason = "this release build has no stamped version; pass '--to vX.Y.Z' to install a specific release"
		return info
	}
	info.CanUpgrade = true
	return info
}

func (m *Manager) isApplicationsBundle(bundlePath string) bool {
	dir := filepath.Dir(bundlePath)
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	if dir == "/Applications" {
		return true
	}
	home, err := m.HomeDir()
	if err != nil {
		return false
	}
	if dir == filepath.Join(home, "Applications") {
		return true
	}
	if real, err := filepath.EvalSymlinks(home); err == nil {
		return dir == filepath.Join(real, "Applications")
	}
	return false
}

func findAppBundle(path string) string {
	if path == "" {
		return ""
	}
	clean := filepath.Clean(path)
	if strings.HasSuffix(clean, ".app") {
		return clean
	}
	for dir := filepath.Dir(clean); dir != "/" && dir != "."; dir = filepath.Dir(dir) {
		if strings.HasSuffix(dir, ".app") {
			return dir
		}
	}
	return ""
}

func assetForTarget(mode, goos, goarch string) (string, bool) {
	switch goos + "/" + goarch {
	case "darwin/arm64", "darwin/amd64", "linux/arm64", "linux/amd64":
	default:
		return "", false
	}
	if mode == ModeApp && goos == "darwin" {
		return fmt.Sprintf("Hush-%s-%s.dmg", goos, goarch), true
	}
	return fmt.Sprintf("hush-%s-%s.tar.gz", goos, goarch), true
}

// Status reads the cached check result without making any network requests.
func (m *Manager) Status() Status {
	target := m.DetectTarget()
	st := Status{
		CurrentVersion: m.Current.Version,
		AssetName:      target.AssetName,
		InstallMode:    target.Mode,
		Target:         target.Path,
		CanUpgrade:     target.CanUpgrade,
		Reason:         target.Reason,
		Cached:         true,
		Stale:          true,
	}
	entry, ok := m.readCache()
	if !ok {
		return st
	}
	now := m.Now()
	st.LatestVersion = entry.LatestVersion
	st.ReleaseURL = sanitizeReleaseURL(entry.ReleaseURL)
	st.PublishedAt = entry.PublishedAt
	if !entry.CheckedAt.IsZero() {
		st.CheckedAt = entry.CheckedAt.UTC().Format(time.RFC3339)
		st.Stale = now.Before(entry.CheckedAt) || now.Sub(entry.CheckedAt) >= CacheTTL
	}
	// Back off passive refreshes briefly after a failed check attempt.
	if st.Stale && !entry.LastAttemptAt.IsZero() && !now.Before(entry.LastAttemptAt) && now.Sub(entry.LastAttemptAt) < FailureBackoff {
		st.Stale = false
	}
	st.UpdateAvailable = isNewer(m.Current.Version, entry.LatestVersion)
	return st
}

// Check queries GitHub Releases for the latest stable version, updates the
// local cache, and returns the resulting Status.
func (m *Manager) Check(ctx context.Context) (Status, error) {
	target := m.DetectTarget()
	now := m.Now().UTC()
	rel, err := m.fetchRelease(ctx, "")
	if err != nil {
		// Record attempt timestamp so offline passive checks back off.
		prev, _ := m.readCache()
		prev.LastAttemptAt = now
		_ = m.writeCache(prev)
		return Status{}, err
	}
	latest := buildinfo.NormalizeVersion(rel.TagName)
	releaseURL := sanitizeReleaseURL(rel.HTMLURL)
	_ = m.writeCache(cacheEntry{
		CheckedAt:     now,
		LastAttemptAt: now,
		LatestVersion: latest,
		ReleaseURL:    releaseURL,
		PublishedAt:   rel.PublishedAt,
	})
	return Status{
		CurrentVersion:  m.Current.Version,
		LatestVersion:   latest,
		UpdateAvailable: isNewer(m.Current.Version, latest),
		ReleaseURL:      releaseURL,
		PublishedAt:     rel.PublishedAt,
		AssetName:       target.AssetName,
		InstallMode:     target.Mode,
		Target:          target.Path,
		CanUpgrade:      target.CanUpgrade,
		Reason:          target.Reason,
		CheckedAt:       now.Format(time.RFC3339),
		Cached:          false,
		Stale:           false,
	}, nil
}

func isNewer(current, latest string) bool {
	cmp, ok := buildinfo.CompareSemver(current, latest)
	return ok && cmp < 0
}

func (m *Manager) fetchRelease(ctx context.Context, targetVersion string) (Release, error) {
	if !validRepo(m.Repo) {
		return Release{}, fmt.Errorf("invalid repository %q", m.Repo)
	}
	var endpoint string
	if targetVersion == "" {
		endpoint = fmt.Sprintf("%s/repos/%s/releases/latest", m.APIBase, m.Repo)
	} else {
		tag := buildinfo.NormalizeVersion(targetVersion)
		if _, ok := buildinfo.ParseSemver(tag); !ok {
			return Release{}, fmt.Errorf("invalid release version %q; expected vMAJOR.MINOR.PATCH", targetVersion)
		}
		endpoint = fmt.Sprintf("%s/repos/%s/releases/tags/%s", m.APIBase, m.Repo, url.PathEscape(tag))
	}
	if err := m.validateDownloadURL(endpoint); err != nil {
		return Release{}, err
	}
	metaCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(metaCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Release{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "hush/"+m.Current.Version)
	resp, err := m.httpClient().Do(req)
	if err != nil {
		return Release{}, fmt.Errorf("check releases: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		if targetVersion != "" {
			return Release{}, fmt.Errorf("release %s was not found", buildinfo.NormalizeVersion(targetVersion))
		}
		return Release{}, errors.New("no published Hush releases were found")
	}
	if resp.StatusCode == http.StatusForbidden {
		return Release{}, errors.New("GitHub API rate limit exceeded (HTTP 403); try again later")
	}
	if resp.StatusCode != http.StatusOK {
		return Release{}, fmt.Errorf("release check returned HTTP %d", resp.StatusCode)
	}
	var rel Release
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&rel); err != nil {
		return Release{}, fmt.Errorf("parse release metadata: %w", err)
	}
	if rel.Draft || rel.Prerelease {
		return Release{}, fmt.Errorf("release %q is not a stable release", rel.TagName)
	}
	if _, ok := buildinfo.ParseSemver(rel.TagName); !ok {
		return Release{}, fmt.Errorf("release tag %q is not a stable vMAJOR.MINOR.PATCH version", rel.TagName)
	}
	rel.HTMLURL = sanitizeReleaseURL(rel.HTMLURL)
	return rel, nil
}

func validRepo(repo string) bool {
	parts := strings.Split(repo, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return false
	}
	for _, p := range parts {
		for i := 0; i < len(p); i++ {
			c := p[i]
			ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
			if !ok {
				return false
			}
		}
	}
	return true
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

func (m *Manager) apiIsLoopback() bool {
	u, err := url.Parse(m.APIBase)
	return err == nil && isLoopbackHost(u.Hostname())
}

// validateDownloadURL enforces HTTPS and an explicit GitHub host allow-list on
// every request and redirect hop (permitting loopback HTTP only when APIBase
// itself points to loopback in offline tests).
func (m *Manager) validateDownloadURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid URL %q: %w", raw, err)
	}
	host := strings.ToLower(u.Hostname())
	switch u.Scheme {
	case "https":
		if allowedRemoteHosts[host] {
			return nil
		}
		if m.apiIsLoopback() && isLoopbackHost(host) {
			return nil
		}
		return fmt.Errorf("refusing download from untrusted host %q", host)
	case "http":
		if m.apiIsLoopback() && isLoopbackHost(host) {
			return nil
		}
		return fmt.Errorf("refusing non-HTTPS URL %q", raw)
	default:
		return fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
}

func (m *Manager) validateAssetURL(raw, tag, name string) error {
	if err := m.validateDownloadURL(raw); err != nil {
		return err
	}
	if m.APIBase == DefaultAPIBase {
		want := fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", m.Repo, tag, name)
		if raw != want {
			return fmt.Errorf("unexpected download URL %q (expected %q)", raw, want)
		}
	}
	return nil
}

func sanitizeReleaseURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Hostname(), "github.com") {
		return ""
	}
	return u.String()
}

// FormatStatus returns a concise human-readable summary of Status.
func FormatStatus(st Status) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Current version: %s\n", st.CurrentVersion)
	if st.LatestVersion != "" {
		fmt.Fprintf(&b, "Latest version:  %s\n", st.LatestVersion)
	} else {
		fmt.Fprintln(&b, "Latest version:  unknown (run 'hush upgrade check')")
	}
	fmt.Fprintf(&b, "Install mode:    %s", st.InstallMode)
	if st.Target != "" {
		fmt.Fprintf(&b, " (%s)", st.Target)
	}
	b.WriteByte('\n')
	switch {
	case st.UpdateAvailable && st.CanUpgrade:
		fmt.Fprintf(&b, "Update available: %s — run 'hush upgrade'\n", st.LatestVersion)
	case st.UpdateAvailable && !st.CanUpgrade:
		fmt.Fprintf(&b, "Update available: %s (%s)\n", st.LatestVersion, st.Reason)
	case st.LatestVersion != "" && !st.UpdateAvailable:
		if _, ok := buildinfo.ParseSemver(st.CurrentVersion); ok {
			fmt.Fprintln(&b, "Hush is up to date.")
		} else if !st.CanUpgrade && st.Reason != "" {
			fmt.Fprintf(&b, "Upgrade unavailable: %s\n", st.Reason)
		}
	case !st.CanUpgrade && st.Reason != "":
		fmt.Fprintf(&b, "Upgrade unavailable: %s\n", st.Reason)
	}
	if st.ReleaseURL != "" {
		fmt.Fprintf(&b, "Release notes:   %s\n", st.ReleaseURL)
	}
	return b.String()
}

// FormatResult returns a concise human-readable summary of Result.
func FormatResult(res Result) string {
	if res.AlreadyCurrent {
		return fmt.Sprintf("Hush is already up to date (%s).\n", res.NewVersion)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Updated Hush from %s to %s (%s).\n", res.PreviousVersion, res.NewVersion, res.Target)
	switch res.ServiceAction {
	case "resumed":
		fmt.Fprintln(&b, "Hush user service resumed with the new version.")
	case "left-paused":
		fmt.Fprintln(&b, "Hush user service was already paused and was left paused.")
	case "restarted-standalone":
		fmt.Fprintln(&b, "Local Hush backend restarted with the new version.")
	}
	if res.Warning != "" {
		fmt.Fprintf(&b, "Warning: %s\n", res.Warning)
	}
	return b.String()
}
