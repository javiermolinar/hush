package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
	x "github.com/javiermolinar/hush/tui/extension"
)

// At 80 columns, appending " It" fills the textarea width exactly. The
// following space moves "It " to the continuation row.
const wrappedPromptPrefix = "The prompt editor should keep the cursor at the end of the draft."

func testWrappedPromptFrameGeometry(t *testing.T) {
	m, _ := demo(t, Options{ReducedMotion: true, Fills: FillOff})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	check := func(tail string, col int) {
		t.Helper()
		rows := strings.Split(ansi.Strip(assertFrame(t, m)), "\n")
		y := m.frame.ruleY + 2
		lead := ansi.StringWidth("  you › ")
		if got := strings.TrimRight(rows[y], " "); got != strings.TrimRight(strings.Repeat(" ", lead)+tail, " ") {
			t.Fatalf("continuation row = %q, want %q after the prompt indent", got, tail)
		}
		if c := m.View().Cursor; c == nil || c.Position.X != lead+col || c.Position.Y != y {
			t.Fatalf("cursor = %v, want (%d,%d) for continuation %q", c, lead+col, y, tail)
		}
	}

	m.editor.set(wrappedPromptPrefix + " I")
	m.Update(tea.KeyPressMsg{Code: 't', Text: "t"})
	check("", 0) // cursor-only row at exact width
	m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	check("It ", 3) // the space carries the entire word to the next row
	m.Update(tea.KeyPressMsg{Code: '界', Text: "界"})
	check("It 界", 5) // cursor stays aligned with wide characters

	m.editor.set("")
	m.Update(tea.PasteMsg{Content: wrappedPromptPrefix + " It "})
	check("It ", 3)
	press(m, tea.KeyLeft, 0)
	check("It ", 2)
}

func TestGoldenWrappedPromptCursor(t *testing.T) {
	m, _ := demo(t, Options{ReducedMotion: true, Fills: FillOff})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.editor.set(wrappedPromptPrefix + " It")
	m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	golden(t, "prompt-wrapped-cursor", m)
}

func TestGoldenPromptWithQueueAndAttachment(t *testing.T) {
	m, s := demo(t, Options{ReducedMotion: true, Fills: FillOff})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	s.info.Status = x.Running
	s.queue = []sdk.QueueItem{{Mode: string(sdk.FollowUp), Text: "Review the changes"}}
	s.attachments = []draftImage{{label: "Screenshot"}}
	m.editor.set("Keep the draft\nSecond line")
	golden(t, "prompt-queue-attachment", m)
	if cursor := m.View().Cursor; cursor == nil || cursor.Position.Y != m.frame.ruleY+2 {
		t.Fatal("the multiline prompt lost its cursor")
	}
}
