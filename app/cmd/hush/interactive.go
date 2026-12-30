package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/javiermolinar/hush/app/internal/authproviders"
	"github.com/javiermolinar/hush/app/internal/backendstart"
	"github.com/javiermolinar/hush/app/internal/headless"
	"github.com/javiermolinar/hush/app/internal/pane"
	"github.com/javiermolinar/hush/app/internal/upgrade"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui"
	"github.com/javiermolinar/hush/tui/examples/inbox"
	"github.com/javiermolinar/hush/tui/extension"
	tuiv2 "github.com/javiermolinar/hush/tui/v2"
	"golang.org/x/term"
)

func introStatePath() string {
	path := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(path) {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		path = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(path, "hush", "intro")
}

func runInteractive(ctx context.Context, o headless.InteractiveOptions) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	local := o.Socket == "" && os.Getenv("HUSH_SOCKET") == ""
	if o.Local != nil {
		local = *o.Local
	}
	caps := map[string][]uint64{
		"modelCatalog": {sdk.ModelCatalogDraftVersion, sdk.ModelCatalogSearchVersion, sdk.ModelCatalogVersion}, "intro": {sdk.IntroActionsVersion, sdk.IntroVersion},
		"threadDirectory": {sdk.ThreadManagementVersion, sdk.ThreadDirectoryVersion}, "threadWorkspace": {sdk.ThreadWorkspaceSearchVersion, sdk.ThreadWorkspaceVersion},
		"images": {sdk.ImagesVersion}, "nativeStop": {sdk.NativeStopVersion}, "schedules": {sdk.SchedulesVersion}, "plan": {sdk.PlanVersion},
		"checkpoints": {sdk.CheckpointsVersion}, "gitDiff": {sdk.GitDiffLaunchVersion, sdk.GitDiffVersion}, "settings": {sdk.SettingsVersion},
		"workspaceFiles":      {sdk.WorkspaceFileProjectPathsVersion, sdk.WorkspaceFileSearchVersion, sdk.WorkspaceFilesVersion},
		"workspaceScopeWatch": {sdk.WorkspaceScopeWatchVersion}, "gitDiffWatch": {sdk.GitDiffWatchVersion},
		"workspaceSkills": {sdk.WorkspaceSkillDraftVersion, sdk.WorkspaceSkillsVersion}, "loadedContext": {sdk.LoadedContextAgentsVersion, sdk.LoadedContextVersion},
	}
	caps["clientEnvironment"] = []uint64{sdk.ClientEnvironmentVersion}
	caps["subagents"] = []uint64{sdk.SubagentOverviewVersion}
	target := backendstart.Options{Socket: o.Socket, Bundle: o.Bundle, AttachOnly: o.PaneEpoch != "", RequireWorkTrust: true}
	clientOptions := sdk.ClientOptions{Capabilities: caps, ExpectedEpoch: o.PaneEpoch}
	var adapter pane.Adapter
	var executable string
	var tabs *tui.ThreadTabs
	var v2Tabs *tuiv2.ThreadTabs
	environment := detectClientEnvironment(ctx)
	if term.IsTerminal(int(os.Stdin.Fd())) {
		adapter = pane.Detect(ctx)
		if adapter != nil {
			executable, _ = os.Executable()
		}
		var openTab func(context.Context, sdk.ID, bool) pane.Outcome
		if o.V2 {
			v2Tabs = tuiv2.NewThreadTabs()
			openTab = func(ctx context.Context, id sdk.ID, focus bool) pane.Outcome {
				open := v2Tabs.Open
				if focus {
					open = v2Tabs.Focus
				}
				err := open(ctx, id)
				switch {
				case err == nil:
					return pane.Confirmed
				case errors.Is(err, tuiv2.ErrPaneOpenUnknown):
					return pane.Unknown
				default:
					return pane.Rejected
				}
			}
		} else {
			tabs = tui.NewThreadTabs()
			openTab = func(ctx context.Context, id sdk.ID, focus bool) pane.Outcome {
				open := tabs.Open
				if focus {
					open = tabs.Focus
				}
				err := open(ctx, id)
				switch {
				case err == nil:
					return pane.Confirmed
				case errors.Is(err, tui.ErrPaneOpenUnknown):
					return pane.Unknown
				default:
					return pane.Rejected
				}
			}
		}
		clientOptions.NewPaneHandler = func() sdk.PaneHandler { return pane.NewThreadHandler(adapter, executable, openTab) }
	}
	client, err := backendstart.NewClient(ctx, target, clientOptions)
	if err != nil {
		return err
	}
	defer client.Close()
	if o.PaneEpoch != "" {
		attach, cancel := context.WithTimeout(ctx, 5*time.Second)
		if o.Thread.Valid() {
			_, err = client.Hello(attach)
		} else {
			var thread sdk.Thread
			thread, err = client.NewThread(attach, sdk.NewThread{CWD: cwd})
			o.Thread = thread.ID
		}
		cancel()
		if err != nil {
			return err
		}
	}
	views := newPaneWorkflows(adapter, client, executable)
	var updateNotice string
	if o.Socket == "" && os.Getenv("HUSH_SOCKET") == "" {
		var stale bool
		updateNotice, stale = upgrade.CachedNotice()
		if stale {
			upgrade.RefreshCacheBackground(ctx)
		}
	}
	if o.V2 {
		v2Options := tuiv2.Options{
			ThreadID:              o.Thread,
			CWD:                   cwd,
			WorkspaceLocal:        local,
			ThemeName:             o.Theme,
			Fills:                 tuiv2.FillMode(o.Fills),
			ImageMode:             o.Images,
			ReducedMotion:         !o.Motion,
			WorkspaceTrust:        workspaceTrustOptionsV2(o),
			ProviderLogin:         localProviderLoginV2(o),
			ClientEnvironment:     environment,
			PaneCommands:          adapter != nil,
			PaneCommandsAvailable: client.PaneCommandsAvailable,
			ThreadTabs:            v2Tabs,
			UpdateNotice:          updateNotice,
		}
		if views != nil {
			v2Options.RunInPane = func(ctx context.Context, thread sdk.ID, command, lang string) error {
				return views.runCommand(ctx, thread, command, lang, tuiv2.ErrPaneOpenUnknown)
			}
		}
		m := tuiv2.New(ctx, client, v2Options)
		err = m.Run()
		if err == nil && o.Socket == "" && os.Getenv("HUSH_SOCKET") == "" {
			backendstart.ReportServiceAfterExit(ctx, os.Stderr)
		}
		return err
	}
	options := tui.Options{
		ThreadID: o.Thread, NewThread: sdk.NewThread{CWD: cwd}, WorkspaceLocal: local,
		Fills: tui.FillMode(o.Fills), Images: tui.ImageMode(o.Images), ThemeName: o.Theme,
		ReducedMotion: !o.Motion, CustomModels: true,
		Extensions:            []extension.Registration{inbox.New()},
		ProviderLogin:         localProviderLogin(o),
		WorkspaceTrust:        workspaceTrustOptions(o),
		Intro:                 &tui.IntroOptions{StatePath: introStatePath()},
		ClientEnvironment:     environment,
		PaneCommands:          adapter != nil,
		PaneCommandsAvailable: client.PaneCommandsAvailable,
		ThreadTabs:            tabs,
	}
	if views != nil {
		options.OpenThreadPane = views.openThread
	}
	m, err := tui.New(ctx, client, options)
	if err != nil {
		return err
	}
	err = m.Run()
	if err == nil && o.Socket == "" && os.Getenv("HUSH_SOCKET") == "" {
		backendstart.ReportServiceAfterExit(ctx, os.Stderr)
	}
	return err
}

