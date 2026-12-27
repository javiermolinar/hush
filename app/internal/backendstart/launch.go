package backendstart

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/javiermolinar/hush/app/internal/filelist"
	"github.com/javiermolinar/hush/app/internal/keyring"
	"github.com/javiermolinar/hush/sdk"
)

// Only explicit overrides can supersede the embedded release backend.
// The sentinel cannot collide with an override, which is made absolute.
const embeddedBundle = ":embedded:"

func findBundle(path string) (string, error) {
	if path == "" {
		path = os.Getenv("HUSH_BACKEND")
	}
	if path != "" {
		entry, err := filepath.Abs(path)
		if err != nil {
			return "", fmt.Errorf("resolve backend bundle: %w", err)
		}
		info, err := os.Stat(entry)
		if err != nil {
			return "", fmt.Errorf("read backend bundle: %w", err)
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("backend bundle is not a regular file: %s", entry)
		}
		return entry, nil
	}
	name := "hush-backend.mjs"
	if len(releaseBackend) != 0 {
		return embeddedBundle, nil
	}
	if executable, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(executable); err == nil {
			bin := filepath.Dir(real)
			paths := []string{filepath.Join(bin, name)}
			if filepath.Base(bin) == "bin" {
				paths = append(paths, filepath.Join(filepath.Dir(bin), "dist", name))
			}
			for _, entry := range paths {
				if info, err := os.Stat(entry); err == nil && info.Mode().IsRegular() {
					return entry, nil
				}
			}
		}
	}
	// The working directory is a project to work on, not an installation to trust.
	return "", errors.New("no local backend bundle found; build it with npm run backend:bundle and pass --backend PATH or set HUSH_BACKEND")
}

var nodeVersion = regexp.MustCompile(`^v([0-9]+)\.([0-9]+)\.[0-9]+$`)

// NodeRuntime reports the Node.js executable the backend would use, and its
// version, after checking the 22.19.0 minimum. It is the same selection a
// managed start makes: a packaged app's private runtime, else node on PATH.
func NodeRuntime(ctx context.Context) (path, version string, err error) {
	return findNode(ctx)
}

// IsBundledNode reports whether path is the private runtime shipped inside a
// Hush.app rather than a user-installed Node.js.
func IsBundledNode(path string) bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	real, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return false
	}
	return strings.HasSuffix(real, ".app/Contents/MacOS/hush") && filepath.Dir(path) == filepath.Dir(real)
}

func findNode(ctx context.Context) (path, version string, err error) {
	path, version, _, err = findNodeCached(ctx, "")
	return
}

// A packaged macOS CLI uses its private runtime even through the user's CLI
// symlink. Do not put it on PATH: workspace commands use the user's own Node.
func nodeExecutable() (string, error) {
	if runtime.GOOS == "darwin" && len(releaseBackend) != 0 {
		exe, err := os.Executable()
		if err != nil {
			return "", err
		}
		real, err := filepath.EvalSymlinks(exe)
		if err != nil {
			return "", err
		}
		if strings.HasSuffix(real, ".app/Contents/MacOS/hush") {
			return filepath.Join(filepath.Dir(real), "node"), nil
		}
	}
	return exec.LookPath("node")
}

func findNodeCached(ctx context.Context, agent string) (path, version string, fromCache bool, err error) {
	path, err = nodeExecutable()
	if err != nil {
		return "", "", false, errors.New("starting a local backend requires Node.js 22.19.0 or newer on PATH")
	}
	if cached, ok := readCachedNodeVersion(agent, path); ok {
		return path, cached, true, nil
	}
	check, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(check, path, "--version").Output()
	if err != nil {
		return "", "", false, fmt.Errorf("check Node.js version: %w", err)
	}
	version = strings.TrimSpace(string(out))
	if err := parseNodeVersion(version); err != nil {
		return "", "", false, err
	}
	return path, version, false, nil
}

func parseNodeVersion(version string) error {
	match := nodeVersion.FindStringSubmatch(version)
	if match == nil {
		return errors.New("could not read the Node.js version (requires 22.19.0 or newer)")
	}
	major, majorErr := strconv.Atoi(match[1])
	minor, minorErr := strconv.Atoi(match[2])
	if majorErr != nil || minorErr != nil {
		return errors.New("could not read the Node.js version (requires 22.19.0 or newer)")
	}
	if major < 22 || major == 22 && minor < 19 {
		return fmt.Errorf("starting a local backend requires Node.js 22.19.0 or newer; found %s", version)
	}
	return nil
}

var errContended = errors.New("another backend holds the data-directory lock")
var errSupervised = errors.New("the login supervisor owns this backend")

type startupRecord struct {
	Ready  bool   `json:"ready"`
	Socket string `json:"socket"`
	Error  string `json:"error"`
}

// LocalRuntime selects the installed backend and checks the minimum Node version.
func LocalRuntime(ctx context.Context, bundle string) (node, entry string, err error) {
	node, entry, _, err = localRuntime(ctx, bundle)
	return
}

func localRuntime(ctx context.Context, bundle string) (node, entry, version string, err error) {
	node, entry, version, _, err = localRuntimeForAgent(ctx, bundle, "")
	return
}

func localRuntimeForAgent(ctx context.Context, bundle, agent string) (node, entry, version string, versionCached bool, err error) {
	entry, err = findBundle(bundle)
	if err == nil {
		node, version, versionCached, err = findNodeCached(ctx, agent)
	}
	return
}

// LocalInvocation resolves an entry for a foreground child. The caller must
// clean up after the child exits.
func LocalInvocation(ctx context.Context, bundle string) (node, entry string, cleanup func() error, err error) {
	node, entry, err = LocalRuntime(ctx, bundle)
	if err == nil {
		entry, cleanup, err = materialize(entry)
	}
	return
}

