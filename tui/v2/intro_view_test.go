package v2

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

func TestStartupStaysOnIntroScreenInsteadOfAutoSelectingLatestThread(t *testing.T) {
	fb := newFakeBackend()
	t0 := time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC)
	reported := uint64(64000)
	endedAt := t0.Add(-12 * time.Minute).UnixMilli()
	untilAt := t0.Add(30 * time.Minute).UnixMilli()

	m := New(context.Background(), fb, Options{
		CWD:         "/work/waypoint",
		NoSaveTheme: true,
	})
	defer m.Close()
	m.now = t0
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	m.Update(helloMsg{hello: sdk.Hello{Version: 1, Epoch: "e1"}})
	m.dirSeq = 1
	m.Update(dirLoadedMsg{seq: 1, page: 1, threads: fb.threads, workspaces: fb.workspaces})

	// Launch without --thread must NOT auto-open the latest thread in /work/waypoint.
	if m.store.ActiveThreadID.Valid() {
		t.Fatalf("expected no active thread on launch without --thread, got %q", m.store.ActiveThreadID)
	}
	if m.store.FocusedWorkspaceID != "git:/work/waypoint/.git" {
		t.Fatalf("expected launch workspace focused, got %q", m.store.FocusedWorkspaceID)
	}
	if m.store.ExpandedWorkspaceID != "git:/work/waypoint/.git" {
		t.Fatalf("expected launch workspace expanded, got %q", m.store.ExpandedWorkspaceID)
	}

	// Feed git diff (branch) and rich IntroReport stats.
	m.store.ApplyGitDiff(sdk.GitDiffUpdate{
		Revision: "r1",
		Summary:  sdk.GitDiffSummary{Branch: "feat/startup-intro"},
	})
	m.store.ApplyIntro(sdk.IntroReport{
		Revision:    2,
		StartedAtMS: t0.Add(-18 * time.Minute).UnixMilli(),
		CWD:         "/work/waypoint",
		Model:       &sdk.Model{Provider: "anthropic", ModelID: "claude-opus-4"},
		Thinking:    "high",
		Sessions:    sdk.IntroSessions{Open: 5, Running: 1, Quiet: 4},
		Attention: []sdk.IntroAttention{
			{
				ThreadID: "3",
				Title:    "code look",
				Status:   "stopped",
				Issue: &sdk.IntroRunIssue{
					TaskID:    "90",
					Reason:    "model_error",
					Detail:    "rate limited",
					EndedAtMS: &endedAt,
				},
			},
			{
				ThreadID: "2",
				Title:    "wait for review",
				Status:   "parked",
				UntilMS:  &untilAt,
			},
		},
		MoreAttention: 2,
		Skills:        []string{"tui-preview", "security-audit", "rex"},
		MoreSkills:    4,
		Context:       &sdk.IntroContext{Window: 200000, ReportedTokens: &reported},
	})

	for _, tc := range []struct {
		name   string
		w, h   int
		want   []string
		forbid []string
	}{
		{
			name: "wide",
			w:    140,
			h:    30,
			want: []string{
				"New thread · waypoint",
				"sessions",
				"5 open · 1 running · 4 quiet",
				"run status",
				"✗ code look",
				"rate limited · 12m ago",
				"⏸ wait for review",
				"sleeping until",
				"/threads to review · +2 more",
				"skills",
				"7 loaded",
				"context",
				"64k of 200k",
			},
			forbid: []string{
				"██      ██",
				"● attached",
				"◇ claude-opus-4",
				"⎇ feat/startup-intro",
			},
		},
		{
			name: "narrow",
			w:    80,
			h:    24,
			want: []string{
				"New thread · waypoint",
				"5 open · 1 running · 4 quiet",
				"7 loaded",
				"64k of 200k",
			},
		},
		{
			name: "tiny",
			w:    50,
			h:    14,
			want: []string{
				"waypoint › New thread",
				"5 open · 1 running · 4 quiet",
				"7 loaded",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m.Update(tea.WindowSizeMsg{Width: tc.w, Height: tc.h})
			v := m.View()
			assertFrameGeometry(t, v.Content, tc.w, tc.h)
			plain := ansi.Strip(v.Content)
			for _, sub := range tc.want {
				if !strings.Contains(plain, sub) {
					t.Errorf("expected %q in %s startup view:\n%s", sub, tc.name, plain)
				}
			}
			for _, sub := range tc.forbid {
				if strings.Contains(plain, sub) {
					t.Errorf("did not expect redundant %q in %s startup view:\n%s", sub, tc.name, plain)
				}
			}
		})
	}
}

