package v2

import (
	"fmt"
	"image/color"
	"regexp"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

var reTrueColorBg = regexp.MustCompile(`48;2;(\d+);(\d+);(\d+)`)

func rgbTriple(c color.Color) string {
	if c == nil {
		return ""
	}
	r, g, b, _ := c.RGBA()
	return fmt.Sprintf("%d;%d;%d", r>>8, g>>8, b>>8)
}

// assertSurfaceBudget verifies that every 24-bit background colour emitted in
// frame belongs strictly to {Chrome, Group, Ground, Highlight, Sidebar*, pill fills}.
func assertSurfaceBudget(t *testing.T, label, frame string, pal *theme.Palette) {
	t.Helper()
	allowed := map[string]string{
		rgbTriple(pal.Chrome):                    "Chrome",
		rgbTriple(pal.Group):                     "Group",
		rgbTriple(pal.Ground):                    "Ground",
		rgbTriple(pal.Highlight):                 "Highlight",
		rgbTriple(pal.Sidebar):                   "Sidebar",
		rgbTriple(pal.SidebarGroup):              "SidebarGroup",
		rgbTriple(pal.SidebarSelected):           "SidebarSelected",
		rgbTriple(pal.Swatch(theme.RoleAccent)):  "PillAccent",
		rgbTriple(pal.Swatch(theme.RoleRunning)): "PillRunning",
		rgbTriple(pal.Swatch(theme.RoleWarning)): "PillWarning",
		rgbTriple(pal.Swatch(theme.RoleSuccess)): "PillSuccess",
		rgbTriple(pal.Swatch(theme.RoleError)):   "PillError",
	}
	delete(allowed, "")
	for _, m := range reTrueColorBg.FindAllStringSubmatch(frame, -1) {
		triple := m[1] + ";" + m[2] + ";" + m[3]
		if _, ok := allowed[triple]; !ok {
			t.Errorf("%s: unexpected background RGB %s outside allowed surfaces", label, triple)
			break
		}
	}
}

// assertHeaderRowChrome walks every visible cell in rawLine and verifies that
// its active 24-bit background colour is Chrome (or PillAccent/PillRunning for
// header brand/status pills) across the entire width with zero unpainted gaps.
func assertHeaderRowChrome(t *testing.T, label, rawLine string, pal *theme.Palette) {
	t.Helper()
	chromeRGB := rgbTriple(pal.Chrome)
	allowed := map[string]bool{
		chromeRGB:                                true,
		rgbTriple(pal.Swatch(theme.RoleAccent)):  true,
		rgbTriple(pal.Swatch(theme.RoleRunning)): true,
		rgbTriple(pal.Swatch(theme.RoleWarning)): true,
		rgbTriple(pal.Swatch(theme.RoleSuccess)): true,
		rgbTriple(pal.Swatch(theme.RoleError)):   true,
	}
	curBg := ""
	col := 0
	for i := 0; i < len(rawLine); {
		if rawLine[i] == '\x1b' && i+1 < len(rawLine) && rawLine[i+1] == '[' {
			end := strings.IndexByte(rawLine[i:], 'm')
			if end < 0 {
				break
			}
			seq := rawLine[i+2 : i+end]
			if seq == "" || seq == "0" {
				curBg = ""
			} else {
				parts := strings.Split(seq, ";")
				for j := 0; j < len(parts); j++ {
					switch parts[j] {
					case "", "0", "49":
						curBg = ""
					case "48":
						if j+4 < len(parts) && parts[j+1] == "2" {
							curBg = parts[j+2] + ";" + parts[j+3] + ";" + parts[j+4]
							j += 4
						}
					}
				}
			}
			i += end + 1
			continue
		}
		// Advance one UTF-8 rune.
		rEnd := i + 1
		for rEnd < len(rawLine) && (rawLine[rEnd]&0xc0) == 0x80 {
			rEnd++
		}
		if !allowed[curBg] {
			t.Errorf("%s: header col %d (%q) has bg=%q, want Chrome (%s) or pill fill", label, col, rawLine[i:rEnd], curBg, chromeRGB)
			return
		}
		col++
		i = rEnd
	}
	if col == 0 {
		t.Errorf("%s: empty header row", label)
	}
}

func TestThreeBandLayoutInvariants(t *testing.T) {
	modes := []struct {
		name   string
		bg, fg color.NRGBA
	}{
		{"dark", theme.RGB(0x0e1116), theme.RGB(0xe7edf2)},
		{"light", theme.RGB(0xf8f9fb), theme.RGB(0x1b2230)},
	}

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			m, _ := new28WorkspacePolishFixture(t)
			defer m.Close()
			m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
			m.Update(tea.BackgroundColorMsg{Color: mode.bg})
			m.Update(tea.ForegroundColorMsg{Color: mode.fg})

			assertStructure := func(label string, w, h int, hasBodyDivider bool, railW int) []string {
				t.Helper()
				m.Update(tea.WindowSizeMsg{Width: w, Height: h})
				v := m.View()
				assertFrameGeometry(t, v.Content, w, h)
				assertSurfaceBudget(t, mode.name+"/"+label, v.Content, &m.palette)
				rawLines := strings.Split(v.Content, "\n")
				plainLines := make([]string, len(rawLines))
				for i, l := range rawLines {
					plainLines[i] = ansi.Strip(l)
				}

				topH, bodyH := m.lastTopH, m.lastBodyH
				if topH+bodyH != h {
					t.Fatalf("%s: header + body = %d + %d, want %d", label, topH, bodyH, h)
				}

				// Header row 0 background is Chrome across its entire width (excluding solid pills),
				// and NO horizontal rule row exists between header and body.
				assertHeaderRowChrome(t, mode.name+"/"+label, rawLines[0], &m.palette)
				if plainLines[topH-1] == strings.Repeat("─", w) {
					t.Errorf("%s: unexpected header bottom rule row at %d", label, topH-1)
				}
				if topH < h && plainLines[topH] == strings.Repeat("─", w) {
					t.Errorf("%s: unexpected rule row between header and body at %d", label, topH)
				}

				// Vertical rail/main divider extends through header row 0 (in wide mode) and
				// spans the entire body height [topH, h) down to the bottom edge.
				if hasBodyDivider && railW > 0 {
					if m.layout == LayoutWide {
						if got := ansi.Cut(plainLines[0], railW, railW+1); got != "│" {
							t.Errorf("%s: expected rail divider '│' to continue through header row 0 at col %d, got %q", label, railW, got)
						}
					}
					for y := topH; y < h; y++ {
						if got := ansi.Cut(plainLines[y], railW, railW+1); got != "│" {
							t.Errorf("%s: expected rail divider '│' at col %d on body row %d, got %q", label, railW, y, got)
							break
						}
					}
				}

				// In MainThread (when not covered by compact drawer), verify status line and
				// composer box extend to row h-1 and share main column left/right edges.
				if m.mainMode == MainThread && !(m.layout != LayoutWide && m.focus == FocusRail) {
					originX := m.mainPaneOriginX()
					mainW := m.mainWidth()
					compTopY := h - m.threadView.composerOuterHeight()
					compBotY := h - 1
					statusY := compTopY - 1
					if m.threadView.composerFramed() {
						topSeg := ansi.Cut(plainLines[compTopY], originX, originX+mainW)
						botSeg := ansi.Cut(plainLines[compBotY], originX, originX+mainW)
						if !strings.HasPrefix(topSeg, "╭─") || !strings.HasSuffix(topSeg, "─╮") || ansi.StringWidth(topSeg) != mainW {
							t.Errorf("%s: composer top edge mismatch (originX=%d mainW=%d): %q", label, originX, mainW, topSeg)
						}
						if !strings.HasPrefix(botSeg, "╰─") || !strings.HasSuffix(botSeg, "─╯") || ansi.StringWidth(botSeg) != mainW {
							t.Errorf("%s: composer bottom edge mismatch (originX=%d mainW=%d): %q", label, originX, mainW, botSeg)
						}
					}
					statusSeg := ansi.Cut(plainLines[statusY], originX, originX+mainW)
					if ansi.StringWidth(statusSeg) != mainW {
						t.Errorf("%s: status line width = %d, want mainW=%d", label, ansi.StringWidth(statusSeg), mainW)
					}
					if !strings.Contains(statusSeg, "claude-opus-4 max") {
						t.Errorf("%s: status line missing model pill inside main column: %q", label, statusSeg)
					}
				}
				return plainLines
			}

			// 1. Wide (180x36): unified L-shape Chrome header (row 0, no rule), HUSH text aligned at col 3
			//    with WORKSPACES on row 1, no full-width footer, rail bottom row blank when unfocused,
			//    composer placeholder carries "Message…  ·  ? keys" when draft is empty.
			m.setFocus(FocusComposer)
			wide := assertStructure("wide-180x36", 180, 36, true, 32)
			if !strings.Contains(wide[0], "HUSH") || !strings.Contains(wide[0], "ctx") || !strings.Contains(wide[0], "38.3M tok · $25.12") {
				t.Errorf("wide header missing HUSH/ctx/tok/cost: %q", wide[0])
			}
			if got := ansi.Cut(wide[0], 3, 7); got != "HUSH" {
				t.Errorf("expected HUSH text aligned at col 3 (same as rail content), got %q in %q", got, ansi.Cut(wide[0], 0, 12))
			}
			if got := ansi.Cut(wide[1], 3, 13); got != "WORKSPACES" {
				t.Errorf("expected WORKSPACES aligned at col 3 directly under header on row 1, got %q", got)
			}
			if strings.TrimSpace(ansi.Cut(wide[35], 0, 32)) != "" {
				t.Errorf("expected unfocused rail bottom row 35 to hide contextual hints, got %q", ansi.Cut(wide[35], 0, 32))
			}
			if !strings.Contains(ansi.Cut(wide[34], 0, 32), "AGENTS") {
				t.Errorf("expected AGENTS pinned on row 34 above rail bottom row, got %q", ansi.Cut(wide[34], 0, 32))
			}
			if !strings.Contains(wide[34], "Message…  ·  ? keys") {
				t.Errorf("expected dim empty-draft placeholder 'Message…  ·  ? keys', got %q", wide[34])
			}

			// Rail wheel scroll ONLY reacts inside body (ignored on header row 0).
			m.store.ShowAllWorkspaces = true
			m.rail.Sync(m.store)
			_ = m.View()
			scrollBefore := m.rail.sections[railSecWorkspaces].scroll
			m.Update(tea.MouseWheelMsg{X: 5, Y: 0, Button: tea.MouseWheelDown})
			if m.rail.sections[railSecWorkspaces].scroll != scrollBefore {
				t.Fatal("wheel scroll on header must not scroll rail")
			}
			m.Update(tea.MouseWheelMsg{X: 5, Y: m.lastTopH + m.rail.wsScrollStartY, Button: tea.MouseWheelDown})
			if m.rail.sections[railSecWorkspaces].scroll <= scrollBefore {
				t.Fatal("wheel scroll inside rail body must scroll WORKSPACES")
			}
			m.store.ShowAllWorkspaces = false
			m.rail.Sync(m.store)

			// 2. Wide rail focused (180x36): rail last row shows contextual bubbles/help hints on Chrome.
			m.setFocus(FocusRail)
			railWide := assertStructure("wide-rail-focused", 180, 36, true, 32)
			railLast := ansi.Cut(railWide[35], 0, 32)
			if !strings.Contains(railLast, "↵ open") || !strings.Contains(railLast, "+ new") {
				t.Errorf("rail-focused last row missing contextual hints: %q", railLast)
			}

			// 3. Narrow (90x26 & 64x26): left cell collapses to HUSH + dot; breadcrumb truncates first,
			//    then ctx/tok/$ drops tok before cost.
			m.setFocus(FocusComposer)
			narrow := assertStructure("narrow-90x26", 90, 26, false, 0)
			if !strings.Contains(narrow[0], "HUSH") || !strings.Contains(narrow[0], "●") || strings.Contains(narrow[0], "up ") {
				t.Errorf("narrow header should collapse left cell to HUSH + dot only: %q", narrow[0])
			}
			if !strings.Contains(narrow[0], "38.3M tok · $25.12") {
				t.Errorf("narrow 90-col header should fit ctx + tok + cost: %q", narrow[0])
			}
			narrow64 := assertStructure("narrow-64x26", 64, 26, false, 0)
			if strings.Contains(narrow64[0], "38.3M tok") || !strings.Contains(narrow64[0], "$25.12") {
				t.Errorf("narrow 64-col header must drop tok before cost: %q", narrow64[0])
			}

			// 4. Narrow drawer open (90x26): drawer overlays ONLY left 26 cols below header;
			//    composer and status line NEVER extend under the drawer.
			m.setFocus(FocusRail)
			drawer := assertStructure("narrow-drawer-90x26", 90, 26, true, 26)
			if !strings.Contains(drawer[0], "bars rendered · hush") {
				t.Errorf("drawer overlapped top header: %q", drawer[0])
			}
			if !strings.Contains(drawer[m.lastTopH], "WORKSPACES") {
				t.Errorf("drawer WORKSPACES should start at row %d: %q", m.lastTopH, drawer[m.lastTopH])
			}
			for y := m.lastTopH; y < 26; y++ {
				left := ansi.Cut(drawer[y], 0, 26)
				if strings.Contains(left, "you ›") || strings.Contains(left, "steer ›") || strings.Contains(left, "╭─") || strings.Contains(left, "╰─") {
					t.Errorf("composer extended under narrow drawer on row %d: %q", y, left)
				}
			}

			// 5. Tiny (52x20): drops plan strip (topH == 1), no header rule, no full-width footer.
			m.setFocus(FocusComposer)
			assertStructure("tiny-52x20", 52, 20, false, 0)
			if m.lastTopH != 1 {
				t.Errorf("tiny mode should have 1-row header (topH=1), got %d", m.lastTopH)
			}

			// 6. Plan view (180x36): unified Chrome header (row 0, no rule), rail extends to bottom,
			//    contextual plan hints sit inside the main pane bottom row.
			_, planCmd := m.Update(OpenPlanMsg{PlanID: "p-run-1"})
			drainCmds(t, m, planCmd, 4)
			planLines := assertStructure("plan-view-180x36", 180, 36, true, 32)
			if !strings.Contains(planLines[0], "HUSH") || !strings.Contains(planLines[0], "RUNNING") {
				t.Errorf("plan view header missing HUSH/RUNNING: %q", planLines[0])
			}
			if !strings.Contains(planLines[35], "esc back to thread") {
				t.Errorf("plan view main bottom row missing hints: %q", planLines[35])
			}

			// 7. `?` opens full key overlay from empty composer AND from rail, but types '?' when draft is non-empty.
			m.Update(ClosePlanViewMsg{})
			m.setFocus(FocusComposer)
			m.threadView.ClearComposer()
			m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
			if !m.showHelp {
				t.Fatal("expected '?' on empty composer to open full key overlay")
			}
			m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
			if m.showHelp {
				t.Fatal("expected Esc to close key overlay")
			}
			m.threadView.composer.SetValue("hello")
			m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
			if m.showHelp {
				t.Fatal("expected '?' with non-empty draft to type '?' instead of opening help")
			}
			m.threadView.ClearComposer()
			m.setFocus(FocusRail)
			m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
			if !m.showHelp {
				t.Fatal("expected '?' from focused rail to open full key overlay")
			}
			m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		})
	}
}

