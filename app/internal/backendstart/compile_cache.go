package backendstart

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Keep disposable artifacts beside, not inside, the store. In particular a
// cache must not change the fresh-directory or format-1 cutover fences.
func compileCache(agent string) string {
	if os.Getenv("NODE_DISABLE_COMPILE_CACHE") == "1" || !makePrivateCacheDir(agent) {
		return ""
	}
	path := filepath.Join(agent, "backend-cache")
	if !makePrivateCacheDir(path) {
		return ""
	}
	return path
}

func makePrivateCacheDir(path string) bool {
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return false
	}
	st, err := os.Lstat(path)
	return err == nil && st.Mode() == os.ModeDir|0o700 && ownedDirectory(st)
}

func ownedDirectory(st os.FileInfo) bool {
	owner, ok := st.Sys().(*syscall.Stat_t)
	return st.IsDir() && st.Mode().Perm()&0o022 == 0 && ok && owner.Uid == uint32(os.Getuid())
}

func isPrivateOwnedDirStat(st *unix.Stat_t) bool {
	return st.Mode&unix.S_IFMT == unix.S_IFDIR && st.Mode&0o777 == 0o700 && st.Uid == uint32(os.Getuid())
}

type nodeVersionEntry struct {
	Path      string `json:"path"`
	RealPath  string `json:"realPath"`
	Version   string `json:"version"`
	Dev       uint64 `json:"dev"`
	Ino       uint64 `json:"ino"`
	Size      int64  `json:"size"`
	MtimeNano int64  `json:"mtimeNano"`
}

func isShimPath(p string) bool {
	for seg := range strings.SplitSeq(filepath.ToSlash(p), "/") {
		switch seg {
		case "shims", ".volta", ".asdf", ".nodenv", ".anyenv", "fnm_multishells":
			return true
		}
	}
	return false
}

func isNativeExecutableMagic(hdr []byte) bool {
	if len(hdr) < 4 {
		return false
	}
	// ELF (Linux) or Mach-O 32/64/fat (macOS). Rejects #! shell/script shims.
	return bytes.Equal(hdr[:4], []byte{0x7f, 'E', 'L', 'F'}) ||
		bytes.Equal(hdr[:4], []byte{0xcf, 0xfa, 0xed, 0xfe}) ||
		bytes.Equal(hdr[:4], []byte{0xfe, 0xed, 0xfa, 0xcf}) ||
		bytes.Equal(hdr[:4], []byte{0xce, 0xfa, 0xed, 0xfe}) ||
		bytes.Equal(hdr[:4], []byte{0xfe, 0xed, 0xfa, 0xce}) ||
		bytes.Equal(hdr[:4], []byte{0xca, 0xfe, 0xba, 0xbe})
}

func statNodeBinary(path string) (nodeVersionEntry, bool) {
	if isShimPath(path) {
		return nodeVersionEntry{}, false
	}
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil || filepath.Base(realPath) != "node" || isShimPath(realPath) {
		return nodeVersionEntry{}, false
	}
	fd, err := unix.Open(realPath, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nodeVersionEntry{}, false
	}
	f := os.NewFile(uintptr(fd), realPath)
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nodeVersionEntry{}, false
	}
	var hdr [4]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil || !isNativeExecutableMagic(hdr[:]) {
		return nodeVersionEntry{}, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nodeVersionEntry{}, false
	}
	return nodeVersionEntry{
		Path:      path,
		RealPath:  realPath,
		Dev:       uint64(st.Dev),
		Ino:       uint64(st.Ino),
		Size:      info.Size(),
		MtimeNano: info.ModTime().UnixNano(),
	}, true
}

func readCachedNodeVersion(agent, path string) (string, bool) {
	if agent == "" || os.Getenv("NODE_DISABLE_COMPILE_CACHE") == "1" {
		return "", false
	}
	agentFD, err := unix.Open(agent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", false
	}
	defer unix.Close(agentFD)
	var ast unix.Stat_t
	if err := unix.Fstat(agentFD, &ast); err != nil || !isPrivateOwnedDirStat(&ast) {
		return "", false
	}
	rootFD, err := unix.Openat(agentFD, "backend-cache", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", false
	}
	defer unix.Close(rootFD)
	var rst unix.Stat_t
	if err := unix.Fstat(rootFD, &rst); err != nil || !isPrivateOwnedDirStat(&rst) {
		return "", false
	}
	fileFD, err := unix.Openat(rootFD, "node-version", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", false
	}
	f := os.NewFile(uintptr(fileFD), "node-version")
	defer f.Close()
	var fst unix.Stat_t
	if err := unix.Fstat(fileFD, &fst); err != nil ||
		fst.Mode&unix.S_IFMT != unix.S_IFREG ||
		fst.Mode&0o077 != 0 ||
		fst.Uid != uint32(os.Getuid()) ||
		fst.Size <= 0 || fst.Size > 4096 {
		return "", false
	}
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(data) > 4096 {
		return "", false
	}
	var cached nodeVersionEntry
	if json.Unmarshal(data, &cached) != nil || parseNodeVersion(cached.Version) != nil {
		return "", false
	}
	cur, ok := statNodeBinary(path)
	if !ok {
		return "", false
	}
	if cached.Path != cur.Path || cached.RealPath != cur.RealPath ||
		cached.Dev != cur.Dev || cached.Ino != cur.Ino ||
		cached.Size != cur.Size || cached.MtimeNano != cur.MtimeNano {
		return "", false
	}
	return cached.Version, true
}

