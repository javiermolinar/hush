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
	railSubheader
	railWorkspaceRow
	railThreadRow
	railMoreThreadsRow
	railEmptyHint
	railPlansHeader
	railPlanRow
	railPlanPendingRow
	railPlanClosedRow
	railAgentsHeader
	railAgentRow
	railAgentSubRow
)

type railItem struct {
	kind        railItemKind
	workspaceID string
	threadID    sdk.ID
	planID      string
	workerID    sdk.ID
	label       string
	rightLabel  string
	hiddenCount int
	running     bool
}

func (it railItem) selectable() bool {
	switch it.kind {
	case railSectionHeader,
		railWorkspaceRow,
		railThreadRow,
		railMoreThreadsRow,
		railPlansHeader,
		railPlanRow,
		railPlanPendingRow,
		railPlanClosedRow,
		railAgentsHeader,
		railAgentRow:
		return true
	default:
		return false
	}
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
	case railPlansHeader:
		return "sec:plans"
	case railPlanRow:
		return "plan:" + it.planID
	case railPlanPendingRow:
		return "plan:pending"
	case railPlanClosedRow:
		return "plan:closed"
	case railAgentsHeader:
		return "sec:agents"
	case railAgentRow:
		return "agent:" + string(it.workerID)
	default:
		return ""
	}
}

type railSection struct {
	headerIdx int
	bodyStart int
	bodyEnd   int
	scroll    int
	allocH    int
	startY    int
	endY      int
}

type railCacheKey struct {
	width              int
	height             int
	focused            bool
	drawer             bool
	themeRev           uint64
	syncRev            uint64
	cursor             int
	scroll0            int
	scroll1            int
	scroll2            int
	plusSelectedOnly   bool
	activePlanID       string
	activeAgentID      sdk.ID
	filterActive       bool
	filterQuery        string
	connected          bool
	uptimeLabel        string
	activeThreadID     sdk.ID
	expandedWS         string
	focusedWS          string
	wsCollapsed        bool
	plansExpanded      bool
	agentsExpanded     bool
	wsCount            int
	changedFiles       int
	plansOpen          int
	plansRunning       int
	plansClosed        int
	liveAgents         int
	subagentCount      int
	attInput           int
	attRunning         int
	attUnread          int
	runningNowSec      int64
}

// RailModel owns the single flat-cursor left rail across WORKSPACES, PLANS, and AGENTS.
// Each section has a pinned header and independent vertical viewport so a long list of
// workspaces can never push PLANS or AGENTS off-screen.
type RailModel struct {
	keys             RailKeys
	items            []railItem
	sections         [3]railSection
	renderedRows     []int
	cursor           int
	scroll           int // mirrors sections[0].scroll for WORKSPACES
	lastBodyH        int
	plusSelectedOnly bool
	activePlanID     string
	activeAgentID    sdk.ID
	filterActive     bool
	filterQuery      string

	syncRev        uint64
	cacheKey       railCacheKey
	cachedLines    []string
	cacheValid     bool
}

func NewRailModel(keys RailKeys) RailModel {
	return RailModel{keys: keys}
}

func (r *RailModel) SetPlusSelectedOnly(v bool) {
	r.plusSelectedOnly = v
}

func (r *RailModel) SetActiveOverlay(planID string, agentID sdk.ID) {
	r.activePlanID = planID
	r.activeAgentID = agentID
}

func (r *RailModel) FilterQuery() string { return r.filterQuery }

func (r *RailModel) ClearFilter(store *Store) {
	if r.filterActive || r.filterQuery != "" {
		r.filterActive = false
		r.filterQuery = ""
		r.Sync(store)
	}
}

func (r *RailModel) matchesFilter(hay string) bool {
	q := strings.ToLower(strings.TrimSpace(r.filterQuery))
	if q == "" {
		return true
	}
	return strings.Contains(strings.ToLower(hay), q)
}

// visibleThreadsForWorkspace returns the threads shown under an expanded workspace.
func visibleThreadsForWorkspace(store *Store, ws *Workspace) (shown []sdk.ID, hidden int) {
	if ws == nil || len(ws.Threads) == 0 {
		return nil, 0
	}
	if store.ShowAllThreadsWorkspace[ws.ID] || len(ws.Threads) <= defaultVisibleThreads {
		return ws.Threads, 0
	}

	selected := make(map[sdk.ID]bool, defaultVisibleThreads+2)
	for _, id := range ws.Threads {
		if id == store.ActiveThreadID || store.ThreadAttention(id) != AttentionIdle {
			selected[id] = true
		}
	}
	for _, id := range ws.Threads {
		if len(selected) >= defaultVisibleThreads {
			break
		}
		selected[id] = true
	}
	shown = make([]sdk.ID, 0, len(selected))
	for _, id := range ws.Threads {
		if selected[id] {
			shown = append(shown, id)
		}
	}
	return shown, len(ws.Threads) - len(shown)
}