func TestStartupIntroLiveUpdatesAndClicks(t *testing.T) {
	fb := newFakeBackend()
	t0 := time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC)

	m := New(context.Background(), fb, Options{
		CWD:         "/work/waypoint",
		NoSaveTheme: true,
	})
	defer m.Close()
	m.now = t0
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	m.dirSeq = 1
	m.Update(dirLoadedMsg{seq: 1, page: 1, threads: fb.threads, workspaces: fb.workspaces})

	// Transient intro error renders runtime diagnostic.
	m.store.Connected = false
	m.store.ApplyIntroErr(errors.New("socket unavailable"))
	offline := ansi.Strip(m.View().Content)
	if !strings.Contains(offline, "runtime") || !strings.Contains(offline, "socket unavailable") {
		t.Fatalf("expected runtime diagnostic in startup view:\n%s", offline)
	}

	// Applying intro report clears error and renders sessions & attention links.
	endedAt := t0.Add(-5 * time.Minute).UnixMilli()
	m.store.ApplyIntro(sdk.IntroReport{
		Revision:    1,
		StartedAtMS: t0.Add(-45 * time.Second).UnixMilli(),
		CWD:         "/work/waypoint",
		Sessions:    sdk.IntroSessions{Open: 3, Running: 0, Quiet: 3},
		Attention: []sdk.IntroAttention{
			{
				ThreadID: "3",
				Title:    "code look",
				Status:   "stopped",
				Issue:    &sdk.IntroRunIssue{TaskID: "90", Reason: "model_error", Detail: "timeout", EndedAtMS: &endedAt},
			},
		},
	})
	online := ansi.Strip(m.View().Content)
	if strings.Contains(online, "socket unavailable") || !strings.Contains(online, "timeout · 5m ago") {
		t.Fatalf("expected cleared error and attention age in startup view:\n%s", online)
	}

	// Advancing time refreshes failed-run age on the startup screen (cache invalidation check).
	m.now = t0.Add(2 * time.Minute)
	later := ansi.Strip(m.View().Content)
	if !strings.Contains(later, "timeout · 7m ago") {
		t.Fatalf("expected updated attention age 'timeout · 7m ago' after tick:\n%s", later)
	}

	// Clicking "/threads to review" opens the threads overlay.
	var reviewRow, attRow int = -1, -1
	var reviewX, attX int
	for _, ih := range m.threadView.introHits {
		if ih.action == "threads" {
			reviewRow = m.lastTopH + m.threadView.vpStartY + ih.row
			reviewX = m.mainPaneOriginX() + ih.startX + 1
		}
		if ih.threadID == "3" {
			attRow = m.lastTopH + m.threadView.vpStartY + ih.row
			attX = m.mainPaneOriginX() + ih.startX + 1
		}
	}
	if reviewRow < 0 || attRow < 0 {
		t.Fatalf("expected clickable intro hit regions, got %+v", m.threadView.introHits)
	}

	m.Update(tea.MouseClickMsg{X: reviewX, Y: reviewRow, Button: tea.MouseLeft})
	_, cmd := m.Update(tea.MouseReleaseMsg{X: reviewX, Y: reviewRow, Button: tea.MouseLeft})
	drainCmds(t, m, cmd, 3)
	if m.Overlay() != OverlayThreadSwitcher {
		t.Fatalf("expected OverlayThreadSwitcher after clicking '/threads to review', got %v", m.Overlay())
	}
	_, escCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	drainCmds(t, m, escCmd, 2)
	if m.Overlay() != OverlayNone {
		t.Fatalf("expected overlay closed on Esc, got %v", m.Overlay())
	}

	// Clicking an attention row switches straight to that thread.
	m.Update(tea.MouseClickMsg{X: attX, Y: attRow, Button: tea.MouseLeft})
	_, cmd = m.Update(tea.MouseReleaseMsg{X: attX, Y: attRow, Button: tea.MouseLeft})
	drainCmds(t, m, cmd, 3)
	if m.store.ActiveThreadID != "3" {
		t.Fatalf("expected clicking attention row to switch to thread 3, got %q", m.store.ActiveThreadID)
	}
}

