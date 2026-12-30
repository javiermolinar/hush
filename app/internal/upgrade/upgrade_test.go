package upgrade

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/javiermolinar/hush/app/internal/backendstart"
	"github.com/javiermolinar/hush/app/internal/buildinfo"
	"github.com/javiermolinar/hush/sdk"
)

func makeTarGz(t *testing.T, name string, content []byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{
		Name: name,
		Mode: 0o755,
		Size: int64(len(content)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:])
}

func TestParseSHA256(t *testing.T) {
	digest := strings.Repeat("a", 64)
	got, err := parseSHA256(digest+"  hush-linux-amd64.tar.gz\n", "hush-linux-amd64.tar.gz")
	if err != nil || got != digest {
		t.Fatalf("parseSHA256 standard = (%q, %v), want %q", got, err, digest)
	}
	got, err = parseSHA256(strings.ToUpper(digest)+" *Hush-darwin-arm64.dmg\n", "Hush-darwin-arm64.dmg")
	if err != nil || got != digest {
		t.Fatalf("parseSHA256 binary mode = (%q, %v), want %q", got, err, digest)
	}
	if _, err := parseSHA256(digest+"  other.tar.gz\n", "hush-linux-amd64.tar.gz"); err == nil {
		t.Fatal("expected mismatch error for different filename")
	}
	if _, err := parseSHA256("not-a-hash  hush-linux-amd64.tar.gz\n", "hush-linux-amd64.tar.gz"); err == nil {
		t.Fatal("expected error for invalid digest")
	}
}

func TestDetectTarget(t *testing.T) {
	home := t.TempDir()
	base := func(info buildinfo.Info, exe string) *Manager {
		return &Manager{
			Current:    info,
			Executable: func() (string, error) { return exe, nil },
			HomeDir:    func() (string, error) { return home, nil },
		}
	}

	// Dev build is blocked.
	m := base(buildinfo.Info{Version: "dev", Release: false, OS: "linux", Arch: "amd64"}, "/usr/local/bin/hush")
	if ti := m.DetectTarget(); ti.CanUpgrade || !strings.Contains(ti.Reason, "development build") {
		t.Fatalf("dev target = %+v, want CanUpgrade=false", ti)
	}

	// Unstamped release build is blocked unless --to is provided.
	m = base(buildinfo.Info{Version: "dev", Release: true, OS: "linux", Arch: "amd64"}, "/usr/local/bin/hush")
	if ti := m.DetectTarget(); ti.CanUpgrade || !strings.Contains(ti.Reason, "no stamped version") {
		t.Fatalf("unstamped release target = %+v, want CanUpgrade=false", ti)
	}

	// Release standalone binary on linux/arm64.
	m = base(buildinfo.Info{Version: "v0.1.0", Release: true, OS: "linux", Arch: "arm64"}, "/home/u/.local/bin/hush")
	ti := m.DetectTarget()
	if !ti.CanUpgrade || ti.Mode != ModeBinary || ti.AssetName != "hush-linux-arm64.tar.gz" {
		t.Fatalf("linux binary target = %+v", ti)
	}

	// Release macOS app in ~/Applications.
	appBin := filepath.Join(home, "Applications", "Hush.app", "Contents", "MacOS", "hush")
	m = base(buildinfo.Info{Version: "v0.1.0", Release: true, OS: "darwin", Arch: "arm64"}, appBin)
	ti = m.DetectTarget()
	if !ti.CanUpgrade || ti.Mode != ModeApp || ti.AssetName != "Hush-darwin-arm64.dmg" {
		t.Fatalf("macOS app target = %+v", ti)
	}

	// AppTranslocation is refused.
	translocated := "/private/var/folders/xx/AppTranslocation/ABC/d/Hush.app/Contents/MacOS/hush"
	m = base(buildinfo.Info{Version: "v0.1.0", Release: true, OS: "darwin", Arch: "arm64"}, translocated)
	ti = m.DetectTarget()
	if ti.CanUpgrade || !strings.Contains(ti.Reason, "App Translocation") {
		t.Fatalf("translocated target = %+v", ti)
	}
}

