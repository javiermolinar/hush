package v2

import (
	"encoding/json"
	"fmt"
	"image/color"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/markdown"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

const sampleLongReview = `# Review: Lip Gloss v2 overhaul

### P1
1. Archive confirmation can accept truncated text (archive.go:226)
2. Fill-on modal background has gaps (v2_styles.go:302)
3. Styles bypass terminal palette under ANSI256 (v2_styles.go:197)
4. Design conflicts with docs (docs/tui.md:145)

### P2
5. Style boundary test too permissive (style_boundary_test.go:47)
6. Pill contrast can dip below 4.5:1 (v2_styles.go:107)
7. FillOff uses Reverse on buttons (v2_styles.go:325)
8. Drag selection duplicates layout math (selection.go:73)
9. Selection highlight drifts while streaming (model.go:2111)
10. ApplyModelMsg fallback skips compatibleThinking (model.go:920)
11. Model pill wins over state pill on narrow screens (chrome.go:151)

### P3
12. Remove unused workspaceTrustPanelHeight (workspace_trust.go:429)
13. Remove unreachable archivePanelContent (archive.go:285)
14. Trim unused V2Styles fields (v2_styles.go:40)
15. Hide hardware cursor under archive modal (model.go:2450)
16. Replace circular lastBodyStartY click test (golden_test.go:980)
`

func TestPhase4TranscriptFeatures(t *testing.T) {
	t.Run("foldable_subagent_card_click_toggle_and_full_report", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "terminal"})
		defer m.Close()
		m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
		m.Update(tea.BackgroundColorMsg{Color: color.NRGBA{0xf8, 0xf9, 0xfb, 255}})
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

		m.store.ApplySubagents("3", sdk.SubagentUpdate{
			Workers: []sdk.Subagent{{
				ID: "166718", Title: "reviewer", CWD: "/work/hush", ReadOnly: true, Status: "ok",
				Model: "anthropic/claude-opus-4-5", Thinking: "high", Text: sampleLongReview,
			}},
		}, m.now.Add(-134*time.Second))

		st := *m.store.ActiveState
		st.Window.Entries = append(st.Window.Entries,
			sdk.Entry{
				ID: "50", ThreadID: "3", Kind: subagentResultsKind,
				Messages: []sdk.Message{{
					Role:   "assistant",
					Blocks: []sdk.Block{{Type: "text", Text: "Subagent results\nSubagent 166718 · ok"}},
				}},
			},
			sdk.Entry{
				ID: "51", ThreadID: "3", Kind: "pi.user",
				Messages: []sdk.Message{{
					Role:   "user",
					Blocks: []sdk.Block{{Type: "text", Text: subagentMergePrompt}},
				}},
			},
		)
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 90, State: st}, m.now)

		// Default folded (> 12 lines), violet bar, report length, merge prompt suppressed.
		raw := m.View().Content
		assertFrameGeometry(t, raw, 140, 34)
		plain := ansi.Strip(raw)
		for _, want := range []string{"▸ reviewer · opus 4.5 · ok", "click to expand", "23 lines"} {
			if !strings.Contains(plain, want) {
				t.Fatalf("expected %q in folded subagent card:\n%s", want, plain)
			}
		}
		if strings.Contains(plain, subagentMergePrompt) {
			t.Fatalf("synthetic subagent merge prompt must not render as user message:\n%s", plain)
		}
		if !strings.Contains(raw, m.palette.ChromeInk) {
			t.Fatal("expected ChromeInk surface on subagent card")
		}

		// Click the card header to expand it.
		cardY := -1
		for y, ln := range strings.Split(plain, "\n") {
			if strings.Contains(ln, "▸ reviewer · opus 4.5") {
				cardY = y
				break
			}
		}
		if cardY < 0 {
			t.Fatal("could not find subagent card row")
		}
		m.Update(tea.MouseClickMsg{X: m.railWidth() + 10, Y: cardY, Button: tea.MouseLeft})
		m.Update(tea.MouseReleaseMsg{X: m.railWidth() + 10, Y: cardY, Button: tea.MouseLeft})
		expPlain := ansi.Strip(m.View().Content)
		for _, want := range []string{"▾ reviewer · opus 4.5 · ok", "click to fold", "archive.go:226", "+15 more · alt+f full report"} {
			if !strings.Contains(expPlain, want) {
				t.Fatalf("expected %q in expanded subagent card:\n%s", want, expPlain)
			}
		}

		// Click "+15 more · alt+f full report" -> opens AgentLog for worker 166718.
		fullY := -1
		for y, ln := range strings.Split(expPlain, "\n") {
			if strings.Contains(ln, "full report") {
				fullY = y
				break
			}
		}
		if fullY < 0 {
			t.Fatal("could not find full report row")
		}
		m.Update(tea.MouseClickMsg{X: m.railWidth() + 10, Y: fullY, Button: tea.MouseLeft})
		_, openCmd := m.Update(tea.MouseReleaseMsg{X: m.railWidth() + 10, Y: fullY, Button: tea.MouseLeft})
		drainCmds(t, m, openCmd, 3)
		if m.mainMode != MainAgentLog || m.agentLog.workerID != "166718" {
			t.Fatalf("expected full report click to open AgentLog 166718, got mode=%v worker=%q", m.mainMode, m.agentLog.workerID)
		}
	})

	t.Run("markdown_heading_levels_and_faint_dotted_link_underline", func(t *testing.T) {
		p := &theme.Palette{Background: theme.RGB(0xf8f9fb), Profile: colorprofile.TrueColor, TrueColor: true}
		p.Refresh(theme.NamedTheme{Name: theme.TerminalName}, theme.FillOn)
		r := markdown.Renderer{Palette: p, Workspace: "/work/hush"}

		out := r.Render("# Main Title\n\n## P1 · High Priority\n\n### Subsection\n\nSee [docs](https://example.com) and `inlineCode`.", 80, false)
		joined := strings.Join(out, "\n")
		plain := ansi.Strip(joined)
		if !strings.Contains(plain, "────────") || !strings.Contains(plain, "Main Title") {
			t.Fatalf("expected H1 faint rule above bold primary title:\n%s", plain)
		}
		if !strings.Contains(plain, "P1 · High Priority") {
			t.Fatalf("expected H2 accent bold:\n%s", plain)
		}
		if !strings.Contains(joined, p.AccentBoldInk.Start) {
			t.Fatalf("expected H2 to use AccentBoldInk: %q", joined)
		}
		if !strings.Contains(joined, p.DottedLinkInk.Start) {
			t.Fatalf("expected OSC 8 link to use Faint-coloured dotted underline: %q", joined)
		}
		if !strings.Contains(joined, p.ChromeInk) {
			t.Fatalf("expected inline code span to use ChromeInk tint: %q", joined)
		}
	})

	t.Run("turn_navigation_ctrl_arrows_and_scroll_away_chip", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "terminal"})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 24})

		var entries []sdk.Entry
		id := 1
		for turn := 1; turn <= 12; turn++ {
			entries = append(entries,
				sdk.Entry{
					ID: sdk.ID(fmt.Sprint(id)), ThreadID: "3", Kind: "pi.user",
					Messages: []sdk.Message{{Role: "user", Blocks: []sdk.Block{{Type: "text", Text: fmt.Sprintf("User turn %d prompt", turn)}}}},
				},
				sdk.Entry{
					ID: sdk.ID(fmt.Sprint(id + 1)), ThreadID: "3", Kind: "model",
					Messages: []sdk.Message{{Role: "assistant", Blocks: []sdk.Block{{Type: "text", Text: strings.Repeat(fmt.Sprintf("Reply line for turn %d.\n", turn), 6)}}}},
				},
			)
			id += 2
		}
		st := *m.store.ActiveState
		st.Window.Entries = entries
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 100, State: st}, m.now)
		_ = m.View()

		// Render after each key, as Bubble Tea does between inputs.
		var scrolled string
		for range 3 {
			m.Update(tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModCtrl})
			frame := ansi.Strip(m.View().Content)
			if m.threadView.vp.AtBottom() || frame == scrolled {
				t.Fatal("previous turn did not move the viewport")
			}
			scrolled = frame
		}
		if !strings.Contains(scrolled, "end to jump") || !strings.Contains(scrolled, "↑") {
			t.Fatalf("expected scroll-away chip '↑ N screens up · end to jump':\n%s", scrolled)
		}

		// Pressing 'end' on empty composer jumps back to bottom and removes chip.
		m.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
		back := ansi.Strip(m.View().Content)
		if !m.threadView.vp.AtBottom() {
			t.Fatal("expected End key to jump back to bottom")
		}
		if strings.Contains(back, "end to jump") {
			t.Fatalf("expected scroll-away chip hidden at bottom:\n%s", back)
		}
	})

	t.Run("rotating_running_spinner_and_disable_config", func(t *testing.T) {
		t0 := time.UnixMilli(0)
		got := []string{
			SpinnerGlyph(t0, false),
			SpinnerGlyph(t0.Add(500*time.Millisecond), false),
			SpinnerGlyph(t0.Add(1000*time.Millisecond), false),
			SpinnerGlyph(t0.Add(1500*time.Millisecond), false),
		}
		want := []string{"◐", "◓", "◑", "◒"}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("frame %d = %q, want %q", i, got[i], want[i])
			}
			if disabled := SpinnerGlyph(t0.Add(time.Duration(i)*500*time.Millisecond), true); disabled != "◐" {
				t.Fatalf("disabled spinner frame %d = %q, want static ◐", i, disabled)
			}
		}
	})
}

