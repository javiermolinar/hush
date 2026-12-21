package v2

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/imgrender"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

const (
	maxDirWatchThreads = 24
	maxWarmThreads     = 16
)

type warmThread struct {
	transcript      *sdk.Transcript
	activeState     *sdk.State
	historyComplete bool
	oldestEntryID   *sdk.ID
	gitDiff         *sdk.GitDiffSummary
	subagents       []sdk.Subagent
	subagentUsage   sdk.Usage
	planActivity    *sdk.PlanActivityRun
	runTaskID       sdk.ID
	runStartedAt    time.Time
	stoppedTaskID   sdk.ID
	stoppedAt       time.Time
}

// AttentionKind classifies thread and workspace urgency in priority order.
type AttentionKind uint8

const (
	AttentionIdle AttentionKind = iota
	AttentionUnread
	AttentionRunning
	AttentionInput
)

// Workspace aggregates threads belonging to one canonical backend workspace.
type Workspace struct {
	ID      string
	Name    string
	CWD     string
	Threads []sdk.ID
}

// ThreadInfo stores directory-level metadata for one thread.
type ThreadInfo struct {
	ID              sdk.ID
	WorkspaceID     string
	WorkspaceName   string
	Title           string
	Status          string
	LastMessageMS   uint64
	RunStartedAt    time.Time
	InputStartedAt  time.Time
	UnreadStartedAt time.Time
	attentionSeq    uint64
	Checkout        *sdk.ThreadCheckout
	Archived        bool
}

// OpenThread represents one row under the virtual `open` workspace row.
// Membership is a per-session working set (only threads selected/opened during
// this client session, plus the current thread), ordered strictly by insertion
// order and never reordered on activity.
type OpenThread struct {
	ThreadID      sdk.ID
	WorkspaceID   string
	WorkspaceName string
	Title         string
	Attention     AttentionKind
	IsCurrent     bool
}

// LiveAgentInfo pairs a subagent row with its parent thread/workspace metadata
// and observed elapsed time so rail, status line, and plan step view stay in sync.
type LiveAgentInfo struct {
	Worker        sdk.Subagent
	ThreadID      sdk.ID
	ThreadTitle   string
	WorkspaceName string
	StartedAt     time.Time
}

// ImageAsset caches one fetched and decoded committed image preview.
type ImageAsset struct {
	Loading       bool
	Decoded       imgrender.Decoded
	Err           string
	KittyID       int
	KittyCols     int
	KittyRows     int
	KittyUploaded bool
}

// RailPlansSummary holds the grouped plan rows rendered inside the rail's PLANS section.
type RailPlansSummary struct {
	ThisRunning    []sdk.PlanSummary
	ThisPartial    []sdk.PlanSummary
	ThisPending    int
	OtherRunning   []sdk.PlanSummary
	OtherOpenCount int
	RunningCount   int
	OpenCount      int
	ClosedCount    int
}

// ContextMeter describes the active thread's context window occupancy.
type ContextMeter struct {
	Known     bool
	Estimated bool
	Used      uint64
	Window    uint64
	Percent   int
}

// Store is the single state container fed by server events and read by all views.
type Store struct {
	Connected     bool
	ConnectErr    string
	StartedAt     time.Time
	Capabilities  map[string]uint64
	LaunchCWD     string
	launchCWDReal string

	Workspaces         []*Workspace
	workspaceByID      map[string]*Workspace
	Threads            map[sdk.ID]*ThreadInfo
	ActiveThreadID     sdk.ID
	FocusedWorkspaceID string
	// ExpandedWorkspaceID tracks which single workspace is expanded in the rail.
	// ExpandedWorkspaceCollapsed remembers an explicit user collapse so background
	// directory refreshes do not re-expand it.
	ExpandedWorkspaceID        string
	ExpandedWorkspaceCollapsed bool
	ShowAllThreadsWorkspace    map[string]bool
	OpenRowExpanded            bool
	ShowAllOpen                bool
	WorkspacesSectionCollapsed bool
	PlansSectionExpanded       bool
	AgentsSectionExpanded      bool
	AutoOpenRunningSections    bool
	StripPlanAlways            bool
	plansAutoOpened            bool
	agentsAutoOpened           bool

	Plans                    []sdk.PlanSummary
	PlansMore                bool
	PlansErr                 error
	ActivePlanID             string
	ActivePlan               *sdk.Plan
	ActivePlanErr            error
	ActivePlanHistory        []sdk.PlanRunRecord
	ActivePlanHistoryNext    sdk.ID
	ActivePlanHistoryLoading bool
	ActivePlanActivity       *sdk.PlanActivityRun

	Subagents         []sdk.Subagent
	SubagentUsage     sdk.Usage
	PlanSubagents     []sdk.Subagent
	PlanSubagentOwner sdk.ID
	SubagentStartedAt map[sdk.ID]time.Time

	Images    map[sdk.ImageRef]*ImageAsset
	ImagesRev uint64

	ActiveState     *sdk.State
	Transcript      *sdk.Transcript
	HistoryLoading  bool
	HistoryComplete bool
	OldestEntryID   *sdk.ID

	GitDiff    *sdk.GitDiffSummary
	GitDiffErr error
	Intro      *sdk.IntroReport
	IntroRev   uint64
	IntroErr   string

	RunTaskID     sdk.ID
	RunStartedAt  time.Time
	StoppedTaskID sdk.ID
	StoppedAt     time.Time

	initialDirLoaded   bool
	lastSeenMS         map[sdk.ID]uint64
	unread             map[sdk.ID]bool
	openThreads        []sdk.ID
	lastViewedAt       map[sdk.ID]time.Time
	openUnread         map[sdk.ID]bool
	attentionFromIntro map[sdk.ID]bool
	SortByAttention    bool
	lastNow            time.Time
	nextAttentionSeq   uint64

	// Single-source-of-truth cache for `open` rows, strip counts, and workspace dots.
	openRev        uint64
	openCacheRev   uint64
	openCache      []OpenThread
	wsAttentionMap map[string]bool
	openCounts     [3]int // [input, running, unread] from `open` rows only
	openCacheValid bool

	Notice     string
	NoticeRole theme.Role

	// Warm thread cache so switching between recent threads in the rail is instant.
	warmThreads map[sdk.ID]*warmThread
	warmOrder   []sdk.ID

	// Cached sorted slice of the active thread's entries (avoids O(N log N)
	// map-iteration + sort inside sdk.Transcript.Entries() on every frame).
	entriesCacheTranscript *sdk.Transcript
	entriesCache           []sdk.Entry
	entriesCacheValid      bool

	// Cached rail plans summary (invalidated on plan/workspace changes).
	plansRev           uint64
	railPlansCachedRev uint64
	railPlansCachedWS  string
	railPlansCachedLen int
	railPlansCached    RailPlansSummary
	railPlansValid     bool
}

func NewStore(launchCWD string) *Store {
	return &Store{
		LaunchCWD:               launchCWD,
		launchCWDReal:           resolveCanonicalPath(launchCWD),
		workspaceByID:           make(map[string]*Workspace),
		Threads:                 make(map[sdk.ID]*ThreadInfo),
		ShowAllThreadsWorkspace: make(map[string]bool),
		OpenRowExpanded:         true,
		lastSeenMS:              make(map[sdk.ID]uint64),
		unread:                  make(map[sdk.ID]bool),
		lastViewedAt:            make(map[sdk.ID]time.Time),
		openUnread:              make(map[sdk.ID]bool),
		attentionFromIntro:      make(map[sdk.ID]bool),
		SubagentStartedAt:       make(map[sdk.ID]time.Time),
		Images:                  make(map[sdk.ImageRef]*ImageAsset),
		warmThreads:             make(map[sdk.ID]*warmThread),
	}
}

func (s *Store) ApplyHello(h sdk.Hello, err error) {
	if err != nil {
		s.Connected = false
		s.ConnectErr = text.OneLine(err.Error())
		return
	}
	s.Connected = true
	s.ConnectErr = ""
	s.Capabilities = h.Capabilities
}

