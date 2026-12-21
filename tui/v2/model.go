package v2

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/term"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/imgrender"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

// LayoutMode classifies terminal width into wide (fixed left rail), narrow
// (strip + drawer), and tiny (compact breadcrumb + full-width drawer).
type LayoutMode uint8

const (
	LayoutWide LayoutMode = iota
	LayoutNarrow
	LayoutTiny
)

const (
	WideMinCols   = 130
	NarrowMinCols = 60
	MinCols       = 12
	MinRows       = 4
)

func LayoutForWidth(width int) LayoutMode {
	switch {
	case width >= WideMinCols:
		return LayoutWide
	case width >= NarrowMinCols:
		return LayoutNarrow
	default:
		return LayoutTiny
	}
}

// FocusZone identifies whether keyboard input targets the composer or the rail.
type FocusZone uint8

const (
	FocusComposer FocusZone = iota
	FocusRail
)

// MainMode identifies what is displayed in the main pane beside the rail.
type MainMode uint8

const (
	MainThread MainMode = iota
	MainPlan
	MainPlansList
	MainAgentLog
)

// FillMode controls background surface fills (auto, on, off).
type FillMode = theme.FillMode

const (
	FillAuto = theme.FillAuto
	FillOn   = theme.FillOn
	FillOff  = theme.FillOff
)

// Options configures the v2 TUI root model.
type Options struct {
	ThreadID                  sdk.ID
	CWD                       string
	ThemeName                 string
	Fills                     FillMode
	RailKey                   string // key to move focus from empty composer to rail (default "tab")
	SortWorkspacesByAttention bool   // sort workspaces by attention state instead of fixed order
	PlusSelectedOnly          bool   // show "+" new-thread affordance only on the selected rail row
	AutoOpenRunningSections   bool   // auto-open Plans/Agents rail sections when one starts running
	StripPlanAlways           bool   // show an open plan on narrow strip line 2 even when none is running
	ImageMode                 string // "auto" (default), "kitty", "blocks", or "none"
	NoSaveTheme               bool   // skip writing ~/.hush/theme and ~/.hush/fills (used in tests)
	WorkspaceTrust            *WorkspaceTrustOptions
	CopyText                  func(string) error
	OpenURL                   func(context.Context, string) error
	OpenFile                  func(context.Context, string, int) error
}

// Model is the root Bubble Tea v2 model owning terminal size, layout mode,
// focus zone, single state store, and backend watch leases.
type Model struct {
	ctx     context.Context
	cancel  context.CancelFunc
	backend Backend
	opts    Options

	width    int
	height   int
	layout   LayoutMode
	focus    FocusZone
	mainMode MainMode

	palette     theme.Palette
	activeTheme theme.NamedTheme
	fills       theme.FillMode

	store      *Store
	rail       RailModel
	threadView ThreadViewModel
	planView   PlanViewModel
	plansList  PlansListModel
	agentLog   AgentLogModel
	overlay    OverlayModel
	cKeys      ComposerKeys
	rKeys      RailKeys

	archivePending    sdk.ID
	workspaceTrust    workspaceTrustProbe
	showHelp          bool
	leaderPending     string // "", "ctrl+x", or "ctrl+x i"
	detailsOverridden bool   // true after explicit Ctrl+O so /config load does not reset it
	useKittyImages    bool
	nextKittyID       int
	kittyResizeGen    uint64
	tickGen           uint64
	tickFast          bool
	now               time.Time

	// Progressive directory pagination accumulator for current dirSeq.
	dirAccRows []sdk.ThreadDirectoryRow
	dirAccWS   []*sdk.ThreadWorkspace

	// Cached dimmed background rows for the narrow-mode rail drawer.
	dimCacheKey  compactDimCacheKey
	dimCacheRows []string
	dimCacheOK   bool

	// Mouse drag text selection inside the main pane.
	selection     paneSelection
	lastMainLines []string

	nextToken         uint64
	dirSeq            uint64
	dirWatch          watchLease[sdk.ThreadDirectoryUpdate]
	dirWatchID        []sdk.ID
	threadFeed        watchLease[sdk.StateUpdate]
	gitFeed           watchLease[sdk.GitDiffUpdate]
	introFeed         watchLease[sdk.IntroUpdate]
	plansFeed         watchLease[sdk.PlanListUpdate]
	plansFeedCWD      string
	planFeed          watchLease[sdk.PlanUpdate]
	planActivityFeed  watchLease[sdk.PlanActivityUpdate]
	subagentsFeed     watchLease[sdk.SubagentUpdate]
	planSubagentsFeed watchLease[sdk.SubagentUpdate]
}

// New constructs a v2 root model connected to backend.
func New(ctx context.Context, backend Backend, opts Options) *Model {
	if opts.WorkspaceTrust != nil {
		cp := *opts.WorkspaceTrust
		opts.WorkspaceTrust = &cp
	}
	life, cancel := context.WithCancel(ctx)
	activeTheme := theme.ResolveNamed(opts.ThemeName)
	fills := theme.ResolveSavedFills(opts.Fills)

	pal := theme.Palette{
		NoColor:   os.Getenv("NO_COLOR") != "",
		TrueColor: true,
	}
	pal.Refresh(activeTheme, fills)

	cKeys := DefaultComposerKeys(opts.RailKey)
	rKeys := DefaultRailKeys()

	store := NewStore(opts.CWD)
	store.SortByAttention = opts.SortWorkspacesByAttention
	store.AutoOpenRunningSections = opts.AutoOpenRunningSections
	store.StripPlanAlways = opts.StripPlanAlways
	rail := NewRailModel(rKeys)
	rail.SetPlusSelectedOnly(opts.PlusSelectedOnly)

	useKitty := false
	switch strings.ToLower(strings.TrimSpace(opts.ImageMode)) {
	case "kitty":
		useKitty = true
	case "blocks", "none":
		useKitty = false
	default:
		useKitty = imgrender.SupportsKitty()
	}

	m := &Model{
		ctx:            life,
		cancel:         cancel,
		backend:        backend,
		opts:           opts,
		width:          140,
		height:         40,
		layout:         LayoutWide,
		focus:          FocusComposer,
		mainMode:       MainThread,
		palette:        pal,
		activeTheme:    activeTheme,
		fills:          fills,
		store:          store,
		rail:           rail,
		threadView:     NewThreadViewModel(cKeys, rKeys, &pal),
		planView:       NewPlanViewModel(DefaultPlanKeys(), &pal),
		agentLog:       NewAgentLogModel(DefaultAgentLogKeys(), &pal),
		overlay:        NewOverlayModel(),
		cKeys:          cKeys,
		rKeys:          rKeys,
		useKittyImages: useKitty,
		nextKittyID:    1 + rand.IntN(0x7fffff),
		now:            time.Now(),
	}
	if strings.EqualFold(strings.TrimSpace(opts.ImageMode), "none") {
		m.threadView.SetHideImages(true)
	}
	m.applySize()
	return m
}

func (m *Model) Close() {
	m.stopAllWatches()
	if m.workspaceTrust.cancel != nil {
		m.workspaceTrust.cancel()
		m.workspaceTrust.cancel = nil
	}
	m.overlay.cancelTrust()
	if m.cancel != nil {
		m.cancel()
	}
}

type compactDimCacheKey struct {
	mainRev  uint64
	mainMode MainMode
	overlay  OverlayKind
	width    int
	height   int
	drawerW  int
	railH    int
	themeRev uint64
}

func v2EventFilter(model tea.Model, msg tea.Msg) tea.Msg {
	switch v := msg.(type) {
	case tea.MouseMotionMsg:
		if m, ok := model.(*Model); ok && m.selection.dragging {
			p := v.Mouse()
			next := m.selection.clamp(p.X-m.mainPaneOriginX(), p.Y)
			if next == m.selection.to {
				return nil
			}
			return msg
		}
		return nil
	case tea.MouseReleaseMsg:
		if m, ok := model.(*Model); ok && m.selection.dragging {
			return msg
		}
		return nil
	default:
		return msg
	}
}

// ProgramOptions applies v2's 120 fps frame cap, lifecycle context, and event filter.
func (m *Model) ProgramOptions() []tea.ProgramOption {
	return []tea.ProgramOption{
		tea.WithContext(m.ctx),
		tea.WithFPS(120),
		tea.WithFilter(v2EventFilter),
	}
}

// Run executes the interactive Bubble Tea v2 program until exit.
func (m *Model) Run(options ...tea.ProgramOption) error {
	defer m.Close()
	fd := os.Stdout.Fd()
	ownsTTY := len(options) == 0 && term.IsTerminal(fd)
	if ownsTTY {
		if w, h, err := term.GetSize(fd); err == nil && w > 0 && h > 0 {
			m.width, m.height = w, h
			m.applySize()
		}
	}
	opts := append([]tea.ProgramOption(nil), m.ProgramOptions()...)
	var size atomic.Pointer[tea.WindowSizeMsg]
	if ownsTTY {
		opts = append(opts, tea.WithFilter(func(model tea.Model, msg tea.Msg) tea.Msg {
			if v, ok := msg.(tea.WindowSizeMsg); ok {
				size.Store(&v)
			}
			return v2EventFilter(model, msg)
		}))
	}
	opts = append(opts, options...)
	p := tea.NewProgram(m, opts...)
	if ownsTTY {
		go watchTerminalSize(m.ctx, fd, &size, p.Send)
	}
	_, err := p.Run()
	return err
}

func watchTerminalSize(ctx context.Context, fd uintptr, size *atomic.Pointer[tea.WindowSizeMsg], send func(tea.Msg)) {
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			w, h, err := term.GetSize(fd)
			if err != nil || w <= 0 || h <= 0 {
				continue
			}
			current := tea.WindowSizeMsg{Width: w, Height: h}
			if last := size.Load(); last == nil || *last != current {
				send(current)
			}
		}
	}
}

func (m *Model) Layout() LayoutMode   { return m.layout }
func (m *Model) Focus() FocusZone     { return m.focus }
func (m *Model) Mode() MainMode       { return m.mainMode }
func (m *Model) Store() *Store        { return m.store }
func (m *Model) Overlay() OverlayKind { return m.overlay.Kind() }

func (m *Model) allocToken() uint64 {
	m.nextToken++
	return m.nextToken
}

func (m *Model) stopAllWatches() {
	m.dirWatch.stop()
	m.threadFeed.stop()
	m.gitFeed.stop()
	m.introFeed.stop()
	m.plansFeed.stop()
	m.planFeed.stop()
	m.planActivityFeed.stop()
	m.subagentsFeed.stop()
	m.planSubagentsFeed.stop()
}

func (m *Model) Init() tea.Cmd {
	cmds := []tea.Cmd{
		theme.TerminalQueries(),
		m.helloCmd(),
		m.loadDirectoryCmd(),
		m.startIntroWatch(sdk.IntroScope{CWD: m.opts.CWD}),
		m.scheduleNextTick(),
		dirRefreshEvery(),
	}
	if m.opts.CWD != "" {
		cmds = append(cmds, m.startPlansWatch(m.opts.CWD))
	}
	if m.opts.ThreadID.Valid() {
		cmds = append(cmds, m.switchThread(m.opts.ThreadID))
	} else if m.opts.CWD != "" {
		cmds = append(cmds, m.startGitDiffWatch("", m.opts.CWD))
	}
	if trustCmd := m.syncWorkspaceTrust(); trustCmd != nil {
		cmds = append(cmds, trustCmd)
	}
	return tea.Batch(cmds...)
}

