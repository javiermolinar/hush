package theme

import (
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

func TestV2StylesPaletteAndContrast(t *testing.T) {
	// 1. ANSI256 (TrueColor=false) with OSC 4 reported must NOT emit 24-bit RGB
	//    on border glyphs or non-custom roles; sides and horizontal runs match.
	p256 := Palette{
		Background: color.NRGBA{R: 0x16, G: 0x18, B: 0x20, A: 0xff},
		Foreground: color.NRGBA{R: 0xe6, G: 0xe9, B: 0xf2, A: 0xff},
		TrueColor:  false,
	}
	p256.AnsiColors[4] = color.NRGBA{R: 95, G: 135, B: 215, A: 255}
	p256.Refresh(NamedTheme{Name: TerminalName}, FillOn)
	s256 := p256.V2()
	if s256.FocusLeftGlyph != s256.FocusHorizInk.Paint("│") {
		t.Fatalf("ANSI256 border mismatch: side=%q horiz=%q", s256.FocusLeftGlyph, s256.FocusHorizInk.Paint("│"))
	}
	if strings.Contains(s256.FocusLeftGlyph, "38;2;") || strings.Contains(s256.PillAccent.Render("RUN"), "38;2;") {
		t.Fatalf("ANSI256 emitted 24-bit RGB: glyph=%q pill=%q", s256.FocusLeftGlyph, s256.PillAccent.Render("RUN"))
	}

	// 2. FillOff must not emit background fills (48;) or reverse video (7m) on pills/buttons.
	pOff := Palette{
		Background: color.NRGBA{R: 0x16, G: 0x18, B: 0x20, A: 0xff},
		Foreground: color.NRGBA{R: 0xe6, G: 0xe9, B: 0xf2, A: 0xff},
		TrueColor:  true,
	}
	pOff.Refresh(NamedTheme{Name: TerminalName}, FillOff)
	sOff := pOff.V2()
	for name, out := range map[string]string{
		"PillAccent":      sOff.PillAccent.Render("THINKING"),
		"PillIdle":        sOff.PillIdle.Render("IDLE"),
		"ButtonPrimary":   sOff.ButtonPrimary.Render("OK"),
		"ButtonSecondary": sOff.ButtonSecondary.Render("Cancel"),
	} {
		if strings.Contains(out, "\x1b[48;") || strings.Contains(out, "\x1b[7m") {
			t.Errorf("FillOff %s painted background or reverse: %q", name, out)
		}
	}

	// 3. Solid pill contrastEndpoint stays >= 4.5:1 even on mid-gray (120,120,120).
	midGray := color.NRGBA{R: 120, G: 120, B: 120, A: 255}
	if r := ContrastRatio(contrastEndpoint(midGray), midGray); r < MinTextContrast {
		t.Fatalf("contrastEndpoint on mid-gray = %.2f < %.1f", r, MinTextContrast)
	}
}