func TestLateWorkerReportAndCardCache(t *testing.T) {
	m, _ := newGoldenFixtureModel(t, Options{ThemeName: "terminal"})
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
	st := *m.store.ActiveState
	st.Window.Entries = append(st.Window.Entries, sdk.Entry{ID: "55", ThreadID: "3", Kind: subagentResultsKind, Messages: []sdk.Message{{Role: "assistant", Blocks: []sdk.Block{{Type: "text", Text: "Subagent results\nSubagent 123 · ok"}}}}})
	m.Update(threadStateMsg{token: m.threadFeed.token, threadID: "3", update: sdk.StateUpdate{Snapshot: sdk.Snapshot{Epoch: "e1", Rev: 91, State: st}}})
	if !strings.Contains(ansi.Strip(m.View().Content), "subagent #123") {
		t.Fatal("missing result placeholder")
	}
	update := func(report string) string {
		m.Update(subagentsMsg{token: m.subagentsFeed.token, threadID: "3", update: sdk.SubagentUpdate{Workers: []sdk.Subagent{{ID: "123", Title: "worker", Text: report, Status: "working"}}}})
		return ansi.Strip(m.View().Content)
	}
	for _, report := range []string{"first report", "other report"} {
		frame := update(report)
		if !strings.Contains(frame, report) || !strings.Contains(frame, "▾ worker · ok") {
			t.Fatalf("late report or committed status missing:\n%s", frame)
		}
	}
	for _, prompt := range []string{"[1]", "]", "fix it"} {
		for _, ch := range prompt {
			m.Update(tea.KeyPressMsg{Code: ch, Text: string(ch)})
		}
		if got := m.threadView.composer.Value(); got != prompt {
			t.Errorf("typed %q, got %q", prompt, got)
		}
		m.threadView.ClearComposer()
	}
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'f', Mod: tea.ModAlt})
	if cmd == nil {
		t.Fatal("missing report shortcut")
	}
	if open, ok := cmd().(OpenAgentLogMsg); !ok || open.WorkerID != "123" {
		t.Fatal("report shortcut targeted the wrong worker")
	}
	m.View()
	before := len(m.threadView.cache)
	for i := range 2 * maxCachedEntryBlocks {
		var hit cardToggle
		for _, h := range m.threadView.vp.visibleCardToggle {
			if h.id.worker == "123" {
				hit = h
				break
			}
		}
		if hit.id.worker != "123" || hit.expanded != (i%2 == 0) {
			t.Fatalf("toggle %d: %+v", i, hit)
		}
		m.threadView.toggleSubagentCard(hit)
		m.View()
	}
	if n := len(m.threadView.cache); n != before {
		t.Fatalf("cache grew from %d to %d", before, n)
	}
}

