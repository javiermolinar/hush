package theme

// Presets defines Hush's built-in dark/light 6-accent theme catalog.
// It never sets the default text or terminal background; each preset defines
// the 6 semantic accents (Accent, Running, Warning, Success, Subagent, Error)
// for dark terminals (Colors) and light terminals (Light). Derived UI and
// syntax roles (Link, Cursor, Live, SyntaxKeyword, SyntaxLiteral,
// SyntaxComment) resolve automatically from these 6 accents and text tiers.
var Presets = [...]NamedTheme{
	// Aurora is Hush's main built-in theme: jade focus, campfire amber
	// activity, and mountain blue subagents.
	{Name: "aurora", Colors: Colors{
		RoleAccent:   RGB(0x88e7bd),
		RoleRunning:  RGB(0xedb369),
		RoleWarning:  RGB(0xff9566),
		RoleSuccess:  RGB(0xa6d78b),
		RoleSubagent: RGB(0xa5c7f5),
		RoleError:    RGB(0xff8d9f),
	}, Light: Colors{
		RoleAccent:   RGB(0x08655c),
		RoleRunning:  RGB(0x85510c),
		RoleWarning:  RGB(0x9c451b),
		RoleSuccess:  RGB(0x416c32),
		RoleSubagent: RGB(0x405f88),
		RoleError:    RGB(0xac304b),
	}},
	{Name: "panther", Colors: Colors{
		RoleAccent:   RGB(0xb3a0ff),
		RoleRunning:  RGB(0x8ee2ee),
		RoleWarning:  RGB(0xffcf82),
		RoleSuccess:  RGB(0x8ee8b1),
		RoleSubagent: RGB(0xf8a0df),
		RoleError:    RGB(0xff8093),
	}, Light: Colors{
		RoleAccent:   RGB(0x705bb3),
		RoleRunning:  RGB(0x14747f),
		RoleWarning:  RGB(0x8d6100),
		RoleSuccess:  RGB(0x147949),
		RoleSubagent: RGB(0x9d4d89),
		RoleError:    RGB(0xb3364b),
	}},
	// Gruvbox's bright colors on dark0, and its faded colors on light0.
	{Name: "gruvbox", Colors: Colors{
		RoleAccent:   RGB(0xfabd2f),
		RoleRunning:  RGB(0x83a598),
		RoleWarning:  RGB(0xfe8019),
		RoleSuccess:  RGB(0xb8bb26),
		RoleSubagent: RGB(0xd3869b),
		RoleError:    RGB(0xff565e),
	}, Light: Colors{
		RoleAccent:   RGB(0x995c00),
		RoleRunning:  RGB(0x076678),
		RoleWarning:  RGB(0xba3f00),
		RoleSuccess:  RGB(0x726d00),
		RoleSubagent: RGB(0x8f3f71),
		RoleError:    RGB(0x9d0006),
	}},
	// Both Rosé Pine presets use Dawn on a light terminal, like upstream's
	// automatic variant.
	{Name: "rose-pine", Colors: Colors{
		RoleAccent:   RGB(0xebbcba),
		RoleRunning:  RGB(0x65a7c3),
		RoleWarning:  RGB(0xf6c177),
		RoleSuccess:  RGB(0x9ccfd8),
		RoleSubagent: RGB(0xc4a7e7),
		RoleError:    RGB(0xeb6f92),
	}, Light: RosePineDawn},
	{Name: "rose-pine-moon", Colors: Colors{
		RoleAccent:   RGB(0xc4a7e7),
		RoleRunning:  RGB(0x58a8ca),
		RoleWarning:  RGB(0xf6c177),
		RoleSuccess:  RGB(0x9ccfd8),
		RoleSubagent: RGB(0xea9a97),
		RoleError:    RGB(0xeb6f92),
	}, Light: RosePineDawn},
	{Name: "keanu", Colors: Colors{
		RoleAccent:   RGB(0x63f57a),
		RoleRunning:  RGB(0x63ebe0),
		RoleWarning:  RGB(0xead879),
		RoleSuccess:  RGB(0xb4f477),
		RoleSubagent: RGB(0x89ebad),
		RoleError:    RGB(0xff9392),
	}, Light: Colors{
		RoleAccent:   RGB(0x007b00),
		RoleRunning:  RGB(0x00776f),
		RoleWarning:  RGB(0x7b6900),
		RoleSuccess:  RGB(0x4c6600),
		RoleSubagent: RGB(0x2e5f8a),
		RoleError:    RGB(0xad4a4c),
	}},
	{Name: "kitt", Colors: Colors{
		RoleAccent:   RGB(0xff5b5a),
		RoleRunning:  RGB(0xffa33c),
		RoleWarning:  RGB(0xffca77),
		RoleSuccess:  RGB(0xbed88a),
		RoleSubagent: RGB(0xdf9be0),
		RoleError:    RGB(0xff918e),
	}, Light: Colors{
		RoleAccent:   RGB(0xcb242f),
		RoleRunning:  RGB(0x874000),
		RoleWarning:  RGB(0x906000),
		RoleSuccess:  RGB(0x5b7124),
		RoleSubagent: RGB(0x7d4285),
		RoleError:    RGB(0x9f5360),
	}},
}

// RosePineDawn is the shared light-terminal set for both Rosé Pine presets.
var RosePineDawn = Colors{
	RoleAccent:   RGB(0x76528c),
	RoleRunning:  RGB(0x286983),
	RoleWarning:  RGB(0x88580d),
	RoleSuccess:  RGB(0x276853),
	RoleSubagent: RGB(0xa1553c),
	RoleError:    RGB(0xa82848),
}

func Preset(name string) (NamedTheme, bool) {
	for _, t := range Presets {
		if t.Name == name {
			return t, true
		}
	}
	return NamedTheme{}, false
}
