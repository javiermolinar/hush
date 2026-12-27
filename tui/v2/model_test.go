package v2

import (
	"context"
	"encoding/json"
	"image/color"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

type fakeBackend struct {
	mu                  sync.Mutex
	threads             []sdk.ThreadDirectoryRow
	workspaces          []*sdk.ThreadWorkspace
	entries             map[sdk.ID][]sdk.Entry
	states              map[sdk.ID]sdk.State
	gitDiffs            map[sdk.ID]sdk.GitDiffSummary
	intro               sdk.IntroReport
	plans               []sdk.PlanSummary
	planDetails         map[string]sdk.Plan
	planHistory         map[string][]sdk.PlanRunRecord
	subagents           map[sdk.ID][]sdk.Subagent
	catalog             sdk.ModelCatalog
	searchCatalogFn     func(context.Context, sdk.ID, string) (sdk.ModelCatalog, error)
	catalogQueries      []string
	catalogThreads      []sdk.ID
	settings            sdk.SettingsSnapshot
	diffPatches         map[int]sdk.GitDiffPatch
	configured          []string
	configureErr        error
	createdCatalog      []string
	planWorktreeSources []sdk.PlanWorktreeSource
	submitted           []sdk.Input
	aborted             []sdk.ID
	createdCWDs         []string
	nextID              int
}

func newFakeBackend() *fakeBackend {
	add8, rem1 := int64(8), int64(1)
	reported := uint64(62000)
	return &fakeBackend{
		nextID: 100,
		threads: []sdk.ThreadDirectoryRow{
			{
				ID:            "1",
				Title:         "5-second timeout",
				Status:        "done",
				LastMessageMS: 2000,
				Checkout:      &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/waypoint", Branch: "feat/fetch-timeouts"},
			},
			{
				ID:            "2",
				Title:         "Retry policy with exponential backoff and jitter across providers",
				Status:        "idle",
				LastMessageMS: 1500,
				Checkout:      &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/waypoint"},
			},
			{
				ID:            "3",
				Title:         "code look",
				Status:        "running",
				LastMessageMS: 3000,
				Checkout:      &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/hush", Branch: "main"},
			},
		},
		workspaces: []*sdk.ThreadWorkspace{
			{ID: "git:/work/waypoint/.git", Name: "waypoint"},
			{ID: "git:/work/waypoint/.git", Name: "waypoint"},
			{ID: "git:/work/hush/.git", Name: "hush"},
		},
		entries: map[sdk.ID][]sdk.Entry{
			"1": {
				{
					ID: "10", ThreadID: "1", Kind: "pi.user",
					Messages: []sdk.Message{{
						Role:        "user",
						TimestampMS: 1700000000000,
						Blocks:      []sdk.Block{{Type: "text", Text: "Make the fetch timeout configurable without changing the default."}},
					}},
				},
				{
					ID: "11", ThreadID: "1", Kind: "model",
					Messages: []sdk.Message{
						{
							Role:        "assistant",
							TimestampMS: 1700000001000,
							Blocks: []sdk.Block{{
								Type:      "toolCall",
								ID:        "c1",
								Name:      "edit",
								Arguments: json.RawMessage(`{"path":"client.go"}`),
							}},
						},
						{
							Role:        "toolResult",
							TimestampMS: 1700000002000,
							CallID:      "c1",
							Name:        "edit",
						},
					},
				},
				{
					ID: "12", ThreadID: "1", Kind: "model",
					Messages: []sdk.Message{{
						Role:        "assistant",
						TimestampMS: 1700000003000,
						Blocks: []sdk.Block{{
							Type: "text",
							Text: "### A configurable timeout\n\n`NewClient()` still uses **5 seconds**.\n\n```go\nfunc NewClient() *http.Client {\n\treturn NewClientWithTimeout(defaultTimeout)\n}\n```",
						}},
					}},
				},
			},
			"3": {
				{
					ID: "30", ThreadID: "3", Kind: "pi.user",
					Messages: []sdk.Message{{
						Role:        "user",
						TimestampMS: 1700000010000,
						Blocks:      []sdk.Block{{Type: "text", Text: "Audit workspace trust."}},
					}},
				},
			},
		},
		states: map[sdk.ID]sdk.State{
			"1": {
				Thread: sdk.Thread{ID: "1"},
				Agent:  sdk.Agent{Model: &sdk.Model{Provider: "anthropic", ModelID: "claude-opus-4"}, ThinkingLevel: "max", CWD: "/work/waypoint"},
				Usage:  sdk.Usage{TotalTokens: 12400, CostUSD: 0.04},
			},
			"3": {
				Thread: sdk.Thread{ID: "3"},
				Agent:  sdk.Agent{Model: &sdk.Model{Provider: "anthropic", ModelID: "claude-opus-4"}, ThinkingLevel: "high", CWD: "/work/hush"},
				Run:    &sdk.Run{TaskID: "99", SubmissionIDs: []sdk.ID{"77"}},
				Streaming: &sdk.Streaming{
					Attempt: 1,
					Blocks:  []sdk.Block{{Type: "text", Text: "Checking workspace trust rules..."}},
				},
			},
		},
		gitDiffs: map[sdk.ID]sdk.GitDiffSummary{
			"1": {
				Revision: "rev-1",
				Range:    sdk.GitDiffHead,
				Branch:   "feat/fetch-timeouts",
				Files: []sdk.GitDiffFile{
					{Path: "client.go", Status: "M", Added: &add8, Removed: &rem1, Text: true},
				},
			},
			"3": {
				Revision: "rev-3",
				Range:    sdk.GitDiffHead,
				Branch:   "main",
				Files:    make([]sdk.GitDiffFile, 16),
			},
		},
		intro: sdk.IntroReport{
			Revision:    1,
			StartedAtMS: time.Now().Add(-5 * time.Minute).UnixMilli(),
			Context:     &sdk.IntroContext{Window: 200000, ReportedTokens: &reported},
		},
	}
}

func (f *fakeBackend) Hello(context.Context) (sdk.Hello, error) {
	return sdk.Hello{Version: 1, Epoch: "e1", Capabilities: map[string]uint64{
		"threadDirectory": sdk.ThreadManagementVersion,
		"threadWorkspace": sdk.ThreadWorkspaceSearchVersion,
		"gitDiff":         sdk.GitDiffLaunchVersion,
		"gitDiffWatch":    sdk.GitDiffWatchVersion,
		"intro":           sdk.IntroActionsVersion,
		"modelCatalog":    sdk.ModelCatalogDraftVersion,
	}}, nil
}

func (f *fakeBackend) ListThreadDirectory(context.Context, sdk.ThreadDirectoryOptions) (sdk.ThreadDirectoryPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return sdk.ThreadDirectoryPage{
		Threads:    append([]sdk.ThreadDirectoryRow(nil), f.threads...),
		Workspaces: append([]*sdk.ThreadWorkspace(nil), f.workspaces...),
	}, nil
}

func (f *fakeBackend) WatchThreadDirectory(ctx context.Context, ids []sdk.ID) <-chan sdk.ThreadDirectoryUpdate {
	ch := make(chan sdk.ThreadDirectoryUpdate, 1)
	f.mu.Lock()
	var rows []sdk.ThreadDirectoryRow
	for _, id := range ids {
		for _, r := range f.threads {
			if r.ID == id {
				rows = append(rows, r)
			}
		}
	}
	f.mu.Unlock()
	ch <- sdk.ThreadDirectoryUpdate{Report: sdk.ThreadDirectoryReport{Revision: 1, Threads: rows}}
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch
}

func (f *fakeBackend) CreateThread(_ context.Context, opts sdk.ThreadCreation) (sdk.ThreadDirectoryRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.createdCWDs = append(f.createdCWDs, opts.CWD)
	id := sdk.ID(string(rune('0'+f.nextID/100)) + "01")
	row := sdk.ThreadDirectoryRow{
		ID:       id,
		Title:    opts.Title,
		Status:   "idle",
		Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: opts.CWD},
	}
	f.threads = append([]sdk.ThreadDirectoryRow{row}, f.threads...)
	f.workspaces = append([]*sdk.ThreadWorkspace{{ID: "dir:" + opts.CWD, Name: "new"}}, f.workspaces...)
	return row, nil
}

func (f *fakeBackend) NewThread(context.Context, sdk.NewThread) (sdk.Thread, error) {
	return sdk.Thread{ID: "999"}, nil
}

func (f *fakeBackend) Watch(ctx context.Context, thread sdk.ID, _ sdk.Window) <-chan sdk.StateUpdate {
	ch := make(chan sdk.StateUpdate, 1)
	f.mu.Lock()
	st := f.states[thread]
	st.Thread.ID = thread
	st.Window.Entries = append([]sdk.Entry(nil), f.entries[thread]...)
	f.mu.Unlock()
	ch <- sdk.StateUpdate{Snapshot: sdk.Snapshot{Epoch: "e1", Rev: 1, State: st}}
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch
}

func (f *fakeBackend) History(_ context.Context, thread sdk.ID, _ sdk.HistoryRange, _ int) (sdk.HistoryPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return sdk.HistoryPage{
		ThreadID: thread,
		Entries:  append([]sdk.Entry(nil), f.entries[thread]...),
	}, nil
}

func (f *fakeBackend) Submit(_ context.Context, in sdk.Input) (sdk.Receipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.submitted = append(f.submitted, in)
	return sdk.Receipt{SubmissionID: "501"}, nil
}

func (f *fakeBackend) Abort(_ context.Context, thread sdk.ID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.aborted = append(f.aborted, thread)
	return nil
}

func (f *fakeBackend) WatchGitDiff(ctx context.Context, thread sdk.ID) <-chan sdk.GitDiffUpdate {
	ch := make(chan sdk.GitDiffUpdate, 1)
	f.mu.Lock()
	sum, ok := f.gitDiffs[thread]
	f.mu.Unlock()
	if ok {
		ch <- sdk.GitDiffUpdate{Revision: sum.Revision, Summary: sum}
	}
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch
}

func (f *fakeBackend) WatchGitDiffAt(ctx context.Context, _ string) <-chan sdk.GitDiffUpdate {
	ch := make(chan sdk.GitDiffUpdate)
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch
}

func (f *fakeBackend) WatchIntro(ctx context.Context, scope sdk.IntroScope) <-chan sdk.IntroUpdate {
	ch := make(chan sdk.IntroUpdate, 1)
	f.mu.Lock()
	rep := f.intro
	if scope.ThreadID.Valid() {
		rep.Thread = &sdk.IntroThread{ID: scope.ThreadID}
	}
	f.mu.Unlock()
	ch <- sdk.IntroUpdate{Report: rep}
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch
}

func (f *fakeBackend) WatchPlans(ctx context.Context, _ string, _ int) <-chan sdk.PlanListUpdate {
	ch := make(chan sdk.PlanListUpdate, 1)
	f.mu.Lock()
	plans := append([]sdk.PlanSummary(nil), f.plans...)
	f.mu.Unlock()
	ch <- sdk.PlanListUpdate{Plans: plans}
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch
}

func (f *fakeBackend) WatchPlan(ctx context.Context, _, planID string) <-chan sdk.PlanUpdate {
	ch := make(chan sdk.PlanUpdate, 1)
	f.mu.Lock()
	p, ok := f.planDetails[planID]
	f.mu.Unlock()
	if ok {
		ch <- sdk.PlanUpdate{Snapshot: sdk.PlanSnapshot{Revision: "rev-plan-1", Plan: p}}
	}
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch
}

