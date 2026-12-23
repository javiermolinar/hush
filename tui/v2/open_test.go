package v2

import (
	"context"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

var twentySevenWorkspaces = []string{
	"hush", "tempo", "grafana", "mimir", "loki",
	"alloy", "beyla", "pyroscope", "k6", "canvas",
	"francix", "waypoint", "rex", "lumbrera", "hunk",
	"ketch", "scratch", "infra", "terraform", "helm-charts",
	"docs", "bench", "ci-tools", "sdk-go", "sdk-ts",
	"cli", "website",
}

// new27WorkspaceHistoricFixture builds a deterministic fixture with 27 workspaces
// and 112 threads (100+ historic finished threads plus running/waiting threads).
// No thread is selected yet (so `open` starts with 0 children and is hidden).
func new27WorkspaceHistoricFixture(t *testing.T, opts Options) (*Model, *fakeBackend, time.Time) {
	t.Helper()
	t0 := time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC)

	fb := newFakeBackend()
	fb.threads = nil
	fb.workspaces = nil
	addThread := func(id sdk.ID, wsIdx int, title, status string, lastMS uint64) {
		ws := twentySevenWorkspaces[wsIdx]
		fb.threads = append(fb.threads, sdk.ThreadDirectoryRow{
			ID:            id,
			Title:         title,
			Status:        status,
			LastMessageMS: lastMS,
			Checkout:      &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/" + ws, Branch: "main"},
		})
		fb.workspaces = append(fb.workspaces, &sdk.ThreadWorkspace{
			ID:   "git:/work/" + ws + "/.git",
			Name: ws,
		})
	}

	baseMS := uint64(900000)
	// Primary thread per workspace (IDs "100".."126").
	for i, name := range twentySevenWorkspaces {
		id := sdk.ID(fmt.Sprintf("%d", 100+i))
		title := name + " notes"
		status := "done"
		switch name {
		case "hush":
			title, status = "code look", "running"
		case "tempo":
			title, status = "trace query perf", "running"
		case "loki":
			title, status = "logql parser fix", "running"
		case "canvas":
			title, status = "renderer refactor", "running"
		case "francix":
			title, status = "ask user", "parked"
		case "waypoint":
			title, status = "timeout retry", "done"
		case "infra":
			title, status = "approve rollout", "parked"
		case "sdk-go":
			title, status = "replica apply", "idle"
		case "scratch":
			title, status = "scratch notes", "idle"
		}
		addThread(id, i, title, status, baseMS-uint64(i*100))
	}
	// Add 108 historic finished ("done") threads across all 27 workspaces (4 per workspace).
	nextID := 300
	for i, name := range twentySevenWorkspaces {
		for j := range 4 {
			id := sdk.ID(fmt.Sprintf("%d", nextID))
			nextID++
			addThread(id, i, fmt.Sprintf("%s hist %d", name, j+1), "done", baseMS-uint64(50000+i*100+j*10))
		}
	}

	plans, details, history := make26PlanFixture()
	fb.plans = plans
	fb.planDetails = details
	fb.planHistory = history

	reported := uint64(62000)
	add12, rem4 := int64(12), int64(4)
	fb.entries["123"] = []sdk.Entry{
		{
			ID: "30", ThreadID: "123", Kind: "pi.user",
			Messages: []sdk.Message{{
				Role:        "user",
				TimestampMS: 1700000010000,
				Blocks:      []sdk.Block{{Type: "text", Text: "Check why replica apply allocates extra slices on patch."}},
			}},
		},
		{
			ID: "31", ThreadID: "123", Kind: "model",
			Messages: []sdk.Message{{
				Role:        "assistant",
				TimestampMS: 1700000011000,
				Blocks:      []sdk.Block{{Type: "text", Text: "The slice reallocation happens when `ApplyPatch` grows `entries` without pre-sizing."}},
			}},
		},
	}
	fb.states["123"] = sdk.State{
		Thread: sdk.Thread{ID: "123"},
		Agent:  sdk.Agent{Model: &sdk.Model{Provider: "anthropic", ModelID: "claude-opus-4"}, ThinkingLevel: "max", CWD: "/work/sdk-go"},
		Usage:  sdk.Usage{TotalTokens: 184000, CostUSD: 1.42},
	}
	fb.gitDiffs["123"] = sdk.GitDiffSummary{
		Revision: "rev-sdk-1",
		Range:    sdk.GitDiffHead,
		Branch:   "main",
		Files:    []sdk.GitDiffFile{{Path: "sdk/replica.go", Status: "M", Added: &add12, Removed: &rem4, Text: true}},
	}
	fb.intro = sdk.IntroReport{
		Revision:    1,
		StartedAtMS: t0.Add(-12 * time.Minute).UnixMilli(),
		Context:     &sdk.IntroContext{Window: 200000, ReportedTokens: &reported},
	}

	if opts.CWD == "" {
		opts.CWD = "/work/hush"
	}
	if opts.ImageMode == "" {
		opts.ImageMode = "blocks"
	}
	opts.NoSaveTheme = true
	m := New(context.Background(), fb, opts)
	m.Update(tea.BackgroundColorMsg{Color: theme.RGB(0x1e1e2e)})
	m.now = t0
	m.Update(helloMsg{hello: sdk.Hello{Version: 1, Epoch: "e1"}})

	// Load directory in 2 pages to verify later pages of historic finished threads
	// are NEVER marked unread or added to `open`.
	mid := len(fb.threads) / 2
	m.store.ApplyDirectory(fb.threads[:mid], fb.workspaces[:mid], t0)
	m.store.ApplyDirectory(fb.threads, fb.workspaces, t0)

	now := t0.Add(6 * time.Minute)
	m.store.Threads["110"].InputStartedAt = now.Add(-6 * time.Minute) // francix:ask user
	m.store.Threads["117"].InputStartedAt = now.Add(-2 * time.Minute) // infra:approve rollout
	m.store.Threads["100"].RunStartedAt = now.Add(-5 * time.Minute)   // hush:code look
	m.store.Threads["109"].RunStartedAt = now.Add(-3 * time.Minute)   // canvas:renderer refactor
	m.store.Threads["101"].RunStartedAt = now.Add(-1 * time.Minute)   // tempo:trace query perf
	m.store.Threads["104"].RunStartedAt = now.Add(-4 * time.Minute)   // loki:logql parser fix
	m.store.ApplyPlans(sdk.PlanListUpdate{Plans: plans})
	m.store.ApplyIntro(fb.intro)
	m.store.lastNow = now
	m.now = now
	m.rail.Sync(m.store)
	return m, fb, now
}