func TestSubagentSpawnCardLiveClickAndTransitions(t *testing.T) {
	m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "terminal"})
	defer m.Close()
	m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
	m.Update(tea.BackgroundColorMsg{Color: color.NRGBA{0xf8, 0xf9, 0xfb, 255}})
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

	isErrFalse := false
	st := *m.store.ActiveState
	st.Window.Entries = append(st.Window.Entries,
		sdk.Entry{
			ID: "60", ThreadID: "3", Kind: "model",
			Messages: []sdk.Message{{
				Role:        "assistant",
				TimestampMS: uint64(m.now.UnixMilli()),
				Blocks: []sdk.Block{
					{Type: "thinking", Text: "I should delegate this lookup."},
					{
						Type:      "toolCall",
						ID:        "tc-sub-1",
						Name:      "subagent",
						Arguments: json.RawMessage(`{"prompt":"Inspect burst grouping\nin transcript_vp.go","read_only":true}`),
					},
				},
			}},
		},
		sdk.Entry{
			ID: "61", ThreadID: "3", Kind: "model",
			Messages: []sdk.Message{{
				Role:        "toolResult",
				CallID:      "tc-sub-1",
				Name:        "subagent",
				IsError:     &isErrFalse,
				TimestampMS: uint64(m.now.UnixMilli()),
				Blocks:      []sdk.Block{{Type: "text", Text: "Started subagent 709. Its result arrives when you end your turn."}},
			}},
		},
	)
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 95, State: st}, m.now)

	// Before subagent roster arrives: fallback spawn card renders, no burst, not clickable yet.
	raw := m.View().Content
	assertFrameGeometry(t, raw, 140, 34)
	plain := ansi.Strip(raw)
	for _, want := range []string{"↳ reader #709 · started", "Inspect burst grouping in transcript_vp.go"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q in fallback spawn card:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "1 tool") {
		t.Fatalf("spawned subagent should not fold into a generic tool burst:\n%s", plain)
	}
	if strings.Contains(plain, "open log") {
		t.Fatalf("unrostered subagent should not advertise open log:\n%s", plain)
	}

	// Clicking unrostered spawn card must not open an empty AgentLog.
	spawnY := -1
	for y, ln := range strings.Split(plain, "\n") {
		if strings.Contains(ln, "↳ reader #709") {
			spawnY = y
			break
		}
	}
	if spawnY < 0 {
		t.Fatal("could not locate fallback spawn card row")
	}
	m.Update(tea.MouseClickMsg{X: m.railWidth() + 10, Y: spawnY, Button: tea.MouseLeft})
	_, clickCmd := m.Update(tea.MouseReleaseMsg{X: m.railWidth() + 10, Y: spawnY, Button: tea.MouseLeft})
	drainCmds(t, m, clickCmd, 2)
	if m.mainMode != MainThread {
		t.Fatalf("expected click on unrostered spawn card to stay in thread view, got mode=%v", m.mainMode)
	}

	// Roster arrives with live worker 709: card updates in place with role, model, live status, activity, and open log.
	m.Update(subagentsMsg{
		token: m.subagentsFeed.token, threadID: "3",
		update: sdk.SubagentUpdate{Workers: []sdk.Subagent{{
			ID: "709", Title: "Inspect burst grouping", CWD: "/work/hush", ReadOnly: true, Status: "reading",
			Model: "anthropic/claude-opus-4-5", Thinking: "high",
			Text: "Checking transcript.\n→ read tui/v2/transcript_vp.go",
		}}},
	})
	raw = m.View().Content
	assertFrameGeometry(t, raw, 140, 34)
	plain = ansi.Strip(raw)
	for _, want := range []string{
		"↳ reader · opus 4.5 · ◐ reading",
		"alt+f open log",
		"Inspect burst grouping in transcript_vp.go",
		"→ read tui/v2/transcript_vp.go",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q in live spawn card:\n%s", want, plain)
		}
	}
	if !strings.Contains(raw, m.palette.ChromeInk) {
		t.Fatal("expected ChromeInk surface on subagent spawn card")
	}

	// Geometry holds at narrow (80x24) and tiny (30x12) terminal sizes.
	for _, sz := range [][2]int{{80, 24}, {30, 12}, {140, 34}} {
		m.Update(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
		assertFrameGeometry(t, m.View().Content, sz[0], sz[1])
	}

	// Alt+F on empty prompt targets the live spawned worker.
	_, altCmd := m.Update(tea.KeyPressMsg{Code: 'f', Mod: tea.ModAlt})
	if altCmd == nil {
		t.Fatal("expected alt+f to emit OpenAgentLogMsg for live spawn card")
	}
	if open, ok := altCmd().(OpenAgentLogMsg); !ok || open.WorkerID != "709" {
		t.Fatalf("expected OpenAgentLogMsg for 709, got %#v", open)
	}

	// Clicking the live spawn card opens AgentLog for worker 709; Esc returns to thread.
	plain = ansi.Strip(m.View().Content)
	spawnY = -1
	for y, ln := range strings.Split(plain, "\n") {
		if strings.Contains(ln, "↳ reader · opus 4.5") {
			spawnY = y
			break
		}
	}
	if spawnY < 0 {
		t.Fatal("could not locate live spawn card row")
	}
	m.Update(tea.MouseClickMsg{X: m.railWidth() + 10, Y: spawnY, Button: tea.MouseLeft})
	_, openCmd := m.Update(tea.MouseReleaseMsg{X: m.railWidth() + 10, Y: spawnY, Button: tea.MouseLeft})
	drainCmds(t, m, openCmd, 3)
	if m.mainMode != MainAgentLog || m.agentLog.workerID != "709" {
		t.Fatalf("expected click on spawn card to open AgentLog 709, got mode=%v worker=%q", m.mainMode, m.agentLog.workerID)
	}
	_, escCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	drainCmds(t, m, escCmd, 2)
	if m.mainMode != MainThread {
		t.Fatalf("expected esc to return to MainThread, got mode=%v", m.mainMode)
	}

	// Terminal transitions update status glyph and hide live activity tail.
	for _, tc := range []struct {
		status string
		want   string
	}{
		{"ok", "✓ ok"},
		{"cancelled", "✗ cancelled"},
		{"failed", "✗ failed"},
	} {
		m.Update(subagentsMsg{
			token: m.subagentsFeed.token, threadID: "3",
			update: sdk.SubagentUpdate{Workers: []sdk.Subagent{{
				ID: "709", Title: "Inspect burst grouping", CWD: "/work/hush", ReadOnly: true, Status: tc.status,
				Model: "anthropic/claude-opus-4-5", Text: "→ read tui/v2/transcript_vp.go\nDone.",
			}}},
		})
		frame := ansi.Strip(m.View().Content)
		if !strings.Contains(frame, tc.want) {
			t.Fatalf("status=%s: expected %q in spawn card:\n%s", tc.status, tc.want, frame)
		}
		if strings.Contains(frame, "→ read tui/v2/transcript_vp.go") {
			t.Fatalf("status=%s: terminal spawn card should not show live activity line:\n%s", tc.status, frame)
		}
	}
}

