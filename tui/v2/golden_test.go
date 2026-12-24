package v2

import (
	"bytes"
	"context"
	"flag"
	"image"
	"image/color"
	"image/png"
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

var updateGoldens = flag.Bool("update", false, "update tui/v2 golden files")

func newGoldenFixtureModel(t *testing.T, opts Options) (*Model, *fakeBackend) {
	t.Helper()
	// The reference frames include the running spinner.
	t.Setenv("HUSH_NO_ANIM", "0")
	t.Setenv("TERM", "xterm-256color")
	t0 := time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC)
	plans, details, history := make26PlanFixture()

	add195, rem126 := int64(195), int64(126)
	reported := uint64(62000)

	fb := newFakeBackend()
	fb.plans = plans
	fb.planDetails = details
	fb.planHistory = history
	fb.threads = []sdk.ThreadDirectoryRow{
		{ID: "3", Title: "code look", Status: "running", LastMessageMS: 5000, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/hush", Branch: "main"}},
		{ID: "2", Title: "install runta-dev", Status: "done", LastMessageMS: 4500, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/hush", Branch: "main"}},
		{ID: "4", Title: "ask user", Status: "parked", LastMessageMS: 4000, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/francix"}},
		{ID: "5", Title: "tempo ingestion", Status: "done", LastMessageMS: 3500, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/tempo"}},
		{ID: "6", Title: "canvas renderer", Status: "running", LastMessageMS: 3000, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/canvas"}},
		{ID: "7", Title: "scratch notes", Status: "idle", LastMessageMS: 2000, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/scratch"}},
	}
	fb.workspaces = []*sdk.ThreadWorkspace{
		{ID: "git:/work/hush/.git", Name: "hush"},
		{ID: "git:/work/hush/.git", Name: "hush"},
		{ID: "git:/work/francix/.git", Name: "francix"},
		{ID: "git:/work/tempo/.git", Name: "tempo"},
		{ID: "git:/work/canvas/.git", Name: "canvas"},
		{ID: "git:/work/scratch/.git", Name: "scratch"},
	}
	fb.entries["3"] = []sdk.Entry{
		{
			ID: "30", ThreadID: "3", Kind: "pi.user",
			Messages: []sdk.Message{{
				Role:        "user",
				TimestampMS: 1700000010000,
				Blocks:      []sdk.Block{{Type: "text", Text: "Look at how the review simplifications touch workspace trust."}},
			}},
		},
		{
			ID: "31", ThreadID: "3", Kind: "model",
			Messages: []sdk.Message{{
				Role:        "assistant",
				TimestampMS: 1700000011000,
				Blocks: []sdk.Block{
					{Type: "thinking", Text: "Checking workspace trust grants against delegate paths."},
					{Type: "text", Text: "Waiting on the reviewer before changing anything.\n\n```go\nfunc VerifyGrant(cwd string) bool {\n\treturn cwd != \"\"\n}\n```"},
				},
			}},
		},
	}
	fb.states["3"] = sdk.State{
		Thread: sdk.Thread{ID: "3"},
		Agent:  sdk.Agent{Model: &sdk.Model{Provider: "anthropic", ModelID: "claude-opus-4"}, ThinkingLevel: "max", CWD: "/work/hush"},
		Usage:  sdk.Usage{TotalTokens: 38300000, CostUSD: 25.12},
		Run:    &sdk.Run{TaskID: "99", SubmissionIDs: []sdk.ID{"77"}},
	}
	fb.gitDiffs["3"] = sdk.GitDiffSummary{
		Revision:   "rev-hush-1",
		Range:      sdk.GitDiffHead,
		Branch:     "main",
		Checkpoint: true,
		Files: []sdk.GitDiffFile{
			{Path: "internal/trust/policy.go", Status: "M", Added: &add195, Removed: &rem126, Text: true},
			{Path: "internal/plan/tools.go", Status: "M", Text: true},
		},
	}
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
	fb.intro = sdk.IntroReport{
		Revision:    1,
		StartedAtMS: t0.Add(-3 * time.Second).UnixMilli(),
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
	m.Update(dirLoadedMsg{seq: m.dirSeq, threads: fb.threads, workspaces: fb.workspaces})
	m.store.SetActiveThread("3")
	m.store.MarkUnread("5")
	st := fb.states["3"]
	st.Window.Entries = fb.entries["3"]
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 1, State: st}, t0)
	m.store.ApplyGitDiff(sdk.GitDiffUpdate{Revision: "rev-hush-1", Summary: fb.gitDiffs["3"]})
	m.store.ApplyIntro(fb.intro)
	m.store.ApplyPlans(sdk.PlanListUpdate{Plans: plans})
	m.store.ApplySubagents("3", sdk.SubagentUpdate{Workers: fb.subagents["3"]}, t0)
	// Advance clock 4 minutes so canvas shows "◐ 4m" and active run shows "4m 00s".
	m.now = t0.Add(4 * time.Minute)
	m.rail.Sync(m.store)
	m.rail.FocusActiveThread("3")
	return m, fb
}

func assertGolden(t *testing.T, name string, frame string, width, height int) {
	t.Helper()
	assertFrameGeometry(t, frame, width, height)
	got := ansi.Strip(frame) + "\n"
	path := filepath.Join("testdata", name+".txt")
	if *updateGoldens {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	wantBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s (run with -update to create): %v", path, err)
	}
	if want := string(wantBytes); got != want {
		t.Fatalf("golden %s mismatch:\n--- got ---\n%s--- want ---\n%s", path, got, want)
	}
}

func firstContentColumn(paneRow string, skipBorder bool) int {
	col := 0
	for _, r := range paneRow {
		if skipBorder && col == 0 && r == '│' {
			col++
			continue
		}
		if r != ' ' {
			return col
		}
		col++
	}
	return -1
}

// assertContentColumnAlignment verifies that header breadcrumb, transcript text,
// and composer share the exact same first content column inside the main pane.
func assertContentColumnAlignment(t *testing.T, label, frame string, originX int, transcriptSubstr, composerSubstr string) {
	t.Helper()
	lines := strings.Split(ansi.Strip(frame), "\n")
	if len(lines) < 4 {
		t.Fatalf("%s: frame too short (%d lines)", label, len(lines))
	}
	headerSeg := ansi.Cut(lines[0], originX, ansi.StringWidth(lines[0]))
	headerCol := firstContentColumn(headerSeg, false)

	transcriptCol := -1
	statusCol := -1
	composerCol := -1
	for _, line := range lines[1:] {
		seg := ansi.Cut(line, originX, ansi.StringWidth(line))
		if transcriptCol < 0 && strings.Contains(seg, transcriptSubstr) {
			transcriptCol = firstContentColumn(seg, false)
		}
		if statusCol < 0 && strings.Contains(seg, "THINKING") {
			statusCol = firstContentColumn(seg, false)
		}
		if composerCol < 0 && strings.Contains(seg, composerSubstr) {
			composerCol = firstContentColumn(seg, true)
		}
	}
	if headerCol < 0 || transcriptCol < 0 || statusCol < 0 || composerCol < 0 {
		t.Fatalf("%s: failed to locate rows (headerCol=%d transcriptCol=%d statusCol=%d composerCol=%d)", label, headerCol, transcriptCol, statusCol, composerCol)
	}
	if headerCol != transcriptCol || headerCol != composerCol || statusCol != composerCol {
		t.Fatalf("%s: first content column mismatch: header=%d transcript=%d status=%d composer=%d (want all equal)", label, headerCol, transcriptCol, statusCol, composerCol)
	}
}

func assertUserRuleAlignment(t *testing.T, label, frame string, originX int, userSubstr string) {
	t.Helper()
	lines := strings.Split(ansi.Strip(frame), "\n")
	userCol, composerCol := -1, -1
	for _, line := range lines {
		seg := ansi.Cut(line, originX, ansi.StringWidth(line))
		switch {
		case strings.Contains(seg, userSubstr):
			userCol = firstContentColumn(seg, false)
		case strings.Contains(seg, "steer ›"):
			composerCol = firstContentColumn(seg, false)
		}
	}
	if userCol != 0 || composerCol != 0 {
		t.Fatalf("%s: left rule mismatch: user=%d composer=%d (want both 0)", label, userCol, composerCol)
	}
}

func TestGoldenFrames(t *testing.T) {
	t.Run("wide", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
		frame := m.View().Content
		assertGolden(t, "wide", frame, 140, 34)
		assertContentColumnAlignment(t, "wide", frame, m.mainPaneOriginX(), "Waiting on the reviewer", "steer ›")
		assertUserRuleAlignment(t, "wide", frame, m.mainPaneOriginX(), "Look at how the review")
	})

	t.Run("folded-paste", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		m.Update(tea.PasteMsg{Content: "Review this: "})
		m.Update(tea.PasteMsg{Content: strings.Repeat("a pasted line\n", 11) + "final line"})
		assertGolden(t, "folded-paste", m.View().Content, 80, 24)
	})

	t.Run("archive-confirmation", func(t *testing.T) {
		m, _ := newArchiveTestModel(t, false)
		openArchiveSlash(t, m)
		assertGolden(t, "archive-confirmation", m.View().Content, 80, 24)
	})

	t.Run("wide-rail-focused", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
		m.store.PlansSectionExpanded = true
		m.store.AgentsSectionExpanded = true
		m.rail.Sync(m.store)
		m.setFocus(FocusRail)
		frame := m.View().Content
		assertGolden(t, "wide-rail-focused", frame, 140, 34)
		assertContentColumnAlignment(t, "wide-rail-focused", frame, m.mainPaneOriginX(), "Waiting on the reviewer", "steer ›")
	})

	t.Run("wide-plan-view", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
		m.store.PlansSectionExpanded = true
		m.rail.Sync(m.store)
		m.store.ActivePlanID = "p-run-1"
		m.store.ApplyPlanDetail("p-run-1", sdk.PlanUpdate{Snapshot: sdk.PlanSnapshot{Revision: "r1", Plan: fb.planDetails["p-run-1"]}})
		m.mainMode = MainPlan
		m.planView.Open("p-run-1", "plan:p-run-1", m.store.ActivePlan)
		m.rail.SetActiveOverlay("p-run-1", "")
		assertGolden(t, "wide-plan-view", m.View().Content, 140, 34)
	})

	t.Run("narrow", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		assertGolden(t, "narrow", m.View().Content, 80, 24)
	})

	t.Run("narrow-drawer", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		m.store.PlansSectionExpanded = true
		m.rail.Sync(m.store)
		m.setFocus(FocusRail)
		assertGolden(t, "narrow-drawer", m.View().Content, 80, 24)
	})

	t.Run("tiny", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 50, Height: 20})
		frame := m.View().Content
		assertGolden(t, "tiny", frame, 50, 20)
		assertContentColumnAlignment(t, "tiny", frame, m.mainPaneOriginX(), "Waiting on the reviewer", "steer ›")
	})

	t.Run("tiny-drawer", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 50, Height: 20})
		m.setFocus(FocusRail)
		assertGolden(t, "tiny-drawer", m.View().Content, 50, 20)
	})

	t.Run("diff-viewer", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
		sum := fb.gitDiffs["3"]
		m.overlay.OpenDiff(&sum)
		patch, _ := fb.GitDiffFile(context.Background(), "3", "rev-hush-1", 0)
		m.overlay.SetDiffPatch(0, patch, nil, &m.palette)
		assertGolden(t, "diff-viewer", m.View().Content, 140, 34)
	})

	t.Run("theme-picker", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "panther"})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
		m.overlay.OpenThemePicker(m.activeTheme, m.fills)
		assertGolden(t, "theme-picker", m.View().Content, 140, 34)
	})
}

