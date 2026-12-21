package v2

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

func TestMouseDragSelectionCopiesText(t *testing.T) {
	var copied string
	m, _ := newGoldenFixtureModel(t, Options{
		CopyText: func(s string) error {
			copied = s
			return nil
		},
	})
	defer m.Close()

	m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
	_ = m.View()

	// Locate "Waiting on the reviewer" in the rendered transcript (body-relative -> screen Y).
	var targetY, startCol, endCol int
	found := false
	for y, line := range m.lastMainLines {
		plain := ansi.Strip(line)
		if idx := strings.Index(plain, "Waiting on the reviewer"); idx >= 0 {
			targetY = m.lastTopH + y
			startCol = ansi.StringWidth(plain[:idx])
			endCol = startCol + ansi.StringWidth("Waiting on the reviewer") - 1
			found = true
			break
		}
	}
	if !found {
		t.Fatal("could not find transcript text to select")
	}

	originX := m.mainPaneOriginX()

	// Idle motion is dropped before dragging starts.
	if got := v2EventFilter(m, tea.MouseMotionMsg(tea.Mouse{X: originX + startCol, Y: targetY})); got != nil {
		t.Fatalf("expected idle MouseMotionMsg dropped, got %#v", got)
	}

	// Start drag on "Waiting on the reviewer".
	m.Update(tea.MouseClickMsg{X: originX + startCol, Y: targetY, Button: tea.MouseLeft})
	if !m.selection.dragging {
		t.Fatal("expected left press on transcript text to start drag selection")
	}

	// Same-cell motion is dropped; movement to a new cell passes through.
	if got := v2EventFilter(m, tea.MouseMotionMsg(tea.Mouse{X: originX + startCol, Y: targetY})); got != nil {
		t.Fatalf("expected duplicate same-cell MouseMotionMsg dropped, got %#v", got)
	}
	dragMsg := tea.MouseMotionMsg(tea.Mouse{X: originX + endCol, Y: targetY, Button: tea.MouseLeft})
	if got := v2EventFilter(m, dragMsg); got != dragMsg {
		t.Fatalf("expected active drag MouseMotionMsg passed through, got %#v", got)
	}
	m.Update(dragMsg)

	// Highlighted frame keeps exact geometry, closes open links/styles, and paints reverse selection.
	midFrame := m.View().Content
	assertFrameGeometry(t, midFrame, 140, 34)
	if !strings.Contains(midFrame, closeLinkAndStyle+theme.ReverseSelection.Start+"Waiting on the reviewer"+theme.ReverseSelection.End) {
		t.Fatalf("expected reverse-video selection highlight with closed SGR/OSC8 during drag")
	}

	// Mouse release passes filter, copies text, and posts notice.
	relMsg := tea.MouseReleaseMsg(tea.Mouse{X: originX + endCol, Y: targetY, Button: tea.MouseLeft})
	if got := v2EventFilter(m, relMsg); got != relMsg {
		t.Fatalf("expected MouseReleaseMsg passed through while dragging, got %#v", got)
	}
	m.Update(relMsg)
	if copied != "Waiting on the reviewer" {
		t.Fatalf("copied = %q, want %q", copied, "Waiting on the reviewer")
	}
	if m.store.Notice != "Copied selection" {
		t.Fatalf("notice = %q, want %q", m.store.Notice, "Copied selection")
	}

	// Status notice re-render must not clear the selection highlight on release.
	afterRelease := m.View().Content
	if !strings.Contains(afterRelease, closeLinkAndStyle+theme.ReverseSelection.Start+"Waiting on the reviewer"+theme.ReverseSelection.End) {
		t.Fatalf("expected selection highlight to persist after mouse release despite notice update")
	}
	m.Update(tea.FocusMsg{})
	if !m.selection.active() {
		t.Fatal("expected selection to stay active across non-transcript updates")
	}

	// Streaming frame change clears stale screen-cell selection highlight.
	st := *m.store.ActiveState
	st.Streaming = &sdk.Streaming{
		Attempt: 1,
		Blocks:  []sdk.Block{{Type: "text", Text: "New streamed line"}},
	}
	m.Update(threadStateMsg{token: m.threadFeed.token, threadID: st.Thread.ID, update: sdk.StateUpdate{Snapshot: sdk.Snapshot{State: st}}})
	if strings.Contains(m.View().Content, closeLinkAndStyle+theme.ReverseSelection.Start+"Waiting on the reviewer") {
		t.Fatal("painted a stale selection on the new frame")
	}
	m.Update(tea.FocusMsg{})
	if m.selection.active() {
		t.Fatal("expected transcript TranscriptRev change to clear stale selection highlight")
	}
}

