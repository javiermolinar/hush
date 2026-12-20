package v2

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

const (
	RailWidth             = 26
	defaultVisibleThreads = 5
	railHeaderRows        = 2 // brand row + divider
)

type railItemKind uint8

const (
	railSectionHeader railItemKind = iota
	railWorkspaceRow
	railThreadRow
	railMoreThreadsRow
	railEmptyHint
)

type railItem struct {
	kind        railItemKind
	workspaceID string
	threadID    sdk.ID
	label       string
	hiddenCount int
}

func (it railItem) selectable() bool {
	return it.kind == railSectionHeader ||
		it.kind == railWorkspaceRow ||
		it.kind == railThreadRow ||
		it.kind == railMoreThreadsRow
}

func (it railItem) key() string {
	switch it.kind {
	case railSectionHeader:
		return "sec:workspaces"
	case railWorkspaceRow:
		return "ws:" + it.workspaceID
	case railThreadRow:
		return "th:" + string(it.threadID)
	case railMoreThreadsRow:
		return "more:" + it.workspaceID
	default:
		return ""
	}
}

// RailModel owns the flat-cursor left rail (Workspaces section in Phase 2–3).
type RailModel struct {
	keys             RailKeys
	items            []railItem
	cursor           int
	scroll           int
	lastBodyH        int
	plusSelectedOnly bool
}

func NewRailModel(keys RailKeys) RailModel {
	return RailModel{keys: keys}
}

func (r *RailModel) SetPlusSelectedOnly(v bool) {
	r.plusSelectedOnly = v
}

// visibleThreadsForWorkspace returns the threads shown under an expanded workspace.
// By default it shows the active thread, any running/attention threads, and up to
// defaultVisibleThreads recent threads so other workspaces remain visible.
func visibleThreadsForWorkspace(store *Store, ws *Workspace) (shown []sdk.ID, hidden int) {
	if ws == nil || len(ws.Threads) == 0 {
		return nil, 0
	}
	if store.ShowAllThreadsWorkspace[ws.ID] || len(ws.Threads) <= defaultVisibleThreads {
		return ws.Threads, 0
	}

	selected := make(map[sdk.ID]bool, defaultVisibleThreads+2)
	// Always keep active thread and any attention thread (input, running, unread) visible.
	for _, id := range ws.Threads {
		if id == store.ActiveThreadID || store.ThreadAttention(id) != AttentionIdle {
			selected[id] = true
		}
	}
	// Fill remaining slots up to defaultVisibleThreads in recency order.
	for _, id := range ws.Threads {
		if len(selected) >= defaultVisibleThreads {
			break
		}
		selected[id] = true
	}
	// Preserve recency order from ws.Threads.
	shown = make([]sdk.ID, 0, len(selected))
	for _, id := range ws.Threads {
		if selected[id] {
			shown = append(shown, id)
		}
	}
	return shown, len(ws.Threads) - len(shown)
}

// Sync rebuilds the flat row list from the store while preserving cursor identity.
func (r *RailModel) Sync(store *Store) {
	prevKey := ""
	if r.cursor >= 0 && r.cursor < len(r.items) {
		prevKey = r.items[r.cursor].key()
	}

	items := make([]railItem, 0, 1+len(store.Workspaces)*2+defaultVisibleThreads)
	items = append(items, railItem{kind: railSectionHeader, label: "WORKSPACES"})

	if !store.WorkspacesSectionCollapsed {
		for _, ws := range store.Workspaces {
			items = append(items, railItem{
				kind:        railWorkspaceRow,
				workspaceID: ws.ID,
				label:       ws.Name,
			})
			if ws.ID == store.ExpandedWorkspaceID {
				if len(ws.Threads) == 0 {
					items = append(items, railItem{
						kind:        railEmptyHint,
						workspaceID: ws.ID,
						label:       "no threads",
					})
					continue
				}
				shown, hidden := visibleThreadsForWorkspace(store, ws)
				for _, id := range shown {
					info := store.Threads[id]
					items = append(items, railItem{
						kind:        railThreadRow,
						workspaceID: ws.ID,
						threadID:    id,
						label:       ThreadDisplayTitle(info),
					})
				}
				if hidden > 0 {
					items = append(items, railItem{
						kind:        railMoreThreadsRow,
						workspaceID: ws.ID,
						label:       fmt.Sprintf("+%d more", hidden),
						hiddenCount: hidden,
					})
				} else if store.ShowAllThreadsWorkspace[ws.ID] && len(ws.Threads) > defaultVisibleThreads {
					items = append(items, railItem{
						kind:        railMoreThreadsRow,
						workspaceID: ws.ID,
						label:       "show fewer",
					})
				}
			}
		}
	}

	r.items = items

	// Restore cursor to same item, else active thread, else first selectable row.
	if prevKey != "" {
		for i, it := range r.items {
			if it.selectable() && it.key() == prevKey {
				r.cursor = i
				r.ensureVisible(r.lastBodyH)
				return
			}
		}
	}
	if store.ActiveThreadID.Valid() {
		for i, it := range r.items {
			if it.kind == railThreadRow && it.threadID == store.ActiveThreadID {
				r.cursor = i
				r.ensureVisible(r.lastBodyH)
				return
			}
		}
	}
	r.cursor = r.firstSelectable()
	r.ensureVisible(r.lastBodyH)
}

