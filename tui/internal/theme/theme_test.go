package theme

import (
	"bytes"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
)

func TestPaletteContrastDarkAndLight(t *testing.T) {
	presets := []string{"panther", "gruvbox", "rose-pine", "keanu", "kitt"}
	bgs := []struct {
		name   string
		bg, fg color.NRGBA
		light  bool
	}{
		{"dark", color.NRGBA{R: 30, G: 30, B: 46, A: 255}, color.NRGBA{R: 205, G: 214, B: 244, A: 255}, false},
		{"light", color.NRGBA{R: 239, G: 241, B: 245, A: 255}, color.NRGBA{R: 76, G: 79, B: 105, A: 255}, true},
	}
	for _, name := range presets {
		preset, ok := Preset(name)
		if !ok {
			t.Fatalf("missing preset %q", name)
		}
		for _, tc := range bgs {
			p := Palette{Background: tc.bg, Foreground: tc.fg, TrueColor: true}
			p.Refresh(preset, FillOn)
			if p.Light != tc.light {
				t.Fatalf("%s/%s: Light=%v want %v", name, tc.name, p.Light, tc.light)
			}
			for _, role := range []Role{RoleQuiet, RoleAccent, RoleSuccess, RoleWarning, RoleError} {
				if sw := p.Swatch(role); sw != nil {
					if r := ContrastRatio(sw, tc.bg); r < MinTextContrast {
						t.Errorf("%s/%s role %d contrast %.2f < %.1f", name, tc.name, role, r, MinTextContrast)
					}
				}
			}
		}
	}
}

func TestSaveSelectionInRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if err := SaveSelectionIn(dir, "gruvbox", FillOff); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "state", "ui.json"))
	if err != nil {
		t.Fatalf("read state/ui.json: %v", err)
	}
	if !strings.Contains(string(raw), `"theme":"gruvbox"`) || !strings.Contains(string(raw), `"fills":"off"`) {
		t.Fatalf("saved ui.json = %q", string(raw))
	}
	if _, err := os.Stat(filepath.Join(dir, "theme")); !os.IsNotExist(err) {
		t.Fatalf("unexpected legacy theme file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "fills")); !os.IsNotExist(err) {
		t.Fatalf("unexpected legacy fills file: %v", err)
	}
}

