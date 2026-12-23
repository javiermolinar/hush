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
		if m.palette.Chrome != theme.RGB(0xedf4ef) {
			t.Fatalf("Chrome = %#v, want #edf4ef (shared header/code Chrome untouched)", m.palette.Chrome)
		}
		if m.palette.Sidebar != theme.RGB(0xe3ece8) {
			t.Fatalf("Sidebar = %#v, want #e3ece8 (Aurora light sidebar)", m.palette.Sidebar)
		}
		if m.palette.SidebarGroup != theme.RGB(0xccded6) {
			t.Fatalf("SidebarGroup = %#v, want #ccded6 (Aurora light active group)", m.palette.SidebarGroup)
		}
		if m.palette.SidebarSelected != theme.RGB(0x08655c) || m.palette.SidebarSelectedFg != theme.RGB(0xf5fffa) {
			t.Fatalf("SidebarSelected = (%#v, %#v), want (#08655c, #f5fffa)", m.palette.SidebarSelected, m.palette.SidebarSelectedFg)
		}

		frame := m.View().Content
		assertFrameGeometry(t, frame, 140, 30)
		lines := strings.Split(frame, "\n")

		// `open` header uses SidebarGroupInk (#CCDED6); active open session uses solid SidebarSelectedInk (#08655C) + bold #F5FFFA.
		openHdrLine := lines[m.lastTopH+m.rail.openStartY]
		openHdrRail := strings.SplitN(openHdrLine, m.palette.V2().RailDividerGlyph, 2)[0]
		if !strings.HasPrefix(openHdrRail, m.palette.SidebarGroupInk) {
			t.Fatalf("expected `open` header painted with SidebarGroupInk, got %q", openHdrRail)
		}
		activeLine := lines[m.lastTopH+m.rail.openStartY+1]
		railPart := strings.SplitN(activeLine, m.palette.V2().RailDividerGlyph, 2)[0]
		if !strings.Contains(railPart, m.palette.SidebarSelectedInk) {
			t.Fatalf("expected active open row painted with solid SidebarSelectedInk, got %q", railPart)
		}
		if !strings.Contains(railPart, m.palette.SidebarSelectedRoles[theme.RoleStrong].Ink.Start) {
			t.Fatalf("expected selected row label in bold #F5FFFA, got %q", railPart)
		}
		if strings.Contains(railPart, theme.ReverseSelection.Start) {
			t.Fatalf("active open row must not emit reverse video: %q", railPart)
		}

		// Non-open rail rows carry the SidebarInk (#E3ECE8) tint.
		wsRow := lines[m.lastTopH+m.rail.openEndY+1]
		wsRail := strings.SplitN(wsRow, m.palette.V2().RailDividerGlyph, 2)[0]
		if !strings.HasPrefix(wsRail, m.palette.SidebarInk) {
			t.Fatalf("expected left rail row painted with SidebarInk, got %q", wsRail)
		}

		// Focusing the rail switches the divider to FocusLeftGlyph and still avoids reverse video.
		m.setFocus(FocusRail)
		railFrame := m.View().Content
		assertFrameGeometry(t, railFrame, 140, 30)
		if strings.Contains(railFrame, theme.ReverseSelection.Start) {
			t.Fatalf("rail-focused frame must not emit reverse video when fills are enabled")
		}
	})

	t.Run("explicit_fill_off_uses_accent_bar_and_bold_label_without_reverse_video", func(t *testing.T) {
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
		if strings.Contains(railPart, "\x1b[48;") {
			t.Fatalf("FillOff rail row must not paint background fills: %q", railPart)
		}
		if !strings.Contains(railPart, m.palette.Ink(theme.RoleAccent, "▎")) {
			t.Fatalf("expected accent left bar under FillOff, got %q", railPart)
		}
		if !strings.Contains(railPart, m.palette.Roles[theme.RoleStrong].Ink.Start) {
			t.Fatalf("expected bold RoleStrong label under FillOff, got %q", railPart)
		}
		// Focusing the rail under FillOff also uses accent bar + bold, never reverse video.
		m.setFocus(FocusRail)
		focusedFrame := m.View().Content
		if strings.Contains(focusedFrame, theme.ReverseSelection.Start) {
			t.Fatal("rail-focused selection under FillOff must not use reverse video")
		}
	})

	t.Run("dark_mode_elevated_chrome_and_rail_section_hairlines", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{Fills: FillAuto, ThemeName: "terminal"})
		defer m.Close()
		m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
		m.Update(tea.BackgroundColorMsg{Color: theme.RGB(0x0e1116)})
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})

		if m.palette.Chrome != theme.RGB(0x10232e) {
			t.Fatalf("dark Chrome = %#v, want #10232e (Aurora ink navy)", m.palette.Chrome)
		}
		if m.palette.Group == nil || m.palette.Group == m.palette.Chrome {
			t.Fatalf("expected distinct dark Group tint, got %#v", m.palette.Group)
		}
		if m.palette.Highlight == nil || m.palette.Highlight == m.palette.Group {
			t.Fatalf("expected distinct dark Highlight tint, got %#v", m.palette.Highlight)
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

func TestSidebarThemeSwitchAmberVsGreenLightAndDark(t *testing.T) {
	for _, tc := range []struct {
		name string
		bg   color.NRGBA
	}{
		{"light", theme.RGB(0xffffff)},
		{"dark", theme.RGB(0x0e1116)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "gruvbox"})
			defer m.Close()
			m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
			m.Update(tea.BackgroundColorMsg{Color: tc.bg})
			m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})

			amberChrome, amberGroup, amberHi := m.palette.SidebarInk, m.palette.SidebarGroupInk, m.palette.SidebarSelectedInk
			amberFrame := m.View().Content
			assertFrameGeometry(t, amberFrame, 140, 30)

			// Switch to green (keanu) on the exact same terminal background.
			keanu, _ := theme.Preset("keanu")
			m.Update(PreviewThemeMsg{Theme: themePreview{theme: keanu, fills: FillOn}})
			greenChrome, greenGroup, greenHi := m.palette.SidebarInk, m.palette.SidebarGroupInk, m.palette.SidebarSelectedInk
			greenFrame := m.View().Content
			assertFrameGeometry(t, greenFrame, 140, 30)

			// Sidebar fills must visibly change between amber and green.
			if amberChrome == greenChrome || amberGroup == greenGroup || amberHi == greenHi {
				t.Fatalf("sidebar fills did not change between amber and green: amber=(%q,%q,%q) green=(%q,%q,%q)",
					amberChrome, amberGroup, amberHi, greenChrome, greenGroup, greenHi)
			}

			// Verify 3-tier sidebar progression + transparent transcript in both frames.
			for _, check := range []struct {
				label                string
				frame                string
				chrome, group, hiInk string
			}{
				{"amber", amberFrame, amberChrome, amberGroup, amberHi},
				{"green", greenFrame, greenChrome, greenGroup, greenHi},
			} {
				lines := strings.Split(check.frame, "\n")
				div := m.palette.V2().RailDividerGlyph

				openHdr := strings.SplitN(lines[m.lastTopH+m.rail.openStartY], div, 2)
				activeRow := strings.SplitN(lines[m.lastTopH+m.rail.openStartY+1], div, 2)
				wsRow := strings.SplitN(lines[m.lastTopH+m.rail.openEndY+1], div, 2)

				if !strings.HasPrefix(wsRow[0], check.chrome) {
					t.Errorf("%s: sidebar row missing SidebarInk", check.label)
				}
				if !strings.HasPrefix(openHdr[0], check.group) {
					t.Errorf("%s: `open` group header missing SidebarGroupInk", check.label)
				}
				if !strings.HasPrefix(activeRow[0], check.hiInk) || !strings.Contains(ansi.Strip(activeRow[0]), "▎") {
					t.Errorf("%s: selected session missing SidebarSelectedInk or accent bar: %q", check.label, activeRow[0])
				}
				// Plain transcript row on the right of the divider must remain transparent (no 48; bg fill).
				if len(activeRow) == 2 && strings.Contains(activeRow[1], "\x1b[48;") {
					t.Errorf("%s: transcript row painted a background fill instead of staying transparent: %q", check.label, activeRow[1])
				}
			}
		})
	}
}

