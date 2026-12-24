package tui

import (
	"bytes"
	"fmt"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/javiermolinar/hush/tui/internal/theme"
)

const violetThemeJSON = `{"version":1,"base":"terminal","colors":{"accent":"#8b9df5","syntax_keyword":"#c69af7"}}`
const inkThemeJSON = `{"version":1,"base":"terminal","colors":{"accent":"#402886","control":"#35324d","link":"#173f83","syntax_literal":"#72231c"}}`

func themeFixture(t *testing.T) (themeStore, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM_PROGRAM", "")
	themeDir := filepath.Join(home, ".hush", "themes")
	if err := os.MkdirAll(themeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeThemeFixture(t, themeDir, "violet.json", violetThemeJSON)
	writeThemeFixture(t, themeDir, "ink.json", inkThemeJSON)
	return theme.NewStore(home), themeDir
}

func writeThemeFixture(t *testing.T, dir, file, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestGeneratedThemeTemplateCoversAllRoles(t *testing.T) {
	value, err := decodeTheme("starter", []byte(ThemeTemplate()))
	if err != nil {
		t.Fatal(err)
	}
	wantRoles := map[colorRole]bool{}
	for _, r := range theme.SemanticRoles {
		wantRoles[r] = true
	}
	for i := range roleCount {
		if wantRoles[i] && value.Colors[i] == nil || !wantRoles[i] && value.Colors[i] != nil {
			t.Errorf("template role %d (%q) unexpected: %v", i, colorRoles[i].name, value.Colors[i])
		}
	}
	partial, err := decodeTheme("violet", []byte(violetThemeJSON))
	if err != nil || partial.Colors[roleAccent] != (color.NRGBA{R: 139, G: 157, B: 245, A: 255}) || partial.Colors[roleLink] != nil {
		t.Fatalf("partial theme: %+v %v", partial, err)
	}
	for _, tc := range []struct{ name, body, want string }{
		{"version", `{"version":2,"base":"terminal","colors":{}}`, "version 1"},
		{"base", `{"version":1,"base":"light","colors":{}}`, "base must be terminal"},
		{"role", `{"version":1,"base":"terminal","colors":{"unknown":"#000000"}}`, "unknown color role"},
		{"background", `{"version":1,"base":"terminal","colors":{"background":"#000000"}}`, "unknown color role"},
		{"code", `{"version":1,"base":"terminal","colors":{},"command":"exit"}`, "unknown object member name"},
		{"duplicate", `{"version":1,"base":"terminal","colors":{"accent":"\u001b[31m","accent":"#123456"}}`, "duplicate"},
		{"fieldCase", `{"Version":1,"base":"terminal","colors":{}}`, "unknown object member name"},
		{"null", `{"version":1,"base":"terminal","colors":null}`, "colors must be"},
		{"hex", `{"version":1,"base":"terminal","colors":{"accent":"#xxabcd"}}`, "#RRGGBB"},
		{"short", `{"version":1,"base":"terminal","colors":{"accent":"#abc"}}`, "#RRGGBB"},
		{"escape", `{"version":1,"base":"terminal","colors":{"accent":"\u001b[34m"}}`, "#RRGGBB"},
		{"trailing", violetThemeJSON + " {}", "invalid theme JSON"},
		{"utf8", string([]byte{0xff}), "UTF-8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if decoded, err := decodeTheme(tc.name, []byte(tc.body)); err == nil || !strings.Contains(err.Error(), tc.want) || decoded.Name != "" {
				t.Fatalf("got %+v, %v; want %q error", decoded, err, tc.want)
			}
		})
	}
}