func TestCacheNoticeAndBackoff(t *testing.T) {
	home := t.TempDir()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	m := &Manager{
		Current:    buildinfo.Info{Version: "v0.1.0", Release: true, OS: "linux", Arch: "amd64"},
		Executable: func() (string, error) { return "/usr/local/bin/hush", nil },
		HomeDir:    func() (string, error) { return home, nil },
		Now:        func() time.Time { return now },
	}
	if notice, stale := m.cachedNotice(); notice != "" || !stale {
		t.Fatalf("empty cache = (%q, %v), want ('', true)", notice, stale)
	}
	if err := m.writeCache(cacheEntry{
		CheckedAt:     now.Add(-2 * time.Hour),
		LastAttemptAt: now.Add(-2 * time.Hour),
		LatestVersion: "v0.2.0",
		ReleaseURL:    "https://github.com/javiermolinar/hush/releases/tag/v0.2.0",
	}); err != nil {
		t.Fatal(err)
	}
	notice, stale := m.cachedNotice()
	if notice != "v0.2.0 available · run 'hush upgrade'" || stale {
		t.Fatalf("fresh cache = (%q, %v), want notice and stale=false", notice, stale)
	}

	// Stale after 24h.
	m.Now = func() time.Time { return now.Add(25 * time.Hour) }
	notice, stale = m.cachedNotice()
	if notice == "" || !stale {
		t.Fatalf("stale cache = (%q, %v), want notice and stale=true", notice, stale)
	}

	// Failed attempt backs off passive refresh for 1h.
	if err := m.writeCache(cacheEntry{
		CheckedAt:     now.Add(-2 * time.Hour),
		LastAttemptAt: now.Add(25*time.Hour - 10*time.Minute),
		LatestVersion: "v0.2.0",
	}); err != nil {
		t.Fatal(err)
	}
	if _, stale := m.cachedNotice(); stale {
		t.Fatalf("expected failure backoff to suppress immediate passive retry")
	}

	// Untrusted release URL is stripped on write/read.
	if got := sanitizeReleaseURL("file:///etc/passwd"); got != "" {
		t.Fatalf("sanitizeReleaseURL(file://) = %q, want empty", got)
	}
	if got := sanitizeReleaseURL("https://evil.example/hush"); got != "" {
		t.Fatalf("sanitizeReleaseURL(evil) = %q, want empty", got)
	}

	// Already on v0.2.0 -> no notice.
	m.Current.Version = "v0.2.0"
	notice, _ = m.cachedNotice()
	if notice != "" {
		t.Fatalf("current version notice = %q, want empty", notice)
	}
}

