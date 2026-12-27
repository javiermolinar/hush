package backendstart

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/javiermolinar/hush/app/internal/filelist"
	"github.com/javiermolinar/hush/app/internal/keyring"
)

const (
	shellProbeTimeout  = 5 * time.Second
	shellProbeMaxBytes = 512 * 1024
)

var validEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Test hooks for deterministic unit tests without mutating host login state.
var (
	lookupLoginShell = defaultLoginShell
	runShellProbe    = probeLoginShell
	probeTimeout     = shellProbeTimeout
)

func defaultServicePath(goos string) string {
	if goos == "darwin" {
		return "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"
	}
	return "/usr/bin:/bin"
}

func sanitizePath(raw, goos string) string {
	seen := make(map[string]struct{})
	var out []string
	add := func(dir string) {
		if dir == "" || !filepath.IsAbs(dir) || strings.ContainsFunc(dir, unicode.IsControl) {
			return
		}
		if _, ok := seen[dir]; ok {
			return
		}
		seen[dir] = struct{}{}
		out = append(out, dir)
	}
	for dir := range strings.SplitSeq(raw, string(os.PathListSeparator)) {
		add(dir)
	}
	for dir := range strings.SplitSeq(defaultServicePath(goos), string(os.PathListSeparator)) {
		add(dir)
	}
	return strings.Join(out, string(os.PathListSeparator))
}

func isReservedServiceEnvKey(key, goos string) bool {
	if strings.HasPrefix(key, "PI_") {
		return true
	}
	switch key {
	case "HOME",
		keyring.HelperEnv,
		filelist.HelperEnv,
		"HUSH_PROFILE",
		"HUSH_BACKEND",
		"HUSH_SOCKET",
		"NODE_COMPILE_CACHE",
		"NODE_OPTIONS",
		"SHLVL",
		"PWD",
		"OLDPWD",
		"_":
		return true
	}
	if goos == "linux" && (key == "XDG_RUNTIME_DIR" || key == "DBUS_SESSION_BUS_ADDRESS") {
		return true
	}
	return false
}

func filterCapturedEnv(entries []string, goos string) []string {
	order := make([]string, 0, len(entries)+1)
	values := make(map[string]string, len(entries)+1)
	for _, entry := range entries {
		key, val, ok := strings.Cut(entry, "=")
		if !ok || !validEnvName.MatchString(key) || isReservedServiceEnvKey(key, goos) {
			continue
		}
		if strings.IndexByte(val, 0) >= 0 {
			continue
		}
		if key == "PATH" {
			val = sanitizePath(val, goos)
		}
		if _, exists := values[key]; !exists {
			order = append(order, key)
		}
		values[key] = val
	}
	if _, hasPath := values["PATH"]; !hasPath {
		order = append(order, "PATH")
		values["PATH"] = defaultServicePath(goos)
	}
	out := make([]string, 0, len(order))
	for _, key := range order {
		out = append(out, key+"="+values[key])
	}
	return out
}

func extractSentinelEnv(output, startToken, endToken []byte) ([]string, bool) {
	startMarker := make([]byte, 0, len(startToken)+2)
	startMarker = append(startMarker, 0)
	startMarker = append(startMarker, startToken...)
	startMarker = append(startMarker, 0)

	endMarker := make([]byte, 0, len(endToken)+2)
	endMarker = append(endMarker, 0)
	endMarker = append(endMarker, endToken...)
	endMarker = append(endMarker, 0)

	startIdx := bytes.Index(output, startMarker)
	if startIdx < 0 {
		return nil, false
	}
	body := output[startIdx+len(startMarker):]
	endIdx := bytes.Index(body, endMarker)
	if endIdx < 0 {
		return nil, false
	}
	payload := body[:endIdx]
	if len(payload) == 0 {
		return nil, true
	}
	parts := bytes.Split(payload, []byte{0})
	entries := make([]string, 0, len(parts))
	for _, part := range parts {
		if len(part) == 0 {
			continue
		}
		entries = append(entries, string(part))
	}
	return entries, true
}

func validExecutableShell(path string) bool {
	if !servicePath(path) {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

func parsePasswdShell(r io.Reader, uid int) string {
	want := strconv.Itoa(uid)
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) >= 7 && fields[2] == want {
			return strings.TrimSpace(fields[6])
		}
	}
	return ""
}

func parseDsclShell(output string) string {
	for line := range strings.SplitSeq(output, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "UserShell:"); ok {
			return strings.TrimSpace(rest)
		}
	}
	return ""
}