func TestLightSidebarSolidAccentSelectionAuroraAndKeanu(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wantSelBg color.NRGBA
		wantSb    color.NRGBA // optional exact check
		wantGroup color.NRGBA // optional exact check
		wantFg    color.NRGBA // optional exact check
	}{
		{"aurora", theme.RGB(0x08655c), theme.RGB(0xe3ece8), theme.RGB(0xccded6), theme.RGB(0xf5fffa)},
		{"keanu", theme.RGB(0x007b00), color.NRGBA{}, color.NRGBA{}, color.NRGBA{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: tc.name})
			defer m.Close()
			m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
			m.Update(tea.BackgroundColorMsg{Color: theme.RGB(0xffffff)})
			m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})

			if !m.palette.SidebarSolidSelected {
				t.Fatalf("%s: expected SidebarSolidSelected=true in light mode with fills on", tc.name)
			}
			if m.palette.SidebarSelected != tc.wantSelBg {
				t.Fatalf("%s: SidebarSelected = %#v, want %#v", tc.name, m.palette.SidebarSelected, tc.wantSelBg)
			}
			if tc.wantSb.A != 0 && m.palette.Sidebar != tc.wantSb {
				t.Fatalf("%s: Sidebar = %#v, want %#v", tc.name, m.palette.Sidebar, tc.wantSb)
			}
			if tc.wantGroup.A != 0 && m.palette.SidebarGroup != tc.wantGroup {
				t.Fatalf("%s: SidebarGroup = %#v, want %#v", tc.name, m.palette.SidebarGroup, tc.wantGroup)
			}
			if tc.wantFg.A != 0 && m.palette.SidebarSelectedFg != tc.wantFg {
				t.Fatalf("%s: SidebarSelectedFg = %#v, want %#v", tc.name, m.palette.SidebarSelectedFg, tc.wantFg)
			}

			// Verify both unfocused sidebar (composer focused) and focused sidebar
			// (rail cursor on the active `open` session)!
			for _, focus := range []FocusZone{FocusComposer, FocusRail} {
				if focus == FocusRail {
					m.rail.FocusByKey("open:3")
				}
				m.setFocus(focus)
				frame := m.View().Content
				assertFrameGeometry(t, frame, 140, 30)
				lines := strings.Split(frame, "\n")

				// Header row (row 0) must still use shared Chrome, NOT the darker Sidebar fill.
				if !strings.HasPrefix(lines[0], m.palette.ChromeInk) {
					t.Errorf("%s/%v: header must stay on ChromeInk, got %q", tc.name, focus, lines[0])
				}

				div := m.palette.V2().RailDividerGlyph
				if focus == FocusRail {
					div = m.palette.V2().FocusLeftGlyph
				}
				openHdr := strings.SplitN(lines[m.lastTopH+m.rail.openStartY], div, 2)
				activeRow := strings.SplitN(lines[m.lastTopH+m.rail.openStartY+1], div, 2)
				wsRow := strings.SplitN(lines[m.lastTopH+m.rail.openEndY+1], div, 2)

				// Only the single selected row gets the solid accent fill; sidebar & group stay subtle.
				solidCount := 0
				for _, line := range lines[m.lastTopH:] {
					left := strings.SplitN(line, div, 2)[0]
					if strings.Contains(left, m.palette.SidebarSelectedInk) {
						solidCount++
					}
				}
				if solidCount != 1 {
					t.Errorf("%s/%v: expected exactly 1 solid-accent selected row in sidebar, got %d", tc.name, focus, solidCount)
				}
				if !strings.HasPrefix(wsRow[0], m.palette.SidebarInk) || strings.Contains(wsRow[0], m.palette.SidebarSelectedInk) {
					t.Errorf("%s/%v: workspace row must use subtle SidebarInk only", tc.name, focus)
				}
				if !strings.HasPrefix(openHdr[0], m.palette.SidebarGroupInk) || strings.Contains(openHdr[0], m.palette.SidebarSelectedInk) {
					t.Errorf("%s/%v: `open` header must use subtle SidebarGroupInk only", tc.name, focus)
				}
				if !strings.HasPrefix(activeRow[0], m.palette.SidebarSelectedInk) {
					t.Errorf("%s/%v: selected session must use solid SidebarSelectedInk (%q), got %q", tc.name, focus, m.palette.SidebarSelectedInk, activeRow[0])
				}
				if !strings.Contains(activeRow[0], m.palette.SidebarSelectedRoles[theme.RoleStrong].Ink.Start) {
					t.Errorf("%s/%v: selected session label must use bold contrasting foreground", tc.name, focus)
				}
				// Selected row's running icon and trailing elapsed timestamp must use readable SidebarSelectedRoles.
				if !strings.Contains(activeRow[0], m.palette.SidebarSelectedRoles[theme.RoleRunning].Ink.Start) {
					t.Errorf("%s/%v: selected session icon must use readable SidebarSelectedRoles[RoleRunning]", tc.name, focus)
				}
				if !strings.Contains(activeRow[0], m.palette.SidebarSelectedRoles[theme.RoleQuiet].Ink.Start) {
					t.Errorf("%s/%v: selected session trailing timestamp must use readable SidebarSelectedRoles[RoleQuiet]", tc.name, focus)
				}
				// Main transcript must remain transparent.
				if len(activeRow) == 2 && strings.Contains(activeRow[1], "\x1b[48;") {
					t.Errorf("%s/%v: transcript painted a background fill: %q", tc.name, focus, activeRow[1])
				}
			}
		})
	}
}
