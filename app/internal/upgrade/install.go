package upgrade

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/javiermolinar/hush/app/internal/buildinfo"
	"golang.org/x/sys/unix"
)

const (
	maxChecksumBytes       = 64 << 10
	maxTarballBytes        = 256 << 20
	maxDMGBytes            = 512 << 20
	downloadTimeout        = 10 * time.Minute
	serviceReadyTimeout    = 45 * time.Second
	commitOperationTimeout = 90 * time.Second
)

func (m *Manager) acquireLock() (*os.File, error) {
	dir, err := m.stateDir()
	if err != nil {
		return nil, err
	}
	lockPath := filepath.Join(dir, lockFileName)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("another Hush upgrade is already in progress")
		}
		return nil, fmt.Errorf("lock upgrade state: %w", err)
	}
	return f, nil
}

// Upgrade downloads, verifies, and installs the requested (or latest) release,
// pausing and resuming the user service (or restarting a standalone backend)
// around the atomic swap.
func (m *Manager) Upgrade(ctx context.Context, opts Options, progress io.Writer) (Result, error) {
	if progress == nil {
		progress = io.Discard
	}
	if opts.QuitPID > 0 {
		signal.Ignore(syscall.SIGPIPE)
	}
	if os.Getenv("HUSH_SOCKET") != "" {
		return Result{}, errors.New("upgrade controls the local Hush installation; unset HUSH_SOCKET")
	}
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		return Result{}, errors.New("run 'hush upgrade' as your login user, not with sudo")
	}

	target := m.DetectTarget()
	if !target.CanUpgrade {
		// Allow explicit --to on unstamped release builds only (still requires
		// release tag, valid path, Applications location on macOS, etc.).
		_, hasSemver := buildinfo.ParseSemver(m.Current.Version)
		if !(m.Current.Release && !hasSemver && opts.TargetVersion != "" && target.Path != "" &&
			(target.Mode != ModeApp || (filepath.Base(target.Path) == "Hush.app" && m.isApplicationsBundle(target.Path) && !strings.Contains(target.Path, "/AppTranslocation/")))) {
			return Result{}, errors.New(target.Reason)
		}
	}

	lock, err := m.acquireLock()
	if err != nil {
		return Result{}, err
	}
	defer lock.Close()

	logf := func(format string, args ...any) {
		if !opts.JSON {
			fmt.Fprintf(progress, format+"\n", args...)
		}
	}

	logf("Checking releases…")
	rel, err := m.fetchRelease(ctx, opts.TargetVersion)
	if err != nil {
		return Result{}, err
	}
	targetVersion := buildinfo.NormalizeVersion(rel.TagName)

	res := Result{
		PreviousVersion: m.Current.Version,
		NewVersion:      targetVersion,
		InstallMode:     target.Mode,
		Target:          target.Path,
		AssetName:       target.AssetName,
		ServiceAction:   "none",
	}

	if cmp, ok := buildinfo.CompareSemver(m.Current.Version, targetVersion); ok {
		if opts.TargetVersion == "" && cmp >= 0 {
			res.AlreadyCurrent = true
			now := m.Now().UTC()
			_ = m.writeCache(cacheEntry{
				CheckedAt:     now,
				LastAttemptAt: now,
				LatestVersion: targetVersion,
				ReleaseURL:    rel.HTMLURL,
				PublishedAt:   rel.PublishedAt,
			})
			return res, nil
		}
		if opts.TargetVersion != "" {
			if cmp == 0 {
				res.AlreadyCurrent = true
				return res, nil
			}
			if cmp > 0 {
				return Result{}, fmt.Errorf("refusing to downgrade from %s to %s", m.Current.Version, targetVersion)
			}
		}
	}

	asset, ok := findAsset(rel.Assets, target.AssetName)
	if !ok {
		return Result{}, fmt.Errorf("release %s does not include asset %s", targetVersion, target.AssetName)
	}
	checksumAsset, ok := findAsset(rel.Assets, target.ChecksumName)
	if !ok {
		return Result{}, fmt.Errorf("release %s does not include checksum %s", targetVersion, target.ChecksumName)
	}
	if err := m.validateAssetURL(asset.DownloadURL, rel.TagName, asset.Name); err != nil {
		return Result{}, err
	}
	if err := m.validateAssetURL(checksumAsset.DownloadURL, rel.TagName, checksumAsset.Name); err != nil {
		return Result{}, err
	}

	// For standalone binary installs, check Node before downloading or stopping anything.
	if target.Mode == ModeBinary && m.CheckNode != nil {
		if err := m.CheckNode(ctx); err != nil {
			return Result{}, fmt.Errorf("preflight runtime check failed: %w", err)
		}
	}

	// Inspect service/backend ownership and active runs BEFORE downloading or swapping.
	var manageService, wasPaused, wasStandalone bool
	if m.ServiceState != nil {
		svcInfo, err := m.ServiceState(ctx)
		if err != nil {
			return Result{}, fmt.Errorf("read service status: %w", err)
		}
		if svcInfo.Claimed && !svcInfo.Installed {
			return Result{}, errors.New("a Hush user service is installed for a different executable; inspect 'hush service status' or run 'hush setup service' first")
		}
		if svcInfo.Installed {
			if opts.NoRestart && svcInfo.Status.State != "paused" {
				return Result{}, errors.New("--no-restart applies only to standalone backends; the Hush user service must pause during upgrade")
			}
			if svcInfo.Status.State == "paused" {
				wasPaused = true
				res.ServiceAction = "left-paused"
			} else {
				if svcInfo.Status.Sessions != nil && (svcInfo.Status.Sessions.Running > 0 || svcInfo.Status.Sessions.Partial) {
					return Result{}, fmt.Errorf("cannot upgrade while %d agent run(s) are active; let them finish and retry", max(1, svcInfo.Status.Sessions.Running))
				}
				manageService = true
			}
		} else if m.Standalone != nil {
			running, socket, err := m.Standalone(ctx)
			if err == nil && running {
				wasStandalone = true
				if !opts.NoRestart && m.StandaloneRuns != nil {
					if active, partial, err := m.StandaloneRuns(ctx, socket); err == nil && (active > 0 || partial) {
						return Result{}, fmt.Errorf("cannot restart local backend while %d agent run(s) are active; let them finish and retry, or pass --no-restart", max(1, active))
					}
				}
			}
		}
	}

	// Create download temp dir and same-filesystem staging dir before touching live files.
	downloadDir, err := os.MkdirTemp("", "hush-upgrade-dl-*")
	if err != nil {
		return Result{}, fmt.Errorf("create download temp directory: %w", err)
	}
	defer os.RemoveAll(downloadDir)

	parent := filepath.Dir(target.Path)
	stageDir, err := os.MkdirTemp(parent, ".hush-upgrade-*")
	if err != nil {
		return Result{}, fmt.Errorf("cannot write to %s (check permissions): %w", parent, err)
	}
	keepStage := false
	defer func() {
		if !keepStage {
			_ = os.RemoveAll(stageDir)
		}
	}()

	logf("Downloading %s (%s)…", target.AssetName, targetVersion)
	checksumBytes, err := m.downloadBytes(ctx, checksumAsset.DownloadURL, maxChecksumBytes)
	if err != nil {
		return Result{}, fmt.Errorf("download %s: %w", target.ChecksumName, err)
	}
	wantSHA, err := parseSHA256(string(checksumBytes), target.AssetName)
	if err != nil {
		return Result{}, fmt.Errorf("parse %s: %w", target.ChecksumName, err)
	}

	limit := int64(maxTarballBytes)
	if target.Mode == ModeApp {
		limit = maxDMGBytes
	}
	archivePath := filepath.Join(downloadDir, target.AssetName)
	gotSHA, gotSize, err := m.downloadFile(ctx, asset.DownloadURL, archivePath, limit)
	if err != nil {
		return Result{}, fmt.Errorf("download %s: %w", target.AssetName, err)
	}
	if asset.Size > 0 && gotSize != asset.Size {
		return Result{}, fmt.Errorf("size mismatch for %s: got %d bytes, expected %d", target.AssetName, gotSize, asset.Size)
	}
	if !strings.EqualFold(gotSHA, wantSHA) {
		return Result{}, fmt.Errorf("SHA-256 mismatch for %s: got %s, want %s", target.AssetName, gotSHA, wantSHA)
	}
	logf("Verified SHA-256.")

	var stagedTarget, stagedCLI string
	if target.Mode == ModeApp {
		stagedTarget = filepath.Join(stageDir, filepath.Base(target.Path))
		stagedCLI = filepath.Join(stagedTarget, "Contents", "MacOS", "hush")
		logf("Preparing %s…", filepath.Base(target.Path))
		if err := m.stageDMGApp(ctx, archivePath, downloadDir, stagedTarget); err != nil {
			return Result{}, err
		}
	} else {
		stagedTarget = filepath.Join(stageDir, "hush")
		stagedCLI = stagedTarget
		logf("Extracting hush…")
		if err := extractBinaryFromTarGz(archivePath, stagedTarget); err != nil {
			return Result{}, err
		}
	}

	// Verify the staged binary executes and matches expected version, release, OS and arch.
	if err := m.verifyStagedCLI(ctx, stagedCLI, targetVersion); err != nil {
		return Result{}, err
	}

	// Re-check active runs immediately before pausing (a run could have started during download).
	if manageService && m.ServiceState != nil {
		if svcInfo, err := m.ServiceState(ctx); err == nil && svcInfo.Status.Sessions != nil &&
			(svcInfo.Status.Sessions.Running > 0 || svcInfo.Status.Sessions.Partial) {
			return Result{}, fmt.Errorf("cannot upgrade while %d agent run(s) are active; let them finish and retry", max(1, svcInfo.Status.Sessions.Running))
		}
	}

	// Pause supervised service BEFORE swapping so launchd/systemd does not
	// respawn against a half-swapped bundle.
	if manageService {
		logf("Pausing Hush user service…")
		if err := m.ServicePause(ctx, io.Discard, progress); err != nil {
			return Result{}, fmt.Errorf("pause Hush user service (let active runs finish and retry): %w", err)
		}
	}

	// Once the service is paused, enter an un-cancellable commit window so a
	// terminal close or SIGINT cannot leave Hush paused or half-swapped.
	commitCtx, commitCancel := context.WithTimeout(context.WithoutCancel(ctx), commitOperationTimeout)
	defer commitCancel()

	relaunchApp := opts.RelaunchApp
	killedMenu := false
	reopenOnReturn := false
	defer func() {
		if target.Mode == ModeApp && reopenOnReturn && m.OpenApp != nil {
			_ = m.OpenApp(commitCtx, target.Path)
		}
	}()

	if target.Mode == ModeApp && m.TerminateApp != nil {
		hadRunning, termErr := m.TerminateApp(commitCtx, target.Path, opts.QuitPID)
		if termErr != nil {
			if manageService {
				_, _ = m.RunCLI(commitCtx, target.CLIPath, "service", "resume")
			}
			return Result{}, fmt.Errorf("quit running Hush menu app: %w", termErr)
		}
		if hadRunning {
			relaunchApp = true
			killedMenu = true
			reopenOnReturn = true
		}
		if opts.QuitPID > 0 {
			progress = io.Discard
		}
	}

	recordDeferredFailure := func(err error) error {
		if killedMenu || opts.RelaunchApp {
			m.writeDeferredResult(DeferredResult{
				OK:      false,
				Version: targetVersion,
				Message: err.Error(),
			})
		}
		return err
	}

	// Atomic swap with rollback. Never delete stageDir if restoring prevPath fails.
	logf("Installing %s…", targetVersion)
	prevPath := filepath.Join(stageDir, "previous")
	if _, err := os.Lstat(target.Path); err == nil {
		if err := os.Rename(target.Path, prevPath); err != nil {
			if manageService {
				_, _ = m.RunCLI(commitCtx, target.CLIPath, "service", "resume")
			}
			return Result{}, recordDeferredFailure(fmt.Errorf("move previous installation aside: %w", err))
		}
	}
	if err := os.Rename(stagedTarget, target.Path); err != nil {
		if restoreErr := os.Rename(prevPath, target.Path); restoreErr != nil {
			keepStage = true
			return Result{}, recordDeferredFailure(fmt.Errorf("install %s: %w (and restore failed; previous copy kept at %s: %v)", target.Path, err, prevPath, restoreErr))
		}
		if manageService {
			_, _ = m.RunCLI(commitCtx, target.CLIPath, "service", "resume")
		}
		return Result{}, recordDeferredFailure(fmt.Errorf("install %s: %w", target.Path, err))
	}

	rollback := func(cause error) (Result, error) {
		if manageService {
			// Stop the broken/hung new service before moving its files aside.
			_, _ = m.RunCLI(commitCtx, target.CLIPath, "service", "pause")
		}
		failedPath := filepath.Join(stageDir, "failed")
		_ = os.Rename(target.Path, failedPath)
		if err := os.Rename(prevPath, target.Path); err != nil {
			keepStage = true
			return Result{}, recordDeferredFailure(fmt.Errorf("%w (and rollback failed; previous copy kept at %s: %v)", cause, prevPath, err))
		}
		if manageService {
			_, _ = m.RunCLI(commitCtx, target.CLIPath, "service", "resume")
		}
		return Result{}, recordDeferredFailure(fmt.Errorf("%w (rolled back to %s)", cause, m.Current.Version))
	}

	if manageService {
		logf("Resuming Hush user service…")
		if _, err := m.RunCLI(commitCtx, target.CLIPath, "service", "resume"); err != nil {
			return rollback(fmt.Errorf("resume Hush user service after upgrade: %w", err))
		}
		if err := m.waitServiceRunning(commitCtx, target.CLIPath); err != nil {
			return rollback(fmt.Errorf("Hush user service did not become ready after upgrade: %w", err))
		}
		res.Restarted = true
		res.ServiceAction = "resumed"
	} else if wasStandalone && !opts.NoRestart {
		logf("Restarting local backend…")
		if _, err := m.RunCLI(commitCtx, target.CLIPath, "restart"); err != nil {
			res.Warning = fmt.Sprintf("installed %s, but could not restart the running backend (%v); run 'hush restart' when active runs finish", targetVersion, err)
		} else {
			res.Restarted = true
			res.ServiceAction = "restarted-standalone"
		}
	} else if wasPaused {
		res.ServiceAction = "left-paused"
	}

	now := m.Now().UTC()
	_ = m.writeCache(cacheEntry{
		CheckedAt:     now,
		LastAttemptAt: now,
		LatestVersion: targetVersion,
		ReleaseURL:    rel.HTMLURL,
		PublishedAt:   rel.PublishedAt,
	})

	if target.Mode == ModeApp && relaunchApp && m.OpenApp != nil {
		reopenOnReturn = false
		if err := m.OpenApp(commitCtx, target.Path); err == nil {
			res.RelaunchedApp = true
		}
	}

	return res, nil
}