// ApplyDirectory updates workspace groupings and thread metadata from a full listing.
func (s *Store) ApplyDirectory(rows []sdk.ThreadDirectoryRow, workspaces []*sdk.ThreadWorkspace, now time.Time) {
	s.Connected = true
	s.ConnectErr = ""
	if now.IsZero() {
		now = time.Now()
	}

	prevOrder := make(map[string]int, len(s.Workspaces))
	prevCWDOrder := make(map[string]int, len(s.Workspaces))
	for i, ws := range s.Workspaces {
		prevOrder[ws.ID] = i
		if ws.CWD != "" {
			clean := filepath.Clean(ws.CWD)
			if _, exists := prevCWDOrder[clean]; !exists {
				prevCWDOrder[clean] = i
			}
		}
	}

	nextWS := make(map[string]*Workspace)
	seenThreads := make(map[sdk.ID]bool, len(rows))

	for i, row := range rows {
		if row.Archived {
			if info := s.Threads[row.ID]; info != nil {
				info.Archived = true
			}
			continue
		}
		var wsID, wsName, cwd string
		if row.Checkout != nil {
			cwd = row.Checkout.CWD
		}
		if i < len(workspaces) && workspaces[i] != nil && workspaces[i].ID != "" {
			wsID = workspaces[i].ID
			wsName = workspaces[i].Name
		} else if cwd != "" {
			wsID = "dir:" + filepath.Clean(cwd)
			wsName = filepath.Base(filepath.Clean(cwd))
		} else {
			wsID = "unknown"
			wsName = "workspace"
		}
		if wsName == "" {
			wsName = workspaceBaseName(cwd, wsID)
		}

		ws := nextWS[wsID]
		if ws == nil {
			ws = &Workspace{ID: wsID, Name: wsName}
			nextWS[wsID] = ws
		}
		if cwd != "" && (ws.CWD == "" || (row.Checkout != nil && row.Checkout.Kind == "shared")) {
			ws.CWD = cwd
		}

		info := s.Threads[row.ID]
		isNewToStore := info == nil
		prevStatus := ""
		if info == nil {
			info = &ThreadInfo{ID: row.ID}
			s.Threads[row.ID] = info
		} else {
			prevStatus = info.Status
		}
		info.WorkspaceID = wsID
		info.WorkspaceName = wsName
		info.Title = row.Title
		info.Status = row.Status
		info.LastMessageMS = row.LastMessageMS
		info.Checkout = row.Checkout
		info.Archived = row.Archived

		// Seed any newly discovered thread (including later directory pages)
		// without marking historic finished threads as unread.
		s.trackThreadTransition(info, prevStatus, now, !s.initialDirLoaded || isNewToStore)

		ws.Threads = append(ws.Threads, row.ID)
		seenThreads[row.ID] = true
	}
	s.initialDirLoaded = true

	// Ensure a synthetic launch workspace exists if the server has no threads yet
	// or if the launch CWD isn't represented yet.
	if s.LaunchCWD != "" {
		represented := false
		for _, ws := range nextWS {
			if s.workspaceMatchesLaunchCWD(ws) {
				represented = true
				break
			}
		}
		if !represented {
			clean := filepath.Clean(s.LaunchCWD)
			wsID := "dir:" + clean
			nextWS[wsID] = &Workspace{
				ID:   wsID,
				Name: workspaceBaseName(clean, wsID),
				CWD:  clean,
			}
		}
	}

	// Keep the currently active thread even if it hasn't appeared in the directory index yet.
	if s.ActiveThreadID.Valid() && !seenThreads[s.ActiveThreadID] {
		if info := s.Threads[s.ActiveThreadID]; info != nil && !info.Archived && info.WorkspaceID != "" {
			ws := nextWS[info.WorkspaceID]
			if ws == nil {
				ws = &Workspace{ID: info.WorkspaceID, Name: info.WorkspaceName, CWD: s.LaunchCWD}
				if info.Checkout != nil && info.Checkout.CWD != "" {
					ws.CWD = info.Checkout.CWD
				}
				nextWS[info.WorkspaceID] = ws
			}
			ws.Threads = append(ws.Threads, info.ID)
		}
	}

	// Sort threads inside each workspace by recency desc, then numeric ID desc.
	for _, ws := range nextWS {
		slices.SortFunc(ws.Threads, func(a, b sdk.ID) int {
			ta, tb := s.Threads[a], s.Threads[b]
			if ta != nil && tb != nil {
				if c := cmp.Compare(tb.LastMessageMS, ta.LastMessageMS); c != 0 {
					return c
				}
			}
			return cmpIDDesc(a, b)
		})
	}

	// Preserve stable workspace order for already-known workspaces (or sort by
	// attention when SortByAttention is enabled).
	ordered := make([]*Workspace, 0, len(nextWS))
	for _, ws := range nextWS {
		ordered = append(ordered, ws)
	}
	prevIndex := func(ws *Workspace) (int, bool) {
		if idx, ok := prevOrder[ws.ID]; ok {
			return idx, true
		}
		if ws.CWD != "" {
			if idx, ok := prevCWDOrder[filepath.Clean(ws.CWD)]; ok {
				return idx, true
			}
		}
		return 0, false
	}
	slices.SortFunc(ordered, func(a, b *Workspace) int {
		if s.SortByAttention {
			aa, _ := s.WorkspaceAttention(a, now)
			ab, _ := s.WorkspaceAttention(b, now)
			if aa != ab {
				return cmp.Compare(ab, aa)
			}
		}
		ia, oka := prevIndex(a)
		ib, okb := prevIndex(b)
		switch {
		case oka && okb:
			return cmp.Compare(ia, ib)
		case oka:
			return -1
		case okb:
			return 1
		}
		// New workspaces: prefer the one matching LaunchCWD first, then recency.
		aLaunch := s.workspaceMatchesLaunchCWD(a)
		bLaunch := s.workspaceMatchesLaunchCWD(b)
		if aLaunch != bLaunch {
			if aLaunch {
				return -1
			}
			return 1
		}
		return cmp.Compare(s.workspaceLastMS(b), s.workspaceLastMS(a))
	})

	s.Workspaces = ordered
	s.workspaceByID = nextWS

	// Reconcile focused/expanded workspace.
	if s.ActiveThreadID.Valid() {
		if t := s.Threads[s.ActiveThreadID]; t != nil && s.workspaceByID[t.WorkspaceID] != nil {
			s.FocusedWorkspaceID = t.WorkspaceID
		}
	}
	if s.FocusedWorkspaceID == "" || s.workspaceByID[s.FocusedWorkspaceID] == nil {
		if len(s.Workspaces) > 0 {
			s.FocusedWorkspaceID = s.Workspaces[0].ID
		}
	}
	if !s.ExpandedWorkspaceCollapsed && (s.ExpandedWorkspaceID == "" || s.workspaceByID[s.ExpandedWorkspaceID] == nil) {
		s.ExpandedWorkspaceID = s.FocusedWorkspaceID
	}
	if s.ExpandedWorkspaceID != "" && s.workspaceByID[s.ExpandedWorkspaceID] == nil {
		s.ExpandedWorkspaceID = ""
	}
	s.plansRev++
	s.railPlansValid = false
	s.lastNow = now
	s.invalidateOpen()
}

// setThreadArchived changes discoverability, not the current transcript or
// checkout. An unarchived thread is regrouped by the next directory listing.
func (s *Store) setThreadArchived(info *ThreadInfo, archived bool) {
	info.Archived = archived
	if !archived {
		return
	}
	if ws := s.workspaceByID[info.WorkspaceID]; ws != nil {
		ws.Threads = slices.DeleteFunc(ws.Threads, func(id sdk.ID) bool { return id == info.ID })
	}
	s.openThreads = slices.DeleteFunc(s.openThreads, func(id sdk.ID) bool { return id == info.ID })
	delete(s.unread, info.ID)
	delete(s.openUnread, info.ID)
	info.UnreadStartedAt = time.Time{}
	info.RunStartedAt = time.Time{}
	info.InputStartedAt = time.Time{}
	s.invalidateOpen()
}

