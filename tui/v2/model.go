package v2

import (
	"context"
	"errors"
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
	"github.com/javiermolinar/hush/tui/internal/admission"
	"github.com/javiermolinar/hush/tui/internal/imgrender"
	"github.com/javiermolinar/hush/tui/internal/markdown"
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

// FillMode controls background surface fills; auto follows the terminal preference.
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
	WorkspaceLocal            bool
	ThemeName                 string
	Fills                     FillMode
	RailKey                   string // key to move focus from empty composer to rail (default "tab")
	SortWorkspacesByAttention bool   // sort workspaces by attention state instead of fixed order
	PlusSelectedOnly          bool   // show "+" new-thread affordance only on the selected rail row
	AutoOpenRunningSections   bool   // auto-open Plans/Agents rail sections when one starts running
	StripPlanAlways           bool   // show an open plan on narrow strip line 2 even when none is running
	NotifyOnAttention         bool   // emit OSC 9 / bell when an `open` thread transitions to ⏎ or ✓ while unfocused (off by default)
	DisableSpinner            bool   // disable ~2 fps rotating running glyphs (◐ ◓ ◑ ◒) in rail & status bar
	StatusInComposerBorder    bool   // optional (off by default): draw status line inside the composer box's top border
	ImageMode                 string // "auto" (default), "kitty", "blocks", or "none"
	ReducedMotion             bool   // disable the brand wave animation and running spinners
	NoSaveTheme               bool   // skip writing ~/.hush/state/ui.json (used in tests)
	DetailedTools             *bool  // optional override for detailed tool output mode (default from ui.json)
	WorkspaceTrust            *WorkspaceTrustOptions
	ProviderLogin             *ProviderLoginOptions
	ClientEnvironment         sdk.ClientEnvironment
	PaneCommands              bool
	PaneCommandsAvailable     func() bool
	ThreadTabs                *ThreadTabs
	RunInPane                 func(context.Context, sdk.ID, string, string) error
	CopyText                  func(string) error
	OpenURL                   func(context.Context, string) error
	OpenFile                  func(context.Context, string, int) error
	UpdateNotice              string // optional local one-line update hint shown in the startup intro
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
	focused  bool // terminal focus reported by Bubble Tea (tea.FocusMsg / tea.BlurMsg)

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

	archivePending        sdk.ID
	renamePending         sdk.ID
	runningPane           bool
	helloProbe            helloProbeState
	workspaceTrust        workspaceTrustProbe
	fileScope             fileScopeLease
	fileScopePushDisabled bool
	fileReqCancel         context.CancelFunc
	fileReqGen            uint64
	fileReqTarget         sdk.WorkspaceFileTarget
	catalogSearchToken    uint64
	catalogSearchCancel   context.CancelFunc
	catalogSearchFailed   bool
	showHelp              bool
	leaderPending         string // "", "ctrl+x", or "ctrl+x i"
	detailsOverridden     bool   // true after explicit Ctrl+O so /config load does not reset it
	detailedSaveSeq       uint64 // monotonic save token to ignore stale async save failures
	useKittyImages        bool
	nextKittyID           int
	kittyResizeGen        uint64
	tickGen               uint64
	tickFast              bool
	reducedMotion         bool
	waveGen               uint64
	waveFrame             uint64
	waveRunning           bool
	now                   time.Time

	// Progressive directory pagination accumulator for current dirSeq.
	dirRetryCount  int
	dirRetryCancel context.CancelFunc
	dirAccRows     []sdk.ThreadDirectoryRow
	dirAccWS       []*sdk.ThreadWorkspace

	// Cached dimmed background rows for the narrow-mode rail drawer.
	dimCacheKey  compactDimCacheKey
	dimCacheRows []string
	dimCacheOK   bool

	// Header and body geometry for rendering and input routing.
	lastTopH   int
	lastBodyH  int
	headerHits []hitRegion

	// Mouse drag text selection inside Band 2 (body-relative coordinates).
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

	// Admission snapshots and receipt evidence are owned by their originating
	// thread, independently of whichever thread is currently selected.
	submissions *admission.Ledger[submissionPayload]
	planRuns    map[string]*pendingPlanRun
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
	reducedMotion := opts.ReducedMotion || os.Getenv("HUSH_NO_ANIM") == "1" || os.Getenv("TERM") == "dumb"
	rail.SetReducedMotion(reducedMotion)
	opts.DisableSpinner = opts.DisableSpinner || reducedMotion
	rail.disableSpinner = opts.DisableSpinner

	useKitty := false
	switch strings.ToLower(strings.TrimSpace(opts.ImageMode)) {
	case "kitty":
		useKitty = true
	case "blocks", "none":
		useKitty = false
	default:
		useKitty = imgrender.SupportsKitty()
	}

	opts.ProviderLogin = cloneProviderLogin(opts.ProviderLogin)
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
		focused:        true,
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
		reducedMotion:  reducedMotion,
		now:            time.Now(),
		submissions:    admission.New[submissionPayload](),
		planRuns:       make(map[string]*pendingPlanRun),
	}
	if strings.EqualFold(strings.TrimSpace(opts.ImageMode), "none") {
		m.threadView.SetHideImages(true)
	}
	detailedTools := false
	if opts.DetailedTools != nil {
		detailedTools = *opts.DetailedTools
	} else if !opts.NoSaveTheme {
		detailedTools = theme.ResolveSavedDetailedTools()
	}
	m.threadView.SetDetailedTools(detailedTools)
	m.overlay.detailedTools = detailedTools
	m.threadView.disableSpinner = opts.DisableSpinner
	m.threadView.statusInComposerBorder = opts.StatusInComposerBorder
	m.threadView.updateNotice = strings.TrimSpace(opts.UpdateNotice)
	m.threadView.loginEnabled = m.providerLoginAvailable()
	m.overlay.loginEnabled = m.providerLoginAvailable()
	m.applySize()
	return m
}

func (m *Model) Close() {
	m.stopAllWatches()
	m.stopCatalogSearch()
	m.stopFileScope()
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
			next := m.selection.clamp(p.X-m.mainPaneOriginX(), p.Y-m.lastTopH)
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
		defer theme.DisableColorSchemeReports(os.Stdout)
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
	// Bubble Tea handles SIGWINCH immediately. Poll only as a fallback for
	// PTYs that resize silently, backing off after two stable seconds.
	const fast = 250 * time.Millisecond
	const stableLimit = 8
	tick := time.NewTicker(fast)
	defer tick.Stop()
	stable := 0
	var previous tea.WindowSizeMsg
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
			if current != previous {
				if stable == stableLimit {
					tick.Reset(fast)
				}
				previous, stable = current, 0
			} else if stable < stableLimit {
				stable++
				if stable == stableLimit {
					tick.Reset(time.Second)
				}
			}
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
		m.startHelloProbe(),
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
	if m.opts.ThreadTabs != nil {
		cmds = append(cmds, m.opts.ThreadTabs.wait(m.ctx))
	}
	if wCmd := m.ensureWaveTick(); wCmd != nil {
		cmds = append(cmds, wCmd)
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
	if m.store.HasAdmittedQueue() {
		return true
	}
	// Only the wide header shows uptime. A drawer shows "esc close" instead.
	age := m.now.Sub(m.store.StartedAt)
	return m.layout == LayoutWide && m.store.Connected && !m.store.StartedAt.IsZero() && age > 0 && age < time.Minute
}

func (m *Model) hasRunningSpinner() bool {
	if m.opts.DisableSpinner {
		return false
	}
	if m.store.IsRunning() || m.store.LiveSubagentCount() > 0 {
		return true
	}
	if _, running, _ := m.store.AttentionCounts(); running > 0 {
		return true
	}
	if m.store.WorkspaceHasRunning(m.store.WorkspaceByID(m.store.ExpandedWorkspaceID)) {
		return true
	}
	return m.store.RailPlans().RunningCount > 0
}

func (m *Model) scheduleNextTick() tea.Cmd {
	m.tickGen++
	gen := m.tickGen
	if m.hasRunningSpinner() {
		m.tickFast = true
		return tea.Tick(500*time.Millisecond, func(t time.Time) tea.Msg { return tickMsg{gen: gen, now: t} })
	}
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
	if m.tickGen == 0 || m.tickFast || (!m.needsFastTick() && !m.hasRunningSpinner()) {
		return nil
	}
	return m.scheduleNextTick()
}

func (m *Model) needsWaveTick() bool {
	if m.reducedMotion || m.store == nil || !m.store.HasRunningAgent() {
		return false
	}
	return m.layout == LayoutWide || (m.focus == FocusRail && m.mainMode == MainThread)
}

func (m *Model) ensureWaveTick() tea.Cmd {
	if !m.needsWaveTick() {
		if m.waveRunning {
			m.waveGen++
			m.waveRunning = false
		}
		return nil
	}
	if m.waveRunning {
		return nil
	}
	m.waveGen++
	gen := m.waveGen
	m.waveRunning = true
	return tea.Tick(brandWavePeriod, func(time.Time) tea.Msg { return waveTickMsg{gen: gen} })
}

func dirRefreshEvery() tea.Cmd {
	return tea.Tick(60*time.Second, func(time.Time) tea.Msg { return dirRefreshTickMsg{} })
}

// A cold backend can miss the startup capability probe, and a fresh session
// has no thread feed whose connection would probe again. helloProbeState keeps
// at most one probe in flight: failures retry with capped backoff, successful
// intro/directory/feed responses probe at once, and retries stop once capabilities
// are known.
type helloProbeState struct {
	latest   uint64 // newest probe token; replies to older ones are ignored
	pending  bool   // the newest probe has not replied
	known    bool   // a probe succeeded for the current backend epoch
	epoch    string // backend epoch from the latest probe or thread snapshot
	cancel   context.CancelFunc
	failures int    // consecutive failures, selecting the next delay
	retry    uint64 // scheduled retry token; 0 when none
}

var (
	helloProbeTimeout   = 5 * time.Second
	helloProbeRetryBase = 250 * time.Millisecond
	helloProbeRetryMax  = 4 * time.Second
)

func helloProbeRetryDelay(failures int) time.Duration {
	return min(helloProbeRetryMax, helloProbeRetryBase<<min(failures, 4))
}

func (m *Model) retryHelloProbe() tea.Cmd {
	if m.helloProbe.known || m.helloProbe.pending {
		return nil
	}
	return m.startHelloProbe()
}

// invalidateHelloProbe rejects any in-flight reply immediately. A later
// successful backend response or scheduled retry will start a fresh probe.
func (m *Model) invalidateHelloProbe(epoch string) {
	if m.helloProbe.cancel != nil {
		m.helloProbe.cancel()
		m.helloProbe.cancel = nil
	}
	m.helloProbe.latest = m.allocToken()
	m.helloProbe.pending = false
	m.helloProbe.known = false
	// Errors alone do not identify the next backend. Only a snapshot pins the
	// epoch that subsequent Hello replies must match.
	m.helloProbe.epoch = epoch
}

func (m *Model) startHelloProbe() tea.Cmd {
	b := m.backend
	if b == nil {
		return nil
	}
	if m.helloProbe.cancel != nil {
		m.helloProbe.cancel()
	}
	tok := m.allocToken()
	ctx := m.ctx
	probeCtx, cancel := context.WithCancel(ctx)
	m.helloProbe.latest = tok
	m.helloProbe.pending = true
	m.helloProbe.cancel = cancel
	m.helloProbe.retry = 0
	timeout := helloProbeTimeout
	return func() tea.Msg {
		callCtx, timeoutCancel := context.WithTimeout(probeCtx, timeout)
		defer timeoutCancel()
		defer cancel()
		h, err := b.Hello(callCtx)
		if ctx.Err() != nil {
			return nil
		}
		return helloMsg{token: tok, hello: h, err: err}
	}
}

func (m *Model) scheduleHelloProbeRetry() tea.Cmd {
	delay := helloProbeRetryDelay(m.helloProbe.failures)
	m.helloProbe.failures++
	retryTok := m.allocToken()
	m.helloProbe.retry = retryTok
	ctx := m.ctx
	return func() tea.Msg {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
			return helloProbeRetryMsg(retryTok)
		}
	}
}

