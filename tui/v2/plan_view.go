package v2

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/markdown"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

// PlanViewModel renders the plan step view inside the main pane while the left
// rail remains visible. Supports step navigation, multi-select, running, live
// subagent tail, run history (h), refresh (r), full-width toggle (f), and Esc.
type planFooterCacheKey struct {
	width    int
	themeRev uint64
	ctxKnown bool
	ctxPct   int
}

type workerTailCacheKey struct {
	workerID        sdk.ID
	status          string
	cwd             string
	text            string
	width           int
	maxLines        int
	themeRev        uint64
	emptyElapsedSec int
}

type workerTailCache struct {
	key         workerTailCacheKey
	lines       []string
	valid       bool
	stream      markdown.Stream
	prefixEnd   int
	prefixText  string
	prefixLines []string
	lastWidth   int
	lastTheme   uint64
	lastWorker  sdk.ID
	lastCWD     string
}

func (c *workerTailCache) render(w sdk.Subagent, pal *theme.Palette, width, maxLines int, now, started time.Time) []string {
	if maxLines <= 0 {
		return nil
	}
	var themeRev uint64
	if pal != nil {
		themeRev = pal.Revision
	}
	raw := strings.TrimSpace(w.Text)
	emptySec := 0
	if raw == "" && !started.IsZero() {
		emptySec = int(now.Sub(started).Seconds())
	}
	ck := workerTailCacheKey{
		workerID:        w.ID,
		status:          w.Status,
		cwd:             w.CWD,
		text:            raw,
		width:           width,
		maxLines:        maxLines,
		themeRev:        themeRev,
		emptyElapsedSec: emptySec,
	}
	if c.valid && c.key == ck {
		return c.lines
	}

	bodyW := max(10, width-3)
	if raw == "" {
		elapsed := ""
		if !started.IsZero() {
			elapsed = " · " + FormatElapsed(now.Sub(started))
		}
		out := []string{text.Fit(" "+pal.Ink(theme.RoleLive, "● "+text.OneLine(w.Status)+elapsed), width)}
		c.key, c.lines, c.valid = ck, out, true
		return out
	}

	safe := text.SafeText(raw)
	md := markdown.Renderer{Palette: pal, Workspace: w.CWD}
	proseW := max(6, bodyW-2)
	accentBar := " " + pal.Ink(theme.RoleAccent, "│ ")

	// Reuse rendered prefix up to the last completed tool-call line when append-only.
	canReuse := c.lastWorker == w.ID && c.lastWidth == width && c.lastTheme == themeRev &&
		c.lastCWD == w.CWD && c.prefixEnd > 0 && c.prefixEnd <= len(safe) &&
		strings.HasPrefix(safe, c.prefixText)
	if !canReuse {
		c.prefixEnd = 0
		c.prefixText = ""
		c.prefixLines = nil
		c.stream = markdown.Stream{}
		c.lastWorker = w.ID
		c.lastWidth = width
		c.lastTheme = themeRev
		c.lastCWD = w.CWD
	}

	all := append([]string(nil), c.prefixLines...)
	tail := safe[c.prefixEnd:]
	var proseBuf []string
	flushProse := func(useStream bool) {
		if len(proseBuf) == 0 {
			return
		}
		src := strings.Join(proseBuf, "\n")
		var rendered []string
		if useStream {
			rendered = c.stream.Render(md, src, proseW, false)
		} else {
			rendered = md.Render(src, proseW, false)
		}
		for _, wl := range rendered {
			all = append(all, text.Fit(accentBar+wl, width))
		}
		proseBuf = proseBuf[:0]
	}

	pos := 0
	for pos < len(tail) {
		nl := strings.IndexByte(tail[pos:], '\n')
		var line string
		var nextPos int
		if nl < 0 {
			line = tail[pos:]
			nextPos = len(tail)
		} else {
			line = tail[pos : pos+nl]
			nextPos = pos + nl + 1
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "→ ") {
			flushProse(false)
			toolLine := "▸ " + strings.TrimPrefix(trimmed, "→ ")
			role := theme.RoleQuiet
			if strings.HasSuffix(trimmed, "· failed") {
				role = theme.RoleError
			}
			all = append(all, text.Fit(" "+pal.Ink(role, text.Truncate(toolLine, bodyW)), width))
			if nl >= 0 {
				// Completed tool line is a safe stable prefix boundary.
				c.prefixEnd += nextPos
				c.prefixText = safe[:c.prefixEnd]
				c.prefixLines = append([]string(nil), all...)
				c.stream = markdown.Stream{}
				tail = tail[nextPos:]
				pos = 0
				continue
			}
		} else {
			proseBuf = append(proseBuf, line)
		}
		pos = nextPos
	}
	flushProse(true)

	if len(all) > maxLines {
		all = all[len(all)-maxLines:]
	}
	c.key, c.lines, c.valid = ck, all, true
	return all
}

type PlanViewModel struct {
	keys PlanKeys
	help help.Model

	planID           string
	workspace        string
	stepCursor       int
	stepScroll       int
	selectedSteps    map[string]bool
	historyMode      bool
	historyCursor    int
	fullDetail       bool
	detailScroll     int
	lastThemeRev     uint64
	fromRailKey      string
	stepRowMap       []int // maps body-relative Y -> step index (or -1)
	selectableRects  []selRect
	lastLeftW        int
	lastBodyH        int
	tailCache        workerTailCache
	headerCacheKey   planHeaderCacheKey
	headerCacheVal   string
	headerCacheValid bool
	footerCacheKey   planFooterCacheKey
	footerCacheVal   string
	footerCacheValid bool
}

func NewPlanViewModel(keys PlanKeys, pal *theme.Palette) PlanViewModel {
	h := help.New()
	h.ShortSeparator = "  "
	if pal != nil {
		h.Styles = pal.HelpStyles()
	}
	return PlanViewModel{
		keys:          keys,
		help:          h,
		selectedSteps: make(map[string]bool),
	}
}

func (pv *PlanViewModel) Open(planID, fromRailKey string, plan *sdk.Plan, workspace ...string) {
	pv.planID = planID
	pv.workspace = ""
	if len(workspace) != 0 {
		pv.workspace = workspace[0]
	}
	if pv.workspace == "" && plan != nil {
		pv.workspace = plan.Workspace
	}
	pv.fromRailKey = fromRailKey
	pv.stepCursor = 0
	pv.stepScroll = 0
	pv.historyMode = false
	pv.historyCursor = 0
	pv.fullDetail = false
	pv.detailScroll = 0
	clear(pv.selectedSteps)
	pv.focusRunningStep(plan)
}

func (pv *PlanViewModel) FromRailKey() string { return pv.fromRailKey }
func (pv *PlanViewModel) Workspace() string   { return pv.workspace }

func (pv *PlanViewModel) planWorkspace(plan *sdk.Plan) string {
	if plan != nil && plan.Workspace != "" {
		return plan.Workspace
	}
	return pv.workspace
}

func (pv *PlanViewModel) focusRunningStep(plan *sdk.Plan) {
	if plan == nil {
		return
	}
	for i, st := range plan.Steps {
		if plan.Running(st.ID) != nil {
			pv.stepCursor = i
			return
		}
	}
	for i, st := range plan.Steps {
		if st.Status != "done" {
			pv.stepCursor = i
			return
		}
	}
}

