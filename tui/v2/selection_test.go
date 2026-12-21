package v2

import (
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
		t.Fatal("expected transcript FrameRev change to clear stale selection highlight")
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