func TestPresetThemesOnFreshHome(t *testing.T) {
	store := theme.NewStore(t.TempDir())
	book := store.List(t.Context())
	if book.Problem != "" || len(book.Choices) != len(presetThemes)+1 || book.Choices[0].Name != terminalTheme {
		t.Fatalf("unexpected fresh catalog: %+v", book)
	}
	seen := map[string]bool{terminalTheme: true}
	for _, chosen := range book.Choices[1:] {
		if !validThemeName(chosen.Name) || seen[chosen.Name] || chosen.Colors[roleNormal] != nil || chosen.Light[roleNormal] != nil {
			t.Fatalf("invalid or duplicate preset: %+v", chosen)
		}
		seen[chosen.Name] = true
		// Check each set on the Catppuccin review terminal and on the
		// background of the palette it adapts, which may be harder to meet.
		refs := presetBackgrounds[chosen.Name]
		for _, set := range []struct {
			name   string
			colors themeColors
			bgs    []uint32
		}{{"dark", chosen.Colors, append([]uint32{0x1e1e2e}, refs.dark...)}, {"light", chosen.Light, append([]uint32{0xeff1f5}, refs.light...)}} {
			for _, bg := range set.bgs {
				for _, role := range theme.SemanticRoles {
					if set.colors[role] == nil || contrastRatio(set.colors[role], themeRGB(bg)) < 4.5 {
						t.Errorf("%s %s: %s doesn't meet contrast on #%06x", chosen.Name, set.name, colorRoles[role].name, bg)
					}
				}
			}
		}
		if got, err := store.Load(chosen.Name); err != nil || got != chosen {
			t.Fatalf("preset override on first launch: %+v %v", got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(store.Home(), ".hush")); !os.IsNotExist(err) {
		t.Fatalf("listing or launching a preset created config: %v", err)
	}
	if got, err := store.Load(""); err != nil || got.Name != terminalTheme {
		t.Fatalf("preset changed the default: %+v %v", got, err)
	}
}

// Source backgrounds: Gruvbox dark0 and light0, and Rosé Pine's bases.
var presetBackgrounds = map[string]struct{ dark, light []uint32 }{
	"gruvbox":        {[]uint32{0x282828}, []uint32{0xfbf1c7}},
	"rose-pine":      {[]uint32{0x191724}, []uint32{0xfaf4ed}},
	"rose-pine-moon": {[]uint32{0x232136}, []uint32{0xfaf4ed}},
}

func TestPresetRolesStayDistinct(t *testing.T) {
	distance := func(a, b color.Color) float64 {
		l1, a1, b1 := oklab(a)
		l2, a2, b2 := oklab(b)
		return math.Sqrt((l1-l2)*(l1-l2) + (a1-a2)*(a1-a2) + (b1-b2)*(b1-b2))
	}
	type pair struct {
		a, b colorRole
		min  float64
	}
	var pairs []pair
	for i, a := range theme.SemanticRoles {
		for _, b := range theme.SemanticRoles[i+1:] {
			minDist := 0.05
			if a == roleError || b == roleError {
				minDist = 0.07
			}
			pairs = append(pairs, pair{a, b, minDist})
		}
	}
	for _, preset := range presetThemes {
		for set, colors := range map[string]themeColors{"dark": preset.Colors, "light": preset.Light} {
			for _, p := range pairs {
				if d := distance(colors[p.a], colors[p.b]); d < p.min {
					t.Errorf("%s %s: %s and %s are too similar (OKLab %.3f < %.2f)", preset.Name, set,
						colorRoles[p.a].name, colorRoles[p.b].name, d, p.min)
				}
			}
		}
	}
}

func TestPresetsNeedAResolvableThemeDirectory(t *testing.T) {
	// Presets resolve through ~/.hush/themes. If it can't be opened, an
	// override can't be ruled out, so the picker must not offer what load
	// and save reject.
	for _, blocked := range []string{".hush", filepath.Join(".hush", "themes")} {
		t.Run(blocked, func(t *testing.T) {
			home := t.TempDir()
			if err := os.MkdirAll(filepath.Join(home, filepath.Dir(blocked)), 0o700); err != nil {
				t.Fatal(err)
			}
			writeThemeFixture(t, home, blocked, "not a directory")
			store := theme.NewStore(home)
			book := store.List(t.Context())
			if len(book.Choices) != 1 || book.Choices[0].Name != terminalTheme || !strings.HasPrefix(book.Problem, "Open ~/") {
				t.Fatalf("offered presets that can't be applied: %+v", book)
			}
			preset, _ := presetTheme("gruvbox")
			if err := store.Save(t.Context(), preset); err == nil {
				t.Fatal("saved a preset that can't resolve")
			}
			if got, err := store.Load(preset.Name); err == nil || got.Name != terminalTheme {
				t.Fatalf("launched a preset that can't resolve: %+v %v", got, err)
			}
		})
	}
}

func TestThemeListKeepsFirstProblem(t *testing.T) {
	store, dir := themeFixture(t)
	writeThemeFixture(t, dir, "kitt.json", "invalid")
	for i := range maxThemeCount + 1 {
		writeThemeFixture(t, dir, fmt.Sprintf("extra-%02d.json", i), violetThemeJSON)
	}
	if book := store.List(t.Context()); !strings.Contains(book.Problem, "kitt.json") {
		t.Fatalf("the theme cap hid why kitt is missing: %q", book.Problem)
	}
	if err := os.Remove(filepath.Join(dir, "kitt.json")); err != nil {
		t.Fatal(err)
	}
	if book := store.List(t.Context()); !strings.Contains(book.Problem, "64 additional themes") {
		t.Fatalf("missing theme cap notice: %q", book.Problem)
	}
}

func TestLocalThemeOverridesPreset(t *testing.T) {
	store, dir := themeFixture(t)
	preset, _ := presetTheme("rose-pine")
	writeThemeFixture(t, dir, "rose-pine.json", violetThemeJSON)
	custom, err := store.Load("rose-pine")
	if err != nil || custom.Colors[roleAccent] != themeRGB(0x8b9df5) {
		t.Fatalf("local file didn't take precedence: %+v %v", custom, err)
	}
	count := 0
	for _, choice := range store.List(t.Context()).Choices {
		if choice.Name == custom.Name {
			count++
			if choice != custom {
				t.Fatal("picker displayed the preset instead of the local file")
			}
		}
	}
	if count != 1 {
		t.Fatalf("picker listed %d choices for %s", count, custom.Name)
	}
	if err := store.Save(t.Context(), preset); err == nil {
		t.Fatal("saved a preset when the effective theme was the local file")
	}
	if err := store.Save(t.Context(), custom); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Load(""); err != nil || got != custom {
		t.Fatalf("saved override didn't reload: %+v %v", got, err)
	}
	writeThemeFixture(t, dir, "rose-pine.json", "invalid")
	if got, err := store.Load("rose-pine"); err == nil || got.Name != terminalTheme {
		t.Fatal("bad local override was silently substituted")
	}
	book := store.List(t.Context())
	for _, choice := range book.Choices {
		if choice.Name == preset.Name {
			t.Fatal("invalid effective theme was offered in the picker")
		}
	}
	if !strings.Contains(book.Problem, "rose-pine.json") {
		t.Fatalf("missing diagnostic: %q", book.Problem)
	}
	if err := os.Remove(filepath.Join(dir, "rose-pine.json")); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Load(""); err != nil || got != preset {
		t.Fatalf("missing override didn't fall back to the preset: %+v %v", got, err)
	}
}

func TestThemeStoreScopeAndPersistence(t *testing.T) {
	store, dir := themeFixture(t)
	chosen, err := store.Load("violet")
	if err != nil || chosen.Name != "violet" {
		t.Fatalf("named theme not loaded: %+v %v", chosen, err)
	}
	if err := store.Save(t.Context(), chosen); err != nil {
		t.Fatal(err)
	}
	got, _ := store.Load("")
	if got != chosen {
		t.Fatal("the saved choice did not load on next launch")
	}
	got, _ = store.Load("ink")
	if got.Name != "ink" || got == chosen {
		t.Fatal("explicit launch choice did not override the preference")
	}
	if got, _ := store.Load(""); got != chosen {
		t.Fatal("explicit launch choice changed the preference")
	}

	workspace := t.TempDir()
	writeThemeFixture(t, workspace, "rogue.json", violetThemeJSON)
	t.Chdir(workspace)
	if err := os.Symlink(filepath.Join(workspace, "rogue.json"), filepath.Join(dir, "rogue.json")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"rogue", "../rogue", "./violet", "A/B", "a\x1b", "ink.json", "MISSING"} {
		if got, err := store.Load(name); err == nil || got.Name != terminalTheme {
			t.Errorf("accepted out-of-scope theme %q: %+v %v", name, got, err)
		}
	}
	writeThemeFixture(t, dir, "huge.json", string(bytes.Repeat([]byte{' '}, maxThemeBytes+1)))
	if _, err := store.Load("huge"); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversize theme: %v", err)
	}
	preference := filepath.Join(store.Home(), ".hush", "state", "ui.json")
	if err := os.Remove(preference); err != nil {
		t.Fatal(err)
	}
	nontheme := filepath.Join(workspace, "unchanged")
	writeThemeFixture(t, workspace, "unchanged", "sentinel")
	if err := os.Symlink(nontheme, preference); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(""); err == nil {
		t.Fatal("followed a preference symlink")
	}
	if err := store.Save(t.Context(), chosen); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(nontheme); err != nil || string(raw) != "sentinel" {
		t.Fatalf("saving followed the preference symlink: %s %v", raw, err)
	}
	if info, err := os.Lstat(preference); err != nil || info.Mode().Perm() != 0o600 || !info.Mode().IsRegular() {
		t.Fatalf("preference not a private regular file: %v %v", info, err)
	}
}
