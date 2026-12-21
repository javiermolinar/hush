package v2

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
)

func runTrustCmd(t *testing.T, m *Model, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		t.Fatal("expected non-nil command")
	}
	var found bool
	var visit func(tea.Msg)
	visit = func(msg tea.Msg) {
		switch v := msg.(type) {
		case tea.BatchMsg:
			for _, c := range v {
				if c != nil {
					visit(c())
				}
			}
		case workspaceTrustMsg:
			found = true
			m.Update(v)
		}
	}
	visit(cmd())
	if !found {
		t.Fatal("expected workspaceTrustMsg from command")
	}
}

func TestNewLaunchWorkspaceAddedToRailWhenOtherWorkspacesExist(t *testing.T) {
	fb := newFakeBackend()
	m := New(context.Background(), fb, Options{
		CWD:         "/work/brand-new",
		NoSaveTheme: true,
	})
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})

	// Simulate directory load returning threads only from OTHER workspaces.
	m.dirSeq = 1
	m.Update(dirLoadedMsg{
		seq:        1,
		page:       1,
		threads:    fb.threads,
		workspaces: fb.workspaces,
	})

	if len(m.store.Workspaces) != 3 {
		t.Fatalf("expected 3 workspaces (brand-new + waypoint + hush), got %d", len(m.store.Workspaces))
	}
	first := m.store.Workspaces[0]
	if first.Name != "brand-new" || first.CWD != "/work/brand-new" {
		t.Fatalf("expected brand-new launch workspace at index 0, got %+v", first)
	}
	if len(first.Threads) != 0 {
		t.Fatalf("expected brand-new workspace to start with 0 threads, got %d", len(first.Threads))
	}
	if m.store.FocusedWorkspaceID != first.ID || m.store.ExpandedWorkspaceID != first.ID {
		t.Fatalf("expected brand-new focused & expanded (%s), got focused=%q expanded=%q",
			first.ID, m.store.FocusedWorkspaceID, m.store.ExpandedWorkspaceID)
	}
	if m.store.ActiveThreadID.Valid() {
		t.Fatalf("expected no active thread on brand-new workspace, got %q", m.store.ActiveThreadID)
	}

	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "brand-new") || !strings.Contains(view, "no threads") {
		t.Fatalf("expected brand-new workspace and 'no threads' in left rail:\n%s", view)
	}
	headerRow := strings.SplitN(view, "\n", 2)[0]
	if !strings.Contains(headerRow, "New thread") || !strings.Contains(headerRow, "brand-new") {
		t.Fatalf("expected header for New thread + brand-new:\n%s", view)
	}

	// Creating the first thread and refreshing with the backend's canonical git workspace ID
	// must upgrade the synthetic workspace in place without duplicating or reordering it.
	newRow := sdk.ThreadDirectoryRow{
		ID:            "99",
		Title:         "first prompt",
		Status:        "idle",
		LastMessageMS: 9000,
		Checkout:      &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/brand-new", Branch: "main"},
	}
	m.Update(threadCreatedMsg{
		row:         newRow,
		workspaceID: first.ID,
		cwd:         "/work/brand-new",
	})
	rowsWithNew := append([]sdk.ThreadDirectoryRow{newRow}, fb.threads...)
	wsWithNew := append([]*sdk.ThreadWorkspace{{ID: "git:/work/brand-new/.git", Name: "brand-new"}}, fb.workspaces...)
	m.dirSeq++
	m.Update(dirLoadedMsg{
		seq:        m.dirSeq,
		page:       1,
		threads:    rowsWithNew,
		workspaces: wsWithNew,
	})

	if len(m.store.Workspaces) != 3 {
		t.Fatalf("expected synthetic workspace to be replaced without duplication, got %d workspaces", len(m.store.Workspaces))
	}
	if m.store.Workspaces[0].ID != "git:/work/brand-new/.git" {
		t.Fatalf("expected brand-new to keep index 0 after canonical upgrade, got %+v", m.store.Workspaces[0])
	}
	if m.store.FocusedWorkspaceID != "git:/work/brand-new/.git" || m.store.ExpandedWorkspaceID != "git:/work/brand-new/.git" {
		t.Fatalf("expected focused & expanded upgraded to canonical ID, got focused=%q expanded=%q",
			m.store.FocusedWorkspaceID, m.store.ExpandedWorkspaceID)
	}
}

