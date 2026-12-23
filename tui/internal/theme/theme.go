package theme

import (
	"image/color"
	"math"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
)

// Role identifies a semantic foreground role shared across Hush TUI packages.
type Role uint8

const (
	RoleNormal Role = iota
	RoleStrong
	RoleQuiet
	RoleLive
	RoleLink
	RoleCursor
	RoleSecondary
	RoleAccent
	RoleSuccess
	RoleWarning
	RoleError
	RoleSyntaxKeyword
	RoleSyntaxLiteral
	RoleSyntaxComment
	RoleFaint
	RoleRunning
	RoleSubagent
	RoleCount
)

// SemanticRoles lists the 6 canonical accent roles configurable by themes.
var SemanticRoles = [...]Role{
	RoleAccent,
	RoleRunning,
	RoleWarning,
	RoleSuccess,
	RoleSubagent,
	RoleError,
}

// SemanticKey returns the JSON v2 key for one of the 6 semantic accent roles.
func SemanticKey(r Role) (string, bool) {
	switch r {
	case RoleAccent:
		return "accent", true
	case RoleRunning:
		return "running", true
	case RoleWarning:
		return "warn", true
	case RoleSuccess:
		return "ok", true
	case RoleSubagent:
		return "subagent", true
	case RoleError:
		return "err", true
	default:
		return "", false
	}
}

const (
	ResetForeground  = "\x1b[39m"
	ResetBackground  = "\x1b[49m"
	ResetSyntax      = "\x1b[0m"
	MinTextContrast  = 4.5
	MinFaintContrast = 3.0
)

var (
	ItalicInk        = RoleInk{Start: "\x1b[3m", End: "\x1b[23m"}
	StrikeInk        = RoleInk{Start: "\x1b[9m", End: "\x1b[29m"}
	LinkUnderline    = RoleInk{Start: "\x1b[4m", End: "\x1b[24m"}
	PathUnderline    = RoleInk{Start: "\x1b[4:4m", End: "\x1b[24m"}
	ReverseSelection = RoleInk{Start: "\x1b[7m", End: "\x1b[27m"}
)

type RoleInk struct {
	Start string
	End   string
}

func (i RoleInk) Paint(s string) string {
	if s == "" || i.Start == "" {
		return s
	}
	return i.Start + s + i.End
}

type RoleDefinition struct {
	Name     string
	Terminal RoleInk
}

var RoleDefs = [RoleCount]RoleDefinition{
	RoleStrong:        {Terminal: RoleInk{"\x1b[1m", "\x1b[22m"}},
	RoleNormal:        {},
	RoleSecondary:     {Name: "secondary"},
	RoleQuiet:         {Name: "muted"},
	RoleFaint:         {Name: "faint"},
	RoleLive:          {Terminal: RoleInk{"\x1b[3m", "\x1b[23m"}},
	RoleLink:          {Name: "link"},
	RoleCursor:        {},
	RoleAccent:        {Name: "accent", Terminal: RoleInk{"\x1b[34m", ResetForeground}},
	RoleRunning:       {Name: "running", Terminal: RoleInk{"\x1b[33m", ResetForeground}},
	RoleSuccess:       {Name: "success", Terminal: RoleInk{"\x1b[32m", ResetForeground}},
	RoleWarning:       {Name: "warning", Terminal: RoleInk{"\x1b[33m", ResetForeground}},
	RoleSubagent:      {Name: "subagent", Terminal: RoleInk{"\x1b[35m", ResetForeground}},
	RoleError:         {Name: "error", Terminal: RoleInk{"\x1b[31m", ResetForeground}},
	RoleSyntaxKeyword: {Name: "syntax_keyword", Terminal: RoleInk{"\x1b[35m", ResetSyntax}},
	RoleSyntaxLiteral: {Name: "syntax_literal", Terminal: RoleInk{"\x1b[36m", ResetSyntax}},
	RoleSyntaxComment: {Name: "syntax_comment", Terminal: RoleInk{End: ResetSyntax}},
}

type Colors [RoleCount]color.Color

type FillMode string

const (
	FillAuto FillMode = "auto"
	FillOn   FillMode = "on"
	FillOff  FillMode = "off"
)

