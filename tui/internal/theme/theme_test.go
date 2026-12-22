package theme

import (
	"bytes"
	"image/color"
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
	th, err := os.ReadFile(filepath.Join(dir, "theme"))
	if err != nil || strings.TrimSpace(string(th)) != "gruvbox" {
		t.Fatalf("saved theme = %q, err=%v", string(th), err)
	}
	fl, err := os.ReadFile(filepath.Join(dir, "fills"))
	if err != nil || strings.TrimSpace(string(fl)) != "off" {
		t.Fatalf("saved fills = %q, err=%v", string(fl), err)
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
