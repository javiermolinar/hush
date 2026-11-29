package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
)

// thread_read gets a compact summary instead of a bare tool name.
func TestThreadReadToolSummary(t *testing.T) {
	m, s := demo(t, Options{Fills: FillOff, ReducedMotion: true})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	at := time.Unix(100, 0)
	s.merge([]sdk.Entry{entry(3, "user", "look at thread 7"), toolCallEntry(4, "a", "thread_read", `{"threadId":"7"}`, at),
		toolResultEntry(5, "a", "thread_read", "Thread not found.", false, at)})
	s.expanded = true
	frame := ansi.Strip(assertFrame(t, m))
	if !strings.Contains(frame, "read 1") || !strings.Contains(frame, "Read thread #7") || strings.Contains(frame, "1 other") {
		t.Fatalf("thread_read summary missing:\n%s", frame)
	}
}