func TestSubagentSpawnCardInterleavedBurstsFailedAndPlanStep(t *testing.T) {
	m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "terminal"})
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

	isErrFalse := false
	isErrTrue := true
	st := *m.store.ActiveState
	st.Window.Entries = []sdk.Entry{
		{
			ID: "1", ThreadID: "3", Kind: "pi.user",
			Messages: []sdk.Message{{Role: "user", Blocks: []sdk.Block{{Type: "text", Text: "Run checks"}}}},
		},
		{
			ID: "2", ThreadID: "3", Kind: "model",
			Messages: []sdk.Message{{
				Role: "assistant",
				Blocks: []sdk.Block{
					{Type: "toolCall", ID: "c1", Name: "read", Arguments: json.RawMessage(`{"path":"a.go"}`)},
					{Type: "toolCall", ID: "c2", Name: "subagent", Arguments: json.RawMessage(`{"prompt":"Audit \u001b[31mred\u001b[0m text","read_only":false,"worktree":"feat-x"}`)},
					{Type: "toolCall", ID: "c3", Name: "read", Arguments: json.RawMessage(`{"path":"b.go"}`)},
					{Type: "toolCall", ID: "c4", Name: "subagent", Arguments: json.RawMessage(`{"prompt":"Will fail"}`)},
					{Type: "toolCall", ID: "c5", Name: "subagent", Arguments: json.RawMessage(`{"step":"review"}`)},
				},
			}},
		},
		{
			ID: "3", ThreadID: "3", Kind: "model",
			Messages: []sdk.Message{{Role: "toolResult", CallID: "c1", Name: "read", IsError: &isErrFalse, Blocks: []sdk.Block{{Type: "text", Text: "ok"}}}},
		},
		{
			ID: "4", ThreadID: "3", Kind: "model",
			Messages: []sdk.Message{{Role: "toolResult", CallID: "c2", Name: "subagent", IsError: &isErrFalse, Blocks: []sdk.Block{{Type: "text", Text: "Started subagent 801. Its result arrives when you end your turn."}}}},
		},
		{
			ID: "5", ThreadID: "3", Kind: "model",
			Messages: []sdk.Message{{Role: "toolResult", CallID: "c3", Name: "read", IsError: &isErrFalse, Blocks: []sdk.Block{{Type: "text", Text: "ok"}}}},
		},
		{
			ID: "6", ThreadID: "3", Kind: "model",
			Messages: []sdk.Message{{Role: "toolResult", CallID: "c4", Name: "subagent", IsError: &isErrTrue, Blocks: []sdk.Block{{Type: "text", Text: "Subagent start limit reached."}}}},
		},
		{
			ID: "7", ThreadID: "3", Kind: "model",
			Messages: []sdk.Message{{Role: "toolResult", CallID: "c5", Name: "subagent", IsError: &isErrFalse, Blocks: []sdk.Block{{Type: "text", Text: "Started subagent 802. Its result arrives when you end your turn."}}}},
		},
	}
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 100, State: st}, m.now)

	raw := m.View().Content
	assertFrameGeometry(t, raw, 140, 34)
	plain := ansi.Strip(raw)
	for _, want := range []string{
		"▸ read 1",
		"↳ worker #801 · ⌥ feat-x · started",
		"Audit ␛[31mred␛[0m text",
		"▸ read 1 · 1 tool · 1 failed",
		"↳ step review · started",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q in transcript:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "Will fail") {
		t.Fatalf("failed subagent call should stay inside collapsed burst, not render a spawn card:\n%s", plain)
	}
	// Unrostered plan step card must not duplicate "step review" on a second line.
	if got := strings.Count(plain, "step review"); got != 1 {
		t.Fatalf("expected step review once on unrostered plan-step card, got %d:\n%s", got, plain)
	}
}

