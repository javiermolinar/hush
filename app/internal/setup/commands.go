package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/javiermolinar/hush/app/internal/backendstart"
)

// Action is one subcommand of `hush setup`.
const (
	ActionStatus  = "status"
	ActionCLI     = "cli"
	ActionPath    = "path"
	ActionService = "service"
	ActionAll     = "all"
)

// Options is what `hush setup` accepts. It is local-profile only: no socket
// and no profile selector. Every action prints one JSON object, so --json asks
// for the same shape on status that the other actions always produce.
type Options struct {
	Action string
	DryRun bool
	Bundle string // only for service/all: a development backend bundle
}

// Run executes one setup action. It returns a *Error with a stable code for
// expected failures, so a frontend can show its own wording.
func Run(ctx context.Context, opts Options, out, stderr io.Writer) error {
	if opts.Action != ActionStatus && opts.Action != ActionCLI && opts.Action != ActionPath &&
		opts.Action != ActionService && opts.Action != ActionAll {
		return failure(CodeBadArguments, "use setup status, cli, path, service, or all")
	}
	if opts.DryRun && opts.Action != ActionPath && opts.Action != ActionCLI && opts.Action != ActionAll {
		return failure(CodeBadArguments, "--dry-run applies to setup path, cli, or all")
	}
	if opts.Bundle != "" && opts.Action != ActionService && opts.Action != ActionAll {
		return failure(CodeBadArguments, "--backend applies only to setup service or setup all")
	}
	if runtime.GOOS != "darwin" {
		return failure(CodeUnsupportedPlatform, "hush setup supports macOS only")
	}
	if !opts.DryRun && (opts.Action == ActionCLI || opts.Action == ActionService || opts.Action == ActionAll) {
		if err := checkAppLocation(appStatus()); err != nil {
			return err
		}
	}
	switch opts.Action {
	case ActionStatus:
		return statusCommand(ctx, out)
	case ActionCLI:
		result, err := cliCommand(opts.DryRun)
		if err != nil {
			return err
		}
		return encode(out, result)
	case ActionPath:
		result, err := pathCommand(ctx, opts.DryRun)
		if err != nil {
			return err
		}
		return encode(out, result)
	case ActionService:
		result, err := serviceCommand(ctx, opts, stderr)
		if err != nil {
			return err
		}
		return encode(out, result)
	case ActionAll:
		return allCommand(ctx, opts, out, stderr)
	}
	return nil
}