func writeCachedNodeVersion(root, path, version string) {
	entry, ok := statNodeBinary(path)
	if !ok || parseNodeVersion(version) != nil {
		return
	}
	entry.Version = version
	data, err := json.Marshal(entry)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(root, ".node-version-*")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, filepath.Join(root, "node-version")); err != nil {
		_ = os.Remove(tmpPath)
	}
}

func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

type cacheCleanup func(ready bool) error

func managedInvocation(bundle, node, version string, versionCached bool, t target) (entry, cache string, cleanup cacheCleanup, err error) {
	if root := compileCache(t.agent); root != "" {
		if entry, cache, cleanup, err := cachedMaterialization(root, bundle, node, version, versionCached); err == nil {
			return entry, cache, cleanup, nil
		}
		// A contender can still try the SQLite writer lock without a compile cache.
	}
	entry, release, err := materialize(bundle)
	if err != nil {
		return "", "", nil, err
	}
	return entry, "", func(bool) error { return release() }, nil
}

// Node keys compiled modules by path and verifies their source. Isolate each
// release/Node generation, but always extract fresh bytes into its launch slot.
func cachedMaterialization(root, bundle, node, version string, versionCached bool) (entry, cache string, cleanup cacheCleanup, err error) {
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", "", nil, err
	}
	keepLock := false
	defer func() {
		if !keepLock {
			_ = unix.Close(fd)
		}
	}()
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return "", "", nil, err
	}
	if !versionCached {
		writeCachedNodeVersion(root, node, version)
	}
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "%s\x00%s\x00%s\x00", node, version, bundle)
	if bundle == embeddedBundle {
		if digest := strings.TrimSpace(releaseBackendSHA256); isHexSHA256(digest) {
			_, _ = hash.Write([]byte(digest))
		} else {
			_, _ = hash.Write(releaseBackend)
		}
	}
	generation := fmt.Sprintf("gen-%x", hash.Sum(nil))
	cache = filepath.Join(root, generation)
	if !makePrivateCacheDir(cache) {
		return "", "", nil, errors.New("unsafe cache generation")
	}
	entry = bundle
	removeSlot := func() error { return nil }
	if bundle == embeddedBundle {
		slot := filepath.Join(cache, "launch")
		removeSlot = func() error { return os.RemoveAll(slot) }
		if err := removeSlot(); err != nil {
			return "", "", nil, err
		}
		if err := os.Mkdir(slot, 0o700); err != nil {
			return "", "", nil, err
		}
		entry, removeSlot, err = extractEmbedded(slot, removeSlot)
		if err != nil {
			return "", "", nil, err
		}
	}
	keepLock = true
	return entry, cache, func(ready bool) error {
		err := removeSlot()
		if ready {
			// A ready backend owns the managed writer lock and cannot race
			// another managed process still starting with an older cache.
			now := time.Now()
			_ = os.Chtimes(cache, now, now)
			pruneCompileCache(root, generation)
		} else if versionCached {
			_ = os.Remove(filepath.Join(root, "node-version"))
		}
		return errors.Join(err, unix.Close(fd))
	}, nil
}

var cacheGeneration = regexp.MustCompile(`^gen-[0-9a-f]{64}$`)
var legacyCache = regexp.MustCompile(`^(launch-[0-9a-f]{64}|v[0-9]+\.[0-9]+\.[0-9]+-[a-z0-9_]+-[0-9a-f]+-[0-9a-f]+)$`)

// Keep this generation and the two most recently used prior generations.
// Prune only recognized, owned directories. Bound deletion per successful
// launch so a large old cache cannot dominate normal restart time.
func pruneCompileCache(root, current string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	var generations, obsolete []os.FileInfo
	for _, entry := range entries {
		name := entry.Name()
		generation := cacheGeneration.MatchString(name)
		if name == current || !generation && !legacyCache.MatchString(name) {
			continue
		}
		info, err := entry.Info() // lstat: never follow a cache symlink
		if err != nil || !ownedDirectory(info) {
			continue
		}
		if generation {
			generations = append(generations, info)
		} else {
			obsolete = append(obsolete, info)
		}
	}
	slices.SortFunc(generations, func(a, b os.FileInfo) int { return b.ModTime().Compare(a.ModTime()) })
	obsolete = append(obsolete, generations[min(2, len(generations)):]...)
	for _, info := range obsolete[:min(8, len(obsolete))] {
		_ = os.RemoveAll(filepath.Join(root, info.Name()))
	}
}

func managedRuntimeEnv(cache string) []string {
	env := RuntimeEnv()
	out := env[:0]
	for _, variable := range env {
		if !strings.HasPrefix(variable, "NODE_COMPILE_CACHE=") {
			out = append(out, variable)
		}
	}
	if cache != "" {
		out = append(out, "NODE_COMPILE_CACHE="+cache)
	}
	return out
}