func (pv *PlanViewModel) SyncPlan(plan *sdk.Plan) {
	if plan != nil && plan.Workspace != "" {
		pv.workspace = plan.Workspace
	}
	if plan == nil || len(plan.Steps) == 0 {
		pv.stepCursor = 0
		clear(pv.selectedSteps)
		return
	}
	if pv.stepCursor >= len(plan.Steps) {
		pv.stepCursor = len(plan.Steps) - 1
	}
	if pv.stepCursor < 0 {
		pv.stepCursor = 0
	}
	if len(pv.selectedSteps) == 0 {
		return
	}
	// Prune selections for steps that became done, running, or removed.
	valid := make(map[string]bool, len(plan.Steps))
	for _, st := range plan.Steps {
		if st.Status != "done" && plan.Running(st.ID) == nil {
			valid[st.ID] = true
		}
	}
	for id := range pv.selectedSteps {
		if !valid[id] {
			delete(pv.selectedSteps, id)
		}
	}
}

func (pv *PlanViewModel) SyncTheme(pal *theme.Palette) {
	if pal == nil || pv.lastThemeRev == pal.Revision {
		return
	}
	pv.lastThemeRev = pal.Revision
	pv.help.Styles = pal.HelpStyles()
}

// HandleClick selects a clicked step row (or opens a clicked history run thread)
// using body-relative Y coordinates (0 = first row of the body band).
func (pv PlanViewModel) HandleClick(localX, bodyY int, store *Store) (PlanViewModel, tea.Cmd) {
	if bodyY < 0 {
		return pv, nil
	}
	if pv.lastBodyH > 0 && bodyY >= pv.lastBodyH {
		return pv, nil
	}
	if pv.historyMode {
		idx := bodyY - 2
		if idx >= 0 && idx < len(store.ActivePlanHistory) {
			pv.historyCursor = idx
			if run := store.ActivePlanHistory[idx]; run.ThreadID.Valid() {
				id := run.ThreadID
				return pv, func() tea.Msg { return SwitchThreadMsg{ThreadID: id} }
			}
		}
		return pv, nil
	}
	if !pv.fullDetail && pv.lastLeftW > 0 && localX < pv.lastLeftW && bodyY >= 0 && bodyY < len(pv.stepRowMap) {
		if stepIdx := pv.stepRowMap[bodyY]; stepIdx >= 0 {
			pv.stepCursor = stepIdx
			pv.detailScroll = 0
		}
	}
	return pv, nil
}

func (pv PlanViewModel) Update(msg tea.Msg, store *Store) (PlanViewModel, tea.Cmd) {
	if wm, ok := msg.(tea.MouseWheelMsg); ok {
		switch wm.Mouse().Button {
		case tea.MouseWheelUp:
			return pv.Update(tea.KeyPressMsg{Code: tea.KeyUp}, store)
		case tea.MouseWheelDown:
			return pv.Update(tea.KeyPressMsg{Code: tea.KeyDown}, store)
		}
		return pv, nil
	}
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return pv, nil
	}
	plan := store.ActivePlan

	switch {
	case key.Matches(k, pv.keys.Back):
		if pv.historyMode {
			pv.historyMode = false
			return pv, nil
		}
		if pv.fullDetail {
			pv.fullDetail = false
			return pv, nil
		}
		return pv, func() tea.Msg { return ClosePlanViewMsg{} }

	case key.Matches(k, pv.keys.Full):
		pv.fullDetail = !pv.fullDetail
		pv.detailScroll = 0
		return pv, nil

	case key.Matches(k, pv.keys.Refresh):
		id, workspace := pv.planID, pv.planWorkspace(plan)
		return pv, func() tea.Msg { return PlanRefreshMsg{PlanID: id, Workspace: workspace} }

	case key.Matches(k, pv.keys.History):
		pv.historyMode = !pv.historyMode
		pv.historyCursor = 0
		if pv.historyMode && pv.planID != "" {
			id, workspace := pv.planID, pv.planWorkspace(plan)
			return pv, func() tea.Msg { return PlanHistoryRequestMsg{PlanID: id, Workspace: workspace} }
		}
		return pv, nil

	case key.Matches(k, pv.keys.Up):
		if pv.historyMode {
			if pv.historyCursor > 0 {
				pv.historyCursor--
			}
		} else if plan != nil && len(plan.Steps) > 0 {
			if pv.stepCursor > 0 {
				pv.stepCursor--
				pv.detailScroll = 0
			}
		}
		return pv, nil

	case key.Matches(k, pv.keys.Down):
		if pv.historyMode {
			if pv.historyCursor+1 < len(store.ActivePlanHistory) {
				pv.historyCursor++
			}
		} else if plan != nil && len(plan.Steps) > 0 {
			if pv.stepCursor+1 < len(plan.Steps) {
				pv.stepCursor++
				pv.detailScroll = 0
			}
		}
		return pv, nil

	case key.Matches(k, pv.keys.Select):
		if pv.historyMode || plan == nil || pv.stepCursor < 0 || pv.stepCursor >= len(plan.Steps) {
			return pv, nil
		}
		if !store.PlanMatchesFocusedWorkspace(plan.Workspace) || plan.Closed {
			return pv, nil
		}
		st := plan.Steps[pv.stepCursor]
		if st.Status == "done" || plan.Running(st.ID) != nil {
			return pv, nil
		}
		if pv.selectedSteps[st.ID] {
			delete(pv.selectedSteps, st.ID)
		} else {
			pv.selectedSteps[st.ID] = true
		}
		return pv, nil

	case key.Matches(k, pv.keys.Open):
		if pv.historyMode {
			if pv.historyCursor >= 0 && pv.historyCursor < len(store.ActivePlanHistory) {
				run := store.ActivePlanHistory[pv.historyCursor]
				if run.ThreadID.Valid() {
					id := run.ThreadID
					return pv, func() tea.Msg { return SwitchThreadMsg{ThreadID: id} }
				}
			}
			return pv, nil
		}
		if plan == nil || pv.stepCursor < 0 || pv.stepCursor >= len(plan.Steps) {
			return pv, nil
		}
		st := plan.Steps[pv.stepCursor]
		if activeRun := plan.Running(st.ID); activeRun != nil && activeRun.ThreadID.Valid() {
			// On a running step, Enter opens its thread or toggles full live tail.
			pv.fullDetail = !pv.fullDetail
			return pv, nil
		}
		stepIDs := pv.targetStepIDs(plan)
		if len(stepIDs) > 0 && store.PlanMatchesFocusedWorkspace(plan.Workspace) && !plan.Closed {
			planID, rev, workspace := plan.ID, plan.Revision, pv.planWorkspace(plan)
			return pv, func() tea.Msg {
				return PlanRunMsg{PlanID: planID, Workspace: workspace, Revision: rev, StepIDs: stepIDs, Worktree: false}
			}
		}
		pv.fullDetail = !pv.fullDetail
		return pv, nil

	case key.Matches(k, pv.keys.Worktree):
		if pv.historyMode || plan == nil || !store.PlanMatchesFocusedWorkspace(plan.Workspace) || plan.Closed {
			return pv, nil
		}
		stepIDs := pv.targetStepIDs(plan)
		if len(stepIDs) == 0 {
			return pv, nil
		}
		planID, rev, workspace := plan.ID, plan.Revision, pv.planWorkspace(plan)
		return pv, func() tea.Msg {
			return PlanRunMsg{PlanID: planID, Workspace: workspace, Revision: rev, StepIDs: stepIDs, Worktree: true}
		}

	case key.Matches(k, pv.keys.Close):
		if pv.historyMode || plan == nil || !store.PlanMatchesFocusedWorkspace(plan.Workspace) || len(plan.Runs) > 0 {
			return pv, nil
		}
		planID, nextClosed, workspace := plan.ID, !plan.Closed, pv.planWorkspace(plan)
		return pv, func() tea.Msg {
			return PlanToggleCloseMsg{PlanID: planID, Workspace: workspace, Closed: nextClosed}
		}
	}

	return pv, nil
}