func TestLegacyThemeAndFillsFallbackAndMigration(t *testing.T) {
	home := t.TempDir()
	agent := filepath.Join(home, ".hush")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agent, "theme"), []byte("gruvbox\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agent, "fills"), []byte("off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := NewStore(home)
	if got, err := store.Load(""); err != nil || got.Name != "gruvbox" {
		t.Fatalf("legacy theme load = %+v, err=%v", got, err)
	}
	if got, err := store.LoadFills(); err != nil || got != FillOff {
		t.Fatalf("legacy fills load = %q, err=%v", got, err)
	}
	// Saving fills migrates both preferences into state/ui.json and cleans up legacy files.
	if err := store.SaveFills(t.Context(), FillOn); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Load(""); err != nil || got.Name != "gruvbox" {
		t.Fatalf("post-migration theme = %+v, err=%v", got, err)
	}
	if got, err := store.LoadFills(); err != nil || got != FillOn {
		t.Fatalf("post-migration fills = %q, err=%v", got, err)
	}
	if _, err := os.Stat(filepath.Join(agent, "theme")); !os.IsNotExist(err) {
		t.Fatalf("legacy theme file was not removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(agent, "fills")); !os.IsNotExist(err) {
		t.Fatalf("legacy fills file was not removed: %v", err)
	}
}

func TestFillPreferenceIsNotTerminalSpecific(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TERM_PROGRAM", "rex")
	if ResolveSavedFills("") != FillAuto || EffectiveFills(FillAuto) != FillOn || EffectiveFills(FillOn) != FillOn || EffectiveFills(FillOff) != FillOff {
		t.Fatal("auto should enable fills in Rex; explicit off must disable them")
	}
	for _, mode := range []FillMode{FillOn, FillOff, FillAuto} {
		if err := SaveSelectionIn(filepath.Join(home, ".hush"), "panther", mode); err != nil {
			t.Fatal(err)
		}
		if got := ResolveSavedFills(""); got != mode {
			t.Errorf("saved %s, loaded %s", mode, got)
		}
	}
	t.Setenv("TERM_PROGRAM", "other")
	if EffectiveFills(ResolveSavedFills("")) != FillOn {
		t.Fatal("auto should allow fills outside Rex")
	}
}

func TestDetailedToolsPreferencePersistence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	agentDir := filepath.Join(home, ".hush")

	if ResolveSavedDetailedTools() {
		t.Fatal("expected detailed tools false by default")
	}
	if err := SaveSelectionIn(agentDir, "aurora", FillOn); err != nil {
		t.Fatal(err)
	}
	if err := SaveDetailedToolsIn(agentDir, true); err != nil {
		t.Fatal(err)
	}
	if !ResolveSavedDetailedTools() {
		t.Fatal("expected detailed tools true after save")
	}
	// Saving theme/fills must preserve detailedTools.
	if err := SaveSelectionIn(agentDir, "panther", FillOff); err != nil {
		t.Fatal(err)
	}
	if !ResolveSavedDetailedTools() {
		t.Fatal("expected SaveSelectionIn to preserve detailedTools=true")
	}
	if got := ResolveNamed("").Name; got != "panther" {
		t.Fatalf("expected preserved theme panther, got %q", got)
	}
	if got := ResolveSavedFills(""); got != FillOff {
		t.Fatalf("expected preserved fills off, got %q", got)
	}
	if err := SaveDetailedToolsIn(agentDir, false); err != nil {
		t.Fatal(err)
	}
	if ResolveSavedDetailedTools() {
		t.Fatal("expected detailed tools false after disabling")
	}
	raw, err := os.ReadFile(filepath.Join(agentDir, "state", "ui.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "detailedTools") {
		t.Fatalf("expected false detailedTools omitted from ui.json, got %s", raw)
	}
}

func TestTerminalColorOrderAndSurfaces(t *testing.T) {
	for _, preset := range Presets {
		for _, light := range []bool{false, true} {
			bg, fg := RGB(0x000000), RGB(0xdddddd)
			if light {
				bg, fg = fg, bg
			}
			for _, bgFirst := range []bool{false, true} {
				p := Palette{TrueColor: true}
				msgs := []tea.Msg{tea.ForegroundColorMsg{Color: fg}, tea.BackgroundColorMsg{Color: bg}}
				if bgFirst {
					msgs[0], msgs[1] = msgs[1], msgs[0]
				}
				p.HandleTerminalMsg(msgs[0], preset, FillOn)
				if !bgFirst && (p.Fills || p.Ink(RoleNormal, "plain") != "plain" || p.Swatch(RoleStrong) != nil) {
					t.Fatalf("%s guessed unknown background", preset.Name)
				}
				p.HandleTerminalMsg(msgs[1], preset, FillOn)
				for r, sw := range p.Roles {
					if Role(r) != RoleFaint && !p.readable(sw.RGB, MinTextContrast) {
						t.Errorf("%s unreadable role %d", preset.Name, r)
					}
				}
			}
		}
	}
	p := Palette{TrueColor: true, Background: RGB(0)}
	p.Refresh(NamedTheme{Surface: SurfaceSolid}, FillOn)
	if p.Chrome != p.Background {
		t.Fatal("solid panels must use the terminal background")
	}
	p.Profile = colorprofile.ANSI256
	p.Background = RGB(0xffffff)
	p.Refresh(NamedTheme{}, FillOn)
	if p.Fills || ContrastRatio(p.Background, p.Swatch(RoleWarning)) < MinTextContrast {
		t.Fatal("unsafe indexed colors")
	}
	for _, role := range []string{"running", "subagent", "secondary", "faint"} {
		if _, err := Decode("test", []byte(`{"version":1,"base":"terminal","colors":{"`+role+`":"#aabbcc"}}`)); err == nil {
			t.Errorf("accepted v2-only role %q in v1 file", role)
		}
	}
}

func TestTerminalColorSchemeReports(t *testing.T) {
	msg := TerminalQueries()()
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		t.Fatalf("TerminalQueries returned %T, want tea.BatchMsg", msg)
	}
	var enabled bool
	for _, cmd := range batch {
		if raw, ok := cmd().(tea.RawMsg); ok && raw.Msg == enableColorSchemeReports {
			enabled = true
			break
		}
	}
	if !enabled {
		t.Fatal("TerminalQueries did not enable DEC mode 2031")
	}
	var out bytes.Buffer
	DisableColorSchemeReports(&out)
	if out.String() != disableColorSchemeReports {
		t.Fatalf("cleanup = %q, want %q", out.String(), disableColorSchemeReports)
	}

	p := Palette{Background: RGB(0x0e1116), Profile: colorprofile.TrueColor, TrueColor: true}
	active := NamedTheme{Name: TerminalName}
	p.Refresh(active, FillOn)
	revision := p.Revision
	handled, cmd := p.HandleTerminalMsg(tea.BackgroundColorMsg{Color: RGB(0x0e1116)}, active, FillOn)
	if !handled || cmd != nil || p.Revision != revision {
		t.Fatal("duplicate OSC 11 reply invalidated the palette")
	}

	handled, cmd = p.HandleTerminalMsg(uv.LightColorSchemeEvent{}, active, FillOn)
	if !handled || cmd == nil {
		t.Fatal("light scheme event did not request the exact background")
	}
	if _, ok := cmd().(tea.BatchMsg); !ok {
		t.Fatal("light scheme event did not arm its fallback")
	}
	if p.Light {
		t.Fatal("scheme event guessed an exact background before OSC 11 replied")
	}

	// Without an OSC 11 response, the event's polarity still produces a
	// readable palette instead of leaving dark text surfaces on a light ground.
	handled, cmd = p.HandleTerminalMsg(colorSchemeFallbackMsg{generation: p.colorSchemeGen, light: true}, active, FillOn)
	if !handled || cmd != nil || !p.Light || !sameColor(p.Background, color.White) {
		t.Fatalf("light fallback did not refresh the palette: Light=%v Background=%v", p.Light, p.Background)
	}
	if p.Revision <= revision {
		t.Fatal("light fallback did not invalidate themed views")
	}

	// An exact response replaces the fallback and invalidates stale timers.
	handled, _ = p.HandleTerminalMsg(tea.BackgroundColorMsg{Color: RGB(0xf8f9fb)}, active, FillOn)
	if !handled || !sameColor(p.Background, RGB(0xf8f9fb)) {
		t.Fatal("OSC 11 did not replace the polarity fallback")
	}
	revision = p.Revision
	p.HandleTerminalMsg(colorSchemeFallbackMsg{generation: p.colorSchemeGen - 1, light: false}, active, FillOn)
	if p.Revision != revision || !p.Light {
		t.Fatal("stale scheme fallback overwrote a newer OSC 11 response")
	}
}