// FocusActiveThread moves the rail cursor onto the active thread if visible.
func (r *RailModel) FocusActiveThread(id sdk.ID) {
	if !id.Valid() {
		return
	}
	for i, it := range r.items {
		if it.kind == railThreadRow && it.threadID == id {
			r.cursor = i
			r.ensureVisible(r.lastBodyH)
			return
		}
	}
}

func (r *RailModel) SelectedWorkspace(store *Store) *Workspace {
	if r.cursor >= 0 && r.cursor < len(r.items) && r.items[r.cursor].workspaceID != "" {
		if ws := store.WorkspaceByID(r.items[r.cursor].workspaceID); ws != nil {
			return ws
		}
	}
	if ws := store.WorkspaceByID(store.FocusedWorkspaceID); ws != nil {
		return ws
	}
	if len(store.Workspaces) > 0 {
		return store.Workspaces[0]
	}
	return nil
}

// ScrollBy scrolls the rail viewport by delta rows (used for mouse wheel).
func (r *RailModel) ScrollBy(delta int) {
	bodyH := r.lastBodyH
	if bodyH <= 0 || len(r.items) <= bodyH {
		r.scroll = 0
		return
	}
	maxScroll := max(0, len(r.items)-bodyH)
	r.scroll = max(0, min(r.scroll+delta, maxScroll))
}

// HandleClick processes a left mouse click at (x, y) inside the rail column.
func (r *RailModel) HandleClick(x, y, width int, store *Store) tea.Cmd {
	if y < railHeaderRows {
		return nil
	}
	if r.lastBodyH > 0 && y-railHeaderRows >= r.lastBodyH {
		return nil
	}
	idx := r.scroll + (y - railHeaderRows)
	if idx < 0 || idx >= len(r.items) {
		return nil
	}
	it := r.items[idx]
	if !it.selectable() {
		return nil
	}
	r.cursor = idx
	switch it.kind {
	case railSectionHeader:
		return func() tea.Msg { return ToggleWorkspacesSectionMsg{} }
	case railWorkspaceRow:
		// Clicking the "+" affordance on the right side of an expanded workspace creates a thread.
		if it.workspaceID == store.ExpandedWorkspaceID && x >= width-3 {
			ws := store.WorkspaceByID(it.workspaceID)
			cwd := ""
			if ws != nil {
				cwd = ws.CWD
			}
			wsID := it.workspaceID
			return func() tea.Msg { return CreateThreadMsg{WorkspaceID: wsID, CWD: cwd} }
		}
		expanded := store.ExpandedWorkspaceID != it.workspaceID
		wsID := it.workspaceID
		return func() tea.Msg { return ExpandWorkspaceMsg{WorkspaceID: wsID, Expanded: expanded} }
	case railThreadRow:
		id := it.threadID
		return func() tea.Msg { return SwitchThreadMsg{ThreadID: id} }
	case railMoreThreadsRow:
		wsID := it.workspaceID
		return func() tea.Msg { return ToggleShowAllThreadsMsg{WorkspaceID: wsID} }
	}
	return nil
}