func (pv *PlanViewModel) targetStepIDs(plan *sdk.Plan) []string {
	if plan == nil {
		return nil
	}
	var out []string
	for _, st := range plan.Steps {
		if pv.selectedSteps[st.ID] && st.Status != "done" && plan.Running(st.ID) == nil {
			out = append(out, st.ID)
		}
	}
	if len(out) > 0 {
		return out
	}
	if pv.stepCursor >= 0 && pv.stepCursor < len(plan.Steps) {
		st := plan.Steps[pv.stepCursor]
		if st.Status != "done" && plan.Running(st.ID) == nil {
			return []string{st.ID}
		}
	}
	return nil
}

// RenderHeaderSegment renders the plan header segment for the full-width top header band.
func (pv *PlanViewModel) RenderHeaderSegment(store *Store, pal *theme.Palette, width int) string {
	return pv.renderHeader(store, store.ActivePlan, pal, width)
}

// ViewBodyLines renders the plan body cards inside the main pane to exact width x height,
// placing contextual plan key hints on the last row on plain Ground when space allows.
func (pv *PlanViewModel) ViewBodyLines(store *Store, pal *theme.Palette, width, height int, now time.Time) []string {
	pv.SyncTheme(pal)
	if width <= 0 || height <= 0 {
		return nil
	}
	plan := store.ActivePlan

	showHint := height >= 4
	bodyH := height
	if showHint {
		bodyH = height - 1
	}
	pv.lastBodyH = bodyH
	pv.lastLeftW = 0
	pv.stepRowMap = nil
	pv.selectableRects = pv.selectableRects[:0]

	var body []string
	switch {
	case store.ActivePlanErr != nil && plan == nil:
		body = []string{
			text.Spaces(width),
			text.Fit("  "+pal.Ink(theme.RoleError, "Failed to load plan: "+text.OneLine(store.ActivePlanErr.Error())), width),
		}
	case plan == nil:
		body = []string{
			text.Spaces(width),
			text.Fit("  "+pal.Ink(theme.RoleQuiet, "Loading plan…"), width),
		}
	case pv.historyMode:
		body = pv.renderHistory(store, plan, pal, width, bodyH)
		pv.selectableRects = append(pv.selectableRects, selRect{minX: 0, maxX: width - 1, minY: 0, maxY: bodyH - 1})
	case pv.fullDetail || width < 70:
		body = pv.renderDetailPane(store, plan, pal, width, bodyH, now)
		if width >= 18 && bodyH >= 4 {
			pv.selectableRects = append(pv.selectableRects, selRect{minX: 1, maxX: width - 2, minY: 1, maxY: bodyH - 2})
		} else {
			pv.selectableRects = append(pv.selectableRects, selRect{minX: 0, maxX: width - 1, minY: 0, maxY: bodyH - 1})
		}
	default:
		leftW := max(28, min(46, width*42/100))
		pv.lastLeftW = leftW
		rightW := max(20, width-leftW-1)
		leftLines := pv.renderStepsPane(store, plan, pal, leftW, bodyH, now)
		rightLines := pv.renderDetailPane(store, plan, pal, rightW, bodyH, now)
		// Publish separate rects per card so dragging inside one card never crosses "│ │".
		if leftW >= 16 && bodyH >= 4 {
			pv.selectableRects = append(pv.selectableRects, selRect{minX: 1, maxX: leftW - 2, minY: 1, maxY: bodyH - 2})
		} else {
			pv.selectableRects = append(pv.selectableRects, selRect{minX: 0, maxX: leftW - 1, minY: 0, maxY: bodyH - 1})
		}
		rightStartX := leftW + 1
		if rightW >= 18 && bodyH >= 4 {
			pv.selectableRects = append(pv.selectableRects, selRect{minX: rightStartX + 1, maxX: rightStartX + rightW - 2, minY: 1, maxY: bodyH - 2})
		} else {
			pv.selectableRects = append(pv.selectableRects, selRect{minX: rightStartX, maxX: rightStartX + rightW - 1, minY: 0, maxY: bodyH - 1})
		}
		leftBlank := text.Spaces(leftW)
		rightBlank := text.Spaces(rightW)
		body = make([]string, bodyH, height)
		for i := range bodyH {
			l := leftBlank
			if i < len(leftLines) {
				l = leftLines[i]
			}
			r := rightBlank
			if i < len(rightLines) {
				r = rightLines[i]
			}
			body[i] = l + " " + r
		}
	}

	// The panes and history rows are already fitted. Do not rescan all
	// their styled text just to add the footer.
	body = body[:min(bodyH, len(body))]
	for len(body) < bodyH {
		body = append(body, text.Spaces(width))
	}
	if showHint {
		body = append(body, pv.renderFooter(store, pal, width))
	}
	return body
}

// ViewLines renders the plan step view standalone to exact width x height.
func (pv *PlanViewModel) ViewLines(store *Store, pal *theme.Palette, width, height int, now time.Time) []string {
	if width <= 0 || height <= 0 {
		return nil
	}
	header := pv.RenderHeaderSegment(store, pal, width)
	return append([]string{header}, pv.ViewBodyLines(store, pal, width, height-1, now)...)
}

type planHeaderCacheKey struct {
	width    int
	themeRev uint64
	planID   string
	title    string
	rev      uint64
	done     int
	total    int
	running  bool
	complete bool
	closed   bool
}