func localProviderLoginV2(o headless.InteractiveOptions) *tuiv2.ProviderLoginOptions {
	login := localProviderLogin(o)
	if login == nil {
		return nil
	}
	choices := make([]tuiv2.ProviderLoginChoice, 0, len(login.Providers))
	for _, p := range login.Providers {
		choices = append(choices, tuiv2.ProviderLoginChoice{ID: p.ID, Label: p.Label, Description: p.Description})
	}
	return &tuiv2.ProviderLoginOptions{
		Providers: choices,
		Command:   login.Command,
	}
}

func localProviderLogin(o headless.InteractiveOptions) *tui.ProviderLoginOptions {
	if o.Socket != "" || os.Getenv("HUSH_SOCKET") != "" {
		return nil
	}
	var choices []extension.Choice
	for _, p := range authproviders.All() {
		choices = append(choices, extension.Choice{ID: p.ID, Label: p.Label, Description: p.Description})
	}
	return &tui.ProviderLoginOptions{
		Providers: choices,
		Command: func(ctx context.Context, provider string) (*exec.Cmd, error) {
			if _, ok := authproviders.Lookup(provider); !ok {
				return nil, errors.New("unsupported sign-in provider")
			}
			exe, err := os.Executable()
			if err != nil {
				return nil, err
			}
			args := []string{"auth", "login"}
			if provider != authproviders.Default {
				args = append(args, provider)
			}
			if o.Bundle != "" {
				args = append(args, "--backend", o.Bundle)
			}
			cmd := exec.CommandContext(ctx, exe, args...)
			// Let the child cancel the auth flow and restore the tty before it exits.
			cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
			cmd.WaitDelay = 5 * time.Second
			return cmd, nil
		},
	}
}