func (m *Model) needsFastTick() bool {
	if m.store.IsRunning() || m.store.LiveSubagentCount() > 0 {
		return true
	}
	if in, running, _ := m.store.AttentionCounts(); in > 0 || running > 0 {
		return true
	}
	if m.store.WorkspaceHasRunning(m.store.WorkspaceByID(m.store.ExpandedWorkspaceID)) {
		return true
	}
	if !m.threadView.stopArmedAt.IsZero() && m.now.Sub(m.threadView.stopArmedAt) <= stopConfirmSpan {
		return true
	}
	if m.store.Connected && !m.store.StartedAt.IsZero() && m.now.After(m.store.StartedAt) && m.now.Sub(m.store.StartedAt) < time.Minute {
		return true
	}
	return false
}

func (m *Model) scheduleNextTick() tea.Cmd {
	m.tickGen++
	gen := m.tickGen
	if m.needsFastTick() {
		m.tickFast = true
		return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg{gen: gen, now: t} })
	}
	m.tickFast = false
	delay := time.Minute
	if m.store.Connected && !m.store.StartedAt.IsZero() && m.now.After(m.store.StartedAt) {
		rem := time.Minute - (m.now.Sub(m.store.StartedAt) % time.Minute)
		delay = max(time.Second, min(time.Minute, rem))
	}
	return tea.Tick(delay, func(t time.Time) tea.Msg { return tickMsg{gen: gen, now: t} })
}

func (m *Model) ensureFastTick() tea.Cmd {
	if m.tickGen == 0 || m.tickFast || !m.needsFastTick() {
		return nil
	}
	return m.scheduleNextTick()
}

func dirRefreshEvery() tea.Cmd {
	return tea.Tick(60*time.Second, func(time.Time) tea.Msg { return dirRefreshTickMsg{} })
}

func (m *Model) helloCmd() tea.Cmd {
	b := m.backend
	ctx := m.ctx
	return func() tea.Msg {
		if b == nil {
			return nil
		}
		h, err := b.Hello(ctx)
		return helloMsg{hello: h, err: err}
	}
}

func (m *Model) loadDirectoryCmd() tea.Cmd {
	m.dirSeq++
	m.dirAccRows = nil
	m.dirAccWS = nil
	return m.loadDirectoryPageCmd(m.dirSeq, 1, "")
}

func (m *Model) loadDirectoryPageCmd(seq uint64, pageNum int, cursor string) tea.Cmd {
	b := m.backend
	ctx := m.ctx
	return func() tea.Msg {
		if b == nil {
			return nil
		}
		page, err := b.ListThreadDirectory(ctx, sdk.ThreadDirectoryOptions{
			Limit:  100,
			Cursor: cursor,
		})
		if err != nil {
			return dirLoadedMsg{seq: seq, page: pageNum, err: err}
		}
		ws := page.Workspaces
		if len(ws) != len(page.Threads) {
			ws = make([]*sdk.ThreadWorkspace, len(page.Threads))
		}
		next := ""
		if page.NextCursor != nil && *page.NextCursor != "" && !page.Indexing && pageNum < 5 {
			next = *page.NextCursor
		}
		return dirLoadedMsg{
			seq:        seq,
			page:       pageNum,
			threads:    page.Threads,
			workspaces: ws,
			nextCursor: next,
		}
	}
}

func sameIDSet(a, b []sdk.ID) bool {
	if len(a) != len(b) {
		return false
	}
	if slices.Equal(a, b) {
		return true
	}
	for _, id := range a {
		if !slices.Contains(b, id) {
			return false
		}
	}
	return true
}

func (m *Model) syncDirectoryWatch() tea.Cmd {
	if m.backend == nil {
		return nil
	}
	ids := m.store.WatchableThreadIDs()
	if len(ids) == 0 {
		m.dirWatch.stop()
		m.dirWatchID = nil
		return nil
	}
	if sameIDSet(ids, m.dirWatchID) && m.dirWatch.ch != nil {
		return nil
	}
	m.dirWatch.stop()
	wctx, cancel := context.WithCancel(m.ctx)
	tok := m.allocToken()
	ch := m.backend.WatchThreadDirectory(wctx, ids)
	m.dirWatch = watchLease[sdk.ThreadDirectoryUpdate]{token: tok, cancel: cancel, ch: ch}
	m.dirWatchID = slices.Clone(ids)
	return nextFromChan(wctx, tok, ch,
		func(t uint64, u sdk.ThreadDirectoryUpdate) tea.Msg { return dirWatchMsg{token: t, update: u} },
		func(t uint64) tea.Msg { return dirWatchClosedMsg{token: t} },
	)
}

func (m *Model) maybeLoadOlderHistory() tea.Cmd {
	if m.backend == nil || !m.store.ActiveThreadID.Valid() || m.store.HistoryComplete || m.store.HistoryLoading || m.store.OldestEntryID == nil {
		return nil
	}
	if m.threadView.vp.AtBottom() || m.threadView.vp.hasAbove {
		return nil
	}
	m.store.HistoryLoading = true
	id := m.store.ActiveThreadID
	tok := m.threadFeed.token
	before := *m.store.OldestEntryID
	b := m.backend
	ctx := m.ctx
	return func() tea.Msg {
		page, err := b.History(ctx, id, sdk.Before(&before), 100)
		return historyLoadedMsg{token: tok, threadID: id, page: page, err: err}
	}
}

func (m *Model) switchThread(id sdk.ID) tea.Cmd {
	if !id.Valid() {
		return nil
	}
	if !m.now.IsZero() {
		m.store.lastNow = m.now
	}
	m.store.SetActiveThread(id)
	m.store.Notice = ""
	m.rail.Sync(m.store)
	m.rail.FocusActiveThread(id)

	var cmds []tea.Cmd
	if m.backend != nil {
		// 1. Live thread state watch (delivers the latest 50-100 entries in its
		// initial snapshot, so no duplicate History(Before: nil) RPC is needed;
		// older pages load lazily on scroll-to-top via maybeLoadOlderHistory).
		m.threadFeed.stop()
		wctx, cancel := context.WithCancel(m.ctx)
		tok := m.allocToken()
		ch := m.backend.Watch(wctx, id, sdk.Window{Min: 50, Max: 100})
		m.threadFeed = watchLease[sdk.StateUpdate]{token: tok, cancel: cancel, ch: ch}
		cmds = append(cmds, nextFromChan(wctx, tok, ch,
			func(t uint64, u sdk.StateUpdate) tea.Msg {
				return threadStateMsg{token: t, threadID: id, update: u}
			},
			func(t uint64) tea.Msg { return threadStateClosedMsg{token: t} },
		))

		// 2. Git diff watch for active thread checkout.
		cmds = append(cmds, m.startGitDiffWatch(id, ""))

		// 3. Intro watch scoped to active thread (context meter + title + uptime).
		cmds = append(cmds, m.startIntroWatch(sdk.IntroScope{ThreadID: id}))

		// 4. Refresh directory watch list so active workspace threads are tracked.
		cmds = append(cmds, m.syncDirectoryWatch())

		// 5. Active thread subagents & plan activity watches.
		cmds = append(cmds, m.startSubagentsWatch(id))
		cmds = append(cmds, m.startPlanActivityWatch(id))

		// 6. Ensure plans list watch tracks a trusted workspace directory.
		if cwd := m.store.FocusedWorkspaceCWD(); cwd != "" {
			cmds = append(cmds, m.startPlansWatch(cwd))
		}
	}
	// Switching to a thread always returns main pane to the thread view.
	m.closeSubViews()
	if trustCmd := m.syncWorkspaceTrust(); trustCmd != nil {
		cmds = append(cmds, trustCmd)
	}
	return tea.Batch(cmds...)
}

func (m *Model) closeSubViews() {
	m.mainMode = MainThread
	m.planFeed.stop()
	m.planSubagentsFeed.stop()
	m.store.ActivePlanID = ""
	m.store.ActivePlan = nil
	m.store.ActivePlanErr = nil
	m.store.PlanSubagentOwner = ""
	m.store.PlanSubagents = nil
	m.rail.SetActiveOverlay("", "")
}

func (m *Model) startPlansWatch(cwd string) tea.Cmd {
	if m.backend == nil || cwd == "" {
		return nil
	}
	if m.plansFeed.ch != nil && samePath(m.plansFeedCWD, cwd) {
		return nil
	}
	m.plansFeed.stop()
	m.plansFeedCWD = cwd
	wctx, cancel := context.WithCancel(m.ctx)
	tok := m.allocToken()
	ch := m.backend.WatchPlans(wctx, cwd, 0)
	m.plansFeed = watchLease[sdk.PlanListUpdate]{token: tok, cancel: cancel, ch: ch}
	return nextFromChan(wctx, tok, ch,
		func(t uint64, u sdk.PlanListUpdate) tea.Msg { return plansListMsg{token: t, update: u} },
		func(t uint64) tea.Msg { return plansListClosedMsg{token: t} },
	)
}

func (m *Model) startPlanDetailWatch(cwd, planID string) tea.Cmd {
	if m.backend == nil || cwd == "" || planID == "" {
		return nil
	}
	m.planFeed.stop()
	wctx, cancel := context.WithCancel(m.ctx)
	tok := m.allocToken()
	ch := m.backend.WatchPlan(wctx, cwd, planID)
	m.planFeed = watchLease[sdk.PlanUpdate]{token: tok, cancel: cancel, ch: ch}
	return nextFromChan(wctx, tok, ch,
		func(t uint64, u sdk.PlanUpdate) tea.Msg { return planDetailMsg{token: t, planID: planID, update: u} },
		func(t uint64) tea.Msg { return planDetailClosedMsg{token: t} },
	)
}

func (m *Model) startPlanActivityWatch(threadID sdk.ID) tea.Cmd {
	if m.backend == nil || !threadID.Valid() {
		return nil
	}
	m.planActivityFeed.stop()
	wctx, cancel := context.WithCancel(m.ctx)
	tok := m.allocToken()
	ch := m.backend.WatchPlanActivity(wctx, threadID)
	m.planActivityFeed = watchLease[sdk.PlanActivityUpdate]{token: tok, cancel: cancel, ch: ch}
	return nextFromChan(wctx, tok, ch,
		func(t uint64, u sdk.PlanActivityUpdate) tea.Msg {
			return planActivityMsg{token: t, threadID: threadID, update: u}
		},
		func(t uint64) tea.Msg { return planActivityClosedMsg{token: t} },
	)
}

func (m *Model) startSubagentsWatch(threadID sdk.ID) tea.Cmd {
	if m.backend == nil || !threadID.Valid() {
		return nil
	}
	m.subagentsFeed.stop()
	wctx, cancel := context.WithCancel(m.ctx)
	tok := m.allocToken()
	ch := m.backend.WatchSubagents(wctx, threadID)
	m.subagentsFeed = watchLease[sdk.SubagentUpdate]{token: tok, cancel: cancel, ch: ch}
	return nextFromChan(wctx, tok, ch,
		func(t uint64, u sdk.SubagentUpdate) tea.Msg {
			return subagentsMsg{token: t, threadID: threadID, update: u}
		},
		func(t uint64) tea.Msg { return subagentsClosedMsg{token: t} },
	)
}