func (pv *PlanViewModel) renderHeader(store *Store, plan *sdk.Plan, pal *theme.Palette, width int) string {
	var themeRev uint64
	if pal != nil {
		themeRev = pal.Revision
	}
	var hk planHeaderCacheKey
	if plan != nil {
		done := 0
		for _, s := range plan.Steps {
			if s.Status == "done" {
				done++
			}
		}
		hk = planHeaderCacheKey{
			width:    width,
			themeRev: themeRev,
			planID:   plan.ID,
			title:    plan.Title,
			rev:      plan.Revision,
			done:     done,
			total:    len(plan.Steps),
			running:  len(plan.Runs) > 0,
			complete: plan.Complete,
			closed:   plan.Closed,
		}
	} else {
		hk = planHeaderCacheKey{width: width, themeRev: themeRev}
	}
	if pv.headerCacheValid && pv.headerCacheKey == hk {
		return pv.headerCacheVal
	}

	st := pal.V2()
	var line string
	if plan == nil {
		line = text.Fit(" "+st.HeaderTitle.Render("Plan"), width)
	} else {
		glyph := pal.Ink(theme.RoleQuiet, "○")
		statusBadge := st.PillIdle.Render("OPEN")
		switch {
		case hk.running:
			glyph = pal.Ink(theme.RoleRunning, "◐")
			statusBadge = st.PillRunning.Render("RUNNING")
		case hk.complete:
			glyph = pal.Ink(theme.RoleSuccess, "✓")
			statusBadge = st.PillSuccess.Render("COMPLETE")
		case hk.closed:
			glyph = pal.Ink(theme.RoleQuiet, "✕")
			statusBadge = st.PillMuted.Render("CLOSED")
		}

		right := pal.Ink(theme.RoleQuiet, fmt.Sprintf("%d/%d · r%d", hk.done, hk.total, hk.rev)) + " "
		badgeW := text.Width(statusBadge)
		titleRoom := max(6, width-text.Width(right)-badgeW-6)
		left := " " + statusBadge + " " + glyph + " " + st.HeaderTitle.Render(text.Truncate(text.OneLine(plan.Title), titleRoom))
		line = joinLeftRight(left, right, width)
	}
	line = pal.PaintChrome(line)
	pv.headerCacheKey = hk
	pv.headerCacheVal = line
	pv.headerCacheValid = true
	return line
}

func (pv *PlanViewModel) renderStepsPane(store *Store, plan *sdk.Plan, pal *theme.Palette, width, height int, now time.Time) []string {
	out := make([]string, 0, height)
	rowMap := make([]int, 0, height)
	addStepRow := func(line string, stepIdx int) {
		out = append(out, line)
		rowMap = append(rowMap, stepIdx)
	}
	done := 0
	for _, st := range plan.Steps {
		if st.Status == "done" {
			done++
		}
	}
	meter := planProgressBar(done, len(plan.Steps), pal)
	framed := width >= 16 && height >= 4
	innerW := width
	if framed {
		innerW = width - 2
		addStepRow(renderRoundedTopBorder(pal.V2().PanelTitle.Render("STEPS"), meter, width, pal, true), -1)
	} else {
		addStepRow(joinLeftRight(" "+pal.Ink(theme.RoleQuiet, "STEPS"), meter+" ", width), -1)
		if height <= 1 {
			pv.stepRowMap = rowMap
			return out
		}
		addStepRow(text.Spaces(width), -1)
	}

	bodyH := height - 2
	if bodyH <= 0 {
		if framed && len(out) < height {
			addStepRow(renderRoundedBottomBorder("", width, pal, true), -1)
		}
		pv.stepRowMap = rowMap
		return out
	}
	if pv.stepCursor < pv.stepScroll {
		pv.stepScroll = pv.stepCursor
	}
	if pv.stepCursor >= pv.stepScroll+bodyH {
		pv.stepScroll = pv.stepCursor - bodyH + 1
	}

	maxRows := height
	if framed {
		maxRows = height - 1 // leave bottom border row
	}
	for i := pv.stepScroll; i < len(plan.Steps) && len(out) < maxRows; i++ {
		st := plan.Steps[i]
		activeRun := plan.Running(st.ID)
		isFocused := i == pv.stepCursor

		glyph := pal.Ink(theme.RoleQuiet, "○")
		right := ""
		switch {
		case activeRun != nil:
			glyph = pal.Ink(theme.RoleRunning, "◐")
			right = pal.Ink(theme.RoleRunning, "running") + " "
		case st.Status == "done":
			glyph = pal.Ink(theme.RoleSuccess, "✓")
		case st.Status == "blocked":
			glyph = pal.Ink(theme.RoleWarning, "⏸")
			right = pal.Ink(theme.RoleWarning, "blocked") + " "
		}

		selMark := " "
		if pv.selectedSteps[st.ID] {
			selMark = pal.Ink(theme.RoleAccent, "■")
		} else if isFocused && !pal.Fills {
			selMark = pal.Ink(theme.RoleAccent, "›")
		}

		titleRoom := max(6, innerW-text.Width(right)-6)
		title := text.Truncate(text.OneLine(st.Title), titleRoom)
		if isFocused || activeRun != nil {
			title = pal.Ink(theme.RoleStrong, title)
		} else if st.Status == "done" {
			title = pal.Ink(theme.RoleNormal, title)
		} else {
			title = pal.Ink(theme.RoleQuiet, title)
		}

		row := joinLeftRight(selMark+" "+glyph+" "+title, right, innerW)
		if isFocused {
			row = pal.PaintSelectedRow(row, true)
		}
		if framed {
			v2s := pal.V2()
			row = v2s.FocusLeftGlyph + row + v2s.FocusRightGlyph
		}
		addStepRow(row, i)

		// Show indented live subagent sub-line underneath a running step.
		if activeRun != nil && len(out) < maxRows {
			if worker := matchStepWorker(store, activeRun, st); worker != nil {
				elapsed := ""
				if started := store.SubagentStartedAt[worker.ID]; !started.IsZero() {
					elapsed = " · " + FormatElapsed(now.Sub(started))
				}
				sub := "   " + pal.Ink(theme.RoleQuiet, "↳ "+text.Truncate(text.OneLine(worker.Title), max(6, innerW-12-len(elapsed)))+elapsed)
				subRow := text.Fit(sub, innerW)
				if framed {
					v2s := pal.V2()
					subRow = v2s.FocusLeftGlyph + subRow + v2s.FocusRightGlyph
				}
				addStepRow(subRow, i)
			}
		}
	}

	blank := text.Spaces(innerW)
	if framed {
		v2s := pal.V2()
		blank = v2s.FocusLeftGlyph + blank + v2s.FocusRightGlyph
	}
	for len(out) < maxRows {
		addStepRow(blank, -1)
	}
	if framed && len(out) < height {
		addStepRow(renderRoundedBottomBorder("", width, pal, true), -1)
	}
	pv.stepRowMap = rowMap[:height]
	return out[:height]
}

