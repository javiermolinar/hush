package setup

import (
	"context"
	"debug/buildinfo"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/javiermolinar/hush/app/internal/backendstart"
)

var executablePath = os.Executable

// Status is the one JSON object `hush setup status --json` prints. The wizard
// renders every step from this plus Swift-side facts (SMAppService login item).
type Status struct {
	App     AppStatus     `json:"app"`
	Node    NodeStatus    `json:"node"`
	CLI     CLIStatus     `json:"cli"`
	Path    PathStatus    `json:"path"`
	Service ServiceStatus `json:"service"`
	Blocker BlockerStatus `json:"blocker"`
	// Missing names the steps to run, in wizard order.
	Missing []string `json:"missing"`
	Ready   bool     `json:"ready"`
}

// AppStatus describes where the running app lives. The CLI link and the login
// service pin that location, so the wizard blocks below first.
type AppStatus struct {
	Path           string `json:"path"`
	Bundle         string `json:"bundle,omitempty"`
	InApplications bool   `json:"inApplications"`
	OnImage        bool   `json:"onImage"`
	Translocated   bool   `json:"translocated"`
	MountedFrom    string `json:"mountedFrom,omitempty"`
	Problem        string `json:"problem,omitempty"`
	Fix            string `json:"fix,omitempty"`
}

// NodeStatus reports the runtime the backend would start with.
type NodeStatus struct {
	Path    string `json:"path,omitempty"`
	Version string `json:"version,omitempty"`
	Bundled bool   `json:"bundled"`
	OK      bool   `json:"ok"`
	Problem string `json:"problem,omitempty"`
}

// CLIStatus reports the ~/.local/bin/hush link.
type CLIStatus struct {
	Link       string `json:"link"`
	Exists     bool   `json:"exists"`
	PointsHere bool   `json:"pointsHere"`
	// Replaceable is true for a standalone Hush CLI binary or a link to another
	// Hush.app's CLI. Those are Hush copies, not unrelated commands, so
	// `setup cli` replaces them instead of refusing.
	Replaceable bool   `json:"replaceable,omitempty"`
	Target      string `json:"target,omitempty"`
	Problem     string `json:"problem,omitempty"`
}

// PathStatus reports PATH state for the detected login shell and the exact
// edit that would make `hush` resolve there. The wizard shows Change verbatim.
type PathStatus struct {
	Dir     string        `json:"dir"`
	Shell   string        `json:"shell"`
	Known   bool          `json:"known"`
	InPath  bool          `json:"inPath"`
	Shells  []ShellStatus `json:"shells"`
	Problem string        `json:"problem,omitempty"`
}

// ShellStatus is one login shell's PATH state and the guarded edit planned.
type ShellStatus struct {
	Shell   string `json:"shell"`
	File    string `json:"file,omitempty"`
	InPath  bool   `json:"inPath"`
	Change  string `json:"change,omitempty"`
	Problem string `json:"problem,omitempty"`
}

// ServiceStatus is the existing service shape plus whether it is installed.
type ServiceStatus struct {
	backendstart.ServiceStatus
	Installed bool `json:"installed"`
}

// BlockerStatus reports anything already using the default profile that the
// service install would have to adopt or wait for.
type BlockerStatus struct {
	// Standalone is true when the default socket answers hello as a managed
	// Hush backend; `hush setup service` asks it to stop via the runtime stop
	// handshake before claiming the profile.
	Standalone bool   `json:"standalone"`
	Socket     string `json:"socket"`
	Problem    string `json:"problem,omitempty"`
}

// Step names, in wizard order.
const (
	StepApp     = "app"
	StepCLI     = "cli"
	StepPath    = "path"
	StepService = "service"
)

func serviceReady(st ServiceStatus) bool {
	return st.Installed && st.State == "running"
}