func openFixtureThreads(m *Model, fb *fakeBackend, ids ...sdk.ID) {
	for _, id := range ids {
		m.store.SetActiveThread(id)
	}
	if m.store.ActiveThreadID == "123" {
		st := fb.states["123"]
		st.Window.Entries = fb.entries["123"]
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 1, State: st}, m.now)
		m.store.ApplyGitDiff(sdk.GitDiffUpdate{Revision: "rev-sdk-1", Summary: fb.gitDiffs["123"]})
	}
	m.rail.Sync(m.store)
}

func TestOpenVirtualWorkspaceRowGoldens(t *testing.T) {
	t.Run("open-0-children", func(t *testing.T) {
		m, _, _ := new27WorkspaceHistoricFixture(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
		frame := m.View().Content
		plain := ansi.Strip(frame)
		if strings.Contains(plain, "ACTIVE") {
			t.Fatalf("ACTIVE section must not be rendered:\n%s", plain)
		}
		if strings.Contains(plain, "▾ open") || strings.Contains(plain, "▸ open") {
			t.Fatalf("expected `open` row hidden when it has 0 children:\n%s", plain)
		}
		// Unselected running/waiting workspaces still display the dim dot.
		for _, want := range []string{"▾ hush ·", "▸ tempo ·", "▸ loki ·", "▸ canvas ·", "▸ francix ·"} {
			if !strings.Contains(plain, want) {
				t.Errorf("expected dim dot on workspace %q:\n%s", want, plain)
			}
		}
		assertGolden(t, "open-27ws-0", frame, 140, 30)
	})

	t.Run("open-3-children", func(t *testing.T) {
		m, fb, now := new27WorkspaceHistoricFixture(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()
		// Select 3 threads: hush (running), loki (will finish after user leaves), sdk-go (idle current).
		openFixtureThreads(m, fb, "100", "104", "123")
		// loki ("104") finishes after the user left it -> ✓ new.
		m.store.ApplyDirectoryWatch(sdk.ThreadDirectoryReport{
			Revision: 2,
			Threads:  []sdk.ThreadDirectoryRow{{ID: "104", Status: "done", LastMessageMS: 950000}},
		}, now.Add(10*time.Second))
		m.rail.Sync(m.store)
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
		frame := m.View().Content
		plain := ansi.Strip(frame)
		if strings.Contains(plain, "ACTIVE") {
			t.Fatalf("ACTIVE section must not exist:\n%s", plain)
		}
		for _, want := range []string{"▾ open", "3", "◐ hush:code look", "✓ loki:logql", "replica apply"} {
			if !strings.Contains(plain, want) {
				t.Errorf("expected %q in 3-child view:\n%s", want, plain)
			}
		}
		// Idle thread in `open` must have NO ○ glyph and omit current workspace prefix.
		openStart := m.lastTopH + m.rail.openStartY
		openEnd := m.lastTopH + m.rail.openEndY
		for y, line := range strings.Split(plain, "\n") {
			if y < openStart || y >= openEnd {
				continue
			}
			railPart := strings.Split(line, "│")[0]
			if strings.Contains(railPart, "replica apply") && strings.Contains(railPart, "○") {
				t.Errorf("idle child in `open` must have no glyph, got %q", railPart)
			}
			if strings.Contains(railPart, "sdk-go:replica") {
				t.Errorf("current-workspace child in `open` must omit workspace prefix, got %q", railPart)
			}
		}
		assertGolden(t, "open-27ws-3", frame, 140, 30)
	})

	t.Run("open-9-children-capped-and-expanded", func(t *testing.T) {
		m, fb, now := new27WorkspaceHistoricFixture(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()
		// Open 9 threads across workspaces in insertion order.
		openFixtureThreads(m, fb, "100", "110", "104", "109", "101", "117", "111", "116", "123")
		m.store.ApplyDirectoryWatch(sdk.ThreadDirectoryReport{
			Revision: 2,
			Threads:  []sdk.ThreadDirectoryRow{{ID: "104", Status: "done", LastMessageMS: 950000}},
		}, now.Add(10*time.Second))
		m.rail.Sync(m.store)
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
		frame := m.View().Content
		plain := ansi.Strip(frame)
		if !strings.Contains(plain, "+1 more") {
			t.Fatalf("expected '+1 more' cap at 8 children for 9 open threads:\n%s", plain)
		}
		if m.rail.wsScrollAllocH < minWorkspacesScrollRows {
			t.Fatalf("expected real workspaces scrolling area >= %d rows, got %d", minWorkspacesScrollRows, m.rail.wsScrollAllocH)
		}
		assertGolden(t, "open-27ws-9", frame, 140, 34)

		// Selecting "+1 more" expands to show all 9 + "show fewer".
		m.setFocus(FocusRail)
		m.rail.FocusByKey("more:open")
		m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if !m.store.ShowAllOpen {
			t.Fatal("expected Enter on '+1 more' to expand open children")
		}
		expFrame := m.View().Content
		expPlain := ansi.Strip(expFrame)
		if !strings.Contains(expPlain, "replica apply") || !strings.Contains(expPlain, "show fewer") {
			t.Fatalf("expected 9th row and 'show fewer' after expanding '+1 more':\n%s", expPlain)
		}
		assertGolden(t, "open-27ws-9-expanded", expFrame, 140, 34)
	})

	t.Run("open-collapsed-summary", func(t *testing.T) {
		m, fb, now := new27WorkspaceHistoricFixture(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()
		// 2 running (100 hush, 109 canvas), 1 waiting (110 francix), 1 finished-unread (104 loki), 1 idle (123 sdk-go).
		openFixtureThreads(m, fb, "100", "109", "110", "104", "123")
		m.store.ApplyDirectoryWatch(sdk.ThreadDirectoryReport{
			Revision: 2,
			Threads:  []sdk.ThreadDirectoryRow{{ID: "104", Status: "done", LastMessageMS: 950000}},
		}, now.Add(10*time.Second))
		m.store.OpenRowExpanded = false
		m.rail.Sync(m.store)
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
		frame := m.View().Content
		plain := ansi.Strip(frame)
		if !strings.Contains(plain, "▸ open") || !strings.Contains(plain, "◐2 ⏎1 ✓1") {
			t.Fatalf("expected collapsed `open` row with '◐2 ⏎1 ✓1' summary:\n%s", plain)
		}
		assertGolden(t, "open-27ws-collapsed", frame, 140, 30)
	})

	t.Run("open-pinned-visible-when-cursor-on-workspace-20", func(t *testing.T) {
		m, fb, now := new27WorkspaceHistoricFixture(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()
		openFixtureThreads(m, fb, "100", "110", "104", "123")
		m.store.ApplyDirectoryWatch(sdk.ThreadDirectoryReport{
			Revision: 2,
			Threads:  []sdk.ThreadDirectoryRow{{ID: "104", Status: "done", LastMessageMS: 950000}},
		}, now.Add(10*time.Second))
		m.store.ShowAllWorkspaces = true
		m.rail.Sync(m.store)
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 24})
		m.setFocus(FocusRail)
		// Focus workspace #20 ("helm-charts", index 19 -> 20th workspace).
		m.rail.FocusByKey("ws:git:/work/helm-charts/.git")
		frame := m.View().Content
		plain := ansi.Strip(frame)
		if !strings.Contains(plain, "helm-charts") {
			t.Fatalf("expected workspace 20 (helm-charts) visible:\n%s", plain)
		}
		if !strings.Contains(plain, "▾ open") || !strings.Contains(plain, "hush:code look") {
			t.Fatalf("expected pinned `open` row and children to remain visible when cursor is on workspace 20:\n%s", plain)
		}
		if m.rail.wsScrollAllocH < minWorkspacesScrollRows {
			t.Fatalf("expected real workspaces scrolling area >= %d rows, got %d", minWorkspacesScrollRows, m.rail.wsScrollAllocH)
		}
		assertGolden(t, "open-27ws-pinned-ws20", frame, 140, 24)
	})

	t.Run("open-narrow-and-drawer", func(t *testing.T) {
		m, fb, now := new27WorkspaceHistoricFixture(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()
		// Select 3 threads: 100 (running), 110 (waiting), 104 (finishes after leaving).
		// Unselected threads (109 running, 117 waiting, 101 running) must NOT appear in narrow strip counts!
		openFixtureThreads(m, fb, "100", "110", "104", "123")
		m.store.ApplyDirectoryWatch(sdk.ThreadDirectoryReport{
			Revision: 2,
			Threads:  []sdk.ThreadDirectoryRow{{ID: "104", Status: "done", LastMessageMS: 950000}},
		}, now.Add(10*time.Second))
		m.rail.Sync(m.store)
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})

		narrowFrame := m.View().Content
		narrowLine0 := strings.Split(ansi.Strip(narrowFrame), "\n")[0]
		// Narrow unified Chrome header collapses left cell to HUSH + dot and shows breadcrumb + ctx/tok/$.
		for _, want := range []string{"HUSH", "●", "replica apply · sdk-go", "ctx", "$1.42"} {
			if !strings.Contains(narrowLine0, want) {
				t.Errorf("narrow header missing %q: %q", want, narrowLine0)
			}
		}
		assertGolden(t, "open-27ws-narrow", narrowFrame, 80, 24)

		m.setFocus(FocusRail)
		drawerFrame := m.View().Content
		drawerPlain := ansi.Strip(drawerFrame)
		if !strings.Contains(drawerPlain, "▾ open") || strings.Contains(drawerPlain, "ACTIVE") {
			t.Fatalf("expected drawer to show pinned `open` row without ACTIVE section:\n%s", drawerPlain)
		}
		assertGolden(t, "open-27ws-drawer", drawerFrame, 80, 24)
	})
}

func TestOpenWorkingSetBehavior(t *testing.T) {
	t.Run("100_plus_historic_finished_threads_never_auto_added", func(t *testing.T) {
		m, fb, now := new27WorkspaceHistoricFixture(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()

		if len(fb.threads) < 130 {
			t.Fatalf("expected 100+ historic threads in fixture, got %d", len(fb.threads))
		}
		// Before any selection, `open` is empty.
		if got := len(m.store.OpenThreads()); got != 0 {
			t.Fatalf("expected 0 open rows before selection, got %d", got)
		}

		// Background activity (running, waiting, finished) must NEVER auto-add threads.
		m.store.ApplyDirectoryWatch(sdk.ThreadDirectoryReport{
			Revision: 2,
			Threads: []sdk.ThreadDirectoryRow{
				{ID: "100", Status: "running", LastMessageMS: 999001},
				{ID: "110", Status: "parked", LastMessageMS: 999002},
				{ID: "101", Status: "done", LastMessageMS: 999003},
			},
		}, now.Add(30*time.Second))
		if got := len(m.store.OpenThreads()); got != 0 {
			t.Fatalf("background updates must never auto-add threads to open, got %d", got)
		}

		// Workspace dim dots still signal unselected running/waiting/finished-unread threads.
		for _, wsID := range []string{"git:/work/hush/.git", "git:/work/francix/.git", "git:/work/tempo/.git"} {
			if !m.store.WorkspaceHasAttention(wsID) {
				t.Errorf("expected WorkspaceHasAttention(%s) = true", wsID)
			}
		}
		// Workspace with only historic done threads (e.g. "docs") must NOT get a dim dot.
		if m.store.WorkspaceHasAttention("git:/work/docs/.git") {
			t.Error("workspace with only historic finished threads must not show dim dot")
		}

		// Selecting one historic finished thread adds ONLY that thread, with NO ✓ glyph.
		m.switchThread("300")
		open := m.store.OpenThreads()
		if len(open) != 1 || open[0].ThreadID != "300" {
			t.Fatalf("expected only thread 300 in open, got %+v", open)
		}
		if open[0].Attention != AttentionIdle {
			t.Fatalf("historic finished thread must be idle (no ✓), got %v", open[0].Attention)
		}
		// Leaving thread 300 for thread 123 still must NOT show ✓ on 300.
		m.switchThread("123")
		open = m.store.OpenThreads()
		if len(open) != 2 || open[0].ThreadID != "300" || open[0].Attention != AttentionIdle {
			t.Fatalf("leaving historic finished thread must not trigger ✓: %+v", open)
		}
	})

	t.Run("add_once_dismiss_x_and_ctrl_w_and_restart_clears", func(t *testing.T) {
		m, fb, _ := new27WorkspaceHistoricFixture(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})

		// Opening a thread adds it once at the end; re-opening never duplicates or reorders.
		m.switchThread("100")
		m.switchThread("110")
		m.switchThread("123")
		m.switchThread("100") // already present -> stays at index 0!
		gotIDs := func(store *Store) []sdk.ID {
			list := store.OpenThreads()
			out := make([]sdk.ID, len(list))
			for i, o := range list {
				out[i] = o.ThreadID
			}
			return out
		}
		if got := gotIDs(m.store); fmt.Sprint(got) != "[100 110 123]" {
			t.Fatalf("expected [100 110 123], got %v", got)
		}

		// Dismissing focused child in rail with `x` removes only that row and never touches the thread.
		m.setFocus(FocusRail)
		m.rail.FocusByKey("open:110")
		m.Update(tea.KeyPressMsg{Text: "x", Code: 'x'})
		if got := gotIDs(m.store); fmt.Sprint(got) != "[100 123]" {
			t.Fatalf("expected [100 123] after x dismiss on 110, got %v", got)
		}
		// Thread 110 is untouched in the store and its workspace.
		if m.store.Threads["110"] == nil || m.store.Threads["110"].Archived {
			t.Fatal("dismissing from open must never archive or delete the thread")
		}
		// Cursor moves smoothly to sibling open:123 for repeated `x` dismissals.
		if got := m.rail.items[m.rail.cursor].key(); got != "open:123" {
			t.Fatalf("expected cursor on sibling open:123 after x, got %q", got)
		}

		// `ctrl+w` dismisses the current thread ("100") without switching away or touching it.
		m.setFocus(FocusComposer)
		m.Update(tea.KeyPressMsg{Code: 'w', Mod: tea.ModCtrl})
		if got := gotIDs(m.store); fmt.Sprint(got) != "[123]" {
			t.Fatalf("expected [123] after ctrl+w on current thread 100, got %v", got)
		}
		if m.store.ActiveThreadID != "100" {
			t.Fatalf("ctrl+w must not touch/close active thread, got %q", m.store.ActiveThreadID)
		}

		// Re-opening thread "100" appends it at the end now.
		m.switchThread("100")
		if got := gotIDs(m.store); fmt.Sprint(got) != "[123 100]" {
			t.Fatalf("expected [123 100] after re-opening 100, got %v", got)
		}

		// Simulated restart (new client model/store) clears previous working set and starts with just current thread.
		m2 := New(context.Background(), fb, Options{CWD: "/work/hush", ThreadID: "123", NoSaveTheme: true})
		defer m2.Close()
		m2.store.ApplyDirectory(fb.threads, fb.workspaces, m.now)
		m2.switchThread("123")
		if got := gotIDs(m2.store); fmt.Sprint(got) != "[123]" {
			t.Fatalf("expected restart to start with just current thread [123], got %v", got)
		}
	})

	t.Run("stable_order_on_activity_and_checkmark_only_after_leaving", func(t *testing.T) {
		m, fb, now := new27WorkspaceHistoricFixture(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()

		// Open 100 (running), 104 (running), 110 (waiting), 123 (idle) in that order.
		openFixtureThreads(m, fb, "100", "104", "110", "123")
		wantOrder := "[100 104 110 123]"
		gotOrder := func() string {
			list := m.store.OpenThreads()
			ids := make([]sdk.ID, len(list))
			for i, o := range list {
				ids[i] = o.ThreadID
			}
			return fmt.Sprint(ids)
		}
		if got := gotOrder(); got != wantOrder {
			t.Fatalf("initial order = %s, want %s", got, wantOrder)
		}

		// Output arrives on 100, 104 finishes after user left, 110 changes state -> order MUST NOT change!
		m.store.ApplyDirectoryWatch(sdk.ThreadDirectoryReport{
			Revision: 2,
			Threads: []sdk.ThreadDirectoryRow{
				{ID: "100", Status: "running", LastMessageMS: 999900},
				{ID: "104", Status: "done", LastMessageMS: 999901},
				{ID: "110", Status: "running", LastMessageMS: 999902},
			},
		}, now.Add(20*time.Second))
		if got := gotOrder(); got != wantOrder {
			t.Fatalf("order changed on activity: %s, want %s", got, wantOrder)
		}
		// Thread 104 finished after user left -> ✓ unread!
		if att := m.store.ThreadOpenAttention("104"); att != AttentionUnread {
			t.Fatalf("expected 104 AttentionUnread after finishing while unfocused, got %v", att)
		}

		// Switch to 100 (running): finishes WHILE user is viewing it -> NO ✓!
		m.switchThread("100")
		m.store.ApplyDirectoryWatch(sdk.ThreadDirectoryReport{
			Revision: 3,
			Threads:  []sdk.ThreadDirectoryRow{{ID: "100", Status: "done", LastMessageMS: 999950}},
		}, now.Add(30*time.Second))
		// Switch away to 123: 100 finished before user left, so still NO ✓!
		m.switchThread("123")
		if att := m.store.ThreadOpenAttention("100"); att != AttentionIdle {
			t.Fatalf("thread finished while focused must not show ✓ after leaving, got %v", att)
		}
		// Viewing 104 clears its ✓; switching back to 123 keeps 104 in `open` as idle.
		m.switchThread("104")
		if att := m.store.ThreadOpenAttention("104"); att != AttentionIdle {
			t.Fatalf("expected ✓ cleared on viewing 104, got %v", att)
		}
		m.switchThread("123")
		if got := gotOrder(); got != wantOrder {
			t.Fatalf("order changed after viewing 104: %s, want %s", got, wantOrder)
		}
	})

	t.Run("fold_state_remembered_and_mouse_keyboard_toggle", func(t *testing.T) {
		m, fb, _ := new27WorkspaceHistoricFixture(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()
		openFixtureThreads(m, fb, "100", "110", "123")
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})

		// Defaults to expanded when it has children.
		if !m.store.OpenRowExpanded {
			t.Fatal("expected `open` expanded by default")
		}

		// Collapse via ← on child -> moves to `open` row -> ← collapses `open`.
		m.setFocus(FocusRail)
		m.rail.FocusByKey("open:100")
		m.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
		if got := m.rail.items[m.rail.cursor].key(); got != "ws:open" {
			t.Fatalf("expected ← on child to move cursor to ws:open, got %q", got)
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
		if m.store.OpenRowExpanded {
			t.Fatal("expected ← on ws:open to collapse `open`")
		}

		// Opening another thread and background refreshes must remember collapsed fold state!
		m.switchThread("101")
		m.store.ApplyDirectory(fb.threads, fb.workspaces, m.now.Add(5*time.Second))
		m.rail.Sync(m.store)
		if m.store.OpenRowExpanded {
			t.Fatal("expected collapsed fold state persisted across thread switches & refreshes")
		}

		// Mouse click on `open` row unfolds it again.
		_ = m.View()
		openY := m.lastTopH + m.rail.openStartY
		m.Update(tea.MouseClickMsg{X: 5, Y: openY, Button: tea.MouseLeft})
		if !m.store.OpenRowExpanded {
			t.Fatal("expected mouse click on `open` row to unfold it")
		}

		// Enter toggles fold, → unfolds.
		m.setFocus(FocusRail)
		m.rail.FocusByKey("ws:open")
		m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if m.store.OpenRowExpanded {
			t.Fatal("expected Enter on ws:open to collapse it")
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyRight})
		if !m.store.OpenRowExpanded {
			t.Fatal("expected → on ws:open to expand it")
		}
	})

	t.Run("ctrl_j_k_wrap_alt_1_to_9_flat_cursor_and_help", func(t *testing.T) {
		m, fb, _ := new27WorkspaceHistoricFixture(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()
		openFixtureThreads(m, fb, "100", "110", "104", "123")
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})

		// Current is 123 (index 3, last): ctrl+j wraps to index 0 (100).
		m.Update(tea.KeyPressMsg{Code: 'j', Mod: tea.ModCtrl})
		if m.store.ActiveThreadID != "100" {
			t.Fatalf("expected ctrl+j wrap to 100, got %q", m.store.ActiveThreadID)
		}
		// ctrl+k wraps back to last (123).
		m.Update(tea.KeyPressMsg{Code: 'k', Mod: tea.ModCtrl})
		if m.store.ActiveThreadID != "123" {
			t.Fatalf("expected ctrl+k wrap to 123, got %q", m.store.ActiveThreadID)
		}
		// alt+2 jumps to 2nd open row (110).
		m.Update(tea.KeyPressMsg{Code: '2', Mod: tea.ModAlt})
		if m.store.ActiveThreadID != "110" {
			t.Fatalf("expected alt+2 to jump to 110, got %q", m.store.ActiveThreadID)
		}
		// alt+9 out of range -> notice, unchanged.
		m.Update(tea.KeyPressMsg{Code: '9', Mod: tea.ModAlt})
		if m.store.ActiveThreadID != "110" || !strings.Contains(m.store.Notice, "No open thread #9") {
			t.Fatalf("expected out-of-range notice, got id=%q notice=%q", m.store.ActiveThreadID, m.store.Notice)
		}

		// Flat cursor traverses WORKSPACES -> `open` -> `open` children -> PLANS -> AGENTS.
		m.setFocus(FocusRail)
		m.rail.FocusByKey("sec:workspaces")
		seen := map[string]bool{}
		for range len(m.rail.items) + 5 {
			if m.rail.cursor >= 0 && m.rail.cursor < len(m.rail.items) {
				seen[m.rail.items[m.rail.cursor].key()] = true
			}
			m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		}
		for _, want := range []string{"sec:workspaces", "ws:open", "open:100", "open:123", "sec:plans", "sec:agents"} {
			if !seen[want] {
				t.Errorf("flat cursor traversal missed %q", want)
			}
		}

		// "?" full help includes ctrl+j, ctrl+k, alt+1-9, ctrl+w, and x.
		compHelp := ansi.Strip(strings.Join(m.threadView.RenderFullHelp(&m.palette, FocusComposer, 140), "\n"))
		for _, want := range []string{"ctrl+j", "ctrl+k", "alt+1-9", "ctrl+w"} {
			if !strings.Contains(compHelp, want) {
				t.Errorf("expected %q in composer '?' help:\n%s", want, compHelp)
			}
		}
		railHelp := ansi.Strip(strings.Join(m.threadView.RenderFullHelp(&m.palette, FocusRail, 140), "\n"))
		for _, want := range []string{"x", "close", "ctrl+j", "ctrl+k", "alt+1-9"} {
			if !strings.Contains(railHelp, want) {
				t.Errorf("expected %q in rail '?' help:\n%s", want, railHelp)
			}
		}
	})
}

func TestOpen27WorkspacesDarkAndLight(t *testing.T) {
	palettes := []struct {
		name   string
		bg, fg color.NRGBA
		light  bool
	}{
		{"mocha-dark", color.NRGBA{R: 30, G: 30, B: 46, A: 255}, color.NRGBA{R: 205, G: 214, B: 244, A: 255}, false},
		{"black-dark", color.NRGBA{R: 0, G: 0, B: 0, A: 255}, color.NRGBA{R: 230, G: 235, B: 245, A: 255}, false},
		{"latte-light", color.NRGBA{R: 239, G: 241, B: 245, A: 255}, color.NRGBA{R: 76, G: 79, B: 105, A: 255}, true},
	}

	captureDir := os.Getenv("HUSH_V2_OPEN_CAPTURE_DIR")
	for _, p := range palettes {
		t.Run(p.name, func(t *testing.T) {
			m, fb, now := new27WorkspaceHistoricFixture(t, Options{Fills: FillOn, ThemeName: "panther"})
			defer m.Close()

			openFixtureThreads(m, fb, "100", "110", "104", "123")
			m.store.ApplyDirectoryWatch(sdk.ThreadDirectoryReport{
				Revision: 2,
				Threads:  []sdk.ThreadDirectoryRow{{ID: "104", Status: "done", LastMessageMS: 950000}},
			}, now.Add(10*time.Second))
			m.rail.Sync(m.store)

			m.Update(tea.BackgroundColorMsg{Color: p.bg})
			m.Update(tea.ForegroundColorMsg{Color: p.fg})
			m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
			if m.palette.Light != p.light {
				t.Fatalf("expected palette.Light=%v, got %v", p.light, m.palette.Light)
			}
			if m.palette.Chrome == nil || m.palette.ChromeInk == "" {
				t.Fatalf("%s: expected non-empty Chrome surface", p.name)
			}
			for _, role := range []theme.Role{theme.RoleQuiet, theme.RoleAccent, theme.RoleSuccess, theme.RoleWarning, theme.RoleError} {
				if sw := m.palette.Swatch(role); sw != nil {
					if ratio := theme.ContrastRatio(sw, p.bg); ratio < theme.MinTextContrast {
						t.Errorf("%s role %d contrast on bg %.2f < %.1f", p.name, role, ratio, theme.MinTextContrast)
					}
				}
			}
			for _, role := range []theme.Role{theme.RoleNormal, theme.RoleQuiet} {
				if sw := m.palette.Swatch(role); sw != nil {
					if ratio := theme.ContrastRatio(sw, m.palette.Chrome); ratio < theme.MinTextContrast {
						t.Errorf("%s role %d contrast on Chrome %.2f < %.1f", p.name, role, ratio, theme.MinTextContrast)
					}
				}
			}

			// Verify full-width Group tint on `open`, Primary bold `open` name, and blank Chrome spacing row below.
			m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
			wideFrame := m.View().Content
			assertFrameGeometry(t, wideFrame, 140, 30)
			rawLines := strings.Split(wideFrame, "\n")
			openHeaderLine := rawLines[m.lastTopH+m.rail.openStartY]
			if !strings.HasPrefix(openHeaderLine, m.palette.SidebarGroupInk) {
				t.Errorf("%s: expected `open` header row painted full-width with SidebarGroupInk", p.name)
			}
			if !strings.Contains(openHeaderLine, m.palette.InkSidebar(theme.RoleStrong, false, "open")) {
				t.Errorf("%s: expected `open` name styled in Primary bold (RoleStrong)", p.name)
			}
			firstChildLine := rawLines[m.lastTopH+m.rail.openStartY+1]
			if !strings.HasPrefix(firstChildLine, m.palette.SidebarGroupInk) && !strings.HasPrefix(firstChildLine, m.palette.SidebarSelectedInk) {
				t.Errorf("%s: expected `open` child row painted full-width with SidebarGroupInk or SidebarSelectedInk", p.name)
			}
			sepPlain := ansi.Strip(strings.Split(rawLines[m.lastTopH+m.rail.openEndY], "│")[0])
			if sepPlain != strings.Repeat(" ", RailWidth) {
				t.Errorf("%s: expected blank Chrome spacing row below last `open` child, got %q", p.name, sepPlain)
			}

			capture := func(label string, w, h int) {
				m.Update(tea.WindowSizeMsg{Width: w, Height: h})
				frame := m.View().Content
				assertFrameGeometry(t, frame, w, h)
				if captureDir != "" {
					if err := os.MkdirAll(captureDir, 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(captureDir, p.name+"-"+label+".ansi"), []byte(frame), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}

			capture("27ws-wide-3", 140, 30)
			m.store.OpenRowExpanded = false
			m.rail.Sync(m.store)
			capture("27ws-collapsed", 140, 30)
			// Verify blank Chrome spacing row sits directly below `open` row when collapsed too.
			collapsedLines := strings.Split(m.View().Content, "\n")
			colSepPlain := ansi.Strip(strings.Split(collapsedLines[m.lastTopH+m.rail.openEndY], "│")[0])
			if colSepPlain != strings.Repeat(" ", RailWidth) {
				t.Errorf("%s: expected blank Chrome spacing row below collapsed `open` row, got %q", p.name, colSepPlain)
			}
			m.store.OpenRowExpanded = true
			m.rail.Sync(m.store)
			capture("27ws-narrow", 80, 24)
			m.setFocus(FocusRail)
			capture("27ws-drawer", 80, 24)
		})
	}
}

func TestWorkspaceFoldMoreFilterAndDirtyRetention(t *testing.T) {
	m, fb, _ := new27WorkspaceHistoricFixture(t, Options{Fills: FillOn, ThemeName: "panther"})
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})

	// 1. Default fold on 27 workspaces: 6 active/attention workspaces visible, 21 folded behind "more · 21".
	plain := ansi.Strip(m.View().Content)
	if !strings.Contains(plain, "more · 21") {
		t.Fatalf("expected 'more · 21' fold row on 27-workspace fixture:\n%s", plain)
	}
	if strings.Contains(plain, "helm-charts") {
		t.Fatalf("expected idle folded workspace 'helm-charts' hidden by default:\n%s", plain)
	}

	// 2. Dirty workspace beyond the top 6 stays visible even after switching back to hush.
	openFixtureThreads(m, fb, "119") // helm-charts (workspace #20)
	added, removed := int64(3), int64(1)
	m.store.ApplyGitDiff(sdk.GitDiffUpdate{
		Summary: sdk.GitDiffSummary{
			Branch: "main",
			Files:  []sdk.GitDiffFile{{Path: "Chart.yaml", Added: &added, Removed: &removed}},
		},
	})
	openFixtureThreads(m, fb, "100") // switch back to hush; helm-charts diff cached in warmThreads
	m.rail.Sync(m.store)
	dirtyPlain := ansi.Strip(m.View().Content)
	if !strings.Contains(dirtyPlain, "helm-charts") {
		t.Fatalf("expected dirty workspace 'helm-charts' kept visible when folded:\n%s", dirtyPlain)
	}
	if !strings.Contains(dirtyPlain, "more · 20") {
		t.Fatalf("expected 'more · 20' with 1 extra dirty workspace visible:\n%s", dirtyPlain)
	}

	// 3. Filter-as-you-type bypasses the workspace fold and finds folded workspaces (e.g. "docs").
	m.setFocus(FocusRail)
	m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	for _, r := range "docs" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	filterPlain := ansi.Strip(m.View().Content)
	if !strings.Contains(filterPlain, "▸ docs") {
		t.Fatalf("expected filter-as-you-type to find folded workspace 'docs':\n%s", filterPlain)
	}
	if strings.Contains(filterPlain, "more ·") {
		t.Fatalf("expected fold row hidden while filtering:\n%s", filterPlain)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if !strings.Contains(ansi.Strip(m.View().Content), "more · 20") {
		t.Fatalf("expected fold row restored after clearing filter")
	}

	// 4. Activating "more · 20" unfolds all 27 workspaces with "show fewer"; collapsing restores the fold.
	m.rail.FocusByKey("more:workspaces")
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.store.ShowAllWorkspaces {
		t.Fatal("expected Enter on 'more · 20' to set ShowAllWorkspaces")
	}
	m.rail.FocusByKey("more:workspaces")
	expPlain := ansi.Strip(m.View().Content)
	if !strings.Contains(expPlain, "show fewer") || !strings.Contains(expPlain, "▸ docs") {
		t.Fatalf("expected unfolded workspaces and 'show fewer' row:\n%s", expPlain)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	if m.store.ShowAllWorkspaces {
		t.Fatal("expected Left on 'show fewer' to refold workspaces")
	}
}