func TestV2StylesPaletteAndContrast(t *testing.T) {
	// 1. ANSI256 profile must NOT emit 24-bit RGB
	//    on border glyphs or roles; sides and horizontal runs match.
	p256 := Palette{
		Background: color.NRGBA{R: 0x0e, G: 0x11, B: 0x16, A: 0xff},
		Foreground: color.NRGBA{R: 0xe7, G: 0xed, B: 0xf2, A: 0xff},
		Profile:    colorprofile.ANSI256,
		TrueColor:  false,
	}
	p256.Refresh(NamedTheme{Name: TerminalName}, FillOn)
	s256 := p256.V2()
	if s256.FocusLeftGlyph != s256.FocusHorizInk.Paint("│") {
		t.Fatalf("ANSI256 border mismatch: side=%q horiz=%q", s256.FocusLeftGlyph, s256.FocusHorizInk.Paint("│"))
	}
	if strings.Contains(s256.FocusLeftGlyph, "38;2;") || strings.Contains(s256.PillAccent.Render("RUN"), "38;2;") {
		t.Fatalf("ANSI256 emitted 24-bit RGB: glyph=%q pill=%q", s256.FocusLeftGlyph, s256.PillAccent.Render("RUN"))
	}
	if !strings.Contains(s256.FocusLeftGlyph, "38;5;") {
		t.Fatalf("ANSI256 expected indexed 38;5; escape, got %q", s256.FocusLeftGlyph)
	}

	// 2. Basic 16-color ANSI profile must emit basic ANSI codes (no 38;2; or 38;5;) and no surface fills.
	pANSI := Palette{
		Background: color.NRGBA{R: 0x0e, G: 0x11, B: 0x16, A: 0xff},
		Foreground: color.NRGBA{R: 0xe7, G: 0xed, B: 0xf2, A: 0xff},
		Profile:    colorprofile.ANSI,
		TrueColor:  false,
	}
	pANSI.Refresh(NamedTheme{Name: TerminalName}, FillOn)
	if pANSI.Fills {
		t.Fatal("expected basic ANSI profile to disable tinted surface fills")
	}
	sANSI := pANSI.V2()
	for name, out := range map[string]string{
		"FocusLeftGlyph": sANSI.FocusLeftGlyph,
		"PillAccent":     sANSI.PillAccent.Render("THINKING"),
		"PillMeta":       sANSI.PillMeta.Render("model"),
	} {
		if strings.Contains(out, "38;2;") || strings.Contains(out, "38;5;") || strings.Contains(out, "48;2;") || strings.Contains(out, "48;5;") {
			t.Errorf("ANSI profile %s leaked truecolor/256 escape: %q", name, out)
		}
	}

	// 3. Ascii / NO_COLOR profile emits no color escapes.
	pAscii := Palette{
		Background: color.NRGBA{R: 0x0e, G: 0x11, B: 0x16, A: 0xff},
		Profile:    colorprofile.Ascii,
	}
	pAscii.Refresh(NamedTheme{Name: TerminalName}, FillOn)
	if got := pAscii.Ink(RoleAccent, "hi"); got != "hi" {
		t.Fatalf("Ascii profile painted text: %q", got)
	}

	// 4. FillOff must not emit background fills (48;) or reverse video (7m) on pills/buttons.
	pOff := Palette{
		Background: color.NRGBA{R: 0x0e, G: 0x11, B: 0x16, A: 0xff},
		Foreground: color.NRGBA{R: 0xe7, G: 0xed, B: 0xf2, A: 0xff},
		Profile:    colorprofile.TrueColor,
		TrueColor:  true,
	}
	pOff.Refresh(NamedTheme{Name: TerminalName}, FillOff)
	sOff := pOff.V2()
	for name, out := range map[string]string{
		"PillAccent":      sOff.PillAccent.Render("THINKING"),
		"PillIdle":        sOff.PillIdle.Render("IDLE"),
		"PillMeta":        sOff.PillMeta.Render("claude-opus-4"),
		"ButtonPrimary":   sOff.ButtonPrimary.Render("OK"),
		"ButtonSecondary": sOff.ButtonSecondary.Render("Cancel"),
	} {
		if strings.Contains(out, "\x1b[48;") || strings.Contains(out, "\x1b[7m") {
			t.Errorf("FillOff %s painted background or reverse: %q", name, out)
		}
	}

	// 5. HelpStyles never uses SGR Faint (\x1b[2m) for text across profiles.
	for _, prof := range []colorprofile.Profile{colorprofile.TrueColor, colorprofile.ANSI256, colorprofile.ANSI} {
		p := Palette{Profile: prof, TrueColor: prof == colorprofile.TrueColor}
		p.Refresh(NamedTheme{Name: TerminalName}, FillAuto)
		hs := p.HelpStyles()
		if rendered := hs.ShortDesc.Render("move"); strings.Contains(rendered, "\x1b[2m") || strings.Contains(rendered, ";2m") {
			t.Errorf("profile %v HelpStyles emitted SGR Faint: %q", prof, rendered)
		}
	}

	// 6. Solid pill contrastEndpoint stays >= 4.5:1 even on mid-gray (120,120,120).
	midGray := color.NRGBA{R: 120, G: 120, B: 120, A: 255}
	if r := ContrastRatio(contrastEndpoint(midGray), midGray); r < MinTextContrast {
		t.Fatalf("contrastEndpoint on mid-gray = %.2f < %.1f", r, MinTextContrast)
	}
}