// StatusOf computes the wizard state. It writes nothing.
func StatusOf(ctx context.Context) (Status, error) {
	home, err := homeDir()
	if err != nil {
		return Status{}, err
	}
	var st Status
	st.App = appStatus()
	st.Node = nodeStatus(ctx)
	dir := filepath.Join(home, ".local", "bin")
	st.CLI = cliStatus(dir)
	st.Path = pathStatus(ctx, home, dir)
	info, err := backendstart.ServiceState(ctx)
	if err != nil {
		return Status{}, failure(CodeServiceStatus, "could not read the service state: %v", err)
	}
	st.Service = ServiceStatus{ServiceStatus: info.Status, Installed: info.Installed}
	standalone, socket, err := backendstart.Standalone(ctx)
	st.Blocker = BlockerStatus{Standalone: standalone, Socket: socket}
	if err != nil {
		st.Blocker.Problem = err.Error()
	}
	st.Missing = []string{}
	if !st.App.InApplications {
		st.Missing = append(st.Missing, StepApp)
	}
	if !st.CLI.PointsHere {
		st.Missing = append(st.Missing, StepCLI)
	}
	if !st.Path.InPath {
		st.Missing = append(st.Missing, StepPath)
	}
	if !serviceReady(st.Service) {
		st.Missing = append(st.Missing, StepService)
	}
	st.Ready = len(st.Missing) == 0
	return st, nil
}

func homeDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", failure(CodeNoHome, "HOME must be an existing absolute directory")
	}
	// Match the canonical HOME the service pins in its launch definition.
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	return home, nil
}

// appStatus classifies the running executable's bundle.
func appStatus() AppStatus {
	exe, err := executablePath()
	if err != nil {
		exe = ""
	} else if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	a := AppStatus{Path: exe}
	bundle := appBundle(exe)
	if bundle == "" {
		// A development CLI outside an app bundle: nothing to move.
		a.InApplications = true
		a.Problem = "This is not a Hush.app bundle; the Applications step applies only to the app."
		return a
	}
	a.Bundle = bundle
	a.Translocated = strings.Contains(bundle, "/AppTranslocation/")
	a.OnImage, a.MountedFrom = mountedImage(bundle)
	a.InApplications = !a.Translocated && !a.OnImage && isApplicationsDir(filepath.Dir(bundle))
	switch {
	case a.Translocated:
		a.Problem = "Hush is running from an App Translocation path, which changes on every launch."
		a.Fix = "Quit Hush, copy Hush.app to Applications (or ~/Applications), then open it from there."
	case a.OnImage:
		a.Problem = fmt.Sprintf("Hush is running from a mounted disk image (%s), which goes away when it is ejected.", a.MountedFrom)
		a.Fix = "Drag Hush.app into Applications, eject the disk image, then open Hush from Applications."
	case !a.InApplications:
		a.Problem = "Hush is not in /Applications or ~/Applications."
		a.Fix = "Quit Hush, move Hush.app into Applications (or ~/Applications), then open it from there."
	}
	return a
}

// appBundle returns the .app directory containing exe, if any.
func appBundle(exe string) string {
	if exe == "" {
		return ""
	}
	for dir := filepath.Dir(exe); dir != "/" && dir != "."; dir = filepath.Dir(dir) {
		if strings.HasSuffix(dir, ".app") {
			return dir
		}
	}
	return ""
}

