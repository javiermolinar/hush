package v2

import (
	"charm.land/bubbles/v2/key"
)

// ComposerKeys defines key bindings active when focus is in the composer.
type ComposerKeys struct {
	Send         key.Binding
	Newline      key.Binding
	FocusRail    key.Binding
	NewThread    key.Binding
	ScrollUp     key.Binding
	ScrollDown   key.Binding
	ScrollTop    key.Binding
	ScrollBottom key.Binding
	Stop         key.Binding
	Help         key.Binding
	Quit         key.Binding
}

// DefaultComposerKeys constructs the composer keymap. railKey overrides the
// empty-composer rail focus key (defaults to "tab").
func DefaultComposerKeys(railKey string) ComposerKeys {
	if railKey == "" {
		railKey = "tab"
	}
	return ComposerKeys{
		Send:         key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "send")),
		Newline:      key.NewBinding(key.WithKeys("shift+enter"), key.WithHelp("shift+enter", "newline")),
		FocusRail:    key.NewBinding(key.WithKeys(railKey), key.WithHelp(railKey, "rail")),
		NewThread:    key.NewBinding(key.WithKeys("ctrl+n"), key.WithHelp("ctrl+n", "new thread")),
		ScrollUp:     key.NewBinding(key.WithKeys("pgup", "shift+up"), key.WithHelp("pgup", "scroll up")),
		ScrollDown:   key.NewBinding(key.WithKeys("pgdown", "shift+down"), key.WithHelp("pgdn", "scroll down")),
		ScrollTop:    key.NewBinding(key.WithKeys("ctrl+home"), key.WithHelp("ctrl+home", "top")),
		ScrollBottom: key.NewBinding(key.WithKeys("ctrl+end"), key.WithHelp("ctrl+end", "bottom")),
		Stop:         key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "stop")),
		Help:         key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "keys")),
		Quit:         key.NewBinding(key.WithKeys("ctrl+c"), key.WithHelp("ctrl+c", "quit")),
	}
}

func (k ComposerKeys) ShortHelp() []key.Binding {
	return []key.Binding{k.FocusRail, k.NewThread, k.Send, k.Help}
}

func (k ComposerKeys) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{k.Send, k.Newline, k.Stop},
		{k.FocusRail, k.NewThread},
		{k.ScrollUp, k.ScrollDown, k.ScrollTop, k.ScrollBottom},
		{k.Help, k.Quit},
	}
}

// RailKeys defines key bindings active when focus is in the left rail.
type RailKeys struct {
	Up        key.Binding
	Down      key.Binding
	Expand    key.Binding
	Collapse  key.Binding
	Open      key.Binding
	NewThread key.Binding
	Back      key.Binding
	Help      key.Binding
	Quit      key.Binding

	// Grouped single-line hints rendered by bubbles/help in the rail footer.
	moveHint key.Binding
	foldHint key.Binding
}

func DefaultRailKeys() RailKeys {
	return RailKeys{
		Up:        key.NewBinding(key.WithKeys("up"), key.WithHelp("↑", "up")),
		Down:      key.NewBinding(key.WithKeys("down"), key.WithHelp("↓", "down")),
		Expand:    key.NewBinding(key.WithKeys("right"), key.WithHelp("→", "expand")),
		Collapse:  key.NewBinding(key.WithKeys("left"), key.WithHelp("←", "collapse")),
		Open:      key.NewBinding(key.WithKeys("enter"), key.WithHelp("↵", "open")),
		NewThread: key.NewBinding(key.WithKeys("+", "n"), key.WithHelp("+/n", "new")),
		Back:      key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "close")),
		Help:      key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "keys")),
		Quit:      key.NewBinding(key.WithKeys("ctrl+c"), key.WithHelp("ctrl+c", "quit")),
		moveHint:  key.NewBinding(key.WithKeys("up", "down"), key.WithHelp("↑↓", "move")),
		foldHint:  key.NewBinding(key.WithKeys("left", "right"), key.WithHelp("←→", "fold")),
	}
}

func (k RailKeys) ShortHelp() []key.Binding {
	return []key.Binding{k.moveHint, k.foldHint, k.Open, k.Back, k.NewThread, k.Help}
}

func (k RailKeys) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{k.Up, k.Down, k.Expand, k.Collapse},
		{k.Open, k.NewThread, k.Back},
		{k.Help, k.Quit},
	}
}

// HelpKeys defines key bindings active when the full help overlay is visible.
type HelpKeys struct {
	Close key.Binding
	Hide  key.Binding
}

func DefaultHelpKeys() HelpKeys {
	return HelpKeys{
		Close: key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "close")),
		Hide:  key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "hide")),
	}
}

func (k HelpKeys) ShortHelp() []key.Binding {
	return []key.Binding{k.Close, k.Hide}
}

func (k HelpKeys) FullHelp() [][]key.Binding {
	return [][]key.Binding{{k.Close, k.Hide}}
}
