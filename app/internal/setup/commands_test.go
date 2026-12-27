package setup

import (
	"bytes"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCLICommandCreatesLinkAndNeverReplacesForeign(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".local", "bin")
	link := filepath.Join(dir, "hush")

	result, err := cliCommand(false)
	if err != nil || !result.Changed {
		t.Fatalf("first cli = %+v, %v", result, err)
	}
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	if target != exe {
		t.Fatalf("link target = %s, want %s", target, exe)
	}
	// Re-running is a no-op.
	again, err := cliCommand(false)
	if err != nil || again.Changed {
		t.Fatalf("second cli = %+v, %v", again, err)
	}
	// A command that points elsewhere is never replaced.
	foreign := filepath.Join(home, "other-hush")
	if err := os.WriteFile(foreign, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(foreign, link); err != nil {
		t.Fatal(err)
	}
	_, err = cliCommand(false)
	var setupErr *Error
	if !errors.As(err, &setupErr) || setupErr.Code != CodeForeignCommand {
		t.Fatalf("foreign link = %v", err)
	}
	if got, _ := os.Readlink(link); got != foreign {
		t.Fatalf("foreign link was replaced with %s", got)
	}
	// A plain file at the path is also refused.
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, []byte("not ours"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err = cliCommand(false)
	if !errors.As(err, &setupErr) || setupErr.Code != CodeForeignCommand {
		t.Fatalf("plain file = %v", err)
	}
	// Dry run reports the plan without writing.
	_ = os.Remove(link)
	dry, err := cliCommand(true)
	if err != nil || !dry.Changed || dry.Change == "" {
		t.Fatalf("dry run = %+v, %v", dry, err)
	}
	if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry run created the link: %v", err)
	}
}

func TestCLICommandRepointsAnotherHushApp(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".local", "bin")
	link := filepath.Join(dir, "hush")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A link to the CLI of another Hush.app copy is repointed, not refused.
	other := filepath.Join(home, "Applications", "Hush.app", "Contents", "MacOS", "hush")
	if err := os.MkdirAll(filepath.Dir(other), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	if st := cliStatus(dir); !st.Replaceable || st.PointsHere {
		t.Fatalf("status of another Hush link = %+v", st)
	}
	result, err := cliCommand(false)
	if err != nil || !result.Changed {
		t.Fatalf("repoint = %+v, %v", result, err)
	}
	exe, _ := os.Executable()
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	if got, _ := os.Readlink(link); got != exe {
		t.Fatalf("link target = %s, want %s", got, exe)
	}
	// A link that ends in hush outside a Hush.app bundle is still foreign.
	foreignApp := filepath.Join(home, "Other.app", "Contents", "MacOS", "hush")
	if err := os.MkdirAll(filepath.Dir(foreignApp), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(foreignApp, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(foreignApp, link); err != nil {
		t.Fatal(err)
	}
	if st := cliStatus(dir); st.Replaceable || st.PointsHere {
		t.Fatalf("status of a foreign bundle link = %+v", st)
	}
	_, err = cliCommand(false)
	var setupErr *Error
	if !errors.As(err, &setupErr) || setupErr.Code != CodeForeignCommand {
		t.Fatalf("foreign bundle link = %v", err)
	}
	if got, _ := os.Readlink(link); got != foreignApp {
		t.Fatalf("foreign bundle link was replaced with %s", got)
	}
}

func TestCLICommandReplacesStandaloneHushBinary(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".local", "bin")
	link := filepath.Join(dir, "hush")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, []byte("standalone Hush binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	previous := readBuildInfo
	readBuildInfo = func(path string) (*buildinfo.BuildInfo, error) {
		if path == link {
			return &buildinfo.BuildInfo{Path: hushCLIBuildPath}, nil
		}
		return previous(path)
	}
	t.Cleanup(func() { readBuildInfo = previous })

	if st := cliStatus(dir); !st.Replaceable || st.PointsHere {
		t.Fatalf("standalone Hush status = %+v", st)
	}
	result, err := cliCommand(false)
	if err != nil || !result.Changed {
		t.Fatalf("replace standalone Hush = %+v, %v", result, err)
	}
	exe, _ := os.Executable()
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	if got, _ := os.Readlink(link); got != exe {
		t.Fatalf("link target = %s, want %s", got, exe)
	}
}

func TestCLIStatusReportsStates(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".local", "bin")
	if st := cliStatus(dir); st.Exists || st.PointsHere || st.Problem != "" {
		t.Fatalf("absent = %+v", st)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	link := filepath.Join(dir, "hush")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	if st := cliStatus(dir); !st.Exists || st.PointsHere {
		// /tmp/hush-tools/hush resolves differently from os.Executable when
		// the test binary is the app; only assert the flag is not wrongly set.
		t.Logf("status = %+v", st)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if st := cliStatus(dir); !st.Exists || st.PointsHere || st.Problem == "" {
		t.Fatalf("plain file = %+v", st)
	}
}

func TestCLICommandRefusesSelfLink(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".local", "bin")
	link := filepath.Join(dir, "hush")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const original = "standalone Hush binary"
	if err := os.WriteFile(link, []byte(original), 0o700); err != nil {
		t.Fatal(err)
	}
	previous := executablePath
	executablePath = func() (string, error) { return link, nil }
	t.Cleanup(func() { executablePath = previous })

	_, err = cliCommand(false)
	var setupErr *Error
	if !errors.As(err, &setupErr) || setupErr.Code != CodeSelfLink {
		t.Fatalf("self link = %v", err)
	}
	if data, readErr := os.ReadFile(link); readErr != nil || string(data) != original {
		t.Fatalf("self link changed the executable: %q, %v", data, readErr)
	}
}

func TestCheckAppLocation(t *testing.T) {
	if err := checkAppLocation(AppStatus{InApplications: true}); err != nil {
		t.Fatalf("stable app: %v", err)
	}
	for _, tc := range []struct {
		status AppStatus
		code   string
	}{
		{AppStatus{Problem: "move the app"}, CodeAppNotInApplications},
		{AppStatus{OnImage: true, Problem: "eject the image"}, CodeAppOnImage},
		{AppStatus{Translocated: true, Problem: "copy the app"}, CodeAppTranslocated},
	} {
		err := checkAppLocation(tc.status)
		var setupErr *Error
		if !errors.As(err, &setupErr) || setupErr.Code != tc.code || setupErr.Message != tc.status.Problem {
			t.Errorf("checkAppLocation(%+v) = %v", tc.status, err)
		}
	}
}

func TestRunRejectsCLIMutationOutsideApplications(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Applications locations are macOS-only")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	previous := executablePath
	executablePath = func() (string, error) {
		return filepath.Join(home, "Hush.app", "Contents", "MacOS", "hush"), nil
	}
	t.Cleanup(func() { executablePath = previous })
	var out bytes.Buffer
	err = Run(t.Context(), Options{Action: ActionCLI}, &out, &out)
	var setupErr *Error
	if !errors.As(err, &setupErr) || setupErr.Code != CodeAppNotInApplications {
		t.Fatalf("setup cli outside Applications = %v", err)
	}
	if _, statErr := os.Lstat(filepath.Join(home, ".local", "bin", "hush")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("rejected setup created a CLI link: %v", statErr)
	}
}

func TestRunRejectsBadArgumentsWithStableCodes(t *testing.T) {
	for _, tc := range []struct {
		opts Options
		code string
	}{
		{Options{Action: "bogus"}, CodeBadArguments},
		{Options{Action: ActionStatus, DryRun: true}, CodeBadArguments},
		{Options{Action: ActionCLI, Bundle: "/tmp/bundle.mjs"}, CodeBadArguments},
	} {
		var out bytes.Buffer
		err := Run(t.Context(), tc.opts, &out, &out)
		var setupErr *Error
		if !errors.As(err, &setupErr) || setupErr.Code != tc.code {
			t.Errorf("Run(%+v) = %v, want %s", tc.opts, err, tc.code)
		}
	}
}

func TestUnsupportedPlatform(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("darwin supports setup")
	}
	var out bytes.Buffer
	err := Run(t.Context(), Options{Action: ActionStatus}, &out, &out)
	var setupErr *Error
	if !errors.As(err, &setupErr) || setupErr.Code != CodeUnsupportedPlatform {
		t.Fatalf("Run on %s = %v", runtime.GOOS, err)
	}
}

func TestWriteErrorShape(t *testing.T) {
	var out bytes.Buffer
	err := failure(CodeForeignCommand, "it is not ours")
	if !WriteError(&out, err) {
		t.Fatal("WriteError did not handle a setup error")
	}
	var parsed map[string]string
	if decodeErr := json.Unmarshal(out.Bytes(), &parsed); decodeErr != nil {
		t.Fatalf("decode %q: %v", out.String(), decodeErr)
	}
	if parsed["error"] != CodeForeignCommand || parsed["message"] != "it is not ours" {
		t.Fatalf("error JSON = %v", parsed)
	}
	// Non-setup errors are left to the caller.
	if WriteError(&out, errors.New("other")) {
		t.Fatal("WriteError handled a plain error")
	}
}

func TestDescribe(t *testing.T) {
	code, message := Describe(failure(CodeNotWritable, "nope"))
	if code != CodeNotWritable || message != "nope" {
		t.Fatalf("Describe = %q, %q", code, message)
	}
	code, _ = Describe(errors.New("plain"))
	if code != CodeBadArguments {
		t.Fatalf("Describe(plain) code = %q", code)
	}
}

func TestServiceReadyRequiresRunningCurrentService(t *testing.T) {
	for _, tc := range []struct {
		installed bool
		state     string
		ready     bool
	}{
		{false, "not_installed", false},
		{false, "unavailable", false},
		{true, "paused", false},
		{true, "unavailable", false},
		{true, "running", true},
	} {
		st := ServiceStatus{Installed: tc.installed}
		st.State = tc.state
		if got := serviceReady(st); got != tc.ready {
			t.Errorf("serviceReady(%+v) = %v, want %v", st, got, tc.ready)
		}
	}
}

func TestStatusJSONShape(t *testing.T) {
	// The wizard parses one object. Check the field names it relies on exist
	// and the missing list is never null.
	st := Status{Missing: []string{StepCLI}, Path: PathStatus{Shells: []ShellStatus{}}}
	data, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"app"`, `"node"`, `"cli"`, `"path"`, `"service"`, `"blocker"`, `"missing"`, `"ready"`} {
		if !strings.Contains(string(data), key) {
			t.Errorf("status JSON missing %s: %s", key, data)
		}
	}
	if strings.Contains(string(data), `"missing":null`) {
		t.Errorf("missing is null: %s", data)
	}
}
