package v2

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

const (
	RailWidth                = 26
	RailMaxWidth             = 32
	railGrowStartCols        = 150
	railGrowEndCols          = 180
	defaultVisibleThreads    = 5
	defaultVisibleWorkspaces = 6
	defaultVisibleOpen       = 8
	minWorkspacesScrollRows  = 6
	brandWaveCols            = 6
	brandWavePeriod          = 125 * time.Millisecond
)

// Four quarter-cell steps, then rotate one cell right. Six rotations
// bring the crest back to the first frame after 24 ticks.
var brandWaveSteps = [...][brandWaveCols]int{
	{0, 1, 3, 4, 2, 0}, // ▂▃▅▆▄▂
	{0, 1, 2, 4, 3, 0},
	{0, 0, 2, 4, 3, 1},
	{0, 0, 2, 3, 4, 1},
}

// RailWidthFor returns the responsive rail width for a given terminal width:
// 26 columns below 150 total columns, growing smoothly to 32 at >= 180 columns.
func RailWidthFor(totalWidth int) int {
	if totalWidth < railGrowStartCols {
		return RailWidth
	}
	if totalWidth >= railGrowEndCols {
		return RailMaxWidth
	}
	return RailWidth + (totalWidth-railGrowStartCols)*(RailMaxWidth-RailWidth)/(railGrowEndCols-railGrowStartCols)
}

const (
	railSecWorkspaces = iota
	railSecPlans
	railSecAgents
	railSectionCount
)

type railItemKind uint8

const (
	railSectionHeader railItemKind = iota
	railSubheader
	railWorkspaceRow
	railMoreWorkspacesRow
	railThreadRow
	railMoreThreadsRow
	railOpenHeader
	railOpenRow
	railMoreOpenRow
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
	kind          railItemKind
	workspaceID   string
	workspaceName string
	threadID      sdk.ID
	planID        string
	planWorkspace string
	workerID      sdk.ID
	label         string
	rightLabel    string
	hiddenCount   int
	attention     AttentionKind
	isCurrent     bool
	running       bool
}