func (f *fakeBackend) WatchPlanActivity(ctx context.Context, _ sdk.ID) <-chan sdk.PlanActivityUpdate {
	ch := make(chan sdk.PlanActivityUpdate, 1)
	ch <- sdk.PlanActivityUpdate{}
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch
}

func (f *fakeBackend) PlanHistory(_ context.Context, _, planID string, _ sdk.ID) (sdk.PlanHistoryPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return sdk.PlanHistoryPage{Runs: append([]sdk.PlanRunRecord(nil), f.planHistory[planID]...)}, nil
}

func (f *fakeBackend) SetPlanClosed(_ context.Context, _, _ string, _ bool) error { return nil }

func (f *fakeBackend) RunPlan(_ context.Context, _ sdk.ID, _ sdk.PlanSelection) (sdk.ID, error) {
	return "801", nil
}

func (f *fakeBackend) RunPlanInWorktree(_ context.Context, source sdk.PlanWorktreeSource, _ sdk.PlanSelection) (sdk.PlanWorktreeRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.planWorktreeSources = append(f.planWorktreeSources, source)
	return sdk.PlanWorktreeRun{RunID: "802", ThreadID: "803", Title: "worktree run"}, nil
}

func (f *fakeBackend) WatchSubagents(ctx context.Context, thread sdk.ID) <-chan sdk.SubagentUpdate {
	ch := make(chan sdk.SubagentUpdate, 1)
	f.mu.Lock()
	workers := append([]sdk.Subagent(nil), f.subagents[thread]...)
	f.mu.Unlock()
	ch <- sdk.SubagentUpdate{Workers: workers}
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch
}

func (f *fakeBackend) defaultCatalogLocked() sdk.ModelCatalog {
	if len(f.catalog.Models) > 0 {
		return f.catalog
	}
	cur := sdk.Model{Provider: "anthropic", ModelID: "claude-opus-4"}
	return sdk.ModelCatalog{
		Current: &cur,
		Default: cur,
		Models: []sdk.ModelCatalogRow{
			{Model: cur, Label: "Claude Opus 4", Available: true, ThinkingLevels: allThinkingLevels},
			{Model: sdk.Model{Provider: "openai", ModelID: "gpt-5"}, Label: "GPT-5", Available: true, ThinkingLevels: []string{"off", "low", "medium", "high"}},
		},
	}
}

func (f *fakeBackend) ModelCatalog(_ context.Context, _ sdk.ID) (sdk.ModelCatalog, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cat := f.defaultCatalogLocked()
	if len(cat.Models) > sdk.ModelCatalogLimit {
		cat.Models = append([]sdk.ModelCatalogRow(nil), cat.Models[:sdk.ModelCatalogLimit]...)
	}
	return cat, nil
}

func (f *fakeBackend) SearchModelCatalog(ctx context.Context, thread sdk.ID, query string) (sdk.ModelCatalog, error) {
	f.mu.Lock()
	f.catalogQueries = append(f.catalogQueries, query)
	f.catalogThreads = append(f.catalogThreads, thread)
	fn := f.searchCatalogFn
	cat := f.defaultCatalogLocked()
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, thread, query)
	}
	if thread == "" {
		cat.Current = nil
	}
	var matched []sdk.ModelCatalogRow
	for _, row := range cat.Models {
		if fuzzyMatchModel(row.Provider+"/"+row.ModelID+" "+row.Label, query) {
			matched = append(matched, row)
			if len(matched) >= sdk.ModelCatalogLimit {
				break
			}
		}
	}
	cat.Models = matched
	return cat, nil
}

func (f *fakeBackend) NewCatalogThread(_ context.Context, cwd string, model sdk.Model, level string) (sdk.Thread, error) {
	if model.Provider == "" || model.ModelID == "" || !slices.Contains(allThinkingLevels, level) {
		return sdk.Thread{}, sdk.ErrProtocol
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	id := sdk.ID(strconv.Itoa(f.nextID))
	f.createdCWDs = append(f.createdCWDs, cwd)
	f.createdCatalog = append(f.createdCatalog, cwd+":"+model.Provider+"/"+model.ModelID+"@"+level)
	row := sdk.ThreadDirectoryRow{
		ID:       id,
		Status:   "idle",
		Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: cwd},
	}
	f.threads = append([]sdk.ThreadDirectoryRow{row}, f.threads...)
	f.workspaces = append([]*sdk.ThreadWorkspace{{ID: "dir:" + cwd, Name: "new"}}, f.workspaces...)
	return sdk.Thread{ID: id}, nil
}

func (f *fakeBackend) ConfigureCatalogThread(_ context.Context, thread sdk.ID, model *sdk.Model, level string) error {
	if !thread.Valid() || !slices.Contains(allThinkingLevels, level) {
		return sdk.ErrProtocol
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.configureErr != nil {
		return f.configureErr
	}
	tag := string(thread) + ":"
	if model != nil {
		tag += model.Provider + "/" + model.ModelID
	}
	if level != "" {
		tag += "@" + level
	}
	f.configured = append(f.configured, tag)
	return nil
}

func (f *fakeBackend) Settings(_ context.Context) (sdk.SettingsSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.settings.Model.ModelID == "" {
		return sdk.SettingsSnapshot{
			Model:         sdk.Model{Provider: "anthropic", ModelID: "claude-opus-4"},
			ThinkingLevel: "high",
			Reasoning:     sdk.ReasoningFolded,
		}, nil
	}
	return f.settings, nil
}

func (f *fakeBackend) ConfigureSettings(_ context.Context, change sdk.SettingsChange) (sdk.SettingsSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.settings.Model.ModelID == "" {
		f.settings = sdk.SettingsSnapshot{
			Model:         sdk.Model{Provider: "anthropic", ModelID: "claude-opus-4"},
			ThinkingLevel: "high",
			Reasoning:     sdk.ReasoningFolded,
		}
	}
	if change.Model != nil {
		f.settings.Model = *change.Model
	}
	if change.ThinkingLevel != "" {
		f.settings.ThinkingLevel = change.ThinkingLevel
	}
	if change.Reasoning != "" {
		f.settings.Reasoning = change.Reasoning
	}
	return f.settings, nil
}

func (f *fakeBackend) GitDiffSummary(_ context.Context, thread sdk.ID, baseline string) (sdk.GitDiffSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sum := f.gitDiffs[thread]
	if sum.Range == "" {
		sum.Range = baseline
	}
	return sum, nil
}

func (f *fakeBackend) GitDiffSummaryAt(_ context.Context, _ string) (sdk.GitDiffSummary, error) {
	return sdk.GitDiffSummary{Revision: "rev-cwd", Range: sdk.GitDiffHead}, nil
}

func (f *fakeBackend) GitDiffFile(_ context.Context, _ sdk.ID, revision string, file int) (sdk.GitDiffPatch, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p, ok := f.diffPatches[file]; ok {
		return p, nil
	}
	return sdk.GitDiffPatch{
		Revision: revision,
		File:     file,
		Lines: []sdk.GitDiffLine{
			{Kind: "hunk", Text: "@@ -10,4 +10,5 @@ func NewClient() *http.Client {"},
			{Kind: "context", OldLine: 10, NewLine: 10, Text: "func NewClient() *http.Client {"},
			{Kind: "remove", OldLine: 11, Text: "\treturn &http.Client{Timeout: 5 * time.Second}"},
			{Kind: "add", NewLine: 11, Text: "\treturn NewClientWithTimeout(defaultTimeout)"},
			{Kind: "context", OldLine: 12, NewLine: 12, Text: "}"},
		},
	}, nil
}

func (f *fakeBackend) GitDiffFileAt(ctx context.Context, _ string, revision string, file int) (sdk.GitDiffPatch, error) {
	return f.GitDiffFile(ctx, "", revision, file)
}

func (f *fakeBackend) GetImage(_ context.Context, _ sdk.ImageRef) (sdk.Image, error) {
	return sdk.Image{}, nil
}

func drainCmds(t *testing.T, m *Model, cmd tea.Cmd, steps int) {
	t.Helper()
	queue := []tea.Cmd{cmd}
	for len(queue) > 0 && steps > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == nil {
			continue
		}
		// Run cur off-thread with a short timeout so an already-drained watch
		// channel (nextFromChan waiting for future server pushes) doesn't hang.
		done := make(chan tea.Msg, 1)
		go func(c tea.Cmd) { done <- c() }(cur)
		var msg tea.Msg
		select {
		case msg = <-done:
		case <-time.After(25 * time.Millisecond):
			continue
		}
		if msg == nil {
			continue
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			queue = append(queue, batch...)
			continue
		}
		switch msg.(type) {
		case tickMsg, dirRefreshTickMsg:
			continue
		}
		// Skip blocking watch waits on subsequent polls by bounding steps.
		steps--
		_, next := m.Update(msg)
		if next != nil {
			queue = append(queue, next)
		}
	}
}

func assertFrameGeometry(t *testing.T, view string, width, height int) {
	t.Helper()
	lines := strings.Split(view, "\n")
	if len(lines) != height {
		t.Fatalf("expected %d rows, got %d", height, len(lines))
	}
	for i, line := range lines {
		if w := text.Width(line); w > width {
			t.Errorf("row %d width %d exceeds %d: %q", i, w, width, ansi.Strip(line))
		}
	}
}

func TestFocusRefreshesTerminalBackground(t *testing.T) {
	m := New(context.Background(), newFakeBackend(), Options{NoSaveTheme: true})
	defer m.Close()
	m.focused = false
	_, cmd := m.Update(tea.FocusMsg{})
	if !m.focused || cmd == nil {
		t.Fatal("focus did not request a terminal background refresh")
	}
	msg := cmd()
	if typ := reflect.TypeOf(msg); typ == nil || typ.Name() != "backgroundColorMsg" {
		t.Fatalf("focus returned %T, want tea.backgroundColorMsg", msg)
	}
}

func TestLayoutModesAndFrameGeometry(t *testing.T) {
	fb := newFakeBackend()
	m := New(context.Background(), fb, Options{CWD: "/work/waypoint"})
	defer m.Close()

	// Feed initial directory & active thread state directly without blocking timers.
	m.Update(helloMsg{hello: sdk.Hello{Version: 1, Epoch: "e1"}})
	m.Update(dirLoadedMsg{seq: m.dirSeq, threads: fb.threads, workspaces: fb.workspaces})
	st := fb.states["1"]
	st.Window.Entries = fb.entries["1"]
	m.store.SetActiveThread("1")
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 1, State: st}, time.Now())
	m.store.ApplyGitDiff(sdk.GitDiffUpdate{Revision: "rev-1", Summary: fb.gitDiffs["1"]})
	m.store.ApplyIntro(fb.intro)
	m.rail.Sync(m.store)

	cases := []struct {
		name   string
		w, h   int
		layout LayoutMode
		want   []string
	}{
		{
			name:   "wide",
			w:      140,
			h:      32,
			layout: LayoutWide,
			want:   []string{"HUSH", "WORKSPACES", "waypoint", "±1 +", "5-second timeout", "feat/fetch-timeouts", "edited 1 file", "NewClient()", "ctx"},
		},
		{
			name:   "narrow",
			w:      80,
			h:      24,
			layout: LayoutNarrow,
			want:   []string{"HUSH", "5-second timeout · waypoint", "ctx", "Message…  ·  ? keys", "NewClient()"},
		},
		{
			name:   "tiny",
			w:      50,
			h:      20,
			layout: LayoutTiny,
			want:   []string{"waypoint › 5-second timeout", "ctx 31%"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m.Update(tea.WindowSizeMsg{Width: tc.w, Height: tc.h})
			if m.Layout() != tc.layout {
				t.Fatalf("got layout %v, want %v", m.Layout(), tc.layout)
			}
			v := m.View()
			assertFrameGeometry(t, v.Content, tc.w, tc.h)
			plain := ansi.Strip(v.Content)
			for _, sub := range tc.want {
				if !strings.Contains(plain, sub) {
					t.Errorf("expected %q in %s view:\n%s", sub, tc.name, plain)
				}
			}
		})
	}
}