// ApplyDirectoryWatch merges incremental status/title updates from ext.threadDirectory.get.
// A visible directory refresh is needed when a watched thread is unarchived.
func (s *Store) ApplyDirectoryWatch(report sdk.ThreadDirectoryReport, now time.Time) (unarchived bool) {
	s.Connected = true
	s.ConnectErr = ""
	if now.IsZero() {
		now = time.Now()
	}
	s.lastNow = now
	for _, row := range report.Threads {
		info := s.Threads[row.ID]
		if info == nil {
			// An archived thread opened explicitly by ID is not in the list.
			if row.ID != s.ActiveThreadID {
				continue
			}
			info = &ThreadInfo{ID: row.ID}
			s.Threads[row.ID] = info
		}
		prevStatus := info.Status
		if row.Title != "" {
			info.Title = row.Title
		}
		if row.Status != "" {
			info.Status = row.Status
		}
		if row.LastMessageMS > info.LastMessageMS {
			info.LastMessageMS = row.LastMessageMS
		}
		if row.Checkout != nil {
			info.Checkout = row.Checkout
		}
		unarchived = unarchived || info.Archived && !row.Archived
		s.setThreadArchived(info, row.Archived)
		s.trackThreadTransition(info, prevStatus, now, false)
	}
	if s.SortByAttention {
		s.resortWorkspacesByAttention(now)
	}
	s.invalidateOpen()
	return unarchived
}

func (s *Store) allocAttentionSeq() uint64 {
	s.nextAttentionSeq++
	return s.nextAttentionSeq
}

func (s *Store) invalidateOpen() {
	s.openRev++
	s.openCacheValid = false
}

func (s *Store) trackThreadTransition(info *ThreadInfo, prevStatus string, now time.Time, initialSeed bool) {
	if info == nil {
		return
	}
	isInput := info.Status == "parked" || info.Status == "failed" || s.attentionFromIntro[info.ID]
	if isInput {
		if info.InputStartedAt.IsZero() {
			info.InputStartedAt = now
			info.attentionSeq = s.allocAttentionSeq()
		}
	} else {
		info.InputStartedAt = time.Time{}
	}

	if info.Status == "running" {
		if info.RunStartedAt.IsZero() {
			info.RunStartedAt = now
			info.attentionSeq = s.allocAttentionSeq()
		}
		delete(s.unread, info.ID)
		delete(s.openUnread, info.ID)
		info.UnreadStartedAt = time.Time{}
	} else {
		info.RunStartedAt = time.Time{}
	}

	if initialSeed {
		if info.LastMessageMS > s.lastSeenMS[info.ID] {
			s.lastSeenMS[info.ID] = info.LastMessageMS
		}
		return
	}

	if info.ID == s.ActiveThreadID {
		delete(s.unread, info.ID)
		delete(s.openUnread, info.ID)
		info.UnreadStartedAt = time.Time{}
		if info.LastMessageMS > s.lastSeenMS[info.ID] {
			s.lastSeenMS[info.ID] = info.LastMessageMS
		}
		s.lastViewedAt[info.ID] = now
		return
	}

	// Background thread finished or received a newer completed answer since last seen.
	finishedFromRun := prevStatus == "running" && (info.Status == "done" || info.Status == "idle")
	newerDone := info.Status == "done" && info.LastMessageMS > s.lastSeenMS[info.ID]
	if finishedFromRun || newerDone {
		if !s.unread[info.ID] {
			s.unread[info.ID] = true
			info.UnreadStartedAt = now
			info.attentionSeq = s.allocAttentionSeq()
		}
		// Mark unread for `open` only if the user previously viewed and left
		// this thread in this session; ✓ never refers to pre-selection history.
		if !s.lastViewedAt[info.ID].IsZero() {
			s.openUnread[info.ID] = true
		}
	}
}

func (s *Store) resortWorkspacesByAttention(now time.Time) {
	slices.SortStableFunc(s.Workspaces, func(a, b *Workspace) int {
		aa, _ := s.WorkspaceAttention(a, now)
		ab, _ := s.WorkspaceAttention(b, now)
		return cmp.Compare(ab, aa)
	})
}

// AddCreatedThread inserts a newly created thread into its workspace immediately.
func (s *Store) AddCreatedThread(row sdk.ThreadDirectoryRow, wsID, cwd string) {
	if cwd == "" && row.Checkout != nil {
		cwd = row.Checkout.CWD
	}
	if cwd == "" {
		cwd = s.LaunchCWD
	}
	if wsID == "" || s.workspaceByID[wsID] == nil {
		// Match an existing workspace with the same CWD if possible.
		for _, ws := range s.Workspaces {
			if ws.CWD != "" && cwd != "" && samePath(ws.CWD, cwd) {
				wsID = ws.ID
				break
			}
		}
	}
	ws := s.workspaceByID[wsID]
	if ws == nil {
		if wsID == "" {
			clean := filepath.Clean(cwd)
			wsID = "dir:" + clean
		}
		ws = &Workspace{
			ID:   wsID,
			Name: workspaceBaseName(cwd, wsID),
			CWD:  cwd,
		}
		s.Workspaces = append(s.Workspaces, ws)
		s.workspaceByID[wsID] = ws
	}
	info := &ThreadInfo{
		ID:            row.ID,
		WorkspaceID:   ws.ID,
		WorkspaceName: ws.Name,
		Title:         row.Title,
		Status:        cmp.Or(row.Status, "idle"),
		LastMessageMS: row.LastMessageMS,
		Checkout:      row.Checkout,
	}
	s.Threads[row.ID] = info
	if !slices.Contains(ws.Threads, row.ID) {
		ws.Threads = append([]sdk.ID{row.ID}, ws.Threads...)
	}
	s.plansRev++
	s.railPlansValid = false
	s.invalidateOpen()
}

func (s *Store) saveWarmActiveThread() {
	if !s.ActiveThreadID.Valid() || s.Transcript == nil {
		return
	}
	if s.warmThreads == nil {
		s.warmThreads = make(map[sdk.ID]*warmThread)
	}
	var stateCopy *sdk.State
	if s.ActiveState != nil {
		cp := *s.ActiveState
		stateCopy = &cp
	}
	s.warmThreads[s.ActiveThreadID] = &warmThread{
		transcript:      s.Transcript,
		activeState:     stateCopy,
		historyComplete: s.HistoryComplete,
		oldestEntryID:   s.OldestEntryID,
		gitDiff:         s.GitDiff,
		subagents:       s.Subagents,
		subagentUsage:   s.SubagentUsage,
		planActivity:    s.ActivePlanActivity,
		runTaskID:       s.RunTaskID,
		runStartedAt:    s.RunStartedAt,
		stoppedTaskID:   s.StoppedTaskID,
		stoppedAt:       s.StoppedAt,
	}
	s.warmOrder = slices.DeleteFunc(s.warmOrder, func(id sdk.ID) bool { return id == s.ActiveThreadID })
	s.warmOrder = append(s.warmOrder, s.ActiveThreadID)
	for len(s.warmOrder) > maxWarmThreads {
		evict := s.warmOrder[0]
		s.warmOrder = s.warmOrder[1:]
		delete(s.warmThreads, evict)
	}
}

// AddOpenThread appends id to the per-session `open` working set if not already present.
// Order is preserved as insertion order; never reorders existing entries.
func (s *Store) AddOpenThread(id sdk.ID) {
	if !id.Valid() {
		return
	}
	if info := s.Threads[id]; info != nil && info.Archived {
		return
	}
	if !slices.Contains(s.openThreads, id) {
		s.openThreads = append(s.openThreads, id)
		s.invalidateOpen()
	}
}

// DismissOpenThread removes id from the per-session `open` working set without
// touching the thread itself. Reports whether id was present.
func (s *Store) DismissOpenThread(id sdk.ID) bool {
	if !id.Valid() {
		return false
	}
	idx := slices.Index(s.openThreads, id)
	if idx < 0 {
		return false
	}
	s.openThreads = slices.Delete(s.openThreads, idx, idx+1)
	s.invalidateOpen()
	return true
}