func (pv *PlanViewModel) renderDetailPane(store *Store, plan *sdk.Plan, pal *theme.Palette, width, height int, now time.Time) []string {
	if plan == nil || len(plan.Steps) == 0 || pv.stepCursor < 0 || pv.stepCursor >= len(plan.Steps) {
		return []string{text.Fit(" "+pal.Ink(theme.RoleQuiet, "No step selected"), width)}
	}
	st := plan.Steps[pv.stepCursor]
	activeRun := plan.Running(st.ID)

	statusLabel := strings.ToUpper(st.Status)
	if activeRun != nil {
		statusLabel = "RUNNING"
	}
	worker := matchStepWorker(store, activeRun, st)

	// Right header metadata: delegate / worker model info (e.g. "reviewer · opus").
	var metaParts []string
	if worker != nil && worker.Title != "" {
		metaParts = append(metaParts, text.OneLine(worker.Title))
	} else if st.Delegate != nil {
		if st.Delegate.Writes() {
			metaParts = append(metaParts, "writer")
		} else {
			metaParts = append(metaParts, "read-only")
		}
	}
	if worker != nil && worker.Model != "" {
		metaParts = append(metaParts, shortModelName(worker.Model))
	} else if st.Delegate != nil && st.Delegate.Model != "" {
		metaParts = append(metaParts, shortModelName(st.Delegate.Model))
	}
	metaText := strings.Join(metaParts, " · ")

	framed := width >= 18 && height >= 4
	innerW := width
	if framed {
		innerW = width - 2
	}
	innerLines := make([]string, 0, height)
	if !framed {
		right := ""
		if metaText != "" {
			right = pal.Ink(theme.RoleQuiet, metaText) + " "
		}
		innerLines = append(innerLines, joinLeftRight(
			" "+pal.Ink(theme.RoleQuiet, fmt.Sprintf("STEP %d · %s", pv.stepCursor+1, statusLabel)),
			right,
			innerW,
		))
		if height <= 1 {
			return innerLines
		}
		innerLines = append(innerLines, text.Spaces(innerW))
	}

	bodyW := max(10, innerW-3)
	// Step title & prompt.
	for _, line := range text.Wrap(pal.Ink(theme.RoleStrong, text.SafeText(st.Title)), bodyW) {
		innerLines = append(innerLines, text.Fit(" "+line, innerW))
	}
	for _, line := range text.Wrap(pal.Ink(theme.RoleQuiet, text.SafeText(st.Prompt)), bodyW) {
		innerLines = append(innerLines, text.Fit(" "+line, innerW))
	}

	if len(st.Requires) > 0 {
		innerLines = append(innerLines, text.Spaces(innerW))
		innerLines = append(innerLines, text.Fit(" "+pal.Ink(theme.RoleQuiet, "Requires: "+strings.Join(st.Requires, ", ")), innerW))
	}
	if st.Reason != "" {
		innerLines = append(innerLines, text.Spaces(innerW))
		for _, line := range text.Wrap(pal.Ink(theme.RoleWarning, "Blocked: "+text.SafeText(st.Reason)), bodyW) {
			innerLines = append(innerLines, text.Fit(" "+line, innerW))
		}
	}

	maxInner := height
	if framed {
		maxInner = max(0, height-2)
	}
	// If running, render the live subagent public log tail!
	if activeRun != nil {
		innerLines = append(innerLines, text.Spaces(innerW))
		if worker != nil {
			innerLines = append(innerLines, pv.tailCache.render(*worker, pal, innerW, max(3, maxInner-len(innerLines)), now, store.SubagentStartedAt[worker.ID])...)
		} else {
			innerLines = append(innerLines, text.Fit(" "+pal.Ink(theme.RoleLive, "● Running in thread #"+string(activeRun.ThreadID)), innerW))
		}
	} else if !store.PlanMatchesFocusedWorkspace(plan.Workspace) {
		innerLines = append(innerLines, text.Spaces(innerW))
		innerLines = append(innerLines, text.Fit(" "+pal.Ink(theme.RoleQuiet, "Read-only (plan belongs to "+store.PlanWorkspaceLabel(plan.Workspace)+")"), innerW))
	}

	if !framed {
		blank := text.Spaces(width)
		for len(innerLines) < height {
			innerLines = append(innerLines, blank)
		}
		return innerLines[:height]
	}

	v2s := pal.V2()
	headerLeft := v2s.PanelTitle.Render(fmt.Sprintf("STEP %d · %s", pv.stepCursor+1, statusLabel))
	headerRight := ""
	if metaText != "" {
		headerRight = v2s.BadgeCount.Render(metaText)
	}
	out := make([]string, 0, height)
	out = append(out, renderRoundedTopBorder(headerLeft, headerRight, width, pal, false))
	lGlyph, rGlyph := v2s.MutedLeftGlyph, v2s.MutedRightGlyph
	blankRow := lGlyph + text.Spaces(innerW) + rGlyph
	for i := range maxInner {
		if i < len(innerLines) {
			out = append(out, lGlyph+innerLines[i]+rGlyph)
		} else {
			out = append(out, blankRow)
		}
	}
	out = append(out, renderRoundedBottomBorder("", width, pal, false))
	return out[:height]
}

func (pv *PlanViewModel) renderHistory(store *Store, plan *sdk.Plan, pal *theme.Palette, width, height int) []string {
	out := make([]string, 0, height)
	out = append(out, joinLeftRight(
		" "+pal.Ink(theme.RoleStrong, "RUN HISTORY"),
		pal.Ink(theme.RoleQuiet, fmt.Sprintf("%d runs · esc steps", len(store.ActivePlanHistory)))+" ",
		width,
	))
	out = append(out, text.Spaces(width))

	if store.ActivePlanHistoryLoading && len(store.ActivePlanHistory) == 0 {
		out = append(out, text.Fit("  "+pal.Ink(theme.RoleQuiet, "Loading run history…"), width))
	} else if len(store.ActivePlanHistory) == 0 {
		out = append(out, text.Fit("  "+pal.Ink(theme.RoleQuiet, "No recorded runs yet."), width))
	} else {
		for i, run := range store.ActivePlanHistory {
			if len(out) >= height {
				break
			}
			glyph := pal.Ink(theme.RoleQuiet, "○")
			switch run.State {
			case "running":
				glyph = pal.Ink(theme.RoleWarning, "◐")
			case "finished":
				glyph = pal.Ink(theme.RoleSuccess, "✓")
			case "failed":
				glyph = pal.Ink(theme.RoleError, "✗")
			}
			label := fmt.Sprintf("r%d · %s · %d steps · thread #%s", run.Revision, run.State, len(run.StepIDs), run.ThreadID)
			if run.Worktree {
				label += " · worktree"
			}
			if run.Failure != "" {
				label += " · " + text.OneLine(run.Failure)
			}
			row := text.Fit("  "+glyph+" "+text.Truncate(label, max(8, width-5)), width)
			if i == pv.historyCursor {
				row = pal.PaintSelectedRow(row, true)
			}
			out = append(out, row)
		}
	}

	blank := text.Spaces(width)
	for len(out) < height {
		out = append(out, blank)
	}
	return out[:height]
}

func (pv *PlanViewModel) renderFooter(store *Store, pal *theme.Palette, width int) string {
	ctx := store.ContextUsage()
	var themeRev uint64
	if pal != nil {
		themeRev = pal.Revision
	}
	fk := planFooterCacheKey{width: width, themeRev: themeRev, ctxKnown: ctx.Known, ctxPct: ctx.Percent}
	if pv.footerCacheValid && pv.footerCacheKey == fk {
		return pv.footerCacheVal
	}
	ctxRight := ""
	if ctx.Known {
		ctxRight = pal.Ink(theme.RoleQuiet, "ctx ") + ctxBar(ctx.Percent, pal) + " " + pal.Ink(theme.RoleQuiet, fmt.Sprintf("%d%%", ctx.Percent)) + " "
	}
	helpW := max(1, width-text.Width(ctxRight)-2)
	pv.help.ShowAll = false
	pv.help.SetWidth(helpW)
	left := " " + pv.help.View(pv.keys)
	val := joinLeftRight(left, ctxRight, width)
	pv.footerCacheKey = fk
	pv.footerCacheVal = val
	pv.footerCacheValid = true
	return val
}