func TestFocusRailNavigationAndThreadSwitch(t *testing.T) {
	fb := newFakeBackend()
	m := New(context.Background(), fb, Options{CWD: "/work/waypoint"})
	defer m.Close()

	m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	m.Update(dirLoadedMsg{seq: m.dirSeq, threads: fb.threads, workspaces: fb.workspaces})
	m.store.SetActiveThread("1")
	m.rail.Sync(m.store)
	m.rail.FocusActiveThread("1")

	// Tab on empty composer focuses the rail immediately on the first Update.
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.Focus() != FocusRail {
		t.Fatalf("expected FocusRail after Tab on empty composer, got %v", m.Focus())
	}

	// Move down to collapsed "hush" workspace (past thread "2") and expand with right arrow.
	for range 2 {
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	if m.store.ExpandedWorkspaceID != "git:/work/hush/.git" {
		t.Fatalf("expected hush workspace expanded, got %q", m.store.ExpandedWorkspaceID)
	}

	// Move down onto thread "3" ("code look") and press Enter to switch immediately.
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.store.ActiveThreadID != "3" {
		t.Fatalf("expected active thread 3 immediately on Enter, got %q", m.store.ActiveThreadID)
	}
	if cmd == nil {
		t.Fatal("expected backend watch cmd batch on thread switch")
	}

	// Esc from rail returns to composer immediately.
	m.setFocus(FocusRail)
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.Focus() != FocusComposer {
		t.Fatalf("expected FocusComposer after Esc, got %v", m.Focus())
	}
}

func TestNewThreadFromRailAndPromptSubmit(t *testing.T) {
	fb := newFakeBackend()
	m := New(context.Background(), fb, Options{CWD: "/work/waypoint"})
	defer m.Close()

	m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	m.Update(dirLoadedMsg{seq: m.dirSeq, threads: fb.threads, workspaces: fb.workspaces})
	m.store.SetActiveThread("1")
	m.rail.Sync(m.store)

	// Focus rail and press '+' to create a thread in waypoint.
	m.setFocus(FocusRail)
	_, cmd := m.Update(tea.KeyPressMsg{Text: "+", Code: '+'})
	if cmd == nil {
		t.Fatal("expected CreateThreadMsg cmd on +")
	}
	ct, ok := cmd().(CreateThreadMsg)
	if !ok || ct.CWD != "/work/waypoint" {
		t.Fatalf("expected CreateThreadMsg for /work/waypoint, got %#v", ct)
	}

	// Submit a prompt from composer.
	m.setFocus(FocusComposer)
	m.threadView.composer.SetValue("Explain the retry policy")
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected SubmitPromptMsg cmd on Enter")
	}
	sp, ok := cmd().(SubmitPromptMsg)
	if !ok || sp.Text != "Explain the retry policy" {
		t.Fatalf("unexpected submit msg: %#v", sp)
	}
	_, subCmd := m.Update(sp)
	if subCmd == nil {
		t.Fatal("expected backend submit cmd")
	}
	res := subCmd()
	if sr, ok := res.(submitResultMsg); !ok || sr.err != nil {
		t.Fatalf("unexpected submit result: %#v", res)
	}
	if len(fb.submitted) != 1 || fb.submitted[0].ThreadID != "1" {
		t.Fatalf("expected 1 submitted prompt on thread 1, got %#v", fb.submitted)
	}
}

func TestPerMessageRenderCachePreservedAcrossStreaming(t *testing.T) {
	fb := newFakeBackend()
	m := New(context.Background(), fb, Options{CWD: "/work/waypoint"})
	defer m.Close()

	m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	m.store.SetActiveThread("1")
	st := fb.states["1"]
	st.Window.Entries = fb.entries["1"]
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 1, State: st}, time.Now())

	_ = m.View()
	initialCacheSize := len(m.threadView.cache)
	if initialCacheSize == 0 {
		t.Fatal("expected entries to populate per-message render cache")
	}

	// Streaming update should keep the exact same cached historical entries.
	st.Streaming = &sdk.Streaming{Attempt: 1, Blocks: []sdk.Block{{Type: "text", Text: "Streaming chunk 1"}}}
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 2, State: st}, time.Now())
	_ = m.View()
	if len(m.threadView.cache) != initialCacheSize {
		t.Fatalf("expected historical cache size %d unchanged during streaming, got %d", initialCacheSize, len(m.threadView.cache))
	}

	// Resizing evicts stale-width entries so the cache stays bounded while caching the new width.
	m.Update(tea.WindowSizeMsg{Width: 160, Height: 30})
	_ = m.View()
	if len(m.threadView.cache) != initialCacheSize {
		t.Fatalf("expected cache evicted to bounded size %d on resize, got %d", initialCacheSize, len(m.threadView.cache))
	}
	for key, entry := range m.threadView.cache {
		for _, row := range entry.lines {
			if got := text.Width(row); got != m.mainWidth() {
				t.Fatalf("entry %s kept width %d after resize to %d", key.entryID, got, m.mainWidth())
			}
		}
	}
}

func TestDoubleEscStopsRunningThreadAndHelpOverlay(t *testing.T) {
	fb := newFakeBackend()
	m := New(context.Background(), fb, Options{CWD: "/work/hush"})
	defer m.Close()

	m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	m.store.SetActiveThread("3")
	st := fb.states["3"]
	st.Window.Entries = fb.entries["3"]
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 1, State: st}, time.Now())

	// First Esc arms stop without aborting.
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if cmd != nil {
		t.Fatalf("first Esc should only arm stop, got cmd")
	}
	// Second Esc emits AbortThreadMsg.
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if cmd == nil {
		t.Fatal("second Esc should emit AbortThreadMsg")
	}
	if _, ok := cmd().(AbortThreadMsg); !ok {
		t.Fatal("expected AbortThreadMsg")
	}

	// '?' on empty composer toggles full help overlay, 'esc' closes it.
	_, cmd = m.Update(tea.KeyPressMsg{Text: "?", Code: '?'})
	drainCmds(t, m, cmd, 2)
	if !m.showHelp {
		t.Fatal("expected showHelp=true after '?'")
	}
	v := m.View()
	assertFrameGeometry(t, v.Content, 140, 30)
	if !strings.Contains(ansi.Strip(v.Content), "Composer keys") {
		t.Fatalf("expected full help overlay in view")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.showHelp {
		t.Fatal("expected Esc to close help overlay")
	}
}

func TestRailCapsThreadsStaysCollapsedAndScrollsWithMouse(t *testing.T) {
	fb := newFakeBackend()
	// Add 12 threads to waypoint so it exceeds defaultVisibleThreads (5).
	fb.threads = nil
	fb.workspaces = nil
	for i := range 12 {
		id := sdk.ID(string(rune('1'+i/10)) + string(rune('0'+i%10)))
		fb.threads = append(fb.threads, sdk.ThreadDirectoryRow{
			ID:            id,
			Title:         "Thread item " + string(id),
			Status:        "done",
			LastMessageMS: uint64(10000 - i*100),
			Checkout:      &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/waypoint", Branch: "hush/very-long-managed-worktree-branch-name-f9028deb-bf85-4b49-8a5e-61757bb69e0d"},
		})
		fb.workspaces = append(fb.workspaces, &sdk.ThreadWorkspace{ID: "git:/work/waypoint/.git", Name: "waypoint"})
	}
	// Add 15 other workspaces so the rail needs scrolling at height 16.
	for i := range 15 {
		id := sdk.ID(string(rune('3'+i/10)) + string(rune('0'+i%10)))
		name := "repo-" + string(id)
		fb.threads = append(fb.threads, sdk.ThreadDirectoryRow{
			ID:            id,
			Title:         "Work in " + name,
			Status:        "idle",
			LastMessageMS: uint64(5000 - i*10),
			Checkout:      &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/" + name},
		})
		fb.workspaces = append(fb.workspaces, &sdk.ThreadWorkspace{ID: "git:/work/" + name + "/.git", Name: name})
	}

	m := New(context.Background(), fb, Options{CWD: "/work/waypoint"})
	defer m.Close()

	m.Update(tea.WindowSizeMsg{Width: 140, Height: 24})
	m.Update(dirLoadedMsg{seq: m.dirSeq, threads: fb.threads, workspaces: fb.workspaces})
	m.store.SetActiveThread("10")
	m.rail.Sync(m.store)

	plain := ansi.Strip(m.View().Content)
	// Expanded waypoint should show "older · 7" instead of dumping all 12 threads, leaving other workspaces visible,
	// and fold the remaining workspaces behind "more · 10".
	if !strings.Contains(plain, "older · 7") {
		t.Fatalf("expected 'older · 7' cap row in rail:\n%s", plain)
	}
	if !strings.Contains(plain, "more · 10") {
		t.Fatalf("expected 'more · 10' workspace fold row in rail:\n%s", plain)
	}
	if !strings.Contains(plain, "repo-30") {
		t.Fatalf("expected sibling workspaces to remain visible in rail:\n%s", plain)
	}
	// Long branch name must not crush the active thread title to 8 chars.
	if !strings.Contains(plain, "Thread item 10") {
		t.Fatalf("expected full thread title in header despite long branch:\n%s", plain)
	}

	// Clicking the expanded waypoint row collapses it.
	_, cmd := m.Update(tea.MouseClickMsg{X: 4, Y: m.lastTopH + m.rail.wsScrollStartY, Button: tea.MouseLeft})
	drainCmds(t, m, cmd, 2)
	if m.store.ExpandedWorkspaceID != "" {
		t.Fatalf("expected waypoint collapsed on click, got %q", m.store.ExpandedWorkspaceID)
	}
	// Subsequent directory refresh must respect user collapse.
	m.Update(dirLoadedMsg{seq: m.dirSeq, threads: fb.threads, workspaces: fb.workspaces})
	if m.store.ExpandedWorkspaceID != "" {
		t.Fatalf("expected collapsed workspace to stay collapsed after refresh, got %q", m.store.ExpandedWorkspaceID)
	}

	// Expanding "more · 10" exposes all workspaces; mouse wheel down scrolls the rail list.
	m.Update(ToggleShowAllWorkspacesMsg{})
	_ = m.View()
	beforeScroll := m.rail.scroll
	m.Update(tea.MouseWheelMsg{X: 4, Y: 5, Button: tea.MouseWheelDown})
	if m.rail.scroll <= beforeScroll {
		t.Fatalf("expected rail scroll to advance on mouse wheel down, got %d -> %d", beforeScroll, m.rail.scroll)
	}
}

