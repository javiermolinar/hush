package theme

import (
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	TerminalName  = "terminal"
	maxThemeBytes = 8 << 10
)

type themeFile struct {
	Version int               `json:"version"`
	Base    string            `json:"base"`
	Surface SurfaceMode       `json:"surface,omitempty"`
	Colors  map[string]string `json:"colors"`
}

func ValidName(name string) bool {
	if len(name) == 0 || len(name) > 48 {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || i > 0 && (c == '-' || c == '_')) {
			return false
		}
	}
	return true
}

func Decode(name string, source []byte) (NamedTheme, error) {
	if !utf8.Valid(source) {
		return NamedTheme{}, errors.New("expected UTF-8")
	}
	var file themeFile
	if err := json.Unmarshal(source, &file, json.RejectUnknownMembers(true)); err != nil {
		return NamedTheme{}, fmt.Errorf("invalid theme JSON: %w", err)
	}
	var base Base
	switch file.Version {
	case 1:
		if file.Base != TerminalName || file.Surface != "" {
			return NamedTheme{}, errors.New("base must be terminal and surface omitted in theme version 1")
		}
	case 2:
		base = Base(file.Base)
		if base != BaseAuto && base != BaseDark && base != BaseLight {
			return NamedTheme{}, errors.New("base must be auto, dark or light in theme version 2")
		}
		switch file.Surface {
		case SurfaceTransparent, SurfaceTinted, SurfaceSolid:
		default:
			return NamedTheme{}, errors.New("surface must be transparent, tinted or solid in theme version 2")
		}
	default:
		return NamedTheme{}, errors.New("expected theme version 1 or 2")
	}
	if file.Colors == nil {
		return NamedTheme{}, errors.New("colors must be a JSON object")
	}
	out := NamedTheme{Name: name, Base: base, Surface: file.Surface}
	for k, value := range file.Colors {
		var role Role
		var valid bool
		if file.Version == 2 {
			role, valid = map[string]Role{"accent": RoleAccent, "ok": RoleSuccess, "warn": RoleWarning, "err": RoleError}[k]
		} else {
			for i, def := range RoleDefs {
				if def.Name != "" && def.Name == k {
					role, valid = Role(i), true
					break
				}
			}
		}
		if !valid {
			return NamedTheme{}, fmt.Errorf("unknown color role %q", k)
		}
		if len(value) != 7 || value[0] != '#' {
			return NamedTheme{}, fmt.Errorf("%s must be a #RRGGBB color", k)
		}
		rgb, err := hex.DecodeString(value[1:])
		if err != nil {
			return NamedTheme{}, fmt.Errorf("%s must be a #RRGGBB color", k)
		}
		out.Colors[role] = color.NRGBA{R: rgb[0], G: rgb[1], B: rgb[2], A: 255}
	}
	return out, nil
}

// ResolveNamed loads a theme by name (override or saved ~/.hush/theme), preferring
// ~/.hush/themes/<name>.json over built-in presets, falling back to terminal.
func ResolveNamed(override string) NamedTheme {
	name := strings.TrimSpace(override)
	home, _ := os.UserHomeDir()
	if name == "" && home != "" {
		if b, err := os.ReadFile(filepath.Join(home, ".hush", "theme")); err == nil {
			name = strings.TrimSpace(string(b))
		}
	}
	if name == "" || name == TerminalName || !ValidName(name) {
		return NamedTheme{Name: TerminalName}
	}
	if home != "" {
		p := filepath.Join(home, ".hush", "themes", name+".json")
		if data, err := os.ReadFile(p); err == nil && len(data) <= maxThemeBytes {
			if decoded, err := Decode(name, data); err == nil {
				return decoded
			}
		}
	}
	if preset, ok := Preset(name); ok {
		return preset
	}
	return NamedTheme{Name: TerminalName}
}

// ResolveSavedFills reads ~/.hush/fills unless an explicit override is given.
func ResolveSavedFills(override FillMode) FillMode {
	if override == FillAuto || override == FillOn || override == FillOff {
		return override
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return FillAuto
	}
	if b, err := os.ReadFile(filepath.Join(home, ".hush", "fills")); err == nil {
		switch m := FillMode(strings.TrimSpace(string(b))); m {
		case FillAuto, FillOn, FillOff:
			return m
		}
	}
	return FillAuto
}

// SaveSelection persists the selected theme name and fill mode to ~/.hush/theme
// and ~/.hush/fills atomically, matching hush v1's persistence format.
func SaveSelection(themeName string, fills FillMode) error {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return errors.New("cannot determine home directory")
	}
	return SaveSelectionIn(filepath.Join(home, ".hush"), themeName, fills)
}

// SaveSelectionIn persists theme and fills under dir (testable seam).
func SaveSelectionIn(dir, themeName string, fills FillMode) error {
	if themeName == "" {
		themeName = TerminalName
	}
	if themeName != TerminalName && !ValidName(themeName) {
		return fmt.Errorf("invalid theme name %q", themeName)
	}
	if fills != FillAuto && fills != FillOn && fills != FillOff {
		fills = FillAuto
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(dir, "theme"), []byte(themeName+"\n")); err != nil {
		return err
	}
	return writeAtomic(filepath.Join(dir, "fills"), []byte(string(fills)+"\n"))
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