func TestSubagentSpawnCardBackfillModelRefAndLongWorktree(t *testing.T) {
	m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "terminal"})
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})

	isErrFalse := false
	// Initial window starts at the toolResult without its preceding assistant toolCall.
	st := *m.store.ActiveState
	st.Window.Entries = []sdk.Entry{{
		ID: "90", ThreadID: "3", Kind: "model",
		Messages: []sdk.Message{{
			Role: "toolResult", CallID: "c-backfill", Name: "subagent", IsError: &isErrFalse,
			Blocks: []sdk.Block{{Type: "text", Text: "Started subagent 955. Its result arrives when you end your turn."}},
		}},
	}}
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 110, State: st}, m.now)
	before := ansi.Strip(m.View().Content)
	if !strings.Contains(before, "↳ reader #955 · started") {
		t.Fatalf("expected pre-backfill fallback card:\n%s", before)
	}

	// Backfill prepends the assistant toolCall with model_ref control chars, writable flag, and a very long worktree name.
	m.store.ApplyHistory("3", sdk.HistoryPage{
		Entries: []sdk.Entry{{
			ID: "89", ThreadID: "3", Kind: "model",
			Messages: []sdk.Message{{
				Role: "assistant",
				Blocks: []sdk.Block{{
					Type: "toolCall", ID: "c-backfill", Name: "subagent",
					Arguments: json.RawMessage(`{"prompt":"Backfilled prompt","read_only":false,"worktree":"feature/very-long-worktree-branch-name-that-would-clip-status","model_ref":{"provider":"p\u001b[31m","modelId":"claude-\n"}}`),
				}},
			}},
		}},
	})
	raw := m.View().Content
	assertFrameGeometry(t, raw, 80, 24)
	plain := ansi.Strip(raw)
	for _, want := range []string{"↳ worker #955", "started", "Backfilled prompt"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q after history backfill:\n%s", want, plain)
		}
	}
	if strings.Contains(raw, "\x1b[31m") {
		t.Fatalf("raw ESC sequence from model_ref leaked into rendered output")
	}
}

