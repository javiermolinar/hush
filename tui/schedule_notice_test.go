package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
)

// A park notice explains the park and the next step, and is not an answer.
// The kind is the backend's wire kind, not the TUI constant.
func TestScheduleParkNoticeIsNotAnAnswer(t *testing.T) {
	m, s := demo(t, Options{Fills: FillOff, ReducedMotion: true})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	answer := entry(10, "assistant", "The previous parent answer")
	notice := entry(11, "assistant", "Scheduled occurrence 0b6c3b62 for thread #13 was not admitted.\nIt was more than 15 minutes overdue, so it was not admitted automatically. Run the occurrence again to admit it now.")
	notice.Kind = "hush.schedule-notice"
	s.merge([]sdk.Entry{answer, notice})
	if s.lastAnswerID != "10" || s.lastAnswer != "The previous parent answer" {
		t.Fatalf("a park notice replaced the answer: %s %q", s.lastAnswerID, s.lastAnswer)
	}
	frame := ansi.Strip(assertFrame(t, m))
	for _, want := range []string{"was not admitted", "Run the occurrence again"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("missing %q:\n%s", want, frame)
		}
	}
}