// EffectiveFills resolves Auto without changing the saved preference.
func EffectiveFills(mode FillMode) FillMode {
	if mode == FillOff {
		return FillOff
	}
	return FillOn
}

type SurfaceMode string

const (
	SurfaceTransparent SurfaceMode = "transparent"
	SurfaceTinted      SurfaceMode = "tinted"
	SurfaceSolid       SurfaceMode = "solid"
)

type Base string

const (
	BaseAuto  Base = "auto"
	BaseDark  Base = "dark"
	BaseLight Base = "light"
)

type NamedTheme struct {
	Name    string
	Surface SurfaceMode
	Base    Base
	Colors  Colors
	Light   Colors
}

type ResolvedRole struct {
	Ink    RoleInk
	RGB    color.Color
	Custom bool
}

type Palette struct {
	SurfaceMode      SurfaceMode
	SemanticTheme    bool
	ContrastAdjusted bool
	Background       color.Color
	Foreground       color.Color
	Overrides        Colors
	LightOverrides   Colors
	Requested        Colors
	NoColor          bool
	TrueColor        bool
	Profile          colorprofile.Profile
	Light            bool
	Fills            bool
	Revision         uint64
	Roles            [RoleCount]ResolvedRole
	// Transparent terminal Ground plus a 3-step accent-derived surface ramp
	// (Chrome: header/code/cards, Group, Highlight: overlays) and sidebar-scoped
	// surfaces/roles so light-mode solid accent selection does not darken shared
	// Chrome (header, transcript inline code) or global text roles.
	Ground               color.Color
	Chrome               color.Color
	Group                color.Color
	Highlight            color.Color
	Sidebar              color.Color
	SidebarGroup         color.Color
	SidebarSelected      color.Color
	SidebarSelectedFg    color.Color
	RailDivider          color.Color
	ChromeInk            string
	GroupInk             string
	HighlightInk         string
	SidebarInk           string
	SidebarGroupInk      string
	SidebarSelectedInk   string
	SidebarSolidSelected bool
	SidebarRoles         [RoleCount]ResolvedRole
	SidebarSelectedRoles [RoleCount]ResolvedRole
	RailDividerInk       RoleInk
	AccentBoldInk        RoleInk
	DottedLinkInk        RoleInk

	colorSchemeGen uint64
	v2Rev          uint64
	v2Valid        bool
	v2             *V2Styles
}

// EffectiveProfile returns the resolved colorprofile.Profile for this palette.
func (p *Palette) EffectiveProfile() colorprofile.Profile {
	if p == nil || p.NoColor {
		return colorprofile.Ascii
	}
	if p.Profile != 0 {
		return p.Profile
	}
	if p.TrueColor {
		return colorprofile.TrueColor
	}
	return colorprofile.ANSI256
}

func RGB(hex uint32) color.NRGBA {
	return color.NRGBA{R: uint8(hex >> 16), G: uint8(hex >> 8), B: uint8(hex), A: 255}
}

func Fill(s string, c color.Color) string {
	if c == nil || s == "" {
		return s
	}
	return lipgloss.NewStyle().Background(c).Render(s)
}

func Surface(s, ink string) string {
	if ink == "" || s == "" {
		return s
	}
	s = strings.ReplaceAll(s, ResetBackground, ink)
	s = strings.ReplaceAll(s, ansi.ResetStyle, ansi.ResetStyle+ink)
	s = strings.ReplaceAll(s, "\x1b[0m", "\x1b[0m"+ink)
	return ink + s + ResetBackground
}

func (p *Palette) ApplyTheme(t NamedTheme) {
	p.Overrides = t.Colors
	p.LightOverrides = t.Light
	p.SurfaceMode = t.Surface
	p.SemanticTheme = t.Base != ""
}