func (m *Model) syncPlanSubagentsWatch(plan *sdk.Plan) tea.Cmd {
	if m.backend == nil || plan == nil || len(plan.Runs) == 0 {
		m.planSubagentsFeed.stop()
		m.store.PlanSubagentOwner = ""
		m.store.PlanSubagents = nil
		return nil
	}
	runThread := plan.Runs[0].ThreadID
	if !runThread.Valid() || runThread == m.store.ActiveThreadID {
		m.planSubagentsFeed.stop()
		m.store.PlanSubagentOwner = ""
		m.store.PlanSubagents = nil
		return nil
	}
	if m.store.PlanSubagentOwner == runThread && m.planSubagentsFeed.ch != nil {
		return nil
	}
	m.planSubagentsFeed.stop()
	m.store.PlanSubagentOwner = runThread
	wctx, cancel := context.WithCancel(m.ctx)
	tok := m.allocToken()
	ch := m.backend.WatchSubagents(wctx, runThread)
	m.planSubagentsFeed = watchLease[sdk.SubagentUpdate]{token: tok, cancel: cancel, ch: ch}
	return nextFromChan(wctx, tok, ch,
		func(t uint64, u sdk.SubagentUpdate) tea.Msg {
			return planSubagentsMsg{token: t, threadID: runThread, update: u}
		},
		func(t uint64) tea.Msg { return planSubagentsClosedMsg{token: t} },
	)
}

func (m *Model) loadPlanHistoryCmd(cwd, planID string, before sdk.ID) tea.Cmd {
	b := m.backend
	ctx := m.ctx
	if b == nil || cwd == "" || planID == "" {
		return nil
	}
	m.store.ActivePlanHistoryLoading = true
	return func() tea.Msg {
		page, err := b.PlanHistory(ctx, cwd, planID, before)
		return planHistoryMsg{planID: planID, before: before, page: page, err: err}
	}
}

func (m *Model) runPlanCmd(req PlanRunMsg) tea.Cmd {
	b := m.backend
	ctx := m.ctx
	if b == nil {
		return nil
	}
	sel := sdk.PlanSelection{
		PlanID:    req.PlanID,
		Revision:  req.Revision,
		StepIDs:   req.StepIDs,
		RequestID: newRequestID(),
	}
	threadID := m.store.ActiveThreadID
	cwd := m.store.FocusedWorkspaceCWD()
	return func() tea.Msg {
		if req.Worktree {
			src := sdk.PlanWorktreeSource{Thread: threadID}
			if !src.Thread.Valid() {
				src = sdk.PlanWorktreeSource{CWD: cwd}
			}
			res, err := b.RunPlanInWorktree(ctx, src, sel)
			return planActionMsg{kind: "run-worktree", threadID: res.ThreadID, err: err}
		}
		_, err := b.RunPlan(ctx, threadID, sel)
		return planActionMsg{kind: "run", threadID: threadID, err: err}
	}
}

func (m *Model) togglePlanCloseCmd(planID string, closed bool) tea.Cmd {
	b := m.backend
	ctx := m.ctx
	cwd := m.store.FocusedWorkspaceCWD()
	if b == nil || cwd == "" {
		return nil
	}
	return func() tea.Msg {
		return planActionMsg{kind: "close", err: b.SetPlanClosed(ctx, cwd, planID, closed)}
	}
}

func (m *Model) loadCatalogCmd() tea.Cmd {
	b := m.backend
	ctx := m.ctx
	threadID := m.store.ActiveThreadID
	if b == nil || !threadID.Valid() {
		return func() tea.Msg {
			return catalogLoadedMsg{err: errNoActiveThread}
		}
	}
	return func() tea.Msg {
		cat, err := b.ModelCatalog(ctx, threadID)
		return catalogLoadedMsg{catalog: cat, err: err}
	}
}

func (m *Model) loadSettingsCmd() tea.Cmd {
	b := m.backend
	ctx := m.ctx
	if b == nil {
		return nil
	}
	return func() tea.Msg {
		snap, err := b.Settings(ctx)
		return settingsLoadedMsg{settings: snap, err: err}
	}
}

func (m *Model) loadDiffSummaryCmd(baseline string) tea.Cmd {
	b := m.backend
	ctx := m.ctx
	threadID := m.store.ActiveThreadID
	cwd := m.store.FocusedWorkspaceCWD()
	if baseline == "" {
		baseline = sdk.GitDiffHead
	}
	return func() tea.Msg {
		if b == nil {
			return nil
		}
		if threadID.Valid() {
			sum, err := b.GitDiffSummary(ctx, threadID, baseline)
			return diffSummaryLoadedMsg{summary: sum, err: err}
		}
		if cwd != "" {
			sum, err := b.GitDiffSummaryAt(ctx, cwd)
			return diffSummaryLoadedMsg{summary: sum, err: err}
		}
		return diffSummaryLoadedMsg{err: errNoActiveThread}
	}
}

func (m *Model) allocKittyID() int {
	m.nextKittyID++
	if m.nextKittyID <= 0 || m.nextKittyID > 0xffffff {
		m.nextKittyID = 1
	}
	return m.nextKittyID
}

func (m *Model) uploadKittyImageCmd(ref sdk.ImageRef) tea.Cmd {
	if !m.useKittyImages {
		return nil
	}
	asset := m.store.Images[ref]
	if asset == nil || asset.Loading || asset.Err != "" || asset.Decoded.Img == nil {
		return nil
	}
	maxCols := max(4, m.mainWidth()-7)
	cols, rows := imgrender.PreviewCells(asset.Decoded, maxCols)
	if cols <= 0 || rows <= 0 {
		return nil
	}
	if asset.KittyUploaded && asset.KittyCols == cols && asset.KittyRows == rows {
		return nil
	}
	oldID := asset.KittyID
	id := m.allocKittyID()
	payload := imgrender.KittyUpload(asset.Decoded, id, cols, rows)
	if payload == "" {
		return nil
	}
	if oldID > 0 {
		payload = imgrender.KittyDelete(oldID) + payload
	}
	asset.KittyID = id
	asset.KittyCols = cols
	asset.KittyRows = rows
	asset.KittyUploaded = true
	m.store.ImagesRev++
	return tea.Raw(payload)
}

