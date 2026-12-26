package v2

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
)

func TestCodeBlockRunInPane(t *testing.T) {
	var ranThread sdk.ID
	var ranCmd, ranLang string
	var runCalls int
	var copied string
	available := true

	m, fb := newGoldenFixtureModel(t, Options{
		PaneCommands:          true,
		PaneCommandsAvailable: func() bool { return available },
		CopyText:              func(s string) error { copied = s; return nil },
		RunInPane: func(_ context.Context, thread sdk.ID, command, lang string) error {
			runCalls++
			ranThread = thread
			ranCmd = command
			ranLang = lang
			return nil
		},
	})
	defer m.Close()

	st := fb.states["3"]
	st.Window.Entries = []sdk.Entry{
		{
			ID: "50", ThreadID: "3", Kind: "model",
			Messages: []sdk.Message{{
				Role: "assistant", TimestampMS: 1700000020000,
				Blocks: []sdk.Block{{
					Type: "text",
					Text: "Check the code and run the command:\n\n```go\nfunc Hello() {}\n```\n\n```sh\necho\thello\ngo test ./...\n```\n\n> ```bash\n> echo quoted\n> ```\n\n1. Or run via fish:\n\n   ```fish\n   set -gx FOO bar\n   echo $FOO\n   ```",
				}},
			}},
		},
	}
	m.store.SetActiveThread("3")
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 10, State: st}, m.now)
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
	_ = m.View()

	findHeader := func(needle string) (int, string) {
		t.Helper()
		for y, line := range m.threadView.renderedLines {
			plain := ansi.Strip(line)
			if strings.Contains(plain, needle) {
				return y, plain
			}
		}
		t.Fatalf("header containing %q not found in rendered lines", needle)
		return -1, ""
	}
	clickAt := func(localX, bodyY int) tea.Cmd {
		x := m.mainPaneOriginX() + localX
		y := m.lastTopH + bodyY
		_, press := m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
		_, rel := m.Update(tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft})
		return tea.Batch(press, rel)
	}

	// 1. Go block shows only copy, never run.
	_, goHeader := findHeader("── go ─ copy")
	if strings.Contains(goHeader, "· run") {
		t.Fatalf("go code block must not display run button: %q", goHeader)
	}

	// 2. Shell block shows copy and run side-by-side.
	shY, shHeader := findHeader("── sh ─ copy · run")
	runIdx := strings.Index(shHeader, "· run")
	runCol := ansi.StringWidth(shHeader[:runIdx]) + ansi.StringWidth("· ")

	// Clicking "run" invokes RunInPane with preserved tabs and zero LLM submits.
	cmd := clickAt(runCol+1, shY)
	drainCmds(t, m, cmd, 4)
	if runCalls != 1 || ranThread != "3" || ranLang != "sh" || ranCmd != "echo\thello\ngo test ./..." {
		t.Fatalf("unexpected RunInPane call: count=%d thread=%q lang=%q cmd=%q", runCalls, ranThread, ranLang, ranCmd)
	}
	fb.mu.Lock()
	submitted := len(fb.submitted)
	fb.mu.Unlock()
	if submitted != 0 {
		t.Fatalf("clicking run must never prompt the LLM: got %d submits", submitted)
	}
	if copied != "" {
		t.Fatalf("clicking run must not copy: got %q", copied)
	}
	if m.store.Notice != "✓ Ran command in new pane" {
		t.Fatalf("unexpected notice after run: %q", m.store.Notice)
	}

	// 3. Clicking strictly adjacent to "run" (runCol-1 and runCol+3) copies instead of running.
	for _, col := range []int{runCol - 1, runCol + 3} {
		copied = ""
		cmd = clickAt(col, shY)
		drainCmds(t, m, cmd, 4)
		if runCalls != 1 {
			t.Fatalf("adjacent click at col %d unexpectedly ran command", col)
		}
		if copied != "echo\thello\ngo test ./..." {
			t.Fatalf("adjacent click at col %d did not copy, got %q", col, copied)
		}
	}

	// 4. Dragging across "run" selects and copies text without invoking RunInPane.
	copied = ""
	dragStartX := m.mainPaneOriginX() + runCol
	dragY := m.lastTopH + shY
	m.Update(tea.MouseClickMsg{X: dragStartX, Y: dragY, Button: tea.MouseLeft})
	m.Update(tea.MouseMotionMsg{X: dragStartX + 3, Y: dragY, Button: tea.MouseLeft})
	_, dragRel := m.Update(tea.MouseReleaseMsg{X: dragStartX + 3, Y: dragY, Button: tea.MouseLeft})
	drainCmds(t, m, dragRel, 4)
	if runCalls != 1 {
		t.Fatalf("dragging across run must not execute command: runCalls=%d", runCalls)
	}
	if copied == "" {
		t.Fatal("dragging across header did not copy selection")
	}

	// 5. Clicking "run" on blockquote-nested bash and list-nested fish blocks works.
	bashY, bashHeader := findHeader("── bash ─ copy · run")
	bashRunIdx := strings.Index(bashHeader, "· run")
	bashRunCol := ansi.StringWidth(bashHeader[:bashRunIdx]) + ansi.StringWidth("· ")
	cmd = clickAt(bashRunCol+1, bashY)
	drainCmds(t, m, cmd, 4)
	if runCalls != 2 || ranLang != "bash" || ranCmd != "echo quoted" {
		t.Fatalf("unexpected quoted bash run: count=%d lang=%q cmd=%q", runCalls, ranLang, ranCmd)
	}

	fishY, fishHeader := findHeader("── fish ─ copy · run")
	fishRunIdx := strings.Index(fishHeader, "· run")
	fishRunCol := ansi.StringWidth(fishHeader[:fishRunIdx]) + ansi.StringWidth("· ")
	cmd = clickAt(fishRunCol+1, fishY)
	drainCmds(t, m, cmd, 4)
	if runCalls != 3 || ranLang != "fish" || ranCmd != "set -gx FOO bar\necho $FOO" {
		t.Fatalf("unexpected nested fish run: count=%d lang=%q cmd=%q", runCalls, ranLang, ranCmd)
	}

	// 6. Toggling PaneCommandsAvailable invalidates cache and hides/restores the run button.
	available = false
	_ = m.View()
	if strings.Contains(ansi.Strip(strings.Join(m.threadView.renderedLines, "\n")), "· run") {
		t.Fatal("run button stayed visible after PaneCommandsAvailable became false")
	}
	available = true
	_ = m.View()
	if !strings.Contains(ansi.Strip(strings.Join(m.threadView.renderedLines, "\n")), "── sh ─ copy · run") {
		t.Fatal("run button did not reappear after PaneCommandsAvailable became true")
	}

	// 7. Clicking "run" works while scrolled away from the bottom.
	var pad strings.Builder
	for range 30 {
		pad.WriteString("Trailing filler line.\n\n")
	}
	st.Window.Entries = append(st.Window.Entries, sdk.Entry{
		ID: "51", ThreadID: "3", Kind: "model",
		Messages: []sdk.Message{{Role: "assistant", TimestampMS: 1700000021000, Blocks: []sdk.Block{{Type: "text", Text: pad.String()}}}},
	})
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 11, State: st}, m.now)
	_ = m.View()
	m.threadView.vp.GotoTop()
	m.threadView.atBottom = false
	m.threadView.mainCacheValid = false
	_ = m.View()
	if m.threadView.vp.AtBottom() {
		t.Fatal("expected scrolled-up viewport")
	}
	shYScrolled, shHeaderScrolled := findHeader("── sh ─ copy · run")
	shRunIdxScrolled := strings.Index(shHeaderScrolled, "· run")
	shRunColScrolled := ansi.StringWidth(shHeaderScrolled[:shRunIdxScrolled]) + ansi.StringWidth("· ")
	cmd = clickAt(shRunColScrolled+1, shYScrolled)
	drainCmds(t, m, cmd, 4)
	if runCalls != 4 || ranCmd != "echo\thello\ngo test ./..." {
		t.Fatalf("scrolled run click failed: count=%d cmd=%q", runCalls, ranCmd)
	}

	// 8. Live streaming shell blocks render "─ copy" but never a dead "· run" button before commit.
	st.Streaming = &sdk.Streaming{
		Blocks: []sdk.Block{{Type: "text", Text: "```sh\nrm -rf ./"}},
	}
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 12, State: st}, m.now)
	m.threadView.vp.GotoBottom()
	m.threadView.atBottom = true
	m.threadView.mainCacheValid = false
	_ = m.View()
	livePlain := ansi.Strip(strings.Join(m.threadView.renderedLines, "\n"))
	if !strings.Contains(livePlain, "── sh ─ copy") {
		t.Fatalf("expected live streaming fence header in transcript:\n%s", livePlain)
	}
	if strings.Contains(livePlain, "── sh ─ copy · run") {
		t.Fatalf("live streaming fence must not display run button:\n%s", livePlain)
	}
}

