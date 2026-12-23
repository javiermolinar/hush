package theme

import (
	"image/color"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
)

// AdaptiveToken defines one semantic colour across light/dark grounds and
// TrueColor, 256-colour, and basic 16-colour ANSI terminal profiles.
// Resolution uses Lip Gloss v2's idiomatic LightDark + Complete helpers driven
// explicitly by Bubble Tea's background and color-profile messages.
type AdaptiveToken struct {
	DarkTrue  color.Color
	LightTrue color.Color
	Dark256   color.Color
	Light256  color.Color
	DarkANSI  color.Color
	LightANSI color.Color
}

// Resolve returns the concrete color.Color for the given background polarity
// and terminal color profile. Returns nil for Ascii / no-color profiles.
func (t AdaptiveToken) Resolve(light bool, profile colorprofile.Profile) color.Color {
	if profile == colorprofile.Ascii || profile == colorprofile.NoTTY {
		return nil
	}
	ld := lipgloss.LightDark(!light)
	complete := lipgloss.Complete(profile)
	return complete(
		ld(t.LightANSI, t.DarkANSI),
		ld(t.Light256, t.Dark256),
		ld(t.LightTrue, t.DarkTrue),
	)
}

// SemanticTokens holds the canonical Hush TUI v2 palette tokens (Aurora):
// transparent Ground, a 3-step accent-tinted sidebar ramp (Chrome, Group,
// Highlight), cool-tinted text roles, and 6 semantic accents.
type SemanticTokens struct {
	// Surfaces (transparent Ground + 3-step opaque sidebar ramp)
	Ground      AdaptiveToken // main column: transcript, status line, composer (inherits terminal bg)
	Chrome      AdaptiveToken // sidebar base & unified frame: header band, rail, quiet pill, code
	Group       AdaptiveToken // active workspace group (`open`) tint
	Highlight   AdaptiveToken // selected session / row tint (strongest)
	RailDivider AdaptiveToken // hairline where Chrome meets Ground

	// Text hierarchy & decoration
	Primary   AdaptiveToken
	Heading   AdaptiveToken
	Secondary AdaptiveToken
	Dim       AdaptiveToken
	Faint     AdaptiveToken // decoration only (>= 3:1), never text

	// Semantic accents (Aurora defaults)
	Blue   AdaptiveToken // accent (jade): HUSH badge, wave crest, selection, input focus
	Orange AdaptiveToken // running (campfire amber): live commands & running indicators
	Amber  AdaptiveToken // warn: warnings & actions needing attention
	Green  AdaptiveToken // ok: success & completion checks
	Violet AdaptiveToken // subagent (mountain blue): subagent names & activity markers
	Red    AdaptiveToken // err: errors & failed commands
}