func TestSemanticRoleContrastOnRealSurfaces(t *testing.T) {
	modes := []struct {
		name  string
		light bool
		bg    color.NRGBA
	}{
		{"dark", false, RGB(0x0e1116)},
		{"light", true, RGB(0xf8f9fb)},
		{"light-white", true, RGB(0xffffff)},
	}
	textRoles := []struct {
		name string
		role Role
	}{
		{"Primary", RoleNormal},
		{"Heading", RoleStrong},
		{"Secondary", RoleSecondary},
		{"Dim", RoleQuiet},
		{"Blue", RoleAccent},
		{"Orange", RoleRunning},
		{"Amber", RoleWarning},
		{"Green", RoleSuccess},
		{"Violet", RoleSubagent},
		{"Red", RoleError},
	}

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			p := Palette{
				Background: mode.bg,
				Profile:    colorprofile.TrueColor,
				TrueColor:  true,
			}
			p.Refresh(NamedTheme{Name: TerminalName}, FillOn)
			if p.Light != mode.light {
				t.Fatalf("Light = %v, want %v", p.Light, mode.light)
			}

			surfaces := []struct {
				name string
				bg   color.Color
			}{
				{"ground", p.Ground},
				{"chrome", p.Chrome},
				{"group", p.Group},
				{"highlight", p.Highlight},
			}
			for _, surf := range surfaces {
				if surf.bg == nil {
					t.Fatalf("missing %s surface", surf.name)
				}
				for _, tr := range textRoles {
					fg := p.Swatch(tr.role)
					if fg == nil {
						t.Fatalf("missing swatch for %s", tr.name)
					}
					if ratio := ContrastRatio(fg, surf.bg); ratio < MinTextContrast {
						t.Errorf("%s/%s on %s: contrast %.2f < %.1f", mode.name, tr.name, surf.name, ratio, MinTextContrast)
					}
				}
			}

			// Faint is decoration-only and must meet >= 3.0:1 on ground and rail.
			faint := p.Swatch(RoleFaint)
			if faint == nil {
				t.Fatal("missing RoleFaint swatch")
			}
			for _, surf := range surfaces[:2] {
				if ratio := ContrastRatio(faint, surf.bg); ratio < MinFaintContrast {
					t.Errorf("%s/Faint on %s: contrast %.2f < %.1f", mode.name, surf.name, ratio, MinFaintContrast)
				}
			}

			// Greys must be tinted to the ground's cool hue (never neutral R==G==B).
			for _, greyRole := range []struct {
				name string
				role Role
			}{
				{"Primary", RoleNormal},
				{"Secondary", RoleSecondary},
				{"Dim", RoleQuiet},
				{"Faint", RoleFaint},
			} {
				r, g, b, _ := p.Swatch(greyRole.role).RGBA()
				if r == g && g == b {
					t.Errorf("%s/%s is a neutral grey (%d,%d,%d)", mode.name, greyRole.name, r>>8, g>>8, b>>8)
				}
			}
		})
	}
}

