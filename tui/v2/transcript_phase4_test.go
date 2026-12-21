package v2

import (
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