func (r RailModel) Update(msg tea.Msg, store *Store) (RailModel, tea.Cmd) {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return r, nil
	}
	switch {
	case key.Matches(k, r.keys.Back):
		return r, func() tea.Msg { return FocusComposerMsg{} }
	case key.Matches(k, r.keys.Help):
		return r, func() tea.Msg { return ToggleHelpMsg{} }
	case key.Matches(k, r.keys.Up):
		r.move(-1)
		return r, nil
	case key.Matches(k, r.keys.Down):
		r.move(1)
		return r, nil
	case k.String() == "pgup":
		r.movePage(-1)
		return r, nil
	case k.String() == "pgdown":
		r.movePage(1)
		return r, nil
	case k.String() == "home":
		r.cursor = r.firstSelectable()
		r.ensureVisible(r.lastBodyH)
		return r, nil
	case k.String() == "end":
		for i := len(r.items) - 1; i >= 0; i-- {
			if r.items[i].selectable() {
				r.cursor = i
				break
			}
		}
		r.ensureVisible(r.lastBodyH)
		return r, nil
	case key.Matches(k, r.keys.Expand):
		if r.cursor >= 0 && r.cursor < len(r.items) {
			it := r.items[r.cursor]
			if it.kind == railSectionHeader && store.WorkspacesSectionCollapsed {
				return r, func() tea.Msg { return ToggleWorkspacesSectionMsg{} }
			}
			if it.kind == railMoreThreadsRow {
				wsID := it.workspaceID
				return r, func() tea.Msg { return ToggleShowAllThreadsMsg{WorkspaceID: wsID} }
			}
		}
		if ws := r.SelectedWorkspace(store); ws != nil && store.ExpandedWorkspaceID != ws.ID {
			id := ws.ID
			return r, func() tea.Msg { return ExpandWorkspaceMsg{WorkspaceID: id, Expanded: true} }
		}
		return r, nil
	case key.Matches(k, r.keys.Collapse):
		if r.cursor >= 0 && r.cursor < len(r.items) {
			it := r.items[r.cursor]
			if it.kind == railSectionHeader && !store.WorkspacesSectionCollapsed {
				return r, func() tea.Msg { return ToggleWorkspacesSectionMsg{} }
			}
			if it.kind == railThreadRow || it.kind == railMoreThreadsRow {
				// Jump to parent workspace row.
				for i := r.cursor - 1; i >= 0; i-- {
					if r.items[i].kind == railWorkspaceRow && r.items[i].workspaceID == it.workspaceID {
						r.cursor = i
						r.ensureVisible(r.lastBodyH)
						break
					}
				}
				return r, nil
			}
			if it.kind == railWorkspaceRow && store.ExpandedWorkspaceID == it.workspaceID {
				id := it.workspaceID
				return r, func() tea.Msg { return ExpandWorkspaceMsg{WorkspaceID: id, Expanded: false} }
			}
		}
		return r, nil
	case key.Matches(k, r.keys.Open):
		if r.cursor < 0 || r.cursor >= len(r.items) {
			return r, nil
		}
		it := r.items[r.cursor]
		switch it.kind {
		case railSectionHeader:
			return r, func() tea.Msg { return ToggleWorkspacesSectionMsg{} }
		case railThreadRow:
			id := it.threadID
			return r, func() tea.Msg { return SwitchThreadMsg{ThreadID: id} }
		case railWorkspaceRow:
			expanded := store.ExpandedWorkspaceID != it.workspaceID
			id := it.workspaceID
			return r, func() tea.Msg { return ExpandWorkspaceMsg{WorkspaceID: id, Expanded: expanded} }
		case railMoreThreadsRow:
			wsID := it.workspaceID
			return r, func() tea.Msg { return ToggleShowAllThreadsMsg{WorkspaceID: wsID} }
		}
		return r, nil
	case key.Matches(k, r.keys.NewThread):
		if ws := r.SelectedWorkspace(store); ws != nil {
			wsID, cwd := ws.ID, ws.CWD
			return r, func() tea.Msg { return CreateThreadMsg{WorkspaceID: wsID, CWD: cwd} }
		}
		return r, nil
	}
	return r, nil
}

func (r *RailModel) firstSelectable() int {
	for i, it := range r.items {
		if it.kind == railWorkspaceRow || it.kind == railThreadRow {
			return i
		}
	}
	for i, it := range r.items {
		if it.selectable() {
			return i
		}
	}
	return -1
}

func (r *RailModel) move(delta int) {
	if len(r.items) == 0 {
		r.cursor = -1
		return
	}
	if r.cursor < 0 || r.cursor >= len(r.items) {
		r.cursor = r.firstSelectable()
		return
	}
	i := r.cursor + delta
	for i >= 0 && i < len(r.items) {
		if r.items[i].selectable() {
			r.cursor = i
			r.ensureVisible(r.lastBodyH)
			return
		}
		i += delta
	}
}

func (r *RailModel) movePage(dir int) {
	step := max(3, r.lastBodyH/2)
	for range step {
		prev := r.cursor
		r.move(dir)
		if r.cursor == prev {
			break
		}
	}
}

