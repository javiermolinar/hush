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

// SemanticTokens holds the canonical Hush TUI v2 palette tokens:
// exactly two background surfaces (Chrome + Ground) plus one blue-leaning
// Highlight surface, cool-tinted text roles, and semantic accents.
type SemanticTokens struct {
	// Surfaces (exactly 2 surfaces + 1 highlight)
	Ground      AdaptiveToken // main column: transcript, status line, composer
	Chrome      AdaptiveToken // unified frame: header band, rail, key-hint bar, quiet pill, code
	Highlight   AdaptiveToken // distinct blue-leaning surface: `open` group & selected rows
	RailDivider AdaptiveToken // hairline where Chrome meets Ground

	// Text hierarchy & decoration
	Primary   AdaptiveToken
	Heading   AdaptiveToken
	Secondary AdaptiveToken
	Dim       AdaptiveToken
	Faint     AdaptiveToken // decoration only (>= 3:1), never text

	// Semantic accents
	Blue   AdaptiveToken // cursor, focus, user prompt bar, selected bar
	Orange AdaptiveToken // running
	Amber  AdaptiveToken // input-needed / warning
	Green  AdaptiveToken // finished / diff add
	Violet AdaptiveToken // subagents
	Red    AdaptiveToken // errors only / diff del
}

// DefaultTokens is the single source of truth for Hush's semantic colour tokens.
var DefaultTokens = SemanticTokens{
	// Surfaces: Chrome + Ground + Highlight
	Ground: AdaptiveToken{
		DarkTrue: RGB(0x0e1116), LightTrue: RGB(0xf8f9fb),
		Dark256: lipgloss.Color("233"), Light256: lipgloss.Color("255"),
		DarkANSI: lipgloss.Black, LightANSI: lipgloss.White,
	},
	Chrome: AdaptiveToken{
		DarkTrue: RGB(0x151a22), LightTrue: RGB(0xf6f7f9),
		Dark256: lipgloss.Color("232"), Light256: lipgloss.Color("254"),
		DarkANSI: lipgloss.Black, LightANSI: lipgloss.White,
	},
	Highlight: AdaptiveToken{
		DarkTrue: RGB(0x1e2840), LightTrue: RGB(0xd0def7),
		Dark256: lipgloss.Color("236"), Light256: lipgloss.Color("153"),
		DarkANSI: lipgloss.BrightBlack, LightANSI: lipgloss.BrightBlue,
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

	// Semantic accents
	Blue: AdaptiveToken{
		DarkTrue: RGB(0x6ba4f8), LightTrue: RGB(0x2056cd),
		Dark256: lipgloss.Color("75"), Light256: lipgloss.Color("26"),
		DarkANSI: lipgloss.BrightBlue, LightANSI: lipgloss.Blue,
	},
	Orange: AdaptiveToken{
		DarkTrue: RGB(0xf59e42), LightTrue: RGB(0x8b5107),
		Dark256: lipgloss.Color("215"), Light256: lipgloss.Color("94"),
		DarkANSI: lipgloss.Yellow, LightANSI: lipgloss.Yellow,
	},
	Amber: AdaptiveToken{
		DarkTrue: RGB(0xf2c14e), LightTrue: RGB(0x875206),
		Dark256: lipgloss.Color("221"), Light256: lipgloss.Color("94"),
		DarkANSI: lipgloss.BrightYellow, LightANSI: lipgloss.Yellow,
	},
	Green: AdaptiveToken{
		DarkTrue: RGB(0x5bd48a), LightTrue: RGB(0x286b32),
		Dark256: lipgloss.Color("78"), Light256: lipgloss.Color("28"),
		DarkANSI: lipgloss.BrightGreen, LightANSI: lipgloss.Green,
	},
	Violet: AdaptiveToken{
		DarkTrue: RGB(0xb794f6), LightTrue: RGB(0x7236db),
		Dark256: lipgloss.Color("141"), Light256: lipgloss.Color("92"),
		DarkANSI: lipgloss.BrightMagenta, LightANSI: lipgloss.Magenta,
	},
	Red: AdaptiveToken{
		DarkTrue: RGB(0xf87171), LightTrue: RGB(0xb42318),
		Dark256: lipgloss.Color("210"), Light256: lipgloss.Color("124"),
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
	case RoleControl:
		return DefaultTokens.Secondary, true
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