func TestBinaryUpgradeSupervisedGuardsAndRollback(t *testing.T) {
	t.Setenv("HUSH_SOCKET", "")
	home := t.TempDir()
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(binDir, "hush")
	oldContent := []byte("#!/bin/sh\necho old-v0.1.0\n")
	newContent := []byte("#!/bin/sh\necho new-v0.2.0\n")
	if err := os.WriteFile(binPath, oldContent, 0o755); err != nil {
		t.Fatal(err)
	}

	tarBytes, tarSHA := makeTarGz(t, "hush", newContent)
	assetName := "hush-linux-amd64.tar.gz"

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/javiermolinar/hush/releases/latest", "/repos/javiermolinar/hush/releases/tags/v0.2.0":
			_ = json.NewEncoder(w).Encode(Release{
				TagName:     "v0.2.0",
				HTMLURL:     "https://github.com/javiermolinar/hush/releases/tag/v0.2.0",
				PublishedAt: "2026-12-27T00:00:00Z",
				Assets: []ReleaseAsset{
					{Name: assetName, DownloadURL: srv.URL + "/dl/" + assetName, Size: int64(len(tarBytes))},
					{Name: assetName + ".sha256", DownloadURL: srv.URL + "/dl/" + assetName + ".sha256"},
				},
			})
		case "/repos/javiermolinar/hush/releases/tags/v0.0.9":
			_ = json.NewEncoder(w).Encode(Release{TagName: "v0.0.9"})
		case "/dl/" + assetName:
			_, _ = w.Write(tarBytes)
		case "/dl/" + assetName + ".sha256":
			fmt.Fprintf(w, "%s  %s\n", tarSHA, assetName)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var events []string
	makeManager := func(svc backendstart.ServiceInfo, resumeErr error, stagedJSON string) *Manager {
		events = nil
		if stagedJSON == "" {
			stagedJSON = `{"version":"v0.2.0","release":true,"os":"linux","arch":"amd64"}`
		}
		return &Manager{
			Client:       srv.Client(),
			APIBase:      srv.URL,
			Repo:         DefaultRepo,
			Current:      buildinfo.Info{Version: "v0.1.0", Release: true, OS: "linux", Arch: "amd64"},
			Executable:   func() (string, error) { return binPath, nil },
			HomeDir:      func() (string, error) { return home, nil },
			Now:          time.Now,
			CheckNode:    func(context.Context) error { return nil },
			ServiceState: func(context.Context) (backendstart.ServiceInfo, error) { return svc, nil },
			ServicePause: func(context.Context, io.Writer, io.Writer) error {
				events = append(events, "pause")
				return nil
			},
			Standalone: func(context.Context) (bool, string, error) { return false, "", nil },
			RunCLI: func(_ context.Context, cliPath string, args ...string) ([]byte, error) {
				cmd := strings.Join(args, " ")
				events = append(events, cmd)
				switch cmd {
				case "version --json":
					return []byte(stagedJSON), nil
				case "service pause":
					return []byte("paused\n"), nil
				case "service resume":
					data, _ := os.ReadFile(cliPath)
					if resumeErr != nil && bytes.Equal(data, newContent) {
						return nil, resumeErr
					}
					return []byte("resumed\n"), nil
				case "service status --json":
					return []byte(`{"state":"running"}`), nil
				default:
					return nil, fmt.Errorf("unexpected cli call: %s", cmd)
				}
			},
		}
	}

	runningSvc := backendstart.ServiceInfo{
		Claimed:   true,
		Installed: true,
		Status:    backendstart.ServiceStatus{State: "running", Sessions: &sdk.IntroSessions{Running: 0}},
	}

	// 1. Refuse downgrade via --to.
	m := makeManager(runningSvc, nil, "")
	if _, err := m.Upgrade(context.Background(), Options{TargetVersion: "v0.0.9"}, io.Discard); err == nil || !strings.Contains(err.Error(), "downgrade") {
		t.Fatalf("downgrade err = %v, want downgrade refusal", err)
	}

	// 2. Refuse when service is claimed by another executable (Claimed && !Installed).
	foreignSvc := backendstart.ServiceInfo{Claimed: true, Installed: false}
	m = makeManager(foreignSvc, nil, "")
	if _, err := m.Upgrade(context.Background(), Options{}, io.Discard); err == nil || !strings.Contains(err.Error(), "different executable") {
		t.Fatalf("foreign service err = %v, want different executable refusal", err)
	}

	// 3. Refuse when active agent runs are in progress.
	busySvc := backendstart.ServiceInfo{
		Claimed:   true,
		Installed: true,
		Status:    backendstart.ServiceStatus{State: "running", Sessions: &sdk.IntroSessions{Running: 2}},
	}
	m = makeManager(busySvc, nil, "")
	if _, err := m.Upgrade(context.Background(), Options{}, io.Discard); err == nil || !strings.Contains(err.Error(), "active") {
		t.Fatalf("active runs err = %v, want active runs refusal", err)
	}
	if len(events) != 0 {
		t.Fatalf("expected no pause/cli calls when runs are active, got %v", events)
	}

	// 4. Reject staged binary reporting wrong version or arch.
	m = makeManager(runningSvc, nil, `{"version":"v0.2.0","release":true,"os":"linux","arch":"arm64"}`)
	if _, err := m.Upgrade(context.Background(), Options{}, io.Discard); err == nil || !strings.Contains(err.Error(), "target is linux/arm64") {
		t.Fatalf("wrong arch err = %v, want target mismatch", err)
	}

	// 5. Rollback pauses broken new service, restores old binary, and resumes old service.
	m = makeManager(runningSvc, errors.New("crash on boot"), "")
	if _, err := m.Upgrade(context.Background(), Options{}, io.Discard); err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("resume failure err = %v, want rollback error", err)
	}
	got, _ := os.ReadFile(binPath)
	if !bytes.Equal(got, oldContent) {
		t.Fatalf("binary was not rolled back after resume failure")
	}
	wantRollback := []string{"version --json", "pause", "service resume", "service pause", "service resume"}
	if strings.Join(events, "|") != strings.Join(wantRollback, "|") {
		t.Fatalf("rollback events = %v, want %v", events, wantRollback)
	}

	// 6. Context cancellation after pause still completes commit and resume cleanly.
	ctx, cancel := context.WithCancel(context.Background())
	m = makeManager(runningSvc, nil, "")
	origPause := m.ServicePause
	m.ServicePause = func(c context.Context, out, errW io.Writer) error {
		err := origPause(c, out, errW)
		cancel() // simulate Ctrl-C / SIGHUP right after pause
		return err
	}
	res, err := m.Upgrade(ctx, Options{}, io.Discard)
	if err != nil {
		t.Fatalf("post-pause cancel Upgrade error: %v", err)
	}
	if res.PreviousVersion != "v0.1.0" || res.NewVersion != "v0.2.0" || !res.Restarted || res.ServiceAction != "resumed" {
		t.Fatalf("unexpected result: %+v", res)
	}
	got, _ = os.ReadFile(binPath)
	if !bytes.Equal(got, newContent) {
		t.Fatalf("binary content = %q, want %q", got, newContent)
	}
}