func planProgressBar(done, total int, pal *theme.Palette) string {
	if total <= 0 {
		return ""
	}
	cells := min(10, total)
	filled := (done * cells) / total
	if done > 0 && filled == 0 {
		filled = 1
	}
	return pal.Ink(theme.RoleAccent, strings.Repeat("▰", filled)) + pal.Ink(theme.RoleQuiet, strings.Repeat("▱", cells-filled))
}

func matchStepWorker(store *Store, run *sdk.PlanActiveRun, step sdk.PlanStep) *sdk.Subagent {
	if run == nil {
		return nil
	}
	workers := store.PlanWorkers(run)
	if len(workers) == 0 {
		return nil
	}
	// Prefer an active worker whose title matches the step title or delegate.
	titleLower := strings.ToLower(step.Title)
	for i := range workers {
		if workers[i].Active() && (strings.Contains(strings.ToLower(workers[i].Title), titleLower) || strings.Contains(titleLower, strings.ToLower(workers[i].Title))) {
			return &workers[i]
		}
	}
	// Next prefer any active worker on the run's thread.
	for i := range workers {
		if workers[i].Active() {
			return &workers[i]
		}
	}
	return &workers[len(workers)-1]
}

func renderWorkerTailLines(w sdk.Subagent, pal *theme.Palette, width, maxLines int, now, started time.Time) []string {
	if maxLines <= 0 {
		return nil
	}
	bodyW := max(10, width-3)
	var all []string
	raw := strings.TrimSpace(w.Text)
	if raw == "" {
		elapsed := ""
		if !started.IsZero() {
			elapsed = " · " + FormatElapsed(now.Sub(started))
		}
		return []string{text.Fit(" "+pal.Ink(theme.RoleLive, "● "+text.OneLine(w.Status)+elapsed), width)}
	}

	md := markdown.Renderer{Palette: pal, Workspace: w.CWD}
	var proseBuf []string
	flushProse := func() {
		if len(proseBuf) == 0 {
			return
		}
		rendered := md.Render(strings.Join(proseBuf, "\n"), max(6, bodyW-2), false)
		for _, wl := range rendered {
			all = append(all, text.Fit(" "+pal.Ink(theme.RoleAccent, "│ ")+wl, width))
		}
		proseBuf = proseBuf[:0]
	}

	for line := range strings.SplitSeq(text.SafeText(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "→ ") {
			flushProse()
			toolLine := "▸ " + strings.TrimPrefix(trimmed, "→ ")
			role := theme.RoleQuiet
			if strings.HasSuffix(trimmed, "· failed") {
				role = theme.RoleError
			}
			all = append(all, text.Fit(" "+pal.Ink(role, text.Truncate(toolLine, bodyW)), width))
			continue
		}
		proseBuf = append(proseBuf, line)
	}
	flushProse()
	if len(all) > maxLines {
		all = all[len(all)-maxLines:]
	}
	return all
}

func shortModelName(model string) string {
	if idx := strings.LastIndex(model, "/"); idx >= 0 && idx+1 < len(model) {
		model = model[idx+1:]
	}
	return model
}

// PlansListModel renders the full store-wide plan browser (ctrl+p / "N closed · ctrl+p")
// as a collapsible workspace tree (focused workspace first, status-ordered inside).
type PlansListModel struct {
	cursor      int // index into rendered rows (workspace headers + visible plan rows)
	scroll      int
	lastBodyH   int
	fromRailKey string
	expandedWS  map[string]bool
	initialized bool
}

type planListRow struct {
	isHeader  bool
	workspace string
	wsName    string
	wsCount   int
	expanded  bool
	plan      sdk.PlanSummary
}

func planStatusRank(p sdk.PlanSummary) int {
	switch {
	case !p.Closed && p.Running:
		return 0
	case !p.Closed && p.Done > 0 && p.Done < p.Total:
		return 1
	case !p.Closed && p.Done == 0:
		return 2
	case !p.Closed && p.Total > 0 && p.Done >= p.Total:
		return 3
	default:
		return 4 // Closed
	}
}

func (pl *PlansListModel) ensureDefaults(store *Store) {
	if pl.expandedWS == nil {
		pl.expandedWS = make(map[string]bool)
	}
	if pl.initialized {
		return
	}
	pl.initialized = true
	// Expand workspaces that have open plans when total plans fit comfortably;
	// otherwise keep workspaces collapsed so every workspace is visible at once.
	if len(store.Plans) <= 16 {
		for _, p := range store.Plans {
			pl.expandedWS[p.Workspace] = true
		}
		return
	}
	for _, p := range store.Plans {
		if store.PlanMatchesFocusedWorkspace(p.Workspace) {
			pl.expandedWS[p.Workspace] = true
			break
		}
	}
}

func (pl *PlansListModel) buildRows(store *Store) []planListRow {
	if len(store.Plans) == 0 {
		return nil
	}

	type wsGroup struct {
		workspace string
		label     string
		isFocused bool
		openCount int
		plans     []sdk.PlanSummary
	}
	groupsByWorkspace := make(map[string]*wsGroup)
	for _, p := range store.Plans {
		label := store.PlanWorkspaceLabel(p.Workspace)
		if label == "" {
			label = "workspace"
		}
		g := groupsByWorkspace[p.Workspace]
		if g == nil {
			g = &wsGroup{workspace: p.Workspace, label: label}
			groupsByWorkspace[p.Workspace] = g
		}
		if store.PlanMatchesFocusedWorkspace(p.Workspace) {
			g.isFocused = true
		}
		if !p.Closed && p.Done < p.Total {
			g.openCount++
		}
		g.plans = append(g.plans, p)
	}
	groups := make([]*wsGroup, 0, len(groupsByWorkspace))
	for _, g := range groupsByWorkspace {
		slices.SortFunc(g.plans, func(a, b sdk.PlanSummary) int {
			if c := cmp.Compare(planStatusRank(a), planStatusRank(b)); c != 0 {
				return c
			}
			return cmp.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title))
		})
		groups = append(groups, g)
	}
	slices.SortFunc(groups, func(a, b *wsGroup) int {
		if a.isFocused != b.isFocused {
			if a.isFocused {
				return -1
			}
			return 1
		}
		if a.openCount != b.openCount {
			return cmp.Compare(b.openCount, a.openCount)
		}
		if c := cmp.Compare(strings.ToLower(a.label), strings.ToLower(b.label)); c != 0 {
			return c
		}
		return cmp.Compare(a.workspace, b.workspace)
	})

	rows := make([]planListRow, 0, len(store.Plans)+len(groups))
	for _, g := range groups {
		exp := pl.expandedWS[g.workspace]
		rows = append(rows, planListRow{isHeader: true, workspace: g.workspace, wsName: g.label, wsCount: len(g.plans), expanded: exp})
		if exp {
			for _, p := range g.plans {
				rows = append(rows, planListRow{workspace: g.workspace, wsName: g.label, plan: p})
			}
		}
	}
	return rows
}