func (m *Model) syncKittyImagesOnResize(forceReupload bool) tea.Cmd {
	if !m.useKittyImages || len(m.store.Images) == 0 || !m.store.ActiveThreadID.Valid() {
		return nil
	}
	var cmds []tea.Cmd
	for ref, asset := range m.store.Images {
		if ref.ThreadID != m.store.ActiveThreadID {
			continue
		}
		if forceReupload && asset != nil {
			asset.KittyUploaded = false
			asset.KittyID = 0
		}
		if cmd := m.uploadKittyImageCmd(ref); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

func (m *Model) fetchMissingImagesCmd() tea.Cmd {
	if m.backend == nil {
		return nil
	}
	refs := m.store.MissingImageRefs()
	if len(refs) == 0 {
		return nil
	}
	cmds := make([]tea.Cmd, 0, len(refs))
	b := m.backend
	ctx := m.ctx
	for _, ref := range refs {
		r := ref
		cmds = append(cmds, func() tea.Msg {
			img, err := b.GetImage(ctx, r)
			return imageLoadedMsg{ref: r, img: img, err: err}
		})
	}
	return tea.Batch(cmds...)
}

func (m *Model) loadDiffPatchCmd(revision string, fileIndex int) tea.Cmd {
	b := m.backend
	ctx := m.ctx
	threadID := m.store.ActiveThreadID
	cwd := m.store.FocusedWorkspaceCWD()
	return func() tea.Msg {
		if b == nil {
			return nil
		}
		if threadID.Valid() {
			patch, err := b.GitDiffFile(ctx, threadID, revision, fileIndex)
			return diffPatchLoadedMsg{fileIndex: fileIndex, patch: patch, err: err}
		}
		if cwd != "" {
			patch, err := b.GitDiffFileAt(ctx, cwd, revision, fileIndex)
			return diffPatchLoadedMsg{fileIndex: fileIndex, patch: patch, err: err}
		}
		return diffPatchLoadedMsg{fileIndex: fileIndex, err: errNoActiveThread}
	}
}

func (m *Model) applyModelCmd(msg ApplyModelMsg) tea.Cmd {
	b := m.backend
	ctx := m.ctx
	threadID := m.store.ActiveThreadID
	level := msg.Level
	if !msg.Default && level == "" {
		level = currentThinking(m.store, m.overlay.settings, false)
	}
	return func() tea.Msg {
		if b == nil {
			return nil
		}
		if msg.Default {
			change := sdk.SettingsChange{Model: &msg.Model}
			if level != "" {
				change.ThinkingLevel = level
			}
			snap, err := b.ConfigureSettings(ctx, change)
			return configAppliedMsg{notice: "Default model: " + msg.Model.ModelID, settings: &snap, err: err}
		}
		if !threadID.Valid() {
			return configAppliedMsg{err: errNoActiveThread}
		}
		err := b.ConfigureCatalogThread(ctx, threadID, &msg.Model, level)
		return configAppliedMsg{notice: "Model: " + msg.Model.ModelID, err: err}
	}
}

func (m *Model) applyThinkingCmd(msg ApplyThinkingMsg) tea.Cmd {
	b := m.backend
	ctx := m.ctx
	threadID := m.store.ActiveThreadID
	return func() tea.Msg {
		if b == nil {
			return nil
		}
		if msg.Default {
			snap, err := b.ConfigureSettings(ctx, sdk.SettingsChange{ThinkingLevel: msg.Level})
			return configAppliedMsg{notice: "Default thinking: " + msg.Level, settings: &snap, err: err}
		}
		if !threadID.Valid() {
			return configAppliedMsg{err: errNoActiveThread}
		}
		err := b.ConfigureCatalogThread(ctx, threadID, nil, msg.Level)
		return configAppliedMsg{notice: "Thinking: " + msg.Level, err: err}
	}
}

func (m *Model) applyReasoningCmd(mode sdk.ReasoningMode) tea.Cmd {
	b := m.backend
	ctx := m.ctx
	m.detailsOverridden = false
	m.threadView.SetShowReasoning(mode == sdk.ReasoningExpanded)
	if b == nil {
		m.store.Notice = "Reasoning: " + string(mode)
		m.store.NoticeRole = theme.RoleQuiet
		return nil
	}
	return func() tea.Msg {
		snap, err := b.ConfigureSettings(ctx, sdk.SettingsChange{Reasoning: mode})
		return configAppliedMsg{notice: "Reasoning: " + string(mode), settings: &snap, err: err}
	}
}

func (m *Model) copyToClipboard(content, emptyNotice, okNotice string) tea.Cmd {
	if strings.TrimSpace(content) == "" {
		m.store.Notice = emptyNotice
		m.store.NoticeRole = theme.RoleWarning
		return nil
	}
	m.store.Notice = okNotice
	m.store.NoticeRole = theme.RoleSuccess
	if m.opts.CopyText != nil {
		if err := m.opts.CopyText(content); err != nil {
			m.store.Notice = "Copy failed: " + text.OneLine(err.Error())
			m.store.NoticeRole = theme.RoleError
		}
		return nil
	}
	return tea.SetClipboard(content)
}

func (m *Model) executeAction(id string) tea.Cmd {
	m.overlay.Close()
	m.showHelp = false
	m.leaderPending = ""
	m.store.Notice = ""
	switch id {
	case "threads":
		m.overlay.OpenThreadSwitcher(m.store)
		return m.setFocus(FocusComposer)
	case "archive":
		return m.openThreadArchive()
	case "plans":
		m.closeSubViews()
		m.mainMode = MainPlansList
		m.plansList.Open("")
		return m.setFocus(FocusComposer)
	case "diff":
		m.overlay.OpenDiff(m.store.GitDiff)
		return tea.Batch(m.setFocus(FocusComposer), m.loadDiffSummaryCmd(sdk.GitDiffHead))
	case "model":
		m.overlay.OpenModelPicker(false)
		return tea.Batch(m.setFocus(FocusComposer), m.loadCatalogCmd())
	case "load-catalog":
		return m.loadCatalogCmd()
	case "thinking":
		m.overlay.OpenThinkingPicker(currentThinking(m.store, m.overlay.settings, false), false)
		return m.setFocus(FocusComposer)
	case "config":
		m.overlay.OpenSettings()
		return tea.Batch(m.setFocus(FocusComposer), m.loadSettingsCmd())
	case "theme":
		m.overlay.OpenThemePicker(m.activeTheme, m.fills)
		return m.setFocus(FocusComposer)
	case "agents":
		m.store.AgentsSectionExpanded = !m.store.AgentsSectionExpanded
		m.rail.Sync(m.store)
		if m.store.AgentsSectionExpanded {
			m.rail.FocusByKey("sec:agents")
			return m.setFocus(FocusRail)
		}
		return nil
	case "usage":
		u := m.store.SpendUsage()
		summary := fmt.Sprintf("Usage: %s · %s", FormatTokens(u.TotalTokens), FormatCost(u.CostUSD))
		if ctx := m.store.ContextUsage(); ctx.Known {
			summary += fmt.Sprintf(" · ctx %d%% (%s/%s)", ctx.Percent, FormatTokens(ctx.Used), FormatTokens(ctx.Window))
		}
		m.store.Notice = summary
		m.store.NoticeRole = theme.RoleQuiet
		return nil
	case "trust":
		return m.openWorkspaceTrust()
	case "new":
		ws := m.rail.SelectedWorkspace(m.store)
		wsID, cwd := "", m.opts.CWD
		if ws != nil {
			wsID, cwd = ws.ID, ws.CWD
		}
		m.store.Notice = "Creating thread…"
		m.store.NoticeRole = theme.RoleQuiet
		return m.createThreadCmd(wsID, cwd, "")
	case "details":
		next := !m.threadView.ShowReasoning()
		m.detailsOverridden = true
		m.threadView.SetShowReasoning(next)
		if next {
			m.store.Notice = "Thinking & tool details expanded"
		} else {
			m.store.Notice = "Thinking & tool details folded"
		}
		m.store.NoticeRole = theme.RoleQuiet
		return nil
	case "copy":
		return m.copyToClipboard(LastAnswer(m.store), "No assistant answer to copy", "✓ Copied last answer")
	case "copy-code":
		return m.copyToClipboard(LastCodeBlock(m.store), "No code block to copy", "✓ Copied last code block")
	case "palette":
		m.overlay.OpenPalette()
		return m.setFocus(FocusComposer)
	case "help":
		m.showHelp = true
		m.store.Notice = ""
		return nil
	case "next-input", "next-active", "next-open":
		return m.jumpOpenThread(1)
	case "quit":
		return tea.Quit
	}
	return nil
}

type staticErr string

func (e staticErr) Error() string { return string(e) }

const errNoActiveThread staticErr = "open a thread first"

func (m *Model) startGitDiffWatch(threadID sdk.ID, cwd string) tea.Cmd {
	if m.backend == nil {
		return nil
	}
	m.gitFeed.stop()
	wctx, cancel := context.WithCancel(m.ctx)
	tok := m.allocToken()
	var ch <-chan sdk.GitDiffUpdate
	if threadID.Valid() {
		ch = m.backend.WatchGitDiff(wctx, threadID)
	} else if cwd != "" {
		ch = m.backend.WatchGitDiffAt(wctx, cwd)
	} else {
		cancel()
		return nil
	}
	m.gitFeed = watchLease[sdk.GitDiffUpdate]{token: tok, cancel: cancel, ch: ch}
	return nextFromChan(wctx, tok, ch,
		func(t uint64, u sdk.GitDiffUpdate) tea.Msg { return gitDiffMsg{token: t, update: u} },
		func(t uint64) tea.Msg { return gitDiffClosedMsg{token: t} },
	)
}

func (m *Model) startIntroWatch(scope sdk.IntroScope) tea.Cmd {
	if m.backend == nil {
		return nil
	}
	m.introFeed.stop()
	wctx, cancel := context.WithCancel(m.ctx)
	tok := m.allocToken()
	ch := m.backend.WatchIntro(wctx, scope)
	m.introFeed = watchLease[sdk.IntroUpdate]{token: tok, cancel: cancel, ch: ch}
	return nextFromChan(wctx, tok, ch,
		func(t uint64, u sdk.IntroUpdate) tea.Msg { return introMsg{token: t, update: u} },
		func(t uint64) tea.Msg { return introClosedMsg{token: t} },
	)
}

func (m *Model) createThreadCmd(wsID, cwd, autoSubmit string) tea.Cmd {
	b := m.backend
	ctx := m.ctx
	if cwd == "" {
		if ws := m.store.WorkspaceByID(wsID); ws != nil && ws.CWD != "" {
			cwd = ws.CWD
		} else {
			cwd = m.opts.CWD
		}
	}
	return func() tea.Msg {
		if b == nil {
			return nil
		}
		row, err := b.CreateThread(ctx, sdk.ThreadCreation{CWD: cwd})
		if err != nil {
			// Fallback to core thread.new if threadDirectory:2 is unavailable.
			th, err2 := b.NewThread(ctx, sdk.NewThread{CWD: cwd})
			if err2 != nil {
				return threadCreatedMsg{workspaceID: wsID, cwd: cwd, err: err}
			}
			row = sdk.ThreadDirectoryRow{
				ID:       th.ID,
				Status:   "idle",
				Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: cwd},
			}
		}
		return threadCreatedMsg{row: row, workspaceID: wsID, cwd: cwd, autoSubmit: autoSubmit}
	}
}

func (m *Model) submitCmd(threadID sdk.ID, prompt string, followUp bool, images []sdk.Image) tea.Cmd {
	b := m.backend
	ctx := m.ctx
	mode := sdk.Steer
	if followUp {
		mode = sdk.FollowUp
	}
	reqID := newRequestID()
	return func() tea.Msg {
		if b == nil {
			return nil
		}
		rec, err := b.Submit(ctx, sdk.Input{
			ThreadID:  threadID,
			RequestID: reqID,
			Text:      prompt,
			WhenBusy:  mode,
			Images:    images,
		})
		return submitResultMsg{threadID: threadID, receipt: rec, err: err}
	}
}

func (m *Model) loadPastedImageCmd(path string) tea.Cmd {
	return func() tea.Msg {
		data, err := os.ReadFile(path)
		if err != nil {
			return stagedImageLoadedMsg{err: err}
		}
		if len(data) == 0 || len(data) > sdk.MaxImageBytes {
			return stagedImageLoadedMsg{err: fmt.Errorf("image exceeds %d MiB limit", sdk.MaxImageBytes>>20)}
		}
		mime := http.DetectContentType(data)
		switch mime {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
		default:
			return stagedImageLoadedMsg{err: fmt.Errorf("unsupported image format %s", mime)}
		}
		return stagedImageLoadedMsg{
			label: filepath.Base(path),
			img:   sdk.Image{MIMEType: mime, Data: data},
		}
	}
}

func (m *Model) abortCmd(threadID sdk.ID) tea.Cmd {
	b := m.backend
	ctx := m.ctx
	return func() tea.Msg {
		if b == nil {
			return nil
		}
		return abortResultMsg{threadID: threadID, err: b.Abort(ctx, threadID)}
	}
}

func (m *Model) applySize() {
	m.layout = LayoutForWidth(m.width)
	mainW := m.mainWidth()
	m.threadView.SetSize(mainW, m.height)
	railH := m.height
	if m.layout != LayoutWide {
		railH = max(1, m.height-min(2, max(0, m.height-1)))
	}
	m.rail.SetHeight(railH)
}

func (m *Model) mainWidth() int {
	if m.layout == LayoutWide {
		return max(1, m.width-RailWidth-1)
	}
	return max(1, m.width)
}

func (m *Model) visibleRailWidth() int {
	if m.layout == LayoutWide {
		return RailWidth
	}
	if m.focus == FocusRail {
		if m.layout == LayoutTiny {
			return m.width
		}
		return min(RailWidth, m.width)
	}
	return 0
}

func (m *Model) setFocus(zone FocusZone) tea.Cmd {
	m.focus = zone
	if zone == FocusRail {
		m.rail.Sync(m.store)
		return m.threadView.SetFocused(false)
	}
	return m.threadView.SetFocused(true)
}

func (m *Model) jumpOpenThread(delta int) tea.Cmd {
	id := m.store.NextOpenThread(delta)
	if !id.Valid() {
		m.store.Notice = "No open threads"
		m.store.NoticeRole = theme.RoleQuiet
		return nil
	}
	return tea.Batch(m.switchThread(id), m.setFocus(FocusComposer))
}

func (m *Model) jumpOpenIndex(idx int) tea.Cmd {
	open := m.store.OpenThreads()
	if len(open) == 0 {
		m.store.Notice = "No open threads"
		m.store.NoticeRole = theme.RoleQuiet
		return nil
	}
	if idx < 0 || idx >= len(open) {
		m.store.Notice = fmt.Sprintf("No open thread #%d (%d open)", idx+1, len(open))
		m.store.NoticeRole = theme.RoleQuiet
		return nil
	}
	return tea.Batch(m.switchThread(open[idx].ThreadID), m.setFocus(FocusComposer))
}

func (m *Model) dismissOpenThread(id sdk.ID) tea.Cmd {
	if !id.Valid() {
		m.store.Notice = "No open thread to dismiss"
		m.store.NoticeRole = theme.RoleQuiet
		return nil
	}
	nextKey := m.rail.NextKeyAfterDismissOpen(id)
	if !m.store.DismissOpenThread(id) {
		m.store.Notice = "Thread is not in open"
		m.store.NoticeRole = theme.RoleQuiet
		return nil
	}
	m.store.Notice = ""
	m.rail.Sync(m.store)
	if nextKey != "" {
		m.rail.FocusByKey(nextKey)
	}
	if m.backend != nil {
		return m.syncDirectoryWatch()
	}
	return nil
}

func openJumpIndex(msg tea.KeyPressMsg) int {
	if msg.Code >= '1' && msg.Code <= '9' {
		return int(msg.Code - '1')
	}
	s := msg.String()
	if strings.HasPrefix(s, "alt+") && len(s) == 5 && s[4] >= '1' && s[4] <= '9' {
		return int(s[4] - '1')
	}
	return -1
}

func (m *Model) jumpAdjacentWorkspace(delta int) tea.Cmd {
	wsID, threadID := m.store.AdjacentWorkspace(delta)
	if wsID == "" {
		return nil
	}
	m.store.FocusedWorkspaceID = wsID
	m.store.ExpandedWorkspaceID = wsID
	m.store.ExpandedWorkspaceCollapsed = false
	if threadID.Valid() && threadID != m.store.ActiveThreadID {
		return m.switchThread(threadID)
	}
	m.rail.Sync(m.store)
	return m.syncDirectoryWatch()
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// 1. Terminal color / OSC messages.
	if handled, cmd := m.palette.HandleTerminalMsg(msg, m.activeTheme, m.fills); handled {
		m.threadView.SyncTheme(&m.palette)
		return m, cmd
	}

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.selection = paneSelection{}
		m.overlay.archiveVisible = false
		m.overlay.trust.grantVisible = false
		m.width = msg.Width
		m.height = msg.Height
		m.applySize()
		if m.useKittyImages && len(m.store.Images) > 0 && m.store.ActiveThreadID.Valid() {
			m.kittyResizeGen++
			gen := m.kittyResizeGen
			return m, tea.Tick(120*time.Millisecond, func(time.Time) tea.Msg { return kittyResizeMsg{gen: gen} })
		}
		return m, nil

	case kittyResizeMsg:
		if msg.gen != m.kittyResizeGen {
			return m, nil
		}
		return m, m.syncKittyImagesOnResize(false)

	case tickMsg:
		if msg.gen != 0 && msg.gen != m.tickGen {
			return m, nil
		}
		m.now = msg.now
		return m, m.scheduleNextTick()

	case dirRefreshTickMsg:
		return m, tea.Batch(m.loadDirectoryCmd(), dirRefreshEvery())

	// Server edge events -> Store.
	case helloMsg:
		m.store.ApplyHello(msg.hello, msg.err)
		return m, nil

	case dirLoadedMsg:
		if msg.seq != m.dirSeq {
			return m, nil
		}
		if msg.err != nil {
			if len(m.dirAccRows) == 0 {
				m.store.Notice = "Directory: " + text.OneLine(msg.err.Error())
				m.store.NoticeRole = theme.RoleWarning
			}
			return m, nil
		}
		if msg.page <= 1 {
			m.dirAccRows = append([]sdk.ThreadDirectoryRow(nil), msg.threads...)
			m.dirAccWS = append([]*sdk.ThreadWorkspace(nil), msg.workspaces...)
		} else {
			m.dirAccRows = append(m.dirAccRows, msg.threads...)
			m.dirAccWS = append(m.dirAccWS, msg.workspaces...)
		}
		m.store.ApplyDirectory(m.dirAccRows, m.dirAccWS, m.now)
		m.rail.SyncPreserveScroll(m.store)
		var cmds []tea.Cmd
		if !m.store.ActiveThreadID.Valid() {
			if id := m.store.DefaultThreadChoice(); id.Valid() {
				cmds = append(cmds, m.switchThread(id))
			} else {
				cmds = append(cmds, m.syncDirectoryWatch())
			}
		} else {
			cmds = append(cmds, m.syncDirectoryWatch())
		}
		if trustCmd := m.syncWorkspaceTrust(); trustCmd != nil {
			cmds = append(cmds, trustCmd)
		}
		if msg.nextCursor != "" && msg.page > 0 && msg.page < 5 {
			cmds = append(cmds, m.loadDirectoryPageCmd(msg.seq, msg.page+1, msg.nextCursor))
		}
		if tCmd := m.ensureFastTick(); tCmd != nil {
			cmds = append(cmds, tCmd)
		}
		return m, tea.Batch(cmds...)

	case dirWatchMsg:
		if msg.token != m.dirWatch.token {
			return m, nil
		}
		var refresh tea.Cmd
		if msg.update.Err == nil {
			// A queued report can predate our write. Rebuild the lease when
			// the reply arrives rather than applying it to the target mid-write.
			report := msg.update.Report
			if m.archivePending.Valid() {
				report.Threads = slices.DeleteFunc(slices.Clone(report.Threads), func(row sdk.ThreadDirectoryRow) bool {
					return row.ID == m.archivePending
				})
			}
			if m.store.ApplyDirectoryWatch(report, m.now) {
				refresh = m.loadDirectoryCmd()
			}
			m.rail.SyncPreserveScroll(m.store)
		}
		next := nextFromChan(m.ctx, msg.token, m.dirWatch.ch,
			func(t uint64, u sdk.ThreadDirectoryUpdate) tea.Msg { return dirWatchMsg{token: t, update: u} },
			func(t uint64) tea.Msg { return dirWatchClosedMsg{token: t} },
		)
		return m, tea.Batch(next, refresh)

	case dirWatchClosedMsg:
		if msg.token == m.dirWatch.token {
			m.dirWatch.ch = nil
		}
		return m, nil

	case threadStateMsg:
		if msg.token != m.threadFeed.token {
			return m, nil
		}
		var cmds []tea.Cmd
		if msg.update.Err != nil {
			m.store.ConnectErr = text.OneLine(msg.update.Err.Error())
		} else {
			if m.store.ApplySnapshot(msg.update.Snapshot, m.now) {
				m.rail.SyncPreserveScroll(m.store)
			}
			if tCmd := m.ensureFastTick(); tCmd != nil {
				cmds = append(cmds, tCmd)
			}
			if imgCmd := m.fetchMissingImagesCmd(); imgCmd != nil {
				cmds = append(cmds, imgCmd)
			}
			if trustCmd := m.syncWorkspaceTrust(); trustCmd != nil {
				cmds = append(cmds, trustCmd)
			}
		}
		cmds = append(cmds, nextFromChan(m.ctx, msg.token, m.threadFeed.ch,
			func(t uint64, u sdk.StateUpdate) tea.Msg {
				return threadStateMsg{token: t, threadID: msg.threadID, update: u}
			},
			func(t uint64) tea.Msg { return threadStateClosedMsg{token: t} },
		))
		return m, tea.Batch(cmds...)

	case threadStateClosedMsg:
		if msg.token == m.threadFeed.token {
			m.threadFeed.ch = nil
		}
		return m, nil

	case historyLoadedMsg:
		if msg.token != m.threadFeed.token {
			return m, nil
		}
		if msg.err == nil {
			m.store.ApplyHistory(msg.threadID, msg.page)
			return m, m.fetchMissingImagesCmd()
		} else {
			m.store.HistoryLoading = false
		}
		return m, nil

	case imageLoadedMsg:
		m.store.ApplyImage(msg.ref, msg.img, msg.err)
		return m, m.uploadKittyImageCmd(msg.ref)

	case composerClipboardMsg:
		if msg.threadID != m.store.ActiveThreadID {
			return m, nil
		}
		if msg.err != nil {
			m.store.Notice = "Clipboard unavailable: " + text.OneLine(msg.err.Error())
			m.store.NoticeRole = theme.RoleWarning
			return m, nil
		}
		return m.Update(tea.PasteMsg{Content: msg.content})

	case tea.PasteMsg:
		if m.focus != FocusComposer || m.mainMode != MainThread || m.overlay.Active() || m.showHelp {
			return m, nil
		}
		var cmd tea.Cmd
		m.threadView, cmd = m.threadView.Update(msg, m.store, true)
		return m, cmd

	case PasteImagePathMsg:
		return m, m.loadPastedImageCmd(msg.Path)

	case stagedImageLoadedMsg:
		if msg.err != nil {
			m.store.Notice = "Image: " + text.OneLine(msg.err.Error())
			m.store.NoticeRole = theme.RoleWarning
			return m, nil
		}
		if !m.threadView.AddStagedImage(msg.label, msg.img) {
			m.store.Notice = "Image limit reached (max 4 images / 5 MiB)"
			m.store.NoticeRole = theme.RoleWarning
			return m, nil
		}
		m.store.Notice = "Attached " + msg.label
		m.store.NoticeRole = theme.RoleQuiet
		return m, nil

	case CopyCodeBlockMsg:
		code := CodeBlockByRef(m.store, msg.EntryID, msg.MsgIdx, msg.Index)
		return m, m.copyToClipboard(code, "No code block found to copy", "✓ Copied code block")

	case OpenURLLinkMsg:
		return m, openURLCmd(m.ctx, msg.URL, m.opts.OpenURL)

	case OpenFileLinkMsg:
		return m, openFileCmd(m.ctx, msg.Path, msg.Line, m.store.ActiveThreadCWD(), m.opts.OpenFile)

	case linkOpenResultMsg:
		if msg.err != nil {
			m.store.Notice = "Open failed: " + text.OneLine(msg.err.Error())
			m.store.NoticeRole = theme.RoleWarning
		} else if msg.label != "" {
			m.store.Notice = "Opened " + text.Truncate(text.OneLine(msg.label), 40)
			m.store.NoticeRole = theme.RoleQuiet
		}
		if msg.returnedFromUI {
			return m, m.syncKittyImagesOnResize(true)
		}
		return m, nil

	case gitDiffMsg:
		if msg.token != m.gitFeed.token {
			return m, nil
		}
		m.store.ApplyGitDiff(msg.update)
		return m, nextFromChan(m.ctx, msg.token, m.gitFeed.ch,
			func(t uint64, u sdk.GitDiffUpdate) tea.Msg { return gitDiffMsg{token: t, update: u} },
			func(t uint64) tea.Msg { return gitDiffClosedMsg{token: t} },
		)

	case gitDiffClosedMsg:
		if msg.token == m.gitFeed.token {
			m.gitFeed.ch = nil
		}
		return m, nil

	case introMsg:
		if msg.token != m.introFeed.token {
			return m, nil
		}
		var cmds []tea.Cmd
		if msg.update.Err == nil {
			m.store.ApplyIntro(msg.update.Report)
			m.rail.SyncPreserveScroll(m.store)
			if tCmd := m.ensureFastTick(); tCmd != nil {
				cmds = append(cmds, tCmd)
			}
		}
		cmds = append(cmds, nextFromChan(m.ctx, msg.token, m.introFeed.ch,
			func(t uint64, u sdk.IntroUpdate) tea.Msg { return introMsg{token: t, update: u} },
			func(t uint64) tea.Msg { return introClosedMsg{token: t} },
		))
		return m, tea.Batch(cmds...)

	case introClosedMsg:
		if msg.token == m.introFeed.token {
			m.introFeed.ch = nil
		}
		return m, nil

	case threadCreatedMsg:
		if msg.err != nil {
			m.store.Notice = "New thread failed: " + text.OneLine(msg.err.Error())
			m.store.NoticeRole = theme.RoleError
			return m, nil
		}
		m.store.AddCreatedThread(msg.row, msg.workspaceID, msg.cwd)
		cmds := []tea.Cmd{
			m.switchThread(msg.row.ID),
			m.setFocus(FocusComposer),
			m.loadDirectoryCmd(),
		}
		if msg.autoSubmit != "" {
			cmds = append(cmds, m.submitCmd(msg.row.ID, msg.autoSubmit, false, nil))
		}
		return m, tea.Batch(cmds...)

	case threadArchiveResultMsg:
		return m, m.finishThreadArchive(msg)

	case workspaceTrustMsg:
		return m, m.receiveWorkspaceTrust(msg)

	case submitResultMsg:
		if msg.err != nil {
			m.store.Notice = "Submit failed: " + text.OneLine(msg.err.Error())
			m.store.NoticeRole = theme.RoleError
		} else {
			m.store.Notice = ""
		}
		return m, nil

	case abortResultMsg:
		if msg.err != nil {
			m.store.Notice = "Stop failed: " + text.OneLine(msg.err.Error())
			m.store.NoticeRole = theme.RoleWarning
		} else {
			m.store.Notice = ""
		}
		return m, nil

	case plansListMsg:
		if msg.token != m.plansFeed.token {
			return m, nil
		}
		m.store.ApplyPlans(msg.update)
		m.rail.SyncPreserveScroll(m.store)
		return m, nextFromChan(m.ctx, msg.token, m.plansFeed.ch,
			func(t uint64, u sdk.PlanListUpdate) tea.Msg { return plansListMsg{token: t, update: u} },
			func(t uint64) tea.Msg { return plansListClosedMsg{token: t} },
		)

	case plansListClosedMsg:
		if msg.token == m.plansFeed.token {
			m.plansFeed.ch = nil
		}
		return m, nil

	case planDetailMsg:
		if msg.token != m.planFeed.token {
			return m, nil
		}
		m.store.ApplyPlanDetail(msg.planID, msg.update)
		m.planView.SyncPlan(m.store.ActivePlan)
		cmds := []tea.Cmd{
			nextFromChan(m.ctx, msg.token, m.planFeed.ch,
				func(t uint64, u sdk.PlanUpdate) tea.Msg {
					return planDetailMsg{token: t, planID: msg.planID, update: u}
				},
				func(t uint64) tea.Msg { return planDetailClosedMsg{token: t} },
			),
		}
		if cmd := m.syncPlanSubagentsWatch(m.store.ActivePlan); cmd != nil {
			cmds = append(cmds, cmd)
		}
		return m, tea.Batch(cmds...)

	case planDetailClosedMsg:
		if msg.token == m.planFeed.token {
			m.planFeed.ch = nil
		}
		return m, nil

	case planHistoryMsg:
		if msg.err != nil {
			m.store.ActivePlanHistoryLoading = false
			m.store.Notice = "Plan history: " + text.OneLine(msg.err.Error())
			m.store.NoticeRole = theme.RoleWarning
		} else {
			m.store.ApplyPlanHistory(msg.planID, msg.before, msg.page)
		}
		return m, nil

	case planActivityMsg:
		if msg.token != m.planActivityFeed.token {
			return m, nil
		}
		m.store.ApplyPlanActivity(msg.threadID, msg.update)
		return m, nextFromChan(m.ctx, msg.token, m.planActivityFeed.ch,
			func(t uint64, u sdk.PlanActivityUpdate) tea.Msg {
				return planActivityMsg{token: t, threadID: msg.threadID, update: u}
			},
			func(t uint64) tea.Msg { return planActivityClosedMsg{token: t} },
		)

	case planActivityClosedMsg:
		if msg.token == m.planActivityFeed.token {
			m.planActivityFeed.ch = nil
		}
		return m, nil

	case planActionMsg:
		if msg.err != nil {
			m.store.Notice = "Plan: " + text.OneLine(msg.err.Error())
			m.store.NoticeRole = theme.RoleError
			return m, nil
		}
		if msg.kind == "run-worktree" && msg.threadID.Valid() {
			return m, tea.Batch(m.loadDirectoryCmd(), m.switchThread(msg.threadID), m.setFocus(FocusComposer))
		}
		return m, nil

	case subagentsMsg:
		if msg.token != m.subagentsFeed.token {
			return m, nil
		}
		m.store.ApplySubagents(msg.threadID, msg.update, m.now)
		m.rail.SyncPreserveScroll(m.store)
		return m, nextFromChan(m.ctx, msg.token, m.subagentsFeed.ch,
			func(t uint64, u sdk.SubagentUpdate) tea.Msg {
				return subagentsMsg{token: t, threadID: msg.threadID, update: u}
			},
			func(t uint64) tea.Msg { return subagentsClosedMsg{token: t} },
		)

	case subagentsClosedMsg:
		if msg.token == m.subagentsFeed.token {
			m.subagentsFeed.ch = nil
		}
		return m, nil

	case planSubagentsMsg:
		if msg.token != m.planSubagentsFeed.token {
			return m, nil
		}
		m.store.ApplyPlanSubagents(msg.threadID, msg.update, m.now)
		m.rail.SyncPreserveScroll(m.store)
		return m, nextFromChan(m.ctx, msg.token, m.planSubagentsFeed.ch,
			func(t uint64, u sdk.SubagentUpdate) tea.Msg {
				return planSubagentsMsg{token: t, threadID: msg.threadID, update: u}
			},
			func(t uint64) tea.Msg { return planSubagentsClosedMsg{token: t} },
		)

	case planSubagentsClosedMsg:
		if msg.token == m.planSubagentsFeed.token {
			m.planSubagentsFeed.ch = nil
		}
		return m, nil

	case catalogLoadedMsg:
		m.overlay.SetCatalog(msg.catalog, msg.err)
		return m, nil

	case settingsLoadedMsg:
		m.overlay.SetSettings(msg.settings, msg.err)
		if msg.err == nil && !m.detailsOverridden {
			m.threadView.SetShowReasoning(msg.settings.Reasoning == sdk.ReasoningExpanded)
		}
		return m, nil

	case configAppliedMsg:
		if msg.err != nil {
			m.store.Notice = "Settings: " + text.OneLine(msg.err.Error())
			m.store.NoticeRole = theme.RoleError
		} else {
			if msg.settings != nil {
				m.overlay.SetSettings(*msg.settings, nil)
				m.threadView.SetShowReasoning(msg.settings.Reasoning == sdk.ReasoningExpanded)
			}
			m.store.Notice = msg.notice
			m.store.NoticeRole = theme.RoleQuiet
			if m.overlay.Kind() == OverlayModelPicker || m.overlay.Kind() == OverlayThinkingPicker {
				m.overlay.Close()
			}
		}
		return m, nil

	case diffSummaryLoadedMsg:
		m.overlay.SetDiffSummary(msg.summary, msg.err)
		return m, nil

	case diffPatchLoadedMsg:
		m.overlay.SetDiffPatch(msg.fileIndex, msg.patch, msg.err, &m.palette)
		return m, nil

	case CloseOverlayMsg:
		m.overlay.Close()
		return m, m.syncWorkspaceTrust()

	case RunPaletteActionMsg:
		if msg.ActionID == "load-catalog" {
			return m, m.loadCatalogCmd()
		}
		return m, m.executeAction(msg.ActionID)

	case ApplyModelMsg:
		return m, m.applyModelCmd(msg)

	case ApplyThinkingMsg:
		return m, m.applyThinkingCmd(msg)

	case ApplyReasoningMsg:
		return m, m.applyReasoningCmd(msg.Mode)

	case OpenDiffFileMsg:
		return m, m.loadDiffPatchCmd(msg.Revision, msg.FileIndex)

	case RefreshDiffMsg:
		return m, m.loadDiffSummaryCmd(msg.Baseline)

	case PreviewThemeMsg:
		m.activeTheme = msg.Theme.theme
		m.fills = msg.Theme.fills
		m.palette.Refresh(m.activeTheme, m.fills)
		m.threadView.SyncTheme(&m.palette)
		return m, nil

	case ApplyThemeMsg:
		m.activeTheme = msg.Theme.theme
		m.fills = msg.Theme.fills
		m.palette.Refresh(m.activeTheme, m.fills)
		m.threadView.SyncTheme(&m.palette)
		m.store.Notice = "Theme: " + m.activeTheme.Name + " (" + string(m.fills) + " fills)"
		m.store.NoticeRole = theme.RoleQuiet
		if !m.opts.NoSaveTheme {
			if err := theme.SaveSelection(m.activeTheme.Name, m.fills); err != nil {
				m.store.Notice = "Theme applied (save failed: " + text.OneLine(err.Error()) + ")"
				m.store.NoticeRole = theme.RoleWarning
			}
		}
		return m, nil

	// Child-to-root intents.
	case FocusRailMsg:
		return m, m.setFocus(FocusRail)

	case FocusComposerMsg:
		return m, m.setFocus(FocusComposer)

	case SwitchThreadMsg:
		return m, tea.Batch(m.switchThread(msg.ThreadID), m.setFocus(FocusComposer))

	case ExpandWorkspaceMsg:
		if msg.Expanded {
			m.store.ExpandedWorkspaceID = msg.WorkspaceID
			m.store.ExpandedWorkspaceCollapsed = false
		} else if m.store.ExpandedWorkspaceID == msg.WorkspaceID {
			m.store.ExpandedWorkspaceID = ""
			m.store.ExpandedWorkspaceCollapsed = true
		}
		m.rail.Sync(m.store)
		return m, m.syncDirectoryWatch()

	case ToggleShowAllThreadsMsg:
		m.store.ShowAllThreadsWorkspace[msg.WorkspaceID] = !m.store.ShowAllThreadsWorkspace[msg.WorkspaceID]
		m.rail.Sync(m.store)
		return m, nil

	case ToggleOpenRowMsg:
		m.store.OpenRowExpanded = !m.store.OpenRowExpanded
		m.rail.Sync(m.store)
		return m, nil

	case ToggleShowAllOpenMsg:
		m.store.ShowAllOpen = !m.store.ShowAllOpen
		m.rail.Sync(m.store)
		return m, nil

	case DismissOpenThreadMsg:
		return m, m.dismissOpenThread(msg.ThreadID)

	case ToggleWorkspacesSectionMsg:
		m.store.WorkspacesSectionCollapsed = !m.store.WorkspacesSectionCollapsed
		m.rail.Sync(m.store)
		return m, nil

	case TogglePlansSectionMsg:
		m.store.PlansSectionExpanded = !m.store.PlansSectionExpanded
		m.rail.Sync(m.store)
		return m, nil

	case ToggleAgentsSectionMsg:
		m.store.AgentsSectionExpanded = !m.store.AgentsSectionExpanded
		m.rail.Sync(m.store)
		return m, nil

	case OpenPlanMsg:
		cwd := m.store.FocusedWorkspaceCWD()
		if cwd == "" {
			cwd = m.opts.CWD
		}
		m.store.ActivePlanID = msg.PlanID
		m.store.ActivePlan = nil
		m.store.ActivePlanErr = nil
		m.store.ActivePlanHistory = nil
		m.mainMode = MainPlan
		m.planView.Open(msg.PlanID, msg.FromRailKey, nil)
		m.rail.SetActiveOverlay(msg.PlanID, "")
		return m, tea.Batch(
			m.setFocus(FocusComposer),
			m.startPlanDetailWatch(cwd, msg.PlanID),
			m.loadPlanHistoryCmd(cwd, msg.PlanID, ""),
		)

	case ClosePlanViewMsg:
		fromKey := ""
		if m.mainMode == MainPlan {
			fromKey = m.planView.FromRailKey()
		} else if m.mainMode == MainPlansList {
			fromKey = m.plansList.FromRailKey()
		}
		m.closeSubViews()
		m.rail.Sync(m.store)
		if fromKey != "" {
			m.rail.FocusByKey(fromKey)
			return m, m.setFocus(FocusRail)
		}
		return m, m.setFocus(FocusComposer)

	case OpenPlansListMsg:
		m.closeSubViews()
		m.mainMode = MainPlansList
		m.plansList.Open(msg.FromRailKey)
		return m, m.setFocus(FocusComposer)

	case OpenAgentLogMsg:
		m.closeSubViews()
		m.mainMode = MainAgentLog
		m.agentLog.Open(msg.WorkerID, msg.FromRailKey)
		m.rail.SetActiveOverlay("", msg.WorkerID)
		return m, m.setFocus(FocusComposer)

	case CloseAgentLogMsg:
		fromKey := m.agentLog.FromRailKey()
		m.closeSubViews()
		m.rail.Sync(m.store)
		if fromKey != "" {
			m.rail.FocusByKey(fromKey)
			return m, m.setFocus(FocusRail)
		}
		return m, m.setFocus(FocusComposer)

	case PlanRefreshMsg:
		cwd := m.store.FocusedWorkspaceCWD()
		if cwd == "" {
			cwd = m.opts.CWD
		}
		return m, tea.Batch(
			m.startPlanDetailWatch(cwd, msg.PlanID),
			m.loadPlanHistoryCmd(cwd, msg.PlanID, ""),
		)

	case PlanHistoryRequestMsg:
		cwd := m.store.FocusedWorkspaceCWD()
		if cwd == "" {
			cwd = m.opts.CWD
		}
		return m, m.loadPlanHistoryCmd(cwd, msg.PlanID, msg.Before)

	case PlanRunMsg:
		return m, m.runPlanCmd(msg)

	case PlanToggleCloseMsg:
		return m, m.togglePlanCloseCmd(msg.PlanID, msg.Closed)

	case CreateThreadMsg:
		m.store.Notice = "Creating thread…"
		m.store.NoticeRole = theme.RoleQuiet
		return m, m.createThreadCmd(msg.WorkspaceID, msg.CWD, "")

	case SubmitPromptMsg:
		m.store.Notice = ""
		if !m.store.ActiveThreadID.Valid() {
			ws := m.rail.SelectedWorkspace(m.store)
			wsID, cwd := "", m.opts.CWD
			if ws != nil {
				wsID, cwd = ws.ID, ws.CWD
			}
			return m, m.createThreadCmd(wsID, cwd, msg.Text)
		}
		return m, m.submitCmd(m.store.ActiveThreadID, msg.Text, msg.FollowUp, msg.Images)

	case SlashCommandMsg:
		switch msg.Command {
		case "/", "/commands", "/hotkeys":
			return m, m.executeAction("palette")
		case "/help":
			return m, m.executeAction("help")
		case "/threads":
			return m, m.executeAction("threads")
		case "/archive":
			return m, m.executeAction("archive")
		case "/plan", "/plans":
			return m, m.executeAction("plans")
		case "/diff":
			return m, m.executeAction("diff")
		case "/model", "/models":
			return m, m.executeAction("model")
		case "/thinking":
			return m, m.executeAction("thinking")
		case "/config", "/settings":
			return m, m.executeAction("config")
		case "/theme", "/themes":
			return m, m.executeAction("theme")
		case "/agents", "/subagents":
			return m, m.executeAction("agents")
		case "/usage":
			return m, m.executeAction("usage")
		case "/trust":
			return m, m.executeAction("trust")
		case "/details", "/reasoning":
			return m, m.executeAction("details")
		case "/copy":
			return m, m.executeAction("copy")
		case "/copy-code":
			return m, m.executeAction("copy-code")
		case "/new":
			return m, m.executeAction("new")
		case "/q", "/quit", "/exit":
			return m, tea.Quit
		default:
			label := text.Truncate(text.OneLine(msg.Raw), 32)
			m.store.Notice = "Unknown command " + label + " — type / for available commands"
			m.store.NoticeRole = theme.RoleQuiet
			return m, nil
		}

	case AbortThreadMsg:
		if m.store.ActiveThreadID.Valid() {
			return m, m.abortCmd(m.store.ActiveThreadID)
		}
		return m, nil

	case ToggleHelpMsg:
		m.showHelp = !m.showHelp
		if m.showHelp {
			m.store.Notice = ""
		}
		return m, nil

	// Mouse routing: rail column scrolls & clicks independently of focus zone.
	case tea.MouseWheelMsg:
		m.selection = paneSelection{}
		if m.overlay.Kind() == OverlayThreadArchive || m.overlay.Kind() == OverlayWorkspaceTrust {
			return m, nil
		}
		mouse := msg.Mouse()
		railW := m.visibleRailWidth()
		if railW > 0 && mouse.X < railW {
			if mouse.Button == tea.MouseWheelUp || mouse.Button == tea.MouseWheelDown {
				delta := 3
				if mouse.Button == tea.MouseWheelUp {
					delta = -3
				}
				m.rail.ScrollByAt(delta, mouse.Y)
			}
			return m, nil
		}
		if m.overlay.Active() {
			var cmd tea.Cmd
			m.overlay, cmd = m.overlay.Update(msg, m.store, &m.palette)
			return m, cmd
		}
		switch m.mainMode {
		case MainAgentLog:
			var cmd tea.Cmd
			m.agentLog, cmd = m.agentLog.Update(msg)
			return m, cmd
		case MainPlan:
			var cmd tea.Cmd
			m.planView, cmd = m.planView.Update(msg, m.store)
			return m, cmd
		case MainPlansList:
			var cmd tea.Cmd
			m.plansList, cmd = m.plansList.Update(msg, m.store)
			return m, cmd
		}
		var cmd tea.Cmd
		m.threadView, cmd = m.threadView.Update(msg, m.store, m.focus == FocusComposer)
		if hist := m.maybeLoadOlderHistory(); hist != nil {
			return m, tea.Batch(cmd, hist)
		}
		return m, cmd

	case tea.MouseMotionMsg:
		if !m.selection.dragging {
			return m, nil
		}
		mouse := msg.Mouse()
		m.selection.to = m.selection.clamp(mouse.X-m.mainPaneOriginX(), mouse.Y)
		return m, nil

	case tea.MouseReleaseMsg:
		if !m.selection.dragging {
			return m, nil
		}
		mouse := msg.Mouse()
		if mouse.Button != tea.MouseLeft {
			m.selection.dragging = false
			return m, nil
		}
		m.selection.dragging = false
		m.selection.to = m.selection.clamp(mouse.X-m.mainPaneOriginX(), mouse.Y)
		if m.selection.from != m.selection.to {
			m.selection.selected = true
			if picked := m.pickedSelection(); strings.TrimSpace(picked) != "" {
				return m, m.copyToClipboard(picked, "", "Copied selection")
			}
		}
		return m, nil

	case tea.MouseClickMsg:
		m.selection = paneSelection{}
		mouse := msg.Mouse()
		if mouse.Button != tea.MouseLeft || m.overlay.Kind() == OverlayThreadArchive || m.overlay.Kind() == OverlayWorkspaceTrust {
			return m, nil
		}
		if m.showHelp {
			m.showHelp = false
			return m, nil
		}
		railW := m.visibleRailWidth()
		if railW > 0 && mouse.X < railW {
			intent := m.rail.handleClickIntent(mouse.X, mouse.Y, railW, m.store)
			return m.dispatchRailIntent(intent)
		}
		if m.focus == FocusRail {
			return m, m.setFocus(FocusComposer)
		}
		localX := mouse.X - m.mainPaneOriginX()
		if localX < 0 {
			return m, nil
		}
		startDrag := func() {
			if rect, ok := m.selectableRectAt(localX, mouse.Y); ok {
				c := selCell{x: localX, y: mouse.Y}
				m.selection = paneSelection{
					from: c, to: c, dragging: true,
					rect:     rect,
					frameRev: m.threadView.FrameRev(),
				}
			}
		}
		if m.overlay.Active() {
			var cmd tea.Cmd
			m.overlay, cmd = m.overlay.HandleClick(mouse.Y, m.store, &m.palette)
			if cmd == nil {
				startDrag()
			}
			return m, cmd
		}
		if m.mainMode == MainPlansList {
			var cmd tea.Cmd
			m.plansList, cmd = m.plansList.HandleClick(mouse.Y, m.store)
			return m, cmd
		}
		if m.mainMode == MainPlan {
			prevCursor := m.planView.stepCursor
			var cmd tea.Cmd
			m.planView, cmd = m.planView.HandleClick(localX, mouse.Y, m.store)
			if cmd == nil && m.planView.stepCursor == prevCursor {
				startDrag()
			}
			return m, cmd
		}
		if m.mainMode == MainThread {
			if cmd := m.threadView.HandleClick(localX, mouse.Y, m.store); cmd != nil {
				return m, cmd
			}
			startDrag()
			return m, nil
		}
		startDrag()
		return m, nil

	// Global keyboard handling before delegating to focused child.
	case tea.KeyPressMsg:
		m.selection = paneSelection{}
		if key.Matches(msg, m.cKeys.Quit) {
			// Match v1: close overlays/help or clear non-empty draft before quitting.
			if m.showHelp {
				m.showHelp = false
				return m, m.syncWorkspaceTrust()
			}
			if m.overlay.Active() {
				m.overlay.Close()
				return m, m.syncWorkspaceTrust()
			}
			if m.mainMode == MainThread && !m.threadView.ComposerEmpty() {
				m.threadView.ClearComposer()
				m.store.Notice = "Draft cleared · ctrl+c again to quit"
				m.store.NoticeRole = theme.RoleQuiet
				return m, m.setFocus(FocusComposer)
			}
			return m, tea.Quit
		}
		if msg.String() == "ctrl+d" && m.focus == FocusComposer && m.threadView.ComposerEmpty() && m.overlay.Kind() != OverlayThreadArchive && m.overlay.Kind() != OverlayWorkspaceTrust {
			return m, tea.Quit
		}
		if m.showHelp {
			if msg.String() == "esc" || msg.String() == "?" {
				m.showHelp = false
				return m, m.syncWorkspaceTrust()
			}
			return m, nil
		}
		if m.overlay.Active() {
			if m.overlay.Kind() == OverlayWorkspaceTrust {
				return m, m.handleWorkspaceTrustKey(msg)
			}
			if m.overlay.Kind() == OverlayThreadArchive && msg.String() == "enter" {
				return m, m.confirmThreadArchive()
			}
			var cmd tea.Cmd
			m.overlay, cmd = m.overlay.Update(msg, m.store, &m.palette)
			return m, cmd
		}
		// Ctrl+X leader chords (preserving existing Hush leader paths).
		if m.leaderPending != "" {
			seq := m.leaderPending
			m.leaderPending = ""
			k := strings.ToLower(msg.String())
			if k == "esc" {
				m.store.Notice = ""
				return m, nil
			}
			if seq == "ctrl+x" {
				switch k {
				case "i":
					m.leaderPending = "ctrl+x i"
					m.store.Notice = "ctrl+x i … (n plans, d diff, o config, h theme, t trust)"
					m.store.NoticeRole = theme.RoleQuiet
					return m, nil
				case "s", "shift+s":
					return m, m.executeAction("threads")
				case "v":
					return m, m.executeAction("archive")
				case "n":
					return m, m.executeAction("new")
				case "m":
					return m, m.executeAction("model")
				case "t":
					return m, m.executeAction("thinking")
				case "p":
					return m, m.executeAction("palette")
				case "o":
					return m, m.executeAction("details")
				case "y":
					return m, m.executeAction("copy")
				case "c":
					return m, m.executeAction("copy-code")
				case "d":
					return m, tea.Quit
				}
			} else if seq == "ctrl+x i" {
				switch k {
				case "n":
					return m, m.executeAction("plans")
				case "d":
					return m, m.executeAction("diff")
				case "o":
					return m, m.executeAction("config")
				case "h":
					return m, m.executeAction("theme")
				case "g":
					return m, m.executeAction("agents")
				case "u":
					return m, m.executeAction("usage")
				case "t":
					return m, m.executeAction("trust")
				}
			}
			m.store.Notice = ""
			return m, nil
		}
		if msg.String() == "ctrl+x" {
			m.leaderPending = "ctrl+x"
			m.store.Notice = "ctrl+x … (s threads, m model, t thinking, p palette, i …)"
			m.store.NoticeRole = theme.RoleQuiet
			return m, nil
		}
		if key.Matches(msg, m.cKeys.OpenThreads) {
			return m, m.executeAction("threads")
		}
		if key.Matches(msg, m.cKeys.OpenModel) {
			return m, m.executeAction("model")
		}
		if key.Matches(msg, m.cKeys.OpenThinking) {
			return m, m.executeAction("thinking")
		}
		if key.Matches(msg, m.cKeys.ToggleDetails) {
			return m, m.executeAction("details")
		}
		if key.Matches(msg, m.cKeys.OpenPlans) {
			if m.mainMode == MainPlansList {
				return m, func() tea.Msg { return ClosePlanViewMsg{} }
			}
			return m, m.executeAction("plans")
		}
		if key.Matches(msg, m.cKeys.NewThread) {
			ws := m.rail.SelectedWorkspace(m.store)
			wsID, cwd := "", m.opts.CWD
			if ws != nil {
				wsID, cwd = ws.ID, ws.CWD
			}
			m.store.Notice = "Creating thread…"
			m.store.NoticeRole = theme.RoleQuiet
			return m, m.createThreadCmd(wsID, cwd, "")
		}
		if key.Matches(msg, m.cKeys.NextOpen) {
			return m, m.jumpOpenThread(1)
		}
		if key.Matches(msg, m.cKeys.PrevOpen) {
			return m, m.jumpOpenThread(-1)
		}
		if key.Matches(msg, m.cKeys.JumpOpen) {
			if idx := openJumpIndex(msg); idx >= 0 {
				return m, m.jumpOpenIndex(idx)
			}
			return m, nil
		}
		if key.Matches(msg, m.cKeys.DismissOpen) {
			return m, m.dismissOpenThread(m.store.ActiveThreadID)
		}
		if m.focus == FocusComposer {
			switch {
			case key.Matches(msg, m.cKeys.PrevThread):
				if id := m.store.AdjacentThread(-1); id.Valid() && id != m.store.ActiveThreadID {
					return m, m.switchThread(id)
				}
				return m, nil
			case key.Matches(msg, m.cKeys.NextThread):
				if id := m.store.AdjacentThread(1); id.Valid() && id != m.store.ActiveThreadID {
					return m, m.switchThread(id)
				}
				return m, nil
			case key.Matches(msg, m.cKeys.PrevWorkspace):
				return m, m.jumpAdjacentWorkspace(-1)
			case key.Matches(msg, m.cKeys.NextWorkspace):
				return m, m.jumpAdjacentWorkspace(1)
			}
		}
	}

	// Delegate to focused child model.
	if m.focus == FocusRail {
		var intent tea.Msg
		m.rail, intent = m.rail.updateIntent(msg, m.store)
		return m.dispatchRailIntent(intent)
	}
	switch m.mainMode {
	case MainPlan:
		var cmd tea.Cmd
		m.planView, cmd = m.planView.Update(msg, m.store)
		return m, cmd
	case MainPlansList:
		var cmd tea.Cmd
		m.plansList, cmd = m.plansList.Update(msg, m.store)
		return m, cmd
	case MainAgentLog:
		var cmd tea.Cmd
		m.agentLog, cmd = m.agentLog.Update(msg)
		return m, cmd
	}
	if k, ok := msg.(tea.KeyPressMsg); ok && m.threadView.ComposerEmpty() {
		if _, open := m.threadView.slashSuggestions(); !open {
			if key.Matches(k, m.cKeys.FocusRail) {
				m.threadView.stopArmedAt = time.Time{}
				return m, m.setFocus(FocusRail)
			}
			if key.Matches(k, m.cKeys.Help) {
				m.threadView.stopArmedAt = time.Time{}
				m.showHelp = !m.showHelp
				if m.showHelp {
					m.store.Notice = ""
				}
				return m, nil
			}
		}
	}
	var cmd tea.Cmd
	m.threadView, cmd = m.threadView.Update(msg, m.store, true)
	var extra []tea.Cmd
	if cmd != nil {
		extra = append(extra, cmd)
	}
	if hist := m.maybeLoadOlderHistory(); hist != nil {
		extra = append(extra, hist)
	}
	if tCmd := m.ensureFastTick(); tCmd != nil {
		extra = append(extra, tCmd)
	}
	if len(extra) == 0 {
		return m, nil
	}
	if len(extra) == 1 {
		return m, extra[0]
	}
	return m, tea.Batch(extra...)
}

