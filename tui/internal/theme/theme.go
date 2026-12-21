package theme

import (
	"image/color"
	"math"
	"os"
	"strings"

	"charm.land/lipgloss/v2"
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
	RoleCount
)

const (
	ResetForeground = "\x1b[39m"
	ResetBackground = "\x1b[49m"
	ResetSyntax     = "\x1b[0m"
	MinTextContrast = 4.5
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
	AnsiSlot int
}

var RoleDefs = [RoleCount]RoleDefinition{
	RoleStrong:        {Terminal: RoleInk{"\x1b[1m", "\x1b[22m"}},
	RoleNormal:        {},
	RoleQuiet:         {Name: "muted"},
	RoleLive:          {Terminal: RoleInk{"\x1b[3m", "\x1b[23m"}},
	RoleLink:          {Name: "link"},
	RoleCursor:        {},
	RoleControl:       {Name: "control"},
	RoleAccent:        {Name: "accent", Terminal: RoleInk{"\x1b[34m", ResetForeground}, AnsiSlot: 4},
	RoleSuccess:       {Name: "success", Terminal: RoleInk{"\x1b[32m", ResetForeground}, AnsiSlot: 2},
	RoleWarning:       {Name: "warning", Terminal: RoleInk{"\x1b[33m", ResetForeground}, AnsiSlot: 3},
	RoleError:         {Name: "error", Terminal: RoleInk{"\x1b[31m", ResetForeground}, AnsiSlot: 1},
	RoleSyntaxKeyword: {Name: "syntax_keyword", Terminal: RoleInk{"\x1b[35m", ResetSyntax}, AnsiSlot: 5},
	RoleSyntaxLiteral: {Name: "syntax_literal", Terminal: RoleInk{"\x1b[36m", ResetSyntax}, AnsiSlot: 6},
	RoleSyntaxComment: {Name: "syntax_comment", Terminal: RoleInk{End: ResetSyntax}},
}

type Colors [RoleCount]color.Color

type FillMode string

const (
	FillAuto FillMode = "auto"
	FillOn   FillMode = "on"
	FillOff  FillMode = "off"
)