func statusCommand(ctx context.Context, out io.Writer) error {
	st, err := StatusOf(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(st)
}

// Result is the JSON one setup step prints on success. The wizard re-reads
// `setup status --json` after each step; this is for scripts and logs.
type Result struct {
	Step    string   `json:"step"`
	Changed bool     `json:"changed"`
	DryRun  bool     `json:"dryRun,omitempty"`
	Link    string   `json:"link,omitempty"`
	File    string   `json:"file,omitempty"`
	Change  string   `json:"change,omitempty"`
	Backup  string   `json:"backup,omitempty"`
	Shells  []string `json:"shells,omitempty"`
	Adopted bool     `json:"adopted,omitempty"`
	Service string   `json:"service,omitempty"`
	Stopped string   `json:"stopped,omitempty"`
}

func checkAppLocation(st AppStatus) error {
	if st.InApplications {
		return nil
	}
	code := CodeAppNotInApplications
	if st.OnImage {
		code = CodeAppOnImage
	} else if st.Translocated {
		code = CodeAppTranslocated
	}
	message := st.Fix
	if message == "" {
		message = st.Problem
	}
	if message == "" {
		message = "move Hush.app to Applications before installing the CLI or background service"
	}
	return failure(code, "%s", message)
}

// cliCommand links ~/.local/bin/hush to this executable. It replaces recognized
// Hush installations but never replaces an unrelated command.
func cliCommand(dryRun bool) (Result, error) {
	home, err := homeDir()
	if err != nil {
		return Result{}, err
	}
	dir := filepath.Join(home, ".local", "bin")
	link := filepath.Join(dir, "hush")
	exe, err := executablePath()
	if err != nil {
		return Result{}, failure(CodeForeignCommand, "could not locate the running hush executable: %v", err)
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	st := cliStatus(dir)
	result := Result{Step: ActionCLI, Link: link, DryRun: dryRun}
	if filepath.Clean(exe) == filepath.Clean(link) {
		return Result{}, failure(CodeSelfLink, "%s is the running executable; run setup from Hush.app instead of replacing it with a link to itself", link)
	}
	if st.PointsHere {
		return result, nil
	}
	if st.Exists && !st.PointsHere && !st.Replaceable {
		return Result{}, failure(CodeForeignCommand, "%s already exists and is not a link to this app; it was not replaced", link)
	}
	result.Change = "ln -sf " + exe + " " + link
	if dryRun {
		result.Changed = true
		return result, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Result{}, failure(CodeNotWritable, "could not create %s: %v", dir, err)
	}
	// Write the link beside the target and rename over it, so a partial link
	// is never left behind.
	tmp := filepath.Join(dir, fmt.Sprintf(".hush-%d.tmp", os.Getpid()))
	_ = os.Remove(tmp)
	if err := os.Symlink(exe, tmp); err != nil {
		return Result{}, failure(CodeNotWritable, "could not create %s: %v", tmp, err)
	}
	if err := os.Rename(tmp, link); err != nil {
		_ = os.Remove(tmp)
		return Result{}, failure(CodeNotWritable, "could not create %s: %v", link, err)
	}
	result.Changed = true
	return result, nil
}

// pathCommand makes the ~/.local/bin directory resolvable in the login shell.
func pathCommand(ctx context.Context, dryRun bool) (Result, error) {
	home, err := homeDir()
	if err != nil {
		return Result{}, err
	}
	dir := filepath.Join(home, ".local", "bin")
	shell, _ := backendstart.LoginShell(ctx, runtime.GOOS, home)
	name, known := shellName(shell)
	if !known {
		return Result{}, failure(CodeUnsupportedShell, "the login shell (%s) is not fish, zsh or bash; add %s to PATH yourself", shell, dir)
	}
	plan, inPath, err := planShellPath(ctx, name, shell, dir, home)
	if err != nil {
		return Result{}, err
	}
	result := Result{Step: ActionPath, DryRun: dryRun, Shells: []string{name}, File: plan.file, Change: plan.change}
	if inPath {
		return result, nil
	}
	if dryRun {
		result.Changed = true
		return result, nil
	}
	changed, backup, err := applyPlan(plan)
	if err != nil {
		return Result{}, err
	}
	result.Changed, result.Backup = changed, backup
	return result, nil
}

// serviceCommand installs or repairs the service and waits until the backend
// is running. Current services are resumed or restarted in place; partial or
// stale installations retain their claim while their definition is repaired.
func serviceCommand(ctx context.Context, opts Options, stderr io.Writer) (Result, error) {
	info, err := backendstart.ServiceState(ctx)
	if err != nil {
		return Result{}, failure(CodeServiceStatus, "could not read the service state: %v", err)
	}
	if info.Installed && info.Status.State == "running" {
		return Result{Step: ActionService, Service: info.Status.State}, nil
	}
	action := "install"
	if info.Installed {
		action = "restart"
		if info.Status.State == "paused" {
			action = "resume"
		}
	}
	before, socket := false, ""
	if action == "install" && !info.Claimed {
		before, socket, err = backendstart.Standalone(ctx)
		if err != nil {
			return Result{}, failure(CodeBackendNotReady, "%s", err.Error())
		}
	}
	var sink strings.Builder
	if err := backendstart.Service(ctx, action, opts.Bundle, &sink, stderr); err != nil {
		code := CodeServiceInstall
		if errors.Is(err, backendstart.ErrServiceInstalled) {
			code = CodeServiceBusy
		}
		return Result{}, failure(code, "%s", err.Error())
	}
	result := Result{Step: ActionService, Changed: true, Adopted: before, Stopped: socket}
	ready, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		info, err = backendstart.ServiceState(ready)
		if err != nil {
			return Result{}, failure(CodeServiceInstall, "could not confirm the service state: %v", err)
		}
		result.Service = info.Status.State
		if info.Installed && info.Status.State == "running" {
			return result, nil
		}
		select {
		case <-ready.Done():
			return Result{}, failure(CodeServiceInstall, "the service did not become ready; check 'hush service status'")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// allCommand runs cli, path and service in that order, stopping at the first
// failure. Dry-run prints every step's plan without writing.
func allCommand(ctx context.Context, opts Options, out, stderr io.Writer) error {
	var results []Result
	cli, err := cliCommand(opts.DryRun)
	if err != nil {
		return err
	}
	results = append(results, cli)
	path, err := pathCommand(ctx, opts.DryRun)
	if err != nil {
		return err
	}
	results = append(results, path)
	if opts.DryRun {
		// Report the service step's disposition too, without installing.
		info, err := backendstart.ServiceState(ctx)
		if err != nil {
			return failure(CodeServiceInstall, "could not read the service state: %v", err)
		}
		service := Result{Step: ActionService, DryRun: true, Service: info.Status.State}
		if !info.Installed {
			service.Changed = true
			service.Change = "hush service install"
		} else if info.Status.State != "running" {
			service.Changed = true
			service.Change = "hush service restart"
			if info.Status.State == "paused" {
				service.Change = "hush service resume"
			}
		}
		results = append(results, service)
		return encode(out, map[string]any{"steps": results, "dryRun": true})
	}
	for _, result := range results {
		if err := encode(out, result); err != nil {
			return err
		}
	}
	service, err := serviceCommand(ctx, opts, stderr)
	if err != nil {
		return err
	}
	return encode(out, service)
}

func encode(out io.Writer, value any) error {
	return json.NewEncoder(out).Encode(value)
}

// Describe maps a setup error code to a readable message for a frontend. The
// message in Error is already readable; this exists so Swift does not have to
// pattern-match English at all.
func Describe(err error) (code, message string) {
	var setupErr *Error
	if errors.As(err, &setupErr) {
		return setupErr.Code, setupErr.Message
	}
	if err == nil {
		return "", ""
	}
	return CodeBadArguments, err.Error()
}
