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
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

const (
	maxDirWatchThreads = 24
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
	ID            sdk.ID
	WorkspaceID   string
	WorkspaceName string
	Title         string
	Status        string
	LastMessageMS uint64
	Checkout      *sdk.ThreadCheckout
	Archived      bool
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
	Connected    bool
	ConnectErr   string
	StartedAt    time.Time
	Capabilities map[string]uint64
	LaunchCWD    string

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
	WorkspacesSectionCollapsed bool

	ActiveState     *sdk.State
	Transcript      *sdk.Transcript
	HistoryLoading  bool
	HistoryComplete bool
	OldestEntryID   *sdk.ID

	GitDiff    *sdk.GitDiffSummary
	GitDiffErr error
	Intro      *sdk.IntroReport

	RunTaskID     sdk.ID
	RunStartedAt  time.Time
	StoppedTaskID sdk.ID
	StoppedAt     time.Time

	Notice     string
	NoticeRole theme.Role
}

func NewStore(launchCWD string) *Store {
	return &Store{
		LaunchCWD:               launchCWD,
		workspaceByID:           make(map[string]*Workspace),
		Threads:                 make(map[sdk.ID]*ThreadInfo),
		ShowAllThreadsWorkspace: make(map[string]bool),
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
func (s *Store) ApplyDirectory(rows []sdk.ThreadDirectoryRow, workspaces []*sdk.ThreadWorkspace) {
	s.Connected = true
	s.ConnectErr = ""

	prevOrder := make(map[string]int, len(s.Workspaces))
	for i, ws := range s.Workspaces {
		prevOrder[ws.ID] = i
	}

	nextWS := make(map[string]*Workspace)
	seenThreads := make(map[sdk.ID]bool, len(rows))

	for i, row := range rows {
		if row.Archived {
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
		if info == nil {
			info = &ThreadInfo{ID: row.ID}
			s.Threads[row.ID] = info
		}
		info.WorkspaceID = wsID
		info.WorkspaceName = wsName
		info.Title = row.Title
		info.Status = row.Status
		info.LastMessageMS = row.LastMessageMS
		info.Checkout = row.Checkout
		info.Archived = row.Archived

		ws.Threads = append(ws.Threads, row.ID)
		seenThreads[row.ID] = true
	}

	// Ensure a synthetic launch workspace exists if the server has no threads yet
	// or if the launch CWD isn't represented yet.
	if len(nextWS) == 0 && s.LaunchCWD != "" {
		clean := filepath.Clean(s.LaunchCWD)
		wsID := "dir:" + clean
		nextWS[wsID] = &Workspace{
			ID:   wsID,
			Name: workspaceBaseName(clean, wsID),
			CWD:  clean,
		}
	}

	// Keep the currently active thread even if it hasn't appeared in the directory index yet.
	if s.ActiveThreadID.Valid() && !seenThreads[s.ActiveThreadID] {
		if info := s.Threads[s.ActiveThreadID]; info != nil && info.WorkspaceID != "" {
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

	// Preserve stable workspace order for already-known workspaces; place new
	// ones after them by most recent thread activity.
	ordered := make([]*Workspace, 0, len(nextWS))
	for _, ws := range nextWS {
		ordered = append(ordered, ws)
	}
	slices.SortFunc(ordered, func(a, b *Workspace) int {
		ia, oka := prevOrder[a.ID]
		ib, okb := prevOrder[b.ID]
		switch {
		case oka && okb:
			return cmp.Compare(ia, ib)
		case oka:
			return -1
		case okb:
			return 1
		}
		// New workspaces: prefer the one matching LaunchCWD first, then recency.
		aLaunch := s.LaunchCWD != "" && a.CWD != "" && samePath(a.CWD, s.LaunchCWD)
		bLaunch := s.LaunchCWD != "" && b.CWD != "" && samePath(b.CWD, s.LaunchCWD)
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
}

// ApplyDirectoryWatch merges incremental status/title updates from ext.threadDirectory.get.
func (s *Store) ApplyDirectoryWatch(report sdk.ThreadDirectoryReport) {
	s.Connected = true
	s.ConnectErr = ""
	for _, row := range report.Threads {
		info := s.Threads[row.ID]
		if info == nil {
			continue
		}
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
		info.Archived = row.Archived
	}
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
}

// SetActiveThread switches the viewed thread and expands its workspace.
func (s *Store) SetActiveThread(id sdk.ID) {
	if id == s.ActiveThreadID && s.Transcript != nil {
		return
	}
	s.ActiveThreadID = id
	s.ActiveState = nil
	s.GitDiff = nil
	s.GitDiffErr = nil
	s.RunTaskID = ""
	s.RunStartedAt = time.Time{}
	s.StoppedTaskID = ""
	s.StoppedAt = time.Time{}
	s.HistoryLoading = false
	s.HistoryComplete = false
	s.OldestEntryID = nil
	if id.Valid() {
		s.Transcript = sdk.NewTranscript(id)
		if info := s.Threads[id]; info != nil && info.WorkspaceID != "" {
			s.FocusedWorkspaceID = info.WorkspaceID
			s.ExpandedWorkspaceID = info.WorkspaceID
			s.ExpandedWorkspaceCollapsed = false
		}
	} else {
		s.Transcript = nil
	}
}

// ApplySnapshot updates the active thread's live state and merges its transcript window.
func (s *Store) ApplySnapshot(snap sdk.Snapshot, now time.Time) {
	if snap.State.Thread.ID != s.ActiveThreadID {
		return
	}
	s.Connected = true
	s.ConnectErr = ""
	st := snap.State
	s.ActiveState = &st

	if s.Transcript == nil {
		s.Transcript = sdk.NewTranscript(s.ActiveThreadID)
	}
	_ = s.Transcript.MergeWindow(snap)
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

	if st.Run != nil {
		if s.RunTaskID != st.Run.TaskID || s.RunStartedAt.IsZero() {
			s.RunTaskID = st.Run.TaskID
			s.RunStartedAt = now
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

	if info := s.Threads[s.ActiveThreadID]; info != nil {
		switch {
		case st.Run != nil || len(st.Compactions) > 0:
			info.Status = "running"
		case st.Failure != nil && st.Failure.Reason == "aborted":
			info.Status = "stopped"
		case st.Failure != nil && st.Failure.Reason != "reset" && st.Failure.Reason != "nothing_to_answer":
			info.Status = "failed"
		case len(st.Window.Entries) > 0 && info.Status == "running":
			info.Status = "done"
		}
		if st.Agent.CWD != "" && (info.Checkout == nil || info.Checkout.CWD == "") {
			info.Checkout = &sdk.ThreadCheckout{Kind: "shared", CWD: st.Agent.CWD}
		}
	}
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
// expanded workspace threads, and most recent threads across other workspaces.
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
	return s.Transcript.Entries()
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
	if s.ActiveState == nil {
		return sdk.Usage{}
	}
	return s.ActiveState.Usage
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

func (s *Store) workspaceLastMS(ws *Workspace) uint64 {
	var best uint64
	for _, id := range ws.Threads {
		if t := s.Threads[id]; t != nil && t.LastMessageMS > best {
			best = t.LastMessageMS
		}
	}
	return best
}

func (s *Store) DefaultThreadChoice() sdk.ID {
	if ws := s.workspaceByID[s.FocusedWorkspaceID]; ws != nil && len(ws.Threads) > 0 {
		return ws.Threads[0]
	}
	for _, ws := range s.Workspaces {
		if len(ws.Threads) > 0 {
			return ws.Threads[0]
		}
	}
	return ""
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