func TestDarkChromeElevatedAcrossDarkTerminals(t *testing.T) {
	cases := []struct {
		name string
		bg   color.NRGBA
	}{
		{"default-dark", RGB(0x0e1116)},
		{"pure-black", RGB(0x000000)},
		{"same-as-chrome", RGB(0x151a22)},
		{"catppuccin-mocha", RGB(0x1e1e2e)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := Palette{
				Background: tc.bg,
				Profile:    colorprofile.TrueColor,
				TrueColor:  true,
			}
			p.Refresh(NamedTheme{Name: TerminalName}, FillOn)
			if !p.Fills || p.Light {
				t.Fatalf("expected dark mode with fills enabled, got Light=%v Fills=%v", p.Light, p.Fills)
			}
			lg, _, _ := OKLab(tc.bg)
			lc, _, _ := OKLab(p.Chrome)
			lh, _, _ := OKLab(p.Highlight)
			if lc-lg < 0.03 {
				t.Errorf("%s: Chrome L=%.3f not visibly elevated above Ground L=%.3f", tc.name, lc, lg)
			}
			if lh-lc < 0.03 {
				t.Errorf("%s: Highlight L=%.3f not visibly elevated above Chrome L=%.3f", tc.name, lh, lc)
			}
			for _, role := range []Role{RoleNormal, RoleStrong, RoleSecondary, RoleQuiet, RoleAccent} {
				fg := p.Swatch(role)
				if ContrastRatio(fg, p.Chrome) < MinTextContrast || ContrastRatio(fg, p.Highlight) < MinTextContrast {
					t.Errorf("%s: role %d lost contrast on Chrome/Highlight", tc.name, role)
				}
			}
		})
	}
}