func (p *Palette) Refresh(active NamedTheme, fillMode FillMode) {
	p.Revision++
	profile := p.EffectiveProfile()
	bg := p.Background
	surfaceMode := active.Surface
	if surfaceMode == "" {
		surfaceMode = SurfaceTinted
	}
	effFills := EffectiveFills(fillMode)
	if effFills == FillOff || bg == nil || profile != colorprofile.TrueColor {
		surfaceMode = SurfaceTransparent
	}
	p.SurfaceMode = surfaceMode
	p.Fills = surfaceMode != SurfaceTransparent
	var l float64
	if bg != nil {
		l, _, _ = OKLab(bg)
	}
	p.Light = bg != nil && l >= 0.6
	switch active.Base {
	case BaseDark:
		p.Light = false
	case BaseLight:
		p.Light = true
	}
	p.SemanticTheme = active.Base != ""
	p.Overrides = active.Colors
	p.LightOverrides = active.Light

	p.Ground = bg
	p.Chrome, p.Group, p.Highlight = nil, nil, nil
	p.ChromeInk, p.GroupInk, p.HighlightInk = "", "", ""
	p.Sidebar, p.SidebarGroup, p.SidebarSelected, p.SidebarSelectedFg = nil, nil, nil, nil
	p.SidebarInk, p.SidebarGroupInk, p.SidebarSelectedInk = "", "", ""
	p.SidebarSolidSelected = false
	var activeAccent color.Color
	if p.Fills {
		req := active.Colors
		if p.Light && active.Light != (Colors{}) {
			req = active.Light
		}
		activeAccent = req[RoleAccent]
		if activeAccent == nil {
			activeAccent = DefaultTokens.Blue.Resolve(p.Light, profile)
		}
		chrome, group, highlight := deriveSidebarSurfaces(bg, activeAccent, p.Light, surfaceMode, profile)
		end := contrastEndpoint(bg)
		// Forced dark/light palettes may be opposite to the real terminal. In
		// that case no single foreground can be read on all surfaces.
		if ContrastRatio(end, chrome) < MinTextContrast ||
			ContrastRatio(end, group) < MinTextContrast ||
			ContrastRatio(end, highlight) < MinTextContrast {
			p.SurfaceMode, p.Fills = SurfaceTransparent, false
		} else {
			p.Chrome, p.Group, p.Highlight = chrome, group, highlight
			p.ChromeInk = ansi.NewStyle().BackgroundColor(chrome).String()
			p.GroupInk = ansi.NewStyle().BackgroundColor(group).String()
			p.HighlightInk = ansi.NewStyle().BackgroundColor(highlight).String()

			if p.Light {
				sb, sbGroup, sbSel, sbFg := deriveLightSidebarSurfaces(bg, activeAccent, surfaceMode, profile)
				if ContrastRatio(end, sb) >= MinTextContrast && ContrastRatio(end, sbGroup) >= MinTextContrast && sbSel != nil && sbFg != nil {
					p.Sidebar, p.SidebarGroup, p.SidebarSelected, p.SidebarSelectedFg = sb, sbGroup, sbSel, sbFg
					p.SidebarInk = ansi.NewStyle().BackgroundColor(sb).String()
					p.SidebarGroupInk = ansi.NewStyle().BackgroundColor(sbGroup).String()
					p.SidebarSelectedInk = ansi.NewStyle().BackgroundColor(sbSel).String()
					p.SidebarSolidSelected = true
				} else {
					p.Sidebar, p.SidebarGroup, p.SidebarSelected = chrome, group, highlight
					p.SidebarInk, p.SidebarGroupInk, p.SidebarSelectedInk = p.ChromeInk, p.GroupInk, p.HighlightInk
				}
			} else {
				p.Sidebar, p.SidebarGroup, p.SidebarSelected = chrome, group, highlight
				p.SidebarInk, p.SidebarGroupInk, p.SidebarSelectedInk = p.ChromeInk, p.GroupInk, p.HighlightInk
			}
		}
	}
	p.resolveRoles(profile)
	p.resolveSidebarRoles(active, profile)

	// Decorative rail/main divider foreground works across all profiles (including FillOff).
	p.RailDivider = DefaultTokens.RailDivider.Resolve(p.Light, profile)
	if p.RailDivider != nil {
		p.RailDividerInk = RoleInk{Start: ansi.NewStyle().ForegroundColor(p.RailDivider).String(), End: ResetForeground}
	} else {
		p.RailDividerInk = RoleInk{}
	}

	// Accent + bold ink for Markdown H2 headings.
	if acc := p.Roles[RoleAccent].Ink; acc.Start != "" {
		p.AccentBoldInk = RoleInk{Start: acc.Start + "\x1b[1m", End: "\x1b[22m" + acc.End}
	} else {
		p.AccentBoldInk = RoleInk{Start: "\x1b[1m", End: "\x1b[22m"}
	}

	// Faint-coloured dotted underline for clickable OSC 8 links.
	if faintCol := p.Roles[RoleFaint].RGB; faintCol != nil && !p.NoColor && profile != colorprofile.Ascii && profile != colorprofile.NoTTY {
		uStyle := ansi.NewStyle().UnderlineStyle(ansi.UnderlineStyleDotted).UnderlineColor(faintCol).String()
		p.DottedLinkInk = RoleInk{Start: uStyle, End: "\x1b[24;59m"}
	} else {
		p.DottedLinkInk = PathUnderline
	}

}