// Foreground and uncached launches get a unique private directory.
func materialize(entry string) (string, func() error, error) {
	if entry != embeddedBundle {
		return entry, func() error { return nil }, nil
	}
	// Use the system sticky directory, not a project-controlled TMPDIR.
	// On macOS /tmp is an alias for /private/tmp; use the real location.
	base := "/tmp"
	if runtime.GOOS == "darwin" {
		base = "/private/tmp"
	}
	st, err := os.Lstat(base)
	if err != nil {
		return "", nil, fmt.Errorf("inspect backend temporary directory: %w", err)
	}
	owner, ok := st.Sys().(*syscall.Stat_t)
	if !st.IsDir() || st.Mode()&os.ModeSticky == 0 || !ok || owner.Uid != 0 {
		return "", nil, errors.New("backend temporary base is not a root-owned sticky directory")
	}
	dir, err := os.MkdirTemp(base, "hush-bundle-")
	if err != nil {
		return "", nil, fmt.Errorf("create backend bundle directory: %w", err)
	}
	return extractEmbedded(dir, func() error { return os.RemoveAll(dir) })
}

// Never reuse existing executable contents, even when the directory's name
// is stable. O_EXCL refuses even a dangling symlink.
func extractEmbedded(dir string, cleanup func() error) (string, func() error, error) {
	entry := filepath.Join(dir, "hush-backend.mjs")
	write := func(path string, data []byte) error {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o400)
		if err != nil {
			return err
		}
		_, err = file.Write(data)
		return errors.Join(err, file.Close())
	}
	if err := write(entry, releaseBackend); err != nil {
		return "", nil, fmt.Errorf("extract embedded backend: %w", errors.Join(err, cleanup()))
	}
	if err := write(entry+".wasm-pack", releaseWasmPack); err != nil {
		return "", nil, fmt.Errorf("extract embedded WASM pack: %w", errors.Join(err, cleanup()))
	}
	return entry, cleanup, nil
}

// RuntimeEnv isolates the Hush profile and pins the trusted host helpers.
func RuntimeEnv() []string {
	env := os.Environ()
	out := env[:0]
	for _, item := range env {
		if !strings.HasPrefix(item, "PI_") && !strings.HasPrefix(item, "HUSH_PROFILE=") &&
			!strings.HasPrefix(item, keyring.HelperEnv+"=") && !strings.HasPrefix(item, filelist.HelperEnv+"=") {
			out = append(out, item)
		}
	}
	exe, exeErr := os.Executable()
	helper := exe
	if configured := os.Getenv(keyring.HelperEnv); configured != "" {
		if pinned, err := servicePin(configured); err == nil {
			helper = pinned
		}
	}
	if helper != "" {
		out = append(out, keyring.HelperEnv+"="+helper)
	}
	if exeErr == nil {
		out = append(out, filelist.HelperEnv+"="+exe)
	}
	return out
}

func launch(ctx context.Context, node, bundle, version string, versionCached bool, t target) (resultErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	entry, cache, cleanup, err := managedInvocation(bundle, node, version, versionCached, t)
	if err != nil {
		return err
	}
	// The startup record (or EOF) follows module evaluation and pinning the
	// asset pack's file descriptor. Neither path is needed after ready.
	defer func() {
		if err := cleanup(resultErr == nil); err != nil {
			resultErr = errors.Join(resultErr, err)
		}
	}()
	reader, writer, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("create backend startup pipe: %w", err)
	}
	defer reader.Close()
	defer writer.Close()
	args := []string{entry, "--data-dir", filepath.Dir(t.socket), "--startup-fd", "3", "--profile", "hush"}
	cmd := exec.Command(node, args...)
	cmd.Env = managedRuntimeEnv(cache)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.ExtraFiles = []*os.File{writer}
	// Deliberately leave all three standard streams at /dev/null. The backend
	// reports its startup on fd 3 and logs to its private data directory.
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("launch backend: %w", err)
	}
	_ = writer.Close()
	go func() { _ = cmd.Wait() }()
	result := make(chan error, 1)
	go func() { result <- readStartup(reader, t.socket) }()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		// The invoking CLI doesn't own the durable daemon's lifetime. If
		// Node has already loaded the entry it can finish booting; otherwise
		// removing a transient entry can cancel this launch before it boots.
		return fmt.Errorf("wait for backend startup: %w", ctx.Err())
	}
}

func readStartup(r io.Reader, socket string) error {
	line, err := bufio.NewReaderSize(r, 4096).ReadSlice('\n')
	if err != nil {
		return fmt.Errorf("backend did not report startup (rebuild the bundle or check its logs): %w", err)
	}
	var status startupRecord
	if json.Unmarshal(line, &status) != nil {
		return errors.New("invalid backend startup record")
	}
	if status.Ready && status.Socket == socket && status.Error == "" {
		return nil
	}
	if !status.Ready && status.Socket == "" {
		switch status.Error {
		case "data_locked":
			return errContended
		case "service_owned":
			return errSupervised
		case "store_profile", "store_cutover":
			return fmt.Errorf("could not start backend (%s); run 'hush store inspect' on the backend host: %w", status.Error, sdk.ErrStoreIncompatible)
		case "models_configuration":
			return errors.New("invalid ~/.hush/models.json; check ~/.hush/runtime/hush.log, fix the file and restart Hush")
		case "wasm_pack":
			return errors.New("backend .wasm-pack is missing or invalid; rebuild or reinstall the paired backend files")
		case "configuration", "socket_directory", "socket_unavailable", "startup_failed", "shutdown_failed":
			return fmt.Errorf("could not start backend (%s)", status.Error)
		}
	}
	return errors.New("invalid backend startup record")
}