func TestFooterBarAndHeaderDeduplication(t *testing.T) {
	fb := newFakeBackend()
	m := New(context.Background(), fb, Options{CWD: "/work/waypoint"})
	defer m.Close()

	m.Update(helloMsg{hello: sdk.Hello{Version: 1, Epoch: "e1"}})
	m.Update(dirLoadedMsg{seq: m.dirSeq, threads: fb.threads, workspaces: fb.workspaces})
	st := fb.states["1"]
	st.Window.Entries = fb.entries["1"]
	m.store.SetActiveThread("1")
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 1, State: st}, time.Now())
	m.store.ApplyGitDiff(sdk.GitDiffUpdate{Revision: "rev-1", Summary: fb.gitDiffs["1"]})
	m.store.ApplyIntro(fb.intro)
	m.rail.Sync(m.store)

	cases := []struct {
		name   string
		w, h   int
		layout LayoutMode
	}{
		{name: "wide", w: 140, h: 32, layout: LayoutWide},
		{name: "narrow", w: 80, h: 24, layout: LayoutNarrow},
		{name: "tiny", w: 50, h: 20, layout: LayoutTiny},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m.setFocus(FocusComposer)
			m.showHelp = false
			m.Update(tea.WindowSizeMsg{Width: tc.w, Height: tc.h})
			if m.Layout() != tc.layout {
				t.Fatalf("got layout %v, want %v", m.Layout(), tc.layout)
			}

			// 1. Composer focused: no bottom footer rule or hint row; screen ends at composer.
			// Compact header (narrow/tiny) shows "tab ▸ rail" once on the right after ctx;
			// wide header does not show "tab ▸ rail" since the rail is already open on the left.
			vComposer := m.View()
			assertFrameGeometry(t, vComposer.Content, tc.w, tc.h)
			plainComposer := ansi.Strip(vComposer.Content)
			composerLines := strings.Split(plainComposer, "\n")

			headerLine := composerLines[0]
			switch tc.layout {
			case LayoutWide:
				if !strings.Contains(headerLine, "ctx") {
					t.Errorf("header in wide mode should include ctx, got %q", headerLine)
				}
				if strings.Contains(composerLines[tc.h-4], "ctx") {
					t.Errorf("wide status line must not duplicate ctx, got %q", composerLines[tc.h-4])
				}
				lowerHeader := strings.ToLower(headerLine)
				if strings.Contains(lowerHeader, "tab") || strings.Contains(lowerHeader, "rail") {
					t.Errorf("wide header must not contain tab/rail hint, got %q", headerLine)
				}
			case LayoutNarrow:
				if strings.Contains(strings.ToLower(headerLine), "tab") {
					t.Errorf("narrow header must not contain 'tab', got %q", headerLine)
				}
				if !strings.Contains(headerLine, "HUSH") || !strings.Contains(headerLine, "ctx") {
					t.Errorf("narrow header should show HUSH + ctx, got %q", headerLine)
				}
				if strings.Contains(composerLines[tc.h-4], "ctx") {
					t.Errorf("narrow status line must not duplicate ctx, got %q", composerLines[tc.h-4])
				}
			case LayoutTiny:
				if strings.Contains(headerLine, "tab") || strings.Contains(headerLine, "ctx") {
					t.Errorf("tiny header should show breadcrumb + counts only, got %q", headerLine)
				}
				if !strings.Contains(composerLines[tc.h-4], "ctx 31%") {
					t.Errorf("tiny status line should include ctx, got %q", composerLines[tc.h-4])
				}
			}

			// Main column extends to the bottom edge: status (h-4) + framed composer (h-3..h-1), no full-width footer.
			statusLine := composerLines[tc.h-4]
			if !strings.Contains(statusLine, "claude-opus-4 max") {
				t.Fatalf("expected status bar with model pill on row %d in %s mode, got %q", tc.h-4, tc.name, statusLine)
			}
			if strings.Contains(statusLine, "IDLE") || strings.Contains(statusLine, "Stopped") {
				t.Fatalf("idle status line must show nothing on the left, got %q", statusLine)
			}
			composerPromptLine := composerLines[tc.h-2]
			if !strings.Contains(composerPromptLine, "you ›") || !strings.Contains(composerPromptLine, "Message…  ·  ? keys") {
				t.Fatalf("expected composer prompt + placeholder on row %d in %s mode, got %q\nfull:\n%s", tc.h-2, tc.name, composerPromptLine, plainComposer)
			}

			wantBodyH := tc.h - 6 // Header(1) + gap(1) + status(1) + framedComposer(3) = 6
			if m.threadView.vpHeight != wantBodyH || m.threadView.vp.Height() != wantBodyH {
				t.Fatalf("composer body viewport height = (%d, vp=%d), want %d", m.threadView.vpHeight, m.threadView.vp.Height(), wantBodyH)
			}

			// 2. Rail focused: rail's last row shows contextual hints on Chrome; no full-width footer.
			m.setFocus(FocusRail)
			vRail := m.View()
			assertFrameGeometry(t, vRail.Content, tc.w, tc.h)
			plainRail := ansi.Strip(vRail.Content)
			railLines := strings.Split(plainRail, "\n")

			if m.threadView.vpHeight != wantBodyH || m.threadView.vp.Height() != wantBodyH {
				t.Fatalf("rail body viewport height = (%d, vp=%d), want %d", m.threadView.vpHeight, m.threadView.vp.Height(), wantBodyH)
			}
			lastRailLine := railLines[tc.h-1]
			for _, hint := range []string{"←→ fold", "+ new"} {
				if !strings.Contains(lastRailLine, hint) {
					t.Errorf("expected rail last-row hint %q on bottom row in %s mode, got %q", hint, tc.name, lastRailLine)
				}
			}
			if tc.layout == LayoutWide && !strings.Contains(railLines[tc.h-2], "you ›") {
				t.Errorf("expected main-column composer preserved beside rail on row %d in wide mode, got %q", tc.h-2, railLines[tc.h-2])
			}
			if tc.layout != LayoutWide && strings.Contains(ansi.Cut(railLines[tc.h-2], 0, min(m.railWidth(), tc.w)), "you ›") {
				t.Errorf("composer must not extend under narrow/tiny drawer on row %d: %q", tc.h-2, railLines[tc.h-2])
			}

			// 3. Returning focus to composer hides rail hints cleanly.
			m.setFocus(FocusComposer)
			vBack := m.View()
			assertFrameGeometry(t, vBack.Content, tc.w, tc.h)
			backLines := strings.Split(ansi.Strip(vBack.Content), "\n")
			if !strings.Contains(backLines[tc.h-2], "you ›") || strings.Contains(backLines[tc.h-1], "↵ open") {
				t.Errorf("expected composer and hidden rail hints after returning focus in %s mode", tc.name)
			}

			// 4. Help overlay keeps matching footer rule + contextual help footer and exact geometry.
			m.showHelp = true
			vHelp := m.View()
			assertFrameGeometry(t, vHelp.Content, tc.w, tc.h)
			helpLines := strings.Split(ansi.Strip(vHelp.Content), "\n")
			if !strings.Contains(helpLines[tc.h-2], "────") {
				t.Errorf("expected footer rule above help footer on row %d in %s mode, got %q", tc.h-2, tc.name, helpLines[tc.h-2])
			}
			if !strings.Contains(helpLines[tc.h-1], "esc close · ? hide") {
				t.Errorf("expected help overlay footer 'esc close · ? hide' in %s mode, got %q", tc.name, helpLines[tc.h-1])
			}
			m.showHelp = false
		})
	}

	// Verify multi-line composer dynamically accounts for Header (1) + gap (1) + status (1) + 5 framed composer rows = 8.
	m.setFocus(FocusComposer)
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.Update(tea.PasteMsg{Content: "line one\nline two\nline three"})
	vMulti := m.View()
	assertFrameGeometry(t, vMulti.Content, 80, 24)
	if want := 24 - 1 - 7; m.threadView.vpHeight != want {
		t.Fatalf("multi-line composer vpHeight = %d, want %d", m.threadView.vpHeight, want)
	}
	multiLines := strings.Split(ansi.Strip(vMulti.Content), "\n")
	if !strings.Contains(multiLines[24-4], "you ›") || !strings.Contains(multiLines[24-2], "line three") {
		t.Fatalf("expected 3-line framed composer at bottom edge, got rows %q / %q", multiLines[24-4], multiLines[24-2])
	}
	m.setFocus(FocusRail)
	vMultiRail := m.View()
	assertFrameGeometry(t, vMultiRail.Content, 80, 24)
	if want := 24 - 1 - 7; m.threadView.vpHeight != want {
		t.Fatalf("multi-line composer + rail vpHeight = %d, want %d", m.threadView.vpHeight, want)
	}
}

func TestFooterKeyWeightsUniformAndLabelsDimmer(t *testing.T) {
	palettes := []struct {
		name string
		pal  func() theme.Palette
	}{
		{
			name: "no-osc-terminal",
			pal: func() theme.Palette {
				p := theme.Palette{TrueColor: true}
				p.Refresh(theme.NamedTheme{Name: theme.TerminalName}, theme.FillAuto)
				return p
			},
		},
		{
			name: "dark-terminal-osc",
			pal: func() theme.Palette {
				p := theme.Palette{
					TrueColor:  true,
					Background: color.NRGBA{R: 0x1e, G: 0x1e, B: 0x2e, A: 255},
					Foreground: color.NRGBA{R: 0xcd, G: 0xd6, B: 0xf4, A: 255},
				}
				p.Refresh(theme.NamedTheme{Name: theme.TerminalName}, theme.FillOn)
				return p
			},
		},
		{
			name: "panther-preset",
			pal: func() theme.Palette {
				p := theme.Palette{
					TrueColor:  true,
					Background: color.NRGBA{R: 0x18, G: 0x16, B: 0x22, A: 255},
					Foreground: color.NRGBA{R: 0xe6, G: 0xe1, B: 0xf5, A: 255},
				}
				preset, _ := theme.Preset("panther")
				p.Refresh(preset, theme.FillOn)
				return p
			},
		},
	}

	for _, tc := range palettes {
		t.Run(tc.name, func(t *testing.T) {
			pal := tc.pal()
			cKeys := DefaultComposerKeys("tab")
			rKeys := DefaultRailKeys()
			tv := NewThreadViewModel(cKeys, rKeys, &pal)
			tv.SetSize(100, 24)

			composerFooter := tv.RenderFooter(&pal, FocusComposer, 100)
			if plain := ansi.Strip(composerFooter); !strings.Contains(plain, "tab rail · ctrl+n new thread · enter send · ? keys") {
				t.Fatalf("unexpected composer footer text: %q", plain)
			}

			// Verify every key renders with the exact same lipgloss style output,
			// and descriptions/separators render with a distinct dimmer style.
			st := pal.HelpStyles()
			keyTokens := []string{"tab", "ctrl+n", "enter", "?"}
			for _, tok := range keyTokens {
				wantStyled := st.ShortKey.Inline(true).Render(tok)
				if !strings.Contains(composerFooter, wantStyled) {
					t.Errorf("expected key %q styled as %q in footer %q", tok, wantStyled, composerFooter)
				}
			}
			// Ensure ShortKey has uniform foreground/weight and never differs between keys,
			// and ShortDesc / ShortSeparator are dimmer than ShortKey.
			styledKey := st.ShortKey.Inline(true).Render("X")
			styledDesc := st.ShortDesc.Inline(true).Render("X")
			styledSep := st.ShortSeparator.Inline(true).Render("X")
			if styledKey == styledDesc {
				t.Errorf("expected descriptions to be styled dimmer than keys, both rendered %q", styledKey)
			}
			if styledDesc != styledSep {
				t.Errorf("expected separator style %q to match quiet description style %q", styledSep, styledDesc)
			}
			if !strings.Contains(composerFooter, st.ShortSeparator.Inline(true).Render(" · ")) {
				t.Errorf("expected quiet ' · ' separator in composer footer: %q", composerFooter)
			}

			// Rail and help footers must use the exact same styling.
			railFooter := tv.RenderFooter(&pal, FocusRail, 100)
			for _, tok := range []string{"↵", "+", "x", "/", "?"} {
				wantStyled := st.ShortKey.Inline(true).Render(tok)
				if !strings.Contains(railFooter, wantStyled) {
					t.Errorf("expected rail key %q styled as %q in footer %q", tok, wantStyled, railFooter)
				}
			}
			helpPanel := tv.RenderFullHelp(&pal, FocusComposer, 100)
			helpFooter := helpPanel[len(helpPanel)-1]
			for _, tok := range []string{"esc", "?"} {
				wantStyled := st.ShortKey.Inline(true).Render(tok)
				if !strings.Contains(helpFooter, wantStyled) {
					t.Errorf("expected help key %q styled as %q in footer %q", tok, wantStyled, helpFooter)
				}
			}
		})
	}
}