// dispatchRailIntent applies purely local rail state transitions synchronously
// within the same Update call so expand/collapse, section toggles, focus moves,
// and thread switches paint on the very first frame without a goroutine hop.
func (m *Model) dispatchRailIntent(intent tea.Msg) (tea.Model, tea.Cmd) {
	if intent == nil {
		return m, nil
	}
	switch intent.(type) {
	case FocusComposerMsg,
		ToggleHelpMsg,
		ExpandWorkspaceMsg,
		ToggleShowAllThreadsMsg,
		ToggleOpenRowMsg,
		ToggleShowAllOpenMsg,
		DismissOpenThreadMsg,
		ToggleWorkspacesSectionMsg,
		TogglePlansSectionMsg,
		ToggleAgentsSectionMsg,
		SwitchThreadMsg,
		OpenPlansListMsg,
		OpenAgentLogMsg,
		RunPaletteActionMsg:
		return m.Update(intent)
	default:
		// Backend-driven intents (CreateThreadMsg, OpenPlanMsg) remain Commands.
		return m, func() tea.Msg { return intent }
	}
}

func (m *Model) View() tea.View {
	var content string
	switch {
	case m.width < MinCols || m.height < MinRows:
		content = m.renderTooSmall()
	case m.layout == LayoutWide:
		content = m.renderWide()
	default:
		content = m.renderCompact()
	}
	v := tea.NewView(content)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	if m.width >= MinCols && m.height >= MinRows && m.focus == FocusComposer && m.mainMode == MainThread &&
		!m.overlay.Active() && !m.showHelp {
		offsetX := 0
		if m.layout == LayoutWide {
			offsetX = RailWidth + 1
		}
		v.Cursor = m.threadView.ComposerCursor(m.store, offsetX)
	}
	return v
}