func (m *Model) receiveHello(msg helloMsg) tea.Cmd {
	if msg.token != 0 && msg.token != m.helloProbe.latest {
		return nil
	}
	if msg.err == nil && msg.token != 0 && m.helloProbe.pending &&
		msg.hello.Epoch != "" && m.helloProbe.epoch != "" && msg.hello.Epoch != m.helloProbe.epoch {
		// A current token proves ownership of the reply, not that the shared
		// command session reached the same backend epoch as the thread feed.
		m.helloProbe.pending = false
		m.helloProbe.cancel = nil
		return m.scheduleHelloProbeRetry()
	}
	if msg.err != nil {
		m.store.ApplyHello(msg.hello, msg.err)
		if msg.token != 0 && m.helloProbe.pending {
			m.helloProbe.pending = false
			m.helloProbe.cancel = nil
			if !m.helloProbe.known {
				return m.scheduleHelloProbeRetry()
			}
		}
		return nil
	}
	wasRetrying := m.helloProbe.failures > 0
	m.store.ApplyHello(msg.hello, nil)
	epoch := msg.hello.Epoch
	if epoch == "" {
		epoch = m.helloProbe.epoch
	}
	m.helloProbe = helloProbeState{latest: m.helloProbe.latest, known: true, epoch: epoch}
	var cmds []tea.Cmd
	if cmd := m.syncFileScope(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	if wasRetrying && !m.store.initialDirLoaded {
		cmds = append(cmds, m.loadDirectoryCmd())
	}
	return tea.Batch(cmds...)
}

func (m *Model) receiveHelloProbeRetry(token uint64) tea.Cmd {
	if token == 0 || token != m.helloProbe.retry {
		return nil
	}
	m.helloProbe.retry = 0
	return m.retryHelloProbe()
}

// Poll for about 15 seconds before falling back to the normal refresh.
// This is independent of the page cap; indexing responses have no cursor.
const maxDirectoryRetries = 18

func (m *Model) retryDirectoryCmd() tea.Cmd {
	if m.dirRetryCount >= maxDirectoryRetries {
		return nil
	}
	delay := min(time.Second, 100*time.Millisecond<<m.dirRetryCount)
	m.dirRetryCount++
	seq := m.dirSeq
	ctx, cancel := context.WithCancel(m.ctx)
	m.dirRetryCancel = cancel
	return func() tea.Msg {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
			return dirRetryMsg{seq}
		}
	}
}

func (m *Model) loadDirectoryCmd() tea.Cmd {
	m.dirRetryCount = 0
	return m.startDirectoryListing()
}