func (p *Palette) Ink(role Role, s string) string {
	return p.Roles[role].Ink.Paint(s)
}

func (p *Palette) Swatch(role Role) color.Color {
	return p.Roles[role].RGB
}

func (p *Palette) resolveRoles(profile colorprofile.Profile) {
	p.ContrastAdjusted = false
	p.Requested = p.Overrides
	if p.Light && p.LightOverrides != (Colors{}) {
		p.Requested = p.LightOverrides
	}
	for role, def := range RoleDefs {
		r := Role(role)
		if profile == colorprofile.Ascii || profile == colorprofile.NoTTY {
			p.Roles[r] = ResolvedRole{}
			if r == RoleStrong {
				p.Roles[r].Ink = def.Terminal
			}
			continue
		}
		// OSC 10 and 11 can arrive in either order, or not at all. Inherit
		// terminal text and ANSI colours until the real background is known.
		if p.Background == nil {
			p.Roles[r] = ResolvedRole{Ink: def.Terminal}
			continue
		}
		token, _ := RoleToken(r)
		col := token.Resolve(p.Light, profile)
		custom := profile == colorprofile.TrueColor && p.Requested[r] != nil
		if custom {
			col = p.Requested[r]
		}
		minimum := MinTextContrast
		if r == RoleFaint {
			minimum = MinFaintContrast
		}
		if profile == colorprofile.TrueColor || profile == colorprofile.ANSI256 {
			if !p.readable(col, minimum) {
				col = p.adjustContrast(col, profile, minimum)
				p.ContrastAdjusted = true
			}
		}
		ink := RoleInk{ansi.NewStyle().ForegroundColor(col).String(), ResetForeground}
		if def.Terminal.End == ResetSyntax {
			ink.End = ResetSyntax
		}
		if r == RoleStrong {
			ink.Start += def.Terminal.Start
			ink.End = def.Terminal.End + ink.End
		}
		p.Roles[r] = ResolvedRole{RGB: col, Ink: ink, Custom: custom}
	}
	if !p.Roles[RoleSyntaxComment].Custom {
		p.Roles[RoleSyntaxComment] = withSyntaxReset(p.Roles[RoleQuiet])
	}
	accent := p.Roles[RoleAccent]
	if !p.Roles[RoleLink].Custom {
		p.Roles[RoleLink] = accent
	}
	if !p.Roles[RoleSyntaxKeyword].Custom {
		kw := p.Roles[RoleSubagent]
		if !kw.Custom && p.SemanticTheme && accent.Custom {
			kw = accent
		}
		p.Roles[RoleSyntaxKeyword] = withSyntaxReset(kw)
	}
	if !p.Roles[RoleSyntaxLiteral].Custom {
		p.Roles[RoleSyntaxLiteral] = withSyntaxReset(p.Roles[RoleSuccess])
	}
	p.Roles[RoleCursor] = accent
	live := RoleDefs[RoleLive].Terminal
	accent.Ink = RoleInk{accent.Ink.Start + live.Start, live.End + accent.Ink.End}
	p.Roles[RoleLive] = accent
}

func withSyntaxReset(r ResolvedRole) ResolvedRole {
	if r.Ink.Start != "" {
		r.Ink.End = ResetSyntax
	}
	return r
}

func (p *Palette) readable(fg color.Color, minimum float64) bool {
	return ContrastRatio(fg, p.Background) >= minimum &&
		(!p.Fills || (ContrastRatio(fg, p.Chrome) >= minimum &&
			ContrastRatio(fg, p.Group) >= minimum &&
			ContrastRatio(fg, p.Highlight) >= minimum))
}