// Sync rebuilds the flat row list from the store while preserving cursor identity
// and scrolling the cursor into view.
func (r *RailModel) Sync(store *Store) {
	r.sync(store, true)
}

// SyncPreserveScroll rebuilds the flat row list from background updates while
// preserving the user's current wheel scroll position instead of snapping back.
func (r *RailModel) SyncPreserveScroll(store *Store) {
	r.sync(store, false)
}

func (r *RailModel) sync(store *Store, scrollToCursor bool) {
	prevKey := ""
	if r.cursor >= 0 && r.cursor < len(r.items) {
		prevKey = r.items[r.cursor].key()
	}

	items := make([]railItem, 0, 8+len(store.Workspaces)*2+defaultVisibleThreads)

	// 1. WORKSPACES section (always open by default).
	filtering := strings.TrimSpace(r.filterQuery) != ""
	var sec [3]railSection
	for i := range sec {
		sec[i].scroll = r.sections[i].scroll
		sec[i].allocH = r.sections[i].allocH
	}
	sec[0].headerIdx = len(items)
	items = append(items, railItem{kind: railSectionHeader, label: "WORKSPACES"})
	sec[0].bodyStart = len(items)
	if !store.WorkspacesSectionCollapsed || filtering {
		for _, ws := range store.Workspaces {
			wsMatches := r.matchesFilter(ws.Name)
			var matchingThreads []sdk.ID
			if filtering {
				for _, id := range ws.Threads {
					if wsMatches || r.matchesFilter(ThreadDisplayTitle(store.Threads[id])) {
						matchingThreads = append(matchingThreads, id)
					}
				}
				if !wsMatches && len(matchingThreads) == 0 {
					continue
				}
			}
			items = append(items, railItem{
				kind:        railWorkspaceRow,
				workspaceID: ws.ID,
				label:       ws.Name,
			})
			if filtering {
				for _, id := range matchingThreads {
					items = append(items, railItem{
						kind:        railThreadRow,
						workspaceID: ws.ID,
						threadID:    id,
						label:       ThreadDisplayTitle(store.Threads[id]),
					})
				}
				continue
			}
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

	sec[0].bodyEnd = len(items)

	// 2. PLANS section (collapsed by default).
	plans := store.RailPlans()
	sec[1].headerIdx = len(items)
	items = append(items, railItem{kind: railPlansHeader, label: "PLANS"})
	sec[1].bodyStart = len(items)
	if store.PlansSectionExpanded || filtering {
		hasThis := len(plans.ThisRunning) > 0 || len(plans.ThisPartial) > 0 || plans.ThisPending > 0
		if hasThis {
			wsLabel := store.ActiveWorkspaceName()
			if wsLabel == "" {
				wsLabel = "workspace"
			}
			thisStart := len(items)
			if !filtering {
				items = append(items, railItem{kind: railSubheader, label: wsLabel})
			}
			for _, p := range plans.ThisRunning {
				if filtering && !r.matchesFilter(p.Title+" "+wsLabel) {
					continue
				}
				items = append(items, railItem{
					kind:       railPlanRow,
					planID:     p.ID,
					label:      text.OneLine(p.Title),
					rightLabel: fmt.Sprintf("%d/%d", p.Done, p.Total),
					running:    true,
				})
			}
			for _, p := range plans.ThisPartial {
				if filtering && !r.matchesFilter(p.Title+" "+wsLabel) {
					continue
				}
				items = append(items, railItem{
					kind:       railPlanRow,
					planID:     p.ID,
					label:      text.OneLine(p.Title),
					rightLabel: fmt.Sprintf("%d/%d", p.Done, p.Total),
				})
			}
			if plans.ThisPending > 0 && !filtering {
				items = append(items, railItem{
					kind:        railPlanPendingRow,
					label:       fmt.Sprintf("+%d pending", plans.ThisPending),
					hiddenCount: plans.ThisPending,
				})
			}
			_ = thisStart
		}
		if len(plans.OtherRunning) > 0 {
			if !filtering {
				items = append(items, railItem{kind: railSubheader, label: "other · running"})
			}
			for _, p := range plans.OtherRunning {
				wsName := store.PlanWorkspaceLabel(p.Workspace)
				if filtering && !r.matchesFilter(p.Title+" "+wsName) {
					continue
				}
				items = append(items, railItem{
					kind:       railPlanRow,
					planID:     p.ID,
					label:      text.OneLine(p.Title),
					rightLabel: wsName,
					running:    true,
				})
			}
		}
		if plans.OtherOpenCount > 0 && !filtering {
			items = append(items, railItem{
				kind:        railPlanPendingRow,
				label:       fmt.Sprintf("+%d other open", plans.OtherOpenCount),
				hiddenCount: plans.OtherOpenCount,
			})
		}
		if !filtering && !hasThis && len(plans.OtherRunning) == 0 && plans.OtherOpenCount == 0 && plans.ClosedCount == 0 {
			items = append(items, railItem{kind: railEmptyHint, label: "no open plans"})
		}
		if plans.ClosedCount > 0 && !filtering {
			items = append(items, railItem{
				kind:        railPlanClosedRow,
				label:       fmt.Sprintf("%d closed · ctrl+p", plans.ClosedCount),
				hiddenCount: plans.ClosedCount,
			})
		}
	}

	sec[1].bodyEnd = len(items)

	// 3. AGENTS section (collapsed by default).
	sec[2].headerIdx = len(items)
	items = append(items, railItem{kind: railAgentsHeader, label: "AGENTS"})
	sec[2].bodyStart = len(items)
	if store.AgentsSectionExpanded || filtering {
		agents := store.AllKnownSubagents()
		if len(agents) == 0 && !filtering {
			items = append(items, railItem{kind: railEmptyHint, label: "no active agents"})
		} else {
			for _, a := range agents {
				if filtering && !r.matchesFilter(a.Worker.Title+" "+a.WorkspaceName+" "+a.ThreadTitle) {
					continue
				}
				items = append(items, railItem{
					kind:     railAgentRow,
					workerID: a.Worker.ID,
					threadID: a.ThreadID,
					label:    text.OneLine(a.Worker.Title),
					running:  a.Worker.Active(),
				})
				sub := a.WorkspaceName
				if a.ThreadTitle != "" {
					if sub != "" {
						sub += " · "
					}
					sub += a.ThreadTitle
				}
				if sub != "" {
					items = append(items, railItem{
						kind:     railAgentSubRow,
						workerID: a.Worker.ID,
						label:    sub,
					})
				}
			}
		}
	}

	sec[2].bodyEnd = len(items)
	r.sections = sec
	r.items = items
	r.syncRev++
	r.cacheValid = false

	finish := func() {
		if scrollToCursor {
			r.ensureVisible(r.lastBodyH)
		} else {
			r.clampScroll(r.lastBodyH)
		}
	}

	// Restore cursor to same item, else active thread, else first selectable row.
	if prevKey != "" {
		for i, it := range r.items {
			if it.selectable() && it.key() == prevKey {
				r.cursor = i
				finish()
				return
			}
		}
	}
	if store.ActiveThreadID.Valid() {
		for i, it := range r.items {
			if it.kind == railThreadRow && it.threadID == store.ActiveThreadID {
				r.cursor = i
				finish()
				return
			}
		}
	}
	r.cursor = r.firstSelectable()
	finish()
}

// FocusByKey places the rail cursor back onto the exact row key (e.g. after Esc from Plan view).
func (r *RailModel) FocusByKey(targetKey string) {
	if targetKey == "" {
		return
	}
	for i, it := range r.items {
		if it.selectable() && it.key() == targetKey {
			r.cursor = i
			r.ensureVisible(r.lastBodyH)
			return
		}
	}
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

// ScrollBy scrolls the active section viewport by delta rows.
func (r *RailModel) ScrollBy(delta int) {
	r.ScrollByAt(delta, -1)
}

// ScrollByAt scrolls the section containing screen row mouseY (used for mouse wheel),
// falling back to the section owning the cursor or WORKSPACES when mouseY < 0.
func (r *RailModel) ScrollByAt(delta, mouseY int) {
	secIdx := -1
	if mouseY >= 0 {
		for i, s := range r.sections {
			if mouseY >= s.startY && mouseY < s.endY {
				secIdx = i
				break
			}
		}
	}
	if secIdx < 0 {
		secIdx = r.sectionForItem(r.cursor)
	}
	if secIdx < 0 {
		secIdx = 0
	}
	s := &r.sections[secIdx]
	bodyLen := s.bodyEnd - s.bodyStart
	if s.allocH <= 0 || bodyLen <= s.allocH {
		s.scroll = 0
		r.scroll = r.sections[0].scroll
		return
	}
	maxScroll := max(0, bodyLen-s.allocH)
	s.scroll = max(0, min(s.scroll+delta, maxScroll))
	r.scroll = r.sections[0].scroll
}

// HandleClick processes a left mouse click at (x, y) inside the rail column,
// hit-testing the exact rendered row map so independently scrolled sections match.
func (r *RailModel) HandleClick(x, y, width int, store *Store) tea.Cmd {
	if msg := r.handleClickIntent(x, y, width, store); msg != nil {
		return func() tea.Msg { return msg }
	}
	return nil
}

func (r *RailModel) handleClickIntent(x, y, width int, store *Store) tea.Msg {
	if y < railHeaderRows {
		return nil
	}
	idx := -1
	if y < len(r.renderedRows) {
		idx = r.renderedRows[y]
	} else {
		// Fallback before first ViewLines render.
		cand := y - railHeaderRows
		if cand >= 0 && cand < len(r.items) {
			idx = cand
		}
	}
	if idx < 0 || idx >= len(r.items) {
		return nil
	}
	it := r.items[idx]
	if !it.selectable() {
		return nil
	}
	r.cursor = idx
	return r.activateIntent(it, x, width, true, store)
}

func (r *RailModel) activateIntent(it railItem, clickX, width int, isClick bool, store *Store) tea.Msg {
	switch it.kind {
	case railSectionHeader:
		return ToggleWorkspacesSectionMsg{}
	case railPlansHeader:
		return TogglePlansSectionMsg{}
	case railAgentsHeader:
		return ToggleAgentsSectionMsg{}
	case railWorkspaceRow:
		if isClick && it.workspaceID == store.ExpandedWorkspaceID {
			plusShown := !r.plusSelectedOnly
			if plusShown && clickX >= width-3 {
				ws := store.WorkspaceByID(it.workspaceID)
				cwd := ""
				if ws != nil {
					cwd = ws.CWD
				}
				return CreateThreadMsg{WorkspaceID: it.workspaceID, CWD: cwd}
			}
			// Clicking the "±N" badge on the focused expanded workspace opens /diff.
			if it.workspaceID == store.FocusedWorkspaceID {
				if n := store.ChangedFileCount(); n > 0 {
					badgeW := text.Width(fmt.Sprintf("±%d", n))
					badgeEnd := width - 1
					if plusShown {
						badgeEnd = width - 3 // before " + "
					}
					badgeStart := badgeEnd - badgeW
					if clickX >= badgeStart && clickX < badgeEnd {
						return RunPaletteActionMsg{ActionID: "diff"}
					}
				}
			}
		}
		expanded := store.ExpandedWorkspaceID != it.workspaceID
		return ExpandWorkspaceMsg{WorkspaceID: it.workspaceID, Expanded: expanded}
	case railThreadRow:
		return SwitchThreadMsg{ThreadID: it.threadID}
	case railMoreThreadsRow:
		return ToggleShowAllThreadsMsg{WorkspaceID: it.workspaceID}
	case railPlanRow:
		return OpenPlanMsg{PlanID: it.planID, FromRailKey: it.key()}
	case railPlanPendingRow, railPlanClosedRow:
		return OpenPlansListMsg{FromRailKey: it.key()}
	case railAgentRow:
		return OpenAgentLogMsg{WorkerID: it.workerID, ThreadID: it.threadID, FromRailKey: it.key()}
	}
	return nil
}

func (r RailModel) Update(msg tea.Msg, store *Store) (RailModel, tea.Cmd) {
	next, intent := r.updateIntent(msg, store)
	if intent == nil {
		return next, nil
	}
	return next, func() tea.Msg { return intent }
}

func (r RailModel) updateIntent(msg tea.Msg, store *Store) (RailModel, tea.Msg) {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return r, nil
	}
	if r.filterActive {
		switch k.String() {
		case "esc":
			r.ClearFilter(store)
			return r, nil
		case "enter":
			if r.cursor >= 0 && r.cursor < len(r.items) {
				intent := r.activateIntent(r.items[r.cursor], 0, 0, false, store)
				r.ClearFilter(store)
				return r, intent
			}
			r.ClearFilter(store)
			return r, nil
		case "up":
			r.move(-1)
			return r, nil
		case "down":
			r.move(1)
			return r, nil
		case "backspace", "ctrl+h":
			if len(r.filterQuery) > 0 {
				runes := []rune(r.filterQuery)
				r.filterQuery = string(runes[:len(runes)-1])
				r.Sync(store)
			} else {
				r.filterActive = false
			}
			return r, nil
		default:
			if k.Text != "" && !strings.ContainsAny(k.Text, "\r\n\t") {
				r.filterQuery += k.Text
				r.Sync(store)
				return r, nil
			}
		}
		return r, nil
	}

	switch {
	case key.Matches(k, r.keys.Filter):
		r.filterActive = true
		r.filterQuery = ""
		return r, nil
	case key.Matches(k, r.keys.Back):
		if r.filterQuery != "" {
			r.ClearFilter(store)
			return r, nil
		}
		return r, FocusComposerMsg{}
	case key.Matches(k, r.keys.Help):
		return r, ToggleHelpMsg{}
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
			switch it.kind {
			case railSectionHeader:
				if store.WorkspacesSectionCollapsed {
					return r, ToggleWorkspacesSectionMsg{}
				}
				return r, nil
			case railPlansHeader:
				if !store.PlansSectionExpanded {
					return r, TogglePlansSectionMsg{}
				}
				return r, nil
			case railAgentsHeader:
				if !store.AgentsSectionExpanded {
					return r, ToggleAgentsSectionMsg{}
				}
				return r, nil
			case railMoreThreadsRow:
				return r, ToggleShowAllThreadsMsg{WorkspaceID: it.workspaceID}
			case railWorkspaceRow:
				if store.ExpandedWorkspaceID != it.workspaceID {
					return r, ExpandWorkspaceMsg{WorkspaceID: it.workspaceID, Expanded: true}
				}
				return r, nil
			}
		}
		return r, nil
	case key.Matches(k, r.keys.Collapse):
		if r.cursor >= 0 && r.cursor < len(r.items) {
			it := r.items[r.cursor]
			switch it.kind {
			case railSectionHeader:
				if !store.WorkspacesSectionCollapsed {
					return r, ToggleWorkspacesSectionMsg{}
				}
			case railPlansHeader:
				if store.PlansSectionExpanded {
					return r, TogglePlansSectionMsg{}
				}
			case railAgentsHeader:
				if store.AgentsSectionExpanded {
					return r, ToggleAgentsSectionMsg{}
				}
			case railPlanRow, railPlanPendingRow, railPlanClosedRow:
				for i := r.cursor - 1; i >= 0; i-- {
					if r.items[i].kind == railPlansHeader {
						r.cursor = i
						r.ensureVisible(r.lastBodyH)
						break
					}
				}
			case railAgentRow:
				for i := r.cursor - 1; i >= 0; i-- {
					if r.items[i].kind == railAgentsHeader {
						r.cursor = i
						r.ensureVisible(r.lastBodyH)
						break
					}
				}
			case railThreadRow, railMoreThreadsRow:
				for i := r.cursor - 1; i >= 0; i-- {
					if r.items[i].kind == railWorkspaceRow && r.items[i].workspaceID == it.workspaceID {
						r.cursor = i
						r.ensureVisible(r.lastBodyH)
						break
					}
				}
			case railWorkspaceRow:
				if store.ExpandedWorkspaceID == it.workspaceID {
					return r, ExpandWorkspaceMsg{WorkspaceID: it.workspaceID, Expanded: false}
				}
			}
		}
		return r, nil
	case key.Matches(k, r.keys.Open):
		if r.cursor < 0 || r.cursor >= len(r.items) {
			return r, nil
		}
		return r, r.activateIntent(r.items[r.cursor], 0, 0, false, store)
	case key.Matches(k, r.keys.NewThread):
		if ws := r.SelectedWorkspace(store); ws != nil {
			return r, CreateThreadMsg{WorkspaceID: ws.ID, CWD: ws.CWD}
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

func (r *RailModel) sectionForItem(idx int) int {
	if idx < 0 {
		return -1
	}
	for i, s := range r.sections {
		if idx == s.headerIdx || (idx >= s.bodyStart && idx < s.bodyEnd) {
			return i
		}
	}
	return -1
}

// allocateSectionHeights reserves all 3 section headers + 2 dividers (5 rows)
// and distributes the remaining rows across open section bodies so WORKSPACES,
// PLANS, and AGENTS headers can never be pushed off-screen.
func (r *RailModel) allocateSectionHeights(bodyHeight int) [3]int {
	var alloc [3]int
	const pinnedChrome = 5 // WORKSPACES hdr (1) + div & PLANS hdr (2) + div & AGENTS hdr (2)
	budget := max(0, bodyHeight-pinnedChrome)
	if budget == 0 {
		return alloc
	}
	var want [3]int
	totalWant := 0
	for i, s := range r.sections {
		want[i] = max(0, s.bodyEnd-s.bodyStart)
		totalWant += want[i]
	}
	if totalWant <= budget {
		return want
	}
	// Reserve at least 1 row for WORKSPACES when open, then cap AGENTS (25%)
	// and PLANS (38%) without exceeding budget, and redistribute any surplus.
	rem := budget
	if want[0] > 0 && rem > 0 {
		alloc[0] = 1
		rem--
	}
	if want[2] > 0 && rem > 0 {
		capA := min(rem, max(1, min(2, budget*25/100)))
		if budget*25/100 > capA {
			capA = min(rem, budget*25/100)
		}
		alloc[2] = min(want[2], capA)
		rem -= alloc[2]
	}
	if want[1] > 0 && rem > 0 {
		capP := min(rem, max(1, budget*38/100))
		alloc[1] = min(want[1], capP)
		rem -= alloc[1]
	}
	for _, i := range []int{0, 1, 2} {
		if rem <= 0 {
			break
		}
		need := want[i] - alloc[i]
		if need > 0 {
			give := min(need, rem)
			alloc[i] += give
			rem -= give
		}
	}
	return alloc
}

func (r *RailModel) buildCacheKey(store *Store, pal *theme.Palette, width, height int, focused, drawer bool, now time.Time) railCacheKey {
	var themeRev uint64
	if pal != nil {
		themeRev = pal.Revision
	}
	uptimeLabel := ""
	if !drawer && store.Connected && !store.StartedAt.IsZero() && now.After(store.StartedAt) {
		uptimeLabel = FormatShortElapsed(now.Sub(store.StartedAt))
	}
	plans := store.RailPlans()
	liveAgents := store.LiveSubagentCount()
	attIn, attRun, attUnread := store.AttentionCounts()
	var runningSec int64
	if attRun > 0 || liveAgents > 0 {
		runningSec = now.Unix()
	}
	return railCacheKey{
		width:            width,
		height:           height,
		focused:          focused,
		drawer:           drawer,
		themeRev:         themeRev,
		syncRev:          r.syncRev,
		cursor:           r.cursor,
		scroll0:          r.sections[0].scroll,
		scroll1:          r.sections[1].scroll,
		scroll2:          r.sections[2].scroll,
		plusSelectedOnly: r.plusSelectedOnly,
		activePlanID:     r.activePlanID,
		activeAgentID:    r.activeAgentID,
		filterActive:     r.filterActive,
		filterQuery:      r.filterQuery,
		connected:        store.Connected,
		uptimeLabel:      uptimeLabel,
		activeThreadID:   store.ActiveThreadID,
		expandedWS:       store.ExpandedWorkspaceID,
		focusedWS:        store.FocusedWorkspaceID,
		wsCollapsed:      store.WorkspacesSectionCollapsed,
		plansExpanded:    store.PlansSectionExpanded,
		agentsExpanded:   store.AgentsSectionExpanded,
		wsCount:          len(store.Workspaces),
		changedFiles:     store.ChangedFileCount(),
		plansOpen:        plans.OpenCount,
		plansRunning:     plans.RunningCount,
		plansClosed:      plans.ClosedCount,
		liveAgents:       liveAgents,
		subagentCount:    len(store.Subagents),
		attInput:         attIn,
		attRunning:       attRun,
		attUnread:        attUnread,
		runningNowSec:    runningSec,
	}
}

// ViewLines renders the rail as exactly height single-line rows of width cells.
// WORKSPACES, PLANS, and AGENTS headers are always visible; each section's body
// scrolls independently within its allocated height budget.
func (r *RailModel) ViewLines(store *Store, pal *theme.Palette, width, height int, focused bool, drawer bool, now time.Time) []string {
	if width <= 0 || height <= 0 {
		return nil
	}
	ck := r.buildCacheKey(store, pal, width, height, focused, drawer, now)
	if r.cacheValid && r.cacheKey == ck && len(r.cachedLines) == height {
		return r.cachedLines
	}

	out := make([]string, 0, height)
	rowMap := make([]int, 0, height)
	appendRow := func(line string, itemIdx int) {
		if len(out) < height {
			out = append(out, line)
			rowMap = append(rowMap, itemIdx)
		}
	}

	appendRow(r.renderBrand(store, pal, width, drawer, now), -1)
	if height == 1 {
		r.renderedRows = rowMap
		r.cachedLines = out
		r.cacheKey = ck
		r.cacheValid = true
		return out
	}

	divider := pal.Ink(theme.RoleQuiet, strings.Repeat("─", width))
	appendRow(divider, -1)
	bodyHeight := height - railHeaderRows
	r.lastBodyH = bodyHeight
	if bodyHeight <= 0 {
		r.renderedRows = rowMap
		r.cachedLines = out
		r.cacheKey = ck
		r.cacheValid = true
		return out
	}

	alloc := r.allocateSectionHeights(bodyHeight)
	for i := range r.sections {
		r.sections[i].allocH = alloc[i]
	}
	r.clampScrollAllocated()

	for secIdx := range r.sections {
		s := &r.sections[secIdx]
		if secIdx > 0 && bodyHeight >= 5 {
			appendRow(divider, -1)
		}
		s.startY = len(out)
		if s.headerIdx >= 0 && s.headerIdx < len(r.items) {
			appendRow(r.renderRow(s.headerIdx, r.items[s.headerIdx], store, pal, width, focused, now), s.headerIdx)
		}
		bodyLen := max(0, s.bodyEnd-s.bodyStart)
		vis := min(s.allocH, bodyLen)
		for row := 0; row < vis; row++ {
			idx := s.bodyStart + s.scroll + row
			if idx >= s.bodyEnd || idx >= len(r.items) {
				break
			}
			appendRow(r.renderRow(idx, r.items[idx], store, pal, width, focused, now), idx)
		}
		s.endY = len(out)
	}

	blank := text.Spaces(width)
	for len(out) < height {
		appendRow(blank, -1)
	}
	r.renderedRows = rowMap
	r.cachedLines = out[:height]
	r.cacheKey = r.buildCacheKey(store, pal, width, height, focused, drawer, now)
	r.cacheValid = true
	return r.cachedLines
}

func (r *RailModel) clampScroll(bodyHeight int) {
	if bodyHeight > 0 {
		alloc := r.allocateSectionHeights(bodyHeight)
		for i := range r.sections {
			r.sections[i].allocH = alloc[i]
		}
	}
	r.clampScrollAllocated()
}

func (r *RailModel) clampScrollAllocated() {
	for i := range r.sections {
		s := &r.sections[i]
		bodyLen := max(0, s.bodyEnd-s.bodyStart)
		if s.allocH <= 0 || bodyLen <= s.allocH {
			s.scroll = 0
			continue
		}
		maxScroll := max(0, bodyLen-s.allocH)
		s.scroll = max(0, min(s.scroll, maxScroll))
	}
	r.scroll = r.sections[0].scroll
}

func (r *RailModel) ensureVisible(bodyHeight int) {
	if bodyHeight > 0 {
		alloc := r.allocateSectionHeights(bodyHeight)
		for i := range r.sections {
			r.sections[i].allocH = alloc[i]
		}
	}
	if secIdx := r.sectionForItem(r.cursor); secIdx >= 0 {
		s := &r.sections[secIdx]
		if r.cursor >= s.bodyStart && r.cursor < s.bodyEnd && s.allocH > 0 {
			rel := r.cursor - s.bodyStart
			if rel < s.scroll {
				s.scroll = rel
			}
			if rel >= s.scroll+s.allocH {
				s.scroll = rel - s.allocH + 1
			}
		}
	}
	r.clampScrollAllocated()
}

func (r *RailModel) renderBrand(store *Store, pal *theme.Palette, width int, drawer bool, now time.Time) string {
	if r.filterActive || r.filterQuery != "" {
		q := text.Truncate(text.OneLine(r.filterQuery), max(1, width-6))
		left := " " + pal.Ink(theme.RoleAccent, "/") + " " + pal.Ink(theme.RoleStrong, q)
		right := pal.Ink(theme.RoleQuiet, "esc") + " "
		return joinLeftRight(left, right, width)
	}
	left := " " + pal.Ink(theme.RoleStrong, "HUSH")
	if drawer {
		right := pal.Ink(theme.RoleQuiet, "esc close") + " "
		return joinLeftRight(left, right, width)
	}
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
	isSelected := focused && idx == r.cursor

	switch it.kind {
	case railSubheader:
		return text.Fit("   "+pal.Ink(theme.RoleQuiet, text.Truncate(it.label, max(1, width-4))), width)

	case railSectionHeader:
		arrow := "▾"
		if store.WorkspacesSectionCollapsed {
			arrow = "▸"
		}
		left := " " + pal.Ink(theme.RoleQuiet, arrow) + " " + pal.Ink(theme.RoleStrong, it.label)
		right := pal.Ink(theme.RoleQuiet, strconv.Itoa(len(store.Workspaces))) + " "
		row := joinLeftRight(left, right, width)
		if isSelected {
			return pal.PaintSelectedRow(row, true)
		}
		return row

	case railWorkspaceRow:
		ws := store.WorkspaceByID(it.workspaceID)
		expanded := it.workspaceID == store.ExpandedWorkspaceID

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
		nameRoom := max(1, width-rightW-4)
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
		isActive := it.threadID == store.ActiveThreadID && r.activePlanID == "" && !r.activeAgentID.Valid()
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
		titleRoom := max(1, width-6-badgeW)
		title := text.Truncate(it.label, titleRoom)
		switch {
		case isActive:
			title = pal.Ink(theme.RoleStrong, title)
		case isSelected || att == AttentionUnread || att == AttentionInput:
			title = pal.Ink(theme.RoleNormal, title)
		default:
			title = pal.Ink(theme.RoleQuiet, title)
		}
		row := joinLeftRight(prefix+glyph+" "+title, badge, width)
		switch {
		case isSelected:
			return pal.PaintSelectedRow(row, true)
		case isActive:
			return pal.PaintSelectedRow(row, false)
		default:
			return row
		}

	case railMoreThreadsRow:
		label := text.Truncate(it.label, max(1, width-5))
		row := text.Fit("   "+pal.Ink(theme.RoleQuiet, label), width)
		if isSelected {
			return pal.PaintSelectedRow(row, true)
		}
		return row

	case railPlansHeader:
		arrow := "▸"
		if store.PlansSectionExpanded {
			arrow = "▾"
		}
		plans := store.RailPlans()
		var right string
		switch {
		case plans.RunningCount > 0:
			right = pal.Ink(theme.RoleWarning, fmt.Sprintf("◐ %d", plans.RunningCount)) +
				pal.Ink(theme.RoleQuiet, fmt.Sprintf(" · %d open", plans.OpenCount)) + " "
		case plans.OpenCount > 0:
			right = pal.Ink(theme.RoleQuiet, fmt.Sprintf("%d open", plans.OpenCount)) + " "
		case plans.ClosedCount > 0:
			right = pal.Ink(theme.RoleQuiet, fmt.Sprintf("%d closed", plans.ClosedCount)) + " "
		}
		left := " " + pal.Ink(theme.RoleQuiet, arrow) + " " + pal.Ink(theme.RoleStrong, it.label)
		row := joinLeftRight(left, right, width)
		if isSelected {
			return pal.PaintSelectedRow(row, true)
		}
		return row

	case railPlanRow:
		isOpened := r.activePlanID != "" && r.activePlanID == it.planID
		glyph := pal.Ink(theme.RoleQuiet, "○")
		rightRole := theme.RoleQuiet
		if it.running {
			glyph = pal.Ink(theme.RoleWarning, "◐")
			if strings.Contains(it.rightLabel, "/") {
				rightRole = theme.RoleWarning
			}
		}
		right := pal.Ink(rightRole, text.Truncate(it.rightLabel, 10)) + " "
		prefix := "   "
		if isOpened && !pal.Fills {
			prefix = " " + pal.Ink(theme.RoleAccent, "›") + " "
		}
		titleRoom := max(1, width-text.Width(right)-6)
		title := text.Truncate(it.label, titleRoom)
		if isOpened || isSelected || it.running {
			title = pal.Ink(theme.RoleNormal, title)
		} else {
			title = pal.Ink(theme.RoleQuiet, title)
		}
		row := joinLeftRight(prefix+glyph+" "+title, right, width)
		switch {
		case isSelected:
			return pal.PaintSelectedRow(row, true)
		case isOpened:
			return pal.PaintSelectedRow(row, false)
		default:
			return row
		}

	case railPlanPendingRow:
		label := text.Truncate(it.label, max(1, width-6))
		row := text.Fit("     "+pal.Ink(theme.RoleQuiet, label), width)
		if isSelected {
			return pal.PaintSelectedRow(row, true)
		}
		return row

	case railPlanClosedRow:
		label := text.Truncate(it.label, max(1, width-4))
		row := text.Fit("   "+pal.Ink(theme.RoleQuiet, label), width)
		if isSelected {
			return pal.PaintSelectedRow(row, true)
		}
		return row

	case railAgentsHeader:
		arrow := "▸"
		if store.AgentsSectionExpanded {
			arrow = "▾"
		}
		liveCount := store.LiveSubagentCount()
		var right string
		if liveCount > 0 {
			right = pal.Ink(theme.RoleWarning, fmt.Sprintf("◐ %d", liveCount)) + " "
		} else if len(store.Subagents) > 0 {
			right = pal.Ink(theme.RoleQuiet, strconv.Itoa(len(store.Subagents))) + " "
		}
		left := " " + pal.Ink(theme.RoleQuiet, arrow) + " " + pal.Ink(theme.RoleStrong, it.label)
		row := joinLeftRight(left, right, width)
		if isSelected {
			return pal.PaintSelectedRow(row, true)
		}
		return row

	case railAgentRow:
		isOpened := r.activeAgentID.Valid() && r.activeAgentID == it.workerID
		info, _ := store.FindSubagent(it.workerID)
		glyph := pal.Ink(theme.RoleQuiet, "○")
		right := ""
		switch {
		case info.Worker.Active():
			glyph = pal.Ink(theme.RoleWarning, "◐")
			if !info.StartedAt.IsZero() {
				right = pal.Ink(theme.RoleQuiet, FormatShortElapsed(now.Sub(info.StartedAt))) + " "
			}
		case info.Worker.Status == "ok":
			glyph = pal.Ink(theme.RoleSuccess, "✓")
		case info.Worker.Status != "":
			glyph = pal.Ink(theme.RoleError, "✗")
		}
		titleRoom := max(1, width-text.Width(right)-4)
		title := text.Truncate(it.label, titleRoom)
		if isOpened || isSelected || info.Worker.Active() {
			title = pal.Ink(theme.RoleNormal, title)
		} else {
			title = pal.Ink(theme.RoleQuiet, title)
		}
		row := joinLeftRight(" "+glyph+" "+title, right, width)
		switch {
		case isSelected:
			return pal.PaintSelectedRow(row, true)
		case isOpened:
			return pal.PaintSelectedRow(row, false)
		default:
			return row
		}

	case railAgentSubRow:
		sub := text.Truncate(it.label, max(1, width-4))
		return text.Fit("   "+pal.Ink(theme.RoleQuiet, sub), width)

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