func (it railItem) selectable() bool {
	switch it.kind {
	case railSectionHeader,
		railWorkspaceRow,
		railMoreWorkspacesRow,
		railThreadRow,
		railMoreThreadsRow,
		railOpenHeader,
		railOpenRow,
		railMoreOpenRow,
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
	case railMoreWorkspacesRow:
		return "more:workspaces"
	case railThreadRow:
		return "th:" + string(it.threadID)
	case railMoreThreadsRow:
		return "more:" + it.workspaceID
	case railOpenHeader:
		return "ws:open"
	case railOpenRow:
		return "open:" + string(it.threadID)
	case railMoreOpenRow:
		return "more:open"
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
	width            int
	height           int
	focused          bool
	drawer           bool
	themeRev         uint64
	syncRev          uint64
	openRev          uint64
	hasOpen          bool
	openExpanded     bool
	showAllOpen      bool
	showAllWS        bool
	cursor           int
	scrollWS         int
	scrollOpen       int
	scrollPlans      int
	scrollAgents     int
	plusSelectedOnly bool
	activePlanID     string
	activeAgentID    sdk.ID
	filterActive     bool
	filterQuery      string
	renameActive     bool
	renameKey        string
	renameText       string
	renameCursor     int
	renameScroll     int
	activeThreadID   sdk.ID
	expandedWS       string
	focusedWS        string
	wsCollapsed      bool
	plansExpanded    bool
	agentsExpanded   bool
	wsCount          int
	changedFiles     int
	plansOpen        int
	plansRunning     int
	plansClosed      int
	liveAgents       int
	subagentCount    int
	attInput         int
	attRunning       int
	attUnread        int
	runningNowSec    int64
	spinnerFrame     int
}

// RailModel owns the single flat-cursor left rail across WORKSPACES (including
// the pinned virtual `open` workspace row), PLANS, and AGENTS. Each section has
// a pinned header and independent vertical viewport so a long list of workspaces
// can never push `open`, PLANS, or AGENTS off-screen.
type RailModel struct {
	keys             RailKeys
	help             help.Model
	lastThemeRev     uint64
	items            []railItem
	sections         [railSectionCount]railSection
	wsScrollStart    int // start index of scrolling real workspaces inside WORKSPACES body
	openHeaderIdx    int // index of railOpenHeader (-1 when hidden)
	openScroll       int // vertical scroll offset for `open` children when height-constrained
	wsScrollAllocH   int
	wsScrollStartY   int
	wsScrollEndY     int
	openAllocH       int
	openStartY       int
	openEndY         int
	renderedRows     []int
	cursor           int
	scroll           int // mirrors sections[railSecWorkspaces].scroll for WORKSPACES
	lastBodyH        int
	brandCacheKey    railBrandCacheKey
	brandCacheVal    string
	brandCacheOK     bool
	plusSelectedOnly bool
	disableSpinner   bool
	activePlanID     string
	activeAgentID    sdk.ID
	filterActive     bool
	filterQuery      string

	renameActive   bool
	renameKey      string
	renameThreadID sdk.ID
	renameBuf      []rune
	renameCursor   int
	renameScroll   int
	renameRowY     int
	renameCursorX  int

	syncRev       uint64
	waveFrame     uint64
	reducedMotion bool
	cacheKey      railCacheKey
	cachedLines   []string
	cacheValid    bool
}

func NewRailModel(keys RailKeys) RailModel {
	h := help.New()
	h.ShortSeparator = " · "
	return RailModel{keys: keys, help: h, lastThemeRev: ^uint64(0), openHeaderIdx: -1, wsScrollStartY: -1, wsScrollEndY: -1, openStartY: -1, openEndY: -1, renameRowY: -1, renameCursorX: -1}
}

func railContentHeight(height int) int {
	return railContentHeightFor(height, false, false, false)
}

func railContentHeightFor(height int, focused, drawer, filtering bool) int {
	bottomReserve := 0
	switch {
	case drawer && filtering && height >= 7:
		bottomReserve = 1 // filter bar
	case focused && height >= 8:
		bottomReserve = 2 // footer hairline + hint row
	case height >= 7:
		bottomReserve = 1 // bottom padding row
	}
	return max(0, height-bottomReserve)
}

func (r *RailModel) SetHeight(height int) {
	bodyH := railContentHeight(height)
	if bodyH == r.lastBodyH {
		return
	}
	r.lastBodyH = bodyH
	r.ensureVisible(bodyH)
	r.cacheValid = false
}

func (r *RailModel) SetPlusSelectedOnly(v bool) {
	r.plusSelectedOnly = v
}

func (r *RailModel) SetReducedMotion(v bool) {
	if r.reducedMotion != v {
		r.reducedMotion = v
		r.brandCacheOK = false
	}
}

func (r *RailModel) SetWaveFrame(frame uint64) {
	r.waveFrame = frame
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

// visibleWorkspaces returns the workspaces shown under WORKSPACES when not
// filtering. Active, expanded, attention-bearing, and dirty workspaces stay
// visible alongside the top recent repos up to defaultVisibleWorkspaces; the
// rest fold behind "more · N".
func visibleWorkspaces(store *Store) (shown []*Workspace, hidden int) {
	if len(store.Workspaces) == 0 {
		return nil, 0
	}
	if store.ShowAllWorkspaces || len(store.Workspaces) <= defaultVisibleWorkspaces {
		return store.Workspaces, 0
	}

	selected := make(map[string]bool, defaultVisibleWorkspaces+2)
	for _, ws := range store.Workspaces {
		if ws.ID == store.FocusedWorkspaceID ||
			ws.ID == store.ExpandedWorkspaceID ||
			store.WorkspaceHasAttention(ws.ID) ||
			store.WorkspaceIsDirty(ws) {
			selected[ws.ID] = true
		}
	}
	for _, ws := range store.Workspaces {
		if len(selected) >= defaultVisibleWorkspaces {
			break
		}
		selected[ws.ID] = true
	}
	shown = make([]*Workspace, 0, len(selected))
	for _, ws := range store.Workspaces {
		if selected[ws.ID] {
			shown = append(shown, ws)
		}
	}
	return shown, len(store.Workspaces) - len(shown)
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

	items := make([]railItem, 0, 16+len(store.Workspaces)*2+defaultVisibleThreads+defaultVisibleOpen)
	filtering := strings.TrimSpace(r.filterQuery) != ""

	var sec [railSectionCount]railSection
	for i := range sec {
		sec[i].headerIdx = -1
		sec[i].startY = -1
		sec[i].endY = -1
		sec[i].scroll = r.sections[i].scroll
		sec[i].allocH = r.sections[i].allocH
	}

	// 0. WORKSPACES section (always open by default), with the virtual `open`
	// workspace row pinned as the first item at the top of its viewport when non-empty.
	sec[railSecWorkspaces].headerIdx = len(items)
	items = append(items, railItem{kind: railSectionHeader, label: "WORKSPACES"})
	sec[railSecWorkspaces].bodyStart = len(items)
	wsScrollStart := len(items)
	openHeaderIdx := -1

	if !store.WorkspacesSectionCollapsed || filtering {
		// Pinned virtual `open` workspace row (first item under WORKSPACES; hidden when zero children).
		open := store.OpenThreads()
		if len(open) <= defaultVisibleOpen {
			store.ShowAllOpen = false
		}
		shownOpen := open
		if filtering {
			filtered := make([]OpenThread, 0, len(open))
			for _, o := range open {
				if r.matchesFilter("open") || r.matchesFilter(o.WorkspaceName+" "+o.Title) {
					filtered = append(filtered, o)
				}
			}
			shownOpen = filtered
		}
		if len(shownOpen) > 0 {
			openHeaderIdx = len(items)
			items = append(items, railItem{
				kind:        railOpenHeader,
				label:       "open",
				hiddenCount: len(shownOpen),
			})
			if store.OpenRowExpanded || filtering {
				hidden := 0
				visible := shownOpen
				if !filtering && !store.ShowAllOpen && len(visible) > defaultVisibleOpen {
					hidden = len(visible) - defaultVisibleOpen
					visible = visible[:defaultVisibleOpen]
				}
				for _, o := range visible {
					items = append(items, railItem{
						kind:          railOpenRow,
						workspaceID:   o.WorkspaceID,
						workspaceName: o.WorkspaceName,
						threadID:      o.ThreadID,
						label:         o.Title,
						attention:     o.Attention,
						isCurrent:     o.IsCurrent,
					})
				}
				if hidden > 0 {
					items = append(items, railItem{
						kind:        railMoreOpenRow,
						label:       fmt.Sprintf("+%d more", hidden),
						hiddenCount: hidden,
					})
				} else if !filtering && store.ShowAllOpen && len(open) > defaultVisibleOpen {
					items = append(items, railItem{
						kind:  railMoreOpenRow,
						label: "show fewer",
					})
				}
			}
		}
		wsScrollStart = len(items)
		if len(store.Workspaces) <= defaultVisibleWorkspaces {
			store.ShowAllWorkspaces = false
		}
		workspaces := store.Workspaces
		hiddenWS := 0
		if !filtering {
			workspaces, hiddenWS = visibleWorkspaces(store)
		}

		for _, ws := range workspaces {
			wsMatches := r.matchesFilter(ws.Name)
			var matchingThreads []sdk.ID
			if filtering {
				for _, id := range ws.Threads {
					if wsMatches || r.matchesFilter(store.DisplayTitle(id)) {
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
						label:       store.DisplayTitle(id),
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
					items = append(items, railItem{
						kind:        railThreadRow,
						workspaceID: ws.ID,
						threadID:    id,
						label:       store.DisplayTitle(id),
					})
				}
				if hidden > 0 {
					items = append(items, railItem{
						kind:        railMoreThreadsRow,
						workspaceID: ws.ID,
						label:       fmt.Sprintf("older · %d", hidden),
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
		if !filtering {
			if hiddenWS > 0 {
				items = append(items, railItem{
					kind:        railMoreWorkspacesRow,
					label:       fmt.Sprintf("more · %d", hiddenWS),
					hiddenCount: hiddenWS,
				})
			} else if store.ShowAllWorkspaces && len(store.Workspaces) > defaultVisibleWorkspaces {
				items = append(items, railItem{
					kind:  railMoreWorkspacesRow,
					label: "show fewer",
				})
			}
		}
	}
	sec[railSecWorkspaces].bodyEnd = len(items)

	// 1. PLANS section (collapsed by default).
	plans := store.RailPlans()
	sec[railSecPlans].headerIdx = len(items)
	items = append(items, railItem{kind: railPlansHeader, label: "PLANS"})
	sec[railSecPlans].bodyStart = len(items)
	if store.PlansSectionExpanded || filtering {
		hasThis := len(plans.ThisRunning) > 0 || len(plans.ThisPartial) > 0 || plans.ThisPending > 0
		if hasThis {
			wsLabel := store.ActiveWorkspaceName()
			if wsLabel == "" {
				wsLabel = "workspace"
			}
			if !filtering {
				items = append(items, railItem{kind: railSubheader, label: wsLabel})
			}
			for _, p := range plans.ThisRunning {
				if filtering && !r.matchesFilter(p.Title+" "+wsLabel) {
					continue
				}
				items = append(items, railItem{
					kind:          railPlanRow,
					planID:        p.ID,
					planWorkspace: p.Workspace,
					label:         text.OneLine(p.Title),
					rightLabel:    fmt.Sprintf("%d/%d", p.Done, p.Total),
					running:       true,
				})
			}
			for _, p := range plans.ThisPartial {
				if filtering && !r.matchesFilter(p.Title+" "+wsLabel) {
					continue
				}
				items = append(items, railItem{
					kind:          railPlanRow,
					planID:        p.ID,
					planWorkspace: p.Workspace,
					label:         text.OneLine(p.Title),
					rightLabel:    fmt.Sprintf("%d/%d", p.Done, p.Total),
				})
			}
			if plans.ThisPending > 0 && !filtering {
				items = append(items, railItem{
					kind:        railPlanPendingRow,
					label:       fmt.Sprintf("+%d pending", plans.ThisPending),
					hiddenCount: plans.ThisPending,
				})
			}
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
					kind:          railPlanRow,
					planID:        p.ID,
					planWorkspace: p.Workspace,
					label:         text.OneLine(p.Title),
					rightLabel:    wsName,
					running:       true,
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
	sec[railSecPlans].bodyEnd = len(items)

	// 2. AGENTS section (collapsed by default).
	sec[railSecAgents].headerIdx = len(items)
	items = append(items, railItem{kind: railAgentsHeader, label: "AGENTS"})
	sec[railSecAgents].bodyStart = len(items)
	if store.AgentsSectionExpanded || filtering {
		agents := store.AllKnownSubagents()
		if len(agents) == 0 && !filtering {
			items = append(items, railItem{kind: railEmptyHint, label: "no active agents"})
		} else {
			for _, a := range agents {
				agentLabel := FormatAgentLabel(a.Worker)
				if filtering && !r.matchesFilter(agentLabel+" "+a.Worker.Title+" "+a.WorkspaceName+" "+a.ThreadTitle) {
					continue
				}
				items = append(items, railItem{
					kind:     railAgentRow,
					workerID: a.Worker.ID,
					threadID: a.ThreadID,
					label:    agentLabel,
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
	sec[railSecAgents].bodyEnd = len(items)

	r.sections = sec
	r.wsScrollStart = wsScrollStart
	r.openHeaderIdx = openHeaderIdx
	if openHeaderIdx < 0 {
		r.openScroll = 0
		r.openAllocH = 0
	}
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

	// Keep inline rename pinned to its row across background refreshes.
	if r.renameActive {
		for i, it := range r.items {
			if it.key() == r.renameKey {
				r.cursor = i
				r.ensureVisible(r.lastBodyH)
				return
			}
		}
		// If the edited row disappeared (e.g. thread moved into "older · N" or
		// closed from `open`), re-attach to the alternate row for the same thread.
		for i, it := range r.items {
			if (it.kind == railThreadRow || it.kind == railOpenRow) && it.threadID == r.renameThreadID {
				r.renameKey = it.key()
				r.cursor = i
				r.ensureVisible(r.lastBodyH)
				return
			}
		}
		r.CancelRename()
		store.Notice, store.NoticeRole = "Rename cancelled · thread no longer listed", theme.RoleWarning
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
		for i, it := range r.items {
			if it.kind == railOpenRow && it.threadID == store.ActiveThreadID {
				r.cursor = i
				finish()
				return
			}
		}
	}
	r.cursor = r.firstSelectable()
	finish()
}

// NextKeyAfterDismissOpen computes the neighbor row key to focus after removing
// dismissedID from `open`, so repeated `x` presses stay inside `open`.
func (r *RailModel) NextKeyAfterDismissOpen(dismissedID sdk.ID) string {
	if r.cursor < 0 || r.cursor >= len(r.items) {
		return ""
	}
	cur := r.items[r.cursor]
	if cur.kind != railOpenRow || cur.threadID != dismissedID {
		return ""
	}
	for i := r.cursor + 1; i < len(r.items); i++ {
		if r.items[i].kind == railOpenRow {
			return r.items[i].key()
		}
		if r.items[i].kind != railMoreOpenRow {
			break
		}
	}
	for i := r.cursor - 1; i >= 0; i-- {
		if r.items[i].kind == railOpenRow {
			return r.items[i].key()
		}
		if r.items[i].kind == railOpenHeader {
			break
		}
	}
	return ""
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

// FocusActiveThread moves the rail cursor onto the active thread if visible
// (preferring its WORKSPACES thread row when shown, else its `open` child row).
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
	for i, it := range r.items {
		if it.kind == railOpenRow && it.threadID == id {
			r.cursor = i
			r.ensureVisible(r.lastBodyH)
			return
		}
	}
}

// FocusedThreadKey returns the focused row key if the rail cursor is on a row
// representing threadID, else empty string.
func (r *RailModel) FocusedThreadKey(threadID sdk.ID) string {
	if !threadID.Valid() || r.cursor < 0 || r.cursor >= len(r.items) {
		return ""
	}
	it := r.items[r.cursor]
	if (it.kind == railThreadRow || it.kind == railOpenRow) && it.threadID == threadID {
		return it.key()
	}
	return ""
}

// IsRenaming reports whether a thread row in the rail is currently being edited inline.
func (r *RailModel) IsRenaming() bool { return r.renameActive }

// RenameText returns the current inline rename buffer text.
func (r *RailModel) RenameText() string { return string(r.renameBuf) }

// BeginRename enters inline editing for the given rail thread row.
func (r *RailModel) BeginRename(rowKey string, threadID sdk.ID, initial string) {
	if rowKey == "" || !threadID.Valid() {
		return
	}
	buf := sanitizeInlineInput(initial, maxThreadTitleRunes)
	r.renameActive = true
	r.renameKey = rowKey
	r.renameThreadID = threadID
	r.renameBuf = buf
	r.renameCursor = len(buf)
	r.renameScroll = 0
	r.renameRowY = -1
	r.renameCursorX = -1
	r.FocusByKey(rowKey)
	r.cacheValid = false
}

// CancelRename exits inline editing without saving.
func (r *RailModel) CancelRename() {
	if r.renameActive {
		r.renameActive = false
		r.renameKey = ""
		r.renameThreadID = ""
		r.renameBuf = nil
		r.renameCursor = 0
		r.renameScroll = 0
		r.renameRowY = -1
		r.renameCursorX = -1
		r.cacheValid = false
	}
}

// RenameCursor returns the hardware terminal cursor positioned inside the active
// inline rename row, or nil when not renaming or scrolled out of view.
func (r *RailModel) RenameCursor(bodyTopY int) *tea.Cursor {
	if !r.renameActive || r.renameRowY < 0 || r.renameCursorX < 0 {
		return nil
	}
	return tea.NewCursor(r.renameCursorX, bodyTopY+r.renameRowY)
}

func (r *RailModel) insertRenameRunes(in []rune) {
	if len(in) == 0 {
		return
	}
	room := maxThreadTitleRunes - len(r.renameBuf)
	if room <= 0 {
		return
	}
	if len(in) > room {
		in = in[:room]
	}
	cur := max(0, min(r.renameCursor, len(r.renameBuf)))
	next := make([]rune, 0, len(r.renameBuf)+len(in))
	next = append(next, r.renameBuf[:cur]...)
	next = append(next, in...)
	next = append(next, r.renameBuf[cur:]...)
	r.renameBuf = next
	r.renameCursor = cur + len(in)
	r.cacheValid = false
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

// ScrollByAt scrolls the viewport region containing screen row mouseY (used for
// mouse wheel), falling back to the region owning the cursor or WORKSPACES when mouseY < 0.
func (r *RailModel) ScrollByAt(delta, mouseY int) {
	// If wheel is over the pinned `open` block AND `open` itself is scrollable, scroll `open`.
	// Otherwise fall through to scroll the WORKSPACES list below it.
	if mouseY >= 0 && r.openHeaderIdx >= 0 && r.openStartY >= 0 && mouseY >= r.openStartY && mouseY < r.openEndY {
		if r.openCanScroll() {
			r.scrollOpenBy(delta)
			return
		}
	}
	if mouseY < 0 && r.openHeaderIdx >= 0 && r.cursor > r.openHeaderIdx && r.cursor < r.wsScrollStart {
		if r.openCanScroll() {
			r.scrollOpenBy(delta)
			return
		}
	}

	secIdx := -1
	if mouseY >= 0 {
		for i, s := range r.sections {
			if s.startY >= 0 && mouseY >= s.startY && mouseY < s.endY {
				secIdx = i
				break
			}
		}
	}
	if secIdx < 0 {
		secIdx = r.sectionForItem(r.cursor)
	}
	if secIdx < 0 {
		secIdx = railSecWorkspaces
	}
	s := &r.sections[secIdx]
	if secIdx == railSecWorkspaces {
		bodyLen := max(0, s.bodyEnd-r.wsScrollStart)
		if r.wsScrollAllocH <= 0 || bodyLen <= r.wsScrollAllocH {
			s.scroll = 0
			r.scroll = 0
			return
		}
		maxScroll := max(0, bodyLen-r.wsScrollAllocH)
		s.scroll = max(0, min(s.scroll+delta, maxScroll))
		r.scroll = s.scroll
		return
	}
	bodyLen := s.bodyEnd - s.bodyStart
	if s.allocH <= 0 || bodyLen <= s.allocH {
		s.scroll = 0
		r.scroll = r.sections[railSecWorkspaces].scroll
		return
	}
	maxScroll := max(0, bodyLen-s.allocH)
	s.scroll = max(0, min(s.scroll+delta, maxScroll))
	r.scroll = r.sections[railSecWorkspaces].scroll
}

func (r *RailModel) openCanScroll() bool {
	if r.openHeaderIdx < 0 {
		return false
	}
	bodyLen := max(0, r.wsScrollStart-(r.openHeaderIdx+1))
	bodyAlloc := max(0, r.openAllocH-1)
	return bodyAlloc > 0 && bodyLen > bodyAlloc
}

func (r *RailModel) scrollOpenBy(delta int) {
	if r.openHeaderIdx < 0 {
		r.openScroll = 0
		return
	}
	bodyLen := max(0, r.wsScrollStart-(r.openHeaderIdx+1))
	bodyAlloc := max(0, r.openAllocH-1)
	if bodyAlloc <= 0 || bodyLen <= bodyAlloc {
		r.openScroll = 0
		return
	}
	maxScroll := max(0, bodyLen-bodyAlloc)
	r.openScroll = max(0, min(r.openScroll+delta, maxScroll))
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
	if y < 0 {
		return nil
	}
	idx := -1
	if y < len(r.renderedRows) {
		idx = r.renderedRows[y]
	} else {
		cand := y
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
	case railOpenHeader:
		return ToggleOpenRowMsg{}
	case railOpenRow:
		return SwitchThreadMsg{ThreadID: it.threadID}
	case railMoreOpenRow:
		return ToggleShowAllOpenMsg{}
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
				return store.newThreadRequest(it.workspaceID, cwd)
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
	case railMoreWorkspacesRow:
		return ToggleShowAllWorkspacesMsg{}
	case railThreadRow:
		return SwitchThreadMsg{ThreadID: it.threadID}
	case railMoreThreadsRow:
		return ToggleShowAllThreadsMsg{WorkspaceID: it.workspaceID}
	case railPlanRow:
		return OpenPlanMsg{PlanID: it.planID, Workspace: it.planWorkspace, FromRailKey: it.key()}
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
	if r.renameActive {
		if p, ok := msg.(tea.PasteMsg); ok {
			if room := maxThreadTitleRunes - len(r.renameBuf); room > 0 {
				r.insertRenameRunes(sanitizeInlineInput(p.Content, room))
			}
			r.ensureVisible(r.lastBodyH)
			return r, nil
		}
		k, ok := msg.(tea.KeyPressMsg)
		if !ok {
			return r, nil
		}
		switch k.String() {
		case "esc":
			r.CancelRename()
			return r, CancelRailRenameMsg{}
		case "tab", "shift+tab", "\t":
			return r, nil
		case "enter":
			title := sanitizeThreadTitle(string(r.renameBuf))
			if title == "" {
				r.ensureVisible(r.lastBodyH)
				return r, SubmitRailRenameMsg{ThreadID: r.renameThreadID, Title: ""}
			}
			id := r.renameThreadID
			r.CancelRename()
			return r, SubmitRailRenameMsg{ThreadID: id, Title: title}
		case "left", "ctrl+b":
			if r.renameCursor > 0 {
				r.renameCursor--
				r.cacheValid = false
			}
			r.ensureVisible(r.lastBodyH)
			return r, nil
		case "right", "ctrl+f":
			if r.renameCursor < len(r.renameBuf) {
				r.renameCursor++
				r.cacheValid = false
			}
			r.ensureVisible(r.lastBodyH)
			return r, nil
		case "home", "ctrl+a":
			if r.renameCursor != 0 {
				r.renameCursor = 0
				r.cacheValid = false
			}
			r.ensureVisible(r.lastBodyH)
			return r, nil
		case "end", "ctrl+e":
			if r.renameCursor != len(r.renameBuf) {
				r.renameCursor = len(r.renameBuf)
				r.cacheValid = false
			}
			r.ensureVisible(r.lastBodyH)
			return r, nil
		case "backspace", "ctrl+h":
			if r.renameCursor > 0 && r.renameCursor <= len(r.renameBuf) {
				r.renameBuf = slices.Delete(r.renameBuf, r.renameCursor-1, r.renameCursor)
				r.renameCursor--
				r.cacheValid = false
			}
			r.ensureVisible(r.lastBodyH)
			return r, nil
		case "delete", "ctrl+d":
			if r.renameCursor >= 0 && r.renameCursor < len(r.renameBuf) {
				r.renameBuf = slices.Delete(r.renameBuf, r.renameCursor, r.renameCursor+1)
				r.cacheValid = false
			}
			r.ensureVisible(r.lastBodyH)
			return r, nil
		case "ctrl+u":
			if r.renameCursor > 0 && r.renameCursor <= len(r.renameBuf) {
				r.renameBuf = slices.Delete(r.renameBuf, 0, r.renameCursor)
				r.renameCursor = 0
				r.renameScroll = 0
				r.cacheValid = false
			}
			r.ensureVisible(r.lastBodyH)
			return r, nil
		case "ctrl+k":
			if r.renameCursor >= 0 && r.renameCursor < len(r.renameBuf) {
				r.renameBuf = r.renameBuf[:r.renameCursor]
				r.cacheValid = false
			}
			r.ensureVisible(r.lastBodyH)
			return r, nil
		case "ctrl+w", "alt+backspace":
			if r.renameCursor > 0 && r.renameCursor <= len(r.renameBuf) {
				i := r.renameCursor
				for i > 0 && unicode.IsSpace(r.renameBuf[i-1]) {
					i--
				}
				for i > 0 && !unicode.IsSpace(r.renameBuf[i-1]) {
					i--
				}
				r.renameBuf = slices.Delete(r.renameBuf, i, r.renameCursor)
				r.renameCursor = i
				r.cacheValid = false
			}
			r.ensureVisible(r.lastBodyH)
			return r, nil
		default:
			if k.Text != "" && !strings.ContainsAny(k.Text, "\r\n\t") {
				if room := maxThreadTitleRunes - len(r.renameBuf); room > 0 {
					r.insertRenameRunes(sanitizeInlineInput(k.Text, room))
				}
				r.ensureVisible(r.lastBodyH)
			}
		}
		return r, nil
	}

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
	case key.Matches(k, r.keys.DismissOpen):
		if r.cursor >= 0 && r.cursor < len(r.items) && r.items[r.cursor].kind == railOpenRow {
			return r, DismissOpenThreadMsg{ThreadID: r.items[r.cursor].threadID}
		}
		return r, nil
	case key.Matches(k, r.keys.Rename):
		if r.cursor >= 0 && r.cursor < len(r.items) {
			it := r.items[r.cursor]
			if it.kind == railThreadRow || it.kind == railOpenRow {
				return r, StartRailRenameMsg{ThreadID: it.threadID, RowKey: it.key()}
			}
		}
		return r, nil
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
			case railOpenHeader:
				if !store.OpenRowExpanded {
					return r, ToggleOpenRowMsg{}
				}
				return r, nil
			case railMoreOpenRow:
				return r, ToggleShowAllOpenMsg{}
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
			case railMoreWorkspacesRow:
				return r, ToggleShowAllWorkspacesMsg{}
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
			case railOpenHeader:
				if store.OpenRowExpanded {
					return r, ToggleOpenRowMsg{}
				}
			case railOpenRow, railMoreOpenRow:
				if r.openHeaderIdx >= 0 && r.openHeaderIdx < len(r.items) {
					r.cursor = r.openHeaderIdx
					r.ensureVisible(r.lastBodyH)
				}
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
			case railMoreWorkspacesRow:
				if store.ShowAllWorkspaces {
					return r, ToggleShowAllWorkspacesMsg{}
				}
				if h := r.sections[railSecWorkspaces].headerIdx; h >= 0 && h < len(r.items) {
					r.cursor = h
					r.ensureVisible(r.lastBodyH)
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
			return r, store.newThreadRequest(ws.ID, ws.CWD)
		}
		return r, nil
	}
	return r, nil
}

func (r *RailModel) firstSelectable() int {
	for i, it := range r.items {
		if it.kind == railWorkspaceRow || it.kind == railThreadRow || it.kind == railOpenHeader || it.kind == railOpenRow {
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

func (r *RailModel) openSepRows() int {
	if r.openHeaderIdx >= 0 && r.sections[railSecWorkspaces].bodyEnd > r.wsScrollStart {
		return 1
	}
	return 0
}

// allocateSectionHeights reserves all three pinned section headers and dividers
// and distributes the remaining rows across open section bodies.
func (r *RailModel) allocateSectionHeights(bodyHeight int) [railSectionCount]int {
	var alloc [railSectionCount]int
	const pinnedChrome = 5 // WORKSPACES hdr (1) + div & PLANS hdr (2) + div & AGENTS hdr (2)
	budget := max(0, bodyHeight-pinnedChrome)
	if budget == 0 {
		return alloc
	}
	var want [railSectionCount]int
	totalWant := 0
	for i, s := range r.sections {
		want[i] = max(0, s.bodyEnd-s.bodyStart)
		if i == railSecWorkspaces {
			want[i] += r.openSepRows()
		}
		totalWant += want[i]
	}
	if totalWant <= budget {
		return want
	}

	rem := budget
	if want[railSecWorkspaces] > 0 && rem > 0 {
		// Reserve minimum 1 row for WORKSPACES; surplus below gives WORKSPACES
		// the full remainder after capped PLANS and AGENTS.
		alloc[railSecWorkspaces] = 1
		rem--
	}
	if want[railSecAgents] > 0 && rem > 0 {
		capA := min(rem, max(1, min(2, budget*25/100)))
		if budget*25/100 > capA {
			capA = min(rem, budget*25/100)
		}
		alloc[railSecAgents] = min(want[railSecAgents], capA)
		rem -= alloc[railSecAgents]
	}
	if want[railSecPlans] > 0 && rem > 0 {
		capP := min(rem, max(1, budget*38/100))
		alloc[railSecPlans] = min(want[railSecPlans], capP)
		rem -= alloc[railSecPlans]
	}
	for _, i := range []int{railSecWorkspaces, railSecPlans, railSecAgents} {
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

// splitWorkspacesViewport splits the WORKSPACES body budget between the pinned
// `open` virtual workspace row (at the top), its 1-row hairline separator, and
// the scrolling real workspaces list below it. Real workspaces keep a minimum
// of 6 rows while keeping the pinned `open` row visible whenever any budget exists.
func (r *RailModel) splitWorkspacesViewport(wsAllocH int) (scrollAlloc, pinnedAlloc int) {
	ws := r.sections[railSecWorkspaces]
	pinnedWant := 0
	if r.openHeaderIdx >= 0 && r.openHeaderIdx < r.wsScrollStart {
		pinnedWant = r.wsScrollStart - r.openHeaderIdx
	}
	scrollWant := max(0, ws.bodyEnd-r.wsScrollStart)
	if wsAllocH <= 0 {
		return 0, 0
	}
	if pinnedWant == 0 {
		return min(scrollWant, wsAllocH), 0
	}
	sepRows := 0
	if scrollWant > 0 && wsAllocH >= 2 {
		sepRows = 1
	}
	minScroll := min(scrollWant, minWorkspacesScrollRows)
	if minScroll > wsAllocH-1-sepRows {
		minScroll = max(0, wsAllocH-1-sepRows)
	}
	availPinned := wsAllocH - minScroll - sepRows
	pinnedAlloc = min(pinnedWant, availPinned)
	scrollAlloc = min(scrollWant, wsAllocH-pinnedAlloc-sepRows)
	return scrollAlloc, pinnedAlloc
}

func (r *RailModel) buildCacheKey(store *Store, pal *theme.Palette, width, height int, focused, drawer bool, now time.Time) railCacheKey {
	var themeRev uint64
	if pal != nil {
		themeRev = pal.Revision
	}
	plans := store.RailPlans()
	liveAgents := store.LiveSubagentCount()
	attIn, attRun, attUnread := store.AttentionCounts()
	wsHasRun := store.WorkspaceHasRunning(store.WorkspaceByID(store.ExpandedWorkspaceID))
	var runningSec int64
	spinFrame := 0
	if attIn > 0 || attRun > 0 || wsHasRun || liveAgents > 0 || plans.RunningCount > 0 {
		runningSec = now.Unix()
		if attRun > 0 || wsHasRun || liveAgents > 0 || plans.RunningCount > 0 {
			spinFrame = SpinnerFrame(now, r.disableSpinner)
		}
	}
	return railCacheKey{
		width:            width,
		height:           height,
		focused:          focused,
		drawer:           drawer,
		themeRev:         themeRev,
		syncRev:          r.syncRev,
		openRev:          store.openRev,
		hasOpen:          r.openHeaderIdx >= 0,
		openExpanded:     store.OpenRowExpanded,
		showAllOpen:      store.ShowAllOpen,
		showAllWS:        store.ShowAllWorkspaces,
		cursor:           r.cursor,
		scrollWS:         r.sections[railSecWorkspaces].scroll,
		scrollOpen:       r.openScroll,
		scrollPlans:      r.sections[railSecPlans].scroll,
		scrollAgents:     r.sections[railSecAgents].scroll,
		plusSelectedOnly: r.plusSelectedOnly,
		activePlanID:     r.activePlanID,
		activeAgentID:    r.activeAgentID,
		filterActive:     r.filterActive,
		filterQuery:      r.filterQuery,
		renameActive:     r.renameActive,
		renameKey:        r.renameKey,
		renameText:       string(r.renameBuf),
		renameCursor:     r.renameCursor,
		renameScroll:     r.renameScroll,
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
		spinnerFrame:     spinFrame,
	}
}

// ViewLines renders the rail as exactly height single-line rows of width cells.
// WORKSPACES (with `open` pinned at the top when non-empty), PLANS, and
// AGENTS headers are always visible; each section's body scrolls independently.
func (r *RailModel) ViewLines(store *Store, pal *theme.Palette, width, height int, focused bool, drawer bool, now time.Time) []string {
	if width <= 0 || height <= 0 {
		return nil
	}
	ck := r.buildCacheKey(store, pal, width, height, focused, drawer, now)
	if r.cacheValid && len(r.cachedLines) == height && !r.renameActive {
		prev := r.cacheKey
		oldCursor := prev.cursor
		prev.cursor = ck.cursor
		if prev == ck {
			// Moving within the visible rows only changes the old and new highlights.
			if focused && oldCursor != ck.cursor {
				lines := slices.Clone(r.cachedLines)
				for y, idx := range r.renderedRows {
					if idx >= 0 && (idx == oldCursor || idx == ck.cursor) {
						lines[y] = r.renderRow(idx, r.items[idx], store, pal, width, focused, now)
					}
				}
				filtering := strings.TrimSpace(r.filterQuery) != "" || r.filterActive
				if height >= 7 && !(drawer && filtering) {
					lines[height-1] = r.renderFooterHint(pal, width)
				}
				r.cachedLines = lines
			}
			r.cacheKey = ck
			return r.cachedLines
		}
	}

	r.renameRowY = -1
	r.renameCursorX = -1
	out := make([]string, 0, height)
	rowMap := make([]int, 0, height)
	appendRow := func(line string, itemIdx int) {
		if len(out) < height {
			out = append(out, line)
			rowMap = append(rowMap, itemIdx)
		}
	}
	renderItem := func(idx int) string {
		it := r.items[idx]
		if r.renameActive && focused && it.key() == r.renameKey && (it.kind == railThreadRow || it.kind == railOpenRow) {
			return r.renderRenameRow(pal, width, len(out))
		}
		return r.renderRow(idx, it, store, pal, width, focused, now)
	}

	blank := pal.PaintSidebar(text.Spaces(width))
	sectionDivider := strings.Repeat("─", width)
	if pal != nil {
		sectionDivider = pal.PaintSidebar(pal.RailDividerInk.Paint(sectionDivider))
	}
	filtering := strings.TrimSpace(r.filterQuery) != "" || r.filterActive
	// Reserve the bottom footer row (plus hairline above hints when focused).
	bodyHeight := railContentHeightFor(height, focused, drawer, filtering)
	if r.lastBodyH != bodyHeight {
		r.lastBodyH = bodyHeight
		if bodyHeight > 0 {
			r.ensureVisible(bodyHeight)
		}
	}
	if bodyHeight <= 0 {
		for len(out) < height {
			appendRow(blank, -1)
		}
		r.renderedRows = rowMap
		r.cachedLines = out[:height]
		r.cacheKey = ck
		r.cacheValid = true
		return r.cachedLines
	}

	alloc := r.allocateSectionHeights(bodyHeight)
	for i := range r.sections {
		r.sections[i].allocH = alloc[i]
		r.sections[i].startY = -1
		r.sections[i].endY = -1
	}
	r.wsScrollAllocH, r.openAllocH = r.splitWorkspacesViewport(alloc[railSecWorkspaces])
	r.wsScrollStartY, r.wsScrollEndY = -1, -1
	r.openStartY, r.openEndY = -1, -1
	r.clampScrollAllocated()

	// Compute exact rows needed by PLANS + AGENTS so they stay pinned cleanly
	// at the bottom of the rail body (leaving bottomPad blank row above the hint bar).
	bottomRows := 0
	for secIdx := railSecPlans; secIdx < railSectionCount; secIdx++ {
		s := &r.sections[secIdx]
		if bodyHeight >= 5 {
			bottomRows++ // section divider
		}
		if s.headerIdx >= 0 && s.headerIdx < len(r.items) {
			bottomRows++
		}
		bodyLen := max(0, s.bodyEnd-s.bodyStart)
		bottomRows += min(s.allocH, bodyLen)
	}

	for secIdx := range r.sections {
		s := &r.sections[secIdx]
		if secIdx == railSecPlans {
			// Fill slack between WORKSPACES and pinned bottom PLANS/AGENTS sections.
			for len(out)+bottomRows < bodyHeight {
				appendRow(blank, -1)
			}
			r.wsScrollEndY = len(out)
			r.sections[railSecWorkspaces].endY = len(out)
		}
		if secIdx > 0 && bodyHeight >= 5 {
			appendRow(sectionDivider, -1)
		}
		s.startY = len(out)
		if s.headerIdx >= 0 && s.headerIdx < len(r.items) {
			appendRow(r.renderRow(s.headerIdx, r.items[s.headerIdx], store, pal, width, focused, now), s.headerIdx)
		}
		if secIdx == railSecWorkspaces {
			scrollLen := max(0, s.bodyEnd-r.wsScrollStart)
			if r.openHeaderIdx >= 0 && r.openAllocH > 0 && r.openHeaderIdx < len(r.items) {
				r.openStartY = len(out)
				appendRow(r.renderRow(r.openHeaderIdx, r.items[r.openHeaderIdx], store, pal, width, focused, now), r.openHeaderIdx)
				openBodyStart := r.openHeaderIdx + 1
				openBodyLen := max(0, r.wsScrollStart-openBodyStart)
				visOpen := min(max(0, r.openAllocH-1), openBodyLen)
				for row := 0; row < visOpen; row++ {
					idx := openBodyStart + r.openScroll + row
					if idx >= r.wsScrollStart || idx >= len(r.items) {
						break
					}
					appendRow(renderItem(idx), idx)
				}
				r.openEndY = len(out)
				if scrollLen > 0 && s.allocH >= 2 {
					appendRow(blank, -1)
				}
			}

			r.wsScrollStartY = len(out)
			visScroll := min(r.wsScrollAllocH, scrollLen)
			for row := 0; row < visScroll; row++ {
				idx := r.wsScrollStart + s.scroll + row
				if idx >= s.bodyEnd || idx >= len(r.items) {
					break
				}
				appendRow(renderItem(idx), idx)
			}
			r.wsScrollEndY = len(out)
			s.endY = len(out)
			continue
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

	for len(out) < height {
		appendRow(blank, -1)
	}
	if drawer && filtering {
		out[height-1] = r.RenderBrand(store, pal, width, true, now)
		rowMap[height-1] = -1
	} else if focused && height >= 8 {
		hintRow := r.renderFooterHint(pal, width)
		out[height-2] = sectionDivider
		rowMap[height-2] = -1
		out[height-1] = hintRow
		rowMap[height-1] = -1
	} else if focused && height >= 7 {
		hintRow := r.renderFooterHint(pal, width)
		out[height-1] = hintRow
		rowMap[height-1] = -1
	}
	r.renderedRows = rowMap
	r.cachedLines = out[:height]
	r.cacheKey = r.buildCacheKey(store, pal, width, height, focused, drawer, now)
	r.cacheValid = true
	return r.cachedLines
}

func (r *RailModel) footerBindings() []key.Binding {
	k := r.keys
	if r.cursor >= 0 && r.cursor < len(r.items) {
		switch r.items[r.cursor].kind {
		case railThreadRow:
			return []key.Binding{k.Open, k.Rename, k.NewThread, k.Filter, k.Help}
		case railOpenRow:
			return []key.Binding{k.Rename, k.DismissOpen, k.Open, k.Filter, k.Help}
		case railWorkspaceRow:
			return []key.Binding{k.foldHint, k.NewThread, k.Filter, k.Help}
		default:
			return []key.Binding{k.Open, k.foldHint, k.Filter, k.Help}
		}
	}
	return k.ShortHelp()
}

func (r *RailModel) renderFooterHint(pal *theme.Palette, width int) string {
	if r.renameActive {
		hint := " " +
			pal.InkSidebar(theme.RoleStrong, false, "↵") + " " +
			pal.InkSidebar(theme.RoleQuiet, false, "save · ") +
			pal.InkSidebar(theme.RoleStrong, false, "esc") + " " +
			pal.InkSidebar(theme.RoleQuiet, false, "cancel")
		return pal.PaintSidebar(text.Fit(hint, width))
	}
	if pal != nil && r.lastThemeRev != pal.Revision {
		r.lastThemeRev = pal.Revision
		r.help.Styles = pal.HelpStyles()
	}
	r.help.ShowAll = false
	r.help.SetWidth(max(1, width-2))
	return pal.PaintSidebar(text.Fit(" "+r.help.ShortHelpView(r.footerBindings()), width))
}

func renameWindow(buf []rune, cur, scroll, avail int) (start, end, cursorCell int) {
	if avail <= 0 {
		return 0, 0, 0
	}
	cur = max(0, min(cur, len(buf)))
	scroll = max(0, min(scroll, cur))
	runeW := func(ch rune) int {
		w := text.Width(string(ch))
		if w < 1 {
			return 1
		}
		return w
	}
	cursorNeed := 1
	if cur < len(buf) {
		cursorNeed = runeW(buf[cur])
	}
	// Advance scroll until the text before the cursor plus the cursor cell fits.
	for scroll < cur {
		w := text.Width(string(buf[scroll:cur]))
		if w+cursorNeed <= avail {
			break
		}
		scroll++
	}
	// Pull scroll left when deletions free room at the right edge so backspacing
	// from the end of a long title never leaves the visible field looking empty.
	for scroll > 0 && text.Width(string(buf[scroll-1:]))+1 <= avail {
		scroll--
	}
	used := 0
	end = scroll
	for end < len(buf) {
		rw := runeW(buf[end])
		if used+rw > avail {
			break
		}
		used += rw
		end++
	}
	cursorCell = text.Width(string(buf[scroll:cur]))
	if cursorCell >= avail {
		cursorCell = avail - 1
	}
	return scroll, end, max(0, cursorCell)
}

func (r *RailModel) renderRenameRow(pal *theme.Palette, width, screenY int) string {
	const prefixCols = 5 // "   › " (col 0 painted as accent "▎")
	prefix := "   " + pal.InkSidebar(theme.RoleAccent, true, "›") + " "
	avail := max(1, width-prefixCols-1)
	start, end, cursorCell := renameWindow(r.renameBuf, r.renameCursor, r.renameScroll, avail)
	r.renameScroll = start
	r.renameRowY = screenY
	r.renameCursorX = min(width-1, prefixCols+cursorCell)

	var field string
	if len(r.renameBuf) == 0 {
		field = pal.InkSidebar(theme.RoleQuiet, true, text.Truncate("Rename…", avail))
	} else {
		field = pal.InkSidebar(theme.RoleStrong, true, string(r.renameBuf[start:end]))
	}
	row := text.Fit(prefix+field, width)
	return pal.PaintSidebarSelectedBarRow(row, true)
}

func (r *RailModel) clampScroll(bodyHeight int) {
	if bodyHeight > 0 {
		alloc := r.allocateSectionHeights(bodyHeight)
		for i := range r.sections {
			r.sections[i].allocH = alloc[i]
		}
		r.wsScrollAllocH, r.openAllocH = r.splitWorkspacesViewport(alloc[railSecWorkspaces])
	}
	r.clampScrollAllocated()
}

func (r *RailModel) clampScrollAllocated() {
	ws := &r.sections[railSecWorkspaces]
	wsScrollLen := max(0, ws.bodyEnd-r.wsScrollStart)
	if r.wsScrollAllocH <= 0 || wsScrollLen <= r.wsScrollAllocH {
		ws.scroll = 0
	} else {
		maxScroll := max(0, wsScrollLen-r.wsScrollAllocH)
		ws.scroll = max(0, min(ws.scroll, maxScroll))
	}
	r.scroll = ws.scroll

	if r.openHeaderIdx >= 0 {
		openBodyLen := max(0, r.wsScrollStart-(r.openHeaderIdx+1))
		openBodyAlloc := max(0, r.openAllocH-1)
		if openBodyAlloc <= 0 || openBodyLen <= openBodyAlloc {
			r.openScroll = 0
		} else {
			maxScroll := max(0, openBodyLen-openBodyAlloc)
			r.openScroll = max(0, min(r.openScroll, maxScroll))
		}
	} else {
		r.openScroll = 0
	}

	for i := railSecPlans; i < railSectionCount; i++ {
		s := &r.sections[i]
		bodyLen := max(0, s.bodyEnd-s.bodyStart)
		if s.allocH <= 0 || bodyLen <= s.allocH {
			s.scroll = 0
			continue
		}
		maxScroll := max(0, bodyLen-s.allocH)
		s.scroll = max(0, min(s.scroll, maxScroll))
	}
}

func (r *RailModel) ensureVisible(bodyHeight int) {
	if bodyHeight > 0 {
		alloc := r.allocateSectionHeights(bodyHeight)
		for i := range r.sections {
			r.sections[i].allocH = alloc[i]
		}
		r.wsScrollAllocH, r.openAllocH = r.splitWorkspacesViewport(alloc[railSecWorkspaces])
	}
	if secIdx := r.sectionForItem(r.cursor); secIdx >= 0 {
		s := &r.sections[secIdx]
		if secIdx == railSecWorkspaces {
			if r.cursor >= r.wsScrollStart && r.cursor < s.bodyEnd && r.wsScrollAllocH > 0 {
				rel := r.cursor - r.wsScrollStart
				if rel < s.scroll {
					s.scroll = rel
				}
				if rel >= s.scroll+r.wsScrollAllocH {
					s.scroll = rel - r.wsScrollAllocH + 1
				}
			} else if r.openHeaderIdx >= 0 && r.cursor > r.openHeaderIdx && r.cursor < r.wsScrollStart {
				openBodyAlloc := max(0, r.openAllocH-1)
				if openBodyAlloc > 0 {
					rel := r.cursor - (r.openHeaderIdx + 1)
					if rel < r.openScroll {
						r.openScroll = rel
					}
					if rel >= r.openScroll+openBodyAlloc {
						r.openScroll = rel - openBodyAlloc + 1
					}
				}
			}
		} else if r.cursor >= s.bodyStart && r.cursor < s.bodyEnd && s.allocH > 0 {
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

func renderBrandActivity(running int, frame uint64, reducedMotion bool, pal *theme.Palette) string {
	if running <= 0 {
		return ""
	}
	if reducedMotion {
		frame = 0
	}
	const steps = len(brandWaveSteps)
	phase := int(frame % uint64(steps*brandWaveCols))
	heights := brandWaveSteps[phase%steps]
	offset := phase / steps
	styles := pal.V2()
	var b strings.Builder
	for col := range brandWaveCols {
		level := heights[(col+brandWaveCols-offset)%brandWaveCols]
		b.WriteString(styles.BrandWave[level])
	}
	b.WriteByte(' ')
	b.WriteString(pal.Ink(theme.RoleRunning, strconv.Itoa(running)))
	return b.String()
}

type railBrandCacheKey struct {
	runningCount int
	waveFrame    uint64
	width        int
	drawer       bool
	themeRev     uint64
	filterActive bool
	filterQuery  string
	connected    bool
	uptimeLabel  string
}

// RenderBrand renders the left brand segment ("HUSH  ● up Nh" or "/ filter")
// for the full-width top header band.
func (r *RailModel) RenderBrand(store *Store, pal *theme.Palette, width int, drawer bool, now time.Time) string {
	var themeRev uint64
	if pal != nil {
		themeRev = pal.Revision
	}
	uptimeLabel := ""
	if !drawer && store.Connected && !store.StartedAt.IsZero() && now.After(store.StartedAt) {
		uptimeLabel = FormatShortElapsed(now.Sub(store.StartedAt))
	}
	bk := railBrandCacheKey{
		runningCount: store.RunningThreadCount(),
		waveFrame:    r.waveFrame,
		width:        width,
		drawer:       drawer,
		themeRev:     themeRev,
		filterActive: r.filterActive,
		filterQuery:  r.filterQuery,
		connected:    store.Connected,
		uptimeLabel:  uptimeLabel,
	}
	if r.brandCacheOK && r.brandCacheKey == bk {
		return r.brandCacheVal
	}

	st := pal.V2()
	var line string
	if r.filterActive || r.filterQuery != "" {
		q := text.Truncate(text.OneLine(r.filterQuery), max(1, width-7))
		left := "   " + pal.Ink(theme.RoleAccent, "/") + " " + pal.Ink(theme.RoleStrong, q)
		right := pal.Ink(theme.RoleQuiet, "esc") + " "
		line = joinLeftRight(left, right, width)
	} else {
		// Align "HUSH" text at col 3 (2 leading spaces + 1 cell pill left padding)
		// so it lines up with rail content ("WORKSPACES", "open", workspace names).
		left := "  " + st.BrandBadge.Render("HUSH")
		if bk.runningCount > 0 {
			left += " " + renderBrandActivity(bk.runningCount, r.waveFrame, r.reducedMotion, pal)
		}
		// Keep the wave and count fixed; shorten the status when space is tight.
		var mark, label string
		switch {
		case drawer:
			mark, label = pal.Ink(theme.RoleQuiet, "esc"), "close"
		case !store.Connected:
			mark, label = pal.Ink(theme.RoleQuiet, "○"), "offline"
		default:
			mark, label = pal.Ink(theme.RoleAccent, "●"), "online"
			if uptimeLabel != "" {
				label = "up " + uptimeLabel
			}
		}
		right := mark + " "
		room := width - text.Width(left) - text.Width(right) - 2 // gap and trailing space
		if len(label) > room && store.Connected && !drawer {
			label = uptimeLabel
		}
		if label != "" && len(label) <= room {
			right += pal.Ink(theme.RoleQuiet, label) + " "
		}
		line = joinLeftRight(left, right, width)
	}
	line = pal.PaintChrome(line)
	r.brandCacheKey = bk
	r.brandCacheVal = line
	r.brandCacheOK = true
	return line
}

func renderOpenCollapsedSummary(store *Store, pal *theme.Palette, spin string, selected bool) string {
	input, running, unread := store.AttentionCounts()
	var parts []string
	if running > 0 {
		parts = append(parts, pal.InkSidebar(theme.RoleRunning, selected, fmt.Sprintf("%s%d", spin, running)))
	}
	if input > 0 {
		parts = append(parts, pal.InkSidebar(theme.RoleWarning, selected, fmt.Sprintf("⏎%d", input)))
	}
	if unread > 0 {
		parts = append(parts, pal.InkSidebar(theme.RoleSuccess, selected, fmt.Sprintf("✓%d", unread)))
	}
	return strings.Join(parts, " ")
}

func (r *RailModel) renderRow(idx int, it railItem, store *Store, pal *theme.Palette, width int, focused bool, now time.Time) string {
	isSelected := focused && idx == r.cursor
	spin := SpinnerGlyph(now, r.disableSpinner)

	switch it.kind {
	case railOpenHeader:
		expanded := store.OpenRowExpanded || strings.TrimSpace(r.filterQuery) != ""
		arrow := "▾"
		if !expanded {
			arrow = "▸"
		}
		var right string
		if expanded {
			right = pal.InkSidebar(theme.RoleQuiet, isSelected, strconv.Itoa(it.hiddenCount)) + " "
		} else if summary := renderOpenCollapsedSummary(store, pal, spin, isSelected); summary != "" {
			right = summary + " "
		}
		left := " " + pal.InkSidebar(theme.RoleQuiet, isSelected, arrow) + " " + pal.InkSidebar(theme.RoleStrong, isSelected, "open")
		row := joinLeftRight(left, right, width)
		if isSelected {
			return pal.PaintSidebarSelectedBarRow(row, true)
		}
		return pal.PaintSidebarGroup(row)

	case railOpenRow:
		isActive := it.isCurrent && r.activePlanID == "" && !r.activeAgentID.Valid()
		rowSelected := isSelected || (isActive && !focused)
		glyph := openRowGlyph(it.attention, pal, spin, rowSelected)

		var right string
		switch it.attention {
		case AttentionInput, AttentionRunning:
			if d := store.ThreadAttentionElapsed(it.threadID, it.attention, now); d >= time.Second {
				right = pal.InkSidebar(theme.RoleQuiet, rowSelected, FormatShortElapsed(d)) + " "
			}
		case AttentionUnread:
			right = pal.InkSidebar(theme.RoleQuiet, rowSelected, "new") + " "
		}

		prefix := "   "
		rightW := text.Width(right)
		labelRoom := max(1, width-6-rightW)
		wsPrefix := it.workspaceName
		if it.workspaceID != "" && it.workspaceID == store.ActiveWorkspaceID() {
			wsPrefix = "" // omit workspace: prefix for threads in the current workspace
		}
		label := formatOpenLabel(wsPrefix, it.label, isActive || isSelected, rowSelected, labelRoom, pal)
		row := joinLeftRight(prefix+glyph+" "+label, right, width)
		if rowSelected {
			return pal.PaintSidebarSelectedBarRow(row, true)
		}
		return pal.PaintSidebarGroup(row)

	case railMoreOpenRow:
		label := text.Truncate(it.label, max(1, width-5))
		row := text.Fit("   "+pal.InkSidebar(theme.RoleQuiet, isSelected, label), width)
		if isSelected {
			return pal.PaintSidebarSelectedBarRow(row, true)
		}
		return pal.PaintSidebarGroup(row)

	case railSubheader:
		return pal.PaintSidebar(text.Fit("   "+pal.InkSidebar(theme.RoleQuiet, false, text.Truncate(it.label, max(1, width-4))), width))

	case railSectionHeader:
		arrow := "▾"
		if store.WorkspacesSectionCollapsed {
			arrow = "▸"
		}
		left := " " + pal.InkSidebar(theme.RoleQuiet, isSelected, arrow) + " " + pal.InkSidebar(theme.RoleSecondary, isSelected, it.label)
		right := pal.InkSidebar(theme.RoleQuiet, isSelected, strconv.Itoa(len(store.Workspaces))) + " "
		row := joinLeftRight(left, right, width)
		if isSelected {
			return pal.PaintSidebarSelectedBarRow(row, true)
		}
		return pal.PaintSidebar(row)

	case railWorkspaceRow:
		expanded := it.workspaceID == store.ExpandedWorkspaceID

		var right string
		if expanded {
			var parts []string
			if it.workspaceID == store.FocusedWorkspaceID {
				if n := store.ChangedFileCount(); n > 0 {
					parts = append(parts, pal.InkSidebar(theme.RoleQuiet, isSelected, fmt.Sprintf("±%d", n)))
				}
			}
			if !r.plusSelectedOnly || isSelected {
				parts = append(parts, pal.InkSidebar(theme.RoleAccent, isSelected, "+"))
			}
			if len(parts) > 0 {
				right = strings.Join(parts, " ") + " "
			}
		} else if isSelected && !r.plusSelectedOnly {
			right = pal.InkSidebar(theme.RoleAccent, isSelected, "+") + " "
		}

		hasAttention := store.WorkspaceHasAttention(it.workspaceID)
		dotReserve := 0
		if hasAttention {
			dotReserve = 2 // " ·"
		}
		rightW := text.Width(right)
		nameRoom := max(1, width-rightW-4-dotReserve)
		name := text.Truncate(text.OneLine(it.label), nameRoom)
		dot := ""
		if hasAttention {
			dot = " " + pal.InkSidebar(theme.RoleQuiet, isSelected, "·")
		}
		var left string
		if expanded {
			left = " " + pal.InkSidebar(theme.RoleQuiet, isSelected, "▾") + " " + pal.InkSidebar(theme.RoleStrong, isSelected, name) + dot
		} else {
			left = " " + pal.InkSidebar(theme.RoleQuiet, isSelected, "▸") + " " + pal.InkSidebar(theme.RoleSecondary, isSelected, name) + dot
		}
		row := joinLeftRight(left, right, width)
		if isSelected {
			return pal.PaintSidebarSelectedBarRow(row, true)
		}
		return pal.PaintSidebar(row)

	case railThreadRow:
		info := store.Threads[it.threadID]
		isActive := it.threadID == store.ActiveThreadID && r.activePlanID == "" && !r.activeAgentID.Valid()
		att := store.ThreadAttention(it.threadID)
		glyph := threadAttentionGlyphSpin(info, att, pal, spin, isSelected)

		var badge string
		if att == AttentionRunning && !isActive {
			if d := store.ThreadElapsed(it.threadID, now); d >= time.Second {
				badge = pal.InkSidebar(theme.RoleQuiet, isSelected, FormatShortElapsed(d)) + " "
			}
		} else if att == AttentionInput {
			badge = pal.InkSidebar(theme.RoleWarning, isSelected, "input") + " "
		} else if att == AttentionUnread {
			badge = pal.InkSidebar(theme.RoleSuccess, isSelected, "new") + " "
		}

		prefix := "   "
		if isActive && !isSelected && !pal.Fills {
			prefix = " " + pal.InkSidebar(theme.RoleAccent, false, "›") + " "
		}
		badgeW := text.Width(badge)
		titleRoom := max(1, width-6-badgeW)
		title := text.Truncate(it.label, titleRoom)
		switch {
		case isActive || isSelected:
			title = pal.InkSidebar(theme.RoleStrong, isSelected, title)
		case att == AttentionUnread || att == AttentionInput:
			title = pal.InkSidebar(theme.RoleNormal, isSelected, title)
		default:
			title = pal.InkSidebar(theme.RoleSecondary, isSelected, title)
		}
		row := joinLeftRight(prefix+glyph+" "+title, badge, width)
		if isSelected {
			return pal.PaintSidebarSelectedBarRow(row, true)
		}
		return pal.PaintSidebar(row)

	case railMoreWorkspacesRow, railMoreThreadsRow:
		label := text.Truncate(it.label, max(1, width-5))
		row := text.Fit("   "+pal.InkSidebar(theme.RoleQuiet, isSelected, label), width)
		if isSelected {
			return pal.PaintSidebarSelectedBarRow(row, true)
		}
		return pal.PaintSidebar(row)

	case railPlansHeader:
		arrow := "▸"
		if store.PlansSectionExpanded {
			arrow = "▾"
		}
		plans := store.RailPlans()
		var right string
		switch {
		case plans.RunningCount > 0:
			right = pal.InkSidebar(theme.RoleRunning, isSelected, fmt.Sprintf("%s %d", spin, plans.RunningCount)) +
				pal.InkSidebar(theme.RoleQuiet, isSelected, fmt.Sprintf(" · %d open", plans.OpenCount)) + " "
		case plans.OpenCount > 0:
			right = pal.InkSidebar(theme.RoleQuiet, isSelected, fmt.Sprintf("%d open", plans.OpenCount)) + " "
		case plans.ClosedCount > 0:
			right = pal.InkSidebar(theme.RoleQuiet, isSelected, fmt.Sprintf("%d closed", plans.ClosedCount)) + " "
		}
		left := " " + pal.InkSidebar(theme.RoleQuiet, isSelected, arrow) + " " + pal.InkSidebar(theme.RoleSecondary, isSelected, it.label)
		row := joinLeftRight(left, right, width)
		if isSelected {
			return pal.PaintSidebarSelectedBarRow(row, true)
		}
		return pal.PaintSidebar(row)

	case railPlanRow:
		isOpened := r.activePlanID != "" && r.activePlanID == it.planID
		glyph := pal.InkSidebar(theme.RoleQuiet, isSelected, "○")
		rightRole := theme.RoleQuiet
		if it.running {
			glyph = pal.InkSidebar(theme.RoleRunning, isSelected, spin)
			if strings.Contains(it.rightLabel, "/") {
				rightRole = theme.RoleRunning
			}
		}
		right := pal.InkSidebar(rightRole, isSelected, text.Truncate(it.rightLabel, 10)) + " "
		prefix := "   "
		if isOpened && !isSelected && !pal.Fills {
			prefix = " " + pal.InkSidebar(theme.RoleAccent, false, "›") + " "
		}
		titleRoom := max(1, width-text.Width(right)-6)
		title := text.Truncate(it.label, titleRoom)
		if isOpened || isSelected {
			title = pal.InkSidebar(theme.RoleStrong, isSelected, title)
		} else if it.running {
			title = pal.InkSidebar(theme.RoleNormal, isSelected, title)
		} else {
			title = pal.InkSidebar(theme.RoleSecondary, isSelected, title)
		}
		row := joinLeftRight(prefix+glyph+" "+title, right, width)
		if isSelected {
			return pal.PaintSidebarSelectedBarRow(row, true)
		}
		return pal.PaintSidebar(row)

	case railPlanPendingRow:
		label := text.Truncate(it.label, max(1, width-6))
		row := text.Fit("     "+pal.InkSidebar(theme.RoleQuiet, isSelected, label), width)
		if isSelected {
			return pal.PaintSidebarSelectedBarRow(row, true)
		}
		return pal.PaintSidebar(row)

	case railPlanClosedRow:
		label := text.Truncate(it.label, max(1, width-4))
		row := text.Fit("   "+pal.InkSidebar(theme.RoleQuiet, isSelected, label), width)
		if isSelected {
			return pal.PaintSidebarSelectedBarRow(row, true)
		}
		return pal.PaintSidebar(row)

	case railAgentsHeader:
		arrow := "▸"
		if store.AgentsSectionExpanded {
			arrow = "▾"
		}
		liveCount := store.LiveSubagentCount()
		var right string
		if liveCount > 0 {
			right = pal.InkSidebar(theme.RoleRunning, isSelected, fmt.Sprintf("%s %d", spin, liveCount)) + " "
		} else if len(store.Subagents) > 0 {
			right = pal.InkSidebar(theme.RoleQuiet, isSelected, strconv.Itoa(len(store.Subagents))) + " "
		} else {
			right = pal.InkSidebar(theme.RoleQuiet, isSelected, "none") + " "
		}
		left := " " + pal.InkSidebar(theme.RoleQuiet, isSelected, arrow) + " " + pal.InkSidebar(theme.RoleSecondary, isSelected, it.label)
		row := joinLeftRight(left, right, width)
		if isSelected {
			return pal.PaintSidebarSelectedBarRow(row, true)
		}
		return pal.PaintSidebar(row)

	case railAgentRow:
		isOpened := r.activeAgentID.Valid() && r.activeAgentID == it.workerID
		info, _ := store.FindSubagent(it.workerID)
		glyph := pal.InkSidebar(theme.RoleQuiet, isSelected, "○")
		right := ""
		switch {
		case info.Worker.Active():
			glyph = pal.InkSidebar(theme.RoleRunning, isSelected, spin)
			if !info.StartedAt.IsZero() {
				right = pal.InkSidebar(theme.RoleQuiet, isSelected, FormatShortElapsed(now.Sub(info.StartedAt))) + " "
			}
		case info.Worker.Status == "ok":
			glyph = pal.InkSidebar(theme.RoleSuccess, isSelected, "✓")
		case info.Worker.Status != "":
			glyph = pal.InkSidebar(theme.RoleError, isSelected, "✗")
		}
		titleRoom := max(1, width-text.Width(right)-4)
		title := text.Truncate(it.label, titleRoom)
		if isOpened || isSelected {
			title = pal.InkSidebar(theme.RoleStrong, isSelected, title)
		} else if info.Worker.Active() {
			title = pal.InkSidebar(theme.RoleNormal, isSelected, title)
		} else {
			title = pal.InkSidebar(theme.RoleSecondary, isSelected, title)
		}
		row := joinLeftRight(" "+glyph+" "+title, right, width)
		if isSelected {
			return pal.PaintSidebarSelectedBarRow(row, true)
		}
		return pal.PaintSidebar(row)

	case railAgentSubRow:
		sub := text.Truncate(it.label, max(1, width-4))
		return pal.PaintSidebar(text.Fit("   "+pal.InkSidebar(theme.RoleQuiet, false, sub), width))

	case railEmptyHint:
		hint := text.Truncate(it.label, max(1, width-4))
		return pal.PaintSidebar(text.Fit("   "+pal.InkSidebar(theme.RoleQuiet, false, hint), width))
	}
	return pal.PaintSidebar(text.Spaces(width))
}

func openRowGlyph(att AttentionKind, pal *theme.Palette, spin string, selected bool) string {
	switch att {
	case AttentionInput:
		return pal.InkSidebar(theme.RoleWarning, selected, "⏎")
	case AttentionRunning:
		return pal.InkSidebar(theme.RoleRunning, selected, spin)
	case AttentionUnread:
		return pal.InkSidebar(theme.RoleSuccess, selected, "✓")
	default:
		return " " // no glyph if idle
	}
}

// formatOpenLabel formats "<workspace>:<thread>" within avail cells, styling
// the workspace prefix in Dim (RoleQuiet) and thread title in Secondary
// (RoleSecondary) or Primary bold (RoleStrong) for the current thread.
func formatOpenLabel(wsName, title string, isCurrent, selected bool, avail int, pal *theme.Palette) string {
	titleRole := theme.RoleSecondary
	if isCurrent {
		titleRole = theme.RoleStrong
	}
	ws := text.OneLine(wsName)
	th := text.OneLine(title)
	if ws == "" || avail <= 3 {
		return pal.InkSidebar(titleRole, selected, text.Truncate(th, max(1, avail)))
	}
	wsW := text.Width(ws)
	thW := text.Width(th)
	if wsW+1+thW <= avail {
		return pal.InkSidebar(theme.RoleQuiet, selected, ws+":") + pal.InkSidebar(titleRole, selected, th)
	}
	// Preserve at least half the width (up to 6+ cells) for the thread title.
	minTitle := min(avail-2, max(6, avail/2))
	maxWS := max(1, avail-1-minTitle)
	if wsW > maxWS {
		ws = text.Truncate(ws, maxWS)
		wsW = text.Width(ws)
	}
	titleRoom := max(1, avail-wsW-1)
	th = text.Truncate(th, titleRoom)
	return pal.InkSidebar(theme.RoleQuiet, selected, ws+":") + pal.InkSidebar(titleRole, selected, th)
}

func threadAttentionGlyph(info *ThreadInfo, att AttentionKind, pal *theme.Palette) string {
	return threadAttentionGlyphSpin(info, att, pal, "◐", false)
}

func threadAttentionGlyphSpin(info *ThreadInfo, att AttentionKind, pal *theme.Palette, spin string, selected bool) string {
	switch att {
	case AttentionInput:
		if info != nil && info.Status == "failed" {
			return pal.InkSidebar(theme.RoleError, selected, "✗")
		}
		return pal.InkSidebar(theme.RoleWarning, selected, "⏎")
	case AttentionRunning:
		return pal.InkSidebar(theme.RoleRunning, selected, spin)
	case AttentionUnread:
		return pal.InkSidebar(theme.RoleSuccess, selected, "✓")
	}
	if info == nil {
		return pal.InkSidebar(theme.RoleQuiet, selected, "○")
	}
	switch info.Status {
	case "done":
		return pal.InkSidebar(theme.RoleSuccess, selected, "✓")
	case "failed":
		return pal.InkSidebar(theme.RoleError, selected, "✗")
	default:
		return pal.InkSidebar(theme.RoleQuiet, selected, "○")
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
