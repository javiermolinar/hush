package v2

import (
	"context"
	"fmt"
	"image/color"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/javiermolinar/hush/sdk"
)

var benchSink string

func newBenchModel(w, h int) *Model {
	m := New(context.Background(), nil, Options{CWD: "/work/workspace-00", NoSaveTheme: true, Fills: FillOn})
	m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
	m.Update(tea.BackgroundColorMsg{Color: color.NRGBA{R: 0x16, G: 0x18, B: 0x20, A: 0xff}})
	m.Update(tea.ForegroundColorMsg{Color: color.NRGBA{R: 0xe6, G: 0xe9, B: 0xf2, A: 0xff}})
	seedPerfWorkspaces(m, 30, 15)
	seedPerfTranscript(m, "1", 200)
	m.Store().Connected = true
	m.Store().StartedAt = m.now.Add(-4 * time.Minute)
	if m.Store().ActiveState != nil {
		m.Store().ActiveState.Agent.Model = &sdk.Model{Provider: "anthropic", ModelID: "claude-opus-4"}
		m.Store().ActiveState.Agent.ThinkingLevel = "max"
		m.Store().ActiveState.Usage = sdk.Usage{TotalTokens: 1_240_000, CostUSD: 4.18}
	}
	reported := uint64(62000)
	m.Store().ApplyIntro(sdk.IntroReport{
		Context: &sdk.IntroContext{Window: 200000, ReportedTokens: &reported},
	})
	add, rem := int64(42), int64(18)
	m.Store().ApplyGitDiff(sdk.GitDiffUpdate{
		Summary: sdk.GitDiffSummary{
			Revision: "r1",
			Range:    sdk.GitDiffHead,
			Branch:   "main",
			Files:    []sdk.GitDiffFile{{Path: "tui/v2/model.go", Status: "M", Added: &add, Removed: &rem, Text: true}},
		},
	})
	m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return m
}

func BenchmarkViewWideThread(b *testing.B) {
	m := newBenchModel(140, 42)
	defer m.Close()
	benchSink = m.View().Content
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		benchSink = m.View().Content
	}
}

func BenchmarkViewNarrow(b *testing.B) {
	m := newBenchModel(80, 24)
	defer m.Close()
	benchSink = m.View().Content
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		benchSink = m.View().Content
	}
}

func BenchmarkComposerTyping(b *testing.B) {
	m := newBenchModel(140, 42)
	defer m.Close()
	m.threadView.composer.SetValue("Draft message for Lip Gloss composer benchmark with enough text to wrap cleanly ")
	benchSink = m.View().Content
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		if i%2 == 0 {
			m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
		} else {
			m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
		}
		benchSink = m.View().Content
	}
}

func BenchmarkRailNavigation(b *testing.B) {
	m := newBenchModel(140, 42)
	defer m.Close()
	m.Update(FocusRailMsg{})
	benchSink = m.View().Content
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		code := tea.KeyDown
		if i%20 >= 10 {
			code = tea.KeyUp
		}
		m.Update(tea.KeyPressMsg{Code: code})
		benchSink = m.View().Content
	}
}

func BenchmarkPlanView(b *testing.B) {
	m := newBenchModel(140, 42)
	defer m.Close()
	steps := make([]sdk.PlanStep, 20)
	for i := range steps {
		status := "pending"
		if i < 6 {
			status = "done"
		} else if i == 6 {
			status = "running"
		}
		steps[i] = sdk.PlanStep{
			ID:     fmt.Sprintf("s%d", i),
			Title:  fmt.Sprintf("Step %d", i),
			Prompt: strings.Repeat("Implement step carefully. ", 10),
			Status: status,
		}
	}
	plan := sdk.Plan{
		ID: "p1", Title: "Lip Gloss Overhaul Plan", Workspace: "/work/workspace-00", Revision: 3, Steps: steps,
		Runs: []sdk.PlanActiveRun{{ThreadID: "1", StepIDs: []string{"s6"}}},
	}
	m.Store().ActivePlanID = "p1"
	m.Store().ApplySubagents("1", sdk.SubagentUpdate{
		Workers: []sdk.Subagent{{
			ID: "w1", Title: "Step 6", Status: "running", CWD: "/work/workspace-00",
			Model: "claude-opus-4", Thinking: "high",
			Text: strings.Repeat("→ read tui/v2/model.go\nChecking the render path with `tui/v2/rail.go` and [docs](https://example.org).\n\n", 80),
		}},
	}, time.Now())
	m.Update(OpenPlanMsg{PlanID: "p1"})
	m.Store().ApplyPlanDetail("p1", sdk.PlanUpdate{Snapshot: sdk.PlanSnapshot{Plan: plan}})
	benchSink = m.View().Content
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		code := tea.KeyDown
		if i%10 >= 5 {
			code = tea.KeyUp
		}
		m.Update(tea.KeyPressMsg{Code: code})
		benchSink = m.View().Content
	}
}