func TestRedirectToUntrustedHostRejected(t *testing.T) {
	t.Setenv("HUSH_SOCKET", "")
	home := t.TempDir()
	binPath := filepath.Join(home, "hush")
	if err := os.WriteFile(binPath, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	assetName := "hush-linux-amd64.tar.gz"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/javiermolinar/hush/releases/latest":
			_ = json.NewEncoder(w).Encode(Release{
				TagName: "v0.2.0",
				Assets: []ReleaseAsset{
					{Name: assetName, DownloadURL: srv.URL + "/dl/" + assetName},
					{Name: assetName + ".sha256", DownloadURL: srv.URL + "/dl/" + assetName + ".sha256"},
				},
			})
		case "/dl/" + assetName + ".sha256":
			http.Redirect(w, r, "https://evil.example/payload.sha256", http.StatusFound)
		}
	}))
	defer srv.Close()

	m := &Manager{
		Client:     srv.Client(),
		APIBase:    srv.URL,
		Repo:       DefaultRepo,
		Current:    buildinfo.Info{Version: "v0.1.0", Release: true, OS: "linux", Arch: "amd64"},
		Executable: func() (string, error) { return binPath, nil },
		HomeDir:    func() (string, error) { return home, nil },
		Now:        time.Now,
		CheckNode:  func(context.Context) error { return nil },
	}
	if _, err := m.Upgrade(context.Background(), Options{}, io.Discard); err == nil || !strings.Contains(err.Error(), "untrusted host") {
		t.Fatalf("redirect err = %v, want untrusted host refusal", err)
	}
}

func TestBinaryUpgradeChecksumMismatch(t *testing.T) {
	t.Setenv("HUSH_SOCKET", "")
	home := t.TempDir()
	binPath := filepath.Join(home, "hush")
	if err := os.WriteFile(binPath, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	tarBytes, _ := makeTarGz(t, "hush", []byte("new"))
	assetName := "hush-linux-amd64.tar.gz"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/javiermolinar/hush/releases/latest":
			_ = json.NewEncoder(w).Encode(Release{
				TagName: "v0.2.0",
				Assets: []ReleaseAsset{
					{Name: assetName, DownloadURL: srv.URL + "/dl/" + assetName},
					{Name: assetName + ".sha256", DownloadURL: srv.URL + "/dl/" + assetName + ".sha256"},
				},
			})
		case "/dl/" + assetName:
			_, _ = w.Write(tarBytes)
		case "/dl/" + assetName + ".sha256":
			fmt.Fprintf(w, "%s  %s\n", strings.Repeat("0", 64), assetName)
		}
	}))
	defer srv.Close()

	m := &Manager{
		Client:     srv.Client(),
		APIBase:    srv.URL,
		Repo:       DefaultRepo,
		Current:    buildinfo.Info{Version: "v0.1.0", Release: true, OS: "linux", Arch: "amd64"},
		Executable: func() (string, error) { return binPath, nil },
		HomeDir:    func() (string, error) { return home, nil },
		Now:        time.Now,
		CheckNode:  func(context.Context) error { return nil },
	}
	if _, err := m.Upgrade(context.Background(), Options{}, io.Discard); err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("err = %v, want SHA-256 mismatch", err)
	}
}

