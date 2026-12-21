package v2

import (
	"image/color"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

func TestPhase2RailPolish(t *testing.T) {
	t.Run("duplicate_titles_disambiguated_and_subagent_excluded_from_open", func(t *testing.T) {
		s := NewStore("/work/hush")
		now := time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC)
		rows := []sdk.ThreadDirectoryRow{
			{ID: "10", Title: "bars rendered", Status: "running", LastMessageMS: 5000, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/hush"}},
			{ID: "9", Title: "bars rendered", Status: "done", LastMessageMS: 4000, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/hush"}},
			{ID: "8", Title: "bars rendered", Status: "idle", LastMessageMS: 3000, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/hush"}},
			{ID: "7", Title: "v1 opening", Status: "done", LastMessageMS: 2000, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/hush"}},
		}
		wss := []*sdk.ThreadWorkspace{
			{ID: "ws:hush", Name: "hush"},
			{ID: "ws:hush", Name: "hush"},
			{ID: "ws:hush", Name: "hush"},
			{ID: "ws:hush", Name: "hush"},
		}
		s.ApplyDirectory(rows, wss, now)

		if got := s.DisplayTitle("10"); got != "bars rendered" {
			t.Fatalf("newest duplicate = %q, want %q", got, "bars rendered")
		}
		if got := s.DisplayTitle("9"); got != "bars rendered ·2" {
			t.Fatalf("second duplicate = %q, want %q", got, "bars rendered ·2")
		}
		if got := s.DisplayTitle("8"); got != "bars rendered ·3" {
			t.Fatalf("third duplicate = %q, want %q", got, "bars rendered ·3")
		}
		if got := s.DisplayTitle("7"); got != "v1 opening" {
			t.Fatalf("unique title = %q, want %q", got, "v1 opening")
		}

		// Subagent thread is not auto-added to open, only added on explicit SelectOpenThread.
		s.Threads["7"].IsSubagent = true
		s.AddOpenThread("7")
		if len(s.OpenThreads()) != 0 {
			t.Fatalf("expected subagent thread excluded from AddOpenThread, got %+v", s.OpenThreads())
		}
		s.SelectOpenThread("7")
		if len(s.OpenThreads()) != 1 || s.OpenThreads()[0].ThreadID != "7" {
			t.Fatalf("expected explicit SelectOpenThread to add subagent thread, got %+v", s.OpenThreads())
		}
	})

	t.Run("agent_label_never_uses_raw_prompt_sentence", func(t *testing.T) {
		cases := []struct {
			worker sdk.Subagent
			want   string
		}{
			{
				worker: sdk.Subagent{Title: "reviewer", Model: "anthropic/claude-opus-4-5", ReadOnly: true},
				want:   "reviewer · opus 4.5",
			},
			{
				worker: sdk.Subagent{
					Title:    "Review the uncommitted Lip Gloss v2 overhaul prototype in this worktree and flag bugs",
					Model:    "amazon-bedrock/anthropic.claude-opus-5-5",
					ReadOnly: true,
				},
				want: "reader · opus 5.5",
			},
			{
				worker: sdk.Subagent{
					Title:    "Audit security boundaries in backend/src/workspace-trust.ts for path traversal",
					Model:    "anthropic/claude-sonnet-4",
					ReadOnly: true,
				},
				want: "reader · sonnet 4",
			},
			{
				worker: sdk.Subagent{
					Title:    "Investigate where theme roles are defined across tui/",
					Model:    "openai/gpt-5",
					ReadOnly: true,
				},
				want: "reader · gpt-5",
			},
			{
				worker: sdk.Subagent{
					Title:    "Implement the new responsive rail width and update goldens",
					Model:    "anthropic/claude-opus-4-5-20250514",
					ReadOnly: false,
				},
				want: "worker · opus 4.5",
			},
		}
		for _, tc := range cases {
			if got := FormatAgentLabel(tc.worker); got != tc.want {
				t.Errorf("FormatAgentLabel(%q, %q) = %q, want %q", tc.worker.Title, tc.worker.Model, got, tc.want)
			}
		}
	})

	t.Run("responsive_rail_width_and_single_highlight", func(t *testing.T) {
		if got := RailWidthFor(130); got != 26 {
			t.Fatalf("RailWidthFor(130) = %d, want 26", got)
		}
		if got := RailWidthFor(149); got != 26 {
			t.Fatalf("RailWidthFor(149) = %d, want 26", got)
		}
		if got := RailWidthFor(165); got <= 26 || got >= 32 {
			t.Fatalf("RailWidthFor(165) = %d, want between 27 and 31", got)
		}
		if got := RailWidthFor(180); got != 32 {
			t.Fatalf("RailWidthFor(180) = %d, want 32", got)
		}
		if got := RailWidthFor(220); got != 32 {
			t.Fatalf("RailWidthFor(220) = %d, want 32", got)
		}

		m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "terminal"})
		defer m.Close()
		m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
		m.Update(tea.BackgroundColorMsg{Color: color.NRGBA{0x0e, 0x11, 0x16, 255}})
		m.Update(tea.WindowSizeMsg{Width: 184, Height: 34})
		frame := m.View().Content
		assertFrameGeometry(t, frame, 184, 34)

		// Verify divider sits at visual cell column 32 (railWidth == 32 at 184 cols).
		firstRow := ansi.Strip(strings.Split(frame, "\n")[0])
		idx := strings.IndexRune(firstRow, '│')
		if idx < 0 || ansi.StringWidth(firstRow[:idx]) != 32 {
			t.Fatalf("expected rail divider at cell col 32 for 184-col terminal, got %d: %q", ansi.StringWidth(firstRow[:max(0, idx)]), firstRow)
		}

		// Verify strictly ONE row in the rail carries the 1-col blue cursor left bar "▎".
		barCount := 0
		for _, line := range strings.Split(frame, "\n") {
			railPart := ansi.Strip(strings.SplitN(line, m.palette.V2().RailDividerGlyph, 2)[0])
			if strings.HasPrefix(railPart, "▎") {
				barCount++
			}
		}
		if barCount != 1 {
			t.Fatalf("expected exactly 1 cursor-bar rail row (composer focused), got %d", barCount)
		}

		// Focus rail and move cursor down: still strictly ONE cursor-bar row.
		m.setFocus(FocusRail)
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		railFrame := m.View().Content
		assertFrameGeometry(t, railFrame, 184, 34)
		barCount = 0
		for _, line := range strings.Split(railFrame, "\n") {
			railPart := ansi.Strip(strings.SplitN(line, m.palette.V2().FocusLeftGlyph, 2)[0])
			if strings.HasPrefix(railPart, "▎") {
				barCount++
			}
		}
		if barCount != 1 {
			t.Fatalf("expected exactly 1 cursor-bar rail row (rail focused), got %d", barCount)
		}
		_ = theme.FillOn
	})
}

func TestCompactFilterQuery(t *testing.T) {
	for _, width := range []int{80, 50} {
		m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "terminal"})
		t.Cleanup(m.Close)
		m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		m.Update(FocusRailMsg{})
		for _, ch := range "/zzxy" {
			m.Update(tea.KeyPressMsg{Code: ch, Text: string(ch)})
		}
		frame := m.View().Content
		assertFrameGeometry(t, frame, width, 24)
		if !strings.Contains(ansi.Strip(frame), "/ zzxy") {
			t.Errorf("missing filter at %d columns: %s", width, ansi.Strip(frame))
		}
		if width == 80 {
			assertGolden(t, "narrow-filter", frame, width, 24)
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		if strings.Contains(ansi.Strip(m.View().Content), "zzxy") {
			t.Fatal("filter text persisted after Escape")
		}
	}
}

func TestRailCursorMatchesFullRender(t *testing.T) {
	m, _ := new28WorkspacePolishFixture(t)
	defer m.Close()
	for _, width := range []int{140, 80} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		m.Update(FocusRailMsg{})
		m.View()
		for i := range 40 {
			code := tea.KeyDown
			if i >= 20 {
				code = tea.KeyUp
			}
			m.Update(tea.KeyPressMsg{Code: code})
			got := m.View().Content
			m.rail.cacheValid = false
			if want := m.View().Content; got != want {
				t.Fatalf("cursor or scroll highlight stale at %d columns after move %d", width, i)
			}
		}
	}
}

