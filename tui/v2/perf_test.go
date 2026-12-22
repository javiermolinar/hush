package v2

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/sdk"
)

const (
	v2FrameBudget    = 2080 * time.Microsecond
	v2ContractBudget = time.Millisecond
)

func perfEntries(threadID sdk.ID, n int) []sdk.Entry {
	out := make([]sdk.Entry, 0, n)
	for i := 1; i <= n; i++ {
		out = append(out, sdk.Entry{
			ID:       sdk.ID(fmt.Sprint(i)),
			ThreadID: threadID,
			Kind:     "model",
			Messages: []sdk.Message{{
				Role:        "assistant",
				TimestampMS: uint64(1700000000000 + i*1000),
				Blocks: []sdk.Block{{
					Type: "text",
					Text: fmt.Sprintf("## Entry %d\n\nCheck `tui/v2/model.go` and [the docs](https://example.org).\n\n```go\nfunc test() { println(42) }\n```", i),
				}},
			}},
		})
	}
	return out
}

func seedPerfWorkspaces(m *Model, nWS, threadsPerWS int) {
	now := time.Now()
	var rows []sdk.ThreadDirectoryRow
	var wss []*sdk.ThreadWorkspace
	id := 1
	for w := range nWS {
		wsID := fmt.Sprintf("ws-%02d", w)
		wsName := fmt.Sprintf("workspace-%02d", w)
		cwd := fmt.Sprintf("/work/%s", wsName)
		for t := range threadsPerWS {
			st := "idle"
			if t == 0 && w%3 == 0 {
				st = "running"
			} else if t == 1 && w%5 == 0 {
				st = "parked"
			}
			rows = append(rows, sdk.ThreadDirectoryRow{
				ID:            sdk.ID(fmt.Sprint(id)),
				Title:         fmt.Sprintf("Thread %d in %s", t, wsName),
				Status:        st,
				LastMessageMS: uint64(now.UnixMilli()) - uint64(id*1000),
				Checkout:      &sdk.ThreadCheckout{Kind: "shared", CWD: cwd, Branch: "main"},
			})
			wss = append(wss, &sdk.ThreadWorkspace{ID: wsID, Name: wsName})
			id++
		}
	}
	m.Store().ApplyDirectory(rows, wss, now)
	plans := make([]sdk.PlanSummary, 20)
	for i := range plans {
		plans[i] = sdk.PlanSummary{
			ID:        fmt.Sprintf("plan-%d", i),
			Title:     fmt.Sprintf("Plan %d", i),
			Workspace: fmt.Sprintf("/work/workspace-%02d", i%nWS),
			Done:      i % 5,
			Total:     5,
			Running:   i == 0,
		}
	}
	m.Store().ApplyPlans(sdk.PlanListUpdate{Plans: plans})
	m.rail.Sync(m.Store())
}

func seedPerfTranscript(m *Model, id sdk.ID, nEntries int) {
	m.Store().SetActiveThread(id)
	entries := perfEntries(id, nEntries)
	m.Store().ApplySnapshot(sdk.Snapshot{
		State: sdk.State{
			Thread: sdk.Thread{ID: id},
			Agent:  sdk.Agent{CWD: "/work/workspace-00"},
			Window: sdk.TranscriptWindow{Entries: entries},
		},
	}, time.Now())
}

func perfMultilineDraft(size int) string {
	const unit = "Check the cached value before the request, then update the handler so the retry keeps its " +
		"original deadline and reports the failure. Keep the existing tests.\n- list the changed files\n- rerun the suite\n\n"
	return strings.Repeat(unit, size/len(unit)+1)[:size]
}

func perfLinkedAnswer(size int) string {
	var b strings.Builder
	for i := 0; b.Len() < size; i++ {
		fmt.Fprintf(&b, "### Step %d\n\nRead `items[%d]` before the request; [the guide](https://example.org/guide/%d) covers the retry rules.\n\n"+
			"- [ ] Check `cache[key]` after the change\n- [x] Keep [the notes](https://example.org/notes/%d) current\n"+
			"- Run the suite with `go test ./...` and compare the output.\n\n", i, i, i, i)
	}
	return b.String()[:size]
}