func TestAppUpgradeDMGFlowAndDeferredFailure(t *testing.T) {
	t.Setenv("HUSH_SOCKET", "")
	home := t.TempDir()
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	appsDir := filepath.Join(home, "Applications")
	oldApp := filepath.Join(appsDir, "Hush.app")
	if err := os.MkdirAll(filepath.Join(oldApp, "Contents", "MacOS"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldApp, "Contents", "MacOS", "hush"), []byte("old-app"), 0o755); err != nil {
		t.Fatal(err)
	}

	dmgPayload := []byte("fake-dmg-bytes")
	sum := sha256.Sum256(dmgPayload)
	dmgSHA := hex.EncodeToString(sum[:])
	assetName := "Hush-darwin-arm64.dmg"

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/javiermolinar/hush/releases/latest":
			_ = json.NewEncoder(w).Encode(Release{
				TagName: "v0.3.0",
				Assets: []ReleaseAsset{
					{Name: assetName, DownloadURL: srv.URL + "/dl/" + assetName, Size: int64(len(dmgPayload))},
					{Name: assetName + ".sha256", DownloadURL: srv.URL + "/dl/" + assetName + ".sha256"},
				},
			})
		case "/dl/" + assetName:
			_, _ = w.Write(dmgPayload)
		case "/dl/" + assetName + ".sha256":
			fmt.Fprintf(w, "%s  %s\n", dmgSHA, assetName)
		}
	}))
	defer srv.Close()

	// Part 1: Failed resume after HushMenu kill rolls back, writes deferred result, and reopens app.
	var reopenedOnFailure bool
	mFail := &Manager{
		Client:     srv.Client(),
		APIBase:    srv.URL,
		Repo:       DefaultRepo,
		Current:    buildinfo.Info{Version: "v0.2.0", Release: true, OS: "darwin", Arch: "arm64"},
		Executable: func() (string, error) { return filepath.Join(oldApp, "Contents", "MacOS", "hush"), nil },
		HomeDir:    func() (string, error) { return home, nil },
		Now:        time.Now,
		ServiceState: func(context.Context) (backendstart.ServiceInfo, error) {
			return backendstart.ServiceInfo{
				Claimed:   true,
				Installed: true,
				Status:    backendstart.ServiceStatus{State: "running"},
			}, nil
		},
		ServicePause: func(context.Context, io.Writer, io.Writer) error { return nil },
		MountDMG: func(_ context.Context, _ string, mountPoint string) error {
			return os.MkdirAll(filepath.Join(mountPoint, "Hush.app", "Contents", "MacOS"), 0o755)
		},
		UnmountDMG: func(context.Context, string) error { return nil },
		CopyApp: func(_ context.Context, _ string, dstApp string) error {
			if err := os.MkdirAll(filepath.Join(dstApp, "Contents", "MacOS"), 0o755); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(dstApp, "Contents", "MacOS", "hush"), []byte("broken-v0.3.0"), 0o755)
		},
		VerifyAppIdentity: func(context.Context, string) error { return nil },
		VerifyAppSign:     func(context.Context, string) error { return nil },
		TerminateApp:      func(context.Context, string, int) (bool, error) { return true, nil },
		OpenApp: func(_ context.Context, appPath string) error {
			if appPath == oldApp {
				reopenedOnFailure = true
			}
			return nil
		},
		RunCLI: func(_ context.Context, cliPath string, args ...string) ([]byte, error) {
			switch strings.Join(args, " ") {
			case "version --json":
				return []byte(`{"version":"v0.3.0","release":true,"os":"darwin","arch":"arm64"}`), nil
			case "service pause":
				return []byte("paused\n"), nil
			case "service resume":
				data, _ := os.ReadFile(cliPath)
				if string(data) == "broken-v0.3.0" {
					return nil, errors.New("broken startup")
				}
				return []byte("resumed\n"), nil
			default:
				return nil, fmt.Errorf("unexpected args: %v", args)
			}
		},
	}
	if _, err := mFail.Upgrade(context.Background(), Options{RelaunchApp: true}, io.Discard); err == nil {
		t.Fatal("expected rollback error on broken app")
	}
	if !reopenedOnFailure {
		t.Fatal("expected Hush.app to be reopened even when rollback occurred")
	}
	resultRaw, err := os.ReadFile(filepath.Join(home, ".hush", "state", resultFileName))
	if err != nil {
		t.Fatalf("expected deferred result file after post-kill failure: %v", err)
	}
	var def DeferredResult
	if err := json.Unmarshal(resultRaw, &def); err != nil || def.OK || !strings.Contains(def.Message, "rolled back") {
		t.Fatalf("unexpected deferred result: %+v (%v)", def, err)
	}

	// Part 2: Happy path with supervised service.
	var unmounted, opened, terminated bool
	m := &Manager{
		Client:     srv.Client(),
		APIBase:    srv.URL,
		Repo:       DefaultRepo,
		Current:    buildinfo.Info{Version: "v0.2.0", Release: true, OS: "darwin", Arch: "arm64"},
		Executable: func() (string, error) { return filepath.Join(oldApp, "Contents", "MacOS", "hush"), nil },
		HomeDir:    func() (string, error) { return home, nil },
		Now:        time.Now,
		ServiceState: func(context.Context) (backendstart.ServiceInfo, error) {
			return backendstart.ServiceInfo{
				Claimed:   true,
				Installed: true,
				Status:    backendstart.ServiceStatus{State: "running"},
			}, nil
		},
		ServicePause: func(context.Context, io.Writer, io.Writer) error { return nil },
		MountDMG: func(_ context.Context, _ string, mountPoint string) error {
			return os.MkdirAll(filepath.Join(mountPoint, "Hush.app", "Contents", "MacOS"), 0o755)
		},
		UnmountDMG: func(_ context.Context, _ string) error {
			unmounted = true
			return nil
		},
		CopyApp: func(_ context.Context, _ string, dstApp string) error {
			if err := os.MkdirAll(filepath.Join(dstApp, "Contents", "MacOS"), 0o755); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(dstApp, "Contents", "MacOS", "hush"), []byte("new-app-v0.3.0"), 0o755)
		},
		VerifyAppIdentity: func(context.Context, string) error { return nil },
		VerifyAppSign:     func(context.Context, string) error { return nil },
		TerminateApp: func(_ context.Context, _ string, _ int) (bool, error) {
			terminated = true
			return true, nil
		},
		OpenApp: func(_ context.Context, appPath string) error {
			if appPath != oldApp {
				return fmt.Errorf("unexpected appPath %s", appPath)
			}
			opened = true
			return nil
		},
		RunCLI: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			switch strings.Join(args, " ") {
			case "version --json":
				return []byte(`{"version":"v0.3.0","release":true,"os":"darwin","arch":"arm64"}`), nil
			case "service resume":
				return []byte("resumed\n"), nil
			case "service status --json":
				return []byte(`{"state":"running"}`), nil
			default:
				return nil, fmt.Errorf("unexpected args: %v", args)
			}
		},
	}

	res, err := m.Upgrade(context.Background(), Options{}, io.Discard)
	if err != nil {
		t.Fatalf("app Upgrade error: %v", err)
	}
	if !unmounted || !terminated || !opened || !res.RelaunchedApp || res.ServiceAction != "resumed" {
		t.Fatalf("app upgrade state: unmounted=%v terminated=%v opened=%v res=%+v", unmounted, terminated, opened, res)
	}
	got, err := os.ReadFile(filepath.Join(oldApp, "Contents", "MacOS", "hush"))
	if err != nil || string(got) != "new-app-v0.3.0" {
		t.Fatalf("new app cli = (%q, %v), want new-app-v0.3.0", got, err)
	}
}
