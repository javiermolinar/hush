package theme

import (
	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/textarea"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// PaintChrome paints a row on the unified Chrome surface (header band, rail,
// key-hint bar, modals, subagent card). Returns row unchanged when fills are off.
func (p *Palette) PaintChrome(row string) string {
	if p == nil || p.ChromeInk == "" {
		return row
	}
	return Surface(row, p.ChromeInk)
}

// PaintGroup paints a row on the active workspace group (`open`) surface
// (a slightly stronger accent tint than Chrome). Falls back to PaintChrome when fills are off.
func (p *Palette) PaintGroup(row string) string {
	if p == nil || p.GroupInk == "" {
		return p.PaintChrome(row)
	}
	return Surface(row, p.GroupInk)
}

// PaintHighlight paints a row on the selected-row Highlight surface (the
// strongest accent tint). Falls back to PaintChrome when fills are off.
func (p *Palette) PaintHighlight(row string) string {
	if p == nil || p.HighlightInk == "" {
		return p.PaintChrome(row)
	}
	return Surface(row, p.HighlightInk)
}

// PaintSelectedRow paints a single-line row on the Highlight surface when
// focused (or reverse video when fills are disabled).
func (p *Palette) PaintSelectedRow(row string, focused bool) string {
	if p == nil || !focused {
		return row
	}
	if p.HighlightInk != "" {
		return Surface(row, p.HighlightInk)
	}
	return ReverseSelection.Paint(row)
}

// PaintSidebar paints a left-rail row on the sidebar base surface.
// Returns row unchanged when fills are off.
func (p *Palette) PaintSidebar(row string) string {
	if p == nil || p.SidebarInk == "" {
		return row
	}
	return Surface(row, p.SidebarInk)
}

// PaintSidebarGroup paints a row in the active workspace group (`open`) on the
// sidebar group surface. Falls back to PaintSidebar when fills are off.
func (p *Palette) PaintSidebarGroup(row string) string {
	if p == nil || p.SidebarGroupInk == "" {
		return p.PaintSidebar(row)
	}
	return Surface(row, p.SidebarGroupInk)
}

// InkSidebar paints text in a semantic role adapted for the sidebar surface
// (normal sidebar/group background when selected is false, or the solid accent
// selection surface in light mode when selected is true).
func (p *Palette) InkSidebar(role Role, selected bool, s string) string {
	if p == nil {
		return s
	}
	if selected {
		return p.SidebarSelectedRoles[role].Ink.Paint(s)
	}
	return p.SidebarRoles[role].Ink.Paint(s)
}

// PaintSidebarSelectedBarRow paints a selected sidebar row with a 1-col left
// bar ("▎") on column 0 and the SidebarSelected fill when fills are enabled.
// When fills are disabled, it keeps the accent bar without reverse video.
func (p *Palette) PaintSidebarSelectedBarRow(row string, focused bool) string {
	if p == nil || !focused {
		return row
	}
	bar := p.InkSidebar(RoleAccent, true, "▎")
	rest := ansi.Cut(row, 1, ansi.StringWidth(row))
	out := bar + rest
	if p.SidebarSelectedInk != "" {
		return Surface(out, p.SidebarSelectedInk)
	}
	return out
}

// PaintSelectedBarRow paints a focused cursor row with a 1-col accent left bar
// ("▎") on column 0, adding the Highlight surface when fills are enabled. When
// highlight fills are disabled, it keeps the accent bar without reverse video.
func (p *Palette) PaintSelectedBarRow(row string, focused bool) string {
	if p == nil || !focused {
		return row
	}
	bar := p.Ink(RoleAccent, "▎")
	rest := ansi.Cut(row, 1, ansi.StringWidth(row))
	out := bar + rest
	if p.HighlightInk != "" {
		return Surface(out, p.HighlightInk)
	}
	return out
}

// HelpStyles returns Bubbles help.Styles derived from the active Palette.
// All keys use one uniform Primary/Secondary foreground weight, while
// descriptions, separators, and ellipsis render in the dimmer Dim (RoleQuiet)
// role — never SGR Faint.
func (p *Palette) HelpStyles() help.Styles {
	if p == nil || p.NoColor {
		return help.Styles{}
	}
	keyStyle := lipgloss.NewStyle()
	if keyFg := p.Swatch(RoleNormal); keyFg != nil {
		keyStyle = keyStyle.Foreground(keyFg)
	} else if keyFg := p.Swatch(RoleSecondary); keyFg != nil {
		keyStyle = keyStyle.Foreground(keyFg)
	} else {
		// Without OSC 11 inherit the terminal foreground and use weight instead.
		keyStyle = keyStyle.Bold(true)
	}
	descStyle := lipgloss.NewStyle()
	if descFg := p.Swatch(RoleQuiet); descFg != nil {
		descStyle = descStyle.Foreground(descFg)
	}
	return help.Styles{
		ShortKey:       keyStyle,
		ShortDesc:      descStyle,
		ShortSeparator: descStyle,
		Ellipsis:       descStyle,
		FullKey:        keyStyle,
		FullDesc:       descStyle,
		FullSeparator:  descStyle,
	}
}

// TextareaStyles returns minimal Bubbles textarea styles that inherit terminal fg/bg.
func (p *Palette) TextareaStyles() textarea.Styles {
	st := textarea.Styles{}
	if p != nil && !p.NoColor {
		if fg := p.Swatch(RoleQuiet); fg != nil {
			st.Focused.Placeholder = lipgloss.NewStyle().Foreground(fg)
			st.Blurred.Placeholder = lipgloss.NewStyle().Foreground(fg)
		}
	}
	return st
}