func reportV2FrameOverrun(t *testing.T, p99, limit time.Duration) {
	t.Helper()
	if os.Getenv("HUSH_PERF_MODE") == "report" {
		t.Logf("performance target missed (report-only): p99 %s, limit %s", p99, limit)
		return
	}
	t.Fatalf("performance target missed: p99 %s, limit %s", p99, limit)
}

func measureFrameBudget(t *testing.T, iters int, limit time.Duration, fn func(i int)) {
	t.Helper()
	for i := range 20 {
		fn(i)
	}
	runtime.GC()
	ds := make([]time.Duration, iters)
	for i := range iters {
		start := time.Now()
		fn(i + 20)
		ds[i] = time.Since(start)
	}
	slices.Sort(ds)
	p50 := ds[len(ds)/2]
	p95 := ds[len(ds)*95/100]
	p99 := ds[len(ds)*99/100]
	t.Logf("p50 %s, p95 %s, p99 %s (limit %s)", p50, p95, p99, limit)
	if p99 > limit {
		reportV2FrameOverrun(t, p99, limit)
	}
}

func TestFrameBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("timing is not measured in short/race runs")
	}

	t.Run("rail-nav-wide", func(t *testing.T) {
		m := New(context.Background(), nil, Options{CWD: "/work/workspace-00", NoSaveTheme: true})
		defer m.Close()
		seedPerfWorkspaces(m, 30, 15)
		seedPerfTranscript(m, "1", 200)
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 42})
		m.Update(FocusRailMsg{})
		m.View()
		measureFrameBudget(t, 200, v2ContractBudget, func(i int) {
			code := tea.KeyDown
			if i%20 >= 10 {
				code = tea.KeyUp
			}
			m.Update(tea.KeyPressMsg{Code: code})
			m.View()
		})
	})

	t.Run("rail-nav-narrow", func(t *testing.T) {
		m := New(context.Background(), nil, Options{CWD: "/work/workspace-00", NoSaveTheme: true})
		defer m.Close()
		seedPerfWorkspaces(m, 30, 15)
		seedPerfTranscript(m, "1", 200)
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		m.Update(FocusRailMsg{})
		m.View()
		measureFrameBudget(t, 200, v2ContractBudget, func(i int) {
			code := tea.KeyDown
			if i%20 >= 10 {
				code = tea.KeyUp
			}
			m.Update(tea.KeyPressMsg{Code: code})
			m.View()
		})
	})

	t.Run("rail-nav-with-4k-draft", func(t *testing.T) {
		m := New(context.Background(), nil, Options{CWD: "/work/workspace-00", NoSaveTheme: true})
		defer m.Close()
		seedPerfWorkspaces(m, 30, 15)
		seedPerfTranscript(m, "1", 200)
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 42})
		m.threadView.composer.SetValue(perfMultilineDraft(4 << 10))
		m.Update(FocusRailMsg{})
		m.View()
		measureFrameBudget(t, 200, v2ContractBudget, func(i int) {
			code := tea.KeyDown
			if i%20 >= 10 {
				code = tea.KeyUp
			}
			m.Update(tea.KeyPressMsg{Code: code})
			m.View()
		})
	})

	t.Run("rail-expand-ws", func(t *testing.T) {
		m := New(context.Background(), nil, Options{CWD: "/work/workspace-00", NoSaveTheme: true})
		defer m.Close()
		seedPerfWorkspaces(m, 30, 15)
		seedPerfTranscript(m, "1", 200)
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 42})
		m.Update(FocusRailMsg{})
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		m.View()
		measureFrameBudget(t, 200, v2ContractBudget, func(int) {
			m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			m.View()
		})
	})

	t.Run("rail-wheel-wide", func(t *testing.T) {
		m := New(context.Background(), nil, Options{CWD: "/work/workspace-00", NoSaveTheme: true})
		defer m.Close()
		seedPerfWorkspaces(m, 30, 15)
		seedPerfTranscript(m, "1", 200)
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 42})
		m.View()
		measureFrameBudget(t, 200, v2ContractBudget, func(i int) {
			btn := tea.MouseWheelDown
			if i%10 >= 5 {
				btn = tea.MouseWheelUp
			}
			m.Update(tea.MouseWheelMsg(tea.Mouse{X: 5, Y: 5, Button: btn}))
			m.View()
		})
	})

	for _, tc := range []struct {
		name string
		size int
	}{
		{"typing-empty", 0},
		{"typing-1k", 1 << 10},
		{"typing-4k", 4 << 10},
		{"typing-16k", 16 << 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := New(context.Background(), nil, Options{CWD: "/work/workspace-00", NoSaveTheme: true})
			defer m.Close()
			seedPerfWorkspaces(m, 30, 15)
			seedPerfTranscript(m, "1", 200)
			m.Update(tea.WindowSizeMsg{Width: 140, Height: 42})
			if tc.size > 0 {
				m.threadView.composer.SetValue(perfMultilineDraft(tc.size))
			}
			m.View()
			measureFrameBudget(t, 120, v2ContractBudget, func(int) {
				m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
				m.View()
			})
		})
	}

	t.Run("long-scroll-2000e", func(t *testing.T) {
		m := New(context.Background(), nil, Options{CWD: "/work/workspace-00", NoSaveTheme: true})
		defer m.Close()
		seedPerfWorkspaces(m, 30, 15)
		seedPerfTranscript(m, "1", 2000)
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 42})
		m.View()
		measureFrameBudget(t, 200, v2ContractBudget, func(int) {
			m.Update(tea.MouseWheelMsg(tea.Mouse{X: 60, Y: 20, Button: tea.MouseWheelUp}))
			m.View()
		})
	})

	t.Run("long-resize-2000e", func(t *testing.T) {
		m := New(context.Background(), nil, Options{CWD: "/work/workspace-00", NoSaveTheme: true})
		defer m.Close()
		seedPerfWorkspaces(m, 30, 15)
		seedPerfTranscript(m, "1", 2000)
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 42})
		m.View()
		measureFrameBudget(t, 100, v2FrameBudget, func(i int) {
			m.Update(tea.WindowSizeMsg{Width: 120 + i%3, Height: 40 + i%2})
			m.View()
		})
	})

	t.Run("warm-thread-switch-200e", func(t *testing.T) {
		m := New(context.Background(), nil, Options{CWD: "/work/workspace-00", NoSaveTheme: true})
		defer m.Close()
		seedPerfWorkspaces(m, 30, 15)
		seedPerfTranscript(m, "1", 200)
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 42})
		m.View()
		seedPerfTranscript(m, "2", 200)
		m.View()
		measureFrameBudget(t, 120, v2ContractBudget, func(i int) {
			id := sdk.ID(fmt.Sprint(1 + i%2))
			m.Update(SwitchThreadMsg{ThreadID: id})
			m.View()
		})
	})

	t.Run("plan-view-running-8kb-tail", func(t *testing.T) {
		m := New(context.Background(), nil, Options{CWD: "/work/workspace-00", NoSaveTheme: true})
		defer m.Close()
		steps := make([]sdk.PlanStep, 20)
		for i := range steps {
			steps[i] = sdk.PlanStep{ID: fmt.Sprintf("s%d", i), Title: fmt.Sprintf("Step %d", i), Prompt: strings.Repeat("Implement step carefully. ", 12), Status: "pending"}
		}
		plan := sdk.Plan{
			ID: "p1", Title: "Big Plan", Workspace: "/work/workspace-00", Revision: 1, Steps: steps,
			Runs: []sdk.PlanActiveRun{{ThreadID: "1", StepIDs: []string{"s0"}}},
		}
		m.Store().SetActiveThread("1")
		m.Store().ActivePlanID = "p1"
		m.Store().ApplySubagents("1", sdk.SubagentUpdate{
			Workers: []sdk.Subagent{{
				ID: "w1", Title: "Step 0", Status: "running", CWD: "/work/workspace-00",
				Text: strings.Repeat("→ read tui/v2/model.go\nChecking the render path with `tui/v2/rail.go` and [docs](https://example.org).\n\n", 80),
			}},
		}, time.Now())
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 42})
		m.Update(OpenPlanMsg{PlanID: "p1"})
		m.Store().ApplyPlanDetail("p1", sdk.PlanUpdate{Snapshot: sdk.PlanSnapshot{Plan: plan}})
		m.View()
		measureFrameBudget(t, 120, v2ContractBudget, func(int) {
			m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
			m.View()
		})
	})

	t.Run("diff-patch-scroll-1500l", func(t *testing.T) {
		m := New(context.Background(), nil, Options{CWD: "/work/workspace-00", NoSaveTheme: true})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 42})
		sum := sdk.GitDiffSummary{Revision: "r1", Range: sdk.GitDiffHead, Files: []sdk.GitDiffFile{{Path: "tui/v2/model.go", Status: "M"}}}
		patch := sdk.GitDiffPatch{Lines: make([]sdk.GitDiffLine, 1500)}
		for i := range patch.Lines {
			patch.Lines[i] = sdk.GitDiffLine{Kind: "add", NewLine: i + 1, Text: "  // newly added line of code with metadata"}
		}
		m.overlay.OpenDiff(&sum)
		m.overlay.SetDiffPatch(0, patch, nil, &m.palette)
		m.View()
		measureFrameBudget(t, 150, v2ContractBudget, func(i int) {
			code := tea.KeyDown
			if i%40 >= 20 {
				code = tea.KeyUp
			}
			m.Update(tea.KeyPressMsg{Code: code})
			m.View()
		})
	})

	t.Run("cold-switch-2000e-incremental", func(t *testing.T) {
		m := New(context.Background(), nil, Options{CWD: "/work/workspace-00", NoSaveTheme: true})
		defer m.Close()
		entries := make([]sdk.Entry, 2000)
		for i := range entries {
			entries[i] = sdk.Entry{
				ID: sdk.ID(fmt.Sprint(i + 1)), ThreadID: "1", Kind: "model",
				Messages: []sdk.Message{{Role: "assistant", Blocks: []sdk.Block{{Type: "text", Text: "Short answer"}}}},
			}
		}
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 42})
		m.Store().SetActiveThread("1")
		m.Store().ApplySnapshot(sdk.Snapshot{
			State: sdk.State{Thread: sdk.Thread{ID: "1"}, Agent: sdk.Agent{CWD: "/work/workspace-00"}, Window: sdk.TranscriptWindow{Entries: entries}},
		}, time.Now())
		m.View()
		measureFrameBudget(t, 60, v2ContractBudget, func(i int) {
			nextID := sdk.ID(fmt.Sprint(2001 + i))
			m.Store().ApplySnapshot(sdk.Snapshot{
				State: sdk.State{
					Thread: sdk.Thread{ID: "1"},
					Agent:  sdk.Agent{CWD: "/work/workspace-00"},
					Window: sdk.TranscriptWindow{Entries: []sdk.Entry{{
						ID: nextID, ThreadID: "1", Kind: "model",
						Messages: []sdk.Message{{Role: "assistant", Blocks: []sdk.Block{{Type: "text", Text: "Appended answer"}}}},
					}}},
				},
			}, time.Now())
			m.View()
		})
	})

	t.Run("linked-streaming", func(t *testing.T) {
		const step, limit = 40, 500 * time.Microsecond
		m := New(context.Background(), nil, Options{CWD: "/work/workspace-00", NoSaveTheme: true})
		defer m.Close()
		seedPerfWorkspaces(m, 30, 15)
		seedPerfTranscript(m, "1", 50)
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 42})
		answer := perfLinkedAnswer(64 << 10)
		sizes := []int{4 << 10, 16 << 10, 64 << 10}
		samples := make([][]time.Duration, len(sizes))
		runtime.GC()
		m.View()
		for n := step; n <= len(answer); n += step {
			m.Store().ActiveState.Streaming = &sdk.Streaming{
				Attempt: 1,
				Blocks:  []sdk.Block{{Type: "text", Text: answer[:n]}},
			}
			start := time.Now()
			m.View()
			d := time.Since(start)
			for i, size := range sizes {
				if n > size/2 && n <= size {
					samples[i] = append(samples[i], d)
				}
			}
		}
		for i, ds := range samples {
			slices.Sort(ds)
			p50 := ds[len(ds)/2]
			p99 := ds[len(ds)*99/100]
			t.Logf("View per patch at %d KB (%d patches): p50 %s, p99 %s", sizes[i]>>10, len(ds), p50, p99)
			if p99 > limit {
				reportV2FrameOverrun(t, p99, limit)
			}
		}
	})
}

