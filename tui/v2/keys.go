package v2

import (
	"charm.land/bubbles/v2/key"
)

// ComposerKeys defines key bindings active when focus is in the composer.
type ComposerKeys struct {
	Send          key.Binding
	Newline       key.Binding
	FocusRail     key.Binding
	OpenThreads   key.Binding
	OpenPlans     key.Binding
	OpenModel     key.Binding
	OpenThinking  key.Binding
	ToggleDetails key.Binding
	NewThread     key.Binding
	NextOpen      key.Binding
	PrevOpen      key.Binding
	JumpOpen      key.Binding
	DismissOpen   key.Binding
	PrevThread    key.Binding
	NextThread    key.Binding
	PrevWorkspace key.Binding
	NextWorkspace key.Binding
	ScrollUp      key.Binding
	ScrollDown    key.Binding
	ScrollTop     key.Binding
	ScrollBottom  key.Binding
	PrevTurn      key.Binding
	NextTurn      key.Binding
	FullReport    key.Binding
	Stop          key.Binding
	Help          key.Binding
	Quit          key.Binding
}

// DefaultComposerKeys constructs the composer keymap. railKey overrides the
// empty-composer rail focus key (defaults to "tab").
func DefaultComposerKeys(railKey string) ComposerKeys {
	if railKey == "" {
		railKey = "tab"
	}
	return ComposerKeys{
		Send:          key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "send")),
		Newline:       key.NewBinding(key.WithKeys("shift+enter", "ctrl+enter", "alt+j"), key.WithHelp("shift+enter / \\+↵", "newline")),
		FocusRail:     key.NewBinding(key.WithKeys(railKey), key.WithHelp(railKey, "rail")),
		OpenThreads:   key.NewBinding(key.WithKeys("ctrl+t"), key.WithHelp("ctrl+t", "threads")),
		OpenPlans:     key.NewBinding(key.WithKeys("ctrl+p"), key.WithHelp("ctrl+p", "plans")),
		OpenModel:     key.NewBinding(key.WithKeys("ctrl+l"), key.WithHelp("ctrl+l", "model")),
		OpenThinking:  key.NewBinding(key.WithKeys("shift+tab"), key.WithHelp("shift+tab", "thinking")),
		ToggleDetails: key.NewBinding(key.WithKeys("ctrl+o"), key.WithHelp("ctrl+o", "details")),
		NewThread:     key.NewBinding(key.WithKeys("ctrl+n"), key.WithHelp("ctrl+n", "new thread")),
		NextOpen:      key.NewBinding(key.WithKeys("ctrl+j"), key.WithHelp("ctrl+j", "next open")),
		PrevOpen:      key.NewBinding(key.WithKeys("ctrl+k"), key.WithHelp("ctrl+k", "prev open")),
		JumpOpen:      key.NewBinding(key.WithKeys("alt+1", "alt+2", "alt+3", "alt+4", "alt+5", "alt+6", "alt+7", "alt+8", "alt+9"), key.WithHelp("alt+1-9", "jump open")),
		DismissOpen:   key.NewBinding(key.WithKeys("ctrl+w"), key.WithHelp("ctrl+w", "dismiss open")),
		PrevThread:    key.NewBinding(key.WithKeys("alt+up"), key.WithHelp("alt+↑", "prev thread")),
		NextThread:    key.NewBinding(key.WithKeys("alt+down"), key.WithHelp("alt+↓", "next thread")),
		PrevWorkspace: key.NewBinding(key.WithKeys("alt+left"), key.WithHelp("alt+←", "prev workspace")),
		NextWorkspace: key.NewBinding(key.WithKeys("alt+right"), key.WithHelp("alt+→", "next workspace")),
		ScrollUp:      key.NewBinding(key.WithKeys("pgup", "shift+up"), key.WithHelp("pgup", "scroll up")),
		ScrollDown:    key.NewBinding(key.WithKeys("pgdown", "shift+down"), key.WithHelp("pgdn", "scroll down")),
		ScrollTop:     key.NewBinding(key.WithKeys("ctrl+home"), key.WithHelp("ctrl+home", "top")),
		ScrollBottom:  key.NewBinding(key.WithKeys("ctrl+end"), key.WithHelp("ctrl+end", "bottom")),
		PrevTurn:      key.NewBinding(key.WithKeys("ctrl+up"), key.WithHelp("ctrl+↑", "previous turn")),
		NextTurn:      key.NewBinding(key.WithKeys("ctrl+down"), key.WithHelp("ctrl+↓", "next turn")),
		FullReport:    key.NewBinding(key.WithKeys("alt+f"), key.WithHelp("alt+f", "worker report")),
		Stop:          key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "stop")),
		Help:          key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "keys")),
		Quit:          key.NewBinding(key.WithKeys("ctrl+c"), key.WithHelp("ctrl+c", "quit")),
	}
}

func (k ComposerKeys) ShortHelp() []key.Binding {
	return []key.Binding{k.FocusRail, k.NewThread, k.Send, k.Help}
}

func (k ComposerKeys) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{k.Send, k.Newline, k.Stop, k.ToggleDetails},
		{k.FocusRail, k.OpenThreads, k.OpenPlans, k.OpenModel, k.OpenThinking},
		{k.NewThread, k.NextOpen, k.PrevOpen, k.JumpOpen, k.DismissOpen},
		{k.PrevThread, k.NextThread, k.PrevWorkspace, k.NextWorkspace},
		{k.ScrollUp, k.ScrollDown, k.ScrollTop, k.ScrollBottom},
		{k.PrevTurn, k.NextTurn, k.FullReport},
		{k.Help, k.Quit},
	}
}