func TestSixSemanticAccentModelAndPresets(t *testing.T) {
	// Starter template must emit valid v2 JSON covering all 6 semantic accent keys.
	tpl, err := Decode("starter", []byte(ThemeTemplate()))
	if err != nil {
		t.Fatalf("ThemeTemplate decode failed: %v", err)
	}
	if tpl.Base != BaseAuto || tpl.Surface != SurfaceTinted {
		t.Fatalf("starter metadata = (%q, %q), want (auto, tinted)", tpl.Base, tpl.Surface)
	}
	for _, r := range SemanticRoles {
		if tpl.Colors[r] == nil {
			t.Errorf("starter template missing semantic role %d", r)
		}
	}

	// Legacy v1 JSON still decodes and maps "control" -> RoleSecondary.
	v1, err := Decode("legacy", []byte(`{"version":1,"base":"terminal","colors":{"control":"#babdd8","accent":"#8b9df5"}}`))
	if err != nil {
		t.Fatalf("v1 decode failed: %v", err)
	}
	if v1.Colors[RoleSecondary] != RGB(0xbabdd8) || v1.Colors[RoleAccent] != RGB(0x8b9df5) {
		t.Fatalf("v1 mapping unexpected: %+v", v1.Colors)
	}

	// Every built-in preset must populate exactly the 6 semantic accents (dark + light)
	// and meet contrast on both default and source backgrounds.
	sourceBGs := map[string]struct{ dark, light []uint32 }{
		"gruvbox":        {[]uint32{0x282828}, []uint32{0xfbf1c7}},
		"rose-pine":      {[]uint32{0x191724}, []uint32{0xfaf4ed}},
		"rose-pine-moon": {[]uint32{0x232136}, []uint32{0xfaf4ed}},
	}
	isSemantic := map[Role]bool{}
	for _, r := range SemanticRoles {
		isSemantic[r] = true
	}
	oklabDist := func(a, b color.Color) float64 {
		l1, a1, b1 := OKLab(a)
		l2, a2, b2 := OKLab(b)
		return math.Sqrt((l1-l2)*(l1-l2) + (a1-a2)*(a1-a2) + (b1-b2)*(b1-b2))
	}
	for _, preset := range Presets {
		for polarity, set := range map[string]Colors{"dark": preset.Colors, "light": preset.Light} {
			for r := range RoleCount {
				if isSemantic[r] && set[r] == nil {
					t.Errorf("%s %s: missing semantic role %d", preset.Name, polarity, r)
				}
				if !isSemantic[r] && set[r] != nil {
					t.Errorf("%s %s: unexpected non-semantic role %d set", preset.Name, polarity, r)
				}
			}
			bgs := []uint32{0x0e1116, 0x1e1e2e}
			if polarity == "light" {
				bgs = []uint32{0xf8f9fb, 0xeff1f5}
			}
			if refs, ok := sourceBGs[preset.Name]; ok {
				if polarity == "dark" {
					bgs = append(bgs, refs.dark...)
				} else {
					bgs = append(bgs, refs.light...)
				}
			}
			for _, bg := range bgs {
				for _, r := range SemanticRoles {
					if cr := ContrastRatio(set[r], RGB(bg)); cr < MinTextContrast {
						t.Errorf("%s %s: role %d contrast %.2f < %.1f on #%06x", preset.Name, polarity, r, cr, MinTextContrast, bg)
					}
				}
			}
			// Check pairwise OKLab separation across all 6 accents.
			for i, a := range SemanticRoles {
				for _, b := range SemanticRoles[i+1:] {
					if d := oklabDist(set[a], set[b]); d < 0.05 {
						t.Errorf("%s %s: roles %d and %d too close (OKLab %.3f < 0.05)", preset.Name, polarity, a, b, d)
					}
				}
			}
		}

		// Derived roles under a preset must follow the preset's 6 accents.
		p := Palette{Background: RGB(0x0e1116), Profile: colorprofile.TrueColor, TrueColor: true}
		p.Refresh(preset, FillOn)
		if p.Swatch(RoleLink) != p.Swatch(RoleAccent) {
			t.Errorf("%s: RoleLink did not inherit RoleAccent", preset.Name)
		}
		if p.Swatch(RoleSyntaxKeyword) != p.Swatch(RoleSubagent) {
			t.Errorf("%s: RoleSyntaxKeyword did not inherit RoleSubagent", preset.Name)
		}
		if p.Swatch(RoleSyntaxLiteral) != p.Swatch(RoleSuccess) {
			t.Errorf("%s: RoleSyntaxLiteral did not inherit RoleSuccess", preset.Name)
		}
		if p.Swatch(RoleSyntaxComment) != p.Swatch(RoleQuiet) {
			t.Errorf("%s: RoleSyntaxComment did not inherit RoleQuiet", preset.Name)
		}
	}

	// Highlight lift on mid-dark terminals must tint toward the active theme's accent.
	pTerm := Palette{Background: RGB(0x1e1e2e), Profile: colorprofile.TrueColor, TrueColor: true}
	pTerm.Refresh(NamedTheme{Name: TerminalName}, FillOn)
	gruv, _ := Preset("gruvbox")
	pGruv := Palette{Background: RGB(0x1e1e2e), Profile: colorprofile.TrueColor, TrueColor: true}
	pGruv.Refresh(gruv, FillOn)
	if sameColor(pTerm.Highlight, pGruv.Highlight) {
		t.Fatal("gruvbox Highlight lift did not tint toward gruvbox's accent")
	}

	// 4-color v2 JSON without subagent still tints RoleSyntaxKeyword with accent.
	v2Four, err := Decode("four", []byte(`{"version":2,"base":"auto","surface":"tinted","colors":{"accent":"#8b9df5","ok":"#a6e3a1","warn":"#f9e2af","err":"#f38ba8"}}`))
	if err != nil {
		t.Fatal(err)
	}
	p4 := Palette{Background: RGB(0x0e1116), Profile: colorprofile.TrueColor, TrueColor: true}
	p4.Refresh(v2Four, FillOn)
	if p4.Swatch(RoleSyntaxKeyword) != p4.Swatch(RoleAccent) {
		t.Errorf("4-color v2 theme: RoleSyntaxKeyword = %v, want RoleAccent %v", p4.Swatch(RoleSyntaxKeyword), p4.Swatch(RoleAccent))
	}
}