func TestRailWheelScrollNotSnappedByStreamingToken(t *testing.T) {
	m := New(context.Background(), nil, Options{CWD: "/work/workspace-00", NoSaveTheme: true})
	defer m.Close()
	seedPerfWorkspaces(m, 30, 5)
	seedPerfTranscript(m, "1", 10)
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 24})
	m.View()

	// Scroll the WORKSPACES rail down with the mouse wheel while cursor stays near top.
	wsY := m.lastTopH + m.rail.wsScrollStartY
	m.Update(tea.MouseWheelMsg(tea.Mouse{X: 5, Y: wsY, Button: tea.MouseWheelDown}))
	m.Update(tea.MouseWheelMsg(tea.Mouse{X: 5, Y: wsY, Button: tea.MouseWheelDown}))
	scrolled := m.rail.sections[railSecWorkspaces].scroll
	if scrolled == 0 {
		t.Fatal("expected mouse wheel to scroll WORKSPACES down")
	}

	// Simulate streaming tokens and background directory watch updates.
	m.threadFeed.token = 7
	m.Update(threadStateMsg{
		token:    7,
		threadID: "1",
		update: sdk.StateUpdate{
			Snapshot: sdk.Snapshot{
				State: sdk.State{
					Thread:    sdk.Thread{ID: "1"},
					Run:       &sdk.Run{TaskID: "t1"},
					Streaming: &sdk.Streaming{Attempt: 1, Blocks: []sdk.Block{{Type: "text", Text: "streaming..."}}},
				},
			},
		},
	})
	m.dirWatch.token = 8
	m.Update(dirWatchMsg{
		token: 8,
		update: sdk.ThreadDirectoryUpdate{
			Report: sdk.ThreadDirectoryReport{
				Threads: []sdk.ThreadDirectoryRow{{ID: "1", Status: "running"}},
			},
		},
	})

	if m.rail.sections[railSecWorkspaces].scroll != scrolled {
		t.Fatalf("expected rail wheel scroll %d preserved across background updates, got %d", scrolled, m.rail.sections[railSecWorkspaces].scroll)
	}
}

