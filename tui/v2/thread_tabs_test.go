package v2

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/sdk"
)

func TestSubmitIncludesPaneControlAndClientEnvironment(t *testing.T) {
	fb := newFakeBackend()
	env := sdk.ClientEnvironment{OS: "macos", Terminal: "ghostty", Multiplexer: "rex", Shell: "zsh"}
	m := New(context.Background(), fb, Options{
		CWD:               "/work/waypoint",
		ClientEnvironment: env,
		NoSaveTheme:       true,
	})
	defer m.Close()

	m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	m.store.SetActiveThread("1")

	_, cmd := m.Update(SubmitPromptMsg{ThreadID: "1", Text: "open a pane on the right"})
	if cmd == nil {
		t.Fatal("expected submit cmd")
	}
	res := cmd()
	if sr, ok := res.(submitResultMsg); !ok || sr.err != nil {
		t.Fatalf("unexpected submit result: %#v", res)
	}
	if len(fb.submitted) != 1 {
		t.Fatalf("expected 1 submission, got %d", len(fb.submitted))
	}
	in := fb.submitted[0]
	if !in.PaneControl {
		t.Fatal("expected PaneControl: true on interactive v2 submit")
	}
	if in.Environment != env {
		t.Fatalf("expected ClientEnvironment %+v, got %+v", env, in.Environment)
	}
}

func TestPaneSlashPromptRespectsAvailability(t *testing.T) {
	t.Run("unavailable_blocks_pane_launch", func(t *testing.T) {
		fb := newFakeBackend()
		m := New(context.Background(), fb, Options{CWD: "/work/waypoint", NoSaveTheme: true})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
		m.store.SetActiveThread("1")

		m.threadView.composer.SetValue("/pane run htop")
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if cmd == nil {
			t.Fatal("expected SubmitPromptMsg cmd")
		}
		sp, ok := cmd().(SubmitPromptMsg)
		if !ok || sp.Text != "/pane run htop" {
			t.Fatalf("expected SubmitPromptMsg for /pane launch, got %#v", sp)
		}
		_, subCmd := m.Update(sp)
		if subCmd != nil || len(fb.submitted) != 0 {
			t.Fatalf("expected /pane launch blocked when unavailable, submitted=%+v", fb.submitted)
		}
		if !strings.Contains(m.store.Notice, "unavailable") {
			t.Fatalf("expected unavailable warning notice, got %q", m.store.Notice)
		}
	})

	t.Run("available_submits_pane_launch_and_warns_bare_pane", func(t *testing.T) {
		fb := newFakeBackend()
		m := New(context.Background(), fb, Options{
			CWD:          "/work/waypoint",
			PaneCommands: true,
			NoSaveTheme:  true,
		})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
		m.store.SetActiveThread("1")

		// Bare /pane warns without submitting.
		m.threadView.composer.SetValue("/pane")
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if cmd == nil {
			t.Fatal("expected SlashCommandMsg for bare /pane")
		}
		m.Update(cmd())
		if len(fb.submitted) != 0 || !strings.Contains(m.store.Notice, "Describe what to run") {
			t.Fatalf("unexpected bare /pane handling: notice=%q submitted=%+v", m.store.Notice, fb.submitted)
		}

		// Explicit /pane <prompt> submits with PaneControl: true.
		m.threadView.composer.SetValue("/pane run htop")
		_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		sp := cmd().(SubmitPromptMsg)
		_, subCmd := m.Update(sp)
		if subCmd == nil {
			t.Fatal("expected submit cmd when pane commands available")
		}
		subCmd()
		if len(fb.submitted) != 1 || fb.submitted[0].Text != "/pane run htop" || !fb.submitted[0].PaneControl {
			t.Fatalf("unexpected submission: %+v", fb.submitted)
		}
	})
}

func TestThreadTabsOpenAndFocus(t *testing.T) {
	fb := newFakeBackend()
	tabs := NewThreadTabs()
	m := New(context.Background(), fb, Options{
		CWD:         "/work/waypoint",
		ThreadTabs:  tabs,
		NoSaveTheme: true,
	})
	defer m.Close()

	m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	m.Update(dirLoadedMsg{seq: m.dirSeq, threads: fb.threads, workspaces: fb.workspaces})
	m.store.SetActiveThread("1")
	m.threadView.composer.SetValue("unsent draft")

	// Open registers thread 2 in `open` without stealing focus or clearing draft.
	waitCmd := tabs.wait(m.ctx)
	done := make(chan error, 1)
	go func() { done <- tabs.Open(context.Background(), "2") }()
	msg := waitCmd()
	m.Update(msg)
	if err := <-done; err != nil {
		t.Fatalf("ThreadTabs.Open failed: %v", err)
	}
	if m.store.ActiveThreadID != "1" {
		t.Fatalf("Open stole focus: active=%s", m.store.ActiveThreadID)
	}
	if m.threadView.composer.Value() != "unsent draft" {
		t.Fatalf("Open disturbed draft: %q", m.threadView.composer.Value())
	}
	found := false
	for _, ot := range m.store.OpenThreads() {
		if ot.ThreadID == "2" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected thread 2 in OpenThreads, got %+v", m.store.OpenThreads())
	}

	// Focus registers and switches to thread 3 while preserving thread 1's draft.
	waitCmd = tabs.wait(m.ctx)
	go func() { done <- tabs.Focus(context.Background(), "3") }()
	msg = waitCmd()
	m.Update(msg)
	if err := <-done; err != nil {
		t.Fatalf("ThreadTabs.Focus failed: %v", err)
	}
	if m.store.ActiveThreadID != "3" {
		t.Fatalf("Focus did not switch active thread: active=%s", m.store.ActiveThreadID)
	}
	m.switchThread("1")
	if m.threadView.composer.Value() != "unsent draft" {
		t.Fatalf("Focus lost previous draft: %q", m.threadView.composer.Value())
	}
}
