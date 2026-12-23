package tui

import (
	"image/color"

	"github.com/javiermolinar/hush/tui/internal/theme"
)

const (
	terminalTheme = theme.TerminalName
	maxThemeBytes = theme.MaxThemeBytes
	maxThemeCount = theme.MaxThemeCount
)

type (
	namedTheme = theme.NamedTheme
	themeStore = theme.Store
	themeBook  = theme.Book
)

var (
	presetThemes = theme.Presets
	rosePineDawn = theme.RosePineDawn
)

func validThemeName(name string) bool                       { return theme.ValidName(name) }
func decodeTheme(name string, b []byte) (namedTheme, error) { return theme.Decode(name, b) }
func presetTheme(name string) (namedTheme, bool)            { return theme.Preset(name) }
func themeRGB(hex uint32) color.NRGBA                       { return theme.RGB(hex) }
func clientThemeStore() (themeStore, error)                 { return theme.ClientStore() }

// ThemeTemplate returns an editable v2 JSON theme with all 6 semantic accents.
func ThemeTemplate() string { return theme.ThemeTemplate() }