func TestTranscriptCacheAcrossWindows(t *testing.T) {
	s := NewStore("/work")
	s.SetActiveThread("1")
	apply := func(ids ...sdk.ID) {
		var window sdk.TranscriptWindow
		for _, id := range ids {
			window.Entries = append(window.Entries, sdk.Entry{ID: id, ThreadID: "1"})
		}
		s.ApplySnapshot(sdk.Snapshot{State: sdk.State{Thread: sdk.Thread{ID: "1"}, Window: window}}, time.Now())
	}
	check := func(want ...sdk.ID) {
		t.Helper()
		var got []sdk.ID
		for _, entry := range s.Entries() {
			got = append(got, entry.ID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("cached entries %v, want %v", got, want)
		}
	}
	apply("8", "9")
	check("8", "9")
	apply("10", "12")
	apply()
	if !s.entriesCacheValid {
		t.Fatal("append-only or empty window discarded the sorted cache")
	}
	check("8", "9", "10", "12")
	apply("14", "13") // SDK rejects an unordered tail.
	check("8", "9", "10", "12")
	apply("10", "11", "12")
	check("8", "9", "10", "11", "12")
	s.ApplyHistory("1", sdk.HistoryPage{Entries: []sdk.Entry{{ID: "7", ThreadID: "1"}}})
	check("7", "8", "9", "10", "11", "12")
}

func TestWarmThreadCacheInstantSwitch(t *testing.T) {
	m := New(context.Background(), nil, Options{CWD: "/work/workspace-00", NoSaveTheme: true})
	defer m.Close()
	seedPerfWorkspaces(m, 3, 5)
	seedPerfTranscript(m, "1", 5)
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	v1 := m.View().Content
	if !strings.Contains(strings.ToUpper(v1), "ENTRY 5") {
		t.Fatalf("expected thread 1 content rendered, got:\n%s", v1)
	}

	// Switch to thread 2 and populate it.
	seedPerfTranscript(m, "2", 3)
	v2 := m.View().Content
	if !strings.Contains(strings.ToUpper(v2), "ENTRY 3") {
		t.Fatalf("expected thread 2 content rendered")
	}

	// Switch back to thread 1 without any backend RPC: warm cache must paint immediately.
	m.Update(SwitchThreadMsg{ThreadID: "1"})
	back := m.View().Content
	if !strings.Contains(strings.ToUpper(back), "ENTRY 5") {
		t.Fatalf("expected warm thread 1 content immediately on Frame 1, got:\n%s", back)
	}
}

func TestEventFilterDropsMouseMotionAndRelease(t *testing.T) {
	if got := v2EventFilter(nil, tea.MouseMotionMsg(tea.Mouse{X: 3, Y: 4})); got != nil {
		t.Fatalf("expected MouseMotionMsg dropped, got %#v", got)
	}
	if got := v2EventFilter(nil, tea.MouseReleaseMsg(tea.Mouse{X: 3, Y: 4, Button: tea.MouseLeft})); got != nil {
		t.Fatalf("expected MouseReleaseMsg dropped, got %#v", got)
	}
	click := tea.MouseClickMsg(tea.Mouse{X: 3, Y: 4, Button: tea.MouseLeft})
	if got := v2EventFilter(nil, click); got != click {
		t.Fatalf("expected MouseClickMsg preserved, got %#v", got)
	}
	wheel := tea.MouseWheelMsg(tea.Mouse{X: 3, Y: 4, Button: tea.MouseWheelDown})
	if got := v2EventFilter(nil, wheel); got != wheel {
		t.Fatalf("expected MouseWheelMsg preserved, got %#v", got)
	}
}

func TestSameIDSetAndAdaptiveTick(t *testing.T) {
	if !sameIDSet([]sdk.ID{"1", "2", "3"}, []sdk.ID{"3", "1", "2"}) {
		t.Fatal("expected reordered IDs to match as a set")
	}
	if sameIDSet([]sdk.ID{"1", "2"}, []sdk.ID{"1", "3"}) {
		t.Fatal("expected distinct ID sets not to match")
	}

	m := New(context.Background(), nil, Options{CWD: "/work/workspace-00", NoSaveTheme: true})
	defer m.Close()
	m.now = time.Unix(1_700_000_000, 0)
	m.store.Connected = true
	m.store.StartedAt = m.now.Add(-5 * time.Minute)
	if m.needsFastTick() {
		t.Fatal("expected slow minute tick when idle and uptime >= 1m")
	}
	m.store.StartedAt = m.now.Add(-10 * time.Second)
	if !m.needsFastTick() {
		t.Fatal("expected 1s tick when uptime < 1m")
	}
	m.store.StartedAt = m.now.Add(-5 * time.Minute)
	m.store.SetActiveThread("1")
	m.store.ApplySnapshot(sdk.Snapshot{
		State: sdk.State{Thread: sdk.Thread{ID: "1"}, Run: &sdk.Run{TaskID: "r1"}},
	}, m.now)
	if !m.needsFastTick() {
		t.Fatal("expected 1s tick when active thread is running")
	}
}

func TestIdleUptimeTickFollowsHeaderVisibility(t *testing.T) {
	m := New(t.Context(), nil, Options{NoSaveTheme: true})
	defer m.Close()
	m.store.Connected = true
	m.store.StartedAt = time.Now().Add(-20 * time.Second)
	for _, width := range []int{50, WideMinCols - 1} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		if m.needsFastTick() {
			t.Fatalf("hidden uptime woke the ticker at width %d", width)
		}
	}
	m.scheduleNextTick()
	m.now = m.store.StartedAt.Add(time.Second)
	before := time.Now()
	_, cmd := m.Update(tea.WindowSizeMsg{Width: WideMinCols, Height: 24})
	if cmd == nil || !m.tickFast || m.now.Before(before) {
		t.Fatal("revealing uptime should refresh the clock and restart second ticks")
	}
	m.Update(tea.WindowSizeMsg{Width: WideMinCols - 1, Height: 24})
	m.Update(tickMsg{gen: m.tickGen, now: time.Now()})
	if m.tickFast {
		t.Fatal("second ticks continued after hiding uptime")
	}
}