func (m *Manager) verifyStagedCLI(ctx context.Context, stagedCLI, wantVersion string) error {
	out, err := m.RunCLI(ctx, stagedCLI, "version", "--json")
	if err != nil {
		return fmt.Errorf("staged binary failed self-check: %w", err)
	}
	var info buildinfo.Info
	if err := json.Unmarshal(out, &info); err != nil {
		return fmt.Errorf("staged binary returned invalid version JSON: %w", err)
	}
	if buildinfo.NormalizeVersion(info.Version) != wantVersion {
		return fmt.Errorf("staged binary reported version %q, expected %q", info.Version, wantVersion)
	}
	if !info.Release {
		return errors.New("staged binary is not a release build")
	}
	wantOS := m.Current.OS
	if wantOS == "" {
		wantOS = runtime.GOOS
	}
	wantArch := m.Current.Arch
	if wantArch == "" {
		wantArch = runtime.GOARCH
	}
	if info.OS != wantOS || info.Arch != wantArch {
		return fmt.Errorf("staged binary target is %s/%s, expected %s/%s", info.OS, info.Arch, wantOS, wantArch)
	}
	return nil
}

func (m *Manager) waitServiceRunning(ctx context.Context, cliPath string) error {
	deadline := time.Now().Add(serviceReadyTimeout)
	for {
		out, err := m.RunCLI(ctx, cliPath, "service", "status", "--json")
		if err == nil {
			var st struct {
				State string `json:"state"`
			}
			if json.Unmarshal(out, &st) == nil && st.State == "running" {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return errors.New("timed out waiting for service status=running")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (m *Manager) stageDMGApp(ctx context.Context, dmgPath, workDir, dstApp string) error {
	mountPoint := filepath.Join(workDir, "mount")
	if err := os.MkdirAll(mountPoint, 0o700); err != nil {
		return err
	}
	if err := m.MountDMG(ctx, dmgPath, mountPoint); err != nil {
		return fmt.Errorf("mount disk image: %w", err)
	}
	defer func() {
		detachCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = m.UnmountDMG(detachCtx, mountPoint)
	}()

	srcApp := filepath.Join(mountPoint, "Hush.app")
	st, err := os.Lstat(srcApp)
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return errors.New("disk image does not contain a Hush.app bundle directory")
	}
	if err := m.CopyApp(ctx, srcApp, dstApp); err != nil {
		return fmt.Errorf("copy Hush.app: %w", err)
	}
	if m.VerifyAppIdentity != nil {
		if err := m.VerifyAppIdentity(ctx, dstApp); err != nil {
			return fmt.Errorf("verify Hush.app identity: %w", err)
		}
	}
	if err := m.VerifyAppSign(ctx, dstApp); err != nil {
		return fmt.Errorf("verify Hush.app signature: %w", err)
	}
	return nil
}

func findAsset(assets []ReleaseAsset, name string) (ReleaseAsset, bool) {
	for _, a := range assets {
		if a.Name == name {
			return a, true
		}
	}
	return ReleaseAsset{}, false
}

func (m *Manager) downloadBytes(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error) {
	if err := m.validateDownloadURL(rawURL); err != nil {
		return nil, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "hush/"+m.Current.Version)
	resp, err := m.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("response exceeded %d bytes", maxBytes)
	}
	return data, nil
}

func (m *Manager) downloadFile(ctx context.Context, rawURL, dst string, maxBytes int64) (string, int64, error) {
	if err := m.validateDownloadURL(rawURL); err != nil {
		return "", 0, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("User-Agent", "hush/"+m.Current.Version)
	resp, err := m.httpClient().Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", 0, err
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, maxBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		return "", 0, copyErr
	}
	if closeErr != nil {
		return "", 0, closeErr
	}
	if n > maxBytes {
		return "", 0, fmt.Errorf("download exceeded %d bytes", maxBytes)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// parseSHA256 parses a standard sha256sum / shasum -a 256 sidecar file.
func parseSHA256(content, expectedFile string) (string, error) {
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		digest := strings.ToLower(fields[0])
		if len(digest) != 64 {
			return "", fmt.Errorf("invalid SHA-256 digest length %d", len(digest))
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return "", fmt.Errorf("invalid SHA-256 hex digest: %w", err)
		}
		if len(fields) >= 2 {
			name := strings.TrimPrefix(fields[1], "*")
			name = filepath.Base(name)
			if expectedFile != "" && name != expectedFile {
				return "", fmt.Errorf("checksum file names %q, expected %q", name, expectedFile)
			}
		}
		return digest, nil
	}
	return "", errors.New("checksum file is empty")
}

func extractBinaryFromTarGz(archivePath, dstPath string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("open gzip archive: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar archive: %w", err)
		}
		name := filepath.Clean(hdr.Name)
		if name != "hush" {
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			return fmt.Errorf("archive entry %q is not a regular file", hdr.Name)
		}
		if hdr.Size <= 0 || hdr.Size > maxTarballBytes {
			return fmt.Errorf("archive entry %q has invalid size %d", hdr.Name, hdr.Size)
		}
		out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			return err
		}
		n, copyErr := io.Copy(out, io.LimitReader(tr, maxTarballBytes+1))
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if n > maxTarballBytes {
			return errors.New("extracted binary exceeded size limit")
		}
		return nil
	}
	return errors.New("release archive does not contain a 'hush' executable")
}

