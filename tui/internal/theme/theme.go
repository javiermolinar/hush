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
	RoleControl
	RoleAccent
	RoleSuccess
	RoleWarning
	RoleError
	RoleSyntaxKeyword
	RoleSyntaxLiteral
	RoleSyntaxComment
	// Phase 1 semantic v2 roles appended after RoleSyntaxComment so indices 0..13
	// remain identical to v1's colorRole enum used by tui/syntax.go.
	RoleSecondary
	RoleFaint
	RoleRunning
	RoleSubagent
	RoleCount
)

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
	RoleControl:       {Name: "control"},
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
	// Exactly two background surfaces (Chrome + Ground) plus one Highlight surface.
	Ground         color.Color
	Chrome         color.Color
	Highlight      color.Color
	RailDivider    color.Color
	ChromeInk      string
	HighlightInk   string
	RailDividerInk RoleInk
	AccentBoldInk  RoleInk
	DottedLinkInk  RoleInk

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
	var l, a, b float64
	if bg != nil {
		l, a, b = OKLab(bg)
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
	p.Chrome, p.Highlight = nil, nil
	p.ChromeInk, p.HighlightInk = "", ""
	if p.Fills {
		chrome := DefaultTokens.Chrome.Resolve(p.Light, profile)
		highlight := DefaultTokens.Highlight.Resolve(p.Light, profile)
		end := contrastEndpoint(bg)
		if surfaceMode == SurfaceSolid {
			chrome = bg
		} else if !p.Light && chrome != nil {
			// Ensure dark Chrome stays visibly elevated above the terminal ground
			// even on mid-dark terminals (e.g. #151a22 or Mocha #1e1e2e).
			if lc, _, _ := OKLab(chrome); math.Abs(lc-l) < 0.03 {
				if lifted := FromLab(l+0.045, a, b); ContrastRatio(end, lifted) >= MinTextContrast {
					chrome = lifted
				}
			}
			if highlight != nil {
				lc, _, _ := OKLab(chrome)
				if lh, _, _ := OKLab(highlight); lh-lc < 0.03 {
					if lifted := Blend(chrome, DefaultTokens.Blue.DarkTrue, 0.16); ContrastRatio(end, lifted) >= MinTextContrast {
						highlight = lifted
					}
				}
			}
		}
		// Forced dark/light palettes may be opposite to the real terminal. In
		// that case no single foreground can be read on both surfaces.
		if ContrastRatio(end, chrome) < MinTextContrast || ContrastRatio(end, highlight) < MinTextContrast {
			p.SurfaceMode, p.Fills = SurfaceTransparent, false
		} else {
			p.Chrome, p.Highlight = chrome, highlight
			p.ChromeInk = ansi.NewStyle().BackgroundColor(chrome).String()
			p.HighlightInk = ansi.NewStyle().BackgroundColor(highlight).String()
		}
	}
	p.resolveRoles(profile)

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
		p.Roles[RoleSyntaxComment] = p.Roles[RoleQuiet]
	}
	accent := p.Roles[RoleAccent]
	if p.SemanticTheme {
		p.Roles[RoleLink], p.Roles[RoleSyntaxKeyword] = accent, accent
		p.Roles[RoleSyntaxLiteral] = p.Roles[RoleSuccess]
	}
	p.Roles[RoleCursor] = accent
	live := RoleDefs[RoleLive].Terminal
	accent.Ink = RoleInk{accent.Ink.Start + live.Start, live.End + accent.Ink.End}
	p.Roles[RoleLive] = accent
}

func (p *Palette) readable(fg color.Color, minimum float64) bool {
	return ContrastRatio(fg, p.Background) >= minimum && (!p.Fills || (ContrastRatio(fg, p.Chrome) >= minimum && ContrastRatio(fg, p.Highlight) >= minimum))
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