func TestProgressiveDirectoryLoad(t *testing.T) {
	m := New(context.Background(), nil, Options{CWD: "/work/ws-0", NoSaveTheme: true})
	defer m.Close()
	m.dirSeq = 1
	// Page 1 arrives with nextCursor -> populates rail immediately.
	m.Update(dirLoadedMsg{
		seq:  1,
		page: 1,
		threads: []sdk.ThreadDirectoryRow{{
			ID: "1", Title: "First", Status: "idle",
			Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/ws-0"},
		}},
		workspaces: []*sdk.ThreadWorkspace{{ID: "ws-0", Name: "ws-0"}},
		nextCursor: "cur-2",
	})
	if len(m.store.Workspaces) != 1 || m.store.ActiveThreadID.Valid() || m.store.FocusedWorkspaceID != "ws-0" {
		t.Fatalf("expected page 1 to populate launch workspace without auto-selecting a thread, got ws=%d active=%q focused=%q", len(m.store.Workspaces), m.store.ActiveThreadID, m.store.FocusedWorkspaceID)
	}
	// Page 2 arrives -> appends without losing page 1.
	m.Update(dirLoadedMsg{
		seq:  1,
		page: 2,
		threads: []sdk.ThreadDirectoryRow{{
			ID: "2", Title: "Second", Status: "idle",
			Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/ws-1"},
		}},
		workspaces: []*sdk.ThreadWorkspace{{ID: "ws-1", Name: "ws-1"}},
	})
	if len(m.store.Workspaces) != 2 {
		t.Fatalf("expected 2 workspaces after page 2, got %d", len(m.store.Workspaces))
	}
}