func TestLightModeRailTintAndSelectionNoReverseInRexAndFillOff(t *testing.T) {
	t.Run("rex_auto_uses_subtle_rail_tint_and_periwinkle_selection", func(t *testing.T) {
		t.Setenv("TERM_PROGRAM", "rex")
		m, _ := newGoldenFixtureModel(t, Options{Fills: FillAuto, ThemeName: "terminal"})
		defer m.Close()
		m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
		m.Update(tea.BackgroundColorMsg{Color: theme.RGB(0xffffff)})
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})

		if !m.palette.Fills || !m.palette.Light {
			t.Fatalf("expected light mode fills enabled in Rex with FillAuto, got Light=%v Fills=%v", m.palette.Light, m.palette.Fills)
		}
		if m.palette.Chrome != theme.RGB(0xf6f7f9) {
			t.Fatalf("Chrome = %#v, want #f6f7f9", m.palette.Chrome)
		}
		if m.palette.Highlight != theme.RGB(0xd0def7) {
			t.Fatalf("Highlight = %#v, want #d0def7", m.palette.Highlight)
		}

		frame := m.View().Content
		assertFrameGeometry(t, frame, 140, 30)
		lines := strings.Split(frame, "\n")

		// Active open row (composer focused) uses soft periwinkle HighlightInk, never reverse video.
		activeLine := lines[m.lastTopH+m.rail.openStartY+1]
		railPart := strings.SplitN(activeLine, m.palette.V2().RailDividerGlyph, 2)[0]
		if !strings.Contains(railPart, m.palette.HighlightInk) {
			t.Fatalf("expected active open row painted with HighlightInk (#d0def7), got %q", railPart)
		}
		if strings.Contains(railPart, theme.ReverseSelection.Start) {
			t.Fatalf("active open row must not emit reverse video: %q", railPart)
		}

		// Non-open rail rows carry the barely-there #f6f7f9 ChromeInk tint.
		wsRow := lines[m.lastTopH+m.rail.openEndY+1]
		wsRail := strings.SplitN(wsRow, m.palette.V2().RailDividerGlyph, 2)[0]
		if !strings.HasPrefix(wsRail, m.palette.ChromeInk) {
			t.Fatalf("expected left rail row painted with ChromeInk (#f6f7f9), got %q", wsRail)
		}

		// Focusing the rail switches the divider to FocusLeftGlyph and still avoids reverse video.
		m.setFocus(FocusRail)
		railFrame := m.View().Content
		assertFrameGeometry(t, railFrame, 140, 30)
		if strings.Contains(railFrame, theme.ReverseSelection.Start) {
			t.Fatalf("rail-focused frame must not emit reverse video when fills are enabled")
		}
	})

	t.Run("explicit_fill_off_unfocused_active_row_avoids_reverse_video", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{Fills: FillOff, ThemeName: "terminal"})
		defer m.Close()
		m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
		m.Update(tea.BackgroundColorMsg{Color: theme.RGB(0xffffff)})
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})

		if m.palette.Fills {
			t.Fatal("expected Fills=false under FillOff")
		}
		frame := m.View().Content
		assertFrameGeometry(t, frame, 140, 30)
		lines := strings.Split(frame, "\n")
		activeLine := lines[m.lastTopH+m.rail.openStartY+1]
		railPart := strings.SplitN(activeLine, m.palette.V2().RailDividerGlyph, 2)[0]
		if strings.Contains(railPart, theme.ReverseSelection.Start) {
			t.Fatalf("unfocused active rail row must not emit reverse video under FillOff: %q", railPart)
		}
		if !strings.Contains(ansi.Strip(railPart), "›") {
			t.Fatalf("expected › active marker under FillOff, got %q", ansi.Strip(railPart))
		}
	})

	t.Run("dark_mode_elevated_chrome_and_rail_section_hairlines", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{Fills: FillAuto, ThemeName: "terminal"})
		defer m.Close()
		m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
		m.Update(tea.BackgroundColorMsg{Color: theme.RGB(0x0e1116)})
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})

		if m.palette.Chrome != theme.RGB(0x151a22) {
			t.Fatalf("dark Chrome = %#v, want #151a22", m.palette.Chrome)
		}
		if m.palette.Highlight != theme.RGB(0x1e2840) {
			t.Fatalf("dark Highlight = %#v, want #1e2840", m.palette.Highlight)
		}

		frame := m.View().Content
		assertFrameGeometry(t, frame, 140, 30)
		lines := strings.Split(frame, "\n")
		wantRule := strings.Repeat("─", m.railWidth())
		ruleCount := 0
		for _, line := range lines[m.lastTopH:] {
			railPart := strings.SplitN(line, m.palette.V2().RailDividerGlyph, 2)[0]
			if ansi.Strip(railPart) == wantRule {
				if !strings.Contains(railPart, m.palette.RailDividerInk.Start) || !strings.HasPrefix(railPart, m.palette.ChromeInk) {
					t.Fatalf("expected rail section hairline painted in RailDividerInk on ChromeInk, got %q", railPart)
				}
				ruleCount++
			}
		}
		if ruleCount != 2 {
			t.Fatalf("expected 2 rail section hairlines (above PLANS and AGENTS), got %d", ruleCount)
		}
	})
}