func (m *Model) renderTooSmall() string {
	msg := text.Truncate("Terminal too small for Hush", max(1, m.width))
	return m.palette.Ink(theme.RoleQuiet, msg)
}

func (m *Model) renderMainPane(width, height int, layout LayoutMode, focus FocusZone) []string {
	var lines []string
	switch {
	case m.overlay.Kind() == OverlayThreadArchive:
		lines = m.renderThreadArchive(width, height, layout)
	case m.overlay.Kind() == OverlayWorkspaceTrust:
		lines = m.renderWorkspaceTrust(width, height, layout)
	case m.overlay.Active():
		lines = m.overlay.ViewLines(m.store, &m.palette, width, height)
	case m.mainMode == MainPlan:
		lines = m.planView.ViewLines(m.store, &m.palette, width, height, m.now)
	case m.mainMode == MainPlansList:
		lines = m.plansList.ViewLines(m.store, &m.palette, width, height)
	case m.mainMode == MainAgentLog:
		lines = m.agentLog.ViewLines(m.store, &m.palette, width, height, m.now)
	default:
		lines = m.threadView.ViewLines(m.store, &m.palette, focus, m.now, layout)
	}
	m.lastMainLines = lines
	return lines
}

func (m *Model) renderWide() string {
	railLines := m.rail.ViewLines(m.store, &m.palette, RailWidth, m.height, m.focus == FocusRail, false, m.now)
	mainLines := m.renderMainPane(m.mainWidth(), m.height, LayoutWide, m.focus)
	if m.selection.selected && m.mainMode == MainThread && !m.overlay.Active() && m.threadView.FrameRev() != m.selection.frameRev {
		m.selection = paneSelection{}
	}
	if m.selection.active() {
		mainLines = m.paintSelection(mainLines, m.mainWidth())
	}
	if m.showHelp {
		mainLines = overlayBottom(mainLines, m.threadView.RenderFullHelp(&m.palette, m.focus, m.mainWidth()))
	}

	st := m.palette.V2()
	div := st.MutedLeftGlyph
	if m.focus == FocusRail {
		div = st.FocusLeftGlyph
	}
	railBlank := text.Spaces(RailWidth)
	mainBlank := text.Spaces(m.mainWidth())
	est := m.height * (len(div) + 1)
	for y := range m.height {
		if y < len(railLines) {
			est += len(railLines[y])
		} else {
			est += len(railBlank)
		}
		if y < len(mainLines) {
			est += len(mainLines[y])
		} else {
			est += len(mainBlank)
		}
	}
	var b strings.Builder
	b.Grow(est)
	for y := range m.height {
		if y > 0 {
			b.WriteByte('\n')
		}
		if y < len(railLines) {
			b.WriteString(railLines[y])
		} else {
			b.WriteString(railBlank)
		}
		b.WriteString(div)
		if y < len(mainLines) {
			b.WriteString(mainLines[y])
		} else {
			b.WriteString(mainBlank)
		}
	}
	return b.String()
}