type indexingBackend struct {
	*fakeBackend
	calls int
}

func (b *indexingBackend) ListThreadDirectory(_ context.Context, opts sdk.ThreadDirectoryOptions) (sdk.ThreadDirectoryPage, error) {
	b.calls++
	if opts.Cursor != "" {
		return sdk.ThreadDirectoryPage{}, fmt.Errorf("index retry used cursor %q", opts.Cursor)
	}
	rows := []sdk.ThreadDirectoryRow{{ID: "7", Status: "idle", Title: "latest", LastMessageMS: 100}, {ID: "9", Status: "idle", Title: "older", LastMessageMS: 1}}
	if b.calls == 1 {
		return sdk.ThreadDirectoryPage{Indexing: true, Threads: rows[1:]}, nil
	}
	return sdk.ThreadDirectoryPage{Threads: rows}, nil
}

func TestDirectoryIndexRetry(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		backend := &indexingBackend{fakeBackend: newFakeBackend()}
		m := New(t.Context(), backend, Options{NoSaveTheme: true, ThemeName: "terminal"})
		t.Cleanup(m.Close)
		_, retry := m.Update(m.loadDirectoryCmd()())
		if retry == nil || m.store.ActiveThreadID.Valid() || m.store.Threads["9"] == nil {
			t.Fatal("partial directory must be browsable, not auto-selected")
		}
		if !slices.Contains(m.dirWatchID, sdk.ID("9")) {
			t.Fatal("partial directory not watched")
		}
		var want sdk.ID // startup stays on the intro until an explicit selection
		if explicit {
			want = "9"
			m.Update(tea.PasteMsg{Content: "startup draft"})
			m.Update(SwitchThreadMsg{ThreadID: want})
		}
		tick := dirRetryMsg{seq: m.dirSeq}
		_, list := m.Update(tick)
		if list == nil {
			t.Fatal("missing fresh listing after indexing")
		}
		m.Update(list())
		if m.store.ActiveThreadID != want || len(m.store.Threads) != 2 || m.dirRetryCount != 0 {
			t.Fatalf("explicit=%t active=%s rows=%d retry=%d", explicit, m.store.ActiveThreadID, len(m.store.Threads), m.dirRetryCount)
		}
		if explicit && m.threadView.composer.Value() != "startup draft" {
			t.Fatal("startup selection dropped the draft")
		}
		if _, cmd := m.Update(tick); cmd != nil {
			t.Fatal("obsolete retry issued a second listing")
		}
	}
}