func TestPerThreadDraftsPreservedAcrossSwitches(t *testing.T) {
	m, _ := new28WorkspacePolishFixture(t)
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 180, Height: 36})

	// Seed 3 threads in `open`: "3" (current), "2", "20".
	m.store.AddOpenThread("3")
	m.store.AddOpenThread("2")
	m.store.AddOpenThread("20")
	m.rail.Sync(m.store)
	_ = m.View()

	// Thread 3: type text, move caret left 6 runes ("hello |world!"), attach an image.
	m.threadView.composer.SetValue("hello world!")
	for range 6 {
		m.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	}
	wantCaret3 := m.threadView.composer.caret(m.threadView.composer.Value())
	if wantCaret3 != 6 {
		t.Fatalf("setup caret on thread 3 = %d, want 6", wantCaret3)
	}
	imgA := sdk.Image{MIMEType: "image/png", Data: []byte("fake-png-a")}
	m.threadView.AddStagedImage("diagram.png", imgA)

	// 1. Switch to thread 2 via ctrl+j (open cycling): composer must be clean for thread 2.
	m.Update(tea.KeyPressMsg{Code: 'j', Mod: tea.ModCtrl})
	if m.store.ActiveThreadID != "2" {
		t.Fatalf("expected ctrl+j to switch to thread 2, got %q", m.store.ActiveThreadID)
	}
	if m.threadView.composer.Value() != "" || len(m.threadView.stagedImages) != 0 {
		t.Fatalf("expected empty draft on thread 2, got text=%q imgs=%d", m.threadView.composer.Value(), len(m.threadView.stagedImages))
	}

	// Thread 2: type a different draft and attach a different image.
	m.threadView.composer.SetValue("draft for thread two")
	m.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	m.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	m.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	wantCaret2 := m.threadView.composer.caret(m.threadView.composer.Value())
	imgB := sdk.Image{MIMEType: "image/png", Data: []byte("fake-png-b")}
	m.threadView.AddStagedImage("shot.png", imgB)

	// 2. Switch to thread 20 via alt+3 (open jump).
	m.Update(tea.KeyPressMsg{Code: '3', Mod: tea.ModAlt})
	if m.store.ActiveThreadID != "20" {
		t.Fatalf("expected alt+3 to switch to thread 20, got %q", m.store.ActiveThreadID)
	}
	m.threadView.composer.SetValue("third thread note")

	// 3. Switch back to thread 3 via ctrl+k / alt+1: verify text, caret position, and image restored!
	m.Update(tea.KeyPressMsg{Code: '1', Mod: tea.ModAlt})
	if m.store.ActiveThreadID != "3" {
		t.Fatalf("expected alt+1 to switch to thread 3, got %q", m.store.ActiveThreadID)
	}
	if got := m.threadView.composer.Value(); got != "hello world!" {
		t.Fatalf("thread 3 draft text = %q, want %q", got, "hello world!")
	}
	if got := m.threadView.composer.caret(m.threadView.composer.Value()); got != wantCaret3 {
		t.Fatalf("thread 3 caret = %d, want %d", got, wantCaret3)
	}
	if len(m.threadView.stagedImages) != 1 || m.threadView.stagedImages[0].label != "diagram.png" {
		t.Fatalf("thread 3 staged images = %+v, want [diagram.png]", m.threadView.stagedImages)
	}

	// 4. Switch to thread 2 via ctrl+t (thread switcher): verify text, caret, and image preserved!
	m.Update(tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl})
	if m.Overlay() != OverlayThreadSwitcher {
		t.Fatalf("expected OverlayThreadSwitcher on ctrl+t, got %v", m.Overlay())
	}
	for _, r := range "v1 opening" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, swCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	drainCmds(t, m, swCmd, 3)
	if m.store.ActiveThreadID != "2" {
		t.Fatalf("expected ctrl+t switcher to open thread 2, got %q", m.store.ActiveThreadID)
	}
	if got := m.threadView.composer.Value(); got != "draft for thread two" {
		t.Fatalf("thread 2 draft text = %q, want %q", got, "draft for thread two")
	}
	if got := m.threadView.composer.caret(m.threadView.composer.Value()); got != wantCaret2 {
		t.Fatalf("thread 2 caret = %d, want %d", got, wantCaret2)
	}
	if len(m.threadView.stagedImages) != 1 || m.threadView.stagedImages[0].label != "shot.png" {
		t.Fatalf("thread 2 staged images = %+v, want [shot.png]", m.threadView.stagedImages)
	}

	// 5. Switch to thread 20 via rail Enter: verify thread 20 draft preserved.
	m.setFocus(FocusRail)
	m.rail.FocusByKey("open:20")
	_, railCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	drainCmds(t, m, railCmd, 3)
	if m.store.ActiveThreadID != "20" {
		t.Fatalf("expected rail Enter to open thread 20, got %q", m.store.ActiveThreadID)
	}
	if got := m.threadView.composer.Value(); got != "third thread note" {
		t.Fatalf("thread 20 draft text = %q, want %q", got, "third thread note")
	}
}