// deriveSidebarSurfaces derives the three progressive sidebar fills from the
// light/dark sidebar base and the active theme's accent:
//   - chrome:    faint accent tint for the whole sidebar
//   - group:     slightly stronger tint for the active workspace group (`open`)
//   - highlight: strongest tint for the selected session/row
func deriveSidebarSurfaces(bg, accent color.Color, light bool, surfaceMode SurfaceMode, profile colorprofile.Profile) (chrome, group, highlight color.Color) {
	gl, _, _ := OKLab(bg)
	defaultChrome := DefaultTokens.Chrome.Resolve(light, profile)
	defaultAccent := DefaultTokens.Blue.Resolve(light, profile)
	if accent == nil {
		accent = defaultAccent
	}

	if surfaceMode == SurfaceSolid {
		chrome = bg
		if light {
			return chrome, Blend(chrome, accent, 0.06), Blend(chrome, accent, 0.13)
		}
		return chrome, Blend(chrome, accent, 0.08), Blend(chrome, accent, 0.16)
	}

	// Aurora (default accent) uses its curated pale-sage (#EDF4EF) and
	// ink-navy (#10232E) sidebar bases, tinting Group and Highlight toward jade.
	if sameColor(accent, defaultAccent) {
		chrome = defaultChrome
		if !light && chrome != nil {
			lc, ca, cb := OKLab(chrome)
			if lc-gl < 0.03 {
				end := contrastEndpoint(bg)
				if lifted := FromLab(gl+0.045, ca, cb); ContrastRatio(end, lifted) >= MinTextContrast {
					chrome = lifted
				}
			}
		}
		return chrome, Blend(chrome, accent, 0.06), Blend(chrome, accent, 0.13)
	}

	// All other built-in and custom themes derive all three fills in OKLab
	// from the neutral light/dark sidebar base toward the theme's accent hue.
	_, aa, ab := OKLab(accent)
	c := math.Hypot(aa, ab)
	var ua, ub float64
	if c > 1e-4 {
		ua, ub = aa/c, ab/c
	}
	if light {
		const baseL = 0.960
		chrome = FromLab(baseL, ua*0.011, ub*0.011)
		group = FromLab(baseL-0.024, ua*0.021, ub*0.021)
		highlight = FromLab(baseL-0.052, ua*0.032, ub*0.032)
		return chrome, group, highlight
	}
	baseL := max(0.220, gl+0.040)
	chrome = FromLab(baseL, ua*0.014, ub*0.014)
	group = FromLab(baseL+0.034, ua*0.024, ub*0.024)
	highlight = FromLab(baseL+0.068, ua*0.036, ub*0.036)
	return chrome, group, highlight
}

// deriveLightSidebarSurfaces computes the light-mode sidebar surfaces scoped
// strictly to the left rail: subtle Sidebar and SidebarGroup fills plus a solid
// accent SidebarSelected fill with a high-contrast foreground.
func deriveLightSidebarSurfaces(bg, accent color.Color, surfaceMode SurfaceMode, profile colorprofile.Profile) (sidebar, group, selected, selectedFg color.Color) {
	defaultAccent := DefaultTokens.Blue.Resolve(true, profile)
	if accent == nil {
		accent = defaultAccent
	}
	selected = accent

	_, aa, ab := OKLab(accent)
	c := math.Hypot(aa, ab)
	var ua, ub float64
	if c > 1e-4 {
		ua, ub = aa/c, ab/c
	}

	isAurora := sameColor(accent, defaultAccent)
	switch {
	case surfaceMode == SurfaceSolid:
		sidebar = bg
		group = Blend(bg, accent, 0.08)
	case isAurora:
		sidebar = RGB(0xe3ece8)
		group = RGB(0xccded6)
	default:
		sidebar = FromLab(0.935, ua*0.012, ub*0.012)
		group = FromLab(0.885, ua*0.022, ub*0.022)
	}

	if isAurora {
		selectedFg = RGB(0xf5fffa)
		return sidebar, group, selected, selectedFg
	}
	if ContrastRatio(color.White, selected) >= ContrastRatio(color.Black, selected) {
		cand := FromLab(0.992, ua*0.010, ub*0.010)
		if ContrastRatio(cand, selected) >= MinTextContrast {
			selectedFg = cand
		} else {
			selectedFg = color.White
		}
	} else {
		cand := FromLab(0.16, ua*0.010, ub*0.010)
		if ContrastRatio(cand, selected) >= MinTextContrast {
			selectedFg = cand
		} else {
			selectedFg = color.Black
		}
	}
	return sidebar, group, selected, selectedFg
}