func TestLaunchWorkspacePaginationReplacesSyntheticOnLaterPage(t *testing.T) {
	fb := newFakeBackend()
	m := New(context.Background(), fb, Options{
		CWD:         "/work/older-repo",
		NoSaveTheme: true,
	})
	defer m.Close()

	// Page 1 doesn't contain /work/older-repo yet.
	m.dirSeq = 1
	m.Update(dirLoadedMsg{
		seq:        1,
		page:       1,
		threads:    fb.threads,
		workspaces: fb.workspaces,
		nextCursor: "p2",
	})
	if m.store.ActiveThreadID.Valid() {
		t.Fatalf("page 1 should not switch away from launch workspace, got %q", m.store.ActiveThreadID)
	}
	if m.store.Workspaces[0].Name != "older-repo" {
		t.Fatalf("expected synthetic older-repo at index 0, got %+v", m.store.Workspaces[0])
	}

	// Page 2 delivers an existing thread in /work/older-repo.
	olderRow := sdk.ThreadDirectoryRow{
		ID:            "77",
		Title:         "older work",
		Status:        "done",
		LastMessageMS: 500,
		Checkout:      &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/older-repo"},
	}
	m.Update(dirLoadedMsg{
		seq:        1,
		page:       2,
		threads:    []sdk.ThreadDirectoryRow{olderRow},
		workspaces: []*sdk.ThreadWorkspace{{ID: "git:/work/older-repo/.git", Name: "older-repo"}},
	})
	if m.store.ActiveThreadID.Valid() {
		t.Fatalf("expected page 2 to stay on startup screen instead of auto-selecting thread, got %q", m.store.ActiveThreadID)
	}
	if m.store.Workspaces[0].ID != "git:/work/older-repo/.git" {
		t.Fatalf("expected canonical older-repo at index 0, got %+v", m.store.Workspaces[0])
	}
	if len(m.store.Workspaces[0].Threads) != 1 || m.store.Workspaces[0].Threads[0] != "77" {
		t.Fatalf("expected older-repo workspace to contain thread 77, got %v", m.store.Workspaces[0].Threads)
	}
}

func TestWorkspaceTrustAutoPromptDismissAndManualGrant(t *testing.T) {
	var checks, grants, dismissals int
	opt := &WorkspaceTrustOptions{
		Review: func(_ context.Context, cwd string) (WorkspaceTrustPreview, error) {
			checks++
			if cwd != "/work/a folder" {
				t.Fatalf("checked wrong workspace: %q", cwd)
			}
			return WorkspaceTrustPreview{
				Path:      cwd,
				Trusted:   grants > 0,
				Dismissed: dismissals > 0,
				Decide: func(_ context.Context, grant bool) error {
					if grant {
						grants++
					} else {
						dismissals++
					}
					return nil
				},
			}, nil
		},
	}

	fb := newFakeBackend()
	m := New(context.Background(), fb, Options{
		CWD:            "/work/a folder",
		Fills:          FillOff,
		NoSaveTheme:    true,
		WorkspaceTrust: opt,
	})
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	m.threadView.composer.SetValue("keep this draft")

	// Directory has other workspaces, so /work/a folder is a brand-new workspace.
	// dirLoadedMsg triggers syncWorkspaceTrust automatically.
	m.dirSeq = 1
	_, dirCmd := m.Update(dirLoadedMsg{
		seq:        1,
		page:       1,
		threads:    fb.threads,
		workspaces: fb.workspaces,
	})
	runTrustCmd(t, m, dirCmd)
	if m.Overlay() != OverlayWorkspaceTrust {
		t.Fatalf("expected OverlayWorkspaceTrust, got %v", m.Overlay())
	}

	frame := ansi.Strip(m.View().Content)
	for _, want := range []string{
		"a folder",
		"Trust this workspace?",
		"Tools, file browsing, and Git (whole checkout)",
		`"/work/a folder"`,
		"t trust",
		"n not now",
		"keep this draft",
	} {
		if !strings.Contains(frame, want) {
			t.Fatalf("missing %q in v2 trust prompt:\n%s", want, frame)
		}
	}

	// Enter must NOT grant trust by default.
	_, enterCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if enterCmd != nil || grants != 0 {
		t.Fatalf("Enter must not grant trust: cmd=%v grants=%d", enterCmd, grants)
	}

	// Pressing 'n' dismisses and preserves draft.
	_, dismissCmd := m.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	runTrustCmd(t, m, dismissCmd)
	if m.Overlay() != OverlayNone || dismissals != 1 || checks != 1 || m.threadView.composer.Value() != "keep this draft" {
		t.Fatalf("dismissal mismatch: overlay=%v dismissals=%d checks=%d draft=%q",
			m.Overlay(), dismissals, checks, m.threadView.composer.Value())
	}
	if m.syncWorkspaceTrust() != nil {
		t.Fatal("dismissed workspace should not probe again in same session")
	}

	// Fresh session remembers dismissal and does not auto-prompt.
	m2 := New(context.Background(), fb, Options{
		CWD:            "/work/a folder",
		Fills:          FillOff,
		NoSaveTheme:    true,
		WorkspaceTrust: opt,
	})
	defer m2.Close()
	m2.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	runTrustCmd(t, m2, m2.syncWorkspaceTrust())
	if m2.Overlay() != OverlayNone {
		t.Fatalf("remembered dismissal should not auto-prompt, got overlay %v", m2.Overlay())
	}

	// Manual /trust opens the review dialog and allows granting with 't'.
	_, openCmd := m2.Update(SlashCommandMsg{Command: "/trust", Raw: "/trust"})
	runTrustCmd(t, m2, openCmd)
	if m2.Overlay() != OverlayWorkspaceTrust {
		t.Fatalf("expected OverlayWorkspaceTrust after /trust, got %v", m2.Overlay())
	}
	_ = m2.View() // render so grantVisible becomes true

	_, grantCmd := m2.Update(tea.KeyPressMsg{Code: 't', Text: "t"})
	if grantCmd == nil || grants != 0 {
		t.Fatalf("grant should be scheduled asynchronously, cmd=%v grants=%d", grantCmd, grants)
	}
	savingFrame := ansi.Strip(m2.View().Content)
	if !strings.Contains(savingFrame, "Saving workspace trust") {
		t.Fatalf("expected saving indicator, got:\n%s", savingFrame)
	}
	runTrustCmd(t, m2, grantCmd)
	if grants != 1 || m2.Overlay() != OverlayNone || m2.store.Notice != "Workspace trusted" {
		t.Fatalf("grant settlement failed: grants=%d overlay=%v notice=%q", grants, m2.Overlay(), m2.store.Notice)
	}

	// Fresh session sees trusted workspace and does not auto-prompt.
	m3 := New(context.Background(), fb, Options{
		CWD:            "/work/a folder",
		Fills:          FillOff,
		NoSaveTheme:    true,
		WorkspaceTrust: opt,
	})
	defer m3.Close()
	runTrustCmd(t, m3, m3.syncWorkspaceTrust())
	if m3.Overlay() != OverlayNone {
		t.Fatalf("already trusted workspace should not auto-prompt, got %v", m3.Overlay())
	}
}

