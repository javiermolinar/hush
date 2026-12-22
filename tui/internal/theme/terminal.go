package theme

import (
	"image/color"
	"io"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
)

const (
	enableColorSchemeReports  = "\x1b[?2031h"
	disableColorSchemeReports = "\x1b[?2031l"
)

type queryBackgroundMsg struct{ retries int }

type colorSchemeFallbackMsg struct {
	generation uint64
	light      bool
}

// TerminalQueries enables dark/light notifications (DEC mode 2031) and
// requests the exact terminal background (OSC 11).
func TerminalQueries() tea.Cmd {
	return tea.Batch(
		tea.Raw(enableColorSchemeReports),
		tea.RequestBackgroundColor,
		tea.Tick(300*time.Millisecond, func(time.Time) tea.Msg { return queryBackgroundMsg{2} }),
	)
}

// DisableColorSchemeReports restores the terminal mode after Bubble Tea shuts
// down its renderer. Run must call this on every exit, including interruption.
func DisableColorSchemeReports(w io.Writer) {
	_, _ = io.WriteString(w, disableColorSchemeReports)
}

// HandleTerminalMsg updates palette state from Bubble Tea color/OSC messages.
func (p *Palette) HandleTerminalMsg(msg tea.Msg, active NamedTheme, fills FillMode) (bool, tea.Cmd) {
	switch v := msg.(type) {
	case tea.BackgroundColorMsg:
		p.colorSchemeGen++
		if sameColor(p.Background, v.Color) {
			return true, nil
		}
		p.Background = v.Color
		p.Refresh(active, fills)
		return true, nil
	case tea.ForegroundColorMsg:
		// An unsolicited foreground report does not affect semantic colours.
		p.Foreground = v.Color
		return true, nil
	case tea.ColorProfileMsg:
		if p.Profile == v.Profile {
			return true, nil
		}
		p.Profile = v.Profile
		p.TrueColor = v.Profile == colorprofile.TrueColor
		p.Refresh(active, fills)
		return true, nil
	case uv.DarkColorSchemeEvent:
		return p.queryColorScheme(false)
	case uv.LightColorSchemeEvent:
		return p.queryColorScheme(true)
	case colorSchemeFallbackMsg:
		if v.generation != p.colorSchemeGen || p.Background != nil && backgroundIsLight(p.Background) == v.light {
			return true, nil
		}
		// Mode 2031 reports polarity without RGB. Keep the UI readable if the
		// terminal does not answer the accompanying OSC 11 query.
		if v.light {
			p.Background = color.White
		} else {
			p.Background = color.Black
		}
		p.Refresh(active, fills)
		return true, nil
	case queryBackgroundMsg:
		if p.Background == nil && v.retries > 0 {
			return true, tea.Batch(
				tea.RequestBackgroundColor,
				tea.Tick(700*time.Millisecond, func(time.Time) tea.Msg { return queryBackgroundMsg{v.retries - 1} }),
			)
		}
		return true, nil
	default:
		return false, nil
	}
}

func (p *Palette) queryColorScheme(light bool) (bool, tea.Cmd) {
	p.colorSchemeGen++
	generation := p.colorSchemeGen
	return true, tea.Batch(
		tea.RequestBackgroundColor,
		tea.Tick(250*time.Millisecond, func(time.Time) tea.Msg {
			return colorSchemeFallbackMsg{generation: generation, light: light}
		}),
	)
}

func backgroundIsLight(c color.Color) bool {
	l, _, _ := OKLab(c)
	return l >= 0.6
}

func sameColor(a, b color.Color) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	ar, ag, ab, aa := a.RGBA()
	br, bg, bb, ba := b.RGBA()
	return ar == br && ag == bg && ab == bb && aa == ba
}