// DefaultTokens is the single source of truth for Hush's default Aurora palette.
var DefaultTokens = SemanticTokens{
	// Surfaces: Ground + Aurora sidebar base (pale sage / ink navy) + Group + Highlight
	Ground: AdaptiveToken{
		DarkTrue: RGB(0x0e1116), LightTrue: RGB(0xf8f9fb),
		Dark256: lipgloss.Color("233"), Light256: lipgloss.Color("255"),
		DarkANSI: lipgloss.Black, LightANSI: lipgloss.White,
	},
	Chrome: AdaptiveToken{
		DarkTrue: RGB(0x10232e), LightTrue: RGB(0xedf4ef),
		Dark256: lipgloss.Color("23"), Light256: lipgloss.Color("254"),
		DarkANSI: lipgloss.Black, LightANSI: lipgloss.White,
	},
	Group: AdaptiveToken{
		DarkTrue: RGB(0x162d36), LightTrue: RGB(0xe0ebe6),
		Dark256: lipgloss.Color("23"), Light256: lipgloss.Color("253"),
		DarkANSI: lipgloss.BrightBlack, LightANSI: lipgloss.White,
	},
	Highlight: AdaptiveToken{
		DarkTrue: RGB(0x1d393f), LightTrue: RGB(0xd1e0db),
		Dark256: lipgloss.Color("24"), Light256: lipgloss.Color("152"),
		DarkANSI: lipgloss.BrightBlack, LightANSI: lipgloss.BrightCyan,
	},
	RailDivider: AdaptiveToken{
		DarkTrue: RGB(0x3a4254), LightTrue: RGB(0xc5ccd8),
		Dark256: lipgloss.Color("238"), Light256: lipgloss.Color("251"),
		DarkANSI: lipgloss.BrightBlack, LightANSI: lipgloss.BrightBlack,
	},

	// Text hierarchy (cool-tinted to ground hue; no neutral greys)
	Primary: AdaptiveToken{
		DarkTrue: RGB(0xe7edf2), LightTrue: RGB(0x1b2230),
		Dark256: lipgloss.Color("254"), Light256: lipgloss.Color("235"),
		DarkANSI: lipgloss.BrightWhite, LightANSI: lipgloss.Black,
	},
	Heading: AdaptiveToken{
		DarkTrue: RGB(0xe7edf2), LightTrue: RGB(0x0f1626),
		Dark256: lipgloss.Color("255"), Light256: lipgloss.Color("233"),
		DarkANSI: lipgloss.BrightWhite, LightANSI: lipgloss.Black,
	},
	Secondary: AdaptiveToken{
		DarkTrue: RGB(0xaab3c5), LightTrue: RGB(0x3f4a60),
		Dark256: lipgloss.Color("146"), Light256: lipgloss.Color("239"),
		DarkANSI: lipgloss.White, LightANSI: lipgloss.BrightBlack,
	},
	Dim: AdaptiveToken{
		DarkTrue: RGB(0x8b93a8), LightTrue: RGB(0x555f73),
		Dark256: lipgloss.Color("103"), Light256: lipgloss.Color("60"),
		DarkANSI: lipgloss.White, LightANSI: lipgloss.BrightBlack,
	},
	Faint: AdaptiveToken{
		DarkTrue: RGB(0x5d667a), LightTrue: RGB(0x7e889b),
		Dark256: lipgloss.Color("60"), Light256: lipgloss.Color("103"),
		DarkANSI: lipgloss.BrightBlack, LightANSI: lipgloss.BrightBlack,
	},

	// Semantic accents (Aurora)
	Blue: AdaptiveToken{
		DarkTrue: RGB(0x88e7bd), LightTrue: RGB(0x08655c),
		Dark256: lipgloss.Color("115"), Light256: lipgloss.Color("23"),
		DarkANSI: lipgloss.BrightCyan, LightANSI: lipgloss.Cyan,
	},
	Orange: AdaptiveToken{
		DarkTrue: RGB(0xedb369), LightTrue: RGB(0x85510c),
		Dark256: lipgloss.Color("215"), Light256: lipgloss.Color("94"),
		DarkANSI: lipgloss.Yellow, LightANSI: lipgloss.Yellow,
	},
	Amber: AdaptiveToken{
		DarkTrue: RGB(0xff9566), LightTrue: RGB(0x9c451b),
		Dark256: lipgloss.Color("209"), Light256: lipgloss.Color("130"),
		DarkANSI: lipgloss.BrightYellow, LightANSI: lipgloss.Yellow,
	},
	Green: AdaptiveToken{
		DarkTrue: RGB(0xa6d78b), LightTrue: RGB(0x416c32),
		Dark256: lipgloss.Color("150"), Light256: lipgloss.Color("65"),
		DarkANSI: lipgloss.BrightGreen, LightANSI: lipgloss.Green,
	},
	Violet: AdaptiveToken{
		DarkTrue: RGB(0xa5c7f5), LightTrue: RGB(0x405f88),
		Dark256: lipgloss.Color("153"), Light256: lipgloss.Color("60"),
		DarkANSI: lipgloss.BrightBlue, LightANSI: lipgloss.Blue,
	},
	Red: AdaptiveToken{
		DarkTrue: RGB(0xff8d9f), LightTrue: RGB(0xac304b),
		Dark256: lipgloss.Color("211"), Light256: lipgloss.Color("125"),
		DarkANSI: lipgloss.BrightRed, LightANSI: lipgloss.Red,
	},
}

// RoleToken returns the canonical AdaptiveToken for a semantic Role.
func RoleToken(role Role) (AdaptiveToken, bool) {
	switch role {
	case RoleNormal:
		return DefaultTokens.Primary, true
	case RoleStrong:
		return DefaultTokens.Heading, true
	case RoleSecondary:
		return DefaultTokens.Secondary, true
	case RoleQuiet:
		return DefaultTokens.Dim, true
	case RoleFaint:
		return DefaultTokens.Faint, true
	case RoleAccent, RoleCursor, RoleLink, RoleLive:
		return DefaultTokens.Blue, true
	case RoleRunning:
		return DefaultTokens.Orange, true
	case RoleWarning:
		return DefaultTokens.Amber, true
	case RoleSuccess:
		return DefaultTokens.Green, true
	case RoleSubagent:
		return DefaultTokens.Violet, true
	case RoleError:
		return DefaultTokens.Red, true
	case RoleSyntaxKeyword:
		return DefaultTokens.Violet, true
	case RoleSyntaxLiteral:
		return DefaultTokens.Green, true
	case RoleSyntaxComment:
		return DefaultTokens.Dim, true
	default:
		return AdaptiveToken{}, false
	}
}