func TestDirectoryRetryLifetime(t *testing.T) {
	m := New(t.Context(), nil, Options{NoSaveTheme: true})
	defer m.Close()
	partial := func() tea.Cmd {
		_, cmd := m.Update(dirLoadedMsg{seq: m.dirSeq, page: 1, indexing: true, threads: []sdk.ThreadDirectoryRow{{ID: "1", Status: "idle"}}})
		return cmd
	}
	pending := partial()
	stale := dirRetryMsg{seq: m.dirSeq}
	m.loadDirectoryCmd()
	if pending == nil || pending() != nil {
		t.Fatal("refresh did not cancel pending retry")
	}
	if _, cmd := m.Update(stale); cmd != nil {
		t.Fatal("stale retry superseded refresh")
	}
	m.Update(dirLoadedMsg{seq: stale.seq, threads: []sdk.ThreadDirectoryRow{{ID: "5"}}})
	if m.store.Threads["5"] != nil {
		t.Fatal("stale response changed the listing")
	}
	for i := range maxDirectoryRetries {
		if partial() == nil {
			t.Fatalf("stopped after %d retries", i)
		}
		m.Update(dirRetryMsg{seq: m.dirSeq})
	}
	if partial() != nil || m.store.ActiveThreadID.Valid() {
		t.Fatal("expected to wait for normal refresh, without auto-selecting a partial row")
	}
	m.loadDirectoryCmd()
	if _, cmd := m.Update(dirLoadedMsg{seq: m.dirSeq, err: context.DeadlineExceeded}); cmd != nil {
		t.Fatal("ordinary directory error retried")
	}
	pending = partial()
	m.Close()
	if pending == nil || pending() != nil {
		t.Fatal("shutdown did not cancel pending retry")
	}
}

func TestColdMarkdownJumpIsLazy(t *testing.T) {
	m := newLinkedHistoryModel(t.Context())
	defer m.Close()
	m.View()
	before := len(m.threadView.cache)
	m.Update(tea.KeyPressMsg{Code: tea.KeyHome, Mod: tea.ModCtrl})
	m.View()
	if m.threadView.vp.AtBottom() || m.threadView.vp.topAnchor.block != 0 {
		t.Fatal("did not jump to first block")
	}
	if added := len(m.threadView.cache) - before; added != 1 {
		t.Errorf("rendered %d blocks for a single visible block", added)
	}
}

func TestPlanStartsFastTick(t *testing.T) {
	t.Setenv("HUSH_NO_ANIM", "0")
	t.Setenv("TERM", "xterm-256color")
	m := New(t.Context(), nil, Options{NoSaveTheme: true})
	defer m.Close()
	m.scheduleNextTick()
	gen := m.tickGen
	m.Update(plansListMsg{token: m.plansFeed.token, update: sdk.PlanListUpdate{Plans: []sdk.PlanSummary{{ID: "p1", Running: true, Total: 1}}}})
	if m.tickGen == gen || !m.tickFast {
		t.Fatal("plan did not wake the idle ticker")
	}
}