func TestAccentDerivedSidebarFillsLightAndDark(t *testing.T) {
	oklabDist := func(a, b color.Color) float64 {
		l1, a1, b1 := OKLab(a)
		l2, a2, b2 := OKLab(b)
		return math.Sqrt((l1-l2)*(l1-l2) + (a1-a2)*(a1-a2) + (b1-b2)*(b1-b2))
	}

	// Verify Aurora exact sidebar bases and accents.
	aurora, ok := Preset("aurora")
	if !ok {
		t.Fatal("missing aurora preset")
	}
	for _, tc := range []struct {
		name       string
		bg         color.NRGBA
		wantChrome color.NRGBA
		light      bool
	}{
		{"aurora-light", RGB(0xffffff), RGB(0xedf4ef), true},
		{"aurora-dark", RGB(0x0e1116), RGB(0x10232e), false},
	} {
		p := Palette{Background: tc.bg, Profile: colorprofile.TrueColor, TrueColor: true}
		p.Refresh(aurora, FillOn)
		if p.Light != tc.light || p.Chrome != tc.wantChrome {
			t.Fatalf("%s: Light=%v Chrome=%#v, want Light=%v Chrome=%#v", tc.name, p.Light, p.Chrome, tc.light, tc.wantChrome)
		}
		if oklabDist(p.Chrome, p.Group) < 0.025 || oklabDist(p.Group, p.Highlight) < 0.025 {
			t.Fatalf("%s: sidebar tiers not visibly distinct: C=%v G=%v H=%v", tc.name, p.Chrome, p.Group, p.Highlight)
		}
	}

	// Switching between amber (gruvbox) and green (keanu) on the same background
	// must shift sidebar hue (warm ivory vs pale sage on light) and keep every
	// text/status role legible across all three fills.
	gruv, _ := Preset("gruvbox")
	keanu, _ := Preset("keanu")
	for _, mode := range []struct {
		name  string
		bg    color.NRGBA
		light bool
	}{
		{"light", RGB(0xffffff), true},
		{"dark", RGB(0x0e1116), false},
	} {
		pAmber := Palette{Background: mode.bg, Profile: colorprofile.TrueColor, TrueColor: true}
		pAmber.Refresh(gruv, FillOn)
		pGreen := Palette{Background: mode.bg, Profile: colorprofile.TrueColor, TrueColor: true}
		pGreen.Refresh(keanu, FillOn)

		if sameColor(pAmber.Chrome, pGreen.Chrome) || sameColor(pAmber.Group, pGreen.Group) || sameColor(pAmber.Highlight, pGreen.Highlight) {
			t.Fatalf("%s: amber and green produced identical sidebar fills", mode.name)
		}
		if mode.light {
			// Amber -> warm ivory (positive b, R > B); Green -> pale sage (negative a, G > R).
			_, _, ab := OKLab(pAmber.Chrome)
			_, ga, _ := OKLab(pGreen.Chrome)
			if ab <= 0 {
				t.Errorf("light amber sidebar should have warm ivory cast (b > 0), got b=%.4f (%#v)", ab, pAmber.Chrome)
			}
			if ga >= 0 {
				t.Errorf("light green sidebar should have pale sage cast (a < 0), got a=%.4f (%#v)", ga, pGreen.Chrome)
			}
		}

		// Custom JSON with ONLY `accent` must derive the exact same 3 fills as the preset.
		acc := gruv.Colors[RoleAccent]
		if mode.light {
			acc = gruv.Light[RoleAccent]
		}
		ar, ag, ab, _ := acc.RGBA()
		hexAcc := strings.ToLower(string([]byte{
			'#',
			"0123456789abcdef"[ar>>12], "0123456789abcdef"[(ar>>8)&0xf],
			"0123456789abcdef"[ag>>12], "0123456789abcdef"[(ag>>8)&0xf],
			"0123456789abcdef"[ab>>12], "0123456789abcdef"[(ab>>8)&0xf],
		}))
		custom, err := Decode("custom-amber", []byte(`{"version":2,"base":"auto","surface":"tinted","colors":{"accent":"`+hexAcc+`"}}`))
		if err != nil {
			t.Fatal(err)
		}
		pCustom := Palette{Background: mode.bg, Profile: colorprofile.TrueColor, TrueColor: true}
		pCustom.Refresh(custom, FillOn)
		if !sameColor(pCustom.Chrome, pAmber.Chrome) || !sameColor(pCustom.Group, pAmber.Group) || !sameColor(pCustom.Highlight, pAmber.Highlight) {
			t.Fatalf("%s: accent-only custom theme fills differ from preset: custom=(%v,%v,%v) preset=(%v,%v,%v)",
				mode.name, pCustom.Chrome, pCustom.Group, pCustom.Highlight, pAmber.Chrome, pAmber.Group, pAmber.Highlight)
		}

		// Verify all text and semantic roles stay legible across all 3 fills + ground.
		for label, pal := range map[string]*Palette{"amber": &pAmber, "green": &pGreen} {
			for _, surf := range []color.Color{pal.Ground, pal.Chrome, pal.Group, pal.Highlight} {
				for _, r := range []Role{RoleNormal, RoleStrong, RoleSecondary, RoleQuiet, RoleAccent, RoleRunning, RoleWarning, RoleSuccess, RoleSubagent, RoleError} {
					if cr := ContrastRatio(pal.Swatch(r), surf); cr < MinTextContrast {
						t.Errorf("%s/%s role %d contrast %.2f < %.1f", mode.name, label, r, cr, MinTextContrast)
					}
				}
				if cr := ContrastRatio(pal.Swatch(RoleFaint), surf); cr < MinFaintContrast {
					t.Errorf("%s/%s Faint contrast %.2f < %.1f", mode.name, label, cr, MinFaintContrast)
				}
			}
		}
	}
}