func BenchmarkDiffViewer(b *testing.B) {
	m := newBenchModel(140, 42)
	defer m.Close()
	add, rem := int64(750), int64(120)
	sum := sdk.GitDiffSummary{
		Revision: "r1",
		Range:    sdk.GitDiffHead,
		Branch:   "main",
		Files: []sdk.GitDiffFile{
			{Path: "tui/v2/model.go", Status: "M", Added: &add, Removed: &rem, Text: true},
			{Path: "tui/v2/thread_view.go", Status: "M", Added: &add, Removed: &rem, Text: true},
		},
	}
	patch := sdk.GitDiffPatch{Lines: make([]sdk.GitDiffLine, 1500)}
	for i := range patch.Lines {
		kind := "add"
		if i%5 == 0 {
			kind = "del"
		} else if i%3 == 0 {
			kind = "ctx"
		}
		patch.Lines[i] = sdk.GitDiffLine{Kind: kind, OldLine: i + 1, NewLine: i + 1, Text: "  // diff line content with context"}
	}
	m.overlay.OpenDiff(&sum)
	m.overlay.SetDiffPatch(0, patch, nil, &m.palette)
	benchSink = m.View().Content
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		code := tea.KeyDown
		if i%40 >= 20 {
			code = tea.KeyUp
		}
		m.Update(tea.KeyPressMsg{Code: code})
		benchSink = m.View().Content
	}
}

func BenchmarkArchiveModalOverlay(b *testing.B) {
	m := newBenchModel(140, 42)
	defer m.Close()
	m.Store().Capabilities = map[string]uint64{"threadDirectory": sdk.ThreadManagementVersion}
	m.overlay.kind = OverlayThreadArchive
	m.overlay.archive = threadArchiveRequest{id: "1", archived: true}
	benchSink = m.View().Content
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		benchSink = m.View().Content
	}
}

func BenchmarkWorkspaceTrustOverlay(b *testing.B) {
	m := newBenchModel(140, 42)
	defer m.Close()
	m.overlay.kind = OverlayWorkspaceTrust
	m.overlay.trust = workspaceTrustState{
		cwd:    "/work/workspace-00",
		path:   "/work/workspace-00",
		decide: func(context.Context, bool) error { return nil },
	}
	benchSink = m.View().Content
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		benchSink = m.View().Content
	}
}

func BenchmarkLinkedStreaming(b *testing.B) {
	m := newBenchModel(140, 42)
	defer m.Close()
	answer := perfLinkedAnswer(16 << 10)
	const step = 40
	n := 400
	m.Store().ActiveState.Run = &sdk.Run{TaskID: "r1"}
	m.Store().ActiveState.Streaming = &sdk.Streaming{
		Attempt: 1,
		Blocks:  []sdk.Block{{Type: "text", Text: answer[:n]}},
	}
	benchSink = m.View().Content
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		n += step
		if n > len(answer) {
			n = 400
		}
		m.Store().ActiveState.Streaming = &sdk.Streaming{
			Attempt: 1,
			Blocks:  []sdk.Block{{Type: "text", Text: answer[:n]}},
		}
		benchSink = m.View().Content
	}
}

func newLinkedHistoryModel(ctx context.Context) *Model {
	m := New(ctx, nil, Options{ThemeName: "terminal", NoSaveTheme: true, Fills: FillOn})
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 42})
	m.Update(SwitchThreadMsg{ThreadID: "1"})
	entries := perfEntries("1", 40)
	for i := range entries {
		entries[i].Messages[0].Blocks[0].Text = perfLinkedAnswer(4096)
	}
	m.store.ApplySnapshot(sdk.Snapshot{State: sdk.State{Thread: sdk.Thread{ID: "1"}, Window: sdk.TranscriptWindow{Entries: entries}}}, m.now)
	return m
}

func BenchmarkColdMarkdownJump(b *testing.B) {
	m := newLinkedHistoryModel(b.Context())
	defer m.Close()
	m.View()
	for b.Loop() {
		b.StopTimer()
		m.Update(tea.KeyPressMsg{Code: tea.KeyEnd, Mod: tea.ModCtrl})
		m.View()
		clear(m.threadView.cache)
		b.StartTimer()
		m.Update(tea.KeyPressMsg{Code: tea.KeyHome, Mod: tea.ModCtrl})
		benchSink = m.View().Content
	}
}

func BenchmarkTypingLargeTool(b *testing.B) {
	m := New(b.Context(), nil, Options{ThemeName: "terminal", NoSaveTheme: true, Fills: FillOn})
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 42})
	m.Update(SwitchThreadMsg{ThreadID: "1"})
	entries := perfEntries("1", 1)
	entries[0].Messages[0].Blocks = []sdk.Block{{
		Type: "toolCall", Name: "write", ID: "call1",
		Arguments: []byte(`{"path":"file.txt","content":"` + strings.Repeat("a", 256<<10) + `"}`),
	}}
	m.store.ApplySnapshot(sdk.Snapshot{State: sdk.State{
		Thread: sdk.Thread{ID: "1"}, Run: &sdk.Run{TaskID: "123"},
		Tools:  []sdk.Tool{{Name: "write", CallID: "call1", Status: "running"}},
		Window: sdk.TranscriptWindow{Entries: entries},
	}}, m.now)
	if _, activity := m.store.ActiveActivityText(); activity != "editing file.txt" {
		b.Fatal(activity)
	}
	m.View()
	for i := 0; b.Loop(); i++ {
		k := tea.KeyPressMsg{Code: 'z', Text: "z"}
		if i%2 == 1 {
			k = tea.KeyPressMsg{Code: tea.KeyBackspace}
		}
		m.Update(k)
		benchSink = m.View().Content
	}
}