// LoginShell reports the user's login shell and account name, using the same
// dscl/passwd lookup the service uses to capture the login environment.
func LoginShell(ctx context.Context, goos, home string) (shell, username string) {
	return defaultLoginShell(ctx, goos, home)
}

func defaultLoginShell(ctx context.Context, goos, home string) (shell, username string) {
	u, err := user.Current()
	sameHome := false
	if err == nil {
		username = u.Username
		if realHome, err := filepath.EvalSymlinks(u.HomeDir); err == nil && realHome == home {
			sameHome = true
		}
	}
	if sameHome {
		switch goos {
		case "darwin":
			if username != "" && !strings.ContainsAny(username, "/\x00") {
				probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				out, err := exec.CommandContext(probeCtx, "/usr/bin/dscl", ".", "-read", "/Users/"+username, "UserShell").Output()
				cancel()
				if err == nil {
					if candidate := parseDsclShell(string(out)); validExecutableShell(candidate) {
						return candidate, username
					}
				}
			}
		case "linux":
			if f, err := os.Open("/etc/passwd"); err == nil {
				candidate := parsePasswdShell(f, os.Getuid())
				_ = f.Close()
				if validExecutableShell(candidate) {
					return candidate, username
				}
			}
		}
	}
	if candidate := os.Getenv("SHELL"); validExecutableShell(candidate) {
		return candidate, username
	}
	return "", username
}

type cappedBuffer struct {
	buf      bytes.Buffer
	limit    int
	overflow bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	rem := c.limit - c.buf.Len()
	if rem > 0 {
		if len(p) <= rem {
			c.buf.Write(p)
		} else {
			c.buf.Write(p[:rem])
			c.overflow = true
		}
	} else if len(p) > 0 {
		c.overflow = true
	}
	return len(p), nil
}

func randomSentinel(prefix string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}

func probeLoginShell(ctx context.Context, goos, shell, home, username string) ([]string, error) {
	startToken := randomSentinel("HUSH_ENV_START")
	endToken := randomSentinel("HUSH_ENV_END")
	script := fmt.Sprintf(`/usr/bin/printf '\0%s\0'; /usr/bin/env -0; /usr/bin/printf '\0%s\0'`, startToken, endToken)

	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	cmd := exec.CommandContext(probeCtx, shell, "-l", "-c", script)
	cmd.Dir = home
	cmd.Stdin = nil
	cmd.Stderr = io.Discard
	out := &cappedBuffer{limit: shellProbeMaxBytes}
	cmd.Stdout = out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 500 * time.Millisecond

	env := []string{
		"HOME=" + home,
		"PATH=" + defaultServicePath(goos),
		"SHELL=" + shell,
		"TERM=dumb",
	}
	if username != "" {
		env = append(env, "USER="+username, "LOGNAME="+username)
	}
	cmd.Env = env

	if err := cmd.Run(); err != nil {
		return nil, err
	}
	if out.overflow {
		return nil, errors.New("output limit exceeded")
	}
	entries, ok := extractSentinelEnv(out.buf.Bytes(), []byte(startToken), []byte(endToken))
	if !ok {
		return nil, errors.New("missing environment sentinels")
	}
	return entries, nil
}

func buildSupervisedEnv(ctx context.Context, goos, home, helper, exe string, stderr io.Writer) []string {
	var env []string
	if shell, username := lookupLoginShell(ctx, goos, home); shell != "" {
		if captured, err := runShellProbe(ctx, goos, shell, home, username); err == nil {
			env = filterCapturedEnv(captured, goos)
		} else if stderr != nil {
			fmt.Fprintln(stderr, "Hush service: login shell environment probe failed; using default PATH")
		}
	}
	if env == nil {
		env = []string{"PATH=" + defaultServicePath(goos)}
	}
	env = append(env, "HOME="+home, keyring.HelperEnv+"="+helper)
	if exe != "" {
		env = append(env, filelist.HelperEnv+"="+exe)
	}
	if goos == "linux" {
		uid := os.Getuid()
		env = append(env,
			fmt.Sprintf("XDG_RUNTIME_DIR=/run/user/%d", uid),
			fmt.Sprintf("DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/%d/bus", uid),
		)
	}
	return env
}

func supervisedEnv(ctx context.Context, home, helper string, stderr io.Writer) []string {
	exe, _ := os.Executable()
	return buildSupervisedEnv(ctx, runtime.GOOS, home, helper, exe, stderr)
}
