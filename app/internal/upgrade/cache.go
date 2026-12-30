package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/javiermolinar/hush/app/internal/buildinfo"
)

const (
	cacheFileName  = "update-check-v1.json"
	resultFileName = "upgrade-result-v1.json"
	lockFileName   = "upgrade-v1.lock"
	maxCacheBytes  = 64 << 10
)

type cacheEntry struct {
	CheckedAt     time.Time `json:"checkedAt,omitempty"`
	LastAttemptAt time.Time `json:"lastAttemptAt,omitempty"`
	LatestVersion string    `json:"latestVersion,omitempty"`
	ReleaseURL    string    `json:"releaseUrl,omitempty"`
	PublishedAt   string    `json:"publishedAt,omitempty"`
}

// DeferredResult is written when an upgrade initiated by HushMenu completes or
// fails after HushMenu exited, so the reopened HushMenu can notify the user.
type DeferredResult struct {
	OK      bool   `json:"ok"`
	Version string `json:"version,omitempty"`
	Message string `json:"message,omitempty"`
}

func ensurePrivateDir(path string) error {
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	owner, ok := st.Sys().(*syscall.Stat_t)
	if !st.IsDir() || st.Mode().Perm()&0o077 != 0 || !ok || int(owner.Uid) != os.Getuid() {
		return fmt.Errorf("unsafe Hush state directory: %s", path)
	}
	return nil
}

func (m *Manager) stateDir() (string, error) {
	home, err := m.HomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", errors.New("HOME must be an absolute directory")
	}
	hushDir := filepath.Join(home, ".hush")
	if err := ensurePrivateDir(hushDir); err != nil {
		return "", err
	}
	state := filepath.Join(hushDir, "state")
	if err := ensurePrivateDir(state); err != nil {
		return "", err
	}
	return state, nil
}

func (m *Manager) cachePath() (string, error) {
	home, err := m.HomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", errors.New("HOME must be an absolute directory")
	}
	return filepath.Join(home, ".hush", "state", cacheFileName), nil
}

func (m *Manager) readCache() (cacheEntry, bool) {
	path, err := m.cachePath()
	if err != nil {
		return cacheEntry{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return cacheEntry{}, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxCacheBytes+1))
	if err != nil || len(data) > maxCacheBytes {
		return cacheEntry{}, false
	}
	var entry cacheEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return cacheEntry{}, false
	}
	if entry.LatestVersion != "" {
		if _, ok := buildinfo.ParseSemver(entry.LatestVersion); !ok {
			entry.LatestVersion = ""
		} else {
			entry.LatestVersion = buildinfo.NormalizeVersion(entry.LatestVersion)
		}
	}
	entry.ReleaseURL = sanitizeReleaseURL(entry.ReleaseURL)
	if entry.LatestVersion == "" && entry.LastAttemptAt.IsZero() {
		return cacheEntry{}, false
	}
	return entry, true
}

func (m *Manager) writeCache(entry cacheEntry) error {
	dir, err := m.stateDir()
	if err != nil {
		return err
	}
	entry.ReleaseURL = sanitizeReleaseURL(entry.ReleaseURL)
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeAtomicPrivateFile(filepath.Join(dir, cacheFileName), data)
}

func (m *Manager) writeDeferredResult(res DeferredResult) {
	dir, err := m.stateDir()
	if err != nil {
		return
	}
	data, err := json.Marshal(res)
	if err != nil {
		return
	}
	data = append(data, '\n')
	_ = writeAtomicPrivateFile(filepath.Join(dir, resultFileName), data)
}

func writeAtomicPrivateFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// AutoCheckDisabled reports whether passive background update checks are
// disabled via environment or build configuration.
func AutoCheckDisabled() bool {
	if !buildinfo.IsRelease() {
		return true
	}
	if _, ok := buildinfo.ParseSemver(buildinfo.Current().Version); !ok {
		return true
	}
	if v := strings.TrimSpace(os.Getenv("HUSH_NO_UPDATE_CHECK")); v != "" && v != "0" && !strings.EqualFold(v, "false") {
		return true
	}
	if v := strings.TrimSpace(os.Getenv("CI")); v != "" && v != "0" && !strings.EqualFold(v, "false") {
		return true
	}
	return false
}

// CachedNotice reads the local update cache without blocking on network I/O.
// It returns a concise TUI notice when a newer stable version is cached, and
// whether the cache is missing or stale.
func CachedNotice() (notice string, stale bool) {
	if AutoCheckDisabled() {
		return "", false
	}
	return DefaultManager().cachedNotice()
}

func (m *Manager) cachedNotice() (string, bool) {
	entry, ok := m.readCache()
	if !ok {
		return "", true
	}
	now := m.Now()
	stale := entry.CheckedAt.IsZero() || now.Before(entry.CheckedAt) || now.Sub(entry.CheckedAt) >= CacheTTL
	if stale && !entry.LastAttemptAt.IsZero() && !now.Before(entry.LastAttemptAt) && now.Sub(entry.LastAttemptAt) < FailureBackoff {
		stale = false
	}
	if entry.LatestVersion != "" && isNewer(m.Current.Version, entry.LatestVersion) {
		target := m.DetectTarget()
		if target.CanUpgrade {
			return fmt.Sprintf("%s available · run 'hush upgrade'", entry.LatestVersion), stale
		}
		return fmt.Sprintf("%s available · see GitHub Releases", entry.LatestVersion), stale
	}
	return "", stale
}

// RefreshCacheBackground updates the local cache in a detached goroutine with a
// tight timeout. Errors are silently ignored so startup is never disrupted.
func RefreshCacheBackground(ctx context.Context) {
	if AutoCheckDisabled() {
		return
	}
	m := DefaultManager()
	m.Client = &http.Client{
		Timeout:   5 * time.Second,
		Transport: m.newHTTPClient().Transport,
	}
	go func() {
		checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_, _ = m.Check(checkCtx)
	}()
}
