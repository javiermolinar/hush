package v2

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

type leaderChoice struct {
	key        string
	aliases    []string
	desc       string
	action     string
	nextPrefix string
}

// leaderChoices is the single source of truth for both the progressive-disclosure
// leader strip and Ctrl+X chord dispatch so labels and handlers cannot drift.
func (m *Model) leaderChoices(prefix string) []leaderChoice {
	switch prefix {
	case "ctrl+x":
		return []leaderChoice{
			{key: "b", desc: "sidebar", action: "sidebar"},
			{key: "s", aliases: []string{"shift+s"}, desc: "threads", action: "threads"},
			{key: "n", desc: "new", action: "new"},
			{key: "m", desc: "model", action: "model"},
			{key: "t", desc: "thinking", action: "thinking"},
			{key: "v", desc: "archive", action: "archive"},
			{key: "o", desc: "details", action: "details"},
			{key: "y", desc: "copy", action: "copy"},
			{key: "c", desc: "copy code", action: "copy-code"},
			{key: "p", desc: "palette", action: "palette"},
			{key: "i", desc: "more…", nextPrefix: "ctrl+x i"},
			{key: "d", desc: "quit", action: "quit"},
		}
	case "ctrl+x i":
		choices := []leaderChoice{
			{key: "n", desc: "plans", action: "plans"},
			{key: "d", desc: "diff", action: "diff"},
			{key: "o", desc: "config", action: "config"},
			{key: "h", desc: "theme", action: "theme"},
			{key: "g", desc: "agents", action: "agents"},
			{key: "u", desc: "usage", action: "usage"},
			{key: "t", desc: "trust", action: "trust"},
			{key: "v", desc: "detailed", action: "detailed"},
		}
		if m.providerLoginAvailable() {
			choices = append(choices, leaderChoice{key: "l", desc: "login", action: "login"})
		}
		return choices
	default:
		return nil
	}
}

func (m *Model) handleLeaderKey(msg tea.KeyPressMsg) tea.Cmd {
	seq := m.leaderPending
	m.leaderPending = ""
	k := strings.ToLower(msg.String())
	if k == "esc" {
		m.store.Notice = ""
		return nil
	}
	for _, ch := range m.leaderChoices(seq) {
		if k == ch.key || slices.Contains(ch.aliases, k) {
			if ch.nextPrefix != "" {
				m.leaderPending = ch.nextPrefix
				m.store.Notice = ""
				return nil
			}
			if ch.action == "sidebar" {
				return m.focusSidebar()
			}
			return m.executeAction(ch.action)
		}
	}
	m.store.Notice = ""
	return nil
}

// renderLeaderPanel renders a compact progressive-disclosure key strip docked
// at the bottom of the screen while a Ctrl+X leader sequence is active.
func (m *Model) renderLeaderPanel() []string {
	if m.leaderPending == "" || m.width <= 0 || m.height <= 0 {
		return nil
	}
	choices := m.leaderChoices(m.leaderPending)
	if len(choices) == 0 {
		return nil
	}
	pal := &m.palette
	width := m.width

	rule := pal.PaintChrome(pal.Ink(theme.RoleQuiet, strings.Repeat("─", width)))
	header := pal.PaintChrome(text.Fit(" "+pal.Ink(theme.RoleAccent, m.leaderPending)+"  "+pal.Ink(theme.RoleQuiet, "esc cancel"), width))
	if m.height <= 2 {
		return []string{header}
	}

	sep := pal.Ink(theme.RoleQuiet, " · ")
	sepW := 3
	indent := " "
	maxW := max(1, width-2)

	var bodyLines []string
	cur := indent
	curW := 1
	for _, ch := range choices {
		token := pal.Ink(theme.RoleStrong, ch.key) + " " + pal.Ink(theme.RoleQuiet, ch.desc)
		tokenW := text.Width(ch.key) + 1 + text.Width(ch.desc)
		if curW > 1 && curW+sepW+tokenW > maxW {
			bodyLines = append(bodyLines, pal.PaintChrome(text.Fit(cur, width)))
			cur = indent + token
			curW = 1 + tokenW
			continue
		}
		if curW > 1 {
			cur += sep
			curW += sepW
		}
		cur += token
		curW += tokenW
	}
	if curW > 1 {
		bodyLines = append(bodyLines, pal.PaintChrome(text.Fit(cur, width)))
	}

	// Keep the rule + header visible even on very short terminals by bounding body rows.
	maxBody := max(1, m.height-2)
	if len(bodyLines) > maxBody {
		bodyLines = bodyLines[:maxBody]
		bodyLines[maxBody-1] = pal.PaintChrome(text.Fit(text.Truncate(bodyLines[maxBody-1], max(1, width-2))+" …", width))
	}

	out := make([]string, 0, len(bodyLines)+2)
	out = append(out, rule, header)
	out = append(out, bodyLines...)
	return out
}

// focusSidebar moves keyboard focus to the sidebar (even with a non-empty
// composer draft) and lands the cursor directly on the active thread.
func (m *Model) focusSidebar() tea.Cmd {
	m.leaderPending = ""
	m.store.Notice = ""
	if m.layout != LayoutWide && m.mainMode != MainThread {
		m.closeSubViews()
	}
	m.store.WorkspacesSectionCollapsed = false
	m.rail.ClearFilter(m.store)

	if id := m.store.ActiveThreadID; id.Valid() {
		if info := m.store.Threads[id]; info != nil && !info.Archived && info.WorkspaceID != "" {
			if ws := m.store.WorkspaceByID(info.WorkspaceID); ws != nil {
				m.store.ExpandedWorkspaceID = ws.ID
				m.store.ExpandedWorkspaceCollapsed = false
				shown, _ := visibleThreadsForWorkspace(m.store, ws)
				if !slices.Contains(shown, id) {
					m.store.ShowAllThreadsWorkspace[ws.ID] = true
				}
			}
		} else if slices.Contains(m.store.openThreads, id) {
			m.store.OpenRowExpanded = true
		}
		m.rail.Sync(m.store)
		m.rail.FocusActiveThread(id)
	}
	return m.setFocus(FocusRail)
}