func (pl *PlansListModel) Open(fromRailKey string) {
	pl.cursor = 0
	pl.scroll = 0
	pl.fromRailKey = fromRailKey
	pl.expandedWS = nil
	pl.initialized = false
}

func (pl *PlansListModel) syncRows(store *Store) {
	if len(store.Plans) > 0 {
		pl.ensureDefaults(store)
	}
	pl.cursor = min(pl.cursor, max(0, len(pl.buildRows(store))-1))
}

func (pl *PlansListModel) FromRailKey() string { return pl.fromRailKey }

func (pl PlansListModel) HandleClick(bodyY int, store *Store) (PlansListModel, tea.Cmd) {
	if bodyY < 0 {
		return pl, nil
	}
	if pl.lastBodyH > 0 && bodyY >= pl.lastBodyH {
		return pl, nil
	}
	rows := pl.buildRows(store)
	idx := pl.scroll + bodyY
	if idx < 0 || idx >= len(rows) {
		return pl, nil
	}
	pl.cursor = idx
	return pl.Update(tea.KeyPressMsg{Code: tea.KeyEnter}, store)
}

func (pl PlansListModel) Update(msg tea.Msg, store *Store) (PlansListModel, tea.Cmd) {
	if wm, ok := msg.(tea.MouseWheelMsg); ok {
		switch wm.Mouse().Button {
		case tea.MouseWheelUp:
			return pl.Update(tea.KeyPressMsg{Code: tea.KeyUp}, store)
		case tea.MouseWheelDown:
			return pl.Update(tea.KeyPressMsg{Code: tea.KeyDown}, store)
		}
		return pl, nil
	}
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return pl, nil
	}
	rows := pl.buildRows(store)
	if pl.cursor >= len(rows) {
		pl.cursor = max(0, len(rows)-1)
	}
	switch k.String() {
	case "esc":
		return pl, func() tea.Msg { return ClosePlanViewMsg{} }
	case "up":
		if pl.cursor > 0 {
			pl.cursor--
		}
	case "down":
		if pl.cursor+1 < len(rows) {
			pl.cursor++
		}
	case "pgup":
		pl.cursor = max(0, pl.cursor-10)
	case "pgdown":
		if len(rows) > 0 {
			pl.cursor = min(len(rows)-1, pl.cursor+10)
		}
	case "right":
		if pl.cursor >= 0 && pl.cursor < len(rows) && rows[pl.cursor].isHeader {
			pl.expandedWS[rows[pl.cursor].workspace] = true
		}
	case "left":
		if pl.cursor >= 0 && pl.cursor < len(rows) {
			r := rows[pl.cursor]
			if r.isHeader {
				delete(pl.expandedWS, r.workspace)
			} else {
				for i := pl.cursor - 1; i >= 0; i-- {
					if rows[i].isHeader && rows[i].workspace == r.workspace {
						pl.cursor = i
						break
					}
				}
			}
		}
	case "enter":
		if pl.cursor >= 0 && pl.cursor < len(rows) {
			r := rows[pl.cursor]
			if r.isHeader {
				if pl.expandedWS[r.workspace] {
					delete(pl.expandedWS, r.workspace)
				} else {
					pl.expandedWS[r.workspace] = true
				}
				return pl, nil
			}
			id, workspace := r.plan.ID, r.plan.Workspace
			from := pl.fromRailKey
			return pl, func() tea.Msg { return OpenPlanMsg{PlanID: id, Workspace: workspace, FromRailKey: from} }
		}
	}
	return pl, nil
}

func (pl *PlansListModel) RenderHeaderSegment(store *Store, pal *theme.Palette, width int) string {
	line := joinLeftRight(
		" "+pal.Ink(theme.RoleStrong, "ALL PLANS"),
		pal.Ink(theme.RoleQuiet, fmt.Sprintf("%d total", len(store.Plans)))+" ",
		width,
	)
	return pal.PaintChrome(line)
}

func (pl *PlansListModel) ViewBodyLines(store *Store, pal *theme.Palette, width, height int) []string {
	if width <= 0 || height <= 0 {
		return nil
	}
	rows := pl.buildRows(store)
	lines := make([]string, 0, height)
	bodyH := height
	pl.lastBodyH = bodyH
	if len(rows) == 0 {
		lines = append(lines, text.Fit("  "+pal.Ink(theme.RoleQuiet, "No plans saved yet."), width))
	} else {
		if pl.cursor < pl.scroll {
			pl.scroll = pl.cursor
		}
		if pl.cursor >= pl.scroll+bodyH {
			pl.scroll = pl.cursor - bodyH + 1
		}
		maxScroll := max(0, len(rows)-bodyH)
		pl.scroll = max(0, min(pl.scroll, maxScroll))

		end := min(len(rows), pl.scroll+bodyH)
		for i := pl.scroll; i < end; i++ {
			r := rows[i]
			isSel := i == pl.cursor
			mark := "  "
			if isSel {
				mark = pal.Ink(theme.RoleCursor, "› ")
			}
			if r.isHeader {
				arrow := "▸"
				if r.expanded {
					arrow = "▾"
				}
				row := joinLeftRight(
					mark+pal.Ink(theme.RoleQuiet, arrow)+" "+pal.Ink(theme.RoleStrong, text.Truncate(r.wsName, max(8, width-14))),
					pal.Ink(theme.RoleQuiet, fmt.Sprintf("%d", r.wsCount))+" ",
					width,
				)
				if isSel {
					row = pal.PaintSelectedRow(row, true)
				}
				lines = append(lines, row)
				continue
			}
			p := r.plan
			glyph, status := planSummaryBadge(p, pal)
			right := status + " "
			titleRoom := max(8, width-text.Width(right)-9)
			title := text.Truncate(text.OneLine(p.Title), titleRoom)
			if p.Closed {
				title = pal.Ink(theme.RoleQuiet, title)
			} else {
				title = pal.Ink(theme.RoleNormal, title)
			}
			row := joinLeftRight(mark+"  "+glyph+" "+title, right, width)
			if isSel {
				row = pal.PaintSelectedRow(row, true)
			}
			lines = append(lines, row)
		}
	}
	blank := text.Spaces(width)
	for len(lines) < height {
		lines = append(lines, blank)
	}
	return lines[:height]
}

func (pl *PlansListModel) ViewLines(store *Store, pal *theme.Palette, width, height int) []string {
	if width <= 0 || height <= 0 {
		return nil
	}
	header := pl.RenderHeaderSegment(store, pal, width)
	return append([]string{header}, pl.ViewBodyLines(store, pal, width, height-1)...)
}

func planSummaryBadge(p sdk.PlanSummary, pal *theme.Palette) (glyph string, status string) {
	switch {
	case p.Closed:
		return pal.Ink(theme.RoleQuiet, "✕"), pal.Ink(theme.RoleQuiet, "Closed")
	case p.Running:
		return pal.Ink(theme.RoleWarning, "◐"), pal.Ink(theme.RoleWarning, fmt.Sprintf("Running %d/%d", p.Done, p.Total))
	case p.Total > 0 && p.Done >= p.Total:
		return pal.Ink(theme.RoleSuccess, "✓"), pal.Ink(theme.RoleSuccess, "Complete")
	case p.Done > 0:
		return pal.Ink(theme.RoleQuiet, "○"), pal.Ink(theme.RoleQuiet, fmt.Sprintf("%d/%d", p.Done, p.Total))
	default:
		return pal.Ink(theme.RoleQuiet, "○"), pal.Ink(theme.RoleQuiet, "Pending")
	}
}