func TestWorkspaceTrustSecurityInvariants(t *testing.T) {
	t.Run("tiny terminal hides grant target and escapes RTL control chars", func(t *testing.T) {
		var grants int
		path := "/work/\u202e" + strings.Repeat("segment/", 12) + "project"
		opt := &WorkspaceTrustOptions{
			Review: func(context.Context, string) (WorkspaceTrustPreview, error) {
				return WorkspaceTrustPreview{
					Path: path,
					Decide: func(_ context.Context, grant bool) error {
						if grant {
							grants++
						}
						return nil
					},
				}, nil
			},
		}
		m := New(context.Background(), nil, Options{
			CWD:            path,
			Fills:          FillOff,
			NoSaveTheme:    true,
			WorkspaceTrust: opt,
		})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 36, Height: 10})
		runTrustCmd(t, m, m.syncWorkspaceTrust())
		if m.Overlay() != OverlayWorkspaceTrust {
			t.Fatalf("expected trust overlay, got %v", m.Overlay())
		}
		_ = m.View()
		_, cmd := m.Update(tea.KeyPressMsg{Code: 't', Text: "t"})
		if cmd != nil || grants != 0 {
			t.Fatal("grant must be blocked when full path/consequence does not fit")
		}

		// Resize to generous dimensions: escaped RTL codepoint visible and grant enabled.
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
		wide := ansi.Strip(m.View().Content)
		if !strings.Contains(wide, `\u202e`) {
			t.Fatalf("expected escaped RTL override in path:\n%s", wide)
		}
		_, grantCmd := m.Update(tea.KeyPressMsg{Code: 't', Text: "t"})
		if grantCmd == nil {
			t.Fatal("expected grant to work once full path fits")
		}
	})

	t.Run("does not steal focus from open overlay and detects workspace change", func(t *testing.T) {
		var grants int
		opt := &WorkspaceTrustOptions{
			Review: func(_ context.Context, cwd string) (WorkspaceTrustPreview, error) {
				return WorkspaceTrustPreview{
					Path: cwd,
					Decide: func(_ context.Context, grant bool) error {
						if grant {
							grants++
						}
						return nil
					},
				}, nil
			},
		}
		fb := newFakeBackend()
		m := New(context.Background(), fb, Options{
			CWD:            "/work/brand-new",
			Fills:          FillOff,
			NoSaveTheme:    true,
			WorkspaceTrust: opt,
		})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
		cmd := m.syncWorkspaceTrust()
		m.overlay.OpenPalette()
		runTrustCmd(t, m, cmd)
		if m.Overlay() != OverlayPalette {
			t.Fatalf("auto trust stole focus from palette: %v", m.Overlay())
		}

		// Closing the palette reveals the pending trust prompt.
		m.Update(CloseOverlayMsg{})
		if m.Overlay() != OverlayWorkspaceTrust {
			t.Fatalf("expected pending trust prompt after closing palette, got %v", m.Overlay())
		}
		_ = m.View()

		// Switch workspace underneath: 't' must refuse and explain.
		m.store.ApplyDirectory(fb.threads, fb.workspaces, m.now)
		m.store.SetActiveThread("1")
		_, grantCmd := m.Update(tea.KeyPressMsg{Code: 't', Text: "t"})
		if grantCmd != nil || grants != 0 || m.overlay.trust.notice == "" {
			t.Fatalf("stale workspace allowed grant or omitted notice: cmd=%v grants=%d notice=%q",
				grantCmd, grants, m.overlay.trust.notice)
		}
	})

	t.Run("explicit ThreadID waits for observed thread CWD", func(t *testing.T) {
		var checked string
		opt := &WorkspaceTrustOptions{
			Review: func(_ context.Context, cwd string) (WorkspaceTrustPreview, error) {
				checked = cwd
				return WorkspaceTrustPreview{Path: cwd, Trusted: true}, nil
			},
		}
		m := New(context.Background(), nil, Options{
			ThreadID:       "1",
			CWD:            "/work/client-cwd",
			NoSaveTheme:    true,
			WorkspaceTrust: opt,
		})
		defer m.Close()
		if cmd := m.syncWorkspaceTrust(); cmd != nil {
			t.Fatal("must wait for actual thread CWD, not initial client CWD")
		}
		m.store.ActiveThreadID = "1"
		m.store.ActiveState = &sdk.State{
			Thread: sdk.Thread{ID: "1"},
			Agent:  sdk.Agent{CWD: "/work/actual-thread-cwd"},
		}
		runTrustCmd(t, m, m.syncWorkspaceTrust())
		if checked != "/work/actual-thread-cwd" {
			t.Fatalf("probed %q, want /work/actual-thread-cwd", checked)
		}
	})

	t.Run("attached client gets backend host instructions and no auto prompt", func(t *testing.T) {
		m := New(context.Background(), nil, Options{
			CWD:            "/work/client-only",
			Fills:          FillOff,
			NoSaveTheme:    true,
			WorkspaceTrust: &WorkspaceTrustOptions{},
		})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
		if m.syncWorkspaceTrust() != nil {
			t.Fatal("attached client should not auto-probe")
		}
		m.store.ActiveThreadID = "1"
		m.store.ActiveState = &sdk.State{
			Thread: sdk.Thread{ID: "1"},
			Agent:  sdk.Agent{CWD: "/work/remote-repo"},
		}
		m.Update(SlashCommandMsg{Command: "/trust", Raw: "/trust"})
		if m.Overlay() != OverlayWorkspaceTrust {
			t.Fatalf("expected trust instructions overlay, got %v", m.Overlay())
		}
		frame := ansi.Strip(m.View().Content)
		for _, want := range []string{"On the backend host, run:", "hush trust grant --cwd PATH", `PATH = "/work/remote-repo"`} {
			if !strings.Contains(frame, want) {
				t.Fatalf("missing %q in attached trust instructions:\n%s", want, frame)
			}
		}
		if _, cmd := m.Update(tea.KeyPressMsg{Code: 't', Text: "t"}); cmd != nil {
			t.Fatal("attached client must not allow local grant")
		}
	})

	t.Run("git diff trust denial shows needs trust badge on status rule", func(t *testing.T) {
		m := New(context.Background(), nil, Options{
			CWD:         "/work/untrusted",
			Fills:       FillOff,
			NoSaveTheme: true,
		})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
		m.store.ApplyGitDiff(sdk.GitDiffUpdate{
			Err: &sdk.ServerError{
				Code:    "invalid_request",
				Message: "Workspace is not trusted by Hush. Run 'hush trust grant --cwd PATH' on the backend host.",
			},
		})
		frame := ansi.Strip(m.View().Content)
		if !strings.Contains(frame, "± needs trust") {
			t.Fatalf("expected '± needs trust' badge in status rule:\n%s", frame)
		}
	})
}