func defaultMountDMG(ctx context.Context, dmgPath, mountPoint string) error {
	tctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(tctx, "/usr/bin/hdiutil", "attach", "-readonly", "-nobrowse", "-noautoopen", "-quiet", "-mountpoint", mountPoint, dmgPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func defaultUnmountDMG(ctx context.Context, mountPoint string) error {
	cmd := exec.CommandContext(ctx, "/usr/bin/hdiutil", "detach", "-quiet", mountPoint)
	if err := cmd.Run(); err != nil {
		_ = exec.CommandContext(ctx, "/usr/bin/hdiutil", "detach", "-force", "-quiet", mountPoint).Run()
		return err
	}
	return nil
}

func defaultCopyApp(ctx context.Context, srcApp, dstApp string) error {
	tctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(tctx, "/usr/bin/ditto", srcApp, dstApp)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func defaultVerifyAppIdentity(ctx context.Context, appPath string) error {
	plist := filepath.Join(appPath, "Contents", "Info.plist")
	out, err := exec.CommandContext(ctx, "/usr/bin/plutil", "-extract", "CFBundleIdentifier", "raw", plist).CombinedOutput()
	if err != nil {
		return fmt.Errorf("read Info.plist: %w: %s", err, strings.TrimSpace(string(out)))
	}
	got := strings.TrimSpace(string(out))
	if got != BundleID {
		return fmt.Errorf("unexpected bundle identifier %q (expected %q)", got, BundleID)
	}
	return nil
}

func defaultVerifyAppSign(ctx context.Context, appPath string) error {
	cmd := exec.CommandContext(ctx, "/usr/bin/codesign", "--verify", "--deep", "--strict", appPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// defaultTerminateApp stops any HushMenu process running from appPath (and
// extraPID only after confirming it runs menuExe) so the bundle can be swapped.
func defaultTerminateApp(ctx context.Context, appPath string, extraPID int) (bool, error) {
	if runtime.GOOS != "darwin" {
		return false, nil
	}
	menuExe := filepath.Join(appPath, "Contents", "MacOS", "HushMenu")
	pids := map[int]struct{}{}
	if extraPID > 1 && extraPID != os.Getpid() {
		if out, err := exec.CommandContext(ctx, "/bin/ps", "-o", "command=", "-p", strconv.Itoa(extraPID)).Output(); err == nil {
			cmdline := strings.TrimSpace(string(out))
			if cmdline == menuExe || strings.HasPrefix(cmdline, menuExe+" ") {
				pids[extraPID] = struct{}{}
			}
		}
	}
	if out, err := exec.CommandContext(ctx, "/usr/bin/pgrep", "-f", "^"+regexp.QuoteMeta(menuExe)+"($| )").Output(); err == nil {
		for _, field := range strings.Fields(string(out)) {
			if pid, err := strconv.Atoi(field); err == nil && pid > 1 && pid != os.Getpid() {
				pids[pid] = struct{}{}
			}
		}
	}
	if len(pids) == 0 {
		return false, nil
	}
	for pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(pids) > 0 && time.Now().Before(deadline) {
		for pid := range pids {
			if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
				delete(pids, pid)
			}
		}
		if len(pids) == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(pids) > 0 {
		return true, errors.New("Hush menu app did not exit in time; quit it from the menu bar and retry")
	}
	return true, nil
}

func defaultOpenApp(ctx context.Context, appPath string) error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	return exec.CommandContext(ctx, "/usr/bin/open", "-a", appPath).Run()
}
