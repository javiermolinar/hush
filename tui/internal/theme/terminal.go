package theme

import (
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
)

type queryBackgroundMsg struct{ retries int }

// TerminalQueries requests the terminal background (OSC 11).
func TerminalQueries() tea.Cmd {
	return tea.Batch(
		tea.RequestBackgroundColor,
		tea.Tick(300*time.Millisecond, func(time.Time) tea.Msg { return queryBackgroundMsg{2} }),
	)
}

// HandleTerminalMsg updates palette state from Bubble Tea color/OSC messages.
func (p *Palette) HandleTerminalMsg(msg tea.Msg, active NamedTheme, fills FillMode) (bool, tea.Cmd) {
	switch v := msg.(type) {
	case tea.BackgroundColorMsg:
		p.Background = v.Color
		p.Refresh(active, fills)
		return true, nil
	case tea.ForegroundColorMsg:
		// An unsolicited foreground report does not affect semantic colours.
		p.Foreground = v.Color
		return true, nil
	case tea.ColorProfileMsg:
		p.Profile = v.Profile
		p.TrueColor = v.Profile == colorprofile.TrueColor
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
