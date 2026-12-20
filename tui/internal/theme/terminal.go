package theme

import (
	"image/color"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
)

type queryBackgroundMsg struct{ retries int }

// TerminalQueries requests OSC 10/11 foreground/background and ANSI slots 1,2,3,4,8.
func TerminalQueries() tea.Cmd {
	return tea.Batch(
		tea.RequestBackgroundColor,
		tea.RequestForegroundColor,
		tea.Raw("\x1b]4;1;?\x07\x1b]4;2;?\x07\x1b]4;3;?\x07\x1b]4;4;?\x07\x1b]4;8;?\x07"),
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
		p.Foreground = v.Color
		p.Refresh(active, fills)
		return true, nil
	case tea.ColorProfileMsg:
		p.TrueColor = v.Profile == colorprofile.TrueColor
		p.Refresh(active, fills)
		return true, nil
	case uv.UnknownOscEvent:
		raw := strings.TrimSuffix(strings.TrimSuffix(string(v), "\x1b\\"), "\x07")
		parts := strings.Split(raw, ";")
		if len(parts) != 3 || parts[0] != "\x1b]4" || len(parts[1]) != 1 || !strings.Contains("12348", parts[1]) || !strings.HasPrefix(parts[2], "rgb:") {
			return false, nil
		}
		comps := strings.Split(parts[2][4:], "/")
		if len(comps) != 3 {
			return true, nil
		}
		var rgb [3]uint8
		for i, s := range comps {
			if len(s) < 2 || len(s) > 4 {
				return true, nil
			}
			n, err := strconv.ParseUint(s[:2], 16, 8)
			if err != nil {
				return true, nil
			}
			rgb[i] = uint8(n)
		}
		p.AnsiColors[parts[1][0]-'0'] = color.NRGBA{R: rgb[0], G: rgb[1], B: rgb[2], A: 255}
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