// SetActiveThread switches the viewed thread, records it in `open`, and expands
// its workspace, restoring a warm cached transcript when available so switches paint on Frame 1.
func (s *Store) SetActiveThread(id sdk.ID) {
	now := s.lastNow
	if now.IsZero() {
		now = time.Now()
	}
	// Record last-viewed time when leaving the previously focused thread.
	if s.ActiveThreadID.Valid() && s.ActiveThreadID != id {
		prev := s.ActiveThreadID
		s.lastViewedAt[prev] = now
		delete(s.unread, prev)
		delete(s.openUnread, prev)
		if prevInfo := s.Threads[prev]; prevInfo != nil {
			prevInfo.UnreadStartedAt = time.Time{}
			if prevInfo.LastMessageMS > s.lastSeenMS[prev] {
				s.lastSeenMS[prev] = prevInfo.LastMessageMS
			}
		}
	}
	if id == s.ActiveThreadID && s.Transcript != nil {
		if id.Valid() {
			s.AddOpenThread(id)
			delete(s.unread, id)
			delete(s.openUnread, id)
			s.lastViewedAt[id] = now
		}
		return
	}
	s.saveWarmActiveThread()
	s.ActiveThreadID = id
	s.GitDiffErr = nil
	s.HistoryLoading = false

	if id.Valid() {
		if warm := s.warmThreads[id]; warm != nil && warm.transcript != nil {
			s.Transcript = warm.transcript
			s.ActiveState = warm.activeState
			s.HistoryComplete = warm.historyComplete
			s.OldestEntryID = warm.oldestEntryID
			s.GitDiff = warm.gitDiff
			s.Subagents = warm.subagents
			s.SubagentUsage = warm.subagentUsage
			s.ActivePlanActivity = warm.planActivity
			s.RunTaskID = warm.runTaskID
			s.RunStartedAt = warm.runStartedAt
			s.StoppedTaskID = warm.stoppedTaskID
			s.StoppedAt = warm.stoppedAt
		} else {
			s.Transcript = sdk.NewTranscript(id)
			s.ActiveState = nil
			s.GitDiff = nil
			s.Subagents = nil
			s.SubagentUsage = sdk.Usage{}
			s.ActivePlanActivity = nil
			s.RunTaskID = ""
			s.RunStartedAt = time.Time{}
			s.StoppedTaskID = ""
			s.StoppedAt = time.Time{}
			s.HistoryComplete = false
			s.OldestEntryID = nil
		}
		s.AddOpenThread(id)
		delete(s.unread, id)
		delete(s.openUnread, id)
		s.lastViewedAt[id] = now
		if info := s.Threads[id]; info != nil {
			info.UnreadStartedAt = time.Time{}
			if info.LastMessageMS > s.lastSeenMS[id] {
				s.lastSeenMS[id] = info.LastMessageMS
			}
			if info.WorkspaceID != "" {
				s.FocusedWorkspaceID = info.WorkspaceID
				s.ExpandedWorkspaceID = info.WorkspaceID
				s.ExpandedWorkspaceCollapsed = false
			}
		}
	} else {
		s.Transcript = nil
		s.ActiveState = nil
		s.GitDiff = nil
		s.Subagents = nil
		s.SubagentUsage = sdk.Usage{}
		s.ActivePlanActivity = nil
		s.RunTaskID = ""
		s.RunStartedAt = time.Time{}
		s.StoppedTaskID = ""
		s.StoppedAt = time.Time{}
		s.HistoryComplete = false
		s.OldestEntryID = nil
	}
	s.entriesCacheValid = false
	s.railPlansValid = false
	s.invalidateOpen()
}

// ApplySnapshot updates the active thread's live state and merges its transcript window.
// It reports whether any rail-visible metadata (status, unread, checkout) changed.
func (s *Store) ApplySnapshot(snap sdk.Snapshot, now time.Time) bool {
	if snap.State.Thread.ID != s.ActiveThreadID {
		return false
	}
	wasConnected := s.Connected
	s.Connected = true
	s.ConnectErr = ""
	st := snap.State
	s.ActiveState = &st

	if s.Transcript == nil {
		s.Transcript = sdk.NewTranscript(s.ActiveThreadID)
	}
	_ = s.Transcript.MergeWindow(snap)
	s.entriesCacheValid = false
	if len(st.Window.Entries) > 0 {
		first := st.Window.Entries[0].ID
		if s.OldestEntryID == nil || cmpIDAsc(first, *s.OldestEntryID) < 0 {
			cp := first
			s.OldestEntryID = &cp
		}
		if st.Window.BeforeEntryID == nil {
			s.HistoryComplete = true
		}
	} else if st.Window.BeforeEntryID == nil {
		s.HistoryComplete = true
	}

	if !now.IsZero() {
		s.lastNow = now
	}
	if st.Run != nil {
		if s.RunTaskID != st.Run.TaskID || s.RunStartedAt.IsZero() {
			s.RunTaskID = st.Run.TaskID
			if info := s.Threads[s.ActiveThreadID]; info != nil && !info.RunStartedAt.IsZero() {
				s.RunStartedAt = info.RunStartedAt
			} else {
				s.RunStartedAt = now
			}
		}
	} else {
		s.RunTaskID = ""
		s.RunStartedAt = time.Time{}
	}

	if st.Failure != nil && st.Failure.Reason == "aborted" {
		if s.StoppedTaskID != st.Failure.TaskID || s.StoppedAt.IsZero() {
			s.StoppedTaskID = st.Failure.TaskID
			s.StoppedAt = now
		}
	} else {
		s.StoppedTaskID = ""
		s.StoppedAt = time.Time{}
	}

	railChanged := !wasConnected
	if info := s.Threads[s.ActiveThreadID]; info != nil {
		prevStatus := info.Status
		switch {
		case st.Run != nil || len(st.Compactions) > 0:
			info.Status = "running"
			if info.RunStartedAt.IsZero() {
				if !s.RunStartedAt.IsZero() {
					info.RunStartedAt = s.RunStartedAt
				} else {
					info.RunStartedAt = now
				}
				info.attentionSeq = s.allocAttentionSeq()
			}
			info.InputStartedAt = time.Time{}
		case st.Failure != nil && st.Failure.Reason == "aborted":
			info.Status = "stopped"
			info.RunStartedAt = time.Time{}
			info.InputStartedAt = time.Time{}
		case st.Failure != nil && st.Failure.Reason != "reset" && st.Failure.Reason != "nothing_to_answer":
			info.Status = "failed"
			info.RunStartedAt = time.Time{}
			if info.InputStartedAt.IsZero() {
				info.InputStartedAt = now
				info.attentionSeq = s.allocAttentionSeq()
			}
		case len(st.Window.Entries) > 0 && info.Status == "running":
			info.Status = "done"
			info.RunStartedAt = time.Time{}
			info.InputStartedAt = time.Time{}
		}
		if info.Status != prevStatus {
			railChanged = true
		}
		if s.unread[info.ID] || s.openUnread[info.ID] {
			delete(s.unread, info.ID)
			delete(s.openUnread, info.ID)
			info.UnreadStartedAt = time.Time{}
			railChanged = true
		}
		if st.Agent.CWD != "" && (info.Checkout == nil || info.Checkout.CWD == "") {
			info.Checkout = &sdk.ThreadCheckout{Kind: "shared", CWD: st.Agent.CWD}
			railChanged = true
		}
	}
	if railChanged {
		s.invalidateOpen()
	}
	return railChanged
}

// ApplyHistory merges an older history page into the active thread's transcript.
func (s *Store) ApplyHistory(threadID sdk.ID, page sdk.HistoryPage) {
	if threadID != s.ActiveThreadID || s.Transcript == nil {
		return
	}
	s.HistoryLoading = false
	if len(page.Entries) == 0 {
		s.HistoryComplete = true
		return
	}
	// Merge via synthetic snapshot so Transcript's dedupe and sort apply.
	_ = s.Transcript.MergeWindow(sdk.Snapshot{
		State: sdk.State{
			Thread: sdk.Thread{ID: threadID},
			Window: sdk.TranscriptWindow{Entries: page.Entries},
		},
	})
	s.entriesCacheValid = false
	first := page.Entries[0].ID
	if s.OldestEntryID == nil || cmpIDAsc(first, *s.OldestEntryID) < 0 {
		cp := first
		s.OldestEntryID = &cp
	}
	if page.NextCursor == nil {
		s.HistoryComplete = true
	}
}

// ApplyIntro updates runtime uptime, model/thinking fallbacks, and context sizing.
func (s *Store) ApplyIntro(report sdk.IntroReport) {
	s.Connected = true
	s.ConnectErr = ""
	s.IntroErr = ""
	s.IntroRev++
	cp := report
	s.Intro = &cp
	if report.StartedAtMS > 0 {
		s.StartedAt = time.UnixMilli(report.StartedAtMS)
	}
	if report.Thread != nil && report.Thread.ID.Valid() && report.Thread.Title != "" {
		if info := s.Threads[report.Thread.ID]; info != nil {
			info.Title = report.Thread.Title
		}
	}
	clear(s.attentionFromIntro)
	now := s.lastNow
	if now.IsZero() {
		now = time.Now()
	}
	for _, row := range report.Attention {
		if row.ThreadID.Valid() {
			s.attentionFromIntro[row.ThreadID] = true
			if info := s.Threads[row.ThreadID]; info != nil && info.InputStartedAt.IsZero() {
				info.InputStartedAt = now
				info.attentionSeq = s.allocAttentionSeq()
			}
		}
	}
	for id, info := range s.Threads {
		if info != nil && !info.InputStartedAt.IsZero() && info.Status != "parked" && info.Status != "failed" && !s.attentionFromIntro[id] {
			info.InputStartedAt = time.Time{}
		}
	}
	s.invalidateOpen()
}