func TestAbortedTurnRendersSingleDimStoppedMarkerAndEmptyStatus(t *testing.T) {
	darkPalette := func(m *Model) {
		m.palette.Background = color.NRGBA{R: 0x1e, G: 0x1e, B: 0x2e, A: 255}
		m.palette.Foreground = color.NRGBA{R: 0xcd, G: 0xd6, B: 0xf4, A: 255}
		m.palette.Refresh(m.activeTheme, theme.FillOff)
		m.threadView.SyncTheme(&m.palette)
	}

	t.Run("aborted-entry-and-failure-deduplicated", func(t *testing.T) {
		fb := newFakeBackend()
		m := New(context.Background(), fb, Options{CWD: "/work/waypoint"})
		defer m.Close()
		darkPalette(m)

		m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
		m.Update(dirLoadedMsg{seq: m.dirSeq, threads: fb.threads, workspaces: fb.workspaces})
		m.store.SetActiveThread("1")

		ts := time.Date(2026, 4, 1, 14, 35, 0, 0, time.Local)
		st := sdk.State{
			Thread: sdk.Thread{ID: "1"},
			Agent:  sdk.Agent{Model: &sdk.Model{Provider: "anthropic", ModelID: "claude-opus-4"}, ThinkingLevel: "high", CWD: "/work/waypoint"},
			Failure: &sdk.Failure{
				TaskID: "55",
				Reason: "aborted",
			},
			Window: sdk.TranscriptWindow{
				Entries: []sdk.Entry{
					{
						ID: "10", ThreadID: "1", Kind: "pi.user",
						Messages: []sdk.Message{{
							Role:        "user",
							TimestampMS: uint64(ts.UnixMilli()),
							Blocks:      []sdk.Block{{Type: "text", Text: "Run a long check"}},
						}},
					},
					{
						ID: "11", ThreadID: "1", Kind: "model",
						Messages: []sdk.Message{{
							Role:        "assistant",
							TimestampMS: uint64(ts.UnixMilli()),
							StopReason:  "aborted",
							Error:       "Request was aborted",
						}},
					},
				},
			},
		}
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 1, State: st}, ts)
		m.Update(abortResultMsg{threadID: "1", err: nil})

		v := m.View()
		assertFrameGeometry(t, v.Content, 120, 24)
		plain := ansi.Strip(v.Content)

		if count := strings.Count(plain, "■ stopped"); count != 1 {
			t.Fatalf("expected exactly 1 '■ stopped' marker, got %d:\n%s", count, plain)
		}
		if strings.Contains(plain, "✗ aborted") || strings.Contains(plain, "Request was aborted") {
			t.Fatalf("aborted turn must not render red error text:\n%s", plain)
		}
		if !strings.Contains(plain, "14:35") {
			t.Fatalf("expected timestamp 14:35 alongside '■ stopped':\n%s", plain)
		}

		// Verify the '■ stopped' line uses RoleQuiet and NOT RoleError.
		errInk := m.palette.Roles[theme.RoleError].Ink.Start
		quietInk := m.palette.Roles[theme.RoleQuiet].Ink.Start
		var stoppedRaw string
		for _, line := range strings.Split(v.Content, "\n") {
			if strings.Contains(ansi.Strip(line), "■ stopped") {
				stoppedRaw = line
				break
			}
		}
		if stoppedRaw == "" {
			t.Fatal("could not locate raw '■ stopped' line")
		}
		if errInk != "" && strings.Contains(stoppedRaw, errInk) {
			t.Errorf("'■ stopped' must not use error (red) role: %q", stoppedRaw)
		}
		if quietInk != "" && !strings.Contains(stoppedRaw, quietInk) {
			t.Errorf("'■ stopped' should use quiet role %q: %q", quietInk, stoppedRaw)
		}

		// Status bar above framed composer (row h-5 in Band 3) must have empty left side when idle/stopped.
		lines := strings.Split(plain, "\n")
		statusLine := lines[24-5]
		if strings.Contains(statusLine, "Stopped") || strings.Contains(statusLine, "aborted") || strings.Contains(statusLine, "IDLE") {
			t.Errorf("status line must show nothing on left when idle/stopped, got %q", statusLine)
		}
		if !strings.HasPrefix(statusLine, "   ") {
			t.Errorf("expected empty left side on idle/stopped status line, got %q", statusLine)
		}
		if m.store.Threads["1"].Status == "failed" {
			t.Errorf("aborted thread must not have status 'failed', got %q", m.store.Threads["1"].Status)
		}
	})

	t.Run("aborted-failure-without-committed-assistant-entry", func(t *testing.T) {
		fb := newFakeBackend()
		m := New(context.Background(), fb, Options{CWD: "/work/waypoint"})
		defer m.Close()
		darkPalette(m)

		m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
		m.store.SetActiveThread("1")
		ts := time.Date(2026, 4, 1, 9, 12, 0, 0, time.Local)
		st := sdk.State{
			Thread:  sdk.Thread{ID: "1"},
			Failure: &sdk.Failure{TaskID: "56", Reason: "aborted"},
			Window: sdk.TranscriptWindow{
				Entries: []sdk.Entry{{
					ID: "10", ThreadID: "1", Kind: "pi.user",
					Messages: []sdk.Message{{
						Role:        "user",
						TimestampMS: uint64(ts.UnixMilli()),
						Blocks:      []sdk.Block{{Type: "text", Text: "Cancel before reply"}},
					}},
				}},
			},
		}
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 1, State: st}, ts)

		v := m.View()
		plain := ansi.Strip(v.Content)
		if count := strings.Count(plain, "■ stopped"); count != 1 {
			t.Fatalf("expected 1 '■ stopped' marker, got %d:\n%s", count, plain)
		}
		if !strings.Contains(plain, "09:12") {
			t.Fatalf("expected 09:12 timestamp on stopped marker:\n%s", plain)
		}
		if strings.Contains(plain, "✗ aborted") {
			t.Fatalf("must not render '✗ aborted':\n%s", plain)
		}
	})

	t.Run("real-error-remains-in-error-role", func(t *testing.T) {
		fb := newFakeBackend()
		m := New(context.Background(), fb, Options{CWD: "/work/waypoint"})
		defer m.Close()
		darkPalette(m)

		m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
		m.Update(dirLoadedMsg{seq: m.dirSeq, threads: fb.threads, workspaces: fb.workspaces})
		m.store.SetActiveThread("1")
		ts := time.Date(2026, 4, 1, 10, 0, 0, 0, time.Local)
		st := sdk.State{
			Thread:  sdk.Thread{ID: "1"},
			Failure: &sdk.Failure{TaskID: "57", Reason: "model_error", Detail: "upstream timeout"},
			Window: sdk.TranscriptWindow{
				Entries: []sdk.Entry{{
					ID: "10", ThreadID: "1", Kind: "model",
					Messages: []sdk.Message{{
						Role:        "assistant",
						TimestampMS: uint64(ts.UnixMilli()),
						StopReason:  "error",
						Error:       "429 rate limited",
					}},
				}},
			},
		}
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 1, State: st}, ts)

		v := m.View()
		plain := ansi.Strip(v.Content)
		if !strings.Contains(plain, "429 rate limited") || !strings.Contains(plain, "✗ model_error: upstream timeout") {
			t.Fatalf("expected real errors rendered in transcript:\n%s", plain)
		}
		errInk := m.palette.Roles[theme.RoleError].Ink.Start
		if errInk != "" && !strings.Contains(v.Content, errInk) {
			t.Errorf("expected real error to render with error (red) role %q", errInk)
		}
		if m.store.Threads["1"].Status != "failed" {
			t.Errorf("expected failed thread status, got %q", m.store.Threads["1"].Status)
		}
	})
}

func TestClientSlashCommands(t *testing.T) {
	setup := func(t *testing.T) (*Model, *fakeBackend) {
		t.Helper()
		fb := newFakeBackend()
		m := New(context.Background(), fb, Options{CWD: "/work/waypoint"})
		m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
		m.Update(dirLoadedMsg{seq: m.dirSeq, threads: fb.threads, workspaces: fb.workspaces})
		m.store.SetActiveThread("1")
		m.rail.Sync(m.store)
		return m, fb
	}

	submitText := func(t *testing.T, m *Model, input string) tea.Msg {
		t.Helper()
		m.threadView.composer.SetValue(input)
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if cmd == nil {
			return nil
		}
		msg := cmd()
		_, next := m.Update(msg)
		if next == nil {
			return msg
		}
		return next()
	}

	for _, cmdStr := range []string{"/commands", "/hotkeys"} {
		t.Run("palette_"+cmdStr, func(t *testing.T) {
			m, fb := setup(t)
			defer m.Close()

			submitText(t, m, cmdStr)
			if m.Overlay() != OverlayPalette {
				t.Fatalf("expected %s to open command palette overlay, got %v", cmdStr, m.Overlay())
			}
			if !m.threadView.ComposerEmpty() {
				t.Fatalf("expected composer cleared after %s", cmdStr)
			}
			if len(fb.submitted) != 0 {
				t.Fatalf("expected no Submit call for %s, got %#v", cmdStr, fb.submitted)
			}
		})
	}
	for _, cmdStr := range []string{"/help", "/HELP"} {
		t.Run("help_"+cmdStr, func(t *testing.T) {
			m, fb := setup(t)
			defer m.Close()

			submitText(t, m, cmdStr)
			if !m.showHelp {
				t.Fatalf("expected %s to open help overlay", cmdStr)
			}
			if !m.threadView.ComposerEmpty() {
				t.Fatalf("expected composer cleared after %s", cmdStr)
			}
			if len(fb.submitted) != 0 {
				t.Fatalf("expected no Submit call for %s, got %#v", cmdStr, fb.submitted)
			}
		})
	}

	t.Run("new", func(t *testing.T) {
		m, fb := setup(t)
		defer m.Close()

		res := submitText(t, m, "/new")
		created, ok := res.(threadCreatedMsg)
		if !ok || created.err != nil {
			t.Fatalf("expected threadCreatedMsg from /new, got %#v", res)
		}
		if !m.threadView.ComposerEmpty() {
			t.Fatal("expected composer cleared after /new")
		}
		if len(fb.createdCWDs) != 1 || fb.createdCWDs[0] != "/work/waypoint" {
			t.Fatalf("expected /new to create thread in focused workspace /work/waypoint, got %#v", fb.createdCWDs)
		}
		if len(fb.submitted) != 0 {
			t.Fatalf("expected no Submit call for /new, got %#v", fb.submitted)
		}
	})

	for _, cmdStr := range []string{"/quit", "/exit"} {
		t.Run("quit_"+cmdStr, func(t *testing.T) {
			m, fb := setup(t)
			defer m.Close()

			res := submitText(t, m, cmdStr)
			if _, ok := res.(tea.QuitMsg); !ok {
				t.Fatalf("expected tea.QuitMsg from %s, got %#v", cmdStr, res)
			}
			if len(fb.submitted) != 0 {
				t.Fatalf("expected no Submit call for %s, got %#v", cmdStr, fb.submitted)
			}
		})
	}

	t.Run("unknown_command_not_submitted", func(t *testing.T) {
		m, fb := setup(t)
		defer m.Close()

		submitText(t, m, "/foo bar")
		if len(fb.submitted) != 0 {
			t.Fatalf("expected unknown command not to call Submit, got %#v", fb.submitted)
		}
		if !m.threadView.ComposerEmpty() {
			t.Fatal("expected composer cleared after unknown slash command")
		}
		if !strings.Contains(m.store.Notice, "Unknown command /foo") {
			t.Fatalf("expected quiet unknown-command notice, got %q", m.store.Notice)
		}
		if m.store.NoticeRole != theme.RoleQuiet {
			t.Fatalf("expected RoleQuiet for unknown command notice, got %v", m.store.NoticeRole)
		}
		plain := ansi.Strip(m.View().Content)
		if !strings.Contains(plain, "Unknown command /foo") {
			t.Fatalf("expected notice visible on status line:\n%s", plain)
		}
	})

	t.Run("skill_invocation_still_submits", func(t *testing.T) {
		m, fb := setup(t)
		defer m.Close()

		res := submitText(t, m, "/skill:foo check tests")
		sr, ok := res.(submitResultMsg)
		if !ok || sr.err != nil {
			t.Fatalf("expected submitResultMsg for /skill:foo, got %#v", res)
		}
		if len(fb.submitted) != 1 || fb.submitted[0].Text != "/skill:foo check tests" {
			t.Fatalf("expected /skill:foo submitted to backend, got %#v", fb.submitted)
		}
	})
}