func TestStartupFirstSubmitCreatesThreadWithImagesAndExplicitThreadFlagBypassesIntro(t *testing.T) {
	t.Run("first_submit_creates_thread_with_images", func(t *testing.T) {
		fb := newFakeBackend()
		m := New(context.Background(), fb, Options{
			CWD:         "/work/waypoint",
			NoSaveTheme: true,
		})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
		m.dirSeq = 1
		m.Update(dirLoadedMsg{seq: 1, page: 1, threads: fb.threads, workspaces: fb.workspaces})
		if m.store.ActiveThreadID.Valid() {
			t.Fatalf("expected startup screen with no active thread, got %q", m.store.ActiveThreadID)
		}

		img := sdk.Image{MIMEType: "image/png", Data: []byte("png")}
		_, cmd := m.Update(SubmitPromptMsg{Text: "hello from startup", Images: []sdk.Image{img}})
		drainCmds(t, m, cmd, 4)

		if !m.store.ActiveThreadID.Valid() {
			t.Fatal("expected first submit to create and activate a new thread")
		}
		if len(fb.submitted) != 1 || fb.submitted[0].Text != "hello from startup" || len(fb.submitted[0].Images) != 1 {
			t.Fatalf("expected submitted prompt with 1 image, got %#v", fb.submitted)
		}
	})

	t.Run("explicit_thread_option_opens_thread_immediately", func(t *testing.T) {
		fb := newFakeBackend()
		m := New(context.Background(), fb, Options{
			CWD:         "/work/waypoint",
			ThreadID:    "1",
			NoSaveTheme: true,
		})
		defer m.Close()
		m.Init()
		if m.store.ActiveThreadID != "1" {
			t.Fatalf("expected explicit ThreadID option to activate thread 1, got %q", m.store.ActiveThreadID)
		}
	})
}

func TestBrandWaveLoop(t *testing.T) {
	if 24*brandWavePeriod != 3*time.Second {
		t.Fatalf("frame period: %v", brandWavePeriod)
	}
	pal := &theme.Palette{NoColor: true}
	seen := make(map[string]bool)
	for frame := range uint64(24) {
		line := renderBrandActivity(12, frame, false, pal)
		wave, count, _ := strings.Cut(line, " ")
		if ansi.StringWidth(wave) != 6 || count != "12" || seen[wave] {
			t.Fatalf("frame %d: %q", frame, line)
		}
		seen[wave] = true
		cells := []rune(wave)
		want := string(cells[5]) + string(cells[:5]) + " 12"
		if got := renderBrandActivity(12, (frame+4)%24, false, pal); got != want {
			t.Fatalf("frame %d should drift right to %q, got %q", frame, want, got)
		}
	}
	const start = "▂▃▅▆▄▂ 12"
	if got := renderBrandActivity(12, 24, false, pal); got != start {
		t.Fatalf("loop start: %q", got)
	}
	if got := renderBrandActivity(12, 7, true, pal); got != start {
		t.Fatalf("reduced motion: %q", got)
	}
}

func TestBrandWaveColors(t *testing.T) {
	pal := &theme.Palette{TrueColor: true}
	for _, bg := range []uint32{0x101010, 0xFFFFFF} {
		pal.Background = theme.RGB(bg)
		for _, name := range []string{"panther", "gruvbox"} {
			preset, _ := theme.Preset(name)
			pal.Refresh(preset, theme.FillOn)
			wave := pal.V2().BrandWave
			if wave[4] != pal.Ink(theme.RoleAccent, "▆") {
				t.Fatalf("%s on #%06x: crest does not match the accent", name, bg)
			}
			for level, glyph := range []rune("▂▃▄▅") {
				c := theme.Blend(pal.Chrome, pal.Swatch(theme.RoleAccent), 0.5+float64(level)/8)
				want := ansi.NewStyle().ForegroundColor(c).String() + string(glyph) + theme.ResetForeground
				if wave[level] != want {
					t.Fatalf("%s on #%06x level %d: %q, want %q", name, bg, level, wave[level], want)
				}
			}
		}
	}
}

