package backendstart

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRunSupervisedFallbackPATH(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/parent-bin")
	t.Setenv("SHELL", "")

	const token = "00000000-0000-0000-0000-000000000000"
	agent := filepath.Join(home, ".hush")
	if err := os.Mkdir(agent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agent, serviceClaim), []byte(`{"token":"`+token+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	node := filepath.Join(home, "node")
	if err := os.WriteFile(node, []byte("#!/bin/sh\nprintf '%s' \"$PATH\" > backend-path\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	args := []string{token, node, filepath.Join(home, "bundle.mjs"), filepath.Join(home, "keyring-helper")}
	if code := RunSupervised(t.Context(), args, io.Discard); code != 0 {
		t.Fatalf("RunSupervised exit code = %d", code)
	}
	got, err := os.ReadFile(filepath.Join(home, "backend-path"))
	if err != nil {
		t.Fatal(err)
	}
	want := "/usr/bin:/bin"
	if runtime.GOOS == "darwin" {
		want = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"
	}
	if string(got) != want {
		t.Errorf("backend PATH = %q, want %q", got, want)
	}
}

func TestRunSupervisedCapturesLoginShellEnv(t *testing.T) {
	home := t.TempDir()
	realHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)

	// Fake login shell that prints noisy startup banner before and after executing -c,
	// and exports custom PATH, dev vars, and reserved vars that must be filtered out.
	fakeShell := filepath.Join(home, "fake-shell")
	shellScript := `#!/bin/sh
if [ "$1" != "-l" ] || [ "$2" != "-c" ]; then
  echo "unexpected args: $*" >&2
  exit 2
fi
printf 'Welcome banner!\nMOTD noise\n'
export PATH="/custom/local/bin:relative/dir:/custom/local/bin:/custom/go/bin"
export GOPATH="/work/go"
export CUSTOM_API_KEY="secret-value-123"
export HOME="/wrong/home"
export PI_AGENT_DIR="/wrong/pi"
export HUSH_PROFILE="evil"
export HUSH_KEYRING_HELPER="/wrong/helper"
export NODE_OPTIONS="--require=/evil.js"
export SHLVL="9"
export PWD="/wrong/pwd"
export OLDPWD="/wrong/oldpwd"
/bin/sh -c "$3"
printf 'Trailing noise\n'
`
	if err := os.WriteFile(fakeShell, []byte(shellScript), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", fakeShell)

	const token = "11111111-1111-4111-8111-111111111111"
	agent := filepath.Join(home, ".hush")
	if err := os.Mkdir(agent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agent, serviceClaim), []byte(`{"token":"`+token+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(home, "keyring-helper")
	node := filepath.Join(home, "node")
	if err := os.WriteFile(node, []byte("#!/bin/sh\n/usr/bin/env > backend-env\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	args := []string{token, node, filepath.Join(home, "bundle.mjs"), helper}
	if code := RunSupervised(t.Context(), args, io.Discard); code != 0 {
		t.Fatalf("RunSupervised exit code = %d", code)
	}
	raw, err := os.ReadFile(filepath.Join(home, "backend-env"))
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]string)
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			got[k] = v
		}
	}

	wantPath := "/custom/local/bin:/custom/go/bin:/usr/bin:/bin"
	if runtime.GOOS == "darwin" {
		wantPath = "/custom/local/bin:/custom/go/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"
	}
	if got["PATH"] != wantPath {
		t.Errorf("PATH = %q, want %q", got["PATH"], wantPath)
	}
	if got["GOPATH"] != "/work/go" {
		t.Errorf("GOPATH = %q, want /work/go", got["GOPATH"])
	}
	if got["CUSTOM_API_KEY"] != "secret-value-123" {
		t.Errorf("CUSTOM_API_KEY = %q, want secret-value-123", got["CUSTOM_API_KEY"])
	}
	if got["HOME"] != realHome {
		t.Errorf("HOME = %q, want %q", got["HOME"], realHome)
	}
	if got["HUSH_KEYRING_HELPER"] != helper {
		t.Errorf("HUSH_KEYRING_HELPER = %q, want %q", got["HUSH_KEYRING_HELPER"], helper)
	}
	// /bin/sh sets SHLVL=1 when unset; confirm SHLVL=9 was stripped rather than incremented to 10.
	if got["SHLVL"] == "9" || got["SHLVL"] == "10" {
		t.Errorf("SHLVL from login shell was not stripped: %q", got["SHLVL"])
	}
	for _, banned := range []string{"PI_AGENT_DIR", "HUSH_PROFILE", "NODE_OPTIONS", "OLDPWD"} {
		if _, exists := got[banned]; exists {
			t.Errorf("unexpected reserved env var %q = %q", banned, got[banned])
		}
	}
}

func TestExtractSentinelEnv(t *testing.T) {
	noisy := append([]byte("MOTD banner\n\x00START\x00FOO=bar\x00MULTILINE=a\nb\x00BAZ=qux\x00\x00END\x00trailing"), []byte("\n")...)
	entries, ok := extractSentinelEnv(noisy, []byte("START"), []byte("END"))
	if !ok {
		t.Fatal("extractSentinelEnv returned ok=false")
	}
	want := []string{"FOO=bar", "MULTILINE=a\nb", "BAZ=qux"}
	if len(entries) != len(want) {
		t.Fatalf("entries = %q, want %q", entries, want)
	}
	for i := range want {
		if entries[i] != want[i] {
			t.Errorf("entries[%d] = %q, want %q", i, entries[i], want[i])
		}
	}
	if _, ok := extractSentinelEnv([]byte("no sentinels here"), []byte("START"), []byte("END")); ok {
		t.Fatal("expected ok=false when sentinels missing")
	}
}

func TestFilterCapturedEnvAndFallbackPrecedence(t *testing.T) {
	darwinFallback := defaultServicePath("darwin")
	if darwinFallback != "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin" {
		t.Fatalf("darwin fallback PATH = %q", darwinFallback)
	}
	if linuxFallback := defaultServicePath("linux"); linuxFallback != "/usr/bin:/bin" {
		t.Fatalf("linux fallback PATH = %q", linuxFallback)
	}

	filtered := filterCapturedEnv([]string{
		"PATH=/Users/me/.local/bin:.:relative:/Users/me/.local/bin:/bad\npath",
		"GOPATH=/Users/me/go",
		"1INVALID=no",
		"BAD-NAME=no",
		"HOME=/nope",
		"PI_CODING_AGENT_DIR=/nope",
		"HUSH_BACKEND=/nope",
		"HUSH_SOCKET=/nope",
		"HUSH_FILE_LIST_HELPER=/nope",
		"NODE_COMPILE_CACHE=/nope",
		"NODE_OPTIONS=--inspect",
		"SHLVL=2",
		"PWD=/tmp",
		"OLDPWD=/",
		"_=/usr/bin/env",
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/custom/bus",
	}, "darwin")

	got := make(map[string]string)
	for _, entry := range filtered {
		k, v, _ := strings.Cut(entry, "=")
		got[k] = v
	}
	if got["PATH"] != "/Users/me/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin" {
		t.Errorf("sanitized PATH = %q", got["PATH"])
	}
	if got["GOPATH"] != "/Users/me/go" {
		t.Errorf("GOPATH = %q", got["GOPATH"])
	}
	for _, dropped := range []string{"1INVALID", "BAD-NAME", "HOME", "PI_CODING_AGENT_DIR", "HUSH_BACKEND", "HUSH_SOCKET", "HUSH_FILE_LIST_HELPER", "NODE_COMPILE_CACHE", "NODE_OPTIONS", "SHLVL", "PWD", "OLDPWD", "_"} {
		if _, exists := got[dropped]; exists {
			t.Errorf("expected %q to be dropped, got %q", dropped, got[dropped])
		}
	}

	linuxFiltered := filterCapturedEnv([]string{
		"XDG_RUNTIME_DIR=/evil",
		"DBUS_SESSION_BUS_ADDRESS=/evil",
		"GOPATH=/work/go",
	}, "linux")
	linuxGot := make(map[string]string)
	for _, entry := range linuxFiltered {
		k, v, _ := strings.Cut(entry, "=")
		linuxGot[k] = v
	}
	if linuxGot["PATH"] != "/usr/bin:/bin" {
		t.Errorf("linux default PATH = %q", linuxGot["PATH"])
	}
	if _, ok := linuxGot["XDG_RUNTIME_DIR"]; ok {
		t.Error("linux XDG_RUNTIME_DIR should be dropped before pinning")
	}
	if _, ok := linuxGot["DBUS_SESSION_BUS_ADDRESS"]; ok {
		t.Error("linux DBUS_SESSION_BUS_ADDRESS should be dropped before pinning")
	}
}

func TestBuildSupervisedEnvProbeFailureLogsFixedLabel(t *testing.T) {
	origLookup, origProbe := lookupLoginShell, runShellProbe
	t.Cleanup(func() {
		lookupLoginShell, runShellProbe = origLookup, origProbe
	})
	lookupLoginShell = func(context.Context, string, string) (string, string) {
		return "/bin/zsh", "tester"
	}
	runShellProbe = func(context.Context, string, string, string, string) ([]string, error) {
		return nil, errors.New("secret-stderr-should-never-be-logged")
	}

	var stderr bytes.Buffer
	env := buildSupervisedEnv(t.Context(), "darwin", "/Users/tester", "/usr/local/bin/hush", "/usr/local/bin/hush", &stderr)
	if strings.Contains(stderr.String(), "secret-stderr") {
		t.Fatalf("stderr leaked error details: %q", stderr.String())
	}
	if !strings.Contains(stderr.String(), "login shell environment probe failed") {
		t.Fatalf("expected fixed diagnostic label in stderr, got %q", stderr.String())
	}
	foundPath := false
	for _, item := range env {
		if item == "PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin" {
			foundPath = true
		}
	}
	if !foundPath {
		t.Fatalf("expected darwin fallback PATH in %v", env)
	}
}

func TestShellParsers(t *testing.T) {
	if got := parseDsclShell("UserShell: /opt/homebrew/bin/fish\n"); got != "/opt/homebrew/bin/fish" {
		t.Errorf("parseDsclShell = %q", got)
	}
	passwd := "root:x:0:0:root:/root:/bin/bash\nalice:x:1000:1000:Alice:/home/alice:/usr/bin/zsh\n"
	if got := parsePasswdShell(strings.NewReader(passwd), 1000); got != "/usr/bin/zsh" {
		t.Errorf("parsePasswdShell = %q", got)
	}
}

func TestProbeLoginShellTimeoutKillsProcessGroup(t *testing.T) {
	origTimeout := probeTimeout
	probeTimeout = 200 * time.Millisecond
	t.Cleanup(func() { probeTimeout = origTimeout })

	home := t.TempDir()
	pidFile := filepath.Join(home, "child.pid")
	hangingShell := filepath.Join(home, "hang-shell")
	script := "#!/bin/sh\nsleep 30 &\necho $! > " + pidFile + "\nwait\n"
	if err := os.WriteFile(hangingShell, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	_, err := probeLoginShell(t.Context(), runtime.GOOS, hangingShell, home, "tester")
	if err == nil {
		t.Fatal("expected timeout error from hanging login shell")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("probe took too long to abort hanging shell: %v", elapsed)
	}

	// Verify spawned grandchild in the probe's process group was also terminated.
	if raw, err := os.ReadFile(pidFile); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 0 {
			deadline := time.Now().Add(1 * time.Second)
			for time.Now().Before(deadline) {
				if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("grandchild pid %d survived probe timeout", pid)
		}
	}
}

func TestProbeLoginShellRejectsOversizedOutput(t *testing.T) {
	home := t.TempDir()
	noisyShell := filepath.Join(home, "noisy-shell")
	script := "#!/bin/sh\n/usr/bin/head -c 600000 /dev/zero | /usr/bin/tr '\\0' 'x'\n/bin/sh -c \"$3\"\n"
	if err := os.WriteFile(noisyShell, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := probeLoginShell(t.Context(), runtime.GOOS, noisyShell, home, "tester")
	if err == nil || !strings.Contains(err.Error(), "output limit") {
		t.Fatalf("expected output limit error, got %v", err)
	}
}