func (m *Model) renderCompact() string {
	// Fast path when main thread pane owns the full compact screen cleanly.
	if m.focus != FocusRail && !m.showHelp && m.mainMode == MainThread && !m.overlay.Active() && !m.selection.active() {
		m.lastMainLines = m.threadView.ViewLines(m.store, &m.palette, m.focus, m.now, m.layout)
		return m.threadView.joinedRenderedLines()
	}
	// Render underlying main pane at full terminal width so the Tab drawer
	// truly overlays the left side while the remaining transcript is dimmed.
	mainLines := m.renderMainPane(m.width, m.height, m.layout, m.focus)
	if m.selection.selected && m.mainMode == MainThread && !m.overlay.Active() && m.threadView.FrameRev() != m.selection.frameRev {
		m.selection = paneSelection{}
	}
	if m.selection.active() && m.focus != FocusRail {
		mainLines = m.paintSelection(mainLines, m.width)
	}
	rows := mainLines
	if m.focus == FocusRail {
		drawerW := min(RailWidth, m.width)
		if m.layout == LayoutTiny {
			drawerW = m.width
		}
		footerH := min(2, max(0, m.height-1))
		railH := max(1, m.height-footerH)
		railLines := m.rail.ViewLines(m.store, &m.palette, drawerW, railH, true, true, m.now)
		div := m.palette.Ink(theme.RoleQuiet, "│")
		rows = make([]string, m.height)
		if drawerW >= m.width {
			for y := range railH {
				rows[y] = railLines[y]
			}
		} else {
			dimKey := compactDimCacheKey{
				mainRev:  m.threadView.FrameRev(),
				mainMode: m.mainMode,
				overlay:  m.overlay.Kind(),
				width:    m.width,
				height:   m.height,
				drawerW:  drawerW,
				railH:    railH,
				themeRev: m.palette.Revision,
			}
			canCache := m.mainMode == MainThread && !m.overlay.Active()
			if !canCache || !m.dimCacheOK || m.dimCacheKey != dimKey || len(m.dimCacheRows) != railH {
				rem := m.width - drawerW - 1
				dimRows := make([]string, railH)
				for y := range railH {
					bgSlice := ""
					if y < len(mainLines) {
						bgSlice = text.SliceCells(mainLines[y], drawerW+1, m.width)
					}
					dimRows[y] = m.palette.Ink(theme.RoleQuiet, text.Fit(bgSlice, rem))
				}
				m.dimCacheRows = dimRows
				m.dimCacheKey = dimKey
				m.dimCacheOK = canCache
			}
			for y := range railH {
				rows[y] = railLines[y] + div + m.dimCacheRows[y]
			}
		}
		if footerH == 2 {
			rows[m.height-2] = m.threadView.RenderFooterRule(&m.palette, m.width)
			rows[m.height-1] = m.threadView.RenderFooter(&m.palette, FocusRail, m.width)
		} else if footerH == 1 {
			rows[m.height-1] = m.threadView.RenderFooter(&m.palette, FocusRail, m.width)
		}
	}
	if m.showHelp {
		rows = overlayBottom(rows, m.threadView.RenderFullHelp(&m.palette, m.focus, m.width))
	}
	return strings.Join(rows, "\n")
}

func overlayBottom(base, panel []string) []string {
	if len(panel) == 0 || len(base) == 0 {
		return base
	}
	out := slices.Clone(base)
	if len(panel) > len(out) {
		panel = panel[len(panel)-len(out):]
	}
	start := len(out) - len(panel)
	copy(out[start:], panel)
	return out
}
