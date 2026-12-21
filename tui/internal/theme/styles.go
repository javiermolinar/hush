package theme

import (
	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/textarea"
	"charm.land/lipgloss/v2"
)

// PaintSelectedRow paints a single-line row padded to width with a bright fill
// when focused or a dim fill when unfocused. When fills are disabled, it uses
// reverse video only when focused so selection remains clear without color fills.
func (p *Palette) PaintSelectedRow(row string, focused bool) string {
	if p == nil {
		return row
	}
	if focused {
		if p.SelectedInk != "" {
			return Surface(row, p.SelectedInk)
		}
		return ReverseSelection.Paint(row)
	}
	if p.DimSelectedInk != "" {
		return Surface(row, p.DimSelectedInk)
	}
	return row
}

// PaintRailSurface paints a full-width rail group row on the rail-surface
// tint (one step lighter on dark themes, subtle tinted equivalent on light).
func (p *Palette) PaintRailSurface(row string) string {
	if p == nil || p.RailSurfaceInk == "" {
		return row
	}
	return Surface(row, p.RailSurfaceInk)
}

// HelpStyles returns Bubbles help.Styles derived from the active Palette.
// All keys use one uniform normal/control foreground weight, while descriptions,
// separators, and ellipsis render in the dimmer quiet role.
func (p *Palette) HelpStyles() help.Styles {
	if p == nil || p.NoColor {
		return help.Styles{}
	}
	keyStyle := lipgloss.NewStyle()
	if keyFg := p.Swatch(RoleControl); keyFg != nil {
		keyStyle = keyStyle.Foreground(keyFg)
	} else if keyFg := p.Swatch(RoleNormal); keyFg != nil {
		keyStyle = keyStyle.Foreground(keyFg)
	}
	descStyle := lipgloss.NewStyle().Faint(true)
	if descFg := p.Swatch(RoleQuiet); descFg != nil {
		descStyle = lipgloss.NewStyle().Foreground(descFg)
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