func TestBrandWaveAnimationLifecycle(t *testing.T) {
	t.Setenv("HUSH_NO_ANIM", "0")
	t.Setenv("TERM", "xterm-256color")
	fb := newFakeBackend()
	m := New(context.Background(), fb, Options{
		CWD:         "/work/waypoint",
		NoSaveTheme: true,
	})
	defer m.Close()

	m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	m.Update(helloMsg{hello: sdk.Hello{Version: 1, Epoch: "e1"}})
	m.dirSeq = 1
	m.Update(dirLoadedMsg{seq: 1, page: 1, threads: fb.threads, workspaces: fb.workspaces})

	// Idle startup screen: no running agent -> no wave and no wave timer.
	if m.store.HasRunningAgent() || m.needsWaveTick() || m.waveRunning {
		t.Fatalf("expected idle wave state, got hasRunning=%v needs=%v running=%v", m.store.HasRunningAgent(), m.needsWaveTick(), m.waveRunning)
	}
	idleTop := strings.Split(ansi.Strip(m.View().Content), "\n")[0]
	if strings.ContainsAny(idleTop, "▁▂▃▄▅▆▇█") {
		t.Fatalf("expected no wave glyphs on idle brand row, got %q", idleTop)
	}

	// Start a run on active thread -> wave appears and waveTickMsg animates row 0.
	m.store.SetActiveThread("1")
	m.store.ApplySnapshot(sdk.Snapshot{
		Epoch: "e1",
		Rev:   1,
		State: sdk.State{
			Thread: sdk.Thread{ID: "1"},
			Run:    &sdk.Run{TaskID: "r1"},
		},
	}, m.now)
	m.rail.Sync(m.store)
	if !m.store.HasRunningAgent() || !m.needsWaveTick() {
		t.Fatal("expected running agent to enable brand wave tick")
	}
	if cmd := m.ensureWaveTick(); cmd == nil || !m.waveRunning {
		t.Fatal("expected ensureWaveTick to schedule initial wave tick")
	}

	frame0 := strings.Split(ansi.Strip(m.View().Content), "\n")[0]
	if !strings.Contains(frame0, "▂▃▅▆▄▂ 1 ") {
		t.Fatalf("expected wave glyphs + running count 1 on running brand row, got %q", frame0)
	}

	// Neither a brand tick nor startup-only diagnostics change the active thread body.
	bodyRev := m.threadView.FrameRev()
	m.store.ApplyIntroErr(errors.New("intro unavailable"))
	var nextCmd tea.Cmd
	for range 3 {
		_, nextCmd = m.Update(waveTickMsg{gen: m.waveGen})
	}
	if nextCmd == nil {
		t.Fatal("expected waveTickMsg to reschedule while agent is running")
	}
	frame3 := strings.Split(ansi.Strip(m.View().Content), "\n")[0]
	if frame3 == frame0 {
		t.Fatalf("expected wave glyphs to animate across ticks, stayed %q", frame0)
	}
	if m.threadView.FrameRev() != bodyRev {
		t.Fatal("header animation or intro diagnostic invalidated the active thread body")
	}

	// Narrow mode with drawer closed pauses the wave timer.
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	if m.waveRunning || m.needsWaveTick() {
		t.Fatal("expected wave timer paused when rail is hidden in narrow mode")
	}

	// Opening the narrow rail drawer resumes the wave timer.
	m.setFocus(FocusRail)
	if !m.waveRunning || !m.needsWaveTick() {
		t.Fatal("expected wave timer active when narrow rail drawer is visible")
	}

	if top := strings.Split(ansi.Strip(m.View().Content), "\n")[0]; !strings.ContainsAny(top, "▁▂▃▄▅▆▇█") {
		t.Fatalf("no wave visible above drawer: %q", top)
	}

	// Ending the run removes the wave and stops the timer.
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	m.store.ApplySnapshot(sdk.Snapshot{
		Epoch: "e1",
		Rev:   2,
		State: sdk.State{Thread: sdk.Thread{ID: "1"}},
	}, m.now)
	m.store.Threads["1"].Status = "done"
	m.store.invalidateOpen()
	if cmd := m.ensureWaveTick(); cmd != nil || m.waveRunning {
		t.Fatal("expected wave timer stopped once agent finishes")
	}
	doneTop := strings.Split(ansi.Strip(m.View().Content), "\n")[0]
	if strings.ContainsAny(doneTop, "▁▂▃▄▅▆▇█") {
		t.Fatalf("expected wave glyphs removed after run completes, got %q", doneTop)
	}

	// ReducedMotion renders a static wave without starting a timer.
	rm := New(context.Background(), fb, Options{
		CWD:           "/work/waypoint",
		ReducedMotion: true,
		NoSaveTheme:   true,
	})
	defer rm.Close()
	rm.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	rm.store.SetActiveThread("1")
	rm.store.ApplySnapshot(sdk.Snapshot{
		Epoch: "e1",
		Rev:   1,
		State: sdk.State{Thread: sdk.Thread{ID: "1"}, Run: &sdk.Run{TaskID: "r1"}},
	}, rm.now)
	if rm.needsWaveTick() || rm.ensureWaveTick() != nil || rm.hasRunningSpinner() || !rm.rail.disableSpinner || !rm.threadView.disableSpinner {
		t.Fatal("expected ReducedMotion to suppress wave timer")
	}
	rmTop := strings.Split(ansi.Strip(rm.View().Content), "\n")[0]
	if !strings.ContainsAny(rmTop, "▁▂▃▄▅▆▇█") {
		t.Fatalf("expected static wave glyph indicator under ReducedMotion, got %q", rmTop)
	}
}

func TestIntroRendersUpdateNoticeWhenPresent(t *testing.T) {
	fb := newFakeBackend()
	m := New(context.Background(), fb, Options{
		CWD:          "/work/waypoint",
		NoSaveTheme:  true,
		UpdateNotice: "v0.2.0 available · run 'hush upgrade'",
	})
	defer m.Close()

	m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	m.Update(helloMsg{hello: sdk.Hello{Version: 1, Epoch: "e1"}})
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "update") || !strings.Contains(view, "v0.2.0 available") {
		t.Fatalf("expected update notice in startup intro, got:\n%s", view)
	}
}