func EffectiveFills(mode FillMode) FillMode {
	if mode == FillOn || mode == FillOff {
		return mode
	}
	if os.Getenv("TERM_PROGRAM") == "rex" {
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
	PanelInk         string
	ContrastAdjusted bool
	Background       color.Color
	Foreground       color.Color
	AnsiColors       [16]color.Color
	Overrides        Colors
	LightOverrides   Colors
	Requested        Colors
	NoColor          bool
	TrueColor        bool
	Light            bool
	Fills            bool
	Revision         uint64
	Roles            [RoleCount]ResolvedRole
	Soft             color.Color
	RailSurface      color.Color
	Key              color.Color
	Selected         color.Color
	DimSelected      color.Color
	SoftInk          string
	RailSurfaceInk   string
	SelectedInk      string
	ActiveTab        string
	DimSelectedInk   string

	v2Rev   uint64
	v2Valid bool
	v2      *V2Styles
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
	bg := p.Background
	surfaceMode := active.Surface
	if surfaceMode == "" {
		surfaceMode = SurfaceTinted
	}
	if bg == nil || !p.TrueColor || EffectiveFills(fillMode) == FillOff || p.NoColor {
		surfaceMode = SurfaceTransparent
	}
	p.SurfaceMode = surfaceMode
	p.Fills = surfaceMode != SurfaceTransparent
	p.PanelInk = ""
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

	allowRGB := p.TrueColor && !p.NoColor
	p.resolveRoles(allowRGB, p.Light)
	p.ensureContrast(allowRGB)

	if p.SurfaceMode == SurfaceSolid && bg != nil {
		p.PanelInk = ansi.NewStyle().BackgroundColor(bg).String()
	}
	p.Soft, p.RailSurface, p.Key, p.Selected, p.DimSelected = nil, nil, nil, nil, nil
	p.SoftInk, p.RailSurfaceInk, p.SelectedInk, p.ActiveTab, p.DimSelectedInk = "", "", "", "", ""
	if !p.Fills {
		return
	}
	foreground, quiet := p.Swatch(RoleNormal), p.Swatch(RoleQuiet)
	readable := func(surf color.Color) bool {
		return surf != nil &&
			(foreground == nil || ContrastRatio(surf, foreground) >= MinTextContrast) &&
			(quiet == nil || ContrastRatio(surf, quiet) >= MinTextContrast)
	}
	if c := p.roleFill(RoleCursor, .20); readable(c) {
		p.Selected = c
		p.SelectedInk = ansi.NewStyle().BackgroundColor(c).String()
	} else if c := p.roleFill(RoleCursor, .14); readable(c) {
		p.Selected = c
		p.SelectedInk = ansi.NewStyle().BackgroundColor(c).String()
	}
	if c := p.roleFill(RoleCursor, .09); readable(c) {
		p.DimSelected = c
		p.DimSelectedInk = ansi.NewStyle().BackgroundColor(c).String()
	}
	step := 0.045
	if l >= 0.6 {
		step = -0.03
	}
	soft := FromLab(l+step, a, b)
	next, _, _ := OKLab(soft)
	if math.Abs(next-l) >= 0.015 && readable(soft) {
		p.Soft = soft
		p.SoftInk = ansi.NewStyle().BackgroundColor(soft).String()
		p.RailSurface = soft
		p.RailSurfaceInk = p.SoftInk
		if active.Surface == SurfaceTinted && p.SurfaceMode == SurfaceTinted {
			p.PanelInk = p.SoftInk
		}
		if key := FromLab(l+1.8*step, a, b); readable(key) {
			p.Key = key
		}
	}
	// On very dark backgrounds (e.g. #000000) where a small OKLab step stays
	// near-black, fall back to the #151a22 rail-surface tint when readable.
	if p.RailSurface == nil && !p.Light {
		if darkSurf := RGB(0x151a22); readable(darkSurf) {
			p.RailSurface = darkSurf
			p.RailSurfaceInk = ansi.NewStyle().BackgroundColor(darkSurf).String()
		}
	} else if p.RailSurface == nil && p.Light {
		if lightSurf := FromLab(max(0.85, l-0.04), a, b); readable(lightSurf) {
			p.RailSurface = lightSurf
			p.RailSurfaceInk = ansi.NewStyle().BackgroundColor(lightSurf).String()
		}
	}
	if p.DimSelected == nil && p.Soft != nil {
		p.DimSelected = p.Soft
		p.DimSelectedInk = p.SoftInk
	}
	for _, amount := range []float64{.26, .15, .08} {
		if c := p.roleFill(RoleCursor, amount); readable(c) {
			p.ActiveTab = ansi.NewStyle().BackgroundColor(c).String()
			break
		}
	}
}

func (p *Palette) Ink(role Role, s string) string {
	return p.Roles[role].Ink.Paint(s)
}

func (p *Palette) Swatch(role Role) color.Color {
	return p.Roles[role].RGB
}

func (p *Palette) terminalRole(role Role) ResolvedRole {
	def := RoleDefs[role]
	rgb := p.Foreground
	if def.AnsiSlot != 0 {
		rgb = p.AnsiColors[def.AnsiSlot]
	}
	return ResolvedRole{Ink: def.Terminal, RGB: rgb}
}

func (p *Palette) resolveRoles(allowRGB, light bool) {
	p.Requested = p.Overrides
	if light && p.LightOverrides != (Colors{}) {
		p.Requested = p.LightOverrides
	}
	for role, def := range RoleDefs {
		value := p.terminalRole(Role(role))
		if rgb := p.Requested[role]; def.Name != "" && allowRGB && rgb != nil && p.Background != nil &&
			ContrastRatio(rgb, p.Background) >= MinTextContrast && (Role(role) != RoleQuiet || p.dimmerThanNormal(rgb)) {
			end := ResetForeground
			if def.Terminal.End == ResetSyntax {
				end = ResetSyntax
			}
			value = ResolvedRole{RGB: rgb, Custom: true,
				Ink: RoleInk{ansi.NewStyle().ForegroundColor(rgb).String(), end}}
		}
		p.Roles[role] = value
	}
	if !p.Roles[RoleQuiet].Custom {
		p.Roles[RoleQuiet] = p.quietRole(allowRGB)
	}
	if !p.Roles[RoleSyntaxComment].Custom {
		quiet := p.Roles[RoleQuiet]
		p.Roles[RoleSyntaxComment] = ResolvedRole{Ink: quiet.Ink, RGB: quiet.RGB}
	}
	p.Roles[RoleStrong] = p.strongRole(allowRGB)
	accent := p.Roles[RoleAccent]
	p.Roles[RoleCursor] = accent
	live := RoleDefs[RoleLive].Terminal
	accent.Ink = RoleInk{accent.Ink.Start + live.Start, live.End + accent.Ink.End}
	p.Roles[RoleLive] = accent
}

func (p *Palette) dimmerThanNormal(rgb color.Color) bool {
	return p.Foreground == nil || ContrastRatio(p.Foreground, p.Background) < MinTextContrast ||
		ContrastRatio(rgb, p.Background) < ContrastRatio(p.Foreground, p.Background)
}

func contrastEndpoint(bg color.Color) color.Color {
	if ContrastRatio(color.White, bg) > ContrastRatio(color.Black, bg) {
		return color.White
	}
	return color.Black
}

func (p *Palette) strongRole(allowRGB bool) ResolvedRole {
	strong := p.terminalRole(RoleStrong)
	bg, fg := p.Background, p.Foreground
	if !allowRGB || bg == nil || fg == nil {
		return strong
	}
	full := Blend(fg, contrastEndpoint(bg), .35)
	if ContrastRatio(full, bg) > ContrastRatio(fg, bg) && ContrastRatio(full, bg) >= MinTextContrast {
		strong.RGB = full
		strong.Ink = RoleInk{ansi.NewStyle().ForegroundColor(full).String() + strong.Ink.Start, strong.Ink.End + ResetForeground}
	}
	return strong
}

func (p *Palette) quietRole(allowRGB bool) ResolvedRole {
	if p.Background == nil || p.NoColor {
		return p.terminalRole(RoleQuiet)
	}
	bg := p.Background
	if !allowRGB {
		if dim := p.AnsiColors[8]; dim != nil && p.Foreground != nil &&
			ContrastRatio(dim, bg) >= MinTextContrast && p.dimmerThanNormal(dim) {
			return ResolvedRole{RGB: dim, Ink: RoleInk{"\x1b[90m", ResetForeground}}
		}
		return p.terminalRole(RoleQuiet)
	}
	fg := p.Foreground
	if fg != nil {
		fg = color.NRGBAModel.Convert(fg)
	}
	if fg == nil || ContrastRatio(fg, bg) < MinTextContrast {
		fg = contrastEndpoint(bg)
	}
	target := min(5.5, (MinTextContrast+ContrastRatio(fg, bg))/2)
	for mix := .70; mix < .99; mix = (mix + 1) / 2 {
		if dim := Blend(bg, fg, mix); ContrastRatio(dim, bg) >= target {
			fg = dim
			break
		}
	}
	return ResolvedRole{RGB: fg, Ink: RoleInk{ansi.NewStyle().ForegroundColor(fg).String(), ResetForeground}}
}

func (p *Palette) ensureContrast(allowRGB bool) {
	p.ContrastAdjusted = false
	if p.Background == nil || !allowRGB {
		return
	}
	bg := p.Background
	end := contrastEndpoint(bg)
	for role, current := range p.Roles {
		if Role(role) == RoleLive || Role(role) == RoleStrong || Role(role) == RoleCursor {
			continue
		}
		requested := p.Requested[role]
		rgb := current.RGB
		if p.SemanticTheme {
			var base Role
			switch Role(role) {
			case RoleSyntaxKeyword:
				base = RoleAccent
			case RoleSyntaxLiteral:
				base = RoleSuccess
			}
			if base != 0 && p.Roles[base].RGB != nil {
				rgb = p.Roles[base].RGB
				current = ResolvedRole{RGB: rgb, Ink: RoleInk{ansi.NewStyle().ForegroundColor(rgb).String(), ResetForeground}}
				p.Roles[role] = current
			}
		}
		if rgb == nil && p.SemanticTheme && RoleDefs[role].AnsiSlot != 0 {
			rgb = p.Foreground
			if rgb == nil {
				rgb = end
			}
			current = ResolvedRole{RGB: rgb, Ink: RoleInk{ansi.NewStyle().ForegroundColor(rgb).String(), ResetForeground}}
			p.Roles[role] = current
		}
		if requested != nil && ContrastRatio(requested, bg) < MinTextContrast {
			if p.SemanticTheme {
				rgb = requested
			}
			p.ContrastAdjusted = true
		}
		if rgb == nil || ContrastRatio(rgb, bg) >= MinTextContrast {
			continue
		}
		lo, hi := 0.0, 1.0
		for range 12 {
			mid := (lo + hi) / 2
			if ContrastRatio(Blend(rgb, end, mid), bg) >= MinTextContrast {
				hi = mid
			} else {
				lo = mid
			}
		}
		adjusted := Blend(rgb, end, hi)
		if ContrastRatio(adjusted, bg) < MinTextContrast {
			adjusted = end
		}
		ink := RoleInk{ansi.NewStyle().ForegroundColor(adjusted).String(), ResetForeground}
		if def := RoleDefs[role].Terminal; def.End == ResetSyntax {
			ink.End = ResetSyntax
		}
		p.Roles[role] = ResolvedRole{RGB: adjusted, Ink: ink, Custom: p.SemanticTheme && requested != nil}
		p.ContrastAdjusted = true
	}
	if p.SemanticTheme {
		p.Roles[RoleLink] = p.Roles[RoleAccent]
		p.Roles[RoleSyntaxComment] = p.Roles[RoleQuiet]
	}
	accent := p.Roles[RoleAccent]
	p.Roles[RoleCursor] = accent
	if p.Roles[RoleNormal].Ink.Start != "" && p.Roles[RoleStrong].RGB == nil ||
		p.Roles[RoleStrong].RGB != nil && ContrastRatio(p.Roles[RoleStrong].RGB, bg) < MinTextContrast {
		normal, attrs := p.Roles[RoleNormal], RoleDefs[RoleStrong].Terminal
		p.Roles[RoleStrong] = ResolvedRole{RGB: normal.RGB, Ink: RoleInk{normal.Ink.Start + attrs.Start, attrs.End + normal.Ink.End}}
	}
	p.Roles[RoleLive] = ResolvedRole{RGB: accent.RGB, Ink: RoleInk{accent.Ink.Start + "\x1b[3m", "\x1b[23m" + accent.Ink.End}}
}

func (p *Palette) roleFill(role Role, amount float64) color.Color {
	swatch := p.Roles[role]
	c := Blend(p.Background, swatch.RGB, amount)
	if swatch.Custom && c != nil && ContrastRatio(c, swatch.RGB) < MinTextContrast {
		return nil
	}
	return c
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