func TestMouseDragSelectionFromRailFocusAndClickableRows(t *testing.T) {
	var copied, openedURL string
	m, fb := newGoldenFixtureModel(t, Options{
		CopyText: func(s string) error {
			copied = s
			return nil
		},
		OpenURL: func(_ context.Context, u string) error {
			openedURL = u
			return nil
		},
	})
	defer m.Close()

	st := fb.states["3"]
	st.Window.Entries = append(st.Window.Entries, sdk.Entry{
		ID: "40", ThreadID: "3", Kind: "model",
		Messages: []sdk.Message{{
			Role: "assistant", TimestampMS: 1700000020000,
			Blocks: []sdk.Block{{
				Type: "text",
				Text: "Visit https://example.com/docs for details.",
			}},
		}},
	})
	m.store.SetActiveThread("3")
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 10, State: st}, m.now)
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
	_ = m.View()

	findSpan := func(substr string) (y, startX, endX int) {
		originX := m.mainPaneOriginX()
		for row, line := range m.lastMainLines {
			plain := ansi.Strip(line)
			if idx := strings.Index(plain, substr); idx >= 0 {
				s := originX + ansi.StringWidth(plain[:idx])
				return m.lastTopH + row, s, s + ansi.StringWidth(substr) - 1
			}
		}
		t.Fatalf("substring %q not found in rendered transcript", substr)
		return 0, 0, 0
	}

	// 1. Wide mode with FocusRail: dragging in transcript switches focus and copies on the first try.
	m.setFocus(FocusRail)
	_ = m.View()
	ty, sx, ex := findSpan("Waiting on the reviewer")
	m.Update(tea.MouseClickMsg{X: sx, Y: ty, Button: tea.MouseLeft})
	if m.Focus() != FocusComposer {
		t.Fatalf("expected wide-mode transcript press from FocusRail to focus composer, got %v", m.Focus())
	}
	if !m.selection.dragging {
		t.Fatal("expected wide-mode transcript press from FocusRail to start drag selection")
	}
	m.Update(tea.MouseMotionMsg{X: ex, Y: ty, Button: tea.MouseLeft})
	m.Update(tea.MouseReleaseMsg{X: ex, Y: ty, Button: tea.MouseLeft})
	if copied != "Waiting on the reviewer" {
		t.Fatalf("copied from FocusRail = %q, want %q", copied, "Waiting on the reviewer")
	}

	// 2. Starting a drag on a URL link selects text without opening the link.
	copied, openedURL = "", ""
	ly, lsx, lex := findSpan("https://example.com/docs")
	_, pressCmd := m.Update(tea.MouseClickMsg{X: lsx, Y: ly, Button: tea.MouseLeft})
	drainCmds(t, m, pressCmd, 3)
	if openedURL != "" {
		t.Fatalf("expected mouse-down on link not to open URL immediately, got %q", openedURL)
	}
	m.Update(tea.MouseMotionMsg{X: lex, Y: ly, Button: tea.MouseLeft})
	_, relCmd := m.Update(tea.MouseReleaseMsg{X: lex, Y: ly, Button: tea.MouseLeft})
	drainCmds(t, m, relCmd, 3)
	if openedURL != "" {
		t.Fatalf("expected dragging across link not to open URL, got %q", openedURL)
	}
	if copied != "https://example.com/docs" {
		t.Fatalf("copied link = %q, want %q", copied, "https://example.com/docs")
	}

	// 3. Stationary click on the same URL link still opens it on release.
	_, pressCmd = m.Update(tea.MouseClickMsg{X: lsx + 2, Y: ly, Button: tea.MouseLeft})
	_, relCmd = m.Update(tea.MouseReleaseMsg{X: lsx + 2, Y: ly, Button: tea.MouseLeft})
	drainCmds(t, m, tea.Batch(pressCmd, relCmd), 4)
	if openedURL != "https://example.com/docs" {
		t.Fatalf("expected stationary click on link to open URL, got %q", openedURL)
	}

	// 4. X10 mouse release (Button: MouseNone) completes drag and copies text.
	copied = ""
	m.Update(tea.MouseClickMsg{X: sx, Y: ty, Button: tea.MouseLeft})
	m.Update(tea.MouseMotionMsg{X: ex, Y: ty, Button: tea.MouseLeft})
	m.Update(tea.MouseReleaseMsg{X: ex, Y: ty, Button: tea.MouseNone})
	if copied != "Waiting on the reviewer" {
		t.Fatalf("X10 release copied = %q, want %q", copied, "Waiting on the reviewer")
	}
}

func TestDefaultScopeModelSelectionAppliesCompatibleThinking(t *testing.T) {
	m, fb := newGoldenFixtureModel(t, Options{})
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

	// Open /config -> Tab to Default scope -> Enter on Model -> pick GPT-5.
	_, cmd := m.Update(SlashCommandMsg{Command: "/config", Raw: "/config"})
	drainCmds(t, m, cmd, 3)
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if !m.overlay.settingsDefault {
		t.Fatal("expected Tab to switch settings overlay to Default scope")
	}
	_, openModelCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	drainCmds(t, m, openModelCmd, 3)
	if m.Overlay() != OverlayModelPicker || !m.overlay.settingsDefault {
		t.Fatalf("expected default-scope model picker, got kind=%v default=%v", m.Overlay(), m.overlay.settingsDefault)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown}) // GPT-5 (supports off/low/medium/high; default was high)
	_, applyCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	drainCmds(t, m, applyCmd, 3)
	if m.store.NoticeRole == theme.RoleError {
		t.Fatalf("unexpected error notice: %q", m.store.Notice)
	}
	if fb.settings.Model.ModelID != "gpt-5" || fb.settings.ThinkingLevel != "high" {
		t.Fatalf("expected default settings updated to gpt-5@high, got %+v", fb.settings)
	}
}
