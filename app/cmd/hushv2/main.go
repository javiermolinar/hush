package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/javiermolinar/hush/app/internal/backendstart"
	"github.com/javiermolinar/hush/sdk"
	tuiv2 "github.com/javiermolinar/hush/tui/v2"
	"github.com/spf13/pflag"
)

func main() {
	var (
		socket           string
		bundle           string
		threadID         string
		themeOpt         string
		fillsOpt         string
		imagesOpt        string
		railKey          string
		sortAttention    bool
		plusSelectedOnly bool
		autoOpenRunning  bool
		stripPlanAlways  bool
	)
	flags := pflag.NewFlagSet("hushv2", pflag.ContinueOnError)
	flags.StringVar(&socket, "socket", "", "Attach to an existing Hush backend Unix socket")
	flags.StringVar(&bundle, "backend", "", "Path to a Hush backend bundle")
	flags.StringVarP(&threadID, "thread", "t", "", "Open a specific durable thread ID")
	flags.StringVar(&themeOpt, "theme", "", "Theme name override (e.g. panther, gruvbox, terminal)")
	flags.StringVar(&fillsOpt, "fills", "", "Background fills mode: auto, on, or off")
	flags.StringVar(&imagesOpt, "images", "auto", "Inline image mode: auto, kitty, blocks, or none")
	flags.StringVar(&railKey, "rail-key", "tab", "Key on empty composer to focus the left rail")
	flags.BoolVar(&sortAttention, "sort-attention", false, "Sort workspaces by attention urgency instead of fixed order")
	flags.BoolVar(&plusSelectedOnly, "plus-selected-only", false, "Show '+' new-thread affordance only on the selected rail row")
	flags.BoolVar(&autoOpenRunning, "auto-open-running", false, "Auto-open Plans/Agents rail sections when one starts running")
	flags.BoolVar(&stripPlanAlways, "strip-plan-always", false, "Always show an open plan on narrow strip line 2 even when idle")

	if err := flags.Parse(os.Args[1:]); err != nil {
		if err == pflag.ErrHelp {
			os.Exit(0)
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	var initialThread sdk.ID
	if threadID != "" {
		initialThread = sdk.ID(threadID)
		if !initialThread.Valid() {
			fmt.Fprintf(os.Stderr, "invalid thread ID %q\n", threadID)
			os.Exit(2)
		}
	}

	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()

	caps := map[string][]uint64{
		"modelCatalog":        {sdk.ModelCatalogDraftVersion, sdk.ModelCatalogSearchVersion, sdk.ModelCatalogVersion},
		"intro":               {sdk.IntroActionsVersion, sdk.IntroVersion},
		"threadDirectory":     {sdk.ThreadManagementVersion, sdk.ThreadDirectoryVersion},
		"threadWorkspace":     {sdk.ThreadWorkspaceSearchVersion, sdk.ThreadWorkspaceVersion},
		"images":              {sdk.ImagesVersion},
		"nativeStop":          {sdk.NativeStopVersion},
		"schedules":           {sdk.SchedulesVersion},
		"plan":                {sdk.PlanVersion},
		"checkpoints":         {sdk.CheckpointsVersion},
		"gitDiff":             {sdk.GitDiffLaunchVersion, sdk.GitDiffVersion},
		"gitDiffWatch":        {sdk.GitDiffWatchVersion},
		"settings":            {sdk.SettingsVersion},
		"workspaceFiles":      {sdk.WorkspaceFileProjectPathsVersion, sdk.WorkspaceFileSearchVersion, sdk.WorkspaceFilesVersion},
		"workspaceScopeWatch": {sdk.WorkspaceScopeWatchVersion},
		"workspaceSkills":     {sdk.WorkspaceSkillDraftVersion, sdk.WorkspaceSkillsVersion},
		"loadedContext":       {sdk.LoadedContextAgentsVersion, sdk.LoadedContextVersion},
		"subagents":           {sdk.SubagentOverviewVersion},
	}

	target := backendstart.Options{
		Socket:           socket,
		Bundle:           bundle,
		RequireWorkTrust: true,
	}
	client, err := backendstart.NewClient(ctx, target, sdk.ClientOptions{Capabilities: caps})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer client.Close()

	m := tuiv2.New(ctx, client, tuiv2.Options{
		ThreadID:                  initialThread,
		CWD:                       cwd,
		ThemeName:                 themeOpt,
		Fills:                     tuiv2.FillMode(fillsOpt),
		ImageMode:                 imagesOpt,
		RailKey:                   railKey,
		SortWorkspacesByAttention: sortAttention,
		PlusSelectedOnly:          plusSelectedOnly,
		AutoOpenRunningSections:   autoOpenRunning,
		StripPlanAlways:           stripPlanAlways,
	})
	if err := m.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if socket == "" && os.Getenv("HUSH_SOCKET") == "" {
		backendstart.ReportServiceAfterExit(ctx, os.Stderr)
	}
}
