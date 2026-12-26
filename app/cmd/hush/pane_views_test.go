package main

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/javiermolinar/hush/app/internal/pane"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui"
)

type paneViewHost struct {
	id        sdk.ID
	attach    sdk.PaneAttachment
	workspace sdk.PaneDirectory
	err       error
}

func (h *paneViewHost) PaneWorkspace(_ context.Context, id sdk.ID) (sdk.PaneAttachment, sdk.PaneDirectory, error) {
	h.id = id
	return h.attach, h.workspace, h.err
}

type paneViewAdapter struct {
	pane.Adapter
	requests []pane.OpenRequest
	result   pane.Result[pane.Ref]
}

func (a *paneViewAdapter) Open(_ context.Context, r pane.OpenRequest) pane.Result[pane.Ref] {
	a.requests = append(a.requests, r)
	return a.result
}

func TestPaneViewsUseExactAttachOnlyTargets(t *testing.T) {
	host := &paneViewHost{attach: sdk.PaneAttachment{Socket: "/fixture/sock with spaces", Epoch: "pinned-backend"},
		workspace: sdk.PaneDirectory{Dir: "/repo/worktree", Directory: sdk.PaneFileIdentity{Device: "1", Inode: "2", Birth: "3"}}}
	adapter := &paneViewAdapter{result: pane.Confirm(pane.NewScope().Ref("new"))}
	p := &paneWorkflows{host: host, adapter: adapter, exe: "/local/hush"}
	if err := p.openThread(t.Context(), "7"); err != nil {
		t.Fatal(err)
	}
	if got := adapter.requests[0]; got.Dir != host.workspace.Dir || got.Directory == nil || *got.Directory != host.workspace.Directory || host.id != "7" {
		t.Fatalf("fresh pane used wrong directory or source: %+v, %s", got, host.id)
	}
	got := adapter.requests[0]
	args := []string{"--local", "--socket", host.attach.Socket, "--pane-epoch", host.attach.Epoch}
	if got.Placement != pane.Right || got.Launch.Mode != pane.LaunchArgv || got.Launch.Program != p.exe || !slices.Equal(got.Launch.Args, args) {
		t.Fatalf("unexpected view launch: %+v", got)
	}
	adapter.result = pane.Uncertain[pane.Ref](errors.New("lost native reply"))
	if err := p.openThread(t.Context(), "7"); !errors.Is(err, tui.ErrPaneOpenUnknown) || len(adapter.requests) != 2 {
		t.Fatalf("placement was retried or reported as definite: %v, %d", err, len(adapter.requests))
	}
	host.err = sdk.ErrPaneUnavailable
	if err := p.openThread(t.Context(), "7"); !errors.Is(err, sdk.ErrPaneUnavailable) || len(adapter.requests) != 2 {
		t.Fatal("unavailable backend caused an effect")
	}
}

func TestPaneWorkflowsRunCommand(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	host := &paneViewHost{
		attach:    sdk.PaneAttachment{Socket: "/fixture/sock", Epoch: "pinned-backend"},
		workspace: sdk.PaneDirectory{Dir: "/repo/worktree", Directory: sdk.PaneFileIdentity{Device: "1", Inode: "2", Birth: "3"}},
	}
	adapter := &paneViewAdapter{result: pane.Confirm(pane.NewScope().Ref("new"))}
	p := &paneWorkflows{host: host, adapter: adapter, exe: "/local/hush"}
	customUnknown := errors.New("custom unknown")

	if err := p.runCommand(t.Context(), "7", "echo hi\ngo test ./...", "sh", customUnknown); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(adapter.requests) != 1 || host.id != "7" {
		t.Fatalf("expected 1 open request for thread 7, got %d (%q)", len(adapter.requests), host.id)
	}
	got := adapter.requests[0]
	wantLaunch, err := pane.CommandTerminalLaunch("echo hi\ngo test ./...", "sh")
	if err != nil {
		t.Fatal(err)
	}
	if got.Placement != pane.Right || got.Dir != host.workspace.Dir || got.Directory == nil || *got.Directory != host.workspace.Directory {
		t.Fatalf("wrong placement or directory: %+v", got)
	}
	if got.Launch.Mode != wantLaunch.Mode || got.Launch.Program != wantLaunch.Program || !slices.Equal(got.Launch.Args, wantLaunch.Args) {
		t.Fatalf("unexpected launch: got %+v want %+v", got.Launch, wantLaunch)
	}

	// Rejected outcome returns an error.
	adapter.result = pane.Reject[pane.Ref](errors.New("refused"))
	if err := p.runCommand(t.Context(), "7", "echo hi", "sh", customUnknown); err == nil || errors.Is(err, customUnknown) {
		t.Fatalf("expected rejection error, got %v", err)
	}

	// Uncertain outcome returns the caller's unknown sentinel without retrying.
	adapter.result = pane.Uncertain[pane.Ref](errors.New("lost reply"))
	if err := p.runCommand(t.Context(), "7", "echo hi", "sh", customUnknown); !errors.Is(err, customUnknown) || len(adapter.requests) != 3 {
		t.Fatalf("expected customUnknown without retry, got err=%v requests=%d", err, len(adapter.requests))
	}

	// Unsupported shell language fails before contacting backend or adapter.
	if err := p.runCommand(t.Context(), "7", "func main() {}", "go", customUnknown); err == nil || len(adapter.requests) != 3 {
		t.Fatalf("unsupported shell caused an effect: err=%v requests=%d", err, len(adapter.requests))
	}

	// Invalid inputs fail before contacting the backend or adapter.
	for _, tc := range []struct {
		name   string
		thread sdk.ID
		cmd    string
	}{
		{"invalid thread", "", "echo hi"},
		{"empty command", "7", "   \n\t "},
		{"NUL byte", "7", "echo \x00 hi"},
	} {
		if err := p.runCommand(t.Context(), tc.thread, tc.cmd, "sh", customUnknown); !errors.Is(err, sdk.ErrProtocol) || len(adapter.requests) != 3 {
			t.Fatalf("%s: got err=%v requests=%d", tc.name, err, len(adapter.requests))
		}
	}

	// Unavailable backend fails before contacting adapter.
	host.err = sdk.ErrPaneUnavailable
	if err := p.runCommand(t.Context(), "7", "echo hi", "sh", customUnknown); !errors.Is(err, sdk.ErrPaneUnavailable) || len(adapter.requests) != 3 {
		t.Fatalf("unavailable backend caused an effect: err=%v requests=%d", err, len(adapter.requests))
	}
}