// resolveSidebarRoles derives sidebar-scoped role inks without mutating the
// global Roles used by the header, transcript, and overlays.
func (p *Palette) resolveSidebarRoles(active NamedTheme, profile colorprofile.Profile) {
	p.SidebarRoles = p.Roles
	p.SidebarSelectedRoles = p.Roles
	if !p.SidebarSolidSelected || profile != colorprofile.TrueColor || p.SidebarSelected == nil || p.SidebarSelectedFg == nil {
		return
	}

	// Ensure non-selected sidebar inks meet contrast on both Sidebar and SidebarGroup.
	end := contrastEndpoint(p.Sidebar)
	for i := range RoleCount {
		r := Role(i)
		cur := p.SidebarRoles[r]
		if cur.RGB == nil {
			continue
		}
		minimum := MinTextContrast
		if r == RoleFaint {
			minimum = MinFaintContrast
		}
		if ContrastRatio(cur.RGB, p.Sidebar) >= minimum && ContrastRatio(cur.RGB, p.SidebarGroup) >= minimum {
			continue
		}
		adj := adjustContrastOnAll(cur.RGB, end, minimum, p.Sidebar, p.SidebarGroup)
		p.SidebarRoles[r] = makeResolvedRole(r, adj, cur.Custom)
	}

	// Build readable inks for the solid-accent selected sidebar row.
	selBg := p.SidebarSelected
	selFg := p.SidebarSelectedFg
	selMuted := Blend(selFg, selBg, 0.14)
	if ContrastRatio(selMuted, selBg) < MinTextContrast {
		selMuted = selFg
	}
	selFaint := Blend(selFg, selBg, 0.30)
	if ContrastRatio(selFaint, selBg) < MinFaintContrast {
		selFaint = selFg
	}
	lightOnDark := contrastEndpoint(selBg) == color.White

	for i := range RoleCount {
		r := Role(i)
		switch r {
		case RoleStrong, RoleNormal, RoleSecondary, RoleCursor, RoleLink, RoleAccent:
			p.SidebarSelectedRoles[r] = makeResolvedRole(r, selFg, p.Roles[r].Custom)
		case RoleQuiet:
			p.SidebarSelectedRoles[r] = makeResolvedRole(r, selMuted, p.Roles[r].Custom)
		case RoleFaint:
			p.SidebarSelectedRoles[r] = makeResolvedRole(r, selFaint, p.Roles[r].Custom)
		case RoleRunning, RoleWarning, RoleSuccess, RoleSubagent, RoleError:
			seed := p.Roles[r].RGB
			if lightOnDark {
				if active.Light != (Colors{}) && active.Colors[r] != nil {
					seed = active.Colors[r]
				} else if p.Requested[r] == nil {
					if tok, ok := RoleToken(r); ok && tok.DarkTrue != nil {
						seed = tok.DarkTrue
					}
				}
			}
			if seed == nil {
				seed = selFg
			}
			adj := adjustContrastOnAll(seed, selFg, MinTextContrast, selBg)
			p.SidebarSelectedRoles[r] = makeResolvedRole(r, adj, p.Roles[r].Custom)
		}
	}
	p.SidebarSelectedRoles[RoleSyntaxKeyword] = withSyntaxReset(p.SidebarSelectedRoles[RoleSubagent])
	p.SidebarSelectedRoles[RoleSyntaxLiteral] = withSyntaxReset(p.SidebarSelectedRoles[RoleSuccess])
	p.SidebarSelectedRoles[RoleSyntaxComment] = withSyntaxReset(p.SidebarSelectedRoles[RoleQuiet])
	live := RoleDefs[RoleLive].Terminal
	acc := p.SidebarSelectedRoles[RoleAccent]
	acc.Ink = RoleInk{acc.Ink.Start + live.Start, live.End + acc.Ink.End}
	p.SidebarSelectedRoles[RoleLive] = acc
}