func TestV2ThemeCapturesDarkAndLight(t *testing.T) {
	palettes := []struct {
		name   string
		bg, fg color.NRGBA
		light  bool
	}{
		{"mocha-dark", color.NRGBA{R: 30, G: 30, B: 46, A: 255}, color.NRGBA{R: 205, G: 214, B: 244, A: 255}, false},
		{"latte-light", color.NRGBA{R: 239, G: 241, B: 245, A: 255}, color.NRGBA{R: 76, G: 79, B: 105, A: 255}, true},
	}

	for _, p := range palettes {
		t.Run(p.name, func(t *testing.T) {
			m, fb := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "panther"})
			defer m.Close()

			m.Update(tea.BackgroundColorMsg{Color: p.bg})
			m.Update(tea.ForegroundColorMsg{Color: p.fg})
			m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})

			if m.palette.Light != p.light {
				t.Fatalf("expected palette.Light=%v for %s, got %v", p.light, p.name, m.palette.Light)
			}
			// Verify key semantic roles meet WCAG 4.5:1 contrast against terminal background.
			for _, role := range []theme.Role{theme.RoleQuiet, theme.RoleAccent, theme.RoleSuccess, theme.RoleWarning, theme.RoleError} {
				if sw := m.palette.Swatch(role); sw != nil {
					if ratio := theme.ContrastRatio(sw, p.bg); ratio < theme.MinTextContrast {
						t.Errorf("%s role %d contrast %.2f < %.1f", p.name, role, ratio, theme.MinTextContrast)
					}
				}
			}

			capture := func(label string, w, h int) {
				m.Update(tea.WindowSizeMsg{Width: w, Height: h})
				frame := m.View().Content
				assertFrameGeometry(t, frame, w, h)
				if dir := os.Getenv("HUSH_V2_FRAMES"); dir != "" {
					if err := os.WriteFile(filepath.Join(dir, p.name+"-"+label+".ansi"), []byte(frame+"\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}

			capture("wide", 140, 34)
			m.store.PlansSectionExpanded = true
			m.store.AgentsSectionExpanded = true
			m.rail.Sync(m.store)
			m.setFocus(FocusRail)
			capture("wide-rail-open", 140, 34)

			m.setFocus(FocusComposer)
			m.store.ActivePlanID = "p-run-1"
			m.store.ApplyPlanDetail("p-run-1", sdk.PlanUpdate{Snapshot: sdk.PlanSnapshot{Revision: "r1", Plan: fb.planDetails["p-run-1"]}})
			m.mainMode = MainPlan
			m.planView.Open("p-run-1", "plan:p-run-1", m.store.ActivePlan)
			capture("plan-view", 140, 34)

			m.closeSubViews()
			capture("narrow", 80, 24)
			m.setFocus(FocusRail)
			capture("narrow-drawer", 80, 24)
			m.setFocus(FocusComposer)
			capture("tiny", 50, 20)
			m.Update(tea.PasteMsg{Content: strings.Repeat("a pasted line\n", 11) + "final line"})
			capture("folded-paste", 80, 24)

			archive, _ := newArchiveTestModel(t, false)
			archive.palette = m.palette
			openArchiveSlash(t, archive)
			for _, surface := range []theme.SurfaceMode{theme.SurfaceTransparent, theme.SurfaceTinted, theme.SurfaceSolid} {
				named := theme.ResolveNamed("panther")
				named.Surface = surface
				archive.palette.Refresh(named, FillOn)
				frame := archive.View().Content
				assertFrameGeometry(t, frame, 80, 24)
				if !strings.Contains(ansi.Strip(frame), "↵ Archive thread") {
					t.Fatalf("archive confirmation not visible on %s surface", surface)
				}
				if dir := os.Getenv("HUSH_V2_FRAMES"); dir != "" {
					name := p.name + "-archive-" + string(surface) + ".ansi"
					if err := os.WriteFile(filepath.Join(dir, name), []byte(frame+"\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

func diffBadgeClick(t *testing.T, frame string) tea.MouseClickMsg {
	t.Helper()
	for y, row := range strings.Split(ansi.Strip(frame), "\n") {
		if prefix, _, found := strings.Cut(row, "±2 +195 -126"); found {
			return tea.MouseClickMsg{X: ansi.StringWidth(prefix), Y: y, Button: tea.MouseLeft}
		}
	}
	t.Fatal("diff badge was not rendered")
	return tea.MouseClickMsg{}
}

func TestPhase6ParityOverlaysCopyFilterAndThemes(t *testing.T) {
	t.Run("thread_switcher_ctrl_t_filters_and_switches", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

		m.Update(tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl})
		if m.Overlay() != OverlayThreadSwitcher {
			t.Fatalf("expected OverlayThreadSwitcher on ctrl+t, got %v", m.Overlay())
		}
		for _, ch := range "tempo" {
			m.Update(tea.KeyPressMsg{Text: string(ch), Code: ch})
		}
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		drainCmds(t, m, cmd, 3)
		if m.Overlay() != OverlayNone {
			t.Fatalf("expected overlay closed after Enter, got %v", m.Overlay())
		}
		if m.store.ActiveThreadID != "5" {
			t.Fatalf("expected switched to tempo thread 5, got %q", m.store.ActiveThreadID)
		}
	})

	t.Run("model_picker_ctrl_l_and_thinking_shift_tab_and_settings", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

		// ctrl+l opens model picker and loads catalog.
		_, cmd := m.Update(tea.KeyPressMsg{Code: 'l', Mod: tea.ModCtrl})
		drainCmds(t, m, cmd, 3)
		if m.Overlay() != OverlayModelPicker {
			t.Fatalf("expected OverlayModelPicker, got %v", m.Overlay())
		}
		if !strings.Contains(ansi.Strip(m.View().Content), "GPT-5") {
			t.Fatal("expected GPT-5 in model picker")
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		_, applyCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		drainCmds(t, m, applyCmd, 3)
		if len(fb.configured) == 0 || fb.configured[0] != "3:openai/gpt-5@medium" {
			t.Fatalf("expected ConfigureCatalogThread for gpt-5 with compatible thinking level, got %#v (notice=%q)", fb.configured, m.store.Notice)
		}
		if m.store.NoticeRole == theme.RoleError {
			t.Fatalf("unexpected error notice after selecting model: %q", m.store.Notice)
		}

		// shift+tab opens thinking picker.
		m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
		if m.Overlay() != OverlayThinkingPicker {
			t.Fatalf("expected OverlayThinkingPicker on shift+tab, got %v", m.Overlay())
		}
		_, escThink := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		drainCmds(t, m, escThink, 2)
		if m.Overlay() != OverlayNone {
			t.Fatal("expected Esc to close thinking picker")
		}

		// /config opens settings; Tab toggles Thread <-> Default scope; reasoning expands thoughts.
		_, cmd = m.Update(SlashCommandMsg{Command: "/config", Raw: "/config"})
		drainCmds(t, m, cmd, 3)
		if m.Overlay() != OverlaySettings {
			t.Fatalf("expected OverlaySettings, got %v", m.Overlay())
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
		if !m.overlay.settingsDefault {
			t.Fatal("expected Tab in Settings to switch to Default scope")
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		_, rCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyRight})
		drainCmds(t, m, rCmd, 3)
		if !m.threadView.ShowReasoning() {
			t.Fatal("expected reasoning setting to expand thinking blocks")
		}
	})

	t.Run("diff_viewer_files_and_patch_scroll", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

		_, cmd := m.Update(SlashCommandMsg{Command: "/diff", Raw: "/diff"})
		drainCmds(t, m, cmd, 3)
		if m.Overlay() != OverlayDiff {
			t.Fatalf("expected OverlayDiff, got %v", m.Overlay())
		}
		if !strings.Contains(ansi.Strip(m.View().Content), "internal/trust/policy.go") {
			t.Fatal("expected changed file in diff list")
		}
		_, patchCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		drainCmds(t, m, patchCmd, 3)
		plain := ansi.Strip(m.View().Content)
		if !strings.Contains(plain, "NewClientWithTimeout") {
			t.Fatalf("expected diff patch content:\n%s", plain)
		}
		// Esc returns to file list, second Esc closes overlay.
		m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		if m.Overlay() != OverlayDiff || m.overlay.diffPatch != nil {
			t.Fatal("expected first Esc to return from patch to file list")
		}
		_, closeCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		drainCmds(t, m, closeCmd, 2)
		if m.Overlay() != OverlayNone {
			t.Fatal("expected second Esc to close diff viewer")
		}
	})

	t.Run("theme_picker_live_preview_and_esc_restore", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{ThemeName: "panther", Fills: FillOn})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

		m.Update(SlashCommandMsg{Command: "/theme", Raw: "/theme"})
		if m.Overlay() != OverlayThemePicker {
			t.Fatalf("expected OverlayThemePicker, got %v", m.Overlay())
		}
		// Move down to preview gruvbox.
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		drainCmds(t, m, cmd, 2)
		if m.activeTheme.Name != "gruvbox" {
			t.Fatalf("expected live preview gruvbox, got %q", m.activeTheme.Name)
		}
		// Esc restores panther.
		_, escCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		drainCmds(t, m, escCmd, 3)
		if m.activeTheme.Name != "panther" {
			t.Fatalf("expected Esc to restore panther, got %q", m.activeTheme.Name)
		}
	})

	t.Run("theme_picker_loads_local_v2_json", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		dir := filepath.Join(home, ".hush", "themes")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		custom := `{"version":2,"base":"auto","surface":"tinted","colors":{"accent":"#7aa2f7","running":"#ff9e64","warn":"#e0af68","ok":"#9ece6a","subagent":"#bb9af7","err":"#f7768e"}}`
		if err := os.WriteFile(filepath.Join(dir, "tokyo.json"), []byte(custom), 0o600); err != nil {
			t.Fatal(err)
		}
		m := New(t.Context(), newFakeBackend(), Options{ThemeName: "terminal", Fills: FillOn})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
		m.Update(tea.BackgroundColorMsg{Color: theme.RGB(0x0e1116)})

		_, cmd := m.Update(SlashCommandMsg{Command: "/theme", Raw: "/theme"})
		drainCmds(t, m, cmd, 3)
		var found bool
		for _, c := range m.overlay.themeChoices {
			if c.Name == "tokyo" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("local custom theme 'tokyo' not loaded into v2 picker: %+v", m.overlay.themeChoices)
		}
		// Navigate to tokyo and apply; save runs asynchronously via saveThemeCmd.
		for m.overlay.cursor < len(m.overlay.themeChoices) && m.overlay.themeChoices[m.overlay.cursor].Name != "tokyo" {
			_, mv := m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
			drainCmds(t, m, mv, 2)
		}
		if m.activeTheme.Name != "tokyo" {
			t.Fatalf("expected live preview tokyo, got %q", m.activeTheme.Name)
		}
		if m.palette.Swatch(theme.RoleRunning) != theme.RGB(0xff9e64) || m.palette.Swatch(theme.RoleSubagent) != theme.RGB(0xbb9af7) {
			t.Fatalf("6-color theme did not apply running/subagent: running=%v subagent=%v",
				m.palette.Swatch(theme.RoleRunning), m.palette.Swatch(theme.RoleSubagent))
		}
		_, applyCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		drainCmds(t, m, applyCmd, 4)
		saved, err := os.ReadFile(filepath.Join(home, ".hush", "state", "ui.json"))
		if err != nil || !strings.Contains(string(saved), `"theme":"tokyo"`) {
			t.Fatalf("saved theme = %q, err=%v", string(saved), err)
		}
	})

	t.Run("copy_answer_copy_code_ctrl_o_and_rail_filter", func(t *testing.T) {
		var copied string
		m, _ := newGoldenFixtureModel(t, Options{CopyText: func(s string) error { copied = s; return nil }})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

		m.Update(SlashCommandMsg{Command: "/copy", Raw: "/copy"})
		if !strings.Contains(copied, "Waiting on the reviewer") {
			t.Fatalf("expected last answer copied, got %q", copied)
		}
		m.Update(SlashCommandMsg{Command: "/copy-code", Raw: "/copy-code"})
		if !strings.Contains(copied, "func VerifyGrant") {
			t.Fatalf("expected last code block copied, got %q", copied)
		}

		// ctrl+o expands reasoning in transcript.
		m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
		if !strings.Contains(ansi.Strip(m.View().Content), "Checking workspace trust grants") {
			t.Fatal("expected ctrl+o to show expanded thinking text in transcript")
		}

		// '/' in rail filters workspaces/threads and Esc clears filter.
		m.setFocus(FocusRail)
		m.Update(tea.KeyPressMsg{Text: "/", Code: '/'})
		for _, ch := range "canvas" {
			m.Update(tea.KeyPressMsg{Text: string(ch), Code: ch})
		}
		plain := ansi.Strip(m.View().Content)
		if !strings.Contains(plain, "canvas") || strings.Contains(plain, "francix") {
			t.Fatalf("expected rail filter to narrow to canvas:\n%s", plain)
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		if m.rail.FilterQuery() != "" {
			t.Fatal("expected Esc to clear rail filter")
		}
	})

	t.Run("live_slash_popup_and_ctrl_o_expands_thoughts_and_tool_bursts", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

		// Typing "/" in composer opens docked slash completion popup immediately.
		m.Update(tea.KeyPressMsg{Text: "/", Code: '/'})
		plain := ansi.Strip(m.View().Content)
		assertFrameGeometry(t, m.View().Content, 140, 34)
		for _, want := range []string{"/threads", "/plan", "/diff", "/model", "/theme", "/config"} {
			if !strings.Contains(plain, want) {
				t.Errorf("expected %q in live slash popup:\n%s", want, plain)
			}
		}

		// Typing "q" narrows to /quit.
		m.Update(tea.KeyPressMsg{Text: "q", Code: 'q'})
		if !strings.Contains(ansi.Strip(m.View().Content), "/quit") {
			t.Fatal("expected /q to narrow slash popup to /quit")
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})

		// Typing "d" narrows to /diff first; Enter opens OverlayDiff immediately.
		m.Update(tea.KeyPressMsg{Text: "d", Code: 'd'})
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		drainCmds(t, m, cmd, 3)
		if m.Overlay() != OverlayDiff {
			t.Fatalf("expected /d + Enter to open OverlayDiff, got %v", m.Overlay())
		}
		_, closeCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		drainCmds(t, m, closeCmd, 2)

		// Typing "/m" + Tab completes "/model".
		m.Update(tea.KeyPressMsg{Text: "/", Code: '/'})
		m.Update(tea.KeyPressMsg{Text: "m", Code: 'm'})
		m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
		if got := m.threadView.composer.Value(); got != "/model" {
			t.Fatalf("expected Tab completion '/model', got %q", got)
		}
		// Esc dismisses slash popup while preserving the draft (H3), and Ctrl+C clears draft without quitting (M1).
		m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		if m.threadView.composer.Value() != "/model" {
			t.Fatalf("expected Esc to dismiss popup without wiping draft, got %q", m.threadView.composer.Value())
		}
		if _, open := m.threadView.slashSuggestions(); open {
			t.Fatal("expected slash popup dismissed after Esc")
		}
		_, ccCmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
		if ccCmd != nil {
			t.Fatal("expected first Ctrl+C with non-empty draft to clear draft rather than quit")
		}
		if !m.threadView.ComposerEmpty() {
			t.Fatal("expected Ctrl+C to clear composer draft")
		}

		// Switch to thread 1 (which has a tool burst "edit client.go") and add a thinking block;
		// ctrl+o must expand BOTH thinking and the tool burst, and show "details" on status rule.
		m.store.SetActiveThread("1")
		st := fb.states["1"]
		st.Window.Entries = append([]sdk.Entry(nil), fb.entries["1"]...)
		st.Window.Entries[2].Messages[0].Blocks = append(
			[]sdk.Block{{Type: "thinking", Text: "Checking defaultTimeout fallback"}},
			st.Window.Entries[2].Messages[0].Blocks...,
		)
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 2, State: st}, m.now)

		// Folded before ctrl+o.
		folded := ansi.Strip(m.View().Content)
		if strings.Contains(folded, "Checking defaultTimeout fallback") || strings.Contains(folded, "→ edit client.go") {
			t.Fatalf("expected thinking and tool details folded initially:\n%s", folded)
		}

		// ctrl+o expands both thinking and tool burst.
		m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
		expanded := ansi.Strip(m.View().Content)
		for _, want := range []string{"▾ Thought", "Checking defaultTimeout fallback", "▾ edited 1 file", "→ edit client.go", "details"} {
			if !strings.Contains(expanded, want) {
				t.Errorf("expected %q after ctrl+o:\n%s", want, expanded)
			}
		}

		// ctrl+x o leader chord folds both back.
		m.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
		m.Update(tea.KeyPressMsg{Text: "o", Code: 'o'})
		refolded := ansi.Strip(m.View().Content)
		if strings.Contains(refolded, "Checking defaultTimeout fallback") || strings.Contains(refolded, "→ edit client.go") {
			t.Fatalf("expected ctrl+x o to fold details back:\n%s", refolded)
		}
	})

	t.Run("multi_tool_turn_collapses_intermediate_thoughts_into_burst", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

		// Simulate a 6-step tool turn where each step has thinking + toolCall + toolResult.
		entries := []sdk.Entry{
			{
				ID: "100", ThreadID: "1", Kind: "pi.user",
				Messages: []sdk.Message{{Role: "user", TimestampMS: 1700000000000, Blocks: []sdk.Block{{Type: "text", Text: "Refactor burst folding"}}}},
			},
		}
		idNum := 101
		for step := range 6 {
			callID := "call-" + string(rune('a'+step))
			entries = append(entries,
				sdk.Entry{
					ID: sdk.ID(string(rune('0'+idNum/100)) + string(rune('0'+(idNum/10)%10)) + string(rune('0'+idNum%10))), ThreadID: "1", Kind: "model",
					Messages: []sdk.Message{{
						Role: "assistant", TimestampMS: 1700000001000 + uint64(step*1000),
						Blocks: []sdk.Block{
							{Type: "thinking", Text: "Internal reasoning step"},
							{Type: "toolCall", ID: callID, Name: "read", Arguments: []byte(`{"path":"file.go"}`)},
						},
					}},
				},
			)
			idNum++
			entries = append(entries,
				sdk.Entry{
					ID: sdk.ID(string(rune('0'+idNum/100)) + string(rune('0'+(idNum/10)%10)) + string(rune('0'+idNum%10))), ThreadID: "1", Kind: "model",
					Messages: []sdk.Message{{
						Role: "toolResult", TimestampMS: 1700000001500 + uint64(step*1000),
						CallID: callID, Name: "read",
					}},
				},
			)
			idNum++
		}
		m.store.SetActiveThread("1")
		st := fb.states["1"]
		st.Window.Entries = entries
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 5, State: st}, m.now)

		// Folded: zero stacked "▸ Thought" rows; one clean "▸ read 6" burst row!
		folded := ansi.Strip(m.View().Content)
		if got := strings.Count(folded, "▸ Thought"); got != 0 {
			t.Fatalf("expected 0 stacked '▸ Thought' rows during tool burst when folded, got %d:\n%s", got, folded)
		}
		if !strings.Contains(folded, "▸ read 6") {
			t.Fatalf("expected single '▸ read 6' burst row:\n%s", folded)
		}

		// ctrl+o expands all thoughts and all 6 read calls.
		m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
		expanded := ansi.Strip(m.View().Content)
		if !strings.Contains(expanded, "Internal reasoning step") || !strings.Contains(expanded, "→ read file.go") {
			t.Fatalf("expected ctrl+o to expand burst thoughts and tool calls:\n%s", expanded)
		}
	})

	t.Run("all_plans_grouped_by_workspace_and_threads_sorted_globally_and_images_render", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{Fills: FillOn, ImageMode: "blocks"})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

		// 1. ALL PLANS groups by workspace as a collapsible tree (hush < canvas < tempo).
		m.Update(tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
		plansPlain := ansi.Strip(m.View().Content)
		hushIdx := strings.Index(plansPlain, "│› ▾ hush")
		canvasIdx := strings.Index(plansPlain, "│  ▸ canvas")
		tempoIdx := strings.Index(plansPlain, "│  ▸ tempo")
		if hushIdx < 0 || canvasIdx < 0 || tempoIdx < 0 || !(hushIdx < canvasIdx && canvasIdx < tempoIdx) {
			t.Fatalf("expected ALL PLANS workspace tree (▾ hush < ▸ canvas < ▸ tempo):\n%s", plansPlain)
		}
		_, escCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		drainCmds(t, m, escCmd, 2)

		// 2. Thread switcher orders globally by recency across all workspaces and Tab toggles scope.
		m.Update(tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl})
		threadsPlain := ansi.Strip(m.View().Content)
		if !strings.Contains(threadsPlain, "all 5 workspaces") || !strings.Contains(threadsPlain, "francix") || !strings.Contains(threadsPlain, "tempo") {
			t.Fatalf("expected all workspaces visible in thread switcher:\n%s", threadsPlain)
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
		scopedPlain := ansi.Strip(m.View().Content)
		var mainLines []string
		for _, line := range strings.Split(scopedPlain, "\n") {
			if _, right, ok := strings.Cut(line, "│"); ok {
				mainLines = append(mainLines, right)
			}
		}
		mainScoped := strings.Join(mainLines, "\n")
		if strings.Contains(mainScoped, "ask user") || !strings.Contains(mainScoped, "Threads · hush") {
			t.Fatalf("expected Tab scope toggle to filter to focused workspace only:\n%s", mainScoped)
		}
		_, escThreads := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		drainCmds(t, m, escThreads, 2)

		// 3. Committed omitted/image block renders inline half-block preview after GetImage loads.
		var pngBuf bytes.Buffer
		img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
		for y := range 4 {
			for x := range 4 {
				img.SetNRGBA(x, y, color.NRGBA{R: 0x40, G: 0x90, B: 0xe0, A: 255})
			}
		}
		if err := png.Encode(&pngBuf, img); err != nil {
			t.Fatal(err)
		}
		ref := sdk.ImageRef{ThreadID: "3", EntryID: "30", MessageIndex: 0, BlockIndex: 1}
		st := fb.states["3"]
		st.Window.Entries = append([]sdk.Entry(nil), fb.entries["3"]...)
		st.Window.Entries[0].Messages[0].Blocks = append(
			st.Window.Entries[0].Messages[0].Blocks,
			sdk.Block{Type: "omitted", Kind: "image"},
		)
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 9, State: st}, m.now)
		m.store.ApplyImage(ref, sdk.Image{MIMEType: "image/png", Data: pngBuf.Bytes()}, nil)

		withImg := ansi.Strip(m.View().Content)
		if !strings.Contains(withImg, "▣ image · 4×4 png") || !strings.Contains(withImg, "▀") {
			t.Fatalf("expected inline image metadata and 2x half-block preview in transcript:\n%s", withImg)
		}

		// 3b. Kitty Graphics mode uploads virtual placement and renders Unicode placeholders.
		mk, fbk := newGoldenFixtureModel(t, Options{Fills: FillOn, ImageMode: "kitty"})
		defer mk.Close()
		mk.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
		stk := fbk.states["3"]
		stk.Window.Entries = append([]sdk.Entry(nil), fbk.entries["3"]...)
		stk.Window.Entries[0].Messages[0].Blocks = append(
			stk.Window.Entries[0].Messages[0].Blocks,
			sdk.Block{Type: "omitted", Kind: "image"},
		)
		mk.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 9, State: stk}, mk.now)
		_, kittyCmd := mk.Update(imageLoadedMsg{ref: ref, img: sdk.Image{MIMEType: "image/png", Data: pngBuf.Bytes()}})
		if kittyCmd == nil {
			t.Fatal("expected tea.Raw KittyUpload command on imageLoadedMsg in kitty mode")
		}
		if !mk.store.Images[ref].KittyUploaded || mk.store.Images[ref].KittyID <= 0 {
			t.Fatalf("expected KittyUploaded=true, got %+v", mk.store.Images[ref])
		}
		kittyView := mk.View().Content
		if !strings.ContainsRune(kittyView, '\U0010EEEE') {
			t.Fatalf("expected Kitty Unicode placeholder rune in rendered view")
		}

		// 4. Pasting a local PNG path into composer attaches it as sdk.Image on submit.
		tmpPNG := filepath.Join(t.TempDir(), "clip.png")
		if err := os.WriteFile(tmpPNG, pngBuf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		_, pasteCmd := m.Update(tea.PasteMsg{Content: tmpPNG})
		drainCmds(t, m, pasteCmd, 4)
		if !strings.Contains(ansi.Strip(m.View().Content), "▣ clip.png") {
			t.Fatalf("expected staged image badge on status rule:\n%s", ansi.Strip(m.View().Content))
		}
		_, sendCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		drainCmds(t, m, sendCmd, 3)
		if len(fb.submitted) == 0 || len(fb.submitted[len(fb.submitted)-1].Images) != 1 {
			t.Fatalf("expected pasted image sent in sdk.Input.Images, got %#v", fb.submitted)
		}

		// 5. Hardware blinking block cursor is positioned on the composer (shifted up
		//    above the admitted steer row) and hidden when rail focused.
		vWide := m.View()
		if vWide.Cursor == nil || !vWide.Cursor.Blink || vWide.Cursor.Shape != tea.CursorBlock {
			t.Fatalf("expected blinking block cursor in composer, got %#v", vWide.Cursor)
		}
		wantCursorY := 34 - m.threadView.composerOuterHeight() - m.threadView.queueRowCount(m.store, m.lastBodyH) + 1
		if vWide.Cursor.Position.X < 6 || vWide.Cursor.Position.Y != wantCursorY {
			t.Fatalf("unexpected wide composer cursor position: %+v (want Y=%d)", vWide.Cursor.Position, wantCursorY)
		}
		if !strings.Contains(ansi.Strip(vWide.Content), "↳ steer admitted") {
			t.Fatalf("expected admitted steer preview under composer:\n%s", ansi.Strip(vWide.Content))
		}
		m.setFocus(FocusRail)
		if vRail := m.View(); vRail.Cursor != nil {
			t.Fatalf("expected nil cursor when rail focused, got %#v", vRail.Cursor)
		}
		m.setFocus(FocusComposer)
	})

	t.Run("opus_review_fixes_H1_to_L9", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

		// H1: trailing "\" + Enter inserts a newline instead of submitting.
		m.threadView.composer.SetValue(`line1\`)
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if cmd != nil {
			t.Fatal("expected trailing backslash + Enter not to submit")
		}
		if got := m.threadView.composer.Value(); got != "line1\n" {
			t.Fatalf("expected newline inserted, got %q", got)
		}
		m.threadView.ClearComposer()

		// H2: absolute path prompt does NOT open slash popup and submits as normal prompt.
		m.threadView.composer.SetValue("/Users/x/file.go check this")
		if _, open := m.threadView.slashSuggestions(); open {
			t.Fatal("absolute path must not open slash popup")
		}
		_, pathCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		drainCmds(t, m, pathCmd, 3)
		if len(fb.submitted) != 1 || fb.submitted[0].Text != "/Users/x/file.go check this" {
			t.Fatalf("expected path-prefixed prompt submitted normally, got %#v", fb.submitted)
		}

		// M5: Up recalls prompt history, Down returns to scratch draft.
		m.threadView.composer.SetValue("scratch")
		m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
		if got := m.threadView.composer.Value(); got != "/Users/x/file.go check this" {
			t.Fatalf("expected Up to recall previous prompt, got %q", got)
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		if got := m.threadView.composer.Value(); got != "scratch" {
			t.Fatalf("expected Down to restore scratch draft, got %q", got)
		}
		// H3: Esc without popup must NOT clear the draft.
		m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		if got := m.threadView.composer.Value(); got != "scratch" {
			t.Fatalf("expected Esc not to delete draft, got %q", got)
		}
		m.threadView.ClearComposer()

		// M2: Ctrl+O details toggle is preserved when opening /config.
		m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
		if !m.threadView.ShowReasoning() {
			t.Fatal("expected Ctrl+O to enable details")
		}
		_, cfgCmd := m.Update(SlashCommandMsg{Command: "/config", Raw: "/config"})
		drainCmds(t, m, cfgCmd, 3)
		if !m.threadView.ShowReasoning() {
			t.Fatal("expected /config load not to reset explicit Ctrl+O details toggle")
		}
		m.overlay.Close()

		// M3: Shift+Tab opens thinking picker positioned on current level ("max"), not "off".
		m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
		if got := allThinkingLevels[m.overlay.cursor]; got != "max" {
			t.Fatalf("expected thinking picker cursor on 'max', got %q", got)
		}
		m.overlay.Close()

		// M6: Agent log renders Markdown instead of raw syntax.
		fb.subagents["3"] = []sdk.Subagent{{
			ID: "702", Title: "reviewer", CWD: "/work/hush", Status: "ok",
			Text: "→ read model.go\n### Changed files\n**Layout A** looks good",
		}}
		m.store.ApplySubagents("3", sdk.SubagentUpdate{Workers: fb.subagents["3"]}, m.now)
		m.mainMode = MainAgentLog
		m.agentLog.Open("702", "")
		agentPlain := ansi.Strip(m.View().Content)
		if strings.Contains(agentPlain, "###") || strings.Contains(agentPlain, "**") {
			t.Fatalf("expected Markdown rendered in agent log without raw markers:\n%s", agentPlain)
		}
		if !strings.Contains(agentPlain, "Changed files") || !strings.Contains(agentPlain, "Layout A") {
			t.Fatalf("expected rendered prose in agent log:\n%s", agentPlain)
		}
		m.closeSubViews()

		// L1: singular "1 tool" grammar.
		b := collapsedBurst{other: 1, count: 1}
		if got := ansi.Strip(b.renderLines(&m.palette, 60, false)[0]); !strings.Contains(got, "1 tool") || strings.Contains(got, "1 tools") {
			t.Fatalf("expected singular '1 tool', got %q", got)
		}

		// L2: Ctrl+X p clears leader notice.
		m.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
		m.Update(tea.KeyPressMsg{Text: "p", Code: 'p'})
		if m.store.Notice != "" {
			t.Fatalf("expected leader notice cleared after Ctrl+X p, got %q", m.store.Notice)
		}
		m.overlay.Close()

		// L5: narrow full help shows all keys including ctrl+c without clipping behind "…".
		narrowHelp := ansi.Strip(strings.Join(m.threadView.RenderFullHelp(&m.palette, FocusComposer, 80), "\n"))
		if !strings.Contains(narrowHelp, "ctrl+c") || !strings.Contains(narrowHelp, "pgup") {
			t.Fatalf("expected narrow full help to include all bindings without clipping:\n%s", narrowHelp)
		}

		// L6: /agents toggles AgentsSectionExpanded.
		m.store.AgentsSectionExpanded = false
		m.Update(SlashCommandMsg{Command: "/agents", Raw: "/agents"})
		if !m.store.AgentsSectionExpanded {
			t.Fatal("expected first /agents to open AGENTS section")
		}
		m.Update(SlashCommandMsg{Command: "/agents", Raw: "/agents"})
		if m.store.AgentsSectionExpanded {
			t.Fatal("expected second /agents to close AGENTS section")
		}

		// L7: /th matches only /threads, /thinking, /theme (not /config or /details).
		thMatches := matchSlashActions("/th")
		if len(thMatches) != 3 {
			t.Fatalf("expected exactly 3 prefix matches for /th, got %#v", thMatches)
		}
	})

	t.Run("pinned_rail_sections_always_visible_with_30_workspaces", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{})
		defer m.Close()

		// Populate 30 workspaces so WORKSPACES easily exceeds a 24-row terminal.
		var rows []sdk.ThreadDirectoryRow
		var wss []*sdk.ThreadWorkspace
		for i := range 30 {
			id := sdk.ID(string(rune('1'+i/10)) + string(rune('0'+i%10)) + "0")
			name := "workspace-" + string(id)
			rows = append(rows, sdk.ThreadDirectoryRow{
				ID: id, Title: "Thread " + string(id), Status: "done",
				LastMessageMS: uint64(50000 - i*100),
				Checkout:      &sdk.ThreadCheckout{Kind: "shared", CWD: "/work/" + name},
			})
			wss = append(wss, &sdk.ThreadWorkspace{ID: "git:/work/" + name + "/.git", Name: name})
		}
		m.Update(dirLoadedMsg{seq: m.dirSeq, threads: rows, workspaces: wss})
		m.store.ApplyPlans(sdk.PlanListUpdate{Plans: fb.plans})
		m.store.ApplySubagents(m.store.ActiveThreadID, sdk.SubagentUpdate{Workers: fb.subagents["3"]}, m.now)
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 24})
		m.rail.Sync(m.store)

		// 1. Even with 30+ workspaces and PLANS/AGENTS collapsed, default fold shows "more · 26"
		//    and all 3 headers are visible.
		v := m.View()
		assertFrameGeometry(t, v.Content, 140, 24)
		plain := ansi.Strip(v.Content)
		for _, want := range []string{"WORKSPACES", "PLANS", "AGENTS", "more · 26"} {
			if !strings.Contains(plain, want) {
				t.Fatalf("expected %q visible with 30 workspaces:\n%s", want, plain)
			}
		}

		// Expand all 30 workspaces so WORKSPACES overflows a 24-row terminal.
		m.Update(ToggleShowAllWorkspacesMsg{})
		v = m.View()
		assertFrameGeometry(t, v.Content, 140, 24)
		plain = ansi.Strip(v.Content)
		for _, want := range []string{"WORKSPACES", "PLANS", "AGENTS"} {
			if !strings.Contains(plain, want) {
				t.Fatalf("expected pinned %q header visible with 30 expanded workspaces:\n%s", want, plain)
			}
		}

		// 2. Mouse wheel over WORKSPACES scrolls only WORKSPACES while PLANS & AGENTS stay pinned.
		wsScrollBefore := m.rail.sections[railSecWorkspaces].scroll
		wsY := m.lastTopH + m.rail.sections[railSecWorkspaces].startY + 1
		m.Update(tea.MouseWheelMsg{X: 5, Y: wsY, Button: tea.MouseWheelDown})
		if m.rail.sections[railSecWorkspaces].scroll <= wsScrollBefore {
			t.Fatalf("expected WORKSPACES section to scroll down independently, got %d -> %d", wsScrollBefore, m.rail.sections[railSecWorkspaces].scroll)
		}

		// 3. Clicking the pinned PLANS header at its actual rendered screen Y toggles PLANS open.
		plansY := m.lastTopH + m.rail.sections[railSecPlans].startY
		_, clickCmd := m.Update(tea.MouseClickMsg{X: 5, Y: plansY, Button: tea.MouseLeft})
		drainCmds(t, m, clickCmd, 2)
		if !m.store.PlansSectionExpanded {
			t.Fatalf("expected clicking pinned PLANS header at Y=%d to expand PLANS", plansY)
		}

		// 4. With all 3 sections open on a 24-row screen, all 3 headers remain visible.
		m.store.AgentsSectionExpanded = true
		m.rail.Sync(m.store)
		vAll := m.View()
		assertFrameGeometry(t, vAll.Content, 140, 24)
		plainAll := ansi.Strip(vAll.Content)
		for _, want := range []string{"WORKSPACES", "PLANS", "AGENTS"} {
			if !strings.Contains(plainAll, want) {
				t.Fatalf("expected %q header still visible with all 3 sections open:\n%s", want, plainAll)
			}
		}
	})

	t.Run("clicking_diff_badge_and_diff_file_rows_opens_diff_and_patch", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
		_, cmd := m.Update(diffBadgeClick(t, m.View().Content))
		drainCmds(t, m, cmd, 3)
		if m.Overlay() != OverlayDiff {
			t.Fatalf("expected clicking diff badge to open OverlayDiff, got %v", m.Overlay())
		}
		diffPlain := ansi.Strip(m.View().Content) // populate overlay list geometry

		// 2. Clicking the actual rendered first diff file row opens its patch.
		fileRowY := -1
		for y, line := range strings.Split(diffPlain, "\n") {
			if strings.Contains(line, "policy.go") {
				fileRowY = y
				break
			}
		}
		if fileRowY < 0 {
			t.Fatalf("expected policy.go row in OverlayDiff:\n%s", diffPlain)
		}
		_, patchCmd := m.Update(tea.MouseClickMsg{X: RailWidth + 10, Y: fileRowY, Button: tea.MouseLeft})
		drainCmds(t, m, patchCmd, 3)
		if m.overlay.diffPatch == nil {
			t.Fatal("expected clicking file row in OverlayDiff to load its patch")
		}

		// 3. Close diff overlay, then click "±2" on expanded hush row in the rail.
		m.overlay.Close()
		_ = m.View()
		hushY := m.lastTopH + m.rail.wsScrollStartY
		_, railDiffCmd := m.Update(tea.MouseClickMsg{X: RailWidth - 4, Y: hushY, Button: tea.MouseLeft})
		drainCmds(t, m, railDiffCmd, 4)
		if m.Overlay() != OverlayDiff {
			t.Fatalf("expected clicking ±N on rail workspace row to open OverlayDiff, got %v", m.Overlay())
		}
	})

	t.Run("clicking_links_code_copy_and_bursts_in_transcript", func(t *testing.T) {
		wsDir := t.TempDir()
		wtDir := t.TempDir()
		for _, dir := range []string{wsDir, wtDir} {
			target := filepath.Join(dir, "tui", "v2", "model.go")
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte("package v2\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}

		var openedURL, openedFile, copiedCode string
		var openedLine int
		m, fb := newGoldenFixtureModel(t, Options{
			CWD:      wsDir,
			CopyText: func(s string) error { copiedCode = s; return nil },
			OpenURL:  func(_ context.Context, u string) error { openedURL = u; return nil },
			OpenFile: func(_ context.Context, p string, l int) error { openedFile, openedLine = p, l; return nil },
		})
		defer m.Close()

		// Populate an entry with a web URL, workspace file link, non-file identifiers, and fenced Go code block.
		st := fb.states["3"]
		st.Agent.CWD = wsDir
		st.Window.Entries = []sdk.Entry{
			{
				ID: "40", ThreadID: "3", Kind: "model",
				Messages: []sdk.Message{{
					Role: "assistant", TimestampMS: 1700000020000,
					Blocks: []sdk.Block{{
						Type: "text",
						Text: "See https://example.com/docs, `tui/v2/model.go:12`, `tui/v2`, `sdk.Client`, and `ext.paneControl.bind`.\n\n```go\nfunc Hello() {}\n```",
					}},
				}},
			},
		}
		m.store.SetActiveThread("3")
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 10, State: st}, m.now)
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
		_ = m.View()

		findCoords := func(substr string) (int, int) {
			for y, line := range m.threadView.renderedLines {
				plain := ansi.Strip(line)
				if idx := strings.Index(plain, substr); idx >= 0 {
					col := ansi.StringWidth(plain[:idx])
					return RailWidth + 1 + col + 1, m.lastTopH + y
				}
			}
			t.Fatalf("substring %q not found in rendered main pane", substr)
			return 0, 0
		}

		clickTranscript := func(x, y int) tea.Cmd {
			_, pressCmd := m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
			_, relCmd := m.Update(tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft})
			return tea.Batch(pressCmd, relCmd)
		}

		// 1. Click URL -> invokes OpenURL.
		ux, uy := findCoords("https://example.com/docs")
		uCmd := clickTranscript(ux, uy)
		drainCmds(t, m, uCmd, 4)
		if openedURL != "https://example.com/docs" {
			t.Fatalf("expected OpenURL called with https://example.com/docs, got %q", openedURL)
		}

		// 2. Click workspace file link -> invokes OpenFile with path and line 12.
		fx, fy := findCoords("tui/v2/model.go:12")
		fCmd := clickTranscript(fx, fy)
		drainCmds(t, m, fCmd, 4)
		wantFile := filepath.Join(wsDir, "tui", "v2", "model.go")
		if openedFile != wantFile || openedLine != 12 {
			t.Fatalf("expected OpenFile(%s, 12), got (%q, %d)", wantFile, openedFile, openedLine)
		}

		// 2a. Clicking non-file identifiers (`tui/v2`, `sdk.Client`, `ext.paneControl.bind`) must not open a file.
		openedFile, openedLine = "", 0
		for _, ident := range []string{"sdk.Client", "ext.paneControl.bind"} {
			ix, iy := findCoords(ident)
			iCmd := clickTranscript(ix, iy)
			drainCmds(t, m, iCmd, 2)
			if openedFile != "" {
				t.Fatalf("identifier %q unexpectedly opened file %q", ident, openedFile)
			}
		}

		// 2b. When active thread runs in a managed worktree, file links resolve to the worktree CWD, not the shared repo root.
		st.Agent.CWD = wtDir
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 11, State: st}, m.now)
		clear(m.threadView.cache)
		m.threadView.lastRenderedSig = ""
		_ = m.View()
		fx2, fy2 := findCoords("tui/v2/model.go:12")
		f2Cmd := clickTranscript(fx2, fy2)
		drainCmds(t, m, f2Cmd, 4)
		wantWTFile := filepath.Join(wtDir, "tui", "v2", "model.go")
		if openedFile != wantWTFile || openedLine != 12 {
			t.Fatalf("expected worktree OpenFile(%s, 12), got (%q, %d)", wantWTFile, openedFile, openedLine)
		}

		// 3. Click first code block's "─ copy" (entry 31) and second code block's "─ copy" (entry 40).
		cx1, cy1 := findCoords("─ copy")
		c1Cmd := clickTranscript(cx1, cy1)
		drainCmds(t, m, c1Cmd, 4)
		if !strings.Contains(copiedCode, "func VerifyGrant") {
			t.Fatalf("expected entry 31 code block copied, got %q", copiedCode)
		}
		var cx2, cy2 int
		for y := len(m.threadView.renderedLines) - 1; y >= 0; y-- {
			plain := ansi.Strip(m.threadView.renderedLines[y])
			if idx := strings.Index(plain, "─ copy"); idx >= 0 {
				cx2, cy2 = RailWidth+1+ansi.StringWidth(plain[:idx])+1, m.lastTopH+y
				break
			}
		}
		c2Cmd := clickTranscript(cx2, cy2)
		drainCmds(t, m, c2Cmd, 4)
		if strings.TrimSpace(copiedCode) != "func Hello() {}" {
			t.Fatalf("expected entry 40 code block copied, got %q", copiedCode)
		}
	})

	t.Run("subagent_scroll_up_no_horizontal_scroll_and_security_fixes", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 24})

		// 1. Subagent log scrolls UP with mouse wheel and pgup.
		var bigLog strings.Builder
		for i := range 60 {
			bigLog.WriteString("- Line " + string(rune('A'+i%26)) + " of worker public log\n")
		}
		fb.subagents["3"] = []sdk.Subagent{{
			ID: "777", Title: "reviewer", CWD: "/work/hush", Status: "ok", Text: bigLog.String(),
		}}
		m.store.ApplySubagents("3", sdk.SubagentUpdate{Workers: fb.subagents["3"]}, m.now)
		m.mainMode = MainAgentLog
		m.agentLog.Open("777", "")
		_ = m.View()
		bottomOffset := m.agentLog.vp.YOffset()
		if bottomOffset == 0 {
			t.Fatal("expected long subagent log scrolled to bottom initially")
		}
		m.Update(tea.MouseWheelMsg{X: RailWidth + 10, Y: 10, Button: tea.MouseWheelUp})
		if m.agentLog.vp.YOffset() >= bottomOffset {
			t.Fatalf("expected mouse wheel up to scroll subagent log up: %d -> %d", bottomOffset, m.agentLog.vp.YOffset())
		}
		afterWheel := m.agentLog.vp.YOffset()
		m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
		if m.agentLog.vp.YOffset() >= afterWheel {
			t.Fatalf("expected pgup to scroll subagent log further up: %d -> %d", afterWheel, m.agentLog.vp.YOffset())
		}
		m.closeSubViews()

		// 2. Horizontal wheel is ignored when thinking is exposed via ctrl+o (no horizontal scroll).
		m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
		beforeHoriz := m.View().Content
		m.Update(tea.MouseWheelMsg{X: RailWidth + 10, Y: 10, Button: tea.MouseWheelRight})
		if afterHoriz := m.View().Content; afterHoriz != beforeHoriz {
			t.Fatal("expected horizontal mouse wheel to have no effect on transcript viewport")
		}

		// 3. M-5: clicking while ? help is open closes help without firing underlying diff badge.
		m.showHelp = true
		_ = m.View()
		m.Update(diffBadgeClick(t, beforeHoriz))
		if m.showHelp {
			t.Fatal("expected click to close help overlay")
		}
		if m.Overlay() != OverlayNone {
			t.Fatalf("expected click while help open NOT to trigger underlying overlay, got %v", m.Overlay())
		}

		// 4. H-1: validateRegularWorkspaceFile blocks symlink escaping workspace.
		wsDir := t.TempDir()
		outside := filepath.Join(t.TempDir(), "secret.txt")
		_ = os.WriteFile(outside, []byte("nope"), 0o600)
		link := filepath.Join(wsDir, "escape.txt")
		_ = os.Symlink(outside, link)
		if _, _, err := validateRegularWorkspaceFile(link, wsDir); err == nil {
			t.Fatal("expected symlink escaping workspace to be rejected")
		}

		// 5. M-3: unknown editors default to terminal=true, and quoted paths parse cleanly.
		args := parseCommandArgs(`"/Applications/My Editor/bin/ed" --wait`)
		if len(args) != 2 || args[0] != "/Applications/My Editor/bin/ed" || args[1] != "--wait" {
			t.Fatalf("unexpected parsed editor args: %#v", args)
		}
		if _, terminal := editorExecCmd(context.Background(), []string{"lvim"}, "/tmp/a.go", 5); !terminal {
			t.Fatal("expected unknown editor lvim to default to terminal=true")
		}
		if _, terminal := editorExecCmd(context.Background(), []string{"code"}, "/tmp/a.go", 5); terminal {
			t.Fatal("expected GUI editor code to use terminal=false")
		}
	})
}

func TestPolishItems3To6(t *testing.T) {
	t.Run("blank_row_above_status_when_transcript_overflows_and_composer_focus_styling", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "terminal"})
		defer m.Close()
		m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
		m.Update(tea.BackgroundColorMsg{Color: theme.RGB(0x0e1116)})
		m.Update(tea.ForegroundColorMsg{Color: theme.RGB(0xe7edf2)})
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 24})

		var lines []string
		for i := range 40 {
			lines = append(lines, "Transcript line "+string(rune('A'+i%26)))
		}
		st := fb.states["3"]
		st.Window.Entries = []sdk.Entry{{
			ID: "90", ThreadID: "3", Kind: "model",
			Messages: []sdk.Message{{
				Role:   "assistant",
				Blocks: []sdk.Block{{Type: "text", Text: strings.Join(lines, "\n\n")}},
			}},
		}}
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 20, State: st}, m.now)

		// Focused composer: accent prompt + visible cursor + blank gap row directly above status.
		m.setFocus(FocusComposer)
		vFocused := m.View()
		assertFrameGeometry(t, vFocused.Content, 140, 24)
		rawFocused := strings.Split(vFocused.Content, "\n")
		plainFocused := strings.Split(ansi.Strip(vFocused.Content), "\n")
		originX := m.mainPaneOriginX()
		mainW := m.mainWidth()

		statusY := 24 - m.threadView.composerOuterHeight() - 1
		gapSeg := ansi.Cut(plainFocused[statusY-1], originX, originX+mainW)
		if strings.TrimSpace(gapSeg) != "" {
			t.Fatalf("expected blank row directly above status (row %d), got %q", statusY-1, gapSeg)
		}
		if vFocused.Cursor == nil {
			t.Fatal("expected visible hardware cursor when composer is focused")
		}
		wantCursorX := originX + mainContentInset + ansi.StringWidth("steer › ")
		if vFocused.Cursor.Position.X != wantCursorX {
			t.Fatalf("focused cursor X = %d, want %d", vFocused.Cursor.Position.X, wantCursorX)
		}
		compRow := rawFocused[24-2]
		wantAccentPrompt := m.palette.Ink(theme.RoleAccent, "steer › ")
		if !strings.Contains(compRow, wantAccentPrompt) {
			t.Fatalf("focused composer prompt must use RoleAccent ink, got %q", compRow)
		}

		// Unfocused composer: dimmed prompt + no hardware cursor.
		m.setFocus(FocusRail)
		vUnfocused := m.View()
		assertFrameGeometry(t, vUnfocused.Content, 140, 24)
		if vUnfocused.Cursor != nil {
			t.Fatalf("expected nil cursor when composer is unfocused, got %+v", vUnfocused.Cursor)
		}
		unfocusedCompRow := strings.Split(vUnfocused.Content, "\n")[24-2]
		wantDimPrompt := m.palette.Ink(theme.RoleQuiet, "steer › ")
		if !strings.Contains(unfocusedCompRow, wantDimPrompt) {
			t.Fatalf("unfocused composer prompt must dim with RoleQuiet ink, got %q", unfocusedCompRow)
		}
	})

	t.Run("collapsed_thinking_summary_strips_markdown_emphasis", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "terminal"})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 24})

		st := fb.states["3"]
		st.Streaming = &sdk.Streaming{
			Attempt: 1,
			Blocks: []sdk.Block{{
				Type: "thinking",
				Text: "**Inspecting the layout**\n\nChecking *alignment* and **partial bold",
			}},
		}
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 21, State: st}, m.now)
		plain := ansi.Strip(m.View().Content)
		if !strings.Contains(plain, "▸ Thinking: Inspecting the layout Checking alignment and partial bold") {
			t.Fatalf("expected cleaned collapsed Thinking summary without markdown markers:\n%s", plain)
		}
		if strings.Contains(plain, "**") {
			t.Fatalf("collapsed Thinking summary leaked literal **:\n%s", plain)
		}
	})

	t.Run("empty_agents_shows_dim_none_and_activity_count_tracks_running_threads", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "terminal"})
		defer m.Close()
		m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
		m.Update(tea.BackgroundColorMsg{Color: theme.RGB(0x0e1116)})
		m.Update(tea.ForegroundColorMsg{Color: theme.RGB(0xe7edf2)})
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

		// Clear all subagents so AGENTS is empty -> shows dim "none".
		m.store.ApplySubagents("3", sdk.SubagentUpdate{Workers: nil}, m.now)
		m.rail.Sync(m.store)
		raw := m.View().Content
		wantDimNone := m.palette.Ink(theme.RoleQuiet, "none")
		foundAgents := false
		for _, line := range strings.Split(raw, "\n") {
			if strings.Contains(ansi.Strip(line), "▸ AGENTS") {
				foundAgents = true
				if !strings.Contains(line, wantDimNone) {
					t.Fatalf("expected dim RoleQuiet 'none' on empty AGENTS row, got %q", line)
				}
			}
		}
		if !foundAgents {
			t.Fatal("AGENTS row not found")
		}

		// Open second running thread "6" -> brand activity count updates from 1 to 2.
		row0One := strings.Split(ansi.Strip(raw), "\n")[0]
		if !strings.Contains(ansi.Cut(row0One, 0, RailWidth), " 1 ") {
			t.Fatalf("expected running thread count 1 next to HUSH, got %q", ansi.Cut(row0One, 0, RailWidth))
		}
		m.store.AddOpenThread("6")
		m.rail.Sync(m.store)
		row0Two := strings.Split(ansi.Strip(m.View().Content), "\n")[0]
		if !strings.Contains(ansi.Cut(row0Two, 0, RailWidth), " 2 ") {
			t.Fatalf("expected running thread count 2 next to HUSH, got %q", ansi.Cut(row0Two, 0, RailWidth))
		}
	})
}