// RailKeys defines key bindings active when focus is in the left rail.
type RailKeys struct {
	Up          key.Binding
	Down        key.Binding
	Expand      key.Binding
	Collapse    key.Binding
	Open        key.Binding
	NewThread   key.Binding
	Rename      key.Binding
	Filter      key.Binding
	DismissOpen key.Binding
	NextOpen    key.Binding
	PrevOpen    key.Binding
	JumpOpen    key.Binding
	Back        key.Binding
	Help        key.Binding
	Quit        key.Binding

	// Grouped single-line hints rendered by bubbles/help in the rail footer.
	moveHint key.Binding
	foldHint key.Binding
}

func DefaultRailKeys() RailKeys {
	return RailKeys{
		Up:          key.NewBinding(key.WithKeys("up"), key.WithHelp("↑", "up")),
		Down:        key.NewBinding(key.WithKeys("down"), key.WithHelp("↓", "down")),
		Expand:      key.NewBinding(key.WithKeys("right"), key.WithHelp("→", "expand")),
		Collapse:    key.NewBinding(key.WithKeys("left"), key.WithHelp("←", "collapse")),
		Open:        key.NewBinding(key.WithKeys("enter"), key.WithHelp("↵", "open")),
		NewThread:   key.NewBinding(key.WithKeys("+", "n"), key.WithHelp("+", "new")),
		Rename:      key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "rename")),
		Filter:      key.NewBinding(key.WithKeys("/"), key.WithHelp("/", "filter")),
		DismissOpen: key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "close")),
		NextOpen:    key.NewBinding(key.WithKeys("ctrl+j"), key.WithHelp("ctrl+j", "next open")),
		PrevOpen:    key.NewBinding(key.WithKeys("ctrl+k"), key.WithHelp("ctrl+k", "prev open")),
		JumpOpen:    key.NewBinding(key.WithKeys("alt+1", "alt+2", "alt+3", "alt+4", "alt+5", "alt+6", "alt+7", "alt+8", "alt+9"), key.WithHelp("alt+1-9", "jump open")),
		Back:        key.NewBinding(key.WithKeys("esc", "tab"), key.WithHelp("esc/tab", "back")),
		Help:        key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "keys")),
		Quit:        key.NewBinding(key.WithKeys("ctrl+c"), key.WithHelp("ctrl+c", "quit")),
		moveHint:    key.NewBinding(key.WithKeys("up", "down"), key.WithHelp("↑↓", "move")),
		foldHint:    key.NewBinding(key.WithKeys("left", "right"), key.WithHelp("←→", "fold")),
	}
}

func (k RailKeys) ShortHelp() []key.Binding {
	return []key.Binding{k.Open, k.NewThread, k.DismissOpen, k.Filter, k.Help}
}

func (k RailKeys) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{k.Up, k.Down, k.Expand, k.Collapse},
		{k.Open, k.NewThread, k.Rename, k.Filter, k.DismissOpen, k.NextOpen, k.PrevOpen, k.JumpOpen},
		{k.Back, k.Help, k.Quit},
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

// PlanKeys defines key bindings active in the main-pane plan step view.
type PlanKeys struct {
	Up       key.Binding
	Down     key.Binding
	Open     key.Binding
	Select   key.Binding
	Worktree key.Binding
	History  key.Binding
	Refresh  key.Binding
	Full     key.Binding
	Close    key.Binding
	Back     key.Binding
	moveHint key.Binding
}

func DefaultPlanKeys() PlanKeys {
	return PlanKeys{
		Up:       key.NewBinding(key.WithKeys("up"), key.WithHelp("↑", "up")),
		Down:     key.NewBinding(key.WithKeys("down"), key.WithHelp("↓", "down")),
		Open:     key.NewBinding(key.WithKeys("enter"), key.WithHelp("↵", "open step")),
		Select:   key.NewBinding(key.WithKeys("space"), key.WithHelp("space", "select")),
		Worktree: key.NewBinding(key.WithKeys("w"), key.WithHelp("w", "worktree")),
		History:  key.NewBinding(key.WithKeys("h"), key.WithHelp("h", "history")),
		Refresh:  key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "refresh")),
		Full:     key.NewBinding(key.WithKeys("f"), key.WithHelp("f", "full")),
		Close:    key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "close")),
		Back:     key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "back to thread")),
		moveHint: key.NewBinding(key.WithKeys("up", "down"), key.WithHelp("↑↓", "move")),
	}
}

func (k PlanKeys) ShortHelp() []key.Binding {
	return []key.Binding{k.Open, k.moveHint, k.History, k.Refresh, k.Full, k.Back}
}

func (k PlanKeys) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{k.Up, k.Down, k.Open, k.Select},
		{k.Worktree, k.History, k.Refresh, k.Full},
		{k.Close, k.Back},
	}
}

// AgentLogKeys defines key bindings active when viewing a subagent's live log.
type AgentLogKeys struct {
	Up     key.Binding
	Down   key.Binding
	Follow key.Binding
	Back   key.Binding
}

func DefaultAgentLogKeys() AgentLogKeys {
	return AgentLogKeys{
		Up:     key.NewBinding(key.WithKeys("pgup", "up"), key.WithHelp("↑/pgup", "scroll")),
		Down:   key.NewBinding(key.WithKeys("pgdown", "down"), key.WithHelp("↓/pgdn", "scroll")),
		Follow: key.NewBinding(key.WithKeys("end"), key.WithHelp("end", "follow")),
		Back:   key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "back to thread")),
	}
}

func (k AgentLogKeys) ShortHelp() []key.Binding {
	return []key.Binding{k.Up, k.Down, k.Follow, k.Back}
}

func (k AgentLogKeys) FullHelp() [][]key.Binding {
	return [][]key.Binding{{k.Up, k.Down, k.Follow, k.Back}}
}