// ViewLines renders the rail as exactly height single-line rows of width cells.
func (r *RailModel) ViewLines(store *Store, pal *theme.Palette, width, height int, focused bool, now time.Time) []string {
	if width <= 0 || height <= 0 {
		return nil
	}
	out := make([]string, 0, height)

	// Top brand + connection status row.
	out = append(out, renderRailBrand(store, pal, width, now))
	if height == 1 {
		return out
	}

	// Quiet divider below brand.
	out = append(out, pal.Ink(theme.RoleQuiet, strings.Repeat("─", width)))
	bodyHeight := height - railHeaderRows
	r.lastBodyH = bodyHeight
	if bodyHeight <= 0 {
		return out
	}

	r.clampScroll(bodyHeight)
	end := min(len(r.items), r.scroll+bodyHeight)
	for i := r.scroll; i < end; i++ {
		out = append(out, r.renderRow(i, r.items[i], store, pal, width, focused, now))
	}
	blank := text.Spaces(width)
	for len(out) < height {
		out = append(out, blank)
	}
	return out[:height]
}

func (r *RailModel) clampScroll(bodyHeight int) {
	if bodyHeight <= 0 || len(r.items) <= bodyHeight {
		r.scroll = 0
		return
	}
	maxScroll := max(0, len(r.items)-bodyHeight)
	r.scroll = max(0, min(r.scroll, maxScroll))
}

func (r *RailModel) ensureVisible(bodyHeight int) {
	if bodyHeight <= 0 || len(r.items) <= bodyHeight {
		r.scroll = 0
		return
	}
	if r.cursor >= 0 {
		if r.cursor < r.scroll {
			r.scroll = r.cursor
		}
		if r.cursor >= r.scroll+bodyHeight {
			r.scroll = r.cursor - bodyHeight + 1
		}
	}
	r.clampScroll(bodyHeight)
}

func renderRailBrand(store *Store, pal *theme.Palette, width int, now time.Time) string {
	left := " " + pal.Ink(theme.RoleStrong, "HUSH")
	var right string
	switch {
	case !store.Connected:
		right = pal.Ink(theme.RoleQuiet, "○ offline") + " "
	case !store.StartedAt.IsZero() && now.After(store.StartedAt):
		right = pal.Ink(theme.RoleAccent, "●") + " " + pal.Ink(theme.RoleQuiet, "up "+FormatShortElapsed(now.Sub(store.StartedAt))) + " "
	default:
		right = pal.Ink(theme.RoleAccent, "●") + " " + pal.Ink(theme.RoleQuiet, "online") + " "
	}
	return joinLeftRight(left, right, width)
}