func makeResolvedRole(r Role, col color.Color, custom bool) ResolvedRole {
	def := RoleDefs[r]
	ink := RoleInk{Start: ansi.NewStyle().ForegroundColor(col).String(), End: ResetForeground}
	if def.Terminal.End == ResetSyntax {
		ink.End = ResetSyntax
	}
	if r == RoleStrong {
		ink.Start += def.Terminal.Start
		ink.End = def.Terminal.End + ink.End
	}
	return ResolvedRole{RGB: col, Ink: ink, Custom: custom}
}

func adjustContrastOnAll(fg, end color.Color, minimum float64, bgs ...color.Color) color.Color {
	ok := func(c color.Color) bool {
		for _, bg := range bgs {
			if bg != nil && ContrastRatio(c, bg) < minimum {
				return false
			}
		}
		return true
	}
	if ok(fg) {
		return fg
	}
	lo, hi := 0.0, 1.0
	best := end
	for range 12 {
		mid := (lo + hi) / 2
		if c := Blend(fg, end, mid); ok(c) {
			best, hi = c, mid
		} else {
			lo = mid
		}
	}
	return best
}

func (p *Palette) adjustContrast(fg color.Color, profile colorprofile.Profile, minimum float64) color.Color {
	end := contrastEndpoint(p.Background)
	if profile == colorprofile.ANSI256 {
		if end == color.White {
			return lipgloss.Color("231")
		}
		return lipgloss.Color("16")
	}
	lo, hi := 0.0, 1.0
	var best color.Color = end
	for range 12 {
		mid := (lo + hi) / 2
		if c := Blend(fg, end, mid); p.readable(c, minimum) {
			best, hi = c, mid
		} else {
			lo = mid
		}
	}
	return best
}

func contrastEndpoint(bg color.Color) color.Color {
	if ContrastRatio(color.White, bg) > ContrastRatio(color.Black, bg) {
		return color.White
	}
	return color.Black
}

func linearColor(x uint32) float64 {
	f := float64(x) / 65535
	if f <= 0.04045 {
		return f / 12.92
	}
	return math.Pow((f+0.055)/1.055, 2.4)
}

func ContrastRatio(a, b color.Color) float64 {
	luminance := func(c color.Color) float64 {
		r, g, b, _ := c.RGBA()
		return .2126*linearColor(r) + .7152*linearColor(g) + .0722*linearColor(b)
	}
	first, second := luminance(a), luminance(b)
	return (max(first, second) + .05) / (min(first, second) + .05)
}

func OKLab(c color.Color) (float64, float64, float64) {
	rr, gg, bb, _ := c.RGBA()
	r, g, b := linearColor(rr), linearColor(gg), linearColor(bb)
	l := math.Cbrt(0.4122214708*r + 0.5363325363*g + 0.0514459929*b)
	m := math.Cbrt(0.2119034982*r + 0.6806995451*g + 0.1073969566*b)
	s := math.Cbrt(0.0883024619*r + 0.2817188376*g + 0.6299787005*b)
	return 0.2104542553*l + 0.793617785*m - 0.0040720468*s,
		1.9779984951*l - 2.428592205*m + 0.4505937099*s,
		0.0259040371*l + 0.7827717662*m - 0.808675766*s
}

func FromLab(L, a, b float64) color.Color {
	l, m, s := L+0.3963377774*a+0.2158037573*b, L-0.1055613458*a-0.0638541728*b, L-0.0894841775*a-1.291485548*b
	l, m, s = l*l*l, m*m*m, s*s*s
	u8 := func(v float64) uint8 {
		if v <= 0.0031308 {
			v *= 12.92
		} else {
			v = 1.055*math.Pow(v, 1/2.4) - 0.055
		}
		return uint8(math.Round(max(0, min(1, v)) * 255))
	}
	return color.NRGBA{
		R: u8(4.0767416621*l - 3.3077115913*m + 0.2309699292*s),
		G: u8(-1.2684380046*l + 2.6097574011*m - 0.3413193965*s),
		B: u8(-0.0041960863*l - 0.7034186147*m + 1.707614701*s),
		A: 255,
	}
}

func Blend(first, second color.Color, amount float64) color.Color {
	if first == nil || second == nil {
		return nil
	}
	l, a, b := OKLab(first)
	p, q, r := OKLab(second)
	return FromLab(l+(p-l)*amount, a+(q-a)*amount, b+(r-b)*amount)
}