func isApplicationsDir(dir string) bool {
	if dir == "/Applications" || dir == "/System/Applications" {
		return true
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	return dir == filepath.Join(home, "Applications")
}

// mountedImage reports whether path lives on a volume other than the root
// system volume, which is how a disk image appears in Finder.
func mountedImage(path string) (bool, string) {
	volume := mountPoint(path)
	if volume == "" || volume == "/" || strings.HasPrefix(volume, "/System/Volumes/") {
		return false, ""
	}
	return true, volume
}

func mountPoint(path string) string {
	out, err := dfMount(path)
	if err != nil {
		return ""
	}
	return out
}

// nodeStatus checks the runtime a managed start would pick.
func nodeStatus(ctx context.Context) NodeStatus {
	node, version, err := backendstart.NodeRuntime(ctx)
	if err != nil {
		return NodeStatus{Problem: err.Error()}
	}
	return NodeStatus{Path: node, Version: version, Bundled: backendstart.IsBundledNode(node), OK: true}
}

func cliStatus(dir string) CLIStatus {
	link := filepath.Join(dir, "hush")
	st := CLIStatus{Link: link}
	info, err := os.Lstat(link)
	if errors.Is(err, os.ErrNotExist) {
		return st
	}
	if err != nil {
		st.Problem = err.Error()
		return st
	}
	st.Exists = true
	if info.Mode()&os.ModeSymlink == 0 {
		st.Target = link
		if isStandaloneHushCLI(link) {
			st.Replaceable = true
			st.Problem = "~/.local/bin/hush is a standalone Hush CLI; installing will replace it with a link to this app."
		} else {
			st.Problem = "~/.local/bin/hush is an unrelated file; it will not be replaced."
		}
		return st
	}
	raw, err := os.Readlink(link)
	if err != nil {
		st.Problem = err.Error()
		return st
	}
	st.Target = raw
	if real, err := filepath.EvalSymlinks(link); err == nil {
		st.Target = real
	}
	exe, err := executablePath()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err == nil && st.Target == exe {
		st.PointsHere = true
		return st
	}
	if isHushAppCLI(st.Target) {
		st.Replaceable = true
		st.Problem = "~/.local/bin/hush points to another Hush app; installing will repoint it to this one."
		return st
	}
	st.Problem = "~/.local/bin/hush points elsewhere; it will not be replaced. Remove it if it is no longer needed."
	return st
}

const hushCLIBuildPath = "github.com/javiermolinar/hush/app/cmd/hush"

var readBuildInfo = buildinfo.ReadFile

// isStandaloneHushCLI recognizes binaries produced from Hush's own command.
// Other files at ~/.local/bin/hush still require manual intervention.
func isStandaloneHushCLI(path string) bool {
	info, err := readBuildInfo(path)
	return err == nil && info.Path == hushCLIBuildPath
}

// isHushAppCLI reports whether target has the shape of the CLI inside a
// Hush.app bundle. Only that shape is repointed; a user's own command, or any
// link that does not look like Hush, is never replaced.
func isHushAppCLI(target string) bool {
	macOS := filepath.Dir(target)
	contents := filepath.Dir(macOS)
	bundle := filepath.Dir(contents)
	return filepath.Base(target) == "hush" &&
		filepath.Base(macOS) == "MacOS" &&
		filepath.Base(contents) == "Contents" &&
		filepath.Base(bundle) == "Hush.app"
}

// pathStatus detects the login shell and whether dir resolves there.
func pathStatus(ctx context.Context, home, dir string) PathStatus {
	st := PathStatus{Dir: dir, Shells: []ShellStatus{}}
	shell, _ := backendstart.LoginShell(ctx, runtime.GOOS, home)
	st.Shell = shell
	name, known := shellName(shell)
	st.Known = known
	if !known {
		st.Problem = "The login shell is not fish, zsh or bash, so PATH cannot be fixed automatically."
		if shell != "" {
			st.Problem = fmt.Sprintf("The login shell (%s) is not fish, zsh or bash, so PATH cannot be fixed automatically.", shell)
		}
		return st
	}
	planned, inPath, err := planShellPath(ctx, name, shell, dir, home)
	st.InPath = inPath
	status := ShellStatus{Shell: name, InPath: inPath}
	if err != nil {
		st.Problem = err.Error()
		status.Problem = err.Error()
	} else if !inPath {
		status.File = planned.file
		status.Change = planned.change
	}
	st.Shells = append(st.Shells, status)
	return st
}

// shellName maps a login shell path to the stable name used in JSON.
func shellName(shell string) (string, bool) {
	switch filepath.Base(shell) {
	case "fish":
		return "fish", true
	case "zsh":
		return "zsh", true
	case "bash":
		return "bash", true
	}
	return "", false
}