func TestPhase3AttentionStatesCtrlJKAndConfigOptions(t *testing.T) {
	t0 := time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC)

	makeRows := func() ([]sdk.ThreadDirectoryRow, []*sdk.ThreadWorkspace) {
		rows := []sdk.ThreadDirectoryRow{
			{ID: "1", Title: "code look", Status: "done", LastMessageMS: 5000, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/hush"}},
			{ID: "2", Title: "install runta-dev", Status: "idle", LastMessageMS: 4500, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/hush"}},
			{ID: "3", Title: "ask user", Status: "parked", LastMessageMS: 4000, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/francix"}},
			{ID: "4", Title: "tempo job", Status: "running", LastMessageMS: 3500, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/tempo"}},
			{ID: "5", Title: "canvas run", Status: "running", LastMessageMS: 3000, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/canvas"}},
			{ID: "6", Title: "quiet notes", Status: "idle", LastMessageMS: 2000, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/scratch"}},
			{ID: "7", Title: "failed deploy", Status: "failed", LastMessageMS: 1000, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/ops"}},
		}
		ws := []*sdk.ThreadWorkspace{
			{ID: "git:/work/hush/.git", Name: "hush"},
			{ID: "git:/work/hush/.git", Name: "hush"},
			{ID: "git:/work/francix/.git", Name: "francix"},
			{ID: "git:/work/tempo/.git", Name: "tempo"},
			{ID: "git:/work/canvas/.git", Name: "canvas"},
			{ID: "git:/work/scratch/.git", Name: "scratch"},
			{ID: "git:/work/ops/.git", Name: "ops"},
		}
		return rows, ws
	}

	t.Run("collapsed_workspace_attention_badges_and_unread_lifecycle", func(t *testing.T) {
		fb := newFakeBackend()
		rows, ws := makeRows()
		m := New(context.Background(), fb, Options{CWD: "/work/hush"})
		defer m.Close()

		m.now = t0
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
		m.Update(dirLoadedMsg{seq: m.dirSeq, threads: rows, workspaces: ws})
		m.store.SetActiveThread("1")
		m.rail.Sync(m.store)

		// Unselected threads must NOT appear in `open` or strip counts, but their workspaces show dim dots.
		if in, run, unread := m.store.AttentionCounts(); in != 0 || run != 0 || unread != 0 {
			t.Fatalf("expected (0, 0, 0) open counts before selecting other threads, got (%d, %d, %d)", in, run, unread)
		}
		for _, wsID := range []string{"git:/work/francix/.git", "git:/work/ops/.git", "git:/work/canvas/.git", "git:/work/tempo/.git"} {
			if !m.store.WorkspaceHasAttention(wsID) {
				t.Errorf("expected dim dot for unselected workspace with attention: %s", wsID)
			}
		}

		// Select threads into this session's `open` working set, then return to "1".
		for _, id := range []sdk.ID{"3", "7", "5", "4", "1"} {
			m.store.SetActiveThread(id)
		}
		// Advance clock 4 minutes and transition tempo job ("4") from running -> done after user left it.
		m.now = t0.Add(4 * time.Minute)
		m.store.ApplyDirectoryWatch(sdk.ThreadDirectoryReport{
			Revision: 2,
			Threads: []sdk.ThreadDirectoryRow{
				{ID: "4", Title: "tempo job", Status: "done", LastMessageMS: 6000},
			},
		}, m.now)
		m.rail.Sync(m.store)

		in, run, unread := m.store.AttentionCounts()
		if in != 2 || run != 1 || unread != 1 {
			t.Fatalf("expected attention counts (2, 1, 1), got (%d, %d, %d)", in, run, unread)
		}

		plain := ansi.Strip(m.View().Content)
		assertFrameGeometry(t, m.View().Content, 140, 30)
		// Virtual `open` workspace row shows selected threads with current state glyphs
		// (omitting workspace: prefix for threads in the current workspace, keeping it for others).
		for _, want := range []string{"▾ open", "⏎ francix:ask user", "⏎ ops:failed deploy", "◐ canvas:canvas run", "✓ tempo:tempo job", "code look", "⏎ 2 waiting · ctrl+j next"} {
			if !strings.Contains(plain, want) {
				t.Errorf("expected %q in view:\n%s", want, plain)
			}
		}
		if strings.Contains(plain, "hush:code look") {
			t.Errorf("expected current-workspace thread in open to omit 'hush:' prefix:\n%s", plain)
		}
		// Workspace rows must not show workspace-level attention glyphs or elapsed time (only dim dot).
		for _, line := range strings.Split(plain, "\n") {
			railPart := strings.Split(line, "│")[0]
			if strings.Contains(railPart, "▸ francix") || strings.Contains(railPart, "▸ tempo") || strings.Contains(railPart, "▸ canvas") || strings.Contains(railPart, "▸ scratch") {
				if strings.Contains(railPart, "input") || strings.Contains(railPart, "new") || strings.Contains(railPart, "◐") || strings.Contains(railPart, "⏎") || strings.Contains(railPart, "✓") {
					t.Errorf("workspace row must not show attention glyph/badge, got %q", railPart)
				}
			}
		}

		// Switching to tempo thread "4" clears its unread state.
		m.store.SetActiveThread("4")
		m.rail.Sync(m.store)
		if m.store.ThreadOpenAttention("4") != AttentionIdle {
			t.Fatalf("expected viewing unread thread 4 to clear unread state, got %v", m.store.ThreadOpenAttention("4"))
		}
	})

	t.Run("ctrl_j_and_ctrl_k_cycle_input_threads_and_alt_arrows_navigate", func(t *testing.T) {
		fb := newFakeBackend()
		rows, ws := makeRows()
		m := New(context.Background(), fb, Options{CWD: "/work/hush"})
		defer m.Close()

		m.now = t0
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
		m.Update(dirLoadedMsg{seq: m.dirSeq, threads: rows, workspaces: ws})
		// Open 1, 3, 7 in order, then return to 1.
		m.store.SetActiveThread("1")
		m.store.SetActiveThread("3")
		m.store.SetActiveThread("7")
		m.store.SetActiveThread("1")
		m.rail.Sync(m.store)

		// ctrl+j cycles through `open` in insertion order: 1 -> 3 -> 7 -> 1.
		m.Update(tea.KeyPressMsg{Code: 'j', Mod: tea.ModCtrl})
		if m.store.ActiveThreadID != "3" {
			t.Fatalf("expected ctrl+j to jump to thread 3, got %q", m.store.ActiveThreadID)
		}
		// Second ctrl+j jumps to next `open` row ("7" in ops).
		m.Update(tea.KeyPressMsg{Code: 'j', Mod: tea.ModCtrl})
		if m.store.ActiveThreadID != "7" {
			t.Fatalf("expected second ctrl+j to jump to thread 7, got %q", m.store.ActiveThreadID)
		}
		// ctrl+k jumps back to "3".
		m.Update(tea.KeyPressMsg{Code: 'k', Mod: tea.ModCtrl})
		if m.store.ActiveThreadID != "3" {
			t.Fatalf("expected ctrl+k to jump back to thread 3, got %q", m.store.ActiveThreadID)
		}

		// alt+up/down cycles threads inside hush.
		m.store.SetActiveThread("1")
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown, Mod: tea.ModAlt})
		if m.store.ActiveThreadID != "2" {
			t.Fatalf("expected alt+down to move from thread 1 to 2, got %q", m.store.ActiveThreadID)
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModAlt})
		if m.store.ActiveThreadID != "1" {
			t.Fatalf("expected alt+up to move back to thread 1, got %q", m.store.ActiveThreadID)
		}

		// alt+right moves to next workspace (francix -> thread 3).
		m.Update(tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModAlt})
		if m.store.FocusedWorkspaceID != "git:/work/francix/.git" || m.store.ActiveThreadID != "3" {
			t.Fatalf("expected alt+right to switch to francix/3, got %q/%q", m.store.FocusedWorkspaceID, m.store.ActiveThreadID)
		}
	})

	t.Run("sort_by_attention_and_plus_selected_only_options", func(t *testing.T) {
		fb := newFakeBackend()
		rows, ws := makeRows()
		m := New(context.Background(), fb, Options{
			CWD:                       "/work/hush",
			SortWorkspacesByAttention: true,
			PlusSelectedOnly:          true,
		})
		defer m.Close()

		m.now = t0
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
		m.Update(dirLoadedMsg{seq: m.dirSeq, threads: rows, workspaces: ws})
		m.store.SetActiveThread("1")
		m.rail.Sync(m.store)

		// With SortWorkspacesByAttention, input workspaces (francix/ops) sort ahead of idle hush.
		if len(m.store.Workspaces) < 2 {
			t.Fatal("expected multiple workspaces")
		}
		firstAtt, _ := m.store.WorkspaceAttention(m.store.Workspaces[0], t0)
		if firstAtt != AttentionInput {
			t.Fatalf("expected first workspace to have AttentionInput when sorted by attention, got %v (%s)", firstAtt, m.store.Workspaces[0].Name)
		}

		// With PlusSelectedOnly and composer focused, expanded workspace row hides "+".
		plain := ansi.Strip(m.View().Content)
		for _, line := range strings.Split(plain, "\n") {
			if strings.Contains(line, "▾ hush") {
				railPart := strings.Split(line, "│")[0]
				if strings.Contains(railPart, "+") {
					t.Errorf("expected '+' hidden when PlusSelectedOnly=true and rail unfocused, got %q", railPart)
				}
			}
		}
	})
}

func make26PlanFixture() ([]sdk.PlanSummary, map[string]sdk.Plan, map[string][]sdk.PlanRunRecord) {
	plans := []sdk.PlanSummary{
		// THIS WORKSPACE (/work/hush): 1 running, 2 partial, 4 pending = 7 open
		{ID: "p-run-1", Title: "Apply review simplifications to workspace trust, plan tools and coding tools", Revision: 3, Workspace: "/work/hush", Total: 8, Done: 7, Running: true},
		{ID: "p-part-1", Title: "Improve Hush delegate merge flow and bounded public log formatting", Revision: 2, Workspace: "/work/hush", Total: 5, Done: 4},
		{ID: "p-part-2", Title: "Live activity dashboard and terminal notification coalescing", Revision: 1, Workspace: "/work/hush", Total: 7, Done: 1},
		{ID: "p-pend-1", Title: "Pending plan one with a long descriptive title near sixty chars", Revision: 1, Workspace: "/work/hush", Total: 4, Done: 0},
		{ID: "p-pend-2", Title: "Pending plan two with a long descriptive title near sixty chars", Revision: 1, Workspace: "/work/hush", Total: 3, Done: 0},
		{ID: "p-pend-3", Title: "Pending plan three with a long descriptive title near sixty ch", Revision: 1, Workspace: "/work/hush", Total: 6, Done: 0},
		{ID: "p-pend-4", Title: "Pending plan four with a long descriptive title near sixty chr", Revision: 1, Workspace: "/work/hush", Total: 2, Done: 0},
		// OTHER workspaces: 1 running (canvas), 1 non-running open (tempo) -> total 9 open
		{ID: "p-other-run", Title: "Infinite Canvas layout engine and GPU viewport stabilization", Revision: 4, Workspace: "/work/canvas", Total: 6, Done: 3, Running: true},
		{ID: "p-other-idle", Title: "Tempo ingestion pipeline schema cleanup and query validation", Revision: 1, Workspace: "/work/tempo", Total: 5, Done: 2},
	}
	// 17 closed plans (total 9 + 17 = 26 plans)
	for i := range 17 {
		id := "p-closed-" + string(rune('a'+i))
		plans = append(plans, sdk.PlanSummary{
			ID:        id,
			Title:     "Archived historical plan " + id + " with roughly sixty characters of text",
			Revision:  1,
			Workspace: "/work/hush",
			Total:     4,
			Done:      4,
			Closed:    true,
		})
	}

	ro := true
	details := map[string]sdk.Plan{
		"p-run-1": {
			ID:        "p-run-1",
			Revision:  3,
			Title:     "Apply review simplifications to workspace trust, plan tools and coding tools",
			Workspace: "/work/hush",
			Steps: []sdk.PlanStep{
				{ID: "s1", Title: "Audit trust prompts", Prompt: "Check all trust prompts.", Status: "done"},
				{ID: "s2", Title: "Merge duplicate plan tools", Prompt: "Combine duplicate handlers.", Status: "done"},
				{ID: "s3", Title: "Simplify review delegation", Prompt: "Use read-only delegate.", Status: "done"},
				{ID: "s4", Title: "Drop unused coding flags", Prompt: "Remove dead options.", Status: "done"},
				{ID: "s5", Title: "Update tool descriptions", Prompt: "Clarify tool specs.", Status: "done"},
				{ID: "s6", Title: "Cover trust changes with tests", Prompt: "Add unit tests.", Status: "done"},
				{ID: "s7", Title: "Run the full suite", Prompt: "Verify go test passes.", Status: "done"},
				{
					ID: "s8", Title: "Final review pass", Prompt: "Check the diff against the plan before closing.", Status: "pending",
					Delegate: &sdk.PlanDelegate{ReadOnly: &ro, Model: "anthropic/claude-opus-4"},
				},
			},
			Runs: []sdk.PlanActiveRun{{ID: "900", ThreadID: "3", StepIDs: []string{"s8"}}},
		},
	}
	history := map[string][]sdk.PlanRunRecord{
		"p-run-1": {
			{ID: "900", Revision: 3, ThreadID: "3", StepIDs: []string{"s8"}, State: "running"},
			{ID: "899", Revision: 2, ThreadID: "3", StepIDs: []string{"s6", "s7"}, State: "finished"},
		},
	}
	return plans, details, history
}

func TestPhase4PlansAgentsAndPlanStepView(t *testing.T) {
	t0 := time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC)
	plans, details, history := make26PlanFixture()

	setup := func(t *testing.T, opts Options) (*Model, *fakeBackend) {
		t.Helper()
		fb := newFakeBackend()
		fb.plans = plans
		fb.planDetails = details
		fb.planHistory = history
		fb.subagents = map[sdk.ID][]sdk.Subagent{
			"3": {{
				ID:       "701",
				Title:    "reviewer",
				CWD:      "/work/hush",
				ReadOnly: true,
				Status:   "reading",
				Model:    "anthropic/claude-opus-4",
				Thinking: "high",
				Text:     "→ read plan r3\n→ diff 16 files\nComparing each hunk with its step...",
			}},
		}
		if opts.CWD == "" {
			opts.CWD = "/work/hush"
		}
		m := New(context.Background(), fb, opts)
		m.now = t0
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
		m.Update(dirLoadedMsg{seq: m.dirSeq, threads: fb.threads, workspaces: fb.workspaces})
		m.store.SetActiveThread("3")
		st := fb.states["3"]
		st.Window.Entries = fb.entries["3"]
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 1, State: st}, t0)
		m.store.ApplyPlans(sdk.PlanListUpdate{Plans: plans})
		m.store.ApplySubagents("3", sdk.SubagentUpdate{Workers: fb.subagents["3"]}, t0)
		m.now = t0.Add(66 * time.Second)
		m.rail.Sync(m.store)
		return m, fb
	}

	t.Run("collapsed_by_default_with_exact_counts_and_status_line_parity", func(t *testing.T) {
		m, _ := setup(t, Options{})
		defer m.Close()

		if m.store.PlansSectionExpanded || m.store.AgentsSectionExpanded {
			t.Fatal("expected PLANS and AGENTS collapsed by default")
		}
		v := m.View()
		assertFrameGeometry(t, v.Content, 140, 34)
		plain := ansi.Strip(v.Content)
		for _, want := range []string{"▸ PLANS", "◐ 2 · 9 open", "▸ AGENTS", "◐ 1", "↳ 1", "waiting on reviewer"} {
			if !strings.Contains(plain, want) {
				t.Errorf("expected %q in collapsed view:\n%s", want, plain)
			}
		}
	})

	t.Run("expanded_plans_and_agents_in_rail_hide_closed_and_truncate", func(t *testing.T) {
		m, _ := setup(t, Options{})
		defer m.Close()

		m.store.PlansSectionExpanded = true
		m.store.AgentsSectionExpanded = true
		m.rail.Sync(m.store)

		v := m.View()
		assertFrameGeometry(t, v.Content, 140, 34)
		plain := ansi.Strip(v.Content)
		for _, want := range []string{
			"▾ PLANS", "hush", "7/8", "4/5", "1/7", "+4 pending",
			"other · running", "canvas", "17 closed · ctrl+p",
			"▾ AGENTS", "reviewer", "hush · code look",
		} {
			if !strings.Contains(plain, want) {
				t.Errorf("expected %q in expanded rail:\n%s", want, plain)
			}
		}
		if strings.Contains(plain, "Archived historical plan") {
			t.Errorf("closed plans must never appear in the rail:\n%s", plain)
		}
	})

	t.Run("open_plan_from_rail_shows_steps_live_subagent_tail_history_full_and_restores_focus", func(t *testing.T) {
		m, _ := setup(t, Options{})
		defer m.Close()

		m.store.PlansSectionExpanded = true
		m.rail.Sync(m.store)
		m.setFocus(FocusRail)
		m.rail.FocusByKey("plan:p-run-1")

		// Enter on plan opens MainPlan while rail remains visible.
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if cmd == nil {
			t.Fatal("expected OpenPlanMsg on Enter")
		}
		op, ok := cmd().(OpenPlanMsg)
		if !ok || op.PlanID != "p-run-1" || op.FromRailKey != "plan:p-run-1" {
			t.Fatalf("unexpected OpenPlanMsg: %#v", op)
		}
		m.Update(op)
		m.store.ApplyPlanDetail("p-run-1", sdk.PlanUpdate{Snapshot: sdk.PlanSnapshot{Revision: "r1", Plan: details["p-run-1"]}})
		m.store.ApplyPlanHistory("p-run-1", "", sdk.PlanHistoryPage{Runs: history["p-run-1"]})
		m.planView.Open("p-run-1", op.FromRailKey, m.store.ActivePlan)

		if m.Mode() != MainPlan {
			t.Fatalf("expected MainPlan mode, got %v", m.Mode())
		}
		v := m.View()
		assertFrameGeometry(t, v.Content, 140, 34)
		plain := ansi.Strip(v.Content)
		for _, want := range []string{
			"WORKSPACES", "STEPS", "Final review pass", "running", "STEP 8 · RUNNING",
			"Comparing each hunk with its step...", "▸ read plan r3", "↳ reviewer",
		} {
			if !strings.Contains(plain, want) {
				t.Errorf("expected %q in plan step view:\n%s", want, plain)
			}
		}

		// 'h' toggles run history, 'esc' returns from history to steps.
		m.Update(tea.KeyPressMsg{Text: "h", Code: 'h'})
		if !strings.Contains(ansi.Strip(m.View().Content), "RUN HISTORY") {
			t.Fatal("expected RUN HISTORY after pressing h")
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		if !strings.Contains(ansi.Strip(m.View().Content), "STEP 8 · RUNNING") {
			t.Fatal("expected Esc to leave history back to steps")
		}

		// 'f' toggles full detail view, 'f' again toggles back.
		m.Update(tea.KeyPressMsg{Text: "f", Code: 'f'})
		if !m.planView.fullDetail {
			t.Fatal("expected f to enable fullDetail")
		}
		m.Update(tea.KeyPressMsg{Text: "f", Code: 'f'})
		if m.planView.fullDetail {
			t.Fatal("expected second f to disable fullDetail")
		}

		// Esc closes plan view back to MainThread AND returns rail focus to "plan:p-run-1".
		_, closeCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		drainCmds(t, m, closeCmd, 2)
		if m.Mode() != MainThread {
			t.Fatalf("expected MainThread after Esc, got %v", m.Mode())
		}
		if m.Focus() != FocusRail {
			t.Fatalf("expected focus returned to FocusRail, got %v", m.Focus())
		}
		if got := m.rail.items[m.rail.cursor].key(); got != "plan:p-run-1" {
			t.Fatalf("expected rail cursor restored to plan:p-run-1, got %q", got)
		}
	})

	t.Run("ctrl_p_opens_all_26_plans_and_auto_open_running_option", func(t *testing.T) {
		m, _ := setup(t, Options{AutoOpenRunningSections: true})
		defer m.Close()

		if !m.store.PlansSectionExpanded || !m.store.AgentsSectionExpanded {
			t.Fatal("expected AutoOpenRunningSections=true to auto-open running PLANS and AGENTS")
		}

		m.Update(tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
		if m.Mode() != MainPlansList {
			t.Fatalf("expected MainPlansList on ctrl+p, got %v", m.Mode())
		}
		v := m.View()
		assertFrameGeometry(t, v.Content, 140, 34)
		plain := ansi.Strip(v.Content)
		if !strings.Contains(plain, "ALL PLANS") || !strings.Contains(plain, "26 total") {
			t.Fatalf("expected ALL PLANS with 26 total:\n%s", plain)
		}
	})
}

func TestPhase5NarrowStripDrawerAndTinyMode(t *testing.T) {
	t0 := time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC)
	plans, details, history := make26PlanFixture()

	setup := func(t *testing.T, opts Options) *Model {
		t.Helper()
		fb := newFakeBackend()
		fb.plans = plans
		fb.planDetails = details
		fb.planHistory = history
		fb.threads = []sdk.ThreadDirectoryRow{
			{ID: "3", Title: "code look", Status: "running", LastMessageMS: 5000, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/hush"}},
			{ID: "4", Title: "ask user", Status: "parked", LastMessageMS: 4000, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/francix"}},
			{ID: "5", Title: "tempo job", Status: "done", LastMessageMS: 3500, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/tempo"}},
		}
		fb.workspaces = []*sdk.ThreadWorkspace{
			{ID: "git:/work/hush/.git", Name: "hush"},
			{ID: "git:/work/francix/.git", Name: "francix"},
			{ID: "git:/work/tempo/.git", Name: "tempo"},
		}
		fb.subagents = map[sdk.ID][]sdk.Subagent{
			"3": {{ID: "701", Title: "reviewer", CWD: "/work/hush", ReadOnly: true, Status: "reading"}},
		}
		if opts.CWD == "" {
			opts.CWD = "/work/hush"
		}
		m := New(context.Background(), fb, opts)
		m.now = t0
		m.Update(dirLoadedMsg{seq: m.dirSeq, threads: fb.threads, workspaces: fb.workspaces})
		// Open 4 (parked), 5 (will finish after user leaves), and 3 (running, current) in this session.
		m.store.SetActiveThread("4")
		m.store.SetActiveThread("5")
		m.store.SetActiveThread("3")
		m.store.MarkUnread("5")
		st := fb.states["3"]
		st.Window.Entries = fb.entries["3"]
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 1, State: st}, t0)
		m.store.ApplyPlans(sdk.PlanListUpdate{Plans: plans})
		m.store.ApplySubagents("3", sdk.SubagentUpdate{Workers: fb.subagents["3"]}, t0)
		m.rail.Sync(m.store)
		return m
	}

	t.Run("narrow_two_line_strip_and_dimmed_tab_drawer", func(t *testing.T) {
		m := setup(t, Options{})
		defer m.Close()

		// Configure dark OSC background so RoleQuiet emits a real dimmed RGB foreground.
		m.Update(tea.BackgroundColorMsg{Color: color.NRGBA{R: 0x1e, G: 0x1e, B: 0x2e, A: 255}})
		m.Update(tea.ForegroundColorMsg{Color: color.NRGBA{R: 0xcd, G: 0xd6, B: 0xf4, A: 255}})
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		if m.Layout() != LayoutNarrow {
			t.Fatalf("expected LayoutNarrow at 80 cols, got %v", m.Layout())
		}

		v := m.View()
		assertFrameGeometry(t, v.Content, 80, 24)
		plain := ansi.Strip(v.Content)
		lines := strings.Split(plain, "\n")

		// Line 1: unified Chrome header (HUSH + dot, breadcrumb, attention counts when ctx/spend absent).
		for _, want := range []string{"HUSH", "●", "code look · hush", "⏎1", "◐1", "✓1"} {
			if !strings.Contains(lines[0], want) {
				t.Errorf("narrow line 1 missing %q: %q", want, lines[0])
			}
		}
		if !strings.Contains(lines[22], "Message…  ·  ? keys") {
			t.Errorf("expected composer placeholder on row 22: %q", lines[22])
		}
		// Line 2: live plan + 7/8 + ↳ 1 agent; NO rule row between header and body.
		for _, want := range []string{"◐", "7/8", "↳ 1 agent"} {
			if !strings.Contains(lines[1], want) {
				t.Errorf("narrow line 2 missing %q: %q", want, lines[1])
			}
		}
		if strings.Contains(lines[2], "────") {
			t.Errorf("expected no rule row between header and body on line 2, got %q", lines[2])
		}

		// Tab opens rail drawer over body (rows 2..23), leaving header intact and showing rail hints on row 23.
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
		drainCmds(t, m, cmd, 2)
		if m.Focus() != FocusRail {
			t.Fatal("expected FocusRail after Tab")
		}
		vd := m.View()
		assertFrameGeometry(t, vd.Content, 80, 24)
		drawerPlain := ansi.Strip(vd.Content)
		drawerLines := strings.Split(drawerPlain, "\n")
		if !strings.Contains(drawerLines[0], "code look · hush") {
			t.Errorf("expected top header intact above drawer, got %q", drawerLines[0])
		}
		if !strings.Contains(drawerLines[2], "WORKSPACES") {
			t.Errorf("expected drawer WORKSPACES starting at body row 2, got %q", drawerLines[2])
		}
		// Verify dimmed background carries RoleQuiet ANSI prefix on the right slice of body.
		rawLines := strings.Split(vd.Content, "\n")
		quietStart := m.palette.Roles[theme.RoleQuiet].Ink.Start
		if quietStart != "" && !strings.Contains(rawLines[2], quietStart) {
			t.Errorf("expected dimmed background slice painted with RoleQuiet")
		}
		// Rail's last row shows contextual hints on Chrome.
		if !strings.Contains(drawerLines[23], "←→ fold") || !strings.Contains(drawerLines[23], "+ new") {
			t.Errorf("expected rail last-row hints when drawer open, got %q", drawerLines[23])
		}

		// Clicking outside drawer inside body closes it back to composer.
		m.Update(tea.MouseClickMsg{X: 40, Y: 5, Button: tea.MouseLeft})
		if m.Focus() != FocusComposer {
			t.Fatal("expected click outside drawer to close drawer")
		}
	})

	t.Run("narrow_strip_line2_omitted_when_idle_unless_strip_plan_always", func(t *testing.T) {
		// Idle plans only (no running plans, no active subagents).
		idlePlans := []sdk.PlanSummary{
			{ID: "p-part-1", Title: "Improve Hush delegate merge flow", Revision: 2, Workspace: "/work/hush", Total: 5, Done: 4},
		}
		mDefault := setup(t, Options{})
		defer mDefault.Close()
		mDefault.store.ApplyPlans(sdk.PlanListUpdate{Plans: idlePlans})
		mDefault.store.ApplySubagents("3", sdk.SubagentUpdate{}, t0)
		mDefault.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		linesDefault := strings.Split(ansi.Strip(mDefault.View().Content), "\n")
		if strings.Contains(linesDefault[1], "4/5") || strings.Contains(linesDefault[1], "────") {
			t.Fatalf("expected body directly on row 1 (no plan strip, no rule row) when idle, got row 1=%q", linesDefault[1])
		}

		mAlways := setup(t, Options{StripPlanAlways: true})
		defer mAlways.Close()
		mAlways.store.ApplyPlans(sdk.PlanListUpdate{Plans: idlePlans})
		mAlways.store.ApplySubagents("3", sdk.SubagentUpdate{}, t0)
		mAlways.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		linesAlways := strings.Split(ansi.Strip(mAlways.View().Content), "\n")
		if !strings.Contains(linesAlways[1], "4/5") {
			t.Fatalf("expected open plan on line 2 when StripPlanAlways=true, got row 1=%q", linesAlways[1])
		}
	})

	t.Run("tiny_mode_line1_only_and_full_width_drawer_plus_live_resize", func(t *testing.T) {
		m := setup(t, Options{})
		defer m.Close()

		m.Update(tea.WindowSizeMsg{Width: 50, Height: 20})
		if m.Layout() != LayoutTiny {
			t.Fatalf("expected LayoutTiny at 50 cols, got %v", m.Layout())
		}
		v := m.View()
		assertFrameGeometry(t, v.Content, 50, 20)
		lines := strings.Split(ansi.Strip(v.Content), "\n")
		if !strings.Contains(lines[0], "hush › code look") || !strings.Contains(lines[0], "⏎1") {
			t.Errorf("tiny line 1 should show breadcrumb + counts, got %q", lines[0])
		}
		if strings.Contains(lines[1], "────") || strings.Contains(lines[1], "7/8") {
			t.Errorf("tiny mode must omit line-2 strip and rule row, got %q", lines[1])
		}

		// Tab opens full-width drawer directly below header (row 1..19).
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
		drainCmds(t, m, cmd, 2)
		vd := m.View()
		assertFrameGeometry(t, vd.Content, 50, 20)
		drawerLines := strings.Split(ansi.Strip(vd.Content), "\n")
		if strings.Contains(drawerLines[1], "│") {
			t.Errorf("tiny drawer should occupy full width without split divider: %q", drawerLines[1])
		}
		if !strings.Contains(drawerLines[0], "hush › code look") || !strings.Contains(drawerLines[1], "WORKSPACES") || !strings.Contains(drawerLines[19], "←→ fold") {
			t.Errorf("tiny drawer layout mismatch:\n%s", ansi.Strip(vd.Content))
		}

		// Live resize tiny -> wide keeps rail open seamlessly as fixed left rail.
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
		if m.Layout() != LayoutWide || m.Focus() != FocusRail {
			t.Fatalf("expected LayoutWide+FocusRail after live resize, got %v/%v", m.Layout(), m.Focus())
		}
		assertFrameGeometry(t, m.View().Content, 140, 30)
	})
}

func TestPlanDetailReconcilesBeforeView(t *testing.T) {
	m := New(t.Context(), nil, Options{NoSaveTheme: true})
	defer m.Close()
	m.Update(OpenPlanMsg{PlanID: "p"})
	plan := sdk.Plan{ID: "p", Steps: []sdk.PlanStep{{ID: "one", Status: "pending"}, {ID: "two", Status: "pending"}, {ID: "three", Status: "pending"}}, Runs: []sdk.PlanActiveRun{{ThreadID: "7", StepIDs: []string{"three"}}}}
	update := func() {
		m.Update(planDetailMsg{planID: plan.ID, token: m.planFeed.token, update: sdk.PlanUpdate{Snapshot: sdk.PlanSnapshot{Plan: plan}}})
	}
	update()
	if m.planView.stepCursor != 2 {
		t.Fatal("did not focus initial running step")
	}
	m.planView.selectedSteps = map[string]bool{"one": true, "two": true, "missing": true}
	plan.Steps = []sdk.PlanStep{{ID: "one", Status: "done"}, {ID: "two", Status: "pending"}}
	plan.Runs = []sdk.PlanActiveRun{{ThreadID: "7", StepIDs: []string{"two"}}}
	update()
	if m.planView.stepCursor != 1 || len(m.planView.selectedSteps) != 0 {
		t.Fatal("stale cursor or selected steps after update")
	}
	m.planView.stepCursor = 0
	update()
	if m.planView.stepCursor != 0 {
		t.Fatal("later updates overrode manual focus")
	}
}