// AgentLogModel renders a subagent's live public log in the main pane.
type AgentLogModel struct {
	keys         AgentLogKeys
	vp           viewport.Model
	workerID     sdk.ID
	fromRailKey  string
	atBottom     bool
	lastSig      string
	lastThemeRev uint64
	tailCache    workerTailCache
	fittedBody   []string
}

func NewAgentLogModel(keys AgentLogKeys, pal *theme.Palette) AgentLogModel {
	vp := viewport.New(viewport.WithWidth(80), viewport.WithHeight(16))
	vp.MouseWheelEnabled = true
	vp.MouseWheelDelta = 3
	vp.SetHorizontalStep(0)
	return AgentLogModel{keys: keys, vp: vp, atBottom: true}
}

func (al *AgentLogModel) Open(workerID sdk.ID, fromRailKey string) {
	al.workerID = workerID
	al.fromRailKey = fromRailKey
	al.atBottom = true
	al.lastSig = ""
}

func (al *AgentLogModel) FromRailKey() string { return al.fromRailKey }

func (al AgentLogModel) Update(msg tea.Msg) (AgentLogModel, tea.Cmd) {
	switch m := msg.(type) {
	case tea.MouseWheelMsg:
		btn := m.Mouse().Button
		if btn != tea.MouseWheelUp && btn != tea.MouseWheelDown {
			return al, nil
		}
		var cmd tea.Cmd
		al.vp, cmd = al.vp.Update(m)
		al.atBottom = al.vp.AtBottom()
		return al, cmd
	case tea.KeyPressMsg:
		switch m.String() {
		case "pgup":
			al.vp.PageUp()
			al.atBottom = al.vp.AtBottom()
			return al, nil
		case "pgdown":
			al.vp.PageDown()
			al.atBottom = al.vp.AtBottom()
			return al, nil
		case "home":
			al.vp.GotoTop()
			al.atBottom = al.vp.AtBottom()
			return al, nil
		case "k":
			al.vp.ScrollUp(3)
			al.atBottom = al.vp.AtBottom()
			return al, nil
		case "j":
			al.vp.ScrollDown(3)
			al.atBottom = al.vp.AtBottom()
			return al, nil
		}
		switch {
		case key.Matches(m, al.keys.Back):
			return al, func() tea.Msg { return CloseAgentLogMsg{} }
		case key.Matches(m, al.keys.Up):
			al.vp.ScrollUp(3)
			al.atBottom = al.vp.AtBottom()
			return al, nil
		case key.Matches(m, al.keys.Down):
			al.vp.ScrollDown(3)
			al.atBottom = al.vp.AtBottom()
			return al, nil
		case key.Matches(m, al.keys.Follow):
			al.vp.GotoBottom()
			al.atBottom = true
			return al, nil
		}
	}
	return al, nil
}

func (al *AgentLogModel) RenderHeaderSegment(store *Store, pal *theme.Palette, width int, now time.Time) string {
	info, ok := store.FindSubagent(al.workerID)
	title := "Subagent"
	right := ""
	if ok {
		title = FormatAgentLabel(info.Worker)
		var meta []string
		if info.Worker.Thinking != "" {
			meta = append(meta, info.Worker.Thinking)
		}
		meta = append(meta, info.Worker.Status)
		if info.Worker.Active() && !info.StartedAt.IsZero() {
			meta = append(meta, FormatElapsed(now.Sub(info.StartedAt)))
		}
		right = pal.Ink(theme.RoleQuiet, strings.Join(meta, " · ")) + " "
	}
	glyph := pal.Ink(theme.RoleRunning, "◐")
	if ok && !info.Worker.Active() {
		if info.Worker.Status == "ok" {
			glyph = pal.Ink(theme.RoleSuccess, "✓")
		} else {
			glyph = pal.Ink(theme.RoleError, "✗")
		}
	}
	left := " " + glyph + " " + pal.Ink(theme.RoleStrong, text.Truncate(title, max(8, width-text.Width(right)-5)))
	return pal.PaintChrome(joinLeftRight(left, right, width))
}

func (al *AgentLogModel) ViewBodyLines(store *Store, pal *theme.Palette, width, height int, now time.Time) []string {
	if pal != nil && al.lastThemeRev != pal.Revision {
		al.lastThemeRev = pal.Revision
		al.lastSig = ""
	}
	if width <= 0 || height <= 0 {
		return nil
	}
	info, ok := store.FindSubagent(al.workerID)
	bodyH := height
	al.vp.SetWidth(width)
	al.vp.SetHeight(bodyH)

	sig := string(al.workerID) + "|" + strconv.Itoa(width) + "|" + strconv.FormatUint(store.subagentsRev, 10)
	if ok {
		sig += "|" + info.Worker.Status + "|" + strconv.Itoa(len(info.Worker.Text)) + "|" + info.Worker.Detail
	}
	if sig != al.lastSig {
		al.lastSig = sig
		var body []string
		if !ok {
			body = []string{text.Spaces(width), text.Fit("  "+pal.Ink(theme.RoleQuiet, "Subagent log no longer in roster."), width)}
		} else {
			sub := info.WorkspaceName
			if info.ThreadTitle != "" {
				if sub != "" {
					sub += " · "
				}
				sub += info.ThreadTitle
			}
			if info.Worker.CWD != "" {
				sub += " · " + filepath.Base(filepath.Clean(info.Worker.CWD))
			}
			body = append(body, text.Fit("  "+pal.Ink(theme.RoleQuiet, text.Truncate(sub, max(8, width-4))), width))
			body = append(body, text.Spaces(width))
			body = append(body, al.tailCache.render(info.Worker, pal, width, 500, now, info.StartedAt)...)
			if info.Worker.Detail != "" {
				body = append(body, text.Spaces(width), text.Fit("  "+pal.Ink(theme.RoleWarning, text.OneLine(info.Worker.Detail)), width))
			}
		}
		al.fittedBody = body
		al.vp.SetContent(strings.Join(body, "\n"))
		if al.atBottom {
			al.vp.GotoBottom()
		}
	}

	lines := make([]string, 0, bodyH)
	blank := text.Spaces(width)
	offset := al.vp.YOffset()
	for i := range bodyH {
		idx := offset + i
		if idx >= 0 && idx < len(al.fittedBody) {
			lines = append(lines, al.fittedBody[idx])
		} else {
			lines = append(lines, blank)
		}
	}
	return lines
}

func (al *AgentLogModel) ViewLines(store *Store, pal *theme.Palette, width, height int, now time.Time) []string {
	if width <= 0 || height <= 0 {
		return nil
	}
	header := al.RenderHeaderSegment(store, pal, width, now)
	return append([]string{header}, al.ViewBodyLines(store, pal, width, height-1, now)...)
}
