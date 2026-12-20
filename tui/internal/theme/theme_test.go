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