func TestSubagentSpawnCardThemesAndSurfaces(t *testing.T) {
	isErrFalse := false
	for _, bg := range []struct {
		name string
		c    color.Color
	}{
		{"dark", color.NRGBA{0x0e, 0x11, 0x16, 255}},
		{"light", color.NRGBA{0xf8, 0xf9, 0xfb, 255}},
	} {
		for _, fill := range []FillMode{FillOn, FillOff} {
			for _, surf := range []theme.SurfaceMode{theme.SurfaceTransparent, theme.SurfaceTinted, theme.SurfaceSolid} {
				t.Run(fmt.Sprintf("%s_%s_%s", bg.name, fill, surf), func(t *testing.T) {
					m, _ := newGoldenFixtureModel(t, Options{Fills: fill, ThemeName: "terminal"})
					defer m.Close()
					m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
					m.Update(tea.BackgroundColorMsg{Color: bg.c})
					m.palette.Refresh(theme.NamedTheme{Name: theme.TerminalName, Surface: surf}, fill)
					m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})

					st := *m.store.ActiveState
					st.Window.Entries = append(st.Window.Entries,
						sdk.Entry{
							ID: "70", ThreadID: "3", Kind: "model",
							Messages: []sdk.Message{{Role: "assistant", Blocks: []sdk.Block{{
								Type: "toolCall", ID: "tc1", Name: "subagent",
								Arguments: json.RawMessage(`{"prompt":"Verify surface contrast","read_only":true}`),
							}}}},
						},
						sdk.Entry{
							ID: "71", ThreadID: "3", Kind: "model",
							Messages: []sdk.Message{{Role: "toolResult", CallID: "tc1", Name: "subagent", IsError: &isErrFalse,
								Blocks: []sdk.Block{{Type: "text", Text: "Started subagent 901. Its result arrives when you end your turn."}}}},
						},
					)
					m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 101, State: st}, m.now)
					m.store.ApplySubagents("3", sdk.SubagentUpdate{
						Workers: []sdk.Subagent{{
							ID: "901", Title: "reader", CWD: "/work/hush", ReadOnly: true, Status: "working",
							Model: "anthropic/claude-opus-4-5", Text: "→ read tui/v2/subagent_card.go",
						}},
					}, m.now)
					raw := m.View().Content
					assertFrameGeometry(t, raw, 80, 24)
					plain := ansi.Strip(raw)
					if !strings.Contains(plain, "↳ reader · opus 4.5 · ◐ working") {
						t.Fatalf("missing spawn card header:\n%s", plain)
					}
				})
			}
		}
	}
}