func TestLightSidebarSolidAccentAndScoping(t *testing.T) {
	// Aurora light exact targets, without darkening shared Chrome or global Roles.
	aurora, _ := Preset("aurora")
	pAurora := Palette{Background: RGB(0xffffff), Profile: colorprofile.TrueColor, TrueColor: true}
	pAurora.Refresh(aurora, FillOn)
	if !pAurora.SidebarSolidSelected {
		t.Fatal("Aurora light should enable SidebarSolidSelected")
	}
	if pAurora.Sidebar != RGB(0xe3ece8) || pAurora.SidebarGroup != RGB(0xccded6) ||
		pAurora.SidebarSelected != RGB(0x08655c) || pAurora.SidebarSelectedFg != RGB(0xf5fffa) {
		t.Fatalf("Aurora light sidebar = (%#v, %#v, %#v, %#v), want (#e3ece8, #ccded6, #08655c, #f5fffa)",
			pAurora.Sidebar, pAurora.SidebarGroup, pAurora.SidebarSelected, pAurora.SidebarSelectedFg)
	}
	if pAurora.Chrome != RGB(0xedf4ef) {
		t.Fatalf("shared Chrome darkened to %#v, want #edf4ef", pAurora.Chrome)
	}
	if pAurora.Swatch(RoleSuccess) != RGB(0x416c32) {
		t.Fatalf("global RoleSuccess darkened to %#v, want #416c32", pAurora.Swatch(RoleSuccess))
	}

	// Dark mode must preserve existing styling (no solid accent fill).
	pDark := Palette{Background: RGB(0x0e1116), Profile: colorprofile.TrueColor, TrueColor: true}
	pDark.Refresh(aurora, FillOn)
	if pDark.SidebarSolidSelected || !sameColor(pDark.Sidebar, pDark.Chrome) ||
		!sameColor(pDark.SidebarGroup, pDark.Group) || !sameColor(pDark.SidebarSelected, pDark.Highlight) {
		t.Fatalf("dark mode sidebar diverged from Chrome/Group/Highlight: solid=%v", pDark.SidebarSolidSelected)
	}

	// Check every built-in preset + a 4-key custom theme + a bright-accent custom theme on light bg.
	fourKey, err := Decode("four-key", []byte(`{"version":2,"base":"auto","surface":"tinted","colors":{"accent":"#006d77","ok":"#2a7b4f","warn":"#9c5a00","err":"#b02a37"}}`))
	if err != nil {
		t.Fatal(err)
	}
	brightAcc, err := Decode("bright-accent", []byte(`{"version":2,"base":"auto","surface":"tinted","colors":{"accent":"#fabd2f","ok":"#2a7b4f","warn":"#9c5a00","err":"#b02a37"}}`))
	if err != nil {
		t.Fatal(err)
	}
	cases := append([]NamedTheme(nil), Presets[:]...)
	cases = append(cases, fourKey, brightAcc)
	for _, th := range cases {
		p := Palette{Background: RGB(0xffffff), Profile: colorprofile.TrueColor, TrueColor: true}
		p.Refresh(th, FillOn)
		if !p.SidebarSolidSelected || p.SidebarSelected == nil || p.SidebarSelectedFg == nil {
			t.Fatalf("%s: missing solid light sidebar selection", th.Name)
		}
		// Non-selected sidebar roles must be readable on Sidebar and SidebarGroup.
		for _, r := range []Role{RoleNormal, RoleStrong, RoleSecondary, RoleQuiet, RoleAccent, RoleRunning, RoleWarning, RoleSuccess, RoleSubagent, RoleError} {
			col := p.SidebarRoles[r].RGB
			if ContrastRatio(col, p.Sidebar) < MinTextContrast || ContrastRatio(col, p.SidebarGroup) < MinTextContrast {
				t.Errorf("%s: SidebarRoles[%d] failed 4.5:1 on Sidebar/SidebarGroup", th.Name, r)
			}
			selCol := p.SidebarSelectedRoles[r].RGB
			if ContrastRatio(selCol, p.SidebarSelected) < MinTextContrast {
				t.Errorf("%s: SidebarSelectedRoles[%d] contrast %.2f < 4.5 on solid %#v", th.Name, r, ContrastRatio(selCol, p.SidebarSelected), p.SidebarSelected)
			}
		}
		if ContrastRatio(p.SidebarRoles[RoleFaint].RGB, p.Sidebar) < MinFaintContrast ||
			ContrastRatio(p.SidebarRoles[RoleFaint].RGB, p.SidebarGroup) < MinFaintContrast {
			t.Errorf("%s: SidebarRoles[RoleFaint] failed 3.0:1", th.Name)
		}
	}
}