// ApplyIntroErr records a transient intro watch diagnostic without clearing the
// last observed intro snapshot.
func (s *Store) ApplyIntroErr(err error) {
	s.IntroRev++
	if err == nil {
		s.IntroErr = ""
		return
	}
	s.IntroErr = text.OneLine(err.Error())
}

// ApplyGitDiff updates the focused checkout's changed file summary.
func (s *Store) ApplyGitDiff(update sdk.GitDiffUpdate) {
	if update.Err != nil {
		s.GitDiffErr = update.Err
		if update.Revision != "" {
			s.GitDiff = nil
		}
		return
	}
	cp := update.Summary
	s.GitDiff = &cp
	s.GitDiffErr = nil
}

// WatchableThreadIDs returns up to 24 thread IDs prioritizing the active thread,
// all `open` working-set threads, expanded workspace threads, and most recent
// threads across other workspaces.
func (s *Store) WatchableThreadIDs() []sdk.ID {
	out := make([]sdk.ID, 0, maxDirWatchThreads)
	seen := make(map[sdk.ID]bool, maxDirWatchThreads)
	add := func(id sdk.ID) {
		if !id.Valid() || seen[id] || len(out) >= maxDirWatchThreads {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	add(s.ActiveThreadID)
	for _, o := range s.OpenThreads() {
		add(o.ThreadID)
	}
	if ws := s.workspaceByID[s.ExpandedWorkspaceID]; ws != nil {
		for _, id := range ws.Threads {
			add(id)
		}
	}
	for _, ws := range s.Workspaces {
		for _, id := range ws.Threads {
			add(id)
		}
	}
	return out
}

func (s *Store) Entries() []sdk.Entry {
	if s.Transcript == nil {
		return nil
	}
	if !s.entriesCacheValid || s.entriesCacheTranscript != s.Transcript {
		s.entriesCache = s.Transcript.Entries()
		s.entriesCacheTranscript = s.Transcript
		s.entriesCacheValid = true
	}
	return s.entriesCache
}

func (s *Store) IsRunning() bool {
	if s.ActiveState != nil {
		if s.ActiveState.Run != nil || len(s.ActiveState.Compactions) > 0 {
			return true
		}
	}
	if info := s.Threads[s.ActiveThreadID]; info != nil && info.Status == "running" {
		return true
	}
	return false
}

// HasRunningAgent reports whether the active thread, any of its subagents, or
// any thread in this session's `open` working set is currently running.
func (s *Store) HasRunningAgent() bool {
	if s.IsRunning() || s.LiveSubagentCount() > 0 {
		return true
	}
	_, running, _ := s.AttentionCounts()
	return running > 0
}

func (s *Store) ActiveThreadArchived() bool {
	info := s.Threads[s.ActiveThreadID]
	return info != nil && info.Archived
}

func (s *Store) ActiveThreadTitle() string {
	if !s.ActiveThreadID.Valid() {
		return "New thread"
	}
	if info := s.Threads[s.ActiveThreadID]; info != nil && info.Title != "" {
		return text.OneLine(info.Title)
	}
	return "thread #" + string(s.ActiveThreadID)
}

func (s *Store) ActiveWorkspaceName() string {
	if ws := s.workspaceByID[s.FocusedWorkspaceID]; ws != nil && ws.Name != "" {
		return text.OneLine(ws.Name)
	}
	if s.LaunchCWD != "" {
		return filepath.Base(filepath.Clean(s.LaunchCWD))
	}
	return ""
}

func (s *Store) ActiveBranchName() string {
	if s.GitDiff != nil && s.GitDiff.Branch != "" {
		return text.OneLine(s.GitDiff.Branch)
	}
	if info := s.Threads[s.ActiveThreadID]; info != nil && info.Checkout != nil && info.Checkout.Branch != "" {
		return text.OneLine(info.Checkout.Branch)
	}
	return ""
}

func (s *Store) ActiveModelLabel() string {
	var model *sdk.Model
	var thinking string
	if s.ActiveState != nil {
		model = s.ActiveState.Agent.Model
		thinking = s.ActiveState.Agent.ThinkingLevel
	}
	if model == nil && s.Intro != nil {
		model = s.Intro.Model
	}
	if thinking == "" && s.Intro != nil {
		thinking = s.Intro.Thinking
	}
	if model == nil || model.ModelID == "" {
		return thinking
	}
	if thinking != "" && thinking != "off" {
		return model.ModelID + " " + thinking
	}
	return model.ModelID
}

func (s *Store) ChangedFileCount() int {
	if s.GitDiff == nil {
		return 0
	}
	return len(s.GitDiff.Files)
}

func (s *Store) DiffLineTotals() (files int, added int64, removed int64) {
	if s.GitDiff == nil {
		return 0, 0, 0
	}
	files = len(s.GitDiff.Files)
	for _, f := range s.GitDiff.Files {
		if f.Added != nil {
			added += *f.Added
		}
		if f.Removed != nil {
			removed += *f.Removed
		}
	}
	return files, added, removed
}

func (s *Store) ContextUsage() ContextMeter {
	if s.Intro == nil || s.Intro.Context == nil || s.Intro.Context.Window == 0 {
		return ContextMeter{}
	}
	ctx := s.Intro.Context
	var used uint64
	estimated := false
	if ctx.ReportedTokens != nil {
		used = *ctx.ReportedTokens
	} else {
		used = ctx.RenderedBytes / 4
		estimated = true
	}
	pct := int((used * 100) / ctx.Window)
	pct = max(0, min(100, pct))
	return ContextMeter{
		Known:     true,
		Estimated: estimated,
		Used:      used,
		Window:    ctx.Window,
		Percent:   pct,
	}
}

func (s *Store) SpendUsage() sdk.Usage {
	var u sdk.Usage
	if s.ActiveState != nil {
		u = s.ActiveState.Usage
	}
	u.InputTokens += s.SubagentUsage.InputTokens
	u.OutputTokens += s.SubagentUsage.OutputTokens
	u.CacheReadTokens += s.SubagentUsage.CacheReadTokens
	u.CacheWriteTokens += s.SubagentUsage.CacheWriteTokens
	u.TotalTokens += s.SubagentUsage.TotalTokens
	u.CostUSD += s.SubagentUsage.CostUSD
	return u
}

// ApplyPlans updates the store-wide plan catalog from ext.plan.list.
func (s *Store) ApplyPlans(update sdk.PlanListUpdate) {
	if update.Err != nil {
		s.PlansErr = update.Err
		return
	}
	s.Plans = slices.Clone(update.Plans)
	s.PlansMore = update.More
	s.PlansErr = nil
	s.plansRev++
	s.railPlansValid = false
	if s.AutoOpenRunningSections && !s.plansAutoOpened {
		for _, p := range s.Plans {
			if !p.Closed && p.Done < p.Total && p.Running {
				s.PlansSectionExpanded = true
				s.plansAutoOpened = true
				break
			}
		}
	}
}

// ApplyPlanDetail updates the currently viewed plan document from ext.plan.get.
func (s *Store) ApplyPlanDetail(planID string, update sdk.PlanUpdate) {
	if planID != s.ActivePlanID {
		return
	}
	if update.Err != nil {
		s.ActivePlanErr = update.Err
		return
	}
	cp := update.Snapshot.Plan
	s.ActivePlan = &cp
	s.ActivePlanErr = nil
}

// ApplyPlanHistory updates run history pages for the currently viewed plan.
func (s *Store) ApplyPlanHistory(planID string, before sdk.ID, page sdk.PlanHistoryPage) {
	if planID != s.ActivePlanID {
		return
	}
	s.ActivePlanHistoryLoading = false
	if before == "" {
		s.ActivePlanHistory = slices.Clone(page.Runs)
	} else {
		s.ActivePlanHistory = append(s.ActivePlanHistory, page.Runs...)
	}
	s.ActivePlanHistoryNext = page.Next
}

// ApplyPlanActivity updates the active thread's latest/running plan run strip.
func (s *Store) ApplyPlanActivity(threadID sdk.ID, update sdk.PlanActivityUpdate) {
	if threadID != s.ActiveThreadID {
		return
	}
	if update.Err != nil {
		return
	}
	s.ActivePlanActivity = update.Run
}

// ApplySubagents updates the active thread's subagent roster and cumulative spend.
func (s *Store) ApplySubagents(threadID sdk.ID, update sdk.SubagentUpdate, now time.Time) {
	if threadID != s.ActiveThreadID {
		return
	}
	if update.Err != nil {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	s.Subagents = slices.Clone(update.Workers)
	s.SubagentUsage = update.Usage
	s.trackSubagentStarts(update.Workers, now)
	if s.AutoOpenRunningSections && !s.agentsAutoOpened && s.LiveSubagentCount() > 0 {
		s.AgentsSectionExpanded = true
		s.agentsAutoOpened = true
	}
}

// ApplyPlanSubagents updates the subagent roster for an active plan run's thread.
func (s *Store) ApplyPlanSubagents(threadID sdk.ID, update sdk.SubagentUpdate, now time.Time) {
	if threadID != s.PlanSubagentOwner || update.Err != nil {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	s.PlanSubagents = slices.Clone(update.Workers)
	s.trackSubagentStarts(update.Workers, now)
}

func (s *Store) trackSubagentStarts(workers []sdk.Subagent, now time.Time) {
	for _, w := range workers {
		if w.Active() {
			if _, ok := s.SubagentStartedAt[w.ID]; !ok {
				s.SubagentStartedAt[w.ID] = now
			}
		}
	}
}

// ActiveThreadCWD returns the active thread's own checkout directory (for
// example a managed worktree), falling back to the focused workspace CWD.
func (s *Store) ActiveThreadCWD() string {
	if s.ActiveState != nil && s.ActiveState.Agent.CWD != "" {
		return s.ActiveState.Agent.CWD
	}
	if info := s.Threads[s.ActiveThreadID]; info != nil && info.Checkout != nil && info.Checkout.CWD != "" {
		return info.Checkout.CWD
	}
	return s.FocusedWorkspaceCWD()
}

// FocusedWorkspaceCWD returns the canonical directory for the focused workspace.
func (s *Store) FocusedWorkspaceCWD() string {
	if ws := s.workspaceByID[s.FocusedWorkspaceID]; ws != nil && ws.CWD != "" {
		return ws.CWD
	}
	if s.ActiveState != nil && s.ActiveState.Agent.CWD != "" {
		return s.ActiveState.Agent.CWD
	}
	return s.LaunchCWD
}

// PlanMatchesFocusedWorkspace reports whether planWorkspace belongs to the focused workspace.
func (s *Store) PlanMatchesFocusedWorkspace(planWorkspace string) bool {
	if planWorkspace == "" {
		return false
	}
	cleanPlan := filepath.Clean(planWorkspace)
	if cwd := s.FocusedWorkspaceCWD(); cwd != "" && samePath(cleanPlan, cwd) {
		return true
	}
	if ws := s.workspaceByID[s.FocusedWorkspaceID]; ws != nil {
		for _, id := range ws.Threads {
			if info := s.Threads[id]; info != nil && info.Checkout != nil && info.Checkout.CWD != "" {
				if samePath(cleanPlan, info.Checkout.CWD) {
					return true
				}
			}
		}
	}
	return false
}

// PlanWorkspaceLabel returns a short display name for a plan's workspace path.
func (s *Store) PlanWorkspaceLabel(planWorkspace string) string {
	if planWorkspace == "" {
		return ""
	}
	clean := filepath.Clean(planWorkspace)
	for _, ws := range s.Workspaces {
		if ws.CWD != "" && samePath(ws.CWD, clean) {
			return ws.Name
		}
		for _, id := range ws.Threads {
			if info := s.Threads[id]; info != nil && info.Checkout != nil && info.Checkout.CWD != "" && samePath(info.Checkout.CWD, clean) {
				return ws.Name
			}
		}
	}
	return workspaceBaseName(clean, "workspace")
}

// RailPlans computes the exact groupings and counts for the rail's PLANS section.
// Closed and Complete (done == total) plans never appear in the open rail rows.
func (s *Store) RailPlans() RailPlansSummary {
	if s.railPlansValid &&
		s.railPlansCachedRev == s.plansRev &&
		s.railPlansCachedWS == s.FocusedWorkspaceID &&
		s.railPlansCachedLen == len(s.Plans) {
		return s.railPlansCached
	}
	var out RailPlansSummary
	for _, p := range s.Plans {
		if p.Closed {
			out.ClosedCount++
			continue
		}
		if p.Total > 0 && p.Done >= p.Total {
			continue // Complete plans never show in the rail.
		}
		out.OpenCount++
		if p.Running {
			out.RunningCount++
		}
		if s.PlanMatchesFocusedWorkspace(p.Workspace) {
			switch {
			case p.Running:
				out.ThisRunning = append(out.ThisRunning, p)
			case p.Done > 0:
				out.ThisPartial = append(out.ThisPartial, p)
			default:
				out.ThisPending++
			}
		} else if p.Running {
			out.OtherRunning = append(out.OtherRunning, p)
		} else {
			out.OtherOpenCount++
		}
	}
	s.railPlansCached = out
	s.railPlansCachedRev = s.plansRev
	s.railPlansCachedWS = s.FocusedWorkspaceID
	s.railPlansCachedLen = len(s.Plans)
	s.railPlansValid = true
	return out
}

// StripPlan returns the plan to display on line 2 of the narrow strip.
// By default it returns a running plan (focused workspace first, then other
// workspaces). When StripPlanAlways is true, it falls back to the top open
// plan of the focused workspace even while idle.
func (s *Store) StripPlan() (*sdk.PlanSummary, bool) {
	rp := s.RailPlans()
	if len(rp.ThisRunning) > 0 {
		p := rp.ThisRunning[0]
		return &p, true
	}
	if len(rp.OtherRunning) > 0 {
		p := rp.OtherRunning[0]
		return &p, true
	}
	if s.StripPlanAlways {
		if len(rp.ThisPartial) > 0 {
			p := rp.ThisPartial[0]
			return &p, false
		}
		for _, p := range s.Plans {
			if !p.Closed && p.Done < p.Total && s.PlanMatchesFocusedWorkspace(p.Workspace) {
				cp := p
				return &cp, false
			}
		}
	}
	return nil, false
}

// LiveSubagents returns active workers (from active thread and active plan run,
// deduplicated by worker ID) with workspace, thread, and elapsed metadata.
func (s *Store) LiveSubagents() []LiveAgentInfo {
	seen := make(map[sdk.ID]bool)
	var out []LiveAgentInfo
	appendWorkers := func(threadID sdk.ID, workers []sdk.Subagent) {
		wsName, thTitle := s.threadContextLabels(threadID)
		for _, w := range workers {
			if !w.Active() || seen[w.ID] {
				continue
			}
			seen[w.ID] = true
			out = append(out, LiveAgentInfo{
				Worker:        w,
				ThreadID:      threadID,
				ThreadTitle:   thTitle,
				WorkspaceName: wsName,
				StartedAt:     s.SubagentStartedAt[w.ID],
			})
		}
	}
	appendWorkers(s.ActiveThreadID, s.Subagents)
	if s.PlanSubagentOwner.Valid() && s.PlanSubagentOwner != s.ActiveThreadID {
		appendWorkers(s.PlanSubagentOwner, s.PlanSubagents)
	}
	return out
}

// AllKnownSubagents returns active workers first, then retained recent workers
// from the active thread so the AGENTS section stays informative when opened.
func (s *Store) AllKnownSubagents() []LiveAgentInfo {
	out := s.LiveSubagents()
	seen := make(map[sdk.ID]bool, len(out))
	for _, a := range out {
		seen[a.Worker.ID] = true
	}
	wsName, thTitle := s.threadContextLabels(s.ActiveThreadID)
	for _, w := range s.Subagents {
		if seen[w.ID] {
			continue
		}
		seen[w.ID] = true
		out = append(out, LiveAgentInfo{
			Worker:        w,
			ThreadID:      s.ActiveThreadID,
			ThreadTitle:   thTitle,
			WorkspaceName: wsName,
			StartedAt:     s.SubagentStartedAt[w.ID],
		})
	}
	return out
}

// LiveSubagentCount returns the exact count of currently active subagents
// without allocating intermediate slices or maps in the common case.
// Both the rail AGENTS header and the status line read this single method.
func (s *Store) LiveSubagentCount() int {
	n := 0
	for _, w := range s.Subagents {
		if w.Active() {
			n++
		}
	}
	if !s.PlanSubagentOwner.Valid() || s.PlanSubagentOwner == s.ActiveThreadID || len(s.PlanSubagents) == 0 {
		return n
	}
	for _, w := range s.PlanSubagents {
		if !w.Active() {
			continue
		}
		dup := false
		for _, aw := range s.Subagents {
			if aw.Active() && aw.ID == w.ID {
				dup = true
				break
			}
		}
		if !dup {
			n++
		}
	}
	return n
}

// FindSubagent looks up a worker by ID across active thread and plan run rosters.
func (s *Store) FindSubagent(id sdk.ID) (LiveAgentInfo, bool) {
	for _, a := range s.AllKnownSubagents() {
		if a.Worker.ID == id {
			return a, true
		}
	}
	if s.PlanSubagentOwner.Valid() {
		wsName, thTitle := s.threadContextLabels(s.PlanSubagentOwner)
		for _, w := range s.PlanSubagents {
			if w.ID == id {
				return LiveAgentInfo{
					Worker:        w,
					ThreadID:      s.PlanSubagentOwner,
					ThreadTitle:   thTitle,
					WorkspaceName: wsName,
					StartedAt:     s.SubagentStartedAt[w.ID],
				}, true
			}
		}
	}
	return LiveAgentInfo{}, false
}

// PlanWorkers returns the worker roster for the active plan's running thread.
func (s *Store) PlanWorkers(run *sdk.PlanActiveRun) []sdk.Subagent {
	if run == nil {
		return nil
	}
	if run.ThreadID == s.ActiveThreadID {
		return s.Subagents
	}
	if run.ThreadID == s.PlanSubagentOwner {
		return s.PlanSubagents
	}
	return nil
}

func (s *Store) threadContextLabels(id sdk.ID) (wsName, thTitle string) {
	if info := s.Threads[id]; info != nil {
		wsName = info.WorkspaceName
		thTitle = ThreadDisplayTitle(info)
		return wsName, thTitle
	}
	wsName = s.ActiveWorkspaceName()
	if id.Valid() {
		thTitle = "#" + string(id)
	}
	return wsName, thTitle
}

func (s *Store) WorkspaceByID(id string) *Workspace {
	return s.workspaceByID[id]
}

func (s *Store) WorkspaceHasRunning(ws *Workspace) bool {
	if ws == nil {
		return false
	}
	for _, id := range ws.Threads {
		if t := s.Threads[id]; t != nil && t.Status == "running" {
			return true
		}
	}
	return false
}

// ThreadAttention returns the derived attention state for one thread.
func (s *Store) ThreadAttention(id sdk.ID) AttentionKind {
	info := s.Threads[id]
	if info == nil {
		return AttentionIdle
	}
	if info.Status == "parked" || info.Status == "failed" || s.attentionFromIntro[id] {
		return AttentionInput
	}
	if info.Status == "running" {
		return AttentionRunning
	}
	if s.unread[id] {
		return AttentionUnread
	}
	return AttentionIdle
}

// ThreadElapsed returns observed elapsed run duration for a running thread.
func (s *Store) ThreadElapsed(id sdk.ID, now time.Time) time.Duration {
	if id == s.ActiveThreadID && !s.RunStartedAt.IsZero() {
		return max(0, now.Sub(s.RunStartedAt))
	}
	if info := s.Threads[id]; info != nil && !info.RunStartedAt.IsZero() {
		return max(0, now.Sub(info.RunStartedAt))
	}
	return 0
}

// ThreadAttentionElapsed returns observed elapsed duration for a running (◐)
// or waiting-for-input (⏎) thread.
func (s *Store) ThreadAttentionElapsed(id sdk.ID, att AttentionKind, now time.Time) time.Duration {
	switch att {
	case AttentionRunning:
		return s.ThreadElapsed(id, now)
	case AttentionInput:
		if info := s.Threads[id]; info != nil && !info.InputStartedAt.IsZero() {
			return max(0, now.Sub(info.InputStartedAt))
		}
	}
	return 0
}

// ThreadOpenAttention returns the CURRENT state glyph for a thread inside `open`:
// ⏎ waiting, ◐ running, ✓ finished since user last viewed it in this session,
// or AttentionIdle (no glyph).
func (s *Store) ThreadOpenAttention(id sdk.ID) AttentionKind {
	info := s.Threads[id]
	if info == nil {
		return AttentionIdle
	}
	if info.Status == "parked" || info.Status == "failed" || s.attentionFromIntro[id] {
		return AttentionInput
	}
	if info.Status == "running" {
		return AttentionRunning
	}
	if s.openUnread[id] {
		return AttentionUnread
	}
	return AttentionIdle
}

func (s *Store) ensureOpenCache() {
	if s.openCacheValid && s.openCacheRev == s.openRev {
		return
	}
	list := make([]OpenThread, 0, len(s.openThreads))
	var counts [3]int

	for _, id := range s.openThreads {
		info := s.Threads[id]
		if info != nil && info.Archived {
			continue
		}
		att := s.ThreadOpenAttention(id)
		switch att {
		case AttentionInput:
			counts[0]++
		case AttentionRunning:
			counts[1]++
		case AttentionUnread:
			counts[2]++
		}
		var wsID, wsName, title string
		if info != nil {
			wsID = info.WorkspaceID
			wsName = info.WorkspaceName
			if wsName == "" && wsID != "" {
				if ws := s.workspaceByID[wsID]; ws != nil {
					wsName = ws.Name
				}
			}
			title = ThreadDisplayTitle(info)
		} else {
			wsName = s.ActiveWorkspaceName()
			title = "thread #" + string(id)
		}
		list = append(list, OpenThread{
			ThreadID:      id,
			WorkspaceID:   wsID,
			WorkspaceName: wsName,
			Title:         title,
			Attention:     att,
			IsCurrent:     id == s.ActiveThreadID,
		})
	}

	// Workspace dim dots reflect ANY running, waiting, or finished-unread thread
	// in that workspace, whether or not the thread is in `open`.
	wsMap := make(map[string]bool)
	for _, ws := range s.Workspaces {
		for _, id := range ws.Threads {
			if info := s.Threads[id]; info != nil && info.Archived {
				continue
			}
			if s.ThreadAttention(id) != AttentionIdle {
				wsMap[ws.ID] = true
				break
			}
		}
	}

	s.openCache = list
	s.wsAttentionMap = wsMap
	s.openCounts = counts
	s.openCacheRev = s.openRev
	s.openCacheValid = true
}

// OpenThreads returns the per-session working set under the virtual `open`
// workspace row in strict insertion order (never reordered on activity).
func (s *Store) OpenThreads() []OpenThread {
	s.ensureOpenCache()
	return s.openCache
}

// WorkspaceHasAttention reports whether wsID has ANY thread that is running,
// waiting, or finished-unread, whether or not it is in `open`.
func (s *Store) WorkspaceHasAttention(wsID string) bool {
	if wsID == "" {
		return false
	}
	s.ensureOpenCache()
	return s.wsAttentionMap[wsID]
}

// WorkspaceAttention aggregates all threads in a workspace by highest priority:
// input (⏎) > running (◐) > unread (✓) > idle.
func (s *Store) WorkspaceAttention(ws *Workspace, now time.Time) (AttentionKind, time.Duration) {
	if ws == nil {
		return AttentionIdle, 0
	}
	best := AttentionIdle
	var longestRun time.Duration
	for _, id := range ws.Threads {
		att := s.ThreadAttention(id)
		if att > best {
			best = att
		}
		if att == AttentionRunning {
			if d := s.ThreadElapsed(id, now); d > longestRun {
				longestRun = d
			}
		}
	}
	return best, longestRun
}

// AttentionCounts returns counts for input, running, and unread threads
// derived from `open` rows only (used by the narrow strip, collapsed `open`
// summary, and status rule).
func (s *Store) AttentionCounts() (input, running, unread int) {
	s.ensureOpenCache()
	return s.openCounts[0], s.openCounts[1], s.openCounts[2]
}

// NextOpenThread returns the next (delta=+1) or previous (delta=-1) thread
// in `open`, wrapping cleanly. Returns "" if `open` is empty.
func (s *Store) NextOpenThread(delta int) sdk.ID {
	list := s.OpenThreads()
	if len(list) == 0 {
		return ""
	}
	if delta == 0 {
		delta = 1
	}
	idx := -1
	for i, o := range list {
		if o.ThreadID == s.ActiveThreadID {
			idx = i
			break
		}
	}
	if idx < 0 {
		if delta < 0 {
			return list[len(list)-1].ThreadID
		}
		return list[0].ThreadID
	}
	next := (idx + delta) % len(list)
	if next < 0 {
		next += len(list)
	}
	return list[next].ThreadID
}

// OpenThreadAt returns the thread at 0-based index in `open` (for alt+1..alt+9).
func (s *Store) OpenThreadAt(idx int) (sdk.ID, bool) {
	list := s.OpenThreads()
	if idx < 0 || idx >= len(list) {
		return "", false
	}
	return list[idx].ThreadID, true
}

// AdjacentThread cycles to the next (+1) or previous (-1) thread in the focused workspace.
func (s *Store) AdjacentThread(delta int) sdk.ID {
	ws := s.workspaceByID[s.FocusedWorkspaceID]
	if ws == nil || len(ws.Threads) == 0 {
		return ""
	}
	idx := slices.Index(ws.Threads, s.ActiveThreadID)
	if idx < 0 {
		return ws.Threads[0]
	}
	next := (idx + delta) % len(ws.Threads)
	if next < 0 {
		next += len(ws.Threads)
	}
	return ws.Threads[next]
}

// AdjacentWorkspace cycles to the next (+1) or previous (-1) workspace and
// returns its ID along with its top thread ID (if any).
func (s *Store) AdjacentWorkspace(delta int) (string, sdk.ID) {
	if len(s.Workspaces) == 0 {
		return "", ""
	}
	idx := -1
	for i, ws := range s.Workspaces {
		if ws.ID == s.FocusedWorkspaceID {
			idx = i
			break
		}
	}
	if idx < 0 {
		ws := s.Workspaces[0]
		if len(ws.Threads) > 0 {
			return ws.ID, ws.Threads[0]
		}
		return ws.ID, ""
	}
	next := (idx + delta) % len(s.Workspaces)
	if next < 0 {
		next += len(s.Workspaces)
	}
	ws := s.Workspaces[next]
	if len(ws.Threads) > 0 {
		return ws.ID, ws.Threads[0]
	}
	return ws.ID, ""
}

// MarkUnread marks a non-active thread as finished-unread.
func (s *Store) MarkUnread(id sdk.ID) {
	now := s.lastNow
	if now.IsZero() {
		now = time.Now()
	}
	s.MarkUnreadAt(id, now)
}

// MarkUnreadAt marks a non-active thread as finished-unread with an explicit
// timestamp. Inside `open`, ✓ only appears if the user previously viewed and
// left this thread in this session.
func (s *Store) MarkUnreadAt(id sdk.ID, now time.Time) {
	if !id.Valid() || id == s.ActiveThreadID {
		return
	}
	changed := false
	if !s.unread[id] {
		s.unread[id] = true
		if info := s.Threads[id]; info != nil {
			if info.UnreadStartedAt.IsZero() {
				info.UnreadStartedAt = now
			}
			info.attentionSeq = s.allocAttentionSeq()
		}
		changed = true
	}
	if !s.lastViewedAt[id].IsZero() && !s.openUnread[id] {
		s.openUnread[id] = true
		changed = true
	}
	if changed {
		s.invalidateOpen()
	}
}

// MissingImageRefs scans the active thread's entries for omitted image blocks
// that have not yet been requested, marks them Loading, and returns them.
func (s *Store) MissingImageRefs() []sdk.ImageRef {
	if !s.ActiveThreadID.Valid() {
		return nil
	}
	var out []sdk.ImageRef
	for _, e := range s.Entries() {
		for mi, msg := range e.Messages {
			for bi, blk := range msg.Blocks {
				if blk.Type == "omitted" && blk.Kind == "image" {
					ref := sdk.ImageRef{
						ThreadID:     s.ActiveThreadID,
						EntryID:      e.ID,
						MessageIndex: mi,
						BlockIndex:   bi,
					}
					if _, exists := s.Images[ref]; !exists {
						s.Images[ref] = &ImageAsset{Loading: true}
						out = append(out, ref)
					}
				}
			}
		}
	}
	return out
}

// ApplyImage stores the fetched/decoded image preview and bumps ImagesRev,
// bounding the cache to 32 assets by evicting non-active-thread entries first.
func (s *Store) ApplyImage(ref sdk.ImageRef, img sdk.Image, err error) {
	const maxCachedImages = 32
	if len(s.Images) >= maxCachedImages {
		for k := range s.Images {
			if k.ThreadID != s.ActiveThreadID {
				delete(s.Images, k)
				if len(s.Images) < maxCachedImages {
					break
				}
			}
		}
	}
	asset := &ImageAsset{}
	if err != nil {
		asset.Err = text.OneLine(err.Error())
	} else {
		decoded, decErr := imgrender.Decode(img.Data)
		if decErr != nil {
			asset.Err = decErr.Error()
		} else {
			asset.Decoded = decoded
		}
	}
	s.Images[ref] = asset
	s.ImagesRev++
}

func (s *Store) workspaceLastMS(ws *Workspace) uint64 {
	var best uint64
	for _, id := range ws.Threads {
		if t := s.Threads[id]; t != nil && t.LastMessageMS > best {
			best = t.LastMessageMS
		}
	}
	return best
}

func (s *Store) matchesLaunchCWD(p string) bool {
	if s.LaunchCWD == "" || p == "" {
		return false
	}
	if samePath(p, s.LaunchCWD) {
		return true
	}
	return s.launchCWDReal != "" && samePath(p, s.launchCWDReal)
}

func (s *Store) workspaceMatchesLaunchCWD(ws *Workspace) bool {
	if s.LaunchCWD == "" || ws == nil {
		return false
	}
	if ws.CWD != "" && s.matchesLaunchCWD(ws.CWD) {
		return true
	}
	for _, id := range ws.Threads {
		if info := s.Threads[id]; info != nil && info.Checkout != nil && info.Checkout.CWD != "" && s.matchesLaunchCWD(info.Checkout.CWD) {
			return true
		}
	}
	return false
}

func resolveCanonicalPath(p string) string {
	if p == "" {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return ""
	}
	clean := filepath.Clean(resolved)
	if clean == filepath.Clean(p) {
		return ""
	}
	return clean
}

func workspaceBaseName(cwd, fallback string) string {
	if cwd != "" {
		base := filepath.Base(filepath.Clean(cwd))
		if base != "" && base != "." && base != "/" {
			return base
		}
	}
	return fallback
}

func samePath(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}

func cmpIDAsc(a, b sdk.ID) int {
	if len(a) != len(b) {
		return cmp.Compare(len(a), len(b))
	}
	return cmp.Compare(a, b)
}

func cmpIDDesc(a, b sdk.ID) int {
	return -cmpIDAsc(a, b)
}

func FormatTokens(n uint64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM tok", float64(n)/1e6)
	case n >= 1000:
		return fmt.Sprintf("%.1fk tok", float64(n)/1000)
	default:
		return strconv.FormatUint(n, 10) + " tok"
	}
}

func FormatCost(usd float64) string {
	if usd <= 0 {
		return "$0.00"
	}
	if usd < 0.01 {
		return fmt.Sprintf("$%.3f", usd)
	}
	return fmt.Sprintf("$%.2f", usd)
}

func FormatElapsed(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	sec := int(d.Seconds())
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	if sec < 3600 {
		return fmt.Sprintf("%dm %02ds", sec/60, sec%60)
	}
	return fmt.Sprintf("%dh %02dm", sec/3600, (sec%3600)/60)
}

func FormatShortElapsed(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	sec := int(d.Seconds())
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	if sec < 3600 {
		return fmt.Sprintf("%dm", sec/60)
	}
	return fmt.Sprintf("%dh", sec/3600)
}

func ThreadDisplayTitle(info *ThreadInfo) string {
	if info == nil {
		return "thread"
	}
	if t := strings.TrimSpace(info.Title); t != "" {
		return text.OneLine(t)
	}
	if info.WorkspaceName != "" {
		return text.OneLine(info.WorkspaceName) + " #" + string(info.ID)
	}
	return "#" + string(info.ID)
}