func TestCodeBlockRunInPaneGuardsAndErrors(t *testing.T) {
	block := make(chan struct{})
	var runErr error
	var calls int

	m, fb := newGoldenFixtureModel(t, Options{
		RunInPane: func(_ context.Context, _ sdk.ID, _, _ string) error {
			calls++
			if block != nil {
				<-block
			}
			return runErr
		},
	})
	defer m.Close()

	st := fb.states["3"]
	st.Window.Entries = []sdk.Entry{
		{
			ID: "60", ThreadID: "3", Kind: "model",
			Messages: []sdk.Message{{
				Role: "assistant", TimestampMS: 1700000020000,
				Blocks: []sdk.Block{{
					Type: "text",
					Text: "```go\npackage main\n```\n\n```sh\n   \n```\n\n```sh\necho \x00 bad\n```\n\n```sh\necho \x1b[31mhidden\n```\n\n```sh\necho ok\n```\n\n```sh\nrm -rf ./",
				}},
			}},
		},
	}
	m.store.SetActiveThread("3")
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 10, State: st}, m.now)
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
	_ = m.View()

	// Cross-thread RunCodeBlockMsg for a different ThreadID is silently dropped.
	_, cmd := m.Update(RunCodeBlockMsg{ThreadID: "other", EntryID: "60", MsgIdx: 0, Index: 4})
	if cmd != nil || calls != 0 {
		t.Fatalf("stale cross-thread RunCodeBlockMsg must be ignored: cmd=%v calls=%d", cmd, calls)
	}

	// Unclosed committed fence at EOF is refused even if RunCodeBlockMsg is sent directly.
	_, cmd = m.Update(RunCodeBlockMsg{ThreadID: "3", EntryID: "60", MsgIdx: 0, Index: 5})
	if cmd != nil || calls != 0 || m.store.Notice != "No command found to run" {
		t.Fatalf("unclosed fence should be refused: cmd=%v calls=%d notice=%q", cmd, calls, m.store.Notice)
	}

	// Stale viewport click after ActiveThreadID changes before re-render is refused.
	for y, line := range m.threadView.renderedLines {
		plain := ansi.Strip(line)
		if idx := strings.Index(plain, "── sh ─ copy · run"); idx >= 0 {
			runCol := ansi.StringWidth(plain[:strings.Index(plain, "· run")]) + ansi.StringWidth("· ")
			m.store.ActiveThreadID = "other"
			if staleCmd := m.threadView.HandleClick(runCol+1, y, m.store); staleCmd != nil {
				t.Fatal("stale cross-thread HandleClick must return nil")
			}
			m.store.ActiveThreadID = "3"
			break
		}
	}

	// Non-shell block is refused even if RunCodeBlockMsg is sent directly.
	_, cmd = m.Update(RunCodeBlockMsg{ThreadID: "3", EntryID: "60", MsgIdx: 0, Index: 0})
	if cmd != nil || calls != 0 || m.store.Notice != "No command found to run" {
		t.Fatalf("non-shell block should be refused: cmd=%v calls=%d notice=%q", cmd, calls, m.store.Notice)
	}

	// Whitespace-only, NUL-containing, and ESC-containing shell blocks are refused.
	for _, idx := range []int{1, 2, 3} {
		_, cmd = m.Update(RunCodeBlockMsg{ThreadID: "3", EntryID: "60", MsgIdx: 0, Index: idx})
		if cmd != nil || calls != 0 || m.store.Notice != "Command cannot be run safely" {
			t.Fatalf("unsafe block %d should be refused: cmd=%v calls=%d notice=%q", idx, cmd, calls, m.store.Notice)
		}
	}

	// In-flight deduplication prevents double-click spawning two panes.
	_, firstCmd := m.Update(RunCodeBlockMsg{ThreadID: "3", EntryID: "60", MsgIdx: 0, Index: 4})
	if firstCmd == nil || !m.runningPane || m.store.Notice != "Opening pane…" {
		t.Fatalf("first run did not enter in-flight state: cmd=%v running=%t notice=%q", firstCmd, m.runningPane, m.store.Notice)
	}
	_, dupCmd := m.Update(RunCodeBlockMsg{ThreadID: "3", EntryID: "60", MsgIdx: 0, Index: 4})
	if dupCmd != nil {
		t.Fatal("second click while in-flight must be ignored")
	}

	// Complete with ErrPaneOpenUnknown.
	runErr = ErrPaneOpenUnknown
	close(block)
	block = nil
	res := firstCmd()
	m.Update(res)
	if m.runningPane || !strings.Contains(m.store.Notice, "not confirmed") {
		t.Fatalf("expected unknown outcome notice and cleared flag, got running=%t notice=%q", m.runningPane, m.store.Notice)
	}

	// Complete with ordinary failure error.
	runErr = errors.New("pane refused")
	_, errCmd := m.Update(RunCodeBlockMsg{ThreadID: "3", EntryID: "60", MsgIdx: 0, Index: 4})
	m.Update(errCmd())
	if m.runningPane || !strings.Contains(m.store.Notice, "Run in pane failed: pane refused") {
		t.Fatalf("expected failure notice, got running=%t notice=%q", m.runningPane, m.store.Notice)
	}
	if calls != 2 {
		t.Fatalf("expected 2 RunInPane calls, got %d", calls)
	}
}