func (r *RailModel) renderRow(idx int, it railItem, store *Store, pal *theme.Palette, width int, focused bool, now time.Time) string {
	switch it.kind {
	case railSectionHeader:
		arrow := "▾"
		if store.WorkspacesSectionCollapsed {
			arrow = "▸"
		}
		left := " " + pal.Ink(theme.RoleQuiet, arrow) + " " + pal.Ink(theme.RoleStrong, it.label)
		right := pal.Ink(theme.RoleQuiet, strconv.Itoa(len(store.Workspaces))) + " "
		row := joinLeftRight(left, right, width)
		if focused && idx == r.cursor {
			return pal.PaintSelectedRow(row, true)
		}
		return row

	case railWorkspaceRow:
		ws := store.WorkspaceByID(it.workspaceID)
		expanded := it.workspaceID == store.ExpandedWorkspaceID
		isSelected := focused && idx == r.cursor

		var right string
		if expanded {
			var parts []string
			if it.workspaceID == store.FocusedWorkspaceID {
				if n := store.ChangedFileCount(); n > 0 {
					parts = append(parts, pal.Ink(theme.RoleQuiet, fmt.Sprintf("±%d", n)))
				}
			}
			if !r.plusSelectedOnly || isSelected {
				parts = append(parts, pal.Ink(theme.RoleAccent, "+"))
			}
			if len(parts) > 0 {
				right = strings.Join(parts, " ") + " "
			}
		} else {
			if badge := workspaceAttentionBadge(store, ws, pal, now); badge != "" {
				right = badge + " "
			} else if isSelected && !r.plusSelectedOnly {
				right = pal.Ink(theme.RoleAccent, "+") + " "
			}
		}

		rightW := text.Width(right)
		nameRoom := max(1, width-rightW-4) // " ▾ " (3) + 1 gap
		name := text.Truncate(text.OneLine(it.label), nameRoom)
		var left string
		if expanded {
			left = " " + pal.Ink(theme.RoleQuiet, "▾") + " " + pal.Ink(theme.RoleStrong, name)
		} else {
			left = " " + pal.Ink(theme.RoleQuiet, "▸") + " " + pal.Ink(theme.RoleQuiet, name)
		}
		row := joinLeftRight(left, right, width)
		if isSelected {
			return pal.PaintSelectedRow(row, true)
		}
		return row

	case railThreadRow:
		info := store.Threads[it.threadID]
		isActive := it.threadID == store.ActiveThreadID
		isCursor := idx == r.cursor
		att := store.ThreadAttention(it.threadID)
		glyph := threadAttentionGlyph(info, att, pal)

		var badge string
		if att == AttentionRunning && !isActive {
			if d := store.ThreadElapsed(it.threadID, now); d >= time.Second {
				badge = pal.Ink(theme.RoleQuiet, FormatShortElapsed(d)) + " "
			}
		} else if att == AttentionInput {
			badge = pal.Ink(theme.RoleWarning, "input") + " "
		} else if att == AttentionUnread {
			badge = pal.Ink(theme.RoleSuccess, "new") + " "
		}

		prefix := "   "
		if isActive && !pal.Fills {
			prefix = " " + pal.Ink(theme.RoleAccent, "›") + " "
		}
		badgeW := text.Width(badge)
		titleRoom := max(1, width-6-badgeW) // prefix(3) + glyph(1) + space(1) + right margin(1)
		title := text.Truncate(it.label, titleRoom)
		switch {
		case isActive:
			title = pal.Ink(theme.RoleStrong, title)
		case (focused && isCursor) || att == AttentionUnread || att == AttentionInput:
			title = pal.Ink(theme.RoleNormal, title)
		default:
			title = pal.Ink(theme.RoleQuiet, title)
		}
		row := joinLeftRight(prefix+glyph+" "+title, badge, width)
		switch {
		case focused && isCursor:
			return pal.PaintSelectedRow(row, true)
		case isActive:
			return pal.PaintSelectedRow(row, false)
		default:
			return row
		}

	case railMoreThreadsRow:
		label := text.Truncate(it.label, max(1, width-5))
		row := text.Fit("   "+pal.Ink(theme.RoleQuiet, label), width)
		if focused && idx == r.cursor {
			return pal.PaintSelectedRow(row, true)
		}
		return row

	case railEmptyHint:
		hint := text.Truncate(it.label, max(1, width-4))
		return text.Fit("   "+pal.Ink(theme.RoleQuiet, hint), width)
	}
	return text.Spaces(width)
}

func workspaceAttentionBadge(store *Store, ws *Workspace, pal *theme.Palette, now time.Time) string {
	att, elapsed := store.WorkspaceAttention(ws, now)
	switch att {
	case AttentionInput:
		return pal.Ink(theme.RoleWarning, "⏎ input")
	case AttentionRunning:
		if elapsed >= time.Second {
			return pal.Ink(theme.RoleWarning, "◐ "+FormatShortElapsed(elapsed))
		}
		return pal.Ink(theme.RoleWarning, "◐")
	case AttentionUnread:
		return pal.Ink(theme.RoleSuccess, "✓ new")
	default:
		return ""
	}
}

func threadAttentionGlyph(info *ThreadInfo, att AttentionKind, pal *theme.Palette) string {
	switch att {
	case AttentionInput:
		if info != nil && info.Status == "failed" {
			return pal.Ink(theme.RoleError, "✗")
		}
		return pal.Ink(theme.RoleWarning, "⏎")
	case AttentionRunning:
		return pal.Ink(theme.RoleWarning, "◐")
	case AttentionUnread:
		return pal.Ink(theme.RoleSuccess, "✓")
	}
	if info == nil {
		return pal.Ink(theme.RoleQuiet, "○")
	}
	switch info.Status {
	case "done":
		return pal.Ink(theme.RoleSuccess, "✓")
	case "failed":
		return pal.Ink(theme.RoleError, "✗")
	default:
		return pal.Ink(theme.RoleQuiet, "○")
	}
}

func joinLeftRight(left, right string, width int) string {
	if width <= 0 {
		return ""
	}
	rw := text.Width(right)
	if rw >= width {
		return text.Fit(right, width)
	}
	maxLeft := width - rw
	lw := text.Width(left)
	if lw > maxLeft {
		left = text.Truncate(left, maxLeft)
		lw = text.Width(left)
	}
	gap := max(0, width-lw-rw)
	return left + text.Spaces(gap) + right
}

var _ = slices.Contains[[]sdk.ID, sdk.ID]