func TestLatestVisibleCardWorkerPrefersBottomCard(t *testing.T) {
	m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "terminal"})
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

	isErrFalse := false
	st := *m.store.ActiveState
	st.Window.Entries = append(st.Window.Entries,
		sdk.Entry{
			ID: "80", ThreadID: "3", Kind: "model",
			Messages: []sdk.Message{{Role: "toolResult", CallID: "c1", Name: "subagent", IsError: &isErrFalse,
				Blocks: []sdk.Block{{Type: "text", Text: "Started subagent 11. Its result arrives when you end your turn."}}}},
		},
		sdk.Entry{
			ID: "81", ThreadID: "3", Kind: subagentResultsKind,
			Messages: []sdk.Message{{Role: "assistant", Blocks: []sdk.Block{{Type: "text", Text: "Subagent results\nSubagent 12 · ok"}}}},
		},
	)
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 102, State: st}, m.now)
	m.store.ApplySubagents("3", sdk.SubagentUpdate{
		Workers: []sdk.Subagent{
			{ID: "11", Title: "first", CWD: "/work/hush", ReadOnly: true, Status: "ok"},
			{ID: "12", Title: "second", CWD: "/work/hush", ReadOnly: true, Status: "ok", Text: sampleLongReview},
		},
	}, m.now)
	_ = m.View()

	_, cmd := m.Update(tea.KeyPressMsg{Code: 'f', Mod: tea.ModAlt})
	if cmd == nil {
		t.Fatal("expected alt+f command")
	}
	if open, ok := cmd().(OpenAgentLogMsg); !ok || open.WorkerID != "12" {
		t.Fatalf("expected alt+f to target bottom-most card worker 12, got %#v", open)
	}
}