func (m *Model) startDirectoryListing() tea.Cmd {
	if m.dirRetryCancel != nil {
		m.dirRetryCancel()
		m.dirRetryCancel = nil
	}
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
			indexing:   page.Indexing,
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

func (m *Model) maybeLoadOlderHistory(scrollingUp bool, scrollDelta int) tea.Cmd {
	if m.backend == nil || !m.store.ActiveThreadID.Valid() || m.store.HistoryComplete || m.store.HistoryLoading || m.store.OldestEntryID == nil {
		return nil
	}
	vp := &m.threadView.vp
	reachingTop := scrollingUp && !vp.AtBottom() && vp.anchor.block == 0 && vp.anchor.row+vp.pendingScroll <= 0
	if vp.hasAbove && !reachingTop {
		return nil
	}
	if !scrollingUp && vp.AtBottom() {
		return nil
	}
	if scrollingUp && scrollDelta < 0 && (vp.AtBottom() || !vp.hasAbove) {
		m.threadView.QueueHistoryScroll(scrollDelta)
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
	prevID := m.store.ActiveThreadID
	if prevID.Valid() && prevID != id {
		m.threadView.SaveDraftFor(prevID)
	}
	m.store.SetActiveThread(id)
	if prevID.Valid() && prevID != id {
		m.threadView.RestoreDraftFor(id)
	}
	m.store.Notice = ""
	m.selection = paneSelection{}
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
	if scopeCmd := m.syncFileScope(); scopeCmd != nil {
		cmds = append(cmds, scopeCmd)
	}
	if pickerCmd := m.syncFilePicker(); pickerCmd != nil {
		cmds = append(cmds, pickerCmd)
	}
	if trustCmd := m.syncWorkspaceTrust(); trustCmd != nil {
		cmds = append(cmds, trustCmd)
	}
	if wCmd := m.ensureWaveTick(); wCmd != nil {
		cmds = append(cmds, wCmd)
	}
	return tea.Batch(cmds...)
}

func (m *Model) closeSubViews() {
	m.mainMode = MainThread
	m.planFeed.stop()
	m.planSubagentsFeed.stop()
	m.store.ActivePlanID = ""
	m.store.ActivePlanWorkspace = ""
	m.store.ActivePlan = nil
	m.store.ActivePlanErr = nil
	m.store.setPlanSubagentOwner("")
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
	var runThread sdk.ID
	if m.backend != nil && plan != nil && len(plan.Runs) > 0 {
		runThread = plan.Runs[0].ThreadID
	}
	if !runThread.Valid() || runThread == m.store.ActiveThreadID {
		m.planSubagentsFeed.stop()
		m.store.setPlanSubagentOwner("")
		return nil
	}
	if m.store.PlanSubagentOwner == runThread && m.planSubagentsFeed.ch != nil {
		return nil
	}
	m.planSubagentsFeed.stop()
	m.store.setPlanSubagentOwner(runThread)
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
		return planHistoryMsg{planID: planID, workspace: cwd, before: before, page: page, err: err}
	}
}

func (m *Model) canonicalPlanWorkspace(planID, workspace string) string {
	if workspace != "" {
		return workspace
	}
	if planID != "" && planID == m.store.ActivePlanID {
		if m.store.ActivePlanWorkspace != "" {
			return m.store.ActivePlanWorkspace
		}
		if m.store.ActivePlan != nil && m.store.ActivePlan.Workspace != "" {
			return m.store.ActivePlan.Workspace
		}
	}
	for _, plan := range m.store.Plans {
		if plan.ID == planID && plan.Workspace != "" {
			return plan.Workspace
		}
	}
	if cwd := m.store.FocusedWorkspaceCWD(); cwd != "" {
		return cwd
	}
	return m.opts.CWD
}

func (m *Model) planWorkspaceID(cwd string) string {
	for _, ws := range m.store.Workspaces {
		if ws != nil && ws.CWD != "" && cwd != "" && samePath(ws.CWD, cwd) {
			return ws.ID
		}
	}
	return ""
}

func (m *Model) runPlanCmd(req PlanRunMsg) tea.Cmd {
	b, ctx := m.backend, m.ctx
	if b == nil {
		return nil
	}
	originID := m.store.ActiveThreadID
	p := m.matchingPlanRun(req, originID)
	if p == nil {
		cwd := m.canonicalPlanWorkspace(req.PlanID, req.Workspace)
		model, thinking := m.draftThreadConfig()
		if model == nil && thinking != "" {
			switch {
			case m.overlay.settings != nil && m.overlay.settings.Model.ModelID != "":
				selected := m.overlay.settings.Model
				model = &selected
			case m.store.Intro != nil && m.store.Intro.Model != nil:
				selected := *m.store.Intro.Model
				model = &selected
			case m.overlay.catalog != nil && m.overlay.catalog.Default.ModelID != "":
				selected := m.overlay.catalog.Default
				model = &selected
			}
		}
		p = &pendingPlanRun{
			selection: planSelection(req), originID: originID, threadID: originID,
			worktree: req.Worktree, fresh: !req.Worktree && !originID.Valid(),
			workspaceID: m.store.FocusedWorkspaceID, cwd: cwd, model: model, thinking: thinking,
		}
		if req.Worktree {
			if !originID.Valid() && thinking != "" && model == nil {
				return func() tea.Msg { return planActionMsg{kind: "run-worktree", err: errDraftModelRequired} }
			}
			p.source = sdk.PlanWorktreeSource{Thread: originID}
			if !originID.Valid() {
				p.source = sdk.PlanWorktreeSource{CWD: cwd}
				if model != nil {
					p.source.Model, p.source.ThinkingLevel = model, thinking
				}
			}
		}
		m.planRuns[p.selection.RequestID] = p
	}
	if p.createUncertain {
		m.store.Notice = "Plan thread creation unconfirmed · inspect threads before retrying"
		m.store.NoticeRole = theme.RoleWarning
		return nil
	}
	if p.sending {
		return nil
	}
	p.sending = true
	snapshot := *p
	return func() tea.Msg {
		msg := planActionMsg{
			requestID: snapshot.selection.RequestID, originID: snapshot.originID,
			fresh: snapshot.fresh, row: snapshot.row, workspaceID: snapshot.workspaceID,
			cwd: snapshot.cwd, model: snapshot.model, thinking: snapshot.thinking,
		}
		if snapshot.worktree {
			msg.kind = "run-worktree"
			res, err := b.RunPlanInWorktree(ctx, snapshot.source, snapshot.selection)
			msg.threadID, msg.err = res.ThreadID, err
			return msg
		}
		msg.kind, msg.threadID = "run", snapshot.threadID
		if !msg.threadID.Valid() {
			row, err := createThreadForPlan(ctx, b, snapshot.cwd, snapshot.model, snapshot.thinking)
			msg.row, msg.threadID, msg.err = row, row.ID, err
			if err != nil {
				return msg
			}
		}
		if !msg.threadID.Valid() {
			msg.err = &sdk.TransportError{Err: sdk.ErrProtocol, Indeterminate: true}
			return msg
		}
		_, msg.err = b.RunPlan(ctx, msg.threadID, snapshot.selection)
		return msg
	}
}

func (m *Model) togglePlanCloseCmd(cwd, planID string, closed bool) tea.Cmd {
	b := m.backend
	ctx := m.ctx
	if cwd == "" {
		cwd = m.canonicalPlanWorkspace(planID, "")
	}
	if b == nil || cwd == "" {
		return nil
	}
	return func() tea.Msg {
		return planActionMsg{kind: "close", err: b.SetPlanClosed(ctx, cwd, planID, closed)}
	}
}

var catalogSearchDelay = 120 * time.Millisecond

func (m *Model) stopCatalogSearch() {
	if m.catalogSearchCancel != nil {
		m.catalogSearchCancel()
		m.catalogSearchCancel = nil
	}
	m.catalogSearchToken = 0
}

func (m *Model) canSearchModelCatalog() bool {
	if m.catalogSearchFailed {
		return false
	}
	if v, ok := m.store.Capabilities["modelCatalog"]; ok {
		return v >= sdk.ModelCatalogSearchVersion
	}
	return true
}

func (m *Model) loadCatalogCmd(query string, delay time.Duration) tea.Cmd {
	m.stopCatalogSearch()
	b := m.backend
	if b == nil {
		return nil
	}
	tok := m.allocToken()
	m.catalogSearchToken = tok
	defaultScope := m.overlay.settingsDefault
	threadID := m.store.ActiveThreadID
	capVer := m.store.Capabilities["modelCatalog"]
	if defaultScope && (!threadID.Valid() || capVer == sdk.ModelCatalogDraftVersion) {
		threadID = ""
	}
	if !threadID.Valid() {
		threadID = ""
		if capVer != 0 && capVer != sdk.ModelCatalogDraftVersion {
			return func() tea.Msg {
				return catalogLoadedMsg{token: tok, err: errNoActiveThread}
			}
		}
	}
	useSearch := m.canSearchModelCatalog()
	if threadID == "" && !useSearch {
		return func() tea.Msg {
			return catalogLoadedMsg{token: tok, err: errNoActiveThread}
		}
	}
	ctx, cancel := context.WithCancel(m.ctx)
	m.catalogSearchCancel = cancel
	cleanQuery := strings.TrimSpace(sanitizeCatalogQuery(query))
	return func() tea.Msg {
		if delay > 0 {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return nil
			case <-timer.C:
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		callCtx, callCancel := context.WithTimeout(ctx, 5*time.Second)
		defer callCancel()
		if useSearch {
			cat, err := b.SearchModelCatalog(callCtx, threadID, cleanQuery)
			if ctx.Err() != nil {
				return nil
			}
			if err == nil || !sdk.IsCode(err, "unsupported_capability") || !threadID.Valid() {
				if err != nil && !threadID.Valid() && !defaultScope && sdk.IsCode(err, "unsupported_capability") {
					err = errNoActiveThread
				}
				return catalogLoadedMsg{token: tok, query: cleanQuery, remote: true, catalog: cat, err: err}
			}
		}
		cat, err := b.ModelCatalog(callCtx, threadID)
		if ctx.Err() != nil {
			return nil
		}
		return catalogLoadedMsg{token: tok, query: "", remote: false, catalog: cat, err: err}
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

func (m *Model) loadThemesCmd() tea.Cmd {
	ctx := m.ctx
	return func() tea.Msg {
		store, err := theme.ClientStore()
		if err != nil {
			return themesLoadedMsg{book: theme.Book{Problem: err.Error()}}
		}
		return themesLoadedMsg{book: store.List(ctx)}
	}
}

func (m *Model) saveThemeCmd(chosen theme.NamedTheme, fills theme.FillMode) tea.Cmd {
	ctx := m.ctx
	return func() tea.Msg {
		store, err := theme.ClientStore()
		if err != nil {
			return themeSavedMsg{name: chosen.Name, fills: fills, err: err}
		}
		if err := store.Save(ctx, chosen); err != nil {
			return themeSavedMsg{name: chosen.Name, fills: fills, err: err}
		}
		if err := store.SaveFills(ctx, fills); err != nil {
			return themeSavedMsg{name: chosen.Name, fills: fills, err: err}
		}
		return themeSavedMsg{name: chosen.Name, fills: fills}
	}
}

func (m *Model) saveDetailedToolsCmd(seq uint64, enabled bool) tea.Cmd {
	ctx := m.ctx
	return func() tea.Msg {
		store, err := theme.ClientStore()
		if err != nil {
			return detailedToolsSavedMsg{seq: seq, enabled: enabled, err: err}
		}
		if err := store.SaveDetailedTools(ctx, enabled); err != nil {
			return detailedToolsSavedMsg{seq: seq, enabled: enabled, err: err}
		}
		return detailedToolsSavedMsg{seq: seq, enabled: enabled}
	}
}

func (m *Model) setDetailedTools(enabled bool) tea.Cmd {
	m.threadView.SetDetailedTools(enabled)
	m.overlay.detailedTools = enabled
	if enabled {
		m.store.Notice = "Detailed mode on — tool calls & output always expanded"
	} else {
		m.store.Notice = "Detailed mode off — click tool calls to expand"
	}
	m.store.NoticeRole = theme.RoleQuiet
	if !m.opts.NoSaveTheme {
		m.detailedSaveSeq++
		return m.saveDetailedToolsCmd(m.detailedSaveSeq, enabled)
	}
	return nil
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
	if !msg.Default && !threadID.Valid() {
		if capVer := m.store.Capabilities["modelCatalog"]; capVer != 0 && capVer != sdk.ModelCatalogDraftVersion {
			return func() tea.Msg { return configAppliedMsg{err: errNoActiveThread} }
		}
		model := msg.Model
		m.store.DraftModel = &model
		m.store.DraftThinking = level
		m.store.DraftThinkingLevels = slices.Clone(msg.ThinkingLevels)
		m.store.Notice = "Model for first prompt: " + msg.Model.ModelID
		m.store.NoticeRole = theme.RoleQuiet
		if m.overlay.Kind() == OverlayModelPicker {
			m.stopCatalogSearch()
			m.overlay.Close()
		}
		return m.syncFilePicker()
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
		err := b.ConfigureCatalogThread(ctx, threadID, &msg.Model, level)
		return configAppliedMsg{notice: "Model: " + msg.Model.ModelID, err: err}
	}
}

func (m *Model) applyThinkingCmd(msg ApplyThinkingMsg) tea.Cmd {
	b := m.backend
	ctx := m.ctx
	threadID := m.store.ActiveThreadID
	if !msg.Default && !threadID.Valid() {
		if capVer := m.store.Capabilities["modelCatalog"]; capVer != 0 && capVer != sdk.ModelCatalogDraftVersion {
			return func() tea.Msg { return configAppliedMsg{err: errNoActiveThread} }
		}
		if m.store.DraftModel != nil && len(m.store.DraftThinkingLevels) > 0 && !slices.Contains(m.store.DraftThinkingLevels, msg.Level) {
			m.store.Notice = "Thinking " + msg.Level + " unavailable for " + m.store.DraftModel.ModelID
			m.store.NoticeRole = theme.RoleWarning
			return nil
		}
		m.store.DraftThinking = msg.Level
		m.store.Notice = "Thinking for first prompt: " + msg.Level
		m.store.NoticeRole = theme.RoleQuiet
		if m.overlay.Kind() == OverlayThinkingPicker {
			m.overlay.Close()
		}
		return m.syncFilePicker()
	}
	return func() tea.Msg {
		if b == nil {
			return nil
		}
		if msg.Default {
			snap, err := b.ConfigureSettings(ctx, sdk.SettingsChange{ThinkingLevel: msg.Level})
			return configAppliedMsg{notice: "Default thinking: " + msg.Level, settings: &snap, err: err}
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
	m.stopCatalogSearch()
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
		m.plansList.syncRows(m.store)
		return m.setFocus(FocusComposer)
	case "diff":
		m.overlay.OpenDiff(m.store.GitDiff)
		return tea.Batch(m.setFocus(FocusComposer), m.loadDiffSummaryCmd(sdk.GitDiffHead))
	case "model":
		m.overlay.OpenModelPicker(false)
		return tea.Batch(m.setFocus(FocusComposer), m.loadCatalogCmd("", 0))
	case "load-catalog":
		return m.loadCatalogCmd("", 0)
	case "thinking":
		m.overlay.OpenThinkingPicker(currentThinking(m.store, m.overlay.settings, false), false)
		return m.setFocus(FocusComposer)
	case "config":
		m.overlay.OpenSettings()
		return tea.Batch(m.setFocus(FocusComposer), m.loadSettingsCmd())
	case "theme":
		m.overlay.OpenThemePicker(m.activeTheme, m.fills)
		if !m.opts.NoSaveTheme {
			return tea.Batch(m.setFocus(FocusComposer), m.loadThemesCmd())
		}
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
	case "login":
		return m.openProviderLogin()
	case "new":
		ws := m.rail.SelectedWorkspace(m.store)
		wsID, cwd := "", m.opts.CWD
		if ws != nil {
			wsID, cwd = ws.ID, ws.CWD
		}
		m.store.Notice = "Creating thread…"
		m.store.NoticeRole = theme.RoleQuiet
		return m.createThreadCmd(m.store.newThreadRequest(wsID, cwd), nil)
	case "details":
		next := !m.threadView.ShowReasoning()
		m.detailsOverridden = true
		m.threadView.SetSessionDetails(next)
		if next {
			m.store.Notice = "Thinking & tool details expanded"
		} else {
			m.store.Notice = "Thinking & tool details folded"
		}
		m.store.NoticeRole = theme.RoleQuiet
		return nil
	case "detailed":
		return m.setDetailedTools(!m.threadView.DetailedTools())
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

const (
	errNoActiveThread     staticErr = "open a thread first"
	errDraftModelRequired staticErr = "draft thinking needs a model; open /models and select one"
)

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

func (m *Model) seedActiveThreadConfig(id sdk.ID, model *sdk.Model, thinking, cwd string) {
	if m.store.ActiveThreadID != id {
		return
	}
	if model != nil {
		cp := *model
		model = &cp
	}
	m.store.ActiveState = &sdk.State{
		Thread: sdk.Thread{ID: id},
		Agent:  sdk.Agent{Model: model, ThinkingLevel: thinking, CWD: cwd},
	}
}

func (m *Model) draftThreadConfig() (*sdk.Model, string) {
	if m.store.ActiveThreadID.Valid() {
		return nil, ""
	}
	var model *sdk.Model
	if m.store.DraftModel != nil {
		cp := *m.store.DraftModel
		model = &cp
	}
	thinking := m.store.DraftThinking
	if model != nil && thinking == "" {
		thinking = currentThinking(m.store, m.overlay.settings, false)
		if thinking == "" {
			thinking = "off"
		}
	}
	return model, thinking
}

func (m *Model) createThreadCmd(req CreateThreadMsg, autoSubmit *SubmitPromptMsg) tea.Cmd {
	if req.selectionSeq == 0 {
		req = m.store.newThreadRequest(req.WorkspaceID, req.CWD)
	}
	wsID, cwd := req.WorkspaceID, req.CWD
	b, ctx := m.backend, m.ctx
	if cwd == "" {
		if ws := m.store.WorkspaceByID(wsID); ws != nil && ws.CWD != "" {
			cwd = ws.CWD
		} else {
			cwd = m.opts.CWD
		}
	}
	draftModel, draftThinking := m.draftThreadConfig()
	requestID := ""
	if autoSubmit != nil {
		requestID = autoSubmit.requestID
	}
	return func() tea.Msg {
		fail := func(err error) tea.Msg {
			return threadCreatedMsg{selectionSeq: req.selectionSeq, autoSubmit: autoSubmit, requestID: requestID, err: err}
		}
		if b == nil {
			return fail(staticErr("backend unavailable"))
		}
		if autoSubmit != nil && sdk.PaneLaunchPrompt(autoSubmit.Text) {
			if host, ok := b.(interface{ CheckPaneCommand(context.Context) error }); ok {
				if err := host.CheckPaneCommand(ctx); err != nil {
					return fail(err)
				}
			}
		}
		var row sdk.ThreadDirectoryRow
		if draftModel != nil {
			th, err := b.NewCatalogThread(ctx, cwd, *draftModel, draftThinking)
			if err != nil {
				return fail(err)
			}
			row = sdk.ThreadDirectoryRow{ID: th.ID, Status: "idle", Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: cwd}}
		} else {
			var err error
			row, err = b.CreateThread(ctx, sdk.ThreadCreation{CWD: cwd})
			if err != nil && threadDirectoryMethodAbsent(err) {
				// Only explicit capability/method absence permits an unkeyed fallback.
				th, fallbackErr := b.NewThread(ctx, sdk.NewThread{CWD: cwd})
				if fallbackErr != nil {
					return fail(fallbackErr)
				}
				row = sdk.ThreadDirectoryRow{ID: th.ID, Status: "idle", Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: cwd}}
			} else if err != nil {
				return fail(err)
			}
		}
		if !row.ID.Valid() {
			return fail(&sdk.TransportError{Err: sdk.ErrProtocol, Indeterminate: true})
		}
		if draftModel != nil {
			return threadCreatedMsg{selectionSeq: req.selectionSeq, row: row, workspaceID: wsID, cwd: cwd, autoSubmit: autoSubmit, requestID: requestID, model: draftModel, thinking: draftThinking}
		}
		var notice, appliedThinking string
		var cfgErr error
		if draftThinking != "" {
			if cfgErr = b.ConfigureCatalogThread(ctx, row.ID, nil, draftThinking); cfgErr != nil {
				notice = "Thinking was not applied: " + text.OneLine(cfgErr.Error())
				if autoSubmit != nil {
					notice = "Thinking was not applied; prompt not submitted: " + text.OneLine(cfgErr.Error())
					autoSubmit = nil
				}
			} else {
				appliedThinking = draftThinking
			}
		}
		return threadCreatedMsg{selectionSeq: req.selectionSeq, row: row, workspaceID: wsID, cwd: cwd, autoSubmit: autoSubmit, requestID: requestID, thinking: appliedThinking, notice: notice, configErr: cfgErr}
	}
}

func (m *Model) loadPastedImageCmd(threadID sdk.ID, path string) tea.Cmd {
	return func() tea.Msg {
		data, err := os.ReadFile(path)
		if err != nil {
			return stagedImageLoadedMsg{threadID: threadID, err: err}
		}
		if len(data) == 0 || len(data) > sdk.MaxImageBytes {
			return stagedImageLoadedMsg{threadID: threadID, err: fmt.Errorf("image exceeds %d MiB limit", sdk.MaxImageBytes>>20)}
		}
		mime := http.DetectContentType(data)
		switch mime {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
		default:
			return stagedImageLoadedMsg{threadID: threadID, err: fmt.Errorf("unsupported image format %s", mime)}
		}
		return stagedImageLoadedMsg{threadID: threadID,
			label: filepath.Base(path),
			img:   sdk.Image{MIMEType: mime, Data: data},
		}
	}
}

func (m *Model) abortCmd(threadID sdk.ID) tea.Cmd {
	b := m.backend
	ctx := m.ctx
	snapshot := m.submissions.SnapshotStop(threadID)
	ids := snapshot.IDs()
	return func() tea.Msg {
		if b == nil {
			return nil
		}
		if native, ok := b.(interface {
			Stop(context.Context, sdk.ID, []sdk.ID) (sdk.StopResult, error)
		}); ok {
			result, err := native.Stop(ctx, threadID, ids)
			if !nativeStopUnsupported(err) {
				return abortResultMsg{threadID: threadID, snapshot: snapshot, result: result, err: err}
			}
		}
		err := b.Abort(ctx, threadID)
		return abortResultMsg{threadID: threadID, snapshot: snapshot, result: sdk.StopResult{Stopped: err == nil}, legacy: true, err: err}
	}
}

// The rail and the main pane share all rows below the header. In narrow
// mode a running plan or worker can change header height without a resize.
func (m *Model) applySize() {
	m.layout = LayoutForWidth(m.width)
	top := 1
	if m.mainMode == MainThread {
		top = m.threadView.HeaderBandHeight(m.store, m.layout)
	}
	top = min(top, max(0, m.height))
	body := max(0, m.height-top)
	width := m.mainWidth()
	if top == m.lastTopH && body == m.lastBodyH && width == m.threadView.width {
		return
	}
	m.lastTopH, m.lastBodyH = top, body
	m.threadView.SetSize(width, body)
	m.rail.SetHeight(max(1, body))
}

func (m *Model) railWidth() int {
	return RailWidthFor(m.width)
}

func (m *Model) mainWidth() int {
	if m.layout == LayoutWide {
		return max(1, m.width-m.railWidth()-1)
	}
	return max(1, m.width)
}

func (m *Model) visibleRailWidth() int {
	if m.layout == LayoutWide {
		return m.railWidth()
	}
	if m.focus == FocusRail {
		if m.layout == LayoutTiny {
			return m.width
		}
		return min(m.railWidth(), m.width)
	}
	return 0
}

func (m *Model) setFocus(zone FocusZone) tea.Cmd {
	m.focus = zone
	if zone == FocusRail {
		m.rail.Sync(m.store)
	} else if m.rail.IsRenaming() {
		m.rail.CancelRename()
	}
	return tea.Batch(m.threadView.SetFocused(zone == FocusComposer), m.syncFilePicker(), m.ensureWaveTick())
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
	return tea.Batch(m.syncDirectoryWatch(), m.syncFileScope())
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// Between minute ticks, timestamp new work and newly visible labels at
	// the event, not at the last idle repaint.
	if m.tickGen != 0 && !m.tickFast {
		m.now = time.Now()
	}
	if m.layout == LayoutNarrow {
		defer m.applySize()
	}
	if m.selection.selected && m.mainMode == MainThread && !m.overlay.Active() && m.selection.frameRev != m.threadView.TranscriptRev() {
		m.selection = paneSelection{}
	}

	// 1. Terminal color / OSC messages.
	if handled, cmd := m.palette.HandleTerminalMsg(msg, m.activeTheme, m.fills); handled {
		m.threadView.SyncTheme(&m.palette)
		return m, cmd
	}

	switch msg := msg.(type) {
	case tea.FocusMsg:
		m.focused = true
		// Terminals without DEC mode 2031 may only reveal a theme change on
		// the next OSC 11 query when the pane regains focus.
		return m, tea.RequestBackgroundColor

	case tea.BlurMsg:
		m.focused = false
		return m, nil

	case tea.WindowSizeMsg:
		m.selection = paneSelection{}
		m.overlay.archiveVisible = false
		m.overlay.trust.grantVisible = false
		m.width = msg.Width
		m.height = msg.Height
		m.applySize()
		wCmd := tea.Batch(m.ensureWaveTick(), m.ensureFastTick())
		if m.useKittyImages && len(m.store.Images) > 0 && m.store.ActiveThreadID.Valid() {
			m.kittyResizeGen++
			gen := m.kittyResizeGen
			kCmd := tea.Tick(120*time.Millisecond, func(time.Time) tea.Msg { return kittyResizeMsg{gen: gen} })
			if wCmd != nil {
				return m, tea.Batch(kCmd, wCmd)
			}
			return m, kCmd
		}
		return m, wCmd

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
		m.store.PruneAdmittedQueue(m.now)
		return m, m.scheduleNextTick()

	case waveTickMsg:
		if msg.gen != m.waveGen || !m.waveRunning {
			return m, nil
		}
		if !m.needsWaveTick() {
			m.waveRunning = false
			return m, nil
		}
		m.waveFrame++
		m.rail.SetWaveFrame(m.waveFrame)
		gen := m.waveGen
		return m, tea.Tick(brandWavePeriod, func(time.Time) tea.Msg { return waveTickMsg{gen: gen} })

	case dirRefreshTickMsg:
		return m, tea.Batch(m.loadDirectoryCmd(), dirRefreshEvery())

	// Server edge events -> Store.
	case helloMsg:
		return m, m.receiveHello(msg)

	case helloProbeRetryMsg:
		return m, m.receiveHelloProbeRetry(uint64(msg))

	case fileScopeMsg:
		return m, m.receiveFileScope(msg)

	case fileScopeWatchMsg:
		return m, m.receiveFileScopeWatch(msg)

	case renewFileScopeMsg:
		return m, m.receiveRenewFileScope(msg)

	case nativeFilePageMsg:
		return m, m.receiveNativeFilePage(msg)

	case nativeFileSearchMsg:
		m.receiveNativeFileSearch(msg)
		return m, nil

	case dirRetryMsg:
		if msg.seq != m.dirSeq || m.dirRetryCancel == nil {
			return m, nil
		}
		return m, m.startDirectoryListing()

	case dirLoadedMsg:
		if msg.seq != m.dirSeq {
			return m, nil
		}
		if msg.err != nil || !msg.indexing {
			m.dirRetryCount = 0
			if m.store.Notice == "Indexing threads…" || (msg.err == nil && strings.HasPrefix(m.store.Notice, "Directory: ")) {
				m.store.Notice = ""
			}
		}
		if msg.err != nil {
			m.invalidateHelloProbe("")
			if len(m.dirAccRows) == 0 {
				m.store.Notice = "Directory: " + text.OneLine(msg.err.Error())
				m.store.NoticeRole = theme.RoleWarning
			}
			return m, nil
		}
		var cmds []tea.Cmd
		if msg.indexing {
			retry := m.retryDirectoryCmd()
			// Keep the last complete listing during a background reindex. At
			// startup, show and watch the available rows without picking one.
			if m.store.initialDirLoaded {
				return m, retry
			}
			if !m.store.ActiveThreadID.Valid() && m.store.Notice == "" {
				m.store.Notice, m.store.NoticeRole = "Indexing threads…", theme.RoleQuiet
			}
			cmds = append(cmds, retry)
		}
		if msg.page <= 1 {
			m.dirAccRows = slices.Clone(msg.threads)
			m.dirAccWS = slices.Clone(msg.workspaces)
		} else {
			m.dirAccRows = append(m.dirAccRows, msg.threads...)
			m.dirAccWS = append(m.dirAccWS, msg.workspaces...)
		}
		prevOpen := m.snapshotOpenAttention()
		m.store.applyDirectory(m.dirAccRows, m.dirAccWS, m.now, msg.indexing)
		m.rail.SyncPreserveScroll(m.store)
		// Directory updates populate the rail; startup stays on the intro until
		// the user opens a thread or submits the first prompt.
		cmds = append(cmds, m.notifyOpenTransition(prevOpen), m.retryHelloProbe(), m.syncDirectoryWatch(), m.syncFileScope(), m.syncWorkspaceTrust(), m.ensureFastTick(), m.ensureWaveTick())
		if !msg.indexing && msg.nextCursor != "" && msg.page > 0 && msg.page < 5 {
			cmds = append(cmds, m.loadDirectoryPageCmd(msg.seq, msg.page+1, msg.nextCursor))
		}
		return m, tea.Batch(cmds...)

	case dirWatchMsg:
		if msg.token != m.dirWatch.token {
			return m, nil
		}
		var refresh, notify tea.Cmd
		if msg.update.Err == nil {
			prevOpen := m.snapshotOpenAttention()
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
			notify = m.notifyOpenTransition(prevOpen)
		} else {
			m.invalidateHelloProbe("")
		}
		next := nextFromChan(m.ctx, msg.token, m.dirWatch.ch,
			func(t uint64, u sdk.ThreadDirectoryUpdate) tea.Msg { return dirWatchMsg{token: t, update: u} },
			func(t uint64) tea.Msg { return dirWatchClosedMsg{token: t} },
		)
		return m, tea.Batch(next, refresh, notify, m.retryHelloProbe(), m.ensureFastTick(), m.ensureWaveTick())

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
			m.invalidateHelloProbe("")
			m.store.ConnectErr = text.OneLine(msg.update.Err.Error())
		} else {
			if epoch := msg.update.Snapshot.Epoch; epoch != "" && epoch != m.helloProbe.epoch {
				m.invalidateHelloProbe(epoch)
			}
			prevOpen := m.snapshotOpenAttention()
			if m.store.ApplySnapshot(msg.update.Snapshot, m.now) {
				cmds = append(cmds, m.notifyOpenTransition(prevOpen))
				m.rail.SyncPreserveScroll(m.store)
			}
			if probeCmd := m.retryHelloProbe(); probeCmd != nil {
				cmds = append(cmds, probeCmd)
			}
			if scopeCmd := m.syncFileScope(); scopeCmd != nil {
				cmds = append(cmds, scopeCmd)
			}
			if tCmd := m.ensureFastTick(); tCmd != nil {
				cmds = append(cmds, tCmd)
			}
			if wCmd := m.ensureWaveTick(); wCmd != nil {
				cmds = append(cmds, wCmd)
			}
			if imgCmd := m.fetchMissingImagesCmd(); imgCmd != nil {
				cmds = append(cmds, imgCmd)
			}
			if trustCmd := m.syncWorkspaceTrust(); trustCmd != nil {
				cmds = append(cmds, trustCmd)
			}
			m.syncFileContext()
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
			if len(msg.page.Entries) > 0 {
				m.threadView.ApplyPendingHistoryScroll()
			} else {
				m.threadView.pendingHistoryScroll = 0
			}
			return m, m.fetchMissingImagesCmd()
		} else {
			m.store.HistoryLoading = false
			m.threadView.pendingHistoryScroll = 0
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
		if m.leaderPending != "" {
			m.leaderPending = ""
			return m, nil
		}
		if m.focus == FocusRail && m.rail.IsRenaming() && !m.overlay.Active() && !m.showHelp {
			var intent tea.Msg
			m.rail, intent = m.rail.updateIntent(msg, m.store)
			return m.dispatchRailIntent(intent)
		}
		if m.focus != FocusComposer || m.mainMode != MainThread || m.overlay.Active() || m.showHelp {
			return m, nil
		}
		var cmd tea.Cmd
		m.threadView, cmd = m.threadView.Update(msg, m.store, true)
		if fileCmd := m.syncFilePicker(); fileCmd != nil {
			if cmd == nil {
				return m, fileCmd
			}
			return m, tea.Batch(cmd, fileCmd)
		}
		return m, cmd

	case PasteImagePathMsg:
		if msg.ThreadID != m.store.ActiveThreadID {
			return m, nil
		}
		return m, m.loadPastedImageCmd(msg.ThreadID, msg.Path)

	case stagedImageLoadedMsg:
		if msg.threadID != m.store.ActiveThreadID {
			return m, nil
		}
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

	case RunCodeBlockMsg:
		if !m.canRunInPane() || m.runningPane || !m.store.ActiveThreadID.Valid() || msg.ThreadID != m.store.ActiveThreadID {
			return m, nil
		}
		blk, ok := CodeBlockWithLangByRef(m.store, msg.EntryID, msg.MsgIdx, msg.Index)
		if !ok || !blk.Closed || !markdown.IsRunnableLang(blk.Lang) {
			m.store.Notice = "No command found to run"
			m.store.NoticeRole = theme.RoleWarning
			return m, nil
		}
		command, safe := markdown.SafeRunnableCommand(blk.Code)
		if !safe {
			m.store.Notice = "Command cannot be run safely"
			m.store.NoticeRole = theme.RoleWarning
			return m, nil
		}
		m.runningPane = true
		m.store.Notice = "Opening pane…"
		m.store.NoticeRole = theme.RoleQuiet
		run := m.opts.RunInPane
		ctx := m.ctx
		threadID := msg.ThreadID
		lang := blk.Lang
		return m, func() tea.Msg {
			return paneRunResultMsg{threadID: threadID, err: run(ctx, threadID, command, lang)}
		}

	case paneRunResultMsg:
		m.runningPane = false
		switch {
		case errors.Is(msg.err, ErrPaneOpenUnknown):
			m.store.Notice = "Pane opening was not confirmed; check your terminal"
			m.store.NoticeRole = theme.RoleWarning
		case msg.err != nil:
			m.store.Notice = "Run in pane failed: " + text.OneLine(msg.err.Error())
			m.store.NoticeRole = theme.RoleWarning
		case msg.threadID == m.store.ActiveThreadID:
			m.store.Notice = "✓ Ran command in new pane"
			m.store.NoticeRole = theme.RoleSuccess
		}
		return m, nil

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
		wasDirty := m.store.ChangedFileCount() > 0
		m.store.ApplyGitDiff(msg.update)
		if (m.store.ChangedFileCount() > 0) != wasDirty {
			m.rail.SyncPreserveScroll(m.store)
		}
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
			prevOpen := m.snapshotOpenAttention()
			m.store.ApplyIntro(msg.update.Report)
			m.rail.SyncPreserveScroll(m.store)
			cmds = append(cmds, m.notifyOpenTransition(prevOpen), m.retryHelloProbe(), m.ensureFastTick(), m.ensureWaveTick())
		} else {
			m.invalidateHelloProbe("")
			m.store.ApplyIntroErr(msg.update.Err)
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
		current := msg.selectionSeq == m.store.selectionSeq
		if msg.err != nil {
			if p := m.submissions.Pending(msg.requestID); p != nil {
				m.failSubmission(p, msg.err, "New thread failed")
			} else if current {
				m.store.Notice = "New thread failed: " + text.OneLine(msg.err.Error())
				m.store.NoticeRole = theme.RoleError
			}
			return m, nil
		}
		m.store.AddCreatedThread(msg.row, msg.workspaceID, msg.cwd)
		// A later selection owns the UI, but the original prompt (if any)
		// still belongs to the thread the backend just created.
		cmds := []tea.Cmd{m.loadDirectoryCmd()}
		if current {
			cmds = append(cmds, m.switchThread(msg.row.ID), m.setFocus(FocusComposer))
			if msg.model != nil || msg.thinking != "" {
				m.seedActiveThreadConfig(msg.row.ID, msg.model, msg.thinking, msg.cwd)
			}
			if msg.notice != "" && msg.configErr == nil {
				m.store.Notice = msg.notice
				m.store.NoticeRole = theme.RoleWarning
			}
		} else {
			m.rail.SyncPreserveScroll(m.store)
		}
		if p := m.submissions.Pending(msg.requestID); p != nil {
			p.ThreadID, p.OriginID = msg.row.ID, msg.row.ID
			p.Payload.prompt.ThreadID, p.Payload.prompt.originID = msg.row.ID, msg.row.ID
		}
		if prompt := msg.autoSubmit; prompt != nil {
			m.submissions.BindThread(msg.requestID, msg.row.ID)
			next := *prompt
			next.ThreadID, next.originID = msg.row.ID, msg.row.ID
			cmds = append(cmds, m.admitPrompt(next, msg.row.ID))
		} else if msg.configErr != nil {
			if p := m.submissions.Pending(msg.requestID); p != nil {
				m.failSubmission(p, msg.configErr, "Thinking was not applied; prompt not submitted")
			} else if current {
				m.store.Notice = msg.notice
				m.store.NoticeRole = theme.RoleWarning
			}
		}
		return m, tea.Batch(cmds...)

	case threadArchiveResultMsg:
		return m, m.finishThreadArchive(msg)

	case threadRenameResultMsg:
		return m, m.finishThreadRename(msg)

	case workspaceTrustMsg:
		return m, m.receiveWorkspaceTrust(msg)

	case submitResultMsg:
		m.finishSubmission(msg)
		return m, m.ensureFastTick()

	case abortResultMsg:
		m.finishAbort(msg)
		return m, nil

	case plansListMsg:
		if msg.token != m.plansFeed.token {
			return m, nil
		}
		m.store.ApplyPlans(msg.update)
		if m.mainMode == MainPlansList {
			m.plansList.syncRows(m.store)
		}
		m.rail.SyncPreserveScroll(m.store)
		return m, tea.Batch(m.ensureFastTick(), nextFromChan(m.ctx, msg.token, m.plansFeed.ch,
			func(t uint64, u sdk.PlanListUpdate) tea.Msg { return plansListMsg{token: t, update: u} },
			func(t uint64) tea.Msg { return plansListClosedMsg{token: t} },
		))

	case plansListClosedMsg:
		if msg.token == m.plansFeed.token {
			m.plansFeed.ch = nil
		}
		return m, nil

	case planDetailMsg:
		if msg.token != m.planFeed.token {
			return m, nil
		}
		first := m.store.ActivePlan == nil
		m.store.ApplyPlanDetail(msg.planID, msg.update)
		if first {
			m.planView.focusRunningStep(m.store.ActivePlan)
		}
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
		if msg.planID != m.store.ActivePlanID || msg.workspace != "" && m.store.ActivePlanWorkspace != "" &&
			!samePath(msg.workspace, m.store.ActivePlanWorkspace) {
			return m, nil
		}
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
		p := m.planRuns[msg.requestID]
		if p != nil {
			p.sending = false
			if msg.threadID.Valid() && msg.fresh {
				p.threadID, p.row = msg.threadID, msg.row
			}
			if msg.err == nil || !isIndeterminate(msg.err) {
				delete(m.planRuns, msg.requestID)
			} else if !p.threadID.Valid() {
				p.createUncertain = true
			}
		}
		if msg.err != nil {
			m.store.Notice = "Plan: " + planFailureNotice(msg.err)
			m.store.NoticeRole = theme.RoleError
			if isIndeterminate(msg.err) {
				m.store.NoticeRole = theme.RoleWarning
			}
			// A fresh thread may already exist even though RunPlan failed. Keep
			// it inspectable and never repeat unkeyed creation on a keyed retry.
			if !msg.fresh || !msg.threadID.Valid() {
				return m, nil
			}
		}
		if msg.kind == "run-worktree" && msg.threadID.Valid() {
			cmds := []tea.Cmd{m.loadDirectoryCmd(), m.switchThread(msg.threadID), m.setFocus(FocusComposer)}
			if msg.model != nil || msg.thinking != "" {
				m.seedActiveThreadConfig(msg.threadID, msg.model, msg.thinking, "")
			}
			return m, tea.Batch(cmds...)
		}
		if msg.fresh && msg.threadID.Valid() {
			m.store.AddCreatedThread(msg.row, msg.workspaceID, msg.cwd)
			m.threadView.MoveDraft(msg.originID, msg.threadID, m.store.ActiveThreadID)
			cmds := []tea.Cmd{m.loadDirectoryCmd()}
			if m.store.ActiveThreadID == msg.originID {
				cmds = append(cmds, m.switchThread(msg.threadID), m.setFocus(FocusComposer))
				if msg.model != nil || msg.thinking != "" {
					m.seedActiveThreadConfig(msg.threadID, msg.model, msg.thinking, msg.cwd)
				}
			} else {
				m.rail.SyncPreserveScroll(m.store)
			}
			if msg.err != nil {
				// switchThread clears the previous view's notice; retain the
				// admission outcome on the newly selected fresh thread.
				m.store.Notice = "Plan: " + planFailureNotice(msg.err)
				m.store.NoticeRole = theme.RoleError
				if isIndeterminate(msg.err) {
					m.store.NoticeRole = theme.RoleWarning
				}
			}
			return m, tea.Batch(cmds...)
		}
		return m, nil

	case subagentsMsg:
		if msg.token != m.subagentsFeed.token {
			return m, nil
		}
		m.store.ApplySubagents(msg.threadID, msg.update, m.now)
		m.rail.SyncPreserveScroll(m.store)
		return m, tea.Batch(m.ensureFastTick(), m.ensureWaveTick(), nextFromChan(m.ctx, msg.token, m.subagentsFeed.ch,
			func(t uint64, u sdk.SubagentUpdate) tea.Msg {
				return subagentsMsg{token: t, threadID: msg.threadID, update: u}
			},
			func(t uint64) tea.Msg { return subagentsClosedMsg{token: t} },
		))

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
		return m, tea.Batch(m.ensureFastTick(), m.ensureWaveTick(), nextFromChan(m.ctx, msg.token, m.planSubagentsFeed.ch,
			func(t uint64, u sdk.SubagentUpdate) tea.Msg {
				return planSubagentsMsg{token: t, threadID: msg.threadID, update: u}
			},
			func(t uint64) tea.Msg { return planSubagentsClosedMsg{token: t} },
		))

	case planSubagentsClosedMsg:
		if msg.token == m.planSubagentsFeed.token {
			m.planSubagentsFeed.ch = nil
		}
		return m, nil

	case catalogLoadedMsg:
		if msg.token != m.catalogSearchToken {
			return m, nil
		}
		m.stopCatalogSearch()
		if msg.err == nil && !msg.remote {
			m.catalogSearchFailed = true
		}
		if m.overlay.Kind() == OverlayModelPicker {
			m.overlay.SetCatalog(msg.catalog, msg.query, msg.remote, msg.err)
		} else if msg.err == nil {
			cat := msg.catalog
			m.overlay.catalog = &cat
		}
		return m, nil

	case SearchModelCatalogMsg:
		if m.overlay.Kind() != OverlayModelPicker || !m.canSearchModelCatalog() {
			return m, nil
		}
		m.overlay.StartCatalogSearch(msg.Query)
		return m, m.loadCatalogCmd(msg.Query, catalogSearchDelay)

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
				m.stopCatalogSearch()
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
		m.stopCatalogSearch()
		m.overlay.Close()
		return m, tea.Batch(m.syncWorkspaceTrust(), m.syncFilePicker())

	case StartProviderLoginMsg:
		return m, m.startProviderLogin(msg.ProviderID)

	case providerLoginPreparedMsg:
		return m, m.handleProviderLoginPrepared(msg)

	case providerLoginFinishedMsg:
		return m, m.handleProviderLoginFinished(msg)

	case RunPaletteActionMsg:
		if msg.ActionID == "load-catalog" {
			return m, m.loadCatalogCmd("", 0)
		}
		return m, m.executeAction(msg.ActionID)

	case ApplyModelMsg:
		return m, m.applyModelCmd(msg)

	case ApplyThinkingMsg:
		return m, m.applyThinkingCmd(msg)

	case ApplyReasoningMsg:
		return m, m.applyReasoningCmd(msg.Mode)

	case ApplyDetailedToolsMsg:
		return m, m.setDetailedTools(msg.Enabled)

	case detailedToolsSavedMsg:
		if msg.seq != m.detailedSaveSeq {
			return m, nil
		}
		if msg.err != nil {
			m.store.Notice = "Detailed mode updated (save failed: " + text.OneLine(msg.err.Error()) + ")"
			m.store.NoticeRole = theme.RoleWarning
		}
		return m, nil

	case OpenDiffFileMsg:
		return m, m.loadDiffPatchCmd(msg.Revision, msg.FileIndex)

	case RefreshDiffMsg:
		return m, m.loadDiffSummaryCmd(msg.Baseline)

	case themesLoadedMsg:
		m.overlay.SetThemeBook(msg.book)
		if msg.book.Problem != "" {
			m.store.Notice = text.OneLine(msg.book.Problem)
			m.store.NoticeRole = theme.RoleWarning
		}
		return m, nil

	case themeSavedMsg:
		if msg.err != nil {
			m.store.Notice = "Theme applied (save failed: " + text.OneLine(msg.err.Error()) + ")"
			m.store.NoticeRole = theme.RoleWarning
		}
		return m, nil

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
			return m, m.saveThemeCmd(m.activeTheme, m.fills)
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

	case ToggleShowAllWorkspacesMsg:
		m.store.ShowAllWorkspaces = !m.store.ShowAllWorkspaces
		m.rail.Sync(m.store)
		return m, nil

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

	case StartRailRenameMsg:
		return m, m.startRailRename(msg.ThreadID, msg.RowKey)

	case SubmitRailRenameMsg:
		return m, m.submitThreadRename(msg.ThreadID, msg.Title)

	case CancelRailRenameMsg:
		m.store.Notice = ""
		return m, nil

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
		cwd := m.canonicalPlanWorkspace(msg.PlanID, msg.Workspace)
		m.store.ActivePlanID = msg.PlanID
		m.store.ActivePlanWorkspace = cwd
		m.store.ActivePlan = nil
		m.store.ActivePlanErr = nil
		m.store.ActivePlanHistory = nil
		m.mainMode = MainPlan
		m.planView.Open(msg.PlanID, msg.FromRailKey, nil, cwd)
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
		m.plansList.syncRows(m.store)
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
		cwd := m.canonicalPlanWorkspace(msg.PlanID, msg.Workspace)
		return m, tea.Batch(
			m.startPlanDetailWatch(cwd, msg.PlanID),
			m.loadPlanHistoryCmd(cwd, msg.PlanID, ""),
		)

	case PlanHistoryRequestMsg:
		cwd := m.canonicalPlanWorkspace(msg.PlanID, msg.Workspace)
		return m, m.loadPlanHistoryCmd(cwd, msg.PlanID, msg.Before)

	case PlanRunMsg:
		return m, m.runPlanCmd(msg)

	case PlanToggleCloseMsg:
		cwd := m.canonicalPlanWorkspace(msg.PlanID, msg.Workspace)
		return m, m.togglePlanCloseCmd(cwd, msg.PlanID, msg.Closed)

	case CreateThreadMsg:
		if msg.selectionSeq == 0 || msg.selectionSeq == m.store.selectionSeq {
			m.store.Notice = "Creating thread…"
			m.store.NoticeRole = theme.RoleQuiet
		}
		return m, m.createThreadCmd(msg, nil)

	case tabOpenMsg:
		return m, m.openThreadTab(msg)

	case SubmitPromptMsg:
		if sdk.PaneLaunchPrompt(msg.Text) && !m.paneCommandsAvailable() {
			m.store.Notice = "Command panes are unavailable in this terminal"
			m.store.NoticeRole = theme.RoleWarning
			return m, nil
		}
		if msg.ThreadID == m.store.ActiveThreadID {
			m.store.Notice = ""
		}
		if !msg.ThreadID.Valid() {
			msg = normalizeSubmissionPrompt(msg, "")
			p := m.rememberSubmission(msg, "")
			if p == nil {
				m.store.Notice = "Could not allocate a unique submission request"
				m.store.NoticeRole = theme.RoleWarning
				return m, nil
			}
			if p.Payload.createUncertain {
				m.setSubmissionNotice(p, "Thread creation unconfirmed; inspect the thread list before retrying", theme.RoleWarning)
				return m, nil
			}
			snapshot, ok := m.submissions.Begin(p.Key)
			if !ok {
				return m, nil
			}
			msg = snapshot.Payload.prompt
			return m, m.createThreadCmd(msg.newThread, &msg)
		}
		originID := msg.originID
		if !originID.Valid() {
			originID = msg.ThreadID
		}
		return m, m.admitPrompt(msg, originID)

	case SlashCommandMsg:
		switch msg.Command {
		case "/pane":
			if !m.paneCommandsAvailable() {
				m.store.Notice = "Command panes are unavailable in this terminal"
			} else {
				m.store.Notice = "Describe what to run in the pane"
			}
			m.store.NoticeRole = theme.RoleWarning
			return m, nil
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
		case "/login":
			if !m.providerLoginAvailable() {
				label := text.Truncate(text.OneLine(msg.Raw), 32)
				m.store.Notice = "Unknown command " + label + " — type / for available commands"
				m.store.NoticeRole = theme.RoleQuiet
				return m, nil
			}
			if strings.TrimSpace(msg.Args) != "" {
				m.store.Notice = "Use /login without arguments, then choose a provider"
				m.store.NoticeRole = theme.RoleWarning
				return m, nil
			}
			return m, m.executeAction("login")
		case "/details", "/reasoning":
			return m, m.executeAction("details")
		case "/detailed", "/detail":
			return m, m.executeAction("detailed")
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
		if msg.ThreadID.Valid() {
			return m, m.abortCmd(msg.ThreadID)
		}
		return m, nil

	case ToggleHelpMsg:
		m.showHelp = !m.showHelp
		if m.showHelp {
			m.store.Notice = ""
		}
		return m, nil

	// Mouse routing: Band 2 (body) only for wheel scrolling; Band 1/2/3 for clicks.
	case tea.MouseWheelMsg:
		m.selection = paneSelection{}
		if m.overlay.Kind() == OverlayThreadArchive || m.overlay.Kind() == OverlayWorkspaceTrust {
			return m, nil
		}
		mouse := msg.Mouse()
		if mouse.Y < m.lastTopH || mouse.Y >= m.lastTopH+m.lastBodyH {
			return m, nil
		}
		bodyY := mouse.Y - m.lastTopH
		railW := m.visibleRailWidth()
		if railW > 0 && mouse.X < railW {
			if m.rail.IsRenaming() {
				return m, nil
			}
			if mouse.Button == tea.MouseWheelUp || mouse.Button == tea.MouseWheelDown {
				delta := 3
				if mouse.Button == tea.MouseWheelUp {
					delta = -3
				}
				m.rail.ScrollByAt(delta, bodyY)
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
		wheelDelta := 0
		if mouse.Button == tea.MouseWheelUp {
			wheelDelta = -3
		}
		if hist := m.maybeLoadOlderHistory(mouse.Button == tea.MouseWheelUp, wheelDelta); hist != nil {
			return m, tea.Batch(cmd, hist)
		}
		return m, cmd

	case tea.MouseMotionMsg:
		if !m.selection.dragging {
			return m, nil
		}
		mouse := msg.Mouse()
		m.selection.to = m.selection.clamp(mouse.X-m.mainPaneOriginX(), mouse.Y-m.lastTopH)
		return m, nil

	case tea.MouseReleaseMsg:
		if !m.selection.dragging {
			return m, nil
		}
		mouse := msg.Mouse()
		if mouse.Button != tea.MouseLeft && mouse.Button != tea.MouseNone {
			m.selection.dragging = false
			return m, nil
		}
		m.selection.dragging = false
		m.selection.to = m.selection.clamp(mouse.X-m.mainPaneOriginX(), mouse.Y-m.lastTopH)
		if m.selection.from != m.selection.to {
			m.selection.selected = true
			if picked := m.pickedSelection(); strings.TrimSpace(picked) != "" {
				return m, m.copyToClipboard(picked, "", "Copied selection")
			}
			return m, nil
		}
		click := m.selection.from
		clickRev := m.selection.frameRev
		pendingToggle := m.selection.pendingToggle
		m.selection = paneSelection{}
		if m.mainMode == MainThread && !m.overlay.Active() {
			if clickRev == m.threadView.TranscriptRev() {
				if cmd := m.threadView.HandleClick(click.x, click.y, m.store); cmd != nil {
					return m, cmd
				}
			} else if pendingToggle.kind != toggleNone {
				m.threadView.toggleTranscriptRow(pendingToggle)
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
		if m.leaderPending != "" {
			m.leaderPending = ""
		}
		if m.rail.IsRenaming() {
			bodyY := mouse.Y - m.lastTopH
			railW := m.visibleRailWidth()
			if mouse.Y >= m.lastTopH && mouse.Y < m.height && railW > 0 && mouse.X < railW && bodyY == m.rail.renameRowY {
				return m, nil
			}
			m.rail.CancelRename()
			m.store.Notice = ""
		}
		// 1. Band 1 (full-width header) hit-testing.
		if mouse.Y < m.lastTopH {
			for _, hr := range m.headerHits {
				if mouse.Y == hr.y && mouse.X >= hr.startX && mouse.X < hr.endX {
					return m, m.threadView.DispatchHitAction(hr)
				}
			}
			return m, nil
		}
		if mouse.Y >= m.height {
			return m, nil
		}
		// Body clicks use pane-relative coordinates.
		bodyY := mouse.Y - m.lastTopH
		railW := m.visibleRailWidth()
		if railW > 0 && mouse.X < railW {
			intent := m.rail.handleClickIntent(mouse.X, bodyY, railW, m.store)
			return m.dispatchRailIntent(intent)
		}
		var focusCmd tea.Cmd
		if m.focus == FocusRail {
			focusCmd = m.setFocus(FocusComposer)
			if m.layout != LayoutWide {
				return m, focusCmd
			}
		}
		localX := mouse.X - m.mainPaneOriginX()
		if localX < 0 {
			return m, focusCmd
		}
		startDrag := func() {
			if rect, ok := m.selectableRectAt(localX, bodyY); ok {
				c := selCell{x: localX, y: bodyY}
				var tok transcriptToggle
				if m.mainMode == MainThread && !m.overlay.Active() {
					tok = m.threadView.ToggleAt(localX, bodyY)
				}
				m.selection = paneSelection{
					from: c, to: c, dragging: true,
					rect:          rect,
					frameRev:      m.threadView.TranscriptRev(),
					pendingToggle: tok,
				}
			}
		}
		if m.overlay.Active() {
			var cmd tea.Cmd
			m.overlay, cmd = m.overlay.HandleClick(bodyY, m.store, &m.palette)
			if cmd == nil {
				startDrag()
			}
			return m, tea.Batch(focusCmd, cmd)
		}
		if m.mainMode == MainPlansList {
			var cmd tea.Cmd
			m.plansList, cmd = m.plansList.HandleClick(bodyY, m.store)
			return m, tea.Batch(focusCmd, cmd)
		}
		if m.mainMode == MainPlan {
			prevCursor := m.planView.stepCursor
			var cmd tea.Cmd
			m.planView, cmd = m.planView.HandleClick(localX, bodyY, m.store)
			if cmd == nil && m.planView.stepCursor == prevCursor {
				startDrag()
			}
			return m, tea.Batch(focusCmd, cmd)
		}
		if m.mainMode == MainThread {
			if m.threadView.InSlashPopup(bodyY) {
				clickCmd := m.threadView.HandleClick(localX, bodyY, m.store)
				return m, tea.Batch(focusCmd, clickCmd, m.syncFilePicker())
			}
			if _, ok := m.selectableRectAt(localX, bodyY); ok {
				startDrag()
				return m, focusCmd
			}
			clickCmd := m.threadView.HandleClick(localX, bodyY, m.store)
			return m, tea.Batch(focusCmd, clickCmd, m.syncFilePicker())
		}
		startDrag()
		return m, focusCmd

	// Global keyboard handling before delegating to focused child.
	case tea.KeyPressMsg:
		m.selection = paneSelection{}
		if key.Matches(msg, m.cKeys.Quit) {
			// Match v1: close overlays/help or clear non-empty draft before quitting.
			if m.showHelp {
				m.showHelp = false
				return m, tea.Batch(m.syncWorkspaceTrust(), m.syncFilePicker())
			}
			if m.leaderPending != "" {
				m.leaderPending = ""
				m.store.Notice = ""
				return m, nil
			}
			if m.overlay.Active() {
				m.stopCatalogSearch()
				m.overlay.Close()
				return m, tea.Batch(m.syncWorkspaceTrust(), m.syncFilePicker())
			}
			if m.rail.IsRenaming() {
				m.rail.CancelRename()
				m.store.Notice = ""
				return m, nil
			}
			if m.mainMode == MainThread && !m.threadView.ComposerEmpty() {
				m.threadView.ClearComposer()
				m.stopFileRequest()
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
				return m, tea.Batch(m.syncWorkspaceTrust(), m.syncFilePicker())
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
		if m.focus == FocusRail && m.rail.IsRenaming() {
			var intent tea.Msg
			m.rail, intent = m.rail.updateIntent(msg, m.store)
			return m.dispatchRailIntent(intent)
		}
		// Ctrl+X leader chords (preserving existing Hush leader paths).
		if m.leaderPending != "" {
			return m, m.handleLeaderKey(msg)
		}
		if msg.String() == "ctrl+x" {
			m.leaderPending = "ctrl+x"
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
			return m, m.executeAction("new")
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
	if fileCmd := m.syncFilePicker(); fileCmd != nil {
		extra = append(extra, fileCmd)
	}
	scrollingUp := false
	scrollDelta := 0
	if k, ok := msg.(tea.KeyPressMsg); ok {
		switch {
		case key.Matches(k, m.cKeys.ScrollUp):
			scrollingUp = true
			scrollDelta = -max(1, m.threadView.vp.Height())
		case key.Matches(k, m.cKeys.ScrollTop):
			scrollingUp = true
			scrollDelta = -max(1, m.threadView.vp.Height())
		case m.threadView.ComposerEmpty() && key.Matches(k, m.cKeys.PrevTurn):
			scrollingUp = true
			scrollDelta = -3
		}
	}
	if hist := m.maybeLoadOlderHistory(scrollingUp, scrollDelta); hist != nil {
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
		ToggleShowAllWorkspacesMsg,
		ToggleShowAllThreadsMsg,
		ToggleOpenRowMsg,
		ToggleShowAllOpenMsg,
		DismissOpenThreadMsg,
		StartRailRenameMsg,
		SubmitRailRenameMsg,
		CancelRailRenameMsg,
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
	default:
		content = m.renderFrame()
	}
	v := tea.NewView(content)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.ReportFocus = true
	v.WindowTitle = m.windowTitle()
	if m.width >= MinCols && m.height >= MinRows && m.focus == FocusComposer && m.mainMode == MainThread &&
		!m.overlay.Active() && !m.showHelp && m.leaderPending == "" {
		v.Cursor = m.threadView.ComposerCursor(m.store, m.mainPaneOriginX(), m.lastTopH)
	} else if m.width >= MinCols && m.height >= MinRows && m.focus == FocusRail && m.rail.IsRenaming() &&
		!m.overlay.Active() && !m.showHelp && m.leaderPending == "" {
		v.Cursor = m.rail.RenameCursor(m.lastTopH)
	}
	return v
}

// windowTitle formats the terminal/tmux title as "hush ⏎N ◐M" using counts from
// `open` plus any other attention across non-archived threads.
func (m *Model) windowTitle() string {
	input, running, _ := m.store.TotalAttentionCounts()
	var parts []string
	parts = append(parts, "hush")
	if input > 0 {
		parts = append(parts, fmt.Sprintf("⏎%d", input))
	}
	if running > 0 {
		parts = append(parts, fmt.Sprintf("◐%d", running))
	}
	return strings.Join(parts, " ")
}

func (m *Model) notifyOpenTransition(prev map[sdk.ID]AttentionKind) tea.Cmd {
	if !m.opts.NotifyOnAttention || m.focused || os.Getenv("TERM_PROGRAM") == "rex" {
		return nil
	}
	for _, o := range m.store.OpenThreads() {
		if o.Attention != AttentionInput && o.Attention != AttentionUnread {
			continue
		}
		if prev[o.ThreadID] == o.Attention {
			continue
		}
		label := "finished"
		if o.Attention == AttentionInput {
			label = "waiting for input"
		}
		return tea.Raw("\x1b]9;" + text.OneLine(o.Title+" · "+label) + "\x07")
	}
	return nil
}

func (m *Model) snapshotOpenAttention() map[sdk.ID]AttentionKind {
	if !m.opts.NotifyOnAttention || m.focused {
		return nil
	}
	open := m.store.OpenThreads()
	out := make(map[sdk.ID]AttentionKind, len(open))
	for _, o := range open {
		out[o.ThreadID] = o.Attention
	}
	return out
}

func (m *Model) renderTooSmall() string {
	msg := text.Truncate("Terminal too small for Hush", max(1, m.width))
	return m.palette.Ink(theme.RoleQuiet, msg)
}

func (m *Model) renderMainBody(width, height int, layout LayoutMode, focus FocusZone) []string {
	var lines []string
	switch {
	case m.overlay.Kind() == OverlayThreadArchive:
		lines = m.renderThreadArchive(width, height, layout)
	case m.overlay.Kind() == OverlayWorkspaceTrust:
		lines = m.renderWorkspaceTrust(width, height, layout)
	case m.overlay.Active():
		lines = m.overlay.ViewLines(m.store, &m.palette, width, height)
	case m.mainMode == MainPlan:
		lines = m.planView.ViewBodyLines(m.store, &m.palette, width, height, m.now)
	case m.mainMode == MainPlansList:
		lines = m.plansList.ViewBodyLines(m.store, &m.palette, width, height)
	case m.mainMode == MainAgentLog:
		lines = m.agentLog.ViewBodyLines(m.store, &m.palette, width, height, m.now)
	default:
		m.threadView.canRunInPane = m.canRunInPane()
		lines = m.threadView.ViewBodyLines(m.store, &m.palette, focus, m.now, layout, width, height)
	}
	m.lastMainLines = lines
	return lines
}

// renderFrame composes a full-width header above the rail and main pane.
func (m *Model) renderFrame() string {
	topH, bodyH := m.lastTopH, m.lastBodyH
	st := m.palette.V2()
	div := st.RailDividerGlyph
	if m.focus == FocusRail {
		div = st.FocusLeftGlyph
	}

	mainW := m.mainWidth()
	railW := 0
	brand, prefix := "", ""
	if m.layout == LayoutWide {
		railW = m.railWidth()
		brand = m.rail.RenderBrand(m.store, &m.palette, railW, false, m.now)
		if m.mainMode != MainThread {
			prefix = brand + m.palette.PaintChrome(div)
		}
	} else if m.focus == FocusRail && m.mainMode == MainThread {
		if running := m.store.RunningThreadCount(); running > 0 {
			brand = renderBrandActivity(running, m.waveFrame, m.reducedMotion, &m.palette)
		}
	}
	var headerLines []string
	m.headerHits = m.headerHits[:0]
	switch m.mainMode {
	case MainPlan:
		headerLines = []string{prefix + m.planView.RenderHeaderSegment(m.store, &m.palette, mainW)}
	case MainPlansList:
		headerLines = []string{prefix + m.plansList.RenderHeaderSegment(m.store, &m.palette, mainW)}
	case MainAgentLog:
		headerLines = []string{prefix + m.agentLog.RenderHeaderSegment(m.store, &m.palette, mainW, m.now)}
	default:
		var hits []hitRegion
		headerLines, hits = m.threadView.RenderHeaderBand(m.store, &m.palette, m.layout, m.width, railW, brand, div)
		m.headerHits = append(m.headerHits, hits...)
	}
	if len(headerLines) > topH {
		headerLines = headerLines[:topH]
	}
	mainLines := m.renderMainBody(mainW, bodyH, m.layout, m.focus)
	stale := m.selection.selected && m.mainMode == MainThread && !m.overlay.Active() && m.threadView.TranscriptRev() != m.selection.frameRev
	if !stale && m.selection.active() && !(m.layout != LayoutWide && m.focus == FocusRail) {
		mainLines = m.paintSelection(mainLines, mainW)
	}

	var railLines []string
	if m.layout == LayoutWide {
		railLines = m.rail.ViewLines(m.store, &m.palette, railW, bodyH, m.focus == FocusRail, false, m.now)
	} else if m.focus == FocusRail {
		mainLines = m.composeCompactBody(mainLines, bodyH)
	}
	// A styled row can contain many more bytes than terminal cells. Size the
	// frame from the rendered rows, not a guess based on terminal dimensions.
	size := m.height - 1
	for _, lines := range [][]string{headerLines, railLines, mainLines} {
		for _, line := range lines {
			size += len(line)
		}
	}
	if m.layout == LayoutWide {
		size += bodyH * len(div)
	}
	var b strings.Builder
	b.Grow(size)
	for y, row := range headerLines {
		if y > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(row)
	}
	for y := range bodyH {
		b.WriteByte('\n')
		if m.layout == LayoutWide {
			if y < len(railLines) {
				b.WriteString(railLines[y])
			} else {
				b.WriteString(text.Spaces(railW))
			}
			b.WriteString(div)
		}
		if y < len(mainLines) {
			b.WriteString(mainLines[y])
		} else {
			b.WriteString(text.Spaces(mainW))
		}
	}
	if m.showHelp {
		rows := strings.Split(b.String(), "\n")
		return strings.Join(overlayBottom(rows, m.threadView.RenderFullHelp(&m.palette, m.focus, m.width)), "\n")
	}
	if m.leaderPending != "" {
		rows := strings.Split(b.String(), "\n")
		return strings.Join(overlayBottom(rows, m.renderLeaderPanel()), "\n")
	}
	return b.String()
}

func (m *Model) composeCompactBody(mainLines []string, bodyH int) []string {
	if bodyH <= 0 {
		return nil
	}
	if m.focus != FocusRail {
		out := make([]string, bodyH)
		blank := text.Spaces(m.width)
		for y := range bodyH {
			if y < len(mainLines) {
				out[y] = mainLines[y]
			} else {
				out[y] = blank
			}
		}
		return out
	}
	drawerW := min(m.railWidth(), m.width)
	if m.layout == LayoutTiny {
		drawerW = m.width
	}
	railLines := m.rail.ViewLines(m.store, &m.palette, drawerW, bodyH, true, true, m.now)
	if drawerW >= m.width {
		return railLines
	}
	div := m.palette.V2().FocusLeftGlyph
	dimKey := compactDimCacheKey{
		mainRev:  m.threadView.FrameRev(),
		mainMode: m.mainMode,
		overlay:  m.overlay.Kind(),
		width:    m.width,
		height:   bodyH,
		drawerW:  drawerW,
		railH:    bodyH,
		themeRev: m.palette.Revision,
	}
	canCache := m.mainMode == MainThread && !m.overlay.Active()
	if !canCache || !m.dimCacheOK || m.dimCacheKey != dimKey || len(m.dimCacheRows) != bodyH {
		rem := m.width - drawerW - 1
		dimRows := make([]string, bodyH)
		for y := range bodyH {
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
	out := make([]string, bodyH)
	for y := range bodyH {
		out[y] = railLines[y] + div + m.dimCacheRows[y]
	}
	return out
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