func TestOptionalStatusInComposerBorderFlag(t *testing.T) {
	// Default: StatusInComposerBorder is false -> status sits on plain ground above composer.
	mDefault, _ := new28WorkspacePolishFixture(t)
	defer mDefault.Close()
	mDefault.Update(tea.WindowSizeMsg{Width: 180, Height: 36})
	defLines := strings.Split(ansi.Strip(mDefault.View().Content), "\n")
	// Row 32 is status line (THINKING), row 33 is plain composer top border (╭───...───╮).
	if !strings.Contains(defLines[32], "THINKING") || strings.Contains(defLines[33], "THINKING") {
		t.Fatalf("expected default mode to keep status above composer border:\nrow 32: %q\nrow 33: %q", defLines[32], defLines[33])
	}

	// Opt-in: StatusInComposerBorder=true embeds status directly in composer's top rounded border.
	mOpt, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "terminal", DisableSpinner: true, StatusInComposerBorder: true})
	defer mOpt.Close()
	mOpt.Update(tea.WindowSizeMsg{Width: 180, Height: 36})
	optView := mOpt.View().Content
	assertFrameGeometry(t, optView, 180, 36)
	optLines := strings.Split(ansi.Strip(optView), "\n")
	compTop := ansi.Cut(optLines[33], 33, 180)
	if !strings.HasPrefix(compTop, "╭─") || !strings.Contains(compTop, "THINKING") || !strings.HasSuffix(compTop, "─╮") {
		t.Fatalf("expected StatusInComposerBorder to embed status in composer top border, got %q", compTop)
	}
	// The status can stay cached while the rest of the pane changes.
	for _, ch := range "abc" {
		mOpt.Update(tea.KeyPressMsg{Code: ch, Text: string(ch)})
		mOpt.View()
	}
	_, cmd := mOpt.Update(diffBadgeClick(t, mOpt.View().Content))
	drainCmds(t, mOpt, cmd, 3)
	if mOpt.Overlay() != OverlayDiff {
		t.Fatal("embedded diff badge no longer matches its click target")
	}

}
