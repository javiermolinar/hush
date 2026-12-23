package tui

import (
	"image/color"
	"math"
	"os"
	"regexp"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	x "github.com/javiermolinar/hush/tui/extension"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

// FillMode controls background fills. FillAuto disables them in Rex for legacy v1.
type FillMode = theme.FillMode

const (
	FillAuto FillMode = theme.FillAuto
	FillOn   FillMode = theme.FillOn
	FillOff  FillMode = theme.FillOff
)

var fillModes = []string{string(FillAuto), string(FillOn), string(FillOff)}

// effectiveFills resolves a fill preference for this terminal.
func effectiveFills(mode FillMode) FillMode {
	if mode == FillOn || mode == FillOff {
		return mode
	}
	if os.Getenv("TERM_PROGRAM") == "rex" {
		return FillOff
	}
	return FillOn
}

type surfaceMode = theme.SurfaceMode

const (
	surfaceTransparent surfaceMode = theme.SurfaceTransparent
	surfaceTinted      surfaceMode = theme.SurfaceTinted
	surfaceSolid       surfaceMode = theme.SurfaceSolid
)

type themeBase = theme.Base

const (
	baseAuto  themeBase = theme.BaseAuto
	baseDark  themeBase = theme.BaseDark
	baseLight themeBase = theme.BaseLight
)

type palette struct {
	surfaceMode                        surfaceMode
	semanticTheme                      bool
	panelInk                           string
	contrastAdjusted, contrastNotified bool
	background, foreground             color.Color
	ansiColors                         [16]color.Color
	overrides, lightOverrides          themeColors // a non-empty light set replaces overrides on a light background
	requested                          themeColors // the set roles were last resolved from
	noColor                            bool
	roles                              [roleCount]resolvedRole
	soft, key, selected                color.Color
	softInk, activeTab                 string
}

func fill(s string, c color.Color) string { return theme.Fill(s, c) }

const resetBackground = theme.ResetBackground

// A row's surface resumes after its own nested fills (tabs, chips, diffs)
// and after a full reset from a formatted block.
func surface(s, ink string) string { return theme.Surface(s, ink) }

func (m *Model) control(s string) string { return m.ink(roleControl, s) }

func (m *Model) keyHint(key, label string) string { return m.keyCap(key) + m.quiet(" "+label) }

func (m *Model) keyCap(key string) string { return fill(m.quiet(key), m.palette.key) }

type queryBackground struct{ retries int }

func terminalQueries() tea.Cmd {
	return tea.Batch(tea.RequestBackgroundColor, tea.RequestForegroundColor,
		tea.Raw("\x1b]4;1;?\x07\x1b]4;2;?\x07\x1b]4;3;?\x07\x1b]4;4;?\x07\x1b]4;8;?\x07"),
		tea.Tick(300*time.Millisecond, func(time.Time) tea.Msg { return queryBackground{2} }))
}

func (m *Model) terminalMessage(msg tea.Msg) (bool, tea.Cmd) {
	switch v := msg.(type) {
	case tea.BackgroundColorMsg:
		m.palette.background = v.Color
		m.refreshTheme()
	case tea.ForegroundColorMsg:
		m.palette.foreground = v.Color
		m.refreshTheme()
	case tea.ColorProfileMsg:
		m.theme.TrueColor = v.Profile == colorprofile.TrueColor
		m.refreshTheme()
	case uv.UnknownOscEvent:
		p := strings.Split(strings.TrimSuffix(strings.TrimSuffix(string(v), "\x1b\\"), "\x07"), ";")
		if len(p) != 3 || p[0] != "\x1b]4" || len(p[1]) != 1 || !strings.Contains("12348", p[1]) || !strings.HasPrefix(p[2], "rgb:") {
			return true, nil
		}
		parts := strings.Split(p[2][4:], "/")
		if len(parts) != 3 {
			return true, nil
		}
		var rgb [3]uint8
		for i, s := range parts {
			if len(s) < 2 || len(s) > 4 {
				return true, nil
			}
			n, err := parseHex(s[:2])
			if err != nil {
				return true, nil
			}
			rgb[i] = n
		}
		m.palette.ansiColors[p[1][0]-'0'] = color.NRGBA{R: rgb[0], G: rgb[1], B: rgb[2], A: 255}
		m.refreshTheme()
	case uv.UnknownEvent:
		return true, nil
	case queryBackground:
		if m.palette.background == nil && v.retries > 0 {
			return true, tea.Batch(tea.RequestBackgroundColor, tea.Tick(700*time.Millisecond, func(time.Time) tea.Msg { return queryBackground{v.retries - 1} }))
		}
	default:
		return false, nil
	}
	return true, m.reportContrastAdjustment()
}

func (m *Model) reportContrastAdjustment() tea.Cmd {
	p := &m.palette
	if !m.started || !p.contrastAdjusted || p.contrastNotified || m.focusedDialog() != nil {
		return nil
	}
	p.contrastNotified = true
	return m.notify(m.active, "Raised interface contrast to at least 4.5:1", x.Muted)
}

func (m *Model) refreshTheme() {
	m.theme.Revision++
	p := &m.palette
	bg := p.background
	m.theme.BackgroundKnown = bg != nil
	p.surfaceMode = m.themes.active.Surface
	if p.surfaceMode == "" {
		p.surfaceMode = surfaceTinted
	}
	if bg == nil || !m.theme.TrueColor || m.options.Fills == FillOff || p.noColor {
		p.surfaceMode = surfaceTransparent
	}
	m.theme.Fills = p.surfaceMode != surfaceTransparent
	p.panelInk = ""
	var l, a, b float64
	if bg != nil {
		l, a, b = oklab(bg)
	}
	m.theme.Light = bg != nil && l >= 0.6
	switch m.themes.active.Base {
	case baseDark:
		m.theme.Light = false
	case baseLight:
		m.theme.Light = true
	}
	p.semanticTheme = m.themes.active.Base != ""
	p.resolveRoles(m.theme.TrueColor && !p.noColor, m.theme.Light)
	p.ensureContrast(m.theme.TrueColor && !p.noColor)
	if p.surfaceMode == surfaceSolid {
		p.panelInk = ansi.NewStyle().BackgroundColor(bg).String()
	}
	p.soft, p.key, p.selected = nil, nil, nil
	p.softInk, p.activeTab = "", ""
	if !m.theme.Fills {
		return
	}
	foreground, quiet := p.swatch(roleNormal), p.swatch(roleQuiet)
	readable := func(surface color.Color) bool {
		return surface != nil && (foreground == nil || contrastRatio(surface, foreground) >= minTextContrast) &&
			(quiet == nil || contrastRatio(surface, quiet) >= minTextContrast)
	}
	if c := p.roleFill(roleCursor, .15); readable(c) {
		p.selected = c
	}
	step := 0.045
	if l >= 0.6 {
		step = -0.03
	}
	soft := fromLab(l+step, a, b)
	next, _, _ := oklab(soft)
	if math.Abs(next-l) >= 0.015 && readable(soft) {
		p.soft = soft
		p.softInk = ansi.NewStyle().BackgroundColor(soft).String()
		if m.themes.active.Surface == surfaceTinted && p.surfaceMode == surfaceTinted {
			p.panelInk = p.softInk // explicit v2 tinted panels use the derived surface
		}
		if key := fromLab(l+1.8*step, a, b); readable(key) {
			p.key = key
		}
	}
	for _, amount := range []float64{.26, .15, .08} {
		if c := p.roleFill(roleCursor, amount); readable(c) {
			p.activeTab = ansi.NewStyle().BackgroundColor(c).String()
			break
		}
	}

	controls := p.roles[roleControl]
	if controls.custom && (p.selected == nil || contrastRatio(controls.rgb, p.selected) >= 4.5) &&
		(p.key == nil || contrastRatio(controls.rgb, p.key) >= 4.5) {
		return
	}
	if fallback := p.terminalRole(roleControl); fallback.rgb == nil || contrastRatio(fallback.rgb, bg) >= 4.5 {
		p.roles[roleControl] = fallback
	}
	if ink := blendPalette(bg, foreground, .78); ink != nil && contrastRatio(ink, bg) >= 4.5 &&
		(p.selected == nil || contrastRatio(ink, p.selected) >= 4.5) {
		p.roles[roleControl] = resolvedRole{rgb: ink, ink: roleInk{ansi.NewStyle().ForegroundColor(ink).String(), resetForeground}}
	}
}

func (p *palette) roleFill(role colorRole, amount float64) color.Color {
	swatch := p.roles[role]
	fill := blendPalette(p.background, swatch.rgb, amount)
	// Keep the default fills byte-for-byte, but don't blend a custom
	// foreground toward itself if it would lose contrast on the result.
	if swatch.custom && fill != nil && contrastRatio(fill, swatch.rgb) < 4.5 {
		return nil
	}
	return fill
}

func contrastRatio(a, b color.Color) float64          { return theme.ContrastRatio(a, b) }
func oklab(c color.Color) (float64, float64, float64) { return theme.OKLab(c) }
func fromLab(L, a, b float64) color.Color             { return theme.FromLab(L, a, b) }
func blendPalette(first, second color.Color, amount float64) color.Color {
	return theme.Blend(first, second, amount)
}

var foregroundSGR = regexp.MustCompile("^\x1b\\[(?:[012345679]|2[2345789]|3[0-79]|9[0-7])(?:;(?:[012345679]|2[2345789]|3[0-79]|9[0-7]))*m$")

// Child views may use simple foreground/emphasis SGR, never cursor motion,
// hyperlinks, clipboard commands, raw terminal writes or background colors.
func scopeView(s string, n int) string {
	var b strings.Builder
	var state byte
	for s = limitText(s, n); s != ""; {
		part, w, count, next := ansi.DecodeSequence(s, state, nil)
		if count <= 0 {
			break
		}
		if w > 0 || part == "\n" {
			b.WriteString(safeText(part))
		} else if part == ansi.ResetStyle || len(part) > 2 && part[0] == 27 && foregroundSGR.MatchString(part) {
			b.WriteString(part)
		} else if len(part) == 1 && part[0] < 32 {
			b.WriteString(safeText(part))
		}
		state, s = next, s[count:]
	}
	return b.String()
}
